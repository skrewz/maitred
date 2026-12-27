package forgejo

import (
	"crypto/hmac"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"
	"unicode"

	"maitred/pkg/queue"
)

// WebhookPath is the route the engine's handler serves
// (§forgejo/webhook/the-route).
const WebhookPath = "/v1/forgejo/all_events"

// The Forgejo webhook headers (§forgejo/webhook/the-pipeline).
const (
	// HeaderSignature carries the hex-encoded HMAC-SHA256 of the raw
	// body, computed with the shared secret.
	HeaderSignature = "X-Forgejo-Signature"
	// HeaderEventType carries the fine-grained event type (e.g.
	// "issues", "pull_request_sync").
	HeaderEventType = "X-Forgejo-Event-Type"
	// HeaderDelivery carries Forgejo's delivery id, the handle for the
	// delivery's entry in Forgejo's recent-deliveries list. It is named
	// in the log line a refusal leaves behind
	// (§forgejo/webhook/the-route).
	HeaderDelivery = "X-Forgejo-Delivery"
)

// maxWebhookBodySize caps the webhook body (mirrors the trigger
// handler's limit).
const maxWebhookBodySize = 10 << 20

// Engine is the Forgejo engine's event path: it re-fetches the
// authoritative state of an event's object, decides, dispatches canned
// tasks, and records watermarks (§forgejo/webhook/the-pipeline). The
// reconciliation sweep feeds the same path with synthetic events
// (§forgejo/reconciliation/the-sweep).
type Engine struct {
	api   API
	store *Store
	cfg   *Config
	queue queue.TaskQueueProvider
	log   *slog.Logger

	// The in-memory decision log: the last decision per key
	// (§forgejo/observability/the-dashboard-view).
	decMu     sync.Mutex
	decisions map[Key]DecisionRecord

	// Reconciliation sweep scheduling state. startCh is the hand-off
	// for manual starts: FireSweep signals it and the sweep loop, the
	// one owner of sweep starts, runs the sweep
	// (§forgejo/reconciliation/scheduling,
	// §forgejo/observability/triggering-a-sweep). The signal carries no
	// id, so the loop runs the reconciliation sweep for every id the
	// catalog accepts — sound only while the catalog holds that one
	// entry alone, and a second entry must give this channel an id to
	// carry and dispatch on it in sweepLoop. schedMu guards the three
	// channels against a trigger racing a Stop.
	stopCh   chan struct{}
	doneCh   chan struct{}
	startCh  chan struct{}
	schedMu  sync.Mutex
	sweeping atomic.Bool

	// The scope cache: the roles each of the org's repositories holds,
	// with the pull requests unit the same listing states, refreshed at
	// most once per reconcile interval
	// (§forgejo/webhook/the-scope-cache, §forgejo/webhook/repository-roles).
	scopeMu sync.Mutex
	scope   map[string]scopeEntry
	scopeAt time.Time
	// scopeFailedAt stamps the last failed listing attempt, bounding
	// the retry of a failing API to one listing per scopeRetryInterval.
	scopeFailedAt time.Time
	// refreshMu single-flights the event path's cache refresh: deliveries
	// finding the cache stale wait here and re-check staleness, so a
	// burst costs one listing rather than one each.
	refreshMu sync.Mutex

	// The forest snapshot: the forests — current and past — as the last
	// sweep tick enumerated them, the moment that enumeration landed, and the
	// error the most recent enumeration failed with — nil alongside a
	// set only for as long as that set is what the engine can vouch
	// for. forestsAt's zero value says nothing ever was recorded, so
	// an empty set means only emptiness, and its age is what bounds how
	// long a set is served as fresh. The outcomes view is served from
	// here, never from the request path
	// (§forgejo/observability/the-outcomes-view).
	forestsMu   sync.Mutex
	forestsSnap []Forest
	forestsAt   time.Time
	forestsErr  error

	// The re-fire bound: the last landed singleton dispatch per key and
	// action, and the moment it landed, so one unchanged
	// (action, revision) re-fires at most once per reconcile interval
	// whichever path reached it. A key carries one slot per action, so
	// the landing of one action never erases another's pacing.
	// Only state-governed rows consult the stamp, and only the stamp
	// their own action left; a revision-gated row consults none
	// (§forgejo/decisions/loop-prevention,
	// §forgejo/reconciliation/the-state-is-the-watermark).
	reFireMu sync.Mutex
	reFires  map[reFireSlot]reFireStamp
}

// NewEngine creates the event path over the given Forgejo API, watermark
// store, config, and queue provider.
func NewEngine(api API, store *Store, cfg *Config, q queue.TaskQueueProvider, logger *slog.Logger) *Engine {
	if logger == nil {
		logger = slog.Default()
	}
	return &Engine{
		api:       api,
		store:     store,
		cfg:       cfg,
		queue:     q,
		log:       logger,
		decisions: make(map[Key]DecisionRecord),
		reFires:   make(map[reFireSlot]reFireStamp),
	}
}

// HandleEvent processes one event end to end — scope test, re-fetch,
// decide, dispatch, watermark, and the redraw of every forest the event
// touched, by the object's own membership or by the wrap-ups the cascade
// dispatched, and the re-check of what the delivery's entry named
// (§forgejo/webhook/the-re-check) — under the key's lock, so concurrent
// events for the same key cannot race the watermark or the drawing
// (§forgejo/webhook/serialisation, §forgejo/webhook/the-pipeline). A repository holding no maitred
// role is outside the engine's remit: it holds off before the re-fetch
// (§forgejo/webhook/repository-roles) — except a close, which is inert
// for its own issue but reads through the graph to wake the unblock
// cascade (§forgejo/webhook/repository-roles,
// §forgejo/decisions/unblock-cascade). A re-fetch failure holds off: the
// reconciliation sweep re-derives from the source of truth
// (§forgejo/webhook/the-pipeline).
func (e *Engine) HandleEvent(ev Event) {
	key := ev.KeyOf()
	r, err := e.repoRoles(ev.Repo)
	if err != nil {
		// Scope unknown: the repository listing failed. Hold off with a
		// reason naming the failure, never as a deliberate exclusion
		// (§forgejo/webhook/the-scope-cache).
		e.recordDecision(key, ev, State{}, holdOffScopeUnknown(ev.Repo, err))
		return
	}
	if !r.any() {
		// The repository holds no role: outside the engine's remit, so
		// hold off before re-fetching, so an inert repository costs
		// nothing and dispatches nothing — cascade included
		// (§forgejo/webhook/repository-roles). The one exception is a
		// close: the closed issue itself stays inert, but the graph
		// may be read through the repository, so the unblock cascade
		// runs for what the close blocks
		// (§forgejo/webhook/repository-roles,
		// §forgejo/decisions/unblock-cascade).
		if ev.Kind == KindIssue && ev.Type == EventIssueClosed {
			e.handleCascadeOnlyClose(ev)
			return
		}
		e.recordDecision(key, ev, State{}, holdOffOutOfRemit(ev.Repo))
		return
	}
	// The self-authored edit guard — holdOffEngineAuthoredEdit states what it
	// answers — sits before the re-fetch deliberately: the delivery is the
	// bytes the tick drew itself, so reading it would spend a request to
	// restate a fact the sweep had already acted on.
	if ev.Type == EventIssueEdited && ev.Sender != "" && ev.Sender == e.cfg.EngineAccount {
		e.recordDecision(key, ev, State{}, holdOffEngineAuthoredEdit(ev.Repo, ev.Number, ev.Sender))
		return
	}
	var (
		// decided is the delivery as the re-fetch refined it — a pull
		// request closed is a merge only once the read says so — and the
		// map's entry is read off that, not off the bytes that arrived.
		decided Event
		reached []Key
	)
	e.store.WithKeyLock(key, func() {
		ev, st, d, ok := e.decideUnderLock(key, ev, r, nil)
		if !ok {
			return
		}
		decided = ev
		// The objects beside its own that this delivery readied are named in two
		// places and applied by one step: the landing sets the row emitted over
		// the state it was given, and — where the map's entry for the event the
		// re-fetch settled on is stated over the issues a close newly unblocked —
		// the walk over the graph the re-fetch read
		// (§forgejo/decisions/sync-set, §forgejo/decisions/invalidation-map,
		// s-git/maitred#256).
		emissions, holds := readiedBy(ev, st)
		reached = append(reached, e.emitReadied(append(d.SyncSetEmissions, emissions...), holds, key, ev.Sender)...)
		// The drawing is the pipeline's own step, not a dispatch's errand: every
		// forest the event touched — the object's own membership, and every forest
		// whose `wrap-up` the cascade dispatched — is redrawn once that event has
		// been decided, dispatched and cascaded, because the drawing is the one
		// work no decision waits on (§forgejo/webhook/the-pipeline,
		// §forgejo/reconciliation/the-tracker-block, s-git/maitred#274). The
		// repository this drawing is admitted through is the event's own: the role
		// test at this function's head is what granted it
		// (§forgejo/webhook/repository-roles).
		e.redrawForestsOnEvent(ev, st, emissions, ev.Repo)
	})
	// What the delivery readied beside its own object is decided here, once
	// this key's lock is released, under each reached key's own lock
	// (§forgejo/webhook/the-re-check).
	e.recheckReadied(decided, reached)
}

// decideUnderLock runs the pipeline's decision half — re-fetch, decide,
// admissibility, the re-fire bound, the record, and the dispatch with its
// watermark — for one key whose lock the caller already holds
// (§forgejo/webhook/the-pipeline). It reports whether the pipeline may go on
// to the work no decision waits on, which a read the engine could not pay for
// and a dispatch that did not land both stop short of.
//
// A read the engine could not pay for is an input that could not be proven,
// never an input answered: the hold-off reaches the decision log naming which
// input went unread, so the engine's own blindness is as readable as a state
// that says no, and the sweep is named as what asks again
// (§forgejo/webhook/the-pipeline, s-git/maitred#261).
//
// cause names the delivery this decision was reached through, and nil is the
// object's own delivery: where a cause is given, every record this leaves
// says so beside its reason (§forgejo/webhook/the-re-check).
func (e *Engine) decideUnderLock(key Key, ev Event, r roles, cause *Event) (Event, State, Decision, bool) {
	ev, st, err := e.refetch(ev)
	if err != nil {
		e.log.Error("re-fetch failed, holding off", "key", key.String(), "error", err)
		e.recordDecision(key, ev, st, recheckRecord(cause, holdOffUnreadRead(err)))
		return ev, st, Decision{}, false
	}
	w, err := e.store.loadLocked(key)
	if err != nil {
		e.log.Warn("load watermark (continuing without)", "key", key.String(), "error", err)
		w = nil
	}
	d := Decide(ev, st, w)
	// Admissibility: an action fires only if the repository holding
	// the object under consideration carries the role admitting it.
	// Applied after the re-fetch deliberately — the action is
	// Decide's answer, not the event's
	// (§forgejo/webhook/repository-roles).
	if d.Dispatched && !admissibleInRoles(d.Action, r) {
		d = holdOffActionInadmissible(d.Action, ev.Repo)
	}
	d = e.boundReFire(key, ev, st, w, d)
	e.recordDecision(key, ev, st, recheckRecord(cause, d))
	if d.Dispatched {
		if len(d.Lenses) > 0 {
			// The review fan-out: one dispatch per outstanding lens,
			// each recorded in its own subject slot so a second
			// lens at the same revision is not held off by the first
			// (§forgejo/decisions/review-lenses, §forgejo/state/watermark).
			e.dispatchLenses(key, w, ev, st, d.Lenses)
		} else {
			if err := e.dispatch(ev, st, d.Action); err != nil {
				// No watermark: the reconciliation sweep retries.
				e.log.Error("dispatch failed", "key", key.String(), "action", string(d.Action), "error", err)
				return ev, st, d, false
			}
			if err := e.store.saveLocked(key, watermarkAt(w, string(d.Action), digestFor(d.Action, ev, st))); err != nil {
				e.log.Error("save watermark", "key", key.String(), "error", err)
			}
			// The gate compared against the stored digest; a
			// successful dispatch leaves the slot holding what this
			// observation saw, so the next one asks the same
			// question of up-to-date values
			// (§forgejo/state/forest-digest, s-git/maitred#209).
			e.refreshForestDigest(st, d.Action)
		}
	}
	return ev, st, d, true
}

// emitReadied applies the emissions one delivery named for objects beside
// its own — a row's landing sets, which the state it was given already
// carries, and the close entry's walk over the graph the re-fetch read:
// each dispatch goes through dispatchCascade (its own admission,
// re-check, and watermark), and each still-blocked tracker hold-off is
// recorded in the decision log like any other decision — carrying the
// tracker as the graph showed it and qualified by the roles of the
// repository holding its key, so it never promises an action those roles
// exclude (§forgejo/decisions/unblock-cascade, §forgejo/observability/the-decision-log,
// §forgejo/webhook/repository-roles). It reports the objects whose row its
// emission left for the re-check: an emission that landed has already decided
// the object the entry named, and one that held off handed the question on —
// which is why an issue the emission names a reserved label for is commissioned
// by the re-check rather than waiting out the interval
// (§forgejo/webhook/the-re-check, §forgejo/decisions/unblock-cascade). A landing
// set is not among them: its candidate's leg re-decides the grouping issue
// through the set's own row, and the whole-set read that row pays is bounded by
// the walk's own necessary condition (§forgejo/decisions/sync-set).
func (e *Engine) emitReadied(emissions []CascadeDispatch, holds []CascadeHoldOff, rootKey Key, sender string) []Key {
	var reached []Key
	for _, cd := range emissions {
		ok, err := e.dispatchCascade(cd, sender)
		if err != nil {
			e.log.Error("cascade dispatch failed", "key", rootKey.String(), "cascade", cd.Key.String(), "error", err)
		}
		// Landed cleanly: the dispatch reached the queue and its watermark was
		// saved. A leg that broke, was refused, held off — or landed its dispatch
		// but lost the watermark save — has not, and the next decision must be
		// free to ask it again (§forgejo/webhook/the-re-check).
		landed := ok && err == nil
		if cd.Action != ActionSync && !landed {
			reached = append(reached, cd.Key)
		}
	}
	for _, ch := range holds {
		cev := Event{Type: EventIssueOpened, Repo: ch.Key.Repo, Kind: ch.Key.Kind, Number: ch.Key.Number, Sender: sender}
		e.recordDecision(ch.Key, cev, State{Issue: ch.Issue}, holdOff(e.cascadeHoldOffReason(ch)))
	}
	return reached
}

// handleCascadeOnlyClose is the close path of a repository holding no
// maitred role. The roles decide what the engine acts on, not which
// repositories the graph may be read through: the closed issue itself
// is inert — nothing is acted on for it, no re-fetch, no watermark —
// but the engine asks what it blocks and runs the ordinary unblock
// cascade for it, and the pipeline's drawing step for every forest whose
// `wrap-up` that cascade dispatched — the closed issue stays inert, the
// graph it moved does not. Every emission stays judged by the roles of the
// repository holding its key, so a cascade woken by an inert close can
// only act where the roles admit it. The extra read is restricted to
// closes: no other event in a role-less repository gets past the
// zero-cost hold-off. A failed graph read is a hold-off the sweep
// backstops, like any re-fetch failure
// (§forgejo/webhook/repository-roles,
// §forgejo/decisions/unblock-cascade).
func (e *Engine) handleCascadeOnlyClose(ev Event) {
	key := ev.KeyOf()
	// The root's own fields are never consulted by the walk — each
	// visited issue is judged by its own dependency rows, so a root
	// that is not in fact closed emits nothing — only its identity
	// and its downstream edges matter here (§forgejo/decisions/unblock-cascade).
	root, err := e.graphNode(&Issue{Number: ev.Number, Repository: ev.Repo, State: "closed"})
	if err != nil {
		e.log.Error("graph read failed, holding off", "key", key.String(), "error", err)
		return
	}
	if len(root.Blocks) == 0 {
		// Inert and unrelated: the remit-only hold-off, unchanged.
		e.recordDecision(key, ev, State{}, holdOffOutOfRemit(ev.Repo))
		return
	}
	// Inert, but in the graph: the hold-off names the cascade it woke. The
	// close's entry is what says the walk runs at all, exactly as on the
	// path a role-holding repository takes; only the graph in hand differs,
	// since this close bought no re-fetch of its own
	// (§forgejo/decisions/invalidation-map, s-git/maitred#256).
	e.recordDecision(key, ev, State{}, holdOffOutOfRemitWakesCascade(ev.Repo, ev.Number))
	emissions, holds := readiedBy(ev, State{CascadeRoot: root})
	reached := e.emitReadied(emissions, holds, key, ev.Sender)
	// This drawing is admitted through no repository: this path runs because the
	// one the close arrived in holds no maitred role, so every repository the
	// forests it reached stand in is judged by the roles in its own right
	// (§forgejo/webhook/repository-roles).
	e.redrawForestsOnEvent(ev, State{}, emissions, "")
	// The close woke the graph, so the objects it newly unblocked are decided
	// here too — each judged by the roles of its own repository, this one
	// holding none (§forgejo/webhook/the-re-check).
	e.recheckReadied(ev, reached)
}

// refetch re-fetches the authoritative state for ev from Forgejo
// (§forgejo/webhook/re-fetch). A pull_request event with action closed
// is refined by the re-fetch: a merged PR is a PR-merged event, an
// unmerged one stays a PR-closed event.
func (e *Engine) refetch(ev Event) (Event, State, error) {
	owner, name := splitRepo(ev.Repo)
	switch ev.Kind {
	case KindIssue:
		issue, err := e.api.GetIssue(owner, name, ev.Number)
		if err != nil {
			return ev, State{}, unreadInput("issue.state", err)
		}
		st := State{Issue: issue, DecomposerIdentity: e.cfg.DecomposerIdentity, ForestReviewerIdentity: e.cfg.ForestReviewerIdentity, EngineAccount: e.cfg.EngineAccount, ReviewLenses: e.cfg.Reviews}
		switch ev.Type {
		case EventIssueOpened, EventIssueEdited, EventIssueLabelsChanged,
			EventIssueCommented, EventReconcile:
			// The opened path needs the blockers for the implement
			// condition and the activity path for the reassess
			// condition: an open blocker holds off both
			// (§forgejo/decisions/transition-table, §forgejo/webhook/re-fetch).
			blockers, err := e.blockingRows(owner, name, ev.Number)
			if err != nil {
				return ev, State{}, unreadInput("blockers.states", err)
			}
			st.Blockers = blockers
			// The delivery is read from the pull-request side, never from
			// a blocker row: an issue an open pull request auto-closes
			// already has its work, and a delivery is never a node in the
			// graph (§forgejo/decisions/actions, s-git/maitred#211).
			if readsDelivery(ev.Type) {
				if err := e.issueDelivery(&st, ev.Repo); err != nil {
					return ev, State{}, unreadInput("connected PRs", err)
				}
			}
			// Comments stand among reassess's declared inputs and a digest is
			// never derived over a state whose declared input went unread, so
			// whichever of these paths reads them is asked of the event type
			// (§forgejo/webhook/re-fetch). An `ideation` root arriving here
			// reads the thread twice, once for this digest and once for the
			// gate below, and that is what the read costs. The listing is
			// carried whole: which comments count belongs to the
			// declaration's fold, not to the read (s-git/maitred#262).
			if readsComments(ev.Type) {
				comments, err := e.api.ListIssueComments(owner, name, ev.Number)
				if err != nil {
					return ev, State{}, unreadInput("issue.comments", err)
				}
				st.Comments = comments
			}
			// A root under a teardown order is the one issue whose
			// *downstream* edges are read, because the order is only
			// actionable while the forest stands: whether the root blocks
			// anything is the emptiness test, and asking an agent to
			// discover it would be the waste the test exists to avoid
			// (§forgejo/decisions/forest-teardown, §forgejo/webhook/re-fetch).
			if hasLabel(issue, LabelIdeation) && hasLabel(issue, LabelTeardownForest) {
				downstream, err := e.api.IssueBlocks(owner, name, ev.Number)
				if err != nil {
					return ev, State{}, unreadInput("blocked downstream edges", err)
				}
				st.Blocked = downstream
			}
			if ev.Type == EventReconcile && hasLabel(issue, LabelSync) {
				// The sweep's backstop row for landing sets: the sync
				// predicate reads each member's delivering PR, so the
				// blockers re-fetched above are projected onto the set
				// members, each with its PR state
				// (§forgejo/decisions/sync-set).
				members, err := e.syncMembers(blockers)
				if err != nil {
					return ev, State{}, unreadInput("sync members", err)
				}
				st.SyncMembers = members
			}
			// The digest gate's observation, assembled wherever the
			// arming rule arms it — the root's own rows on every path,
			// and a tracker's sweep row and comment row.
			// forestGate's doc comment is that rule's one statement
			// (§forgejo/reconciliation/the-state-is-the-watermark,
			// s-git/maitred#209, s-git/maitred#280, s-git/maitred#319).
			gate, err := e.forestGate(ev, issue, blockers)
			if err != nil {
				return ev, State{}, unreadInput("forest digest gate", err)
			}
			st.ForestGate = gate
			// The approval gate is armed on the paths readsDelivery names,
			// because those are the paths with an `implement` row to hold
			// off: the opened row and the sweep's synthetic event, not the
			// activity rows, which ask reassess and decompose and start no
			// work here (s-git/maitred#332).
			if readsDelivery(ev.Type) {
				approval, err := e.forestApprovalGate(ev, issue, blockers)
				if err != nil {
					return ev, State{}, unreadInput("forest approval gate", err)
				}
				st.ForestApproval = approval
			}
		case EventIssueClosed:
			// The cascade's graph walk is no action's declared input — the
			// rows it wakes decide on `issue.state` — so its failure is
			// stated as the re-fetch's own rather than under an input name
			// no declaration declares (§forgejo/decisions/inputs,
			// §forgejo/webhook/re-fetch). The graph is bought only where the
			// read says closed, as the merge path buys a merged PR's rows and
			// no others: the root in hand is the confirmation the close's
			// entry resolves over, so a delivery the state disproves reaches
			// nothing beside its object
			// (§forgejo/decisions/unblock-cascade).
			if issue.State == "closed" {
				root, err := e.graphNode(issue)
				if err != nil {
					return ev, State{}, err
				}
				st.CascadeRoot = root
			}
		}
		return ev, st, nil
	case KindPR:
		pr, err := e.api.GetPullRequest(owner, name, ev.Number)
		if err != nil {
			return ev, State{}, unreadInput("PR.state", err)
		}
		// The implementer identity rides on the state verbatim from the
		// config: the fix-feedback ownership gate reads it alongside
		// the PR's author (§forgejo/config/implementer-identity,
		// §forgejo/decisions/inputs, s-git/maitred#143). The lens list
		// rides the same way: the review fan-out and the per-lens
		// gates read the operator's declaration, never an inferred
		// roster (§forgejo/config/review-lenses).
		st := State{PR: pr, ImplementerIdentity: e.cfg.ImplementerIdentity, ReviewLenses: e.cfg.Reviews}
		switch ev.Type {
		case EventPRReviewed, EventPRCommented, EventReconcile:
			// The one hop performed wherever a merge may be dispatched —
			// the PR reviewed event, PR commented (which decides as the
			// sweep's PR path), and the sweep's synthetic current-state
			// event: every issue connected to the PR — those its body
			// auto-closes and those its blocking edges name, the two
			// relations that can carry a delivery — each with its
			// blockers, read from that issue's own repository, no
			// recursion. Every entry is resolved: the merge gate is not
			// left to API ordering. A failure to resolve any connected
			// issue is a re-fetch failure — a hold-off naming the
			// failure, never the path's default
			// (§forgejo/webhook/re-fetch,
			// §forgejo/decisions/merge-gate).
			if err := e.fetchPRSetState(owner, name, ev.Number, &st, nil); err != nil {
				return ev, State{}, unreadInput("connected issues", err)
			}
			fallthrough
		case EventPROpened, EventPRSynced:
			reviews, err := e.api.ListPullRequestReviews(owner, name, ev.Number)
			if err != nil {
				return ev, State{}, unreadInput("reviews", err)
			}
			st.Reviews = reviews
		case EventPRClosed:
			if pr.Merged {
				ev.Type = EventPRMerged
				blocks, err := e.api.IssueBlocks(owner, name, ev.Number)
				if err != nil {
					// Unnamed like the closed issue's walk above: the graph
					// the cascade walks is not a declared input
					// (§forgejo/decisions/inputs).
					return ev, State{}, err
				}
				// The delivery's own outbound rows are a blocking-edge
				// listing like any other, so they enter the graph through
				// the same drop and the root is the first issue among them
				// (§forgejo/webhook/re-fetch).
				if roots := e.dropPullRequestRows(owner, name, ev.Number, blocks); len(roots) > 0 {
					root, err := e.graphNode(&roots[0])
					if err != nil {
						return ev, State{}, err
					}
					st.CascadeRoot = root
				}
			}
		}
		return ev, st, nil
	}
	return ev, State{}, fmt.Errorf("unknown kind %q", ev.Kind)
}

// readsComments reports whether one re-fetch's path has a row that
// derives reassess's digest — the three activity paths, the opened row
// dispatching implement and the sweep carrying no reassess row at all
// (§forgejo/decisions/transition-table). It is the only reason to read a
// thread the decision itself never quotes, so the question is asked of
// the event type once rather than of two lists that must agree
// (§forgejo/webhook/re-fetch, s-git/maitred#262).
func readsComments(t EventType) bool {
	return t == EventIssueEdited || t == EventIssueLabelsChanged || t == EventIssueCommented
}

// forestGate assembles the digest gate's observation for one issue
// re-fetch — and only where a digest-gated decompose row can reach it
// (§forgejo/reconciliation/the-state-is-the-watermark, s-git/maitred#209):
//
//   - an open `ideation` issue not under a teardown order and not
//     claiming the sync kind, whose root row consults the gate on every
//     path — the forest is the issue itself;
//   - an open tracker gated by an `ideation` issue, on the sweep and on
//     a comment's arrival — the forest is that root, fetched whole
//     because the digest folds the root's body and labels and the
//     dependency row is not trusted to carry them. A forest is under
//     curation while one of its carriers is open, and the standing of
//     the root that gates the tracker is no part of the arming rule —
//     the tracker's row asks the gate under a root that has closed and
//     under one that still stands (§forgejo/decisions/transition-table,
//     §forgejo/reconciliation/rows-that-re-fire-at-a-digest-they-cannot-move,
//     s-git/maitred#279, s-git/maitred#280, s-git/maitred#319). A root
//     standing under the teardown order is no such gate: that root's row
//     is the order's, so no gated row is reachable beneath it; an order
//     label that outlived its root is stale and no order, and the
//     tracker beneath that root asks the gate as any other — the same
//     reading of the standing decomposeReady's hold-off gives. A
//     tracker's edited and relabelled rows ask no gate, so arming it
//     for them would read a forest no row consults, and a member's
//     thread asks none either: immediacy belongs to a forest's carriers,
//     not to every node in it (s-git/maitred#280).
//
// A root standing under a teardown order, a kind-conflicting issue and
// every other issue leave the gate unarmed: on the sweep those rows are
// untouched by the gate — a kind-conflicting root is held off as a
// conflict before any decompose row — while the event path's root row
// for such an issue still runs under its revision guard. Arming the
// gate for a row that never consults it would spend forest reads for
// nothing. A failed digest read is a re-fetch failure — a hold-off the
// next sweep backstops, never a decision from a partial digest. The
// stored side of the observation is the forest slot
// (§forgejo/state/forest-digest); a slot that fails to parse reads as
// unobserved, which dispatches once and re-saves — the same lossiness
// reading watermarks make.
func (e *Engine) forestGate(ev Event, issue *Issue, blockers []Issue) (*ForestDigestGate, error) {
	if issue.State != "open" {
		return nil, nil
	}
	var root *Issue
	switch {
	case hasLabel(issue, LabelIdeation) && !standsUnderTeardownOrder(issue) && !hasLabel(issue, LabelSync):
		// The order owns that root's own row, so no gated decompose row is
		// reachable beneath it. The issue is open by the test above, so
		// this is the label test the case has always made; an order label
		// that outlived its root disarms nothing here because a closed
		// root reaches no decompose row at all
		// (§forgejo/decisions/forest-teardown, s-git/maitred#319).
		root = issue
	case (ev.Type == EventReconcile || ev.Type == EventIssueCommented) && isTracker(issue) && !hasLabel(issue, LabelSync):
		gate := ideationGate(blockers)
		// Arming follows the hold-off: the tracker's row is unreachable
		// exactly where the root stands under the order, and arming it
		// nowhere else would leave that reachable row failing closed on an
		// observation it was never paid for
		// (§forgejo/decisions/forest-teardown, s-git/maitred#319).
		if gate == nil || standsUnderTeardownOrder(gate) {
			return nil, nil
		}
		repo := gate.Repository
		if repo == "" {
			repo = ev.Repo
		}
		// The walk that found this root starts at the tracker, not at the
		// root, so the root's repository is forge data no line on this path
		// has tested: the admission test the write pays before touching a
		// tracker's repository is paid here of the root, before the fold
		// reads anything of it. The fold's equality shortcut then admits the
		// root's repository only where a role has been asked — on the root
		// branch above, HandleEvent's role test of ev.Repo is that question,
		// already answered
		// (§forgejo/webhook/repository-roles, §forgejo/reconciliation/the-tracker-block).
		admits, err := e.remitAdmits(repo, ev.Repo)
		if err != nil {
			return nil, fmt.Errorf("forgejo: forest gate: scope of the root %s: %w", forestRef(repo, gate.Number), err)
		}
		if !admits {
			// Debug, the level every other cross-repository hop uses for
			// this sentence: the gate stays off, as it does for every issue
			// whose decompose row never consults it. The row that did
			// consult it is handed why, so its hold-off reads as the
			// standing exclusion §forgejo/webhook/repository-roles
			// specifies rather than as a read the sweep will one day pay
			// for (§forgejo/webhook/repository-roles,
			// §forgejo/observability/the-decision-log, s-git/maitred#261).
			e.log.Debug("digest gate skips a root in a repository no maitred role names",
				"root", forestRef(repo, gate.Number), "tracker", forestRef(ev.Repo, issue.Number))
			return &ForestDigestGate{
				RootRepo:   repo,
				RootNumber: gate.Number,
				Declined:   fmt.Sprintf("no maitred role names %s", forestRef(repo, gate.Number)),
			}, nil
		}
		owner, name := splitRepo(repo)
		fetched, err := e.api.GetIssue(owner, name, gate.Number)
		if err != nil {
			return nil, fmt.Errorf("forgejo: forest gate: fetch the root %d gating tracker %d: %w", gate.Number, issue.Number, err)
		}
		if fetched.Repository == "" {
			// The single-issue endpoint may carry no repository
			// object; the resolved reference does, and the slot key
			// must match the root row's (§forgejo/webhook/re-fetch).
			fetched.Repository = repo
		}
		root = fetched
	default:
		return nil, nil
	}
	current, err := e.observeForest(root, e.cfg.EngineAccount, e.cfg.DecomposerIdentity)
	if err != nil {
		return nil, err
	}
	key := ForestKey(root.Repository, root.Number)
	// The digest's own load downgrades a failed read to "unobserved" and
	// carries on, which errs towards dispatching the read a corrupt slot
	// would otherwise suppress; the coverage record's load in
	// forestApprovalGate turns the same failure into a re-fetch failure,
	// because the record's downgrade would err towards starting the work
	// that record holds back. The two answers differ because the two
	// costs do; neither site is the rule for the other
	// (§forgejo/state/lossiness, §forgejo/webhook/the-pipeline,
	// s-git/maitred#332).
	stored, err := e.store.Load(key)
	if err != nil {
		e.log.Warn("load forest digest (treating the forest as unobserved)", "forest", key.String(), "error", err)
		stored = nil
	}
	g := &ForestDigestGate{
		RootRepo:     root.Repository,
		RootNumber:   root.Number,
		Current:      current.digest,
		CurrentParts: current.parts,
		Unapproved:   current.unapproved,
		Approved:     current.approved,
		Members:      current.members,
	}
	if stored != nil {
		g.Stored = stored.Digest
		g.StoredParts = stored.DigestParts
		g.ApprovedMembers = stored.ApprovedMembers
	}
	return g, nil
}

// forestApprovalGate assembles the forest approval gate's observation
// for one issue re-fetch — and only where the `implement` row can reach
// an issue a forest claims: the paths readsDelivery names, and the
// cascade's leg beside them, which pays these reads itself
// (§forgejo/decisions/actions, §forgejo/state/forest-digest,
// s-git/maitred#332): the issue is one the `implement` row reaches at
// all — workItemLegOf, the legs that row tests before it asks anything
// of the graph — and an `ideation` root stands among its blockers: an
// issue no forest claims
// pays no read at all, the way an issue no verdict speaks of pays none
// — and that root stands under no teardown order, whose rows own the
// forest being retired. The root's blocks are
// then read once for the open tracker a verdict can stand on: a root
// blocking no open outcome issue has no verdict that can stand, and its
// members are dispatched exactly as today because the gate reads none.
// The read the gate pays is that one blocks listing and the forest
// slot's load — never the whole fold, whose per-row reads the carriers'
// rows already buy where they ask it. The verdict it reports is the
// standing the fold states, read through verdictStanding so the
// precedence has the one home both readers share (§forgejo/decisions/
// actionable-state-digest, s-git/maitred#332). A blocking edge into a
// repository no maitred role names states no verdict, the way the fold
// reads no fact from it (§forgejo/webhook/repository-roles); a failed
// read is a re-fetch failure, a hold-off the next sweep backstops, never
// a decision from a half-read forest.
func (e *Engine) forestApprovalGate(ev Event, issue *Issue, blockers []Issue) (*ForestApprovalGate, error) {
	// The row's own first legs, asked through the one list it asks them
	// from, so the gate pays no read for work `implement` would not
	// dispatch and stays armed for all the work it would.
	if workItemLegOf(issue) != startableWorkItem {
		return nil, nil
	}
	root := ideationGate(blockers)
	if root == nil || standsUnderTeardownOrder(root) {
		return nil, nil
	}
	rootRepo := root.Repository
	if rootRepo == "" {
		rootRepo = ev.Repo
	}
	admits, err := e.remitAdmits(rootRepo, ev.Repo)
	if err != nil {
		return nil, fmt.Errorf("forgejo: forest approval: scope of the root %s: %w", forestRef(rootRepo, root.Number), err)
	}
	// The member's reference is keyed the way the root's is: a
	// single-object read may name no repository, and the reference the
	// coverage record holds is the one the fold built from the root's own
	// listing, where a row that lists no repository lives where the root
	// does. Left empty here, the member would be `#82`, which no record
	// can contain, and the hold-off would name a read the engine has
	// decided it does not owe (§forgejo/webhook/re-fetch,
	// §forgejo/state/forest-digest).
	memberRepo := issue.Repository
	if memberRepo == "" {
		memberRepo = ev.Repo
	}
	if !admits {
		e.log.Debug("approval gate skips a root in a repository no maitred role names",
			"root", forestRef(rootRepo, root.Number), "member", forestRef(memberRepo, issue.Number))
		return nil, nil
	}
	rootOwner, rootName := splitRepo(rootRepo)
	blocked, err := e.api.IssueBlocks(rootOwner, rootName, root.Number)
	if err != nil {
		return nil, fmt.Errorf("forgejo: forest approval: issues root %s blocks: %w", forestRef(rootRepo, root.Number), err)
	}
	var tracker *Issue
	trackerRepo := ""
	var approved, unapproved bool
	for i := range blocked {
		row := &blocked[i]
		repo := row.Repository
		if repo == "" {
			repo = rootRepo
		}
		admits, err := e.remitAdmits(repo, rootRepo)
		if err != nil {
			return nil, fmt.Errorf("forgejo: forest approval: scope of %s: %w", forestRef(repo, row.Number), err)
		}
		if !admits {
			continue
		}
		if isTracker(row) && row.State == "open" {
			// The verdict is read across every open tracker of the forest
			// the way the fold reads it — an admitted open tracker only —
			// and stands by verdictStanding, the precedence both readers
			// apply. The first tracker named is the one the hold-off gives
			// (§forgejo/decisions/transition-table, s-git/maitred#302,
			// s-git/maitred#332).
			if tracker == nil {
				tracker = row
				trackerRepo = repo
			}
			approved = approved || hasLabel(row, LabelApprovedForest)
			unapproved = unapproved || hasLabel(row, LabelUnapprovedForest)
		}
	}
	if tracker == nil {
		// A verdict stands on no object that does not stand: the boundary
		// the gate shares with the digest, stated for the row that reads
		// the verdict without folding the forest.
		return nil, nil
	}
	key := ForestKey(rootRepo, root.Number)
	// Absence and an unreadable slot are different answers, and only the
	// first is a fact: no slot is a forest no approval has ever stood
	// over, while a slot that will not parse says nothing at all. The
	// second is therefore the re-fetch's own failure, the way every other
	// read here is one — a hold-off the next sweep backstops. Downgrading
	// it to "never approved" would release exactly the member the record
	// holds back, which is this gate's own control bypassed on the path
	// where its state went unreadable. forestGate's load of the same slot
	// answers the same failure by treating the forest as unobserved, and
	// that reading is right there and wrong here for one reason: a stale
	// digest costs a read, a downgraded record costs the hold-off the
	// record exists to state (§forgejo/webhook/the-pipeline,
	// §forgejo/state/lossiness, s-git/maitred#332).
	stored, err := e.store.Load(key)
	if err != nil {
		return nil, fmt.Errorf("forgejo: forest approval: reading the coverage record for %s: %w", key.String(), err)
	}
	var record []string
	if stored != nil {
		record = stored.ApprovedMembers
	}
	approved, unapproved = verdictStanding(approved, unapproved)
	return &ForestApprovalGate{
		TrackerRepo:     trackerRepo,
		TrackerNumber:   tracker.Number,
		Approved:        approved,
		Unapproved:      unapproved,
		Member:          forestRef(memberRepo, issue.Number),
		ApprovedMembers: record,
	}, nil
}

// refreshForestDigest refreshes the forest's stored digest after a
// successful dispatch whose row consulted the gate: the slot must hold
// what this observation saw, or the next sweep would ask the same
// question of stale values and dispatch a run the quiet forest has
// already paid for (§forgejo/state/forest-digest,
// §forgejo/reconciliation/the-state-is-the-watermark, s-git/maitred#209).
// Nothing is written when the gate was unarmed, when the digests
// already agreed and no coverage was stamped (the stored value is
// current — re-writing it would be a no-op with a disk touch), or when
// the dispatch never landed — a failure returns before reaching here
// and an inadmissible action never dispatches, leaving the stale slot so
// the next sweep retries the run the queue never got — or when the slot
// will not answer the refresh's own read under the lock: a digest gate
// that swallowed a failed load hands here a gate carrying silence where
// the record is, and rewriting the slot from that silence would erase
// the coverage durably. The unreadable slot is left as the fault made
// it, and the next sweep retries the run that landed, the way a failed
// dispatch already leaves the stale slot (§forgejo/state/lossiness,
// s-git/maitred#332).
//
// A `forest-review` whose dispatch lands under an approval standing is
// the read that stamps the coverage record beside the digest: the
// members this fold read are the members that read covered, written
// from the fold the read made (§forgejo/state/forest-digest,
// s-git/maitred#332). The ask certifies the coverage, not the report —
// stamping is the one point at which the engine holds both the member
// set a read would see and a fact that the read was owed, and the
// alternative, a record of reads asked but not answered, is state this
// rule does not carry. The cost is stated where the record is: a review
// run that died in the queue leaves the members it never read covered,
// and the next member the forest gains is where the ask comes from
// again. A read that landed under no approval — neither verdict
// standing, or the reviewer's rejection — stamps nothing: it covers no
// member for an approval that does not stand, and the record of the last
// one that stood stays readable, so a curation run that clears a verdict
// before touching a member stalls no work already in flight. Every other
// refresh carries forward, under the key's own lock, the record the slot
// itself holds.
func (e *Engine) refreshForestDigest(st State, action Action) {
	g := st.ForestGate
	if g == nil || g.Current == "" {
		return
	}
	stamp := action == ActionForestReview && g.Approved
	if g.Current == g.Stored && !stamp {
		return
	}
	key := ForestKey(g.RootRepo, g.RootNumber)
	w := Watermark{Digest: g.Current, DigestParts: g.CurrentParts}
	if stamp {
		w.ApprovedMembers = g.Members
	}
	// Both facts travel in the one write, under the forest key's own
	// lock, so a refresh reached from another key — a decompose run's
	// under the root, a review's stamp under the tracker — cannot
	// interleave and drop one of the two. The lock is also taken before
	// the slot is read: the record a carrying refresh writes is the one
	// the slot itself holds, and a slot that will not answer is a reason
	// not to write at all — the digest gate's swallowed load must not
	// become a durable fact here, because writing back what a failed read
	// left unread would erase the coverage the slot promises to carry
	// forward, and the stale slot costs the run only the next sweep's
	// retry (§forgejo/state/concurrency, §forgejo/state/forest-digest,
	// §forgejo/state/lossiness, s-git/maitred#332).
	e.store.WithKeyLock(key, func() {
		stored, err := e.store.loadLocked(key)
		if err != nil {
			e.log.Warn("refresh forest digest leaves the slot alone (an unreadable slot is not rewritten from a failed read; the next sweep retries the run that landed)",
				"forest", key.String(), "error", err)
			return
		}
		if !stamp && stored != nil {
			w.ApprovedMembers = stored.ApprovedMembers
		}
		if err := e.store.saveLocked(key, w); err != nil {
			e.log.Error("save forest digest", "forest", key.String(), "error", err)
		}
	})
}

// connectedIssues fetches the one hop the merge gate and the landing-set
// read share: the issues connected to a pull request, each carrying the
// issues that block it. Two relations connect them, and both are read.
// The issues the pull request's body **auto-closes**, resolved through
// the forge's own closing-keyword grammar, are the delivery relation the
// authoring contract writes: a member delivers through the pull request
// whose body closes it, and no blocking edge between the two is recorded
// any more (§forgejo/decisions/sync-set, s-git/maitred#171). The issues
// the pull request **blocks** are still read, because that edge carries
// the shape a grouping issue's own PR member stands in. A read of one
// relation alone leaves a path blind to the delivery the other sees: the
// approval path that could not see a member's set merged its delivery
// through merge-or-wait and left the set to the next sweep
// (s-git/maitred#180). An issue reachable through either relation is
// read the same way — its blockers, in its own repository (cross-repo
// aware), one hop per connected issue, no recursion — and the rows are
// deduplicated by repository and number, the blocking-edge rows first,
// so an issue reachable both ways is read and counted once. Either way an
// issue is found, its repository pays the same admission test
// (§forgejo/webhook/repository-roles): a row or a reference into a
// repository no maitred role names connects nothing, an unknown scope
// fails the re-fetch, and no merge decision follows from a repository
// the engine was never told to work in (s-git/maitred#298). A failed
// read fails the whole re-fetch (§forgejo/webhook/re-fetch,
// §forgejo/decisions/merge-gate) — but a reference whose issue answers
// "not found" is a definitive answer, not a failed read: the forge
// itself silently ignores a reference whose target does not exist, so a
// dangling reference — a deleted issue, a mistyped number, an
// illustrative one in prose, a repository the token cannot see — is
// skipped like a reference naming a pull request, and only a genuine
// read failure holds the re-fetch off. A reference whose repository names
// a path segment is refused before any URL is built, and the reads this
// loop makes are capped (maxAutoCloseRefs), charged beside the paid read
// they bound: a reference that costs no read — deduped against an edge
// row, refused as a path segment, turned away by the remit test — spends
// none of the budget and cannot truncate the read, and neither does a row
// the edge hop turns away, screened before its blockers are read. A body
// that asks for more reads than the cap pays cannot have its relations
// read completely, and a partial answer presented as a complete one is
// the fail-open #180 exists to close: the re-fetch fails — a hold-off
// naming the failure, never a merge. The grammar itself stays uncapped, a
// faithful mirror for the predicate's pure in-memory read, and the cap
// prices this loop alone: the blocking-edge hop above it costs one read
// per row the delivery states, bounded by that graph rather than this
// charge; the outcomes walk screens that listing before reading a row of
// it (§forgejo/observability/the-warnings-a-forest-carries). Every drop —
// a skip, a refusal, the cap's overflow — leaves a debug line naming the
// resolved reference, so a dropped relation is visible rather than
// silent. A pull request is never a connected issue: it is a delivery, so
// a reference naming one is skipped.
//
// edges is the delivery's blocking-edge listing. nil says it has not
// been read and this loop reads it; a slice — empty or not — says the
// caller read it already and hands it here, so the listing paid for is
// the listing that caller admitted and no second listing stands between
// the two readings for a churned edge to slip into
// (§forgejo/observability/the-warnings-a-forest-carries). The listing is
// never edited: a row naming no repository is resolved into the row this
// loop appends, leaving the caller's rows as that caller read them.
func (e *Engine) connectedIssues(owner, name string, number int, body string, edges []Issue) ([]ConnectedIssue, error) {
	prRepo := owner + "/" + name
	if edges == nil {
		blocks, err := e.api.IssueBlocks(owner, name, number)
		if err != nil {
			return nil, err
		}
		edges = blocks
	}
	var connected []ConnectedIssue
	seen := make(map[Key]bool)
	for i := range edges {
		if edges[i].IsPull {
			continue // only issues connect a PR to the graph this way
		}
		// A blocks listing may name no repository for a row, which then
		// lives in the issue the listing was read from — the rule the
		// forest rows and the digest apply (§forgejo/client/operations).
		// Resolved once here so the read, the dedup key and the row the
		// assembly's next hop addresses all name the same repository:
		// a screen of one repository is no screen of the read at
		// another, and an empty field addressed raw is a path no
		// repository answers. The caller's row is left as it was read.
		repo := rowRepository(&edges[i], prRepo)
		// A row names whichever repository its author had in mind, so it
		// cannot be assumed to be the pull request's own.
		admits, err := e.remitAdmits(repo, prRepo)
		if err != nil {
			return nil, fmt.Errorf("scope of %s: %w", repo, err)
		}
		if !admits {
			e.logSkipped(prRepo, number, relationRow, repo, edges[i].Number,
				"from a repository outside the engine's remit")
			continue
		}
		co, cn := splitRepo(repo)
		blockers, err := e.blockingRows(co, cn, edges[i].Number)
		if err != nil {
			return nil, err
		}
		seen[connectedKey(repo, edges[i].Number)] = true
		row := edges[i]
		row.Repository = repo
		connected = append(connected, ConnectedIssue{Issue: row, Blockers: blockers})
	}
	resolved := 0
	for _, ref := range autoCloseRefs(body, prRepo) {
		if !validRepoRef(ref.repo) {
			// A reference whose repository names a path segment — "." or
			// "..", which the grammar's character class admits — names
			// no repository; it is refused here, before any URL is built
			// (§forgejo/webhook/re-fetch).
			e.logSkipped(prRepo, number, relationReference, ref.repo, ref.number,
				"whose repository names a path segment")
			continue
		}
		if seen[ref.key()] {
			continue // the blocking-edge row already carries this issue
		}
		// A reference into a repository other than the pull request's own
		// pays the remit test through the same call the edge hop above
		// pays (§forgejo/webhook/repository-roles).
		admits, err := e.remitAdmits(ref.repo, prRepo)
		if err != nil {
			return nil, fmt.Errorf("scope of %s: %w", ref.repo, err)
		}
		if !admits {
			e.logSkipped(prRepo, number, relationReference, ref.repo, ref.number,
				"into a repository outside the engine's remit")
			continue
		}
		if resolved == maxAutoCloseRefs {
			// A reference every refusal and test has admitted — so one
			// that wants a read the budget can no longer pay — means the
			// relations of this body cannot be read completely. The
			// rows collected so far may be missing the delivery, and a
			// partial answer presented as a complete one is the
			// fail-open #180 exists to close: the set hold-off would
			// read it as not-a-member and merge-or-wait would land the
			// delivery out of turn, the survivor set chosen by the body
			// being read. The re-fetch fails — a hold-off naming the
			// failure, never a merge (§forgejo/webhook/re-fetch).
			e.logSkipped(prRepo, number, relationReference, ref.repo, ref.number,
				"beyond the reference cap; the read is incomplete and the re-fetch fails")
			return nil, fmt.Errorf("connected issues of %s#%d: the body names more than %d closing references that cost a read, so the connected-issues read is incomplete", prRepo, number, maxAutoCloseRefs)
		}
		resolved++
		ro, rn := splitRepo(ref.repo)
		issue, err := e.api.GetIssue(ro, rn, ref.number)
		if err != nil {
			if isNotFound(err) {
				// Dangling reference: the forge ignores it too. The same
				// answer arrives from a repository the token cannot see,
				// so the line names the resolved reference — identifiers
				// only, never the body (§forgejo/webhook/re-fetch).
				e.logSkipped(prRepo, number, relationReference, ref.repo, ref.number,
					"whose issue answers not found")
				continue
			}
			return nil, err
		}
		if issue.IsPull {
			e.logSkipped(prRepo, number, relationReference, ref.repo, ref.number,
				"naming a pull request")
			continue // a pull request delivers; it never sits as a connected issue
		}
		// The reference carries the identity the remit test admitted, and
		// the grammar already lowercased it, so it is canonical: every
		// later read of this issue is aimed there. Taking the repository
		// from the object instead would let a forge answer that named
		// another row — a moved or transferred issue — aim the landing-set
		// hop at a repository no role named
		// (§forgejo/webhook/repository-roles, s-git/maitred#298).
		issue.Repository = ref.repo
		blockers, err := e.blockingRows(ro, rn, ref.number)
		if err != nil {
			return nil, err
		}
		connected = append(connected, ConnectedIssue{Issue: *issue, Blockers: blockers})
	}
	return connected, nil
}

// issueRef is an issue a pull request body names: the repository the
// reference resolved to — the pull request's own for a bare #N — and the
// number it carried.
type issueRef struct {
	repo   string
	number int
}

// key is the reference's identity, compared case-insensitively on the
// repository — the reference grammar matches a repository name that way
// — and exactly on the number.
func (r issueRef) key() Key {
	return connectedKey(r.repo, r.number)
}

// The two relations that connect a delivery to an issue, as one helper
// below names them in the log.
const (
	relationReference = "closing reference"
	relationRow       = "blocking-edge row"
)

// logSkipped records one dropped relation between a delivery and an
// issue — identifiers only, never the body — in one place, whichever of
// the two relations was read, so the wording a reader greps for when a
// relation went missing cannot drift between its sites nor differ between
// the relations (§forgejo/webhook/re-fetch).
func (e *Engine) logSkipped(prRepo string, prNumber int, relation, repo string, number int, why string) {
	e.log.Debug("connected issues: skipping a "+relation+" "+why,
		"pr", prRepo+"#"+strconv.Itoa(prNumber),
		"relation", repo+"#"+strconv.Itoa(number))
}

// connectedKey is the dedup key of a connected issue, matching a
// reference's identity so the same issue reached through either relation
// is read once (§forgejo/webhook/re-fetch).
func connectedKey(repo string, number int) Key {
	return Key{Repo: strings.ToLower(repo), Kind: KindIssue, Number: number}
}

// isNotFound reports whether err is the forge's definitive "no such
// object" answer — an HTTP 404 — as opposed to a failed read. The forge
// ignores a linked reference whose target does not exist, so a read
// told an issue is not found has succeeded in learning there is nothing
// there (§forgejo/webhook/re-fetch).
func isNotFound(err error) bool {
	var apiErr *APIError
	return errors.As(err, &apiErr) && apiErr.StatusCode == http.StatusNotFound
}

// maxAutoCloseRefs caps the number of references connectedIssues
// resolves. The authoring contract needs one or two; the cap bounds
// the per-reference fan-out that resolving pays (one issue read and
// one blockers row per resolved reference) against a body written to
// cost the engine the delivery (§forgejo/webhook/re-fetch). It is
// charged where that fan-out happens — beside the issue read — so a
// reference the loop drops before reaching the API spends none of the
// budget, and eight means eight reads rather than eight references
// the body happened to name first. A reference that survives every
// refusal and test but meets the cap marks the read as incomplete,
// and the re-fetch fails on it rather than answering with the rows
// it happened to collect: which references survive must never be
// decided by the body being read.
//
// The cap belongs to that resolving loop, not to the grammar, and it prices
// the per-reference fan-out of that loop. The blocking-edge hop the walk makes
// before it costs one read per row the delivery states and is bounded by that
// graph, not this count — but every caller that resolves pays the cap: the
// re-fetch, whose overflow is a hold-off naming the incompleteness, and the
// outcomes walk of a stalled delivery, which screens both halves of its graph —
// rows and references — against this budget before it reads either, and holds
// its warning back rather than failing the view
// (§forgejo/observability/the-warnings-a-forest-carries). What costs
// nothing per reference is the grammar alone — the delivery relation's
// match and the walk's screening are in-memory reads of the same body, and
// #180 asks nothing of them.
const maxAutoCloseRefs = 8

// autoCloseRefs lists the issues a pull request body auto-closes, in
// order of first appearance and without duplicates — the grammar read,
// with no decision about what the engine can afford to resolve: every
// distinct reference the body names is returned, and what to do with
// the ninth is its caller's, taken where the cost is paid. The grammar
// is the one prAutoClosesIssue applies and the forge itself honours:
// the default closing keywords, a bare #N resolved in the pull
// request's own repository and an owner/repo#N in the repository it
// names (https://forgejo.org/docs/latest/user/linked-references/,
// §forgejo/decisions/sync-set). Go's RE2 has no lookahead, so the
// pattern consumes the character that terminates a match; the scan
// rewinds to that character's start the way the forge's scanner rewinds
// over the whitespace its match ate
// (https://codeberg.org/forgejo/forgejo/src/branch/main/modules/references/references.go),
// so two references separated by nothing but a newline both resolve.
// A reference's repository carries its canonical identity, lowercased:
// the grammar matches repository names case-insensitively, the dedup
// key (issueRef.key) lowercases, and the scope lookup matches
// case-insensitively, so one casing decides the identity everywhere.
// A qualified reference whose repository names a path segment — "." or
// "..", the grammar's class admits dots — is carried like any other;
// connectedIssues refuses it before any URL is built.
func autoCloseRefs(body, prRepo string) []issueRef {
	var refs []issueRef
	seen := make(map[Key]bool)
	for pos := 0; pos < len(body); {
		m := closeKeywordRef.FindStringSubmatchIndex(body[pos:])
		if m == nil {
			break
		}
		match := pos
		if m[0] == 0 && pos > 0 && !isRefLead(body[pos]) {
			// The pattern's ^ alternative matches at the start of every
			// rewound slice, but the forge reads a reference's lead
			// against the whole message: no whitespace or bracket
			// before the keyword means no reference here. Step one byte
			// and let the next scan find the real lead, if any.
			pos++
			continue
		}
		// m[6] bounds the start of the terminator the match consumed —
		// one character, or the empty end of the body. The terminator
		// group always participates (its $ alternative matches empty at
		// the end) and always starts at least one byte past the match
		// start (the keyword and #N sit between), so either way the
		// cursor advances.
		pos = match + m[6]
		number, err := strconv.Atoi(body[match+m[4] : match+m[5]])
		if err != nil {
			continue
		}
		repo := prRepo
		if m[2] >= 0 {
			repo = body[match+m[2] : match+m[3]]
		}
		ref := issueRef{repo: strings.ToLower(repo), number: number}
		if seen[ref.key()] {
			continue
		}
		seen[ref.key()] = true
		refs = append(refs, ref)
	}
	return refs
}

// validRepoRef reports whether a reference's repository is a plain
// owner/repo pair. The grammar's character class admits dots, and the
// resolved string reaches the API URL, so "." and ".." segments are
// refused (§forgejo/webhook/re-fetch).
func validRepoRef(s string) bool {
	owner, name := splitRepo(s)
	if owner == "" || name == "" || strings.ContainsRune(name, '/') {
		return false
	}
	return owner != "." && owner != ".." && name != "." && name != ".."
}

// isRefLead reports whether b can stand at the start of a closing
// reference: whitespace or an opening bracket, the forge's leading
// context (https://forgejo.org/docs/latest/user/linked-references/).
func isRefLead(b byte) bool {
	return b == ' ' || b == '\t' || b == '\n' || b == '\r' || b == '\f' || b == '(' || b == '['
}

// fetchPRSetState assembles the state the approval path's sync-set
// hold-off and the merge gate read for a pull request: its connected
// issues — those its body auto-closes and those its blocking edges name
// — each with its blockers, and the landing-set membership, the open
// sync issues it belongs to, read through a connected member's
// membership edge. Every path that can dispatch merge-or-wait for a PR
// builds this state here — the event's re-fetch and the sweep's synthetic
// PR event, which takes it — so the hold-off cannot see membership on
// one and be blind to it on the other: a member of an open set never
// merges on its own, whichever direction the approval arrived from. The
// body the references are read from is the pull request's own, already
// fetched, so a delivery that names no issue costs no read beyond the
// edge hop it always did (§forgejo/webhook/re-fetch,
// §forgejo/decisions/sync-set, §forgejo/decisions/merge-gate).
// edges is the delivery's blocking-edge listing, handed to
// connectedIssues: nil reads it here, a slice pays for the listing the
// caller screened
// (§forgejo/observability/the-warnings-a-forest-carries).
func (e *Engine) fetchPRSetState(owner, name string, number int, st *State, edges []Issue) error {
	connected, err := e.connectedIssues(owner, name, number, st.PR.Body, edges)
	if err != nil {
		return err
	}
	st.ConnectedIssues = connected
	return e.fetchSyncSets(st)
}

// fetchSyncSets reads the landing-set membership of the pull request in
// st, from the connected issues the assembly already holds. One edge
// makes a PR a member: a connected issue carrying agentic-sync-merge,
// through whose membership edge the hop to the open sync issues it
// blocks is taken — only for members, so the ordinary PR path costs
// what it always did. A pull request is no node in the graph, so a
// grouping issue the delivery merely happens to block holds nothing
// over it and the presence of a `sync` issue among the connected issues
// is not by itself a gate (§forgejo/webhook/re-fetch,
// §forgejo/decisions/sync-set, s-git/maitred#211, s-git/maitred#213).
func (e *Engine) fetchSyncSets(st *State) error {
	for i := range st.ConnectedIssues {
		c := &st.ConnectedIssues[i]
		if !hasLabel(&c.Issue, LabelAgenticSyncMerge) {
			continue
		}
		co, cn := splitRepo(c.Issue.Repository)
		blocks, err := e.api.IssueBlocks(co, cn, c.Issue.Number)
		if err != nil {
			return err
		}
		for j := range blocks {
			b := blocks[j]
			if b.IsPull || b.State != "open" || !hasLabel(&b, LabelSync) {
				continue // only open grouping issues are membership edges
			}
			c.SyncSets = append(c.SyncSets, b)
		}
	}
	return nil
}

// syncMembers projects the blocking issues of a sync issue onto the
// members of a landing set, attaching to every open member the state
// of its delivering PR — mergeability and reviews — the sync
// predicate reads. A member delivers its change through the pull
// request that auto-closes it: an open pull request of the member's
// repository whose body carries an auto-close reference to the
// member, the same pull-request-side relation the forge honours when
// a merged delivery closes the issue. No blocking edge between a
// member and its delivery is consulted or expected — implementers
// record none, the graph's edges mean *cannot proceed while open*,
// not *delivers*, and a predicate gated on an edge nobody writes
// strands every set in silence (§forgejo/decisions/sync-set,
// s-git/maitred#171). Where several open pull requests auto-close a
// member the first in the repository's listing is its delivery, the
// one-delivery-per-member projection; the repository's listing is
// read once per evaluation whatever the set's shape. An open member
// without agentic-sync-merge is read no further: it holds the set off
// on the label alone whatever its PR says.
//
// A row that resolves to a pull request never reaches this projection, a
// pull request being no node in the graph and no delivery ever a member:
// the row is dropped as it enters the engine, so the set is the issues
// beside it, each judged by its own auto-closing delivery
// (§forgejo/decisions/sync-set, §forgejo/webhook/re-fetch,
// s-git/maitred#211, s-git/maitred#213).
func (e *Engine) syncMembers(blockers []Issue) ([]SyncMember, error) {
	var members []SyncMember
	listing := make(map[string][]PullRequest)
	for i := range blockers {
		b := blockers[i]
		m := SyncMember{Issue: b}
		if b.State == "open" && hasLabel(&b, LabelAgenticSyncMerge) {
			pr, reviews, err := e.deliveryPR(&b, b.Repository, listing)
			if err != nil {
				return nil, err
			}
			m.PR, m.Reviews = pr, reviews
		}
		members = append(members, m)
	}
	return members, nil
}

// deliveryPR is deliveryFor plus the reviews of the delivery it found —
// the shape the sync predicate grades a member's readiness on
// (§forgejo/decisions/sync-set). A caller that only asks whether a
// delivery stands open reads the walk itself, and pays no review listing
// for a fact it cannot use (§forgejo/decisions/actions).
func (e *Engine) deliveryPR(object *Issue, repo string, listings map[string][]PullRequest) (*PullRequest, []Review, error) {
	pr, err := e.deliveryFor(object, repo, listings)
	if err != nil || pr == nil {
		return nil, nil, err
	}
	owner, name := splitRepo(repo)
	reviews, err := e.api.ListPullRequestReviews(owner, name, pr.Number)
	if err != nil {
		return nil, nil, err
	}
	return pr, reviews, nil
}

// deliveryFor is the pull request delivering an issue — the walk every
// reader of the delivery relation walks: the landing-set predicate
// projecting a set's members, the outcomes view asking whether a
// member's delivery has gone stale, and the `implement` predicate asking
// whether the work it would dispatch already exists
// (§forgejo/decisions/sync-set, §forgejo/decisions/merge-gate,
// §forgejo/observability/the-outcomes-view, s-git/maitred#211).
// The repository's open-pull-request listing is the lead and is shared
// across a caller's members through listings; the single read is the
// authoritative state, as everywhere else (§forgejo/client/operations).
// Where several open pull requests auto-close an issue the first in the
// listing is its delivery — the one-delivery-per-member projection, so
// an issue has one delivery whatever a caller then asks of it.
// A repository whose pull requests unit is off holds no pull request and
// is not asked, the way the sweep does not ask it: the refusal is an
// ordinary state, not a failed read (§forgejo/reconciliation/the-sweep).
// The listing this walk reads is the object's own repository's, so a
// delivery opened in another one stands outside it: the closing-keyword
// grammar resolves `owner/repo#N` as the forge does, yet a delivery in a
// repository this listing does not cover is never reached —
// §forgejo/decisions/inputs names the same limit at the `implement` row
// (§forgejo/webhook/re-fetch, s-git/maitred#211).
// A nil pull request and no error says the issue delivers nothing — and
// says so in a line, the way every other dropped relation does, because
// *delivers nothing* is also what a repository whose pull requests unit is
// off answers, and what a repository a fresh snapshot does not know
// answers, and work that never lands wants to be diagnosable rather than
// silent (§forgejo/decisions/sync-set, §forgejo/webhook/the-scope-cache).
// One answer is the delivery's own absence: the `404` of this read, whose
// URL *is* the pull request, is the ordinary "delivers nothing" a closed
// delivery answers — the caller that merges on it still waits, and the
// walk that warns on it logs the read at Info. Where the listing offered a
// later candidate that also closes the member, that candidate becomes the
// delivery, and the line naming the read that failed is where a reader of
// the decision log sees the re-anchor (§forgejo/webhook/re-fetch).
func (e *Engine) deliveryFor(object *Issue, repo string, listings map[string][]PullRequest) (*PullRequest, error) {
	owner, name := splitRepo(repo)
	hasPulls, err := e.repoHasPullRequests(repo)
	if err != nil {
		return nil, err
	}
	// deliveredRef names the object the delivery was sought for: a
	// landing-set member on one path, an ordinary issue on another.
	deliveredRef := repo + "#" + strconv.Itoa(object.Number)
	if !hasPulls {
		e.log.Debug("delivers nothing: no pull request known for its repository",
			"object", deliveredRef)
		return nil, nil
	}
	pulls, ok := listings[repo]
	if !ok {
		if pulls, err = e.api.ListOpenPullRequests(owner, name); err != nil {
			return nil, err
		}
		listings[repo] = pulls
	}
	for j := range pulls {
		if !prAutoClosesIssue(pulls[j].Body, repo, repo, object.Number) {
			continue
		}
		pr, err := e.api.GetPullRequest(owner, name, pulls[j].Number)
		if isNotFound(err) {
			// Deleted since the listing named it: the one 404 whose URL is the
			// delivery, and so the one that may say so. The line names the read
			// rather than the conclusion, since the loop below has not reached
			// one (§forgejo/webhook/re-fetch, s-git/maitred#268).
			e.log.Info("candidate delivery's read answers not found",
				"object", deliveredRef,
				"delivery", repo+"#"+strconv.Itoa(pulls[j].Number),
				"error", err)
			continue
		}
		if err != nil {
			return nil, err
		}
		if !prOpen(pr) {
			continue // closed or merged between the listing and the read
		}
		return pr, nil
	}
	e.log.Debug("delivers nothing: no open pull request auto-closes it",
		"object", deliveredRef)
	return nil, nil
}

// closeKeywordRef mirrors the forge's own reading of an auto-close
// reference in a pull request body: one of the default closing
// keywords, starting at whitespace or a bracket, adjacent to the
// reference (a colon and exactly one space allowed between), then #N
// in the pull request's own repository or owner/repo#N across
// repositories, terminated by a non-word character or the end
// (https://forgejo.org/docs/latest/user/linked-references/ and
// https://codeberg.org/forgejo/forgejo/src/branch/main/models/references/references.go).
// The terminator is captured so autoCloseRefs can rewind to it: Go's
// RE2 has no lookahead, and without the rewind a reference terminated
// by nothing but a newline would eat the next reference's leading
// whitespace and the pair would resolve to one. The engine mirrors the
// forge's **default** keyword set: an instance that reconfigures the
// keywords reads differently than the predicate does — a known
// limitation of what the API reports (§forgejo/decisions/sync-set).
var closeKeywordRef = regexp.MustCompile(
	`(?i)(?:\s|^|\(|\[)(?:closed|closes|close|fixed|fixes|fix|resolved|resolves|resolve):? (?:([0-9a-zA-Z-_.]+/[0-9a-zA-Z-_.]+))?#([0-9]+)([^0-9A-Za-z]|$)`)

// prAutoClosesIssue reports whether the pull request body auto-closes
// the given issue — the relation the forge honours by closing the
// issue when the pull request merges, the relation the sync predicate
// reads a member's delivering PR through, and the relation the merge
// opt-in's issue seat is read from: the label means the pull requests
// that implement an issue may auto-merge, and implementing it is
// carrying a closing reference to it
// (§forgejo/decisions/sync-set, §forgejo/decisions/merge-gate,
// s-git/maitred#171). A bare #N
// resolves in the pull request's own repository; a qualified
// owner/repo#N in the repository it names. The resolution itself lives
// in autoCloseRefs, so the predicate's read and the approval path's
// read cannot drift apart on how the grammar resolves a reference.
func prAutoClosesIssue(body, prRepo, issueRepo string, issueNumber int) bool {
	for _, ref := range autoCloseRefs(body, prRepo) {
		if ref.number == issueNumber && strings.EqualFold(ref.repo, issueRepo) {
			return true
		}
	}
	return false
}

// maxEventWalkReads bounds one delivery's warning walks: the member
// reads they pay, across every forest the drawing step reaches, draw
// down this one budget — the same shape as maxCascadeWalkReads, the
// graph-read bound stated beside the invalidation map, puts on the walk
// that answers what a delivery readied. The walk is the fan-out that
// scales with the graph rather than with the event — members come from
// blocking edges, ordinary issue data any contributor can draw — so every
// other deep read this step pays is already priced and the walk is
// now the last of them. A spent budget is one more walk that cannot
// be established: the row keeps the tick's record and the sweep is the
// backstop (§forgejo/webhook/the-pipeline, s-git/maitred#295).
const maxEventWalkReads = 64

// errCascadeWalkBudget marks the failure of a walk that reached
// maxCascadeWalkReads before reaching the end of the graph. chargeRead
// wraps it in the name of the read that could not be paid for.
var errCascadeWalkBudget = errors.New("the graph-read budget is spent, so the graph read is incomplete")

// errCascadeKeyKind names the refusal dispatchCascade makes at a key it
// cannot act on: a bug in an emitter rather than a state to decide
// (§forgejo/decisions/unblock-cascade).
var errCascadeKeyKind = errors.New("the unblock cascade emits issue keys alone")

// graphNode builds the blocker-graph node for issue: its blocks, each
// open block with its blockers, each closed block followed recursively —
// the shape the unblock cascade walks. A visited set terminates cycles,
// a read set asks each issue once, and the read budget bounds the walk.
// Both ends of every edge are read without a pull-request row, so the
// graph holds issues alone and every key the walk emits names one
// (§forgejo/webhook/re-fetch, §forgejo/decisions/unblock-cascade,
// s-git/maitred#212).
func (e *Engine) graphNode(issue *Issue) (*IssueNode, error) {
	budget := maxCascadeWalkReads
	visited := map[Key]bool{issueKey(issue): true}
	return e.fillNode(issue, visited, map[Key][]IssueNode{}, &budget)
}

// chargeRead spends one unit of the walk's read budget on a read of
// repo#num, failing the walk when the budget is already spent: the read
// that could not be paid for names itself in the error, so the hold-off
// the caller logs says which part of the graph went unread
// (§forgejo/decisions/unblock-cascade). A nil budget is a walk bounded
// by the sweep's schedule rather than by a delivery — the tick's
// warning walk — and pays nothing.
func chargeRead(budget *int, repo string, num int) error {
	if budget == nil {
		return nil
	}
	if *budget == 0 {
		return fmt.Errorf("walk of %s#%d: %w", repo, num, errCascadeWalkBudget)
	}
	*budget--
	return nil
}

func (e *Engine) fillNode(issue *Issue, visited map[Key]bool, read map[Key][]IssueNode, budget *int) (*IssueNode, error) {
	node := &IssueNode{Issue: *issue}
	owner, name := splitRepo(issue.Repository)
	if err := chargeRead(budget, issue.Repository, issue.Number); err != nil {
		return nil, err
	}
	blocks, err := e.api.IssueBlocks(owner, name, issue.Number)
	if err != nil {
		return nil, err
	}
	blocks = e.dropPullRequestRows(owner, name, issue.Number, blocks)
	node.Blocks = make([]IssueNode, len(blocks))
	for i := range blocks {
		b := blocks[i]
		node.Blocks[i].Issue = b
		switch b.State {
		case "open":
			// A row that names no repository lives in the listing it
			// was read from, the rule rowRepository encodes — the
			// read and the failure message must both name an object
			// the forge can find (§forgejo/client/operations).
			repo := rowRepository(&b, issue.Repository)
			// An open issue listed by several closed parents is one
			// read, not one per edge reaching it: the walk asks once
			// and reuses the answer, the way the visited set refuses to
			// re-walk a closed node. Pricing the budget by edges would
			// lose an honest forest's cascade to a hold-off
			// (s-git/maitred#246). The slice is shared with every parent
			// that lists the row, so nothing downstream may rewrite a
			// blocker row in place: that would edit every other parent's
			// copy of it.
			k := Key{Repo: repo, Kind: KindIssue, Number: b.Number}
			blockers, ok := read[k]
			if !ok {
				if err := chargeRead(budget, repo, b.Number); err != nil {
					return nil, err
				}
				bo, bn := splitRepo(repo)
				rows, err := e.blockingRows(bo, bn, b.Number)
				if err != nil {
					return nil, err
				}
				blockers = issueNodes(rows)
				read[k] = blockers
			}
			node.Blocks[i].Blockers = blockers
		case "closed":
			k := issueKey(&b)
			if visited[k] {
				continue // cycle: leave the node as a leaf
			}
			visited[k] = true
			child, err := e.fillNode(&b, visited, read, budget)
			if err != nil {
				return nil, err
			}
			node.Blocks[i] = *child
		}
	}
	return node, nil
}

// urlArguments counts the URL placeholders a prompt template references
// and how many of them this dispatch fills. The count is textual on
// purpose: what matters is whether the prompt asks for a URL at all and
// whether any arrived — not which action asked, which would make the
// engine duplicate the decision table's kinds
// (§forgejo/decisions/transition-table).
//
// A prompt that asks for a URL and receives none renders as a command
// with no argument: the persona is handed "/issue-implementer " and Pi
// raises nothing over it, which is the silent half of #121. Failing the
// dispatch is the loud alternative, and unlike a load-time rule it costs
// no deployment whose config is not yet fixed (§forgejo/config/canned-prompts).
func urlArguments(prompt string, p Placeholders) (referenced, filled int) {
	for _, u := range []struct {
		field string
		value string
	}{
		{".IssueURL", p.IssueURL},
		{".PRURL", p.PRURL},
	} {
		// Matched on the field name rather than one spelling of the
		// reference, so "{{ .IssueURL }}" counts as readily as "{{.IssueURL}}".
		if strings.Contains(prompt, u.field) {
			referenced++
			if u.value != "" {
				filled++
			}
		}
	}
	return referenced, filled
}

// taskSubject is the title of the object the state carries — the pull
// request where one is present, the issue otherwise, so a dispatch that
// carries both names the object its URL points at
// (§forgejo/webhook/the-pipeline).
func taskSubject(st State) string {
	switch {
	case st.PR != nil:
		return st.PR.Title
	case st.Issue != nil:
		return st.Issue.Title
	}
	return ""
}

// taskURL is the dispatch's reference link: the pull request's HTML URL
// when the state carries one, the issue's otherwise, and empty where
// neither is there — the engine invents no link. The URL-placeholder
// refusal above guards the prompt, not this field, and is unaffected
// (§forgejo/config/canned-prompts).
func taskURL(st State) string {
	switch {
	case st.PR != nil:
		return st.PR.HTMLURL
	case st.Issue != nil:
		return st.Issue.HTMLURL
	}
	return ""
}

// taskTitle composes the dispatched task's human-readable name — the
// dispatch's verb, the subject's title where the state carries one,
// and the `repo#number` reference — in the one helper every dispatch
// path goes through, so a queue system's row reads the same whichever
// object or lens dispatched, e.g. "Review: Make everything awesome
// and pink (o/r#1337)" (§forgejo/webhook/the-pipeline). The verb
// names the dispatch: the action's own verb for a singleton, the
// action with its subject for a fan-out ("Review as lens-a"). The
// title is never elided: a long one runs to its full length and the
// queue system's container cuts off the overflow (#252).
func taskTitle(verb string, ev Event, st State) string {
	ref := fmt.Sprintf("%s#%d", ev.Repo, ev.Number)
	if subject := taskSubject(st); subject != "" {
		return fmt.Sprintf("%s: %s (%s)", verb, subject, ref)
	}
	return fmt.Sprintf("%s (%s)", verb, ref)
}

// dispatchVerb is the title verb of one dispatch: the action's verb,
// capitalised, with the fan-out's subject named alongside it where
// there is one — "Implement" for a singleton, "Review as lens-a" for
// a lens (§forgejo/webhook/the-pipeline).
func dispatchVerb(action Action, subject string) string {
	verb := string(action)
	if r := []rune(verb); len(r) > 0 {
		verb = string(unicode.ToUpper(r[0])) + string(r[1:])
	}
	if subject != "" {
		verb += " as " + subject
	}
	return verb
}

// dispatch fills the action's canned prompt and enqueues the task
// through dispatchPrompt with no subject — the singleton shape
// (§forgejo/webhook/the-pipeline). The landed dispatch is stamped for the
// re-fire bound naming the action it landed for: only a state-governed
// row consults a stamp, and only its own action's stamp, so a dispatch
// can pace the same action's re-fire and never another's
// (§forgejo/decisions/loop-prevention,
// §forgejo/reconciliation/the-state-is-the-watermark).
func (e *Engine) dispatch(ev Event, st State, action Action) error {
	pc, err := e.cfg.PromptFor(action)
	if err != nil {
		return err
	}
	rev := digestFor(action, ev, st)
	if err := e.dispatchPrompt(ev, st, *pc, "", action, rev); err != nil {
		return err
	}
	// Stamp the landed dispatch for the re-fire bound, naming the action
	// that landed. Only a state-governed row consults the stamp, so a
	// gated dispatch's stamp is inert for the gated rows themselves; it
	// can only pace the same action's state-governed re-fire at this
	// revision, which is what keeps one revision one dispatch when an
	// event and the sweep arrive at it together
	// (§forgejo/decisions/loop-prevention,
	// §forgejo/reconciliation/the-state-is-the-watermark).
	e.stampReFire(ev.KeyOf(), action, "", rev)
	// A gated decompose is the forest's own dispatch as much as the
	// object's: its stamp rides on the forest's key, so the run the
	// sweep landed spaces a comment's arrival and the run a comment
	// landed spaces the next one — whichever carrier landed it, the
	// stamp is read by either carrier's row
	// (§forgejo/decisions/loop-prevention, s-git/maitred#280,
	// s-git/maitred#319).
	if action == ActionDecompose && !unarmedDigestGate(st.ForestGate) {
		e.stampReFire(ForestKey(st.ForestGate.RootRepo, st.ForestGate.RootNumber), action, "", rev)
	}
	return nil
}

// reFireSlot names the pair a re-fire stamp occupies. The bound paces
// one unchanged `(action, revision)`, so a key holds one slot per
// action — and per subject of a fan-out, whose dispatches share an
// action but each carry their subject's own digest, exactly as the
// task's dedup key does (§forgejo/decisions/loop-prevention,
// §forgejo/webhook/the-pipeline,
// §forgejo/reconciliation/the-state-is-the-watermark). Where two
// state-governed actions coexist at one revision — a conflicted
// approved head holds `merge-or-wait` and the sweep's `rebase` — each
// landing paces its own re-fire and erases no sibling's.
type reFireSlot struct {
	key     Key
	action  Action
	subject string
}

// reFireStamp is one landed dispatch the engine remembers for the
// re-fire bound: the revision it landed at and the moment it landed.
// The slot names the action, so a dispatch of one action never holds a
// different action's state-governed row off, and a hold-off naming a
// re-fire that never happened would be a lie
// (§forgejo/decisions/loop-prevention).
type reFireStamp struct {
	revision string
	at       time.Time
}

// boundReFire applies the re-fire bound to Decide's answer: a
// state-governed dispatch the engine landed at this revision inside one
// reconcile interval becomes a hold-off naming the bound, whichever
// path brought the event (§forgejo/decisions/loop-prevention,
// §forgejo/reconciliation/the-state-is-the-watermark). The stamp it
// consults is the one this action's own dispatch — this subject's own
// dispatch, for a fan-out — left, so an unrelated dispatch at the same
// revision bounds nothing here. A revision-gated decision consults
// nothing: the bound exists to pace the rows the watermark does not
// gate. Memory answers first and the durable fire instant answers where
// memory is empty, so a store that cannot be read narrows the re-fire
// instead of switching the bound off; a revision with no stamp anywhere
// is a first dispatch, which is never touched. A fan-out whose every
// lens is spaced becomes one hold-off naming the bound; a fan-out with
// an unspaced lens among them keeps that lens and names the spaced ones.
func (e *Engine) boundReFire(key Key, ev Event, st State, w *Watermark, d Decision) Decision {
	if !d.Dispatched {
		return d
	}
	if len(d.Lenses) > 0 {
		kept := make([]LensDispatch, 0, len(d.Lenses))
		var spaced []string
		for _, ld := range d.Lenses {
			if ld.StateGoverned && e.reFiredRecently(key, ActionReview, ld.Lens, ld.Revision, w) {
				spaced = append(spaced, ld.Lens)
				continue
			}
			kept = append(kept, ld)
		}
		if len(kept) == 0 {
			refs := make([]string, 0, len(d.Lenses))
			for _, ld := range d.Lenses {
				// The bound's hold-off names the facts behind each spaced
				// lens's digest, as the guard's hold-off and the
				// singleton's do — bare hex is not a value an operator
				// can read off the forge (§forgejo/observability/the-decision-log).
				refs = append(refs, fmt.Sprintf("%s at %s", ld.Lens,
					quotedFacts(declaredInputFacts(ActionReview, ld.Lens, st), ld.Revision)))
			}
			return holdOffReFireBound(ActionReview, strings.Join(refs, ", "), e.cfg.ReconcileInterval)
		}
		if len(spaced) > 0 {
			d.Reason += fmt.Sprintf(" (the re-fire bound spaced %s this interval)", strings.Join(spaced, ", "))
		}
		d.Lenses = kept
		return d
	}
	if !d.StateGoverned {
		return d
	}
	// Two legs of the gated decompose row are bounded on the forest's own
	// stamp rather than on the object's (action, revision) pair, because in
	// neither does that pair bound anything: a carrier's comment, whose
	// every arrival is a new digest, and the verdict leg, which re-asks a
	// digest the row cannot move and which both carriers of one forest ask
	// at the same value. The comment leg is paced by arrival, not by what
	// moved: a comment that did move the digest is still spaced when the
	// forest's run landed inside the interval, and it loses nothing — the
	// hold-off leaves the forest's slot stale, so the next sweep's row is
	// the run that collects the fact it folded. One forest then gets one
	// run per interval whichever row or carrier lands it; every other
	// gated row is paced by the (action, revision) bound below, which is
	// where a sweep row at a moved digest lands
	// (§forgejo/decisions/loop-prevention, §forgejo/decisions/actions,
	// s-git/maitred#147, s-git/maitred#280, s-git/maitred#319).
	if d.Action == ActionDecompose && !unarmedDigestGate(st.ForestGate) &&
		(ev.Type == EventIssueCommented || atTheVerdictReFire(st.ForestGate)) &&
		e.forestRunSpaced(st.ForestGate) {
		return holdOffForestReFireBound(d.Action, st.ForestGate, e.cfg.ReconcileInterval)
	}
	rev := digestFor(d.Action, ev, st)
	if e.reFiredRecently(key, d.Action, "", rev, w) {
		return holdOffReFireBound(d.Action, quotedRevision(d.Action, ev, st, rev), e.cfg.ReconcileInterval)
	}
	return d
}

// reFiredRecently reports whether this action's own stamp for key still
// bounds a re-fire at revision: an interval spent, or a revision the
// object has moved past, bounds nothing, so the bound is a rate on one
// `(action, revision)` and never a hold-off on a dispatch the engine has
// not made (§forgejo/decisions/loop-prevention). The engine's in-memory
// stamp answers whenever it holds one, being the freshest record of the
// dispatch. Where memory is empty — the first arrival after a restart —
// the durable fire instant the watermark records beside the pair the row
// wrote answers instead: the subject's own slot for a fan-out, the main
// slot for a singleton, so a deploy, a crash-loop or an OOM kill buys no
// fan-out the interval had not already bought (§forgejo/state/watermark).
// An instant that has not arrived yet counts as
// spent: the bound may pace a re-fire, never silence a row.
func (e *Engine) reFiredRecently(key Key, action Action, subject, revision string, w *Watermark) bool {
	e.reFireMu.Lock()
	defer e.reFireMu.Unlock()
	if last, ok := e.reFires[reFireSlot{key: key, action: action, subject: subject}]; ok {
		return last.revision == revision && time.Since(last.at) < e.cfg.ReconcileInterval
	}
	if w == nil {
		return false
	}
	if subject != "" {
		// A fan-out's durable instant stands in its subject's slot, the
		// same place its guard does (§forgejo/state/watermark). The
		// main-slot test below is a singleton's question: a fan-out
		// deliberately keeps the main slot whole, so asking it of a
		// fan-out would answer false whatever the subject's slot holds
		// and the durable half of the fan-out's bound would be written
		// and never read. The subject's slot therefore answers before
		// the main slot, never behind it.
		slot, ok := w.subjectSlot(subject)
		if !ok || slot.Action != string(action) || slot.Revision != revision || slot.FiredAt == nil {
			return false
		}
		spent := time.Since(*slot.FiredAt)
		return spent >= 0 && spent < e.cfg.ReconcileInterval
	}
	if w.FiredAt == nil || w.Action != string(action) || w.Revision != revision {
		return false
	}
	// The durable instant is a wall clock, the monotonic reading being lost
	// when the slot was marshalled, so a boot-time correction — or a store
	// restored from a host whose clock ran ahead — can hand it an instant
	// that has not arrived yet. Such a stamp is an expired one, the answer a
	// missing stamp already gives: read as unspent it would hold every
	// state-governed row on this key off until the clock caught up, outliving
	// every restart taken meanwhile, which is an action falling silent at a
	// digest it cannot move — the case s-git/maitred#259 exists to rule out.
	// The memory stamp above is paced by the monotonic clock and cannot be
	// read this way (§forgejo/state/watermark,
	// §forgejo/decisions/loop-prevention).
	spent := time.Since(*w.FiredAt)
	return spent >= 0 && spent < e.cfg.ReconcileInterval
}

// forestRunSpaced answers the forest's own re-fire question: has this
// forest's gated decompose landed inside one reconcile interval, at any
// revision? A forest's decompose row is bounded on the forest's stamp
// rather than the (action, revision) pair's wherever that pair would
// bound nothing: a carrier's comment, whose every arrival is a new
// digest, and the verdict's re-fire, which both carriers of one forest
// ask at one value. The stamp lives in memory alone: where the object
// key's bound has a durable half in the watermark's fire instant, the
// forest's slot carries its digest and no instant at all, so a restart
// buys one comment-path dispatch per forest with no interval spent, and
// the sweep stays what recovers (§forgejo/state/watermark,
// §forgejo/decisions/loop-prevention, s-git/maitred#280, s-git/maitred#319).
//
// The pace is a rate, not a lock. HandleEvent serialises a decide-and-
// dispatch span under the event's own object key, so this check and the
// stamp dispatch writes for the forest share no lock across carriers:
// two comments arriving on a forest's root and tracker at the same
// moment can both read an unspent slot, and the forest can be cured
// twice for that interval. The same holds of the digest gate's own
// comparison, which this repository has always absorbed; the bound
// stays a constant bound per interval, and the sweep the backstop.
func (e *Engine) forestRunSpaced(g *ForestDigestGate) bool {
	e.reFireMu.Lock()
	defer e.reFireMu.Unlock()
	last, ok := e.reFires[reFireSlot{key: ForestKey(g.RootRepo, g.RootNumber), action: ActionDecompose}]
	return ok && time.Since(last.at) < e.cfg.ReconcileInterval
}

// stampReFire records a landed singleton dispatch for the bound. A
// revision the object has moved past is a new revision, so the stamp is
// replaced rather than kept: the bound is one per unchanged
// `(action, revision)`, never a hold-off on a dispatch the engine has not
// made.
func (e *Engine) stampReFire(key Key, action Action, subject, revision string) {
	e.stampReFireAt(key, action, subject, revision, time.Now())
}

// stampReFireAt records the stamp at a given moment; the tests
// that need an interval spent use it rather than waiting one out.
func (e *Engine) stampReFireAt(key Key, action Action, subject, revision string, at time.Time) {
	e.reFireMu.Lock()
	defer e.reFireMu.Unlock()
	e.reFires[reFireSlot{key: key, action: action, subject: subject}] = reFireStamp{revision: revision, at: at}
}

// dispatchPrompt is the one dispatch pipeline: it fills the canned
// prompt, refuses an invocation that names no object, and enqueues
// the task with the dedup key of the dispatch identity — the key's
// repo, kind, and number, the action, the subject where the dispatch
// names one (a fan-out lens's identity), and the revision — so a
// queue system with de-duplication (hotelier's dedup_key) squelches a
// re-dispatch of the same (action, subject, revision) while the first
// task is still pending (§forgejo/webhook/the-pipeline,
// §forgejo/decisions/review-lenses). The subject is what keeps one
// lens's task from squelching a sibling's at the same revision; the
// singleton path carries none. The key carries the repo verbatim
// (slash retained — it is opaque to the queue system), so two
// distinct repos never produce the same key. The task ID, by
// contrast, keeps its "-"-replaced repo: there the ambiguity is only
// a traceability concern. The prompt contract, the URL-placeholder
// refusal, and the task shape all live here, so the singleton and
// the fan-out cannot drift apart (§forgejo/config/canned-prompts).
func (e *Engine) dispatchPrompt(ev Event, st State, pc PromptConfig, subject string, action Action, rev string) error {
	p := Placeholders{
		Repo:   ev.Repo,
		Kind:   string(ev.Kind),
		Number: ev.Number,
		Sender: ev.Sender,
		Action: string(action),
	}
	if st.Issue != nil {
		p.IssueURL = st.Issue.HTMLURL
	}
	if st.PR != nil {
		p.PRURL = st.PR.HTMLURL
	}
	prompt, err := pc.Render(p)
	if err != nil {
		return err
	}
	if referenced, filled := urlArguments(pc.Prompt, p); referenced > 0 && filled == 0 {
		return fmt.Errorf("dispatch %s for %s: the canned prompt references a URL placeholder but the state carries no URL — refusing to enqueue an invocation that names no object", dispatchVerb(action, subject), ev.KeyOf())
	}
	identity := string(action)
	if subject != "" {
		identity += "-" + subject
	}
	task := &queue.Task{
		ID:       fmt.Sprintf("forgejoeng-%s-%s-%d-%s-%d", strings.ReplaceAll(ev.Repo, "/", "-"), ev.Kind, ev.Number, identity, time.Now().UnixNano()),
		Prompt:   prompt,
		Persona:  pc.Identity,
		Timeout:  int(pc.Timeout.Seconds()),
		DedupKey: fmt.Sprintf("forgejoeng-%s-%s-%d-%s-%s", ev.Repo, ev.Kind, ev.Number, identity, rev),
		Title:    taskTitle(dispatchVerb(action, subject), ev, st),
		URL:      taskURL(st),
		// The tier is decided here, at the one dispatch site, from the
		// labels read now — never from anything cached between
		// schedulings (§forgejo/webhook/vip-priority).
		Priority: e.taskPriority(st),
	}
	if err := e.queue.AddTask(task); err != nil {
		// The tier is an ask, not a precondition: a vip dispatch whose
		// enqueue fails is the ordinary failure every path already
		// handles — nothing recorded, the sweep retrying
		// (§forgejo/webhook/vip-priority).
		return fmt.Errorf("enqueue %s for %s: %w", dispatchVerb(action, subject), ev.KeyOf(), err)
	}
	e.log.Info("dispatched", "key", ev.KeyOf().String(), "task", task.ID)
	return nil
}

// dispatchLenses dispatches the review fan-out's emissions for the
// event's own object: one task per lens, each carrying its own dedup
// key, then one watermark write recording a subject slot per lens that
// made it onto the queue — the main slot and the other lenses' slots
// are preserved, so a fan-out neither erases a fix-feedback dispatch
// nor a mid-flight sibling lens (§forgejo/decisions/review-lenses,
// §forgejo/state/watermark). A lens whose enqueue failed records no
// slot and the sweep retries it, exactly as a failed singleton dispatch
// retries.
func (e *Engine) dispatchLenses(key Key, w *Watermark, ev Event, st State, lenses []LensDispatch) {
	slots := w.subjectSlots()
	if slots == nil {
		slots = map[string]Slot{}
	}
	now := time.Now()
	dispatched := false
	for _, ld := range lenses {
		lens, ok := findLens(e.cfg.Reviews, ld.Lens)
		if !ok {
			// The decision emitted a lens the config does not carry —
			// impossible while Decide and the engine read the same
			// list; loud in the log if the two ever diverge.
			e.log.Error("review lens not configured", "key", key.String(), "lens", ld.Lens)
			continue
		}
		if err := e.dispatchLens(ev, st, lens, ld.Revision); err != nil {
			e.log.Error("dispatch failed", "key", key.String(), "action", string(ActionReview), "lens", ld.Lens, "error", err)
			continue
		}
		slots[ld.Lens] = Slot{Action: string(ActionReview), Revision: ld.Revision, FiredAt: &now}
		// The fan-out stamps its own re-fire, per subject: the row
		// dispatches at a digest the watermark records, so the bound is
		// what keeps one owed lens to one task per interval whichever
		// path arrived (§forgejo/decisions/loop-prevention).
		e.stampReFireAt(key, ActionReview, ld.Lens, ld.Revision, now)
		dispatched = true
	}
	if !dispatched {
		return
	}
	next := watermarkKeepSlots(w, slots)
	if err := e.store.saveLocked(key, next); err != nil {
		e.log.Error("save watermark", "key", key.String(), "error", err)
	}
}

// findLens looks a configured lens up by identity.
func findLens(lenses []ReviewLens, identity string) (ReviewLens, bool) {
	for _, l := range lenses {
		if l.Identity == identity {
			return l, true
		}
	}
	return ReviewLens{}, false
}

// watermarkAt returns a watermark whose main slot records action at
// revision, keeping the subject slots a previous fan-out wrote
// (§forgejo/state/watermark). It stamps the fire instant into the slot,
// so the re-fire bound that spaces an unchanged `(action, digest)`
// survives the engine's memory as well — a restart re-fires at the
// bound's pace rather than at once
// (§forgejo/decisions/loop-prevention).
func watermarkAt(prev *Watermark, action, revision string) Watermark {
	fired := time.Now()
	return Watermark{Action: action, Revision: revision, FiredAt: &fired, Subjects: prev.subjectSlots()}
}

// watermarkKeepSlots returns a watermark keeping prev's main slot — the
// action, the digest it dispatched at and the fire instant beside it — and
// adding/overwriting the given subject slots: the fan-out's write. The
// instant rides this write because the pair it is read with does: the re-fire
// bound keys on (action, digest) and paces on the instant recorded beside
// that pair, so a fan-out keeping the pair and dropping the instant would
// leave a slot that reads as recorded answering as though nothing had ever
// fired. The instant is copied rather than shared, the subject map being
// copied for the same reason: a write must not alias the record it was
// merged into (§forgejo/state/watermark, §forgejo/decisions/loop-prevention).
func watermarkKeepSlots(prev *Watermark, slots map[string]Slot) Watermark {
	next := Watermark{Subjects: prev.subjectSlots()}
	if prev != nil {
		next.Action = prev.Action
		next.Revision = prev.Revision
		if prev.FiredAt != nil {
			stamped := *prev.FiredAt
			next.FiredAt = &stamped
		}
	}
	if next.Subjects == nil {
		next.Subjects = map[string]Slot{}
	}
	for k, v := range slots {
		next.Subjects[k] = v
	}
	return next
}

// dispatchLens dispatches one review lens through the same
// dispatchPrompt as the singleton paths, with the lens identity as
// the subject: three review tasks over one head are three tasks, not
// one squelched trio, while a re-dispatch of the same (lens,
// revision) still squelches while pending
// (§forgejo/webhook/the-pipeline, §forgejo/decisions/review-lenses).
func (e *Engine) dispatchLens(ev Event, st State, lens ReviewLens, rev string) error {
	pc := PromptConfig{Prompt: lens.Prompt, Identity: lens.Identity, Timeout: lens.Timeout}
	return e.dispatchPrompt(ev, st, pc, lens.Identity, ActionReview, rev)
}

// cascadeHoldOffReason qualifies a cascade hold-off with the roles of
// the repository holding its key. An emission names the action and the
// role it requires when the roles deny it; a hold-off must not promise
// an action those roles exclude either, so where they deny wrap-up the
// reason says so in the same wording — the hold-off helpers keep the
// two paths saying the same thing. The scope cache makes the test free
// (§forgejo/webhook/repository-roles, §forgejo/decisions/unblock-cascade).
func (e *Engine) cascadeHoldOffReason(ch CascadeHoldOff) string {
	r, err := e.repoRoles(ch.Key.Repo)
	switch {
	case err != nil:
		return ch.Reason + "; " + holdOffScopeUnknown(ch.Key.Repo, err).Reason
	case !r.any():
		return ch.Reason + "; " + holdOffOutOfRemit(ch.Key.Repo).Reason
	case !admissibleInRoles(ActionWrapUp, r):
		return ch.Reason + "; " + holdOffActionInadmissible(ActionWrapUp, ch.Key.Repo).Reason
	}
	return ch.Reason // the roles admit wrap-up: nothing to qualify
}

// dispatchCascade dispatches the entry's action for one key of the
// unblock cascade, applying the key's own watermark first, so an
// already-dispatched (action, revision) is not re-dispatched
// (§forgejo/decisions/unblock-cascade). A sync-set candidate — whose
// emission's action is sync — is dispatched through dispatchSyncSet.
// A key of another kind is refused at this line rather than read: the
// forge represents a pull request as an issue, so the issue surface
// would answer for a pull-request number with an object no caller named
// (§forgejo/client/operations). A closure hands off through the issue it
// unblocked, and the merge is the sweep's row
// (§forgejo/decisions/unblock-cascade, §forgejo/reconciliation/the-sweep).
// Admissibility is judged by the roles of the
// repository holding the key, never the repository whose closure
// rooted the cascade: implement requires the work-item role and
// wrap-up the outcomes role, so a cascade rooted at a work-item
// issue can emit wrap-up into an outcomes repository
// (§forgejo/webhook/repository-roles). An issue carrying a reserved
// label is never an implement candidate, cascade included
// (§forgejo/decisions/transition-table); the re-fetched issue
// re-checks the emission — the state wins over the graph data
// (§forgejo/decisions/unblock-cascade).
func (e *Engine) dispatchCascade(cd CascadeDispatch, sender string) (bool, error) {
	if cd.Key.Kind != KindIssue {
		return false, fmt.Errorf("cascade dispatch on %s: %w", cd.Key, errCascadeKeyKind)
	}
	if cd.Action == ActionSync {
		// A landing set's leg decides the grouping issue through the set's own
		// row, so the re-check never asks it a second time here
		// (§forgejo/decisions/sync-set).
		return false, e.dispatchSyncSet(cd, sender)
	}
	k := cd.Key
	r, err := e.repoRoles(k.Repo)
	if err != nil || !r.any() {
		// A cascade key is tested the same way as the event path, and its
		// hold-off is recorded in the decision log like any other
		// decision, wherever it is made
		// (§forgejo/webhook/repository-roles,
		// §forgejo/observability/the-decision-log).
		held := holdOffOutOfRemit(k.Repo)
		if err != nil {
			held = holdOffScopeUnknown(k.Repo, err)
		}
		ev := Event{Type: EventIssueOpened, Repo: k.Repo, Kind: k.Kind, Number: k.Number, Sender: sender}
		e.recordDecision(k, ev, State{}, held)
		return false, nil
	}
	if !admissibleInRoles(cd.Action, r) {
		ev := Event{Type: EventIssueOpened, Repo: k.Repo, Kind: k.Kind, Number: k.Number, Sender: sender}
		e.recordDecision(k, ev, State{}, holdOffActionInadmissible(cd.Action, k.Repo))
		return false, nil
	}
	owner, name := splitRepo(k.Repo)
	issue, err := e.api.GetIssue(owner, name, k.Number)
	if err != nil {
		return false, err
	}
	if issue.State != "open" {
		return false, nil // closed in the meantime: nothing to dispatch
	}
	// One state, built once: the re-check, the digest and the dispatch
	// all answer over it, the way refetch builds one state for the
	// sweep's and the event path's rows (§forgejo/webhook/re-fetch).
	st := State{Issue: issue, ForestReviewerIdentity: e.cfg.ForestReviewerIdentity}
	// The vip walk reads the issue's blocker rows for a labelled tracker
	// (§forgejo/webhook/vip-priority), and this is the one path that
	// dispatches an issue without holding them — the cascade carries
	// keys, not state — so the leg pays the one read the decision made
	// elsewhere. That read is also a declared input of the actions
	// dispatched here (§forgejo/decisions/inputs), so the leg derives the
	// digest that decides it over the state shape the re-fetch builds:
	// the blocker rows and, for the row that dispatches `implement`, the
	// delivery the same walk the re-fetch's row walks — so one state
	// reaches one digest whichever path observed it
	// (§forgejo/webhook/re-fetch, §forgejo/decisions/actions). A read
	// that fails costs this leg and not merely the tier: folding a
	// digest over a state missing a declared input would derive a value
	// no other path derives, which both mis-spaces the re-fire and leaves
	// the store holding a digest the next sweep reads as unseen state.
	// The sweep is the backstop the specification already names for a
	// delivery the cascade lost
	// (§forgejo/reconciliation/the-sweep, §forgejo/webhook/vip-priority).
	blockers, err := e.blockingRows(owner, name, k.Number)
	if err != nil {
		return false, fmt.Errorf("cascade leg: reading %s's blockers: %w", k.String(), err)
	}
	st.Blockers = blockers
	// The forest approval gate is armed on the cascade's leg exactly as
	// on the opened row and the sweep, so a member the standing approval
	// does not cover is held off naming the tracker whichever path the
	// closure arrives by (§forgejo/decisions/actions,
	// s-git/maitred#332).
	approval, err := e.forestApprovalGate(Event{Repo: k.Repo}, issue, blockers)
	if err != nil {
		return false, fmt.Errorf("cascade leg: reading %s's forest approval: %w", k.String(), err)
	}
	st.ForestApproval = approval
	if d, ok := cascadeActionFitsState(cd.Action, st); !ok {
		ev := Event{Type: EventIssueOpened, Repo: k.Repo, Kind: k.Kind, Number: k.Number, Sender: sender}
		e.recordDecision(k, ev, st, d)
		return false, nil
	}
	w, err := e.store.Load(k)
	if err != nil {
		e.log.Warn("load watermark (continuing without)", "key", k.String(), "error", err)
		w = nil
	}
	// A newly unblocked issue is dispatched `implement` under the same
	// conditions as an opened one (§forgejo/decisions/transition-table),
	// and one of them is that no pull request already delivers it. The
	// rows the walk read cannot say so — a delivery is never a node in
	// the graph (s-git/maitred#211) — so the leg asks the delivery
	// relation, and where it answers, the merge waits on the sweep as it
	// does for any read the cascade could not pay for.
	if cd.Action == ActionImplement {
		if err := e.issueDelivery(&st, k.Repo); err != nil {
			return false, fmt.Errorf("cascade leg: reading %s's delivery: %w", k.String(), err)
		}
		if len(st.ConnectedPRs) > 0 {
			ev := Event{Type: EventIssueOpened, Repo: k.Repo, Kind: KindIssue, Number: k.Number, Sender: sender}
			e.recordDecision(k, ev, st, deliveryHoldOff(st))
			return false, nil
		}
	}
	// The cascade's watermark records the emitted action's declared
	// digest, derived over the state the action's declaration names. A
	// sync-set candidate never reaches this line: dispatchCascade hands
	// it to dispatchSyncSet, which reads the set before deriving
	// anything, so the state built here carries exactly the object
	// these actions read (§forgejo/decisions/actions,
	// §forgejo/decisions/unblock-cascade).
	rev := digestFor(cd.Action, Event{}, st)
	if alreadyDispatched(w, cd.Action, rev) {
		return false, nil
	}
	ev := Event{Type: EventIssueOpened, Repo: k.Repo, Kind: KindIssue, Number: k.Number, Sender: sender}
	if err := e.dispatch(ev, st, cd.Action); err != nil {
		return false, err
	}
	return true, e.store.Save(k, watermarkAt(w, string(cd.Action), rev))
}

// dispatchSyncSet dispatches the sync-set candidate the cascade walk
// or the approval path emitted: the grouping issue's own watermark
// applies at the set's declared digest, and the re-fetched set state is
// decided through the same pure row the sweep takes — an unready set
// stays silent, its hold-off at home only in the decision log and
// nothing enqueued (§forgejo/decisions/sync-set). Admissibility is
// judged by the roles of the repository holding the grouping issue:
// sync requires the outcomes role, so a candidate emitted from a
// work-item repository lands its decision in the outcomes repository
// the set belongs to (§forgejo/webhook/repository-roles).
func (e *Engine) dispatchSyncSet(cd CascadeDispatch, sender string) error {
	k := cd.Key
	ev := Event{Type: EventReconcile, Repo: k.Repo, Kind: KindIssue, Number: k.Number, Sender: sender}
	r, err := e.repoRoles(k.Repo)
	if err != nil || !r.any() {
		held := holdOffOutOfRemit(k.Repo)
		if err != nil {
			held = holdOffScopeUnknown(k.Repo, err)
		}
		e.recordDecision(k, ev, State{}, held)
		return nil
	}
	if !admissibleInRoles(ActionSync, r) {
		e.recordDecision(k, ev, State{}, holdOffActionInadmissible(ActionSync, k.Repo))
		return nil
	}
	owner, name := splitRepo(k.Repo)
	issue, err := e.api.GetIssue(owner, name, k.Number)
	if err != nil {
		return err
	}
	if issue.State != "open" {
		return nil // closed in the meantime: the set resolved itself
	}
	if !hasLabel(issue, LabelSync) {
		// No longer a sync issue: only the decomposer retires sets,
		// and it deletes rather than closes — nothing to dispatch.
		return nil
	}
	blockers, err := e.blockingRows(owner, name, k.Number)
	if err != nil {
		return err
	}
	members, err := e.syncMembers(blockers)
	if err != nil {
		return err
	}
	w, err := e.store.Load(k)
	if err != nil {
		e.log.Warn("load watermark (continuing without)", "key", k.String(), "error", err)
		w = nil
	}
	st := State{Issue: issue, Blockers: blockers, SyncMembers: members, ReviewLenses: e.cfg.Reviews}
	d := Decide(ev, st, w)
	if !d.Dispatched {
		// Unready, or already dispatched at this set state: silent on
		// the wire, one line in the decision log
		// (§forgejo/decisions/sync-set).
		e.recordDecision(k, ev, st, d)
		return nil
	}
	if d.Action != ActionSync {
		// The candidate decided a different row — a mislabelled
		// grouping issue (sync alongside outcome or ideation) takes
		// the rows that dispatch at a recorded digest first. The
		// sibling cascade guard holds
		// the same line: record the fork and enqueue nothing, so the
		// queue and the decision log cannot disagree — the grouping
		// issue's own sweep row decides its non-sync label
		// (§forgejo/decisions/sync-set).
		forked := holdOff(fmt.Sprintf("sync-set candidate against %s decided %s, not sync; nothing enqueued — the grouping issue's own row decides its other labels", k.String(), d.Action))
		e.recordDecision(k, ev, st, forked)
		return nil
	}
	if err := e.dispatch(ev, st, ActionSync); err != nil {
		return err
	}
	return e.store.Save(k, watermarkAt(w, string(ActionSync), digestFor(ActionSync, ev, st)))
}

// loggedRevision is the revision a decision-log entry records: the
// dispatched action's declared digest for a dispatch, so the line and
// the watermark file state one value, and the object's own revision for
// a hold-off, which names no action whose declaration could be folded
// (§forgejo/observability/the-decision-log, §forgejo/state/watermark,
// s-git/maitred#259). A dispatch records that digest in its watermark,
// in its task's dedup key and in the re-fire stamp alike, so the guard,
// the pacing and the queue answer on one derivation
// (§forgejo/decisions/actions, §forgejo/webhook/the-pipeline). The
// fan-out's dispatch is no exception: its slots hold per-subject
// digests, so its line names each dispatched subject's own digest
// beside its identity — not a fold over the whole chain, which no slot,
// key or stamp would carry (§forgejo/observability/the-decision-log,
// §forgejo/decisions/review-lenses).
func loggedRevision(d Decision, ev Event, st State) string {
	if d.Dispatched && d.Action != "" {
		if len(d.Lenses) > 0 {
			refs := make([]string, 0, len(d.Lenses))
			for _, ld := range d.Lenses {
				refs = append(refs, fmt.Sprintf("%s %s", ld.Lens, ld.Revision))
			}
			return strings.Join(refs, ", ")
		}
		return digestFor(d.Action, ev, st)
	}
	return revisionFor(ev, st)
}

// revisionFor is the object revision itself: the PR head sha for a pull
// request, the issue's updated_at for an issue, and the landing set's
// declared digest for a grouping issue whose members were read — the
// state of that set, not of the grouping issue alone
// (§forgejo/webhook/the-pipeline, §forgejo/state/watermark,
// §forgejo/decisions/sync-set). No dispatched row reaches it: every
// action records the digest of its own declaration's inputs in its
// watermark, its task's dedup key and the re-fire stamp alike, whichever
// side of the engine it was decided on (s-git/maitred#260).
func revisionFor(ev Event, st State) string {
	// The landing set's declared digest belongs to a landing set, so it
	// takes precedence only on the path that attached members to the
	// object under consideration: the sweep's row for an open issue
	// carrying the sync label. Tying the precedence to that label —
	// not merely to members having been attached — keeps a future
	// re-fetch that shares the field from silently re-typing a PR
	// row's watermark (§forgejo/decisions/sync-set).
	if ev.Kind == KindIssue && st.Issue != nil && hasLabel(st.Issue, LabelSync) && len(st.SyncMembers) > 0 {
		return digestFor(ActionSync, ev, st)
	}
	if ev.Kind == KindPR && st.PR != nil {
		return st.PR.HeadSHA
	}
	if st.Issue != nil {
		return issueRevision(st.Issue)
	}
	return ""
}

// splitRepo splits an "owner/repo" full name.
func splitRepo(full string) (owner, name string) {
	i := strings.IndexByte(full, '/')
	if i < 0 {
		return full, ""
	}
	return full[:i], full[i+1:]
}

// issueKey is the watermark key of an issue.
func issueKey(issue *Issue) Key {
	return Key{Repo: issue.Repository, Kind: KindIssue, Number: issue.Number}
}

// blockingRows is the engine's one read of the rows that block an issue,
// and no row resolving to a pull request survives it
// (§forgejo/webhook/re-fetch, §forgejo/decisions/merge-gate,
// s-git/maitred#211).
func (e *Engine) blockingRows(owner, name string, number int) ([]Issue, error) {
	rows, err := e.api.IssueDependencies(owner, name, number)
	if err != nil {
		return nil, err
	}
	return e.dropPullRequestRows(owner, name, number, rows), nil
}

// dropPullRequestRows is the engine's one answer to a pull request
// standing in a blocking-edge listing, read from either end of the edge.
// `blocks` means *cannot proceed while this is open*, and a delivery is
// neither something a work item waits on nor a work item waiting on one,
// so a pull request is never a node in the graph. Nothing forbids such a
// row from existing — maitred#171 retired the authoring half, and the rows
// recorded before it stay in the forge's data — so the shape is retired by
// being unread rather than by failing the read, and every drop leaves a
// debug line naming the reference it dropped, the way every other dropped
// relation does (§forgejo/webhook/re-fetch,
// §forgejo/decisions/merge-gate, s-git/maitred#211, s-git/maitred#212).
// The rows kept are in the order the forge listed them.
func (e *Engine) dropPullRequestRows(owner, name string, number int, rows []Issue) []Issue {
	listing := owner + "/" + name
	kept := make([]Issue, 0, len(rows))
	for i := range rows {
		if !rows[i].IsPull {
			kept = append(kept, rows[i])
			continue
		}
		e.log.Debug("dropping a pull-request row from a blocker listing",
			"listing", listing+"#"+strconv.Itoa(number),
			"dropped", rowRepository(&rows[i], listing)+"#"+strconv.Itoa(rows[i].Number))
	}
	return kept
}

// issueDelivery reads the pull request delivering State.Issue — the one
// walk of the delivery relation every reader walks — and records it as the
// issue's connected pull request. The walk answers *delivers nothing* with
// no error where the repository holds no open pull request auto-closing
// the issue, or cannot be asked at all, and the field stays empty for
// those answers as it does for no delivery (§forgejo/decisions/sync-set,
// §forgejo/decisions/actions, s-git/maitred#211).
func (e *Engine) issueDelivery(st *State, repo string) error {
	pr, err := e.deliveryFor(st.Issue, repo, map[string][]PullRequest{})
	if err != nil {
		return err
	}
	if pr != nil {
		st.ConnectedPRs = append(st.ConnectedPRs, *pr)
	}
	return nil
}

// readsDelivery reports whether one re-fetch's path has a row that
// dispatches implement — the opened row and the sweep's current-state row,
// the only two rows §forgejo/decisions/transition-table gives `implement`
// and no digest of any other row folds the connected pull requests. The
// cascade's issue leg is the third such row; it asks the question itself.
// Reading the relation where no row asks it would cost a listing for a
// fact nothing consults (§forgejo/webhook/re-fetch, s-git/maitred#211).
// It is the same set of paths the forest approval gate arms on, for the
// same reason: where no row dispatches `implement`, there is no member for
// the standing to hold off (s-git/maitred#332).
func readsDelivery(t EventType) bool {
	return t == EventIssueOpened || t == EventReconcile
}

// issueNodes projects issues onto blocker-graph nodes.
func issueNodes(issues []Issue) []IssueNode {
	nodes := make([]IssueNode, len(issues))
	for i := range issues {
		nodes[i].Issue = issues[i]
	}
	return nodes
}

// Handler serves the organisation's all-events webhook at WebhookPath
// (§forgejo/webhook/the-route).
type Handler struct {
	engine *Engine
	secret []byte
	log    *slog.Logger
}

// NewHandler creates the webhook handler for the engine, verifying
// deliveries against the shared secret.
func NewHandler(engine *Engine, secret string, logger *slog.Logger) *Handler {
	if logger == nil {
		logger = slog.Default()
	}
	return &Handler{engine: engine, secret: []byte(secret), log: logger}
}

// ServeHTTP implements the pipeline (§forgejo/webhook/the-pipeline):
// verify, filter, re-fetch-then-decide (in the engine), acknowledge.
func (h *Handler) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}

	r.Body = http.MaxBytesReader(w, r.Body, maxWebhookBodySize)
	body, err := io.ReadAll(r.Body)
	if err != nil {
		var maxBytesErr *http.MaxBytesError
		if errors.As(err, &maxBytesErr) {
			http.Error(w, "request body too large", http.StatusRequestEntityTooLarge)
			return
		}
		http.Error(w, "failed to read body", http.StatusBadRequest)
		return
	}
	defer r.Body.Close()

	if !verifySignature(h.secret, body, r.Header.Get(HeaderSignature)) {
		h.log.Error("rejected delivery with invalid signature")
		http.Error(w, "invalid signature", http.StatusUnauthorized)
		return
	}

	var p wireEvent
	if err := json.Unmarshal(body, &p); err != nil {
		// A signed but unparseable body is not an event we can act on;
		// acknowledge and move on.
		h.log.Warn("unparseable payload", "error", err)
		w.WriteHeader(http.StatusNoContent)
		return
	}

	ev, ok := mapEvent(r.Header.Get(HeaderEventType), p)
	if !ok {
		w.WriteHeader(http.StatusNoContent)
		return
	}

	h.engine.HandleEvent(ev)
	w.WriteHeader(http.StatusNoContent)
}

// verifySignature reports whether sig is the hex-encoded HMAC-SHA256 of
// body under secret — the format Forgejo sends in X-Forgejo-Signature
// (§forgejo/webhook/the-pipeline).
func verifySignature(secret, body []byte, sig string) bool {
	if len(secret) == 0 || sig == "" {
		return false
	}
	mac := hmac.New(sha256.New, secret)
	mac.Write(body)
	want := hex.EncodeToString(mac.Sum(nil))
	return subtle.ConstantTimeCompare([]byte(want), []byte(sig)) == 1
}

// wireEvent is the slim payload the engine reads from a Forgejo
// all-events delivery (§forgejo/webhook/event-mapping).
type wireEvent struct {
	Action     string `json:"action"`
	Repository struct {
		FullName string `json:"full_name"`
	} `json:"repository"`
	Issue struct {
		Number int `json:"number"`
	} `json:"issue"`
	PullRequest struct {
		Number int `json:"number"`
	} `json:"pull_request"`
	Sender struct {
		Login string `json:"login"`
	} `json:"sender"`
}

// mapEvent maps a delivery (the X-Forgejo-Event-Type header and the
// payload) to a decision event, or (Event{}, false) when the delivery is
// cheaply ignored (§forgejo/webhook/event-mapping). A pull_request
// delivery with action closed is mapped to EventPRClosed; the re-fetch
// refines it to EventPRMerged when the PR is merged
// (§forgejo/webhook/re-fetch).
func mapEvent(eventType string, p wireEvent) (Event, bool) {
	repo := p.Repository.FullName
	sender := p.Sender.Login
	issue := func(typ EventType) (Event, bool) {
		if repo == "" || p.Issue.Number == 0 {
			return Event{}, false
		}
		return Event{Type: typ, Repo: repo, Kind: KindIssue, Number: p.Issue.Number, Sender: sender}, true
	}
	pr := func(typ EventType) (Event, bool) {
		if repo == "" || p.PullRequest.Number == 0 {
			return Event{}, false
		}
		return Event{Type: typ, Repo: repo, Kind: KindPR, Number: p.PullRequest.Number, Sender: sender}, true
	}

	switch eventType {
	case "issues":
		switch p.Action {
		case "opened":
			return issue(EventIssueOpened)
		case "edited":
			return issue(EventIssueEdited)
		case "closed":
			return issue(EventIssueClosed)
		}
	case "issue_label":
		if p.Action == "label_updated" || p.Action == "label_cleared" {
			return issue(EventIssueLabelsChanged)
		}
	case "issue_comment":
		if p.Action == "created" {
			return issue(EventIssueCommented)
		}
	case "pull_request":
		switch p.Action {
		case "opened":
			return pr(EventPROpened)
		case "closed":
			return pr(EventPRClosed)
		}
	case "pull_request_sync":
		if p.Action == "synchronized" {
			return pr(EventPRSynced)
		}
	case "pull_request_review_approved", "pull_request_review_rejected", "pull_request_review_comment":
		return pr(EventPRReviewed)
	case "pull_request_comment":
		// General comments on a PR arrive as pull_request_comment,
		// distinct from issue_comment (issues only) and
		// pull_request_review_comment (inline review comments).
		if p.Action == "created" {
			return pr(EventPRCommented)
		}
	}
	return Event{}, false
}
