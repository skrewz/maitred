package forgejo

import (
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"slices"
	"sort"
	"strings"
	"time"
)

// Action is a named action the decision function can dispatch. The
// action names form the enum the engine config maps to canned prompts
// (§forgejo/decisions/actions).
type Action string

// The actions the decision function dispatches
// (§forgejo/decisions/actions).
const (
	ActionImplement Action = "implement"
	ActionReassess  Action = "reassess"
	// ActionReview is the review fan-out's dispatch name — one
	// dispatch per configured lens (§forgejo/decisions/review-lenses).
	// It is no longer a configured action: the config lists lenses
	// under `reviews:` instead of the retired `review` and `re-review`
	// singletons (§forgejo/config/review-lenses). The role tables and
	// the decision log still read the fan-out as `review`.
	ActionReview      Action = "review"
	ActionFixFeedback Action = "fix-feedback"
	ActionMergeOrWait Action = "merge-or-wait"
	ActionRebase      Action = "rebase"
	// ActionDecompose's rows on every path consult the forest's
	// actionable-state digest gate, dispatching only when the digest
	// moved, and are paced by the digest of the declaration's input set
	// like every other issue-path action
	// (§forgejo/reconciliation/the-state-is-the-watermark,
	// §forgejo/decisions/actionable-state-digest, s-git/maitred#209).
	ActionDecompose Action = "decompose"
	// ActionWrapUp is an issue-path action: its rows pace themselves on
	// the digest of their declared inputs, so the sweep's row asks the
	// same question the event path asks
	// (§forgejo/reconciliation/the-state-is-the-watermark,
	// s-git/maitred#259).
	ActionWrapUp Action = "wrap-up"
	// ActionSync is the third meta-action on outcomes repos: it
	// dispatches against a sync issue — a grouping issue whose
	// members must land together — once every member is closed or
	// stands approved at head, mergeable, and opted in with
	// agentic-sync-merge (§forgejo/decisions/sync-set). Its
	// watermark is a revision derived from the whole set.
	ActionSync Action = "sync"
	// ActionTeardownForest deletes the forest an open ideation root
	// commissioned, on the human's order through the `teardown-forest`
	// label (§forgejo/decisions/forest-teardown). Its trigger is a state
	// relation like decompose's, so its digest folds the downstream
	// edges an attached or removed edge moves — no delivery, and no
	// timestamp, need be involved (§forgejo/reconciliation/the-state-is-the-watermark,
	// s-git/maitred#259).
	ActionTeardownForest Action = "teardown-forest"
	// ActionForestReview asks a forest's tracker whether a reviewer has
	// read it: the row dispatches while the tracker carries neither
	// verdict label, whichever way its root stands, and is paced like the
	// other issue-path rows — state-governed, so a review that went
	// nowhere re-fires at the re-fire bound's pace and a forest is read
	// once per interval until a verdict lands. A tracker standing under
	// the reviewer's rejection is curation's turn, not the reviewer's:
	// the read comes again once the run that verdict woke has cleared
	// both labels (§forgejo/decisions/transition-table,
	// s-git/maitred#301, s-git/maitred#309).
	ActionForestReview Action = "forest-review"
)

// The Forgejo review states the decision function reacts to
// (§forgejo/client/operations).
const (
	ReviewApproved         = "APPROVED"
	ReviewChangesRequested = "REQUEST_CHANGES"
	ReviewComment          = "COMMENT"
	// ReviewDismissed is the state a review listing reports for a
	// review that stands dismissed — a voided verdict, never one the
	// lens gates count (§forgejo/decisions/review-lenses).
	ReviewDismissed = "DISMISSED"
)

// reviewIsDismissed reports whether a listed review stands dismissed,
// whichever way the listing says so — the boolean flag or the
// DISMISSED state (§forgejo/client/operations, §forgejo/decisions/review-lenses).
func reviewIsDismissed(r *Review) bool {
	return r.Dismissed || r.Event == ReviewDismissed
}

// neverWorkItemLabel returns the issue label that denies the
// implement and reassess actions, or "" when the issue may be an
// implement or reassess candidate. The list is a permanent taxonomy:
// each name says what the issue *is* — a root, a tracker, a grouping
// issue, a human claim — not what it is *not yet*. A transient gate
// is recognised by transientHoldOffLabel instead
// (§forgejo/decisions/transition-table,
// §forgejo/reconciliation/the-state-is-the-watermark).
func neverWorkItemLabel(labels []string) string {
	issue := &Issue{Labels: labels}
	if label := reservedLabel(issue); label != "" {
		return label
	}
	if hasLabel(issue, LabelHumanTask) {
		return LabelHumanTask
	}
	return ""
}

// transientHoldOffLabel returns the label whose presence holds the
// issue off from implement and reassess *until the label is removed*,
// as opposed to neverWorkItemLabel's permanent taxonomy of kind
// claims: the decomposer opens the gate and closes it, and once the
// label is gone the issue is an ordinary work item on every path
// (§forgejo/decisions/transition-table, s-git/maitred#125). Like
// hasLabel, names match case-insensitively.
func transientHoldOffLabel(labels []string) string {
	issue := &Issue{Labels: labels}
	if hasLabel(issue, LabelForestSeeding) {
		return LabelForestSeeding
	}
	return ""
}

// EventType identifies a Forgejo notification the engine reacts to
// (§forgejo/decisions/inputs).
type EventType string

// The event types the decision function handles
// (§forgejo/decisions/transition-table).
const (
	EventIssueOpened        EventType = "issue_opened"
	EventIssueEdited        EventType = "issue_edited"
	EventIssueLabelsChanged EventType = "issue_labels_changed"
	EventIssueCommented     EventType = "issue_commented"
	EventIssueClosed        EventType = "issue_closed"
	EventPROpened           EventType = "pr_opened"
	EventPRSynced           EventType = "pr_synced"
	EventPRReviewed         EventType = "pr_reviewed"
	EventPRMerged           EventType = "pr_merged"
	EventPRClosed           EventType = "pr_closed"
	// EventPRCommented is a general comment on a pull request — the
	// PR-side analogue of EventIssueCommented. It decides as the
	// reconciliation sweep's PR path: the re-fetched PR state decides
	// the next action (§forgejo/decisions/transition-table).
	EventPRCommented EventType = "pr_commented"
	// EventReconcile is the synthetic current-state event the
	// reconciliation sweep feeds through the same decision function
	// (§forgejo/reconciliation): for an issue it decides like
	// EventIssueOpened — the issue-path rows are each paced by the digest
	// of their declared inputs
	// (§forgejo/reconciliation/the-state-is-the-watermark) — for a pull
	// request as EventPRSynced is — except when the last activity is a
	// review: changes-requested or comment dispatches fix-feedback,
	// approved dispatches merge-or-wait
	// (§forgejo/decisions/transition-table).
	EventReconcile EventType = "reconcile"
)

// Event is a Forgejo notification: what happened, to which object, and
// who caused it (§forgejo/decisions/inputs). The event is a
// notification only; the re-fetched state is the source of truth.
type Event struct {
	Type EventType
	// Repo is the "owner/repo" of the affected object.
	Repo string
	// Kind is KindIssue or KindPR.
	Kind Kind
	// Number is the issue or pull request number.
	Number int
	// Sender is the login of the user who caused the event.
	Sender string
}

// KeyOf returns the watermark key for the event's object
// (§forgejo/state/storage).
func (e Event) KeyOf() Key {
	return Key{Repo: e.Repo, Kind: e.Kind, Number: e.Number}
}

// State is the re-fetched Forgejo state for the event's object, plus
// the graph data the unblock cascade needs
// (§forgejo/decisions/inputs). The engine re-fetches it from Forgejo
// (the source of truth) before calling Decide.
type State struct {
	// Issue is the re-fetched issue, for issue events.
	Issue *Issue
	// PR is the re-fetched pull request, for PR events.
	PR *PullRequest
	// Reviews are the PR's reviews, for PR events.
	Reviews []Review
	// Blockers are the issues that block State.Issue (re-fetched via
	// issue-dependencies), each with its own state. A row that resolves to
	// a pull request never reaches it (§forgejo/webhook/re-fetch).
	Blockers []Issue
	// ConnectedPRs is the delivery of State.Issue: the open pull request
	// of its repository whose body auto-closes it, or none. It is read
	// from the pull-request side, never inferred from a blocker row, so
	// at most one pull request stands here — the one-delivery projection
	// the landing-set read applies to its members
	// (§forgejo/decisions/actions, s-git/maitred#211).
	ConnectedPRs []PullRequest
	// ConnectedIssues are the issues connected to a pull request — those
	// its body auto-closes and those its blocking edges name — each with
	// its own blockers: the input to the merge gate
	// (§forgejo/decisions/merge-gate) and to the landing-set read
	// (§forgejo/decisions/sync-set). Read for PR reviewed, PR commented
	// and the sweep's synthetic PR event —
	// every path that can dispatch a merge; empty when neither relation
	// connects an issue.
	ConnectedIssues []ConnectedIssue
	// SyncMembers are the blocking issues of the sync issue in
	// State.Issue, each with the state of its delivering PR: the sync
	// predicate's input, fetched when the issue under consideration
	// carries the sync label (§forgejo/decisions/sync-set).
	SyncMembers []SyncMember
	// ImplementerIdentity is the configured login of the identity that
	// implements work and fixes review feedback
	// (§forgejo/config/implementer-identity). It is a declared
	// configuration input the engine passes verbatim from its config,
	// not fetched state; when empty the fix-feedback ownership gate is
	// inert (§forgejo/decisions/inputs, §forgejo/decisions/loop-prevention,
	// s-git/maitred#143).
	ImplementerIdentity string
	// DecomposerIdentity is the configured login of the identity that
	// composes forests (§forgejo/config/decomposer-identity). Like
	// ImplementerIdentity it is a declared configuration input the
	// engine passes verbatim from its config, not fetched state. It is
	// read by one row alone: a comment on an open `ideation` root is
	// held off only when its author is this identity, so the
	// decomposer's own clarifying question does not re-trigger itself
	// while any other author's comment re-cures the root
	// (§forgejo/decisions/loop-prevention, s-git/maitred#147). When
	// empty the guard is inert, like the ownership gate above.
	DecomposerIdentity string
	// ForestReviewerIdentity is the configured login of the identity
	// that reviews forests (§forgejo/config/forest-reviewer-identity).
	// Like the identities beside it it is a declared configuration
	// input the engine passes verbatim from its config, not fetched
	// state; the forest-review row dispatches under it and names it
	// (s-git/maitred#301).
	ForestReviewerIdentity string
	// ReviewLenses is the configured ordered list of review lenses
	// (§forgejo/config/review-lenses). Like ImplementerIdentity it is
	// a declared configuration input the engine passes verbatim from
	// its config, not fetched state. The review fan-out dispatches
	// exactly the lenses with no undismissed approval at the current
	// head, and the review-following gates (fix-feedback,
	// merge-or-wait, the sync-set member test) are decided per lens
	// (§forgejo/decisions/review-lenses).
	ReviewLenses []ReviewLens
	// Comments are the issue's comments as the re-fetch found them, read
	// wherever a row derives reassess's digest — the three activity paths
	// (§forgejo/webhook/re-fetch, s-git/maitred#262). Every author is
	// carried; commentCountsAsInput is whose comments count.
	Comments []Comment
	// EngineAccount is the login `engine_account` names
	// (§forgejo/config/engine-account), passed verbatim on the state like
	// the identities beside it, for readers that apply the exclusion
	// commentCountsAsInput states (s-git/maitred#262).
	EngineAccount string
	// CascadeRoot is the closed issue the unblock cascade walks from,
	// read for close events: the graph the invalidation map's close entry
	// is resolved over (§forgejo/decisions/invalidation-map).
	CascadeRoot *IssueNode
	// Blocked is what the issue under consideration blocks: its
	// downstream edges. Fetched only for a root under a teardown order,
	// where it is the emptiness test — a root blocking nothing but a
	// spared tracker has no forest left to delete
	// (§forgejo/decisions/forest-teardown).
	Blocked []Issue
	// ForestGate is what the re-fetch observed of the forest whose
	// decompose row this decision considers, assembled exactly when the
	// issue under consideration can reach a digest-gated decompose row
	// (§forgejo/decisions/actionable-state-digest,
	// §forgejo/reconciliation/the-state-is-the-watermark, s-git/maitred#209).
	// Nil exactly when the gate is unarmed for this issue: no gated row
	// is reachable (the issue is closed, under a teardown order, or a
	// kind conflict the sweep holds off before any decompose row; on
	// the event path a kind-conflicting root does still reach its root
	// row, which there is paced by the declared digest alone). While
	// armed, the forest's digest answers the row on every path, so all
	// paths give the same answer for this action.
	ForestGate *ForestDigestGate
	// ForestApproval is what the re-fetch observed of the forest
	// claiming the issue under consideration, assembled exactly where
	// an `implement` row can reach an issue a forest claims: the
	// standing of its tracker's verdict and the coverage record the
	// standing approval left beside the forest's digest
	// (§forgejo/decisions/actions, §forgejo/state/forest-digest,
	// s-git/maitred#332). Nil exactly when no forest claims the issue
	// for this row: no `ideation` root among its blockers, the issue is
	// no work item (a kind label, `human-task`, `forest-seeding` or a
	// teardown order answers the row before the gate), the gating root
	// stands under the teardown order, the root blocks no open tracker
	// for a verdict to stand on, or the path never asks the `implement`
	// row. While armed, the verdict and the record answer on every path
	// that dispatches `implement` — the opened row, the sweep and the
	// cascade's leg — so no path starts the work the others hold off.
	// The `reassess` row is not one of those paths, and asks nothing of
	// this gate: it dispatches an agent to read the issue, and whether
	// that agent starts implementation work is its prompt's question —
	// the prompt the other member of this forest rewrites
	// (s-git/maitred#332, s-puppet#420).
	ForestApproval *ForestApprovalGate
}

// ForestApprovalGate is what the re-fetch observed of the forest
// claiming one work item: the verdict standing on the forest's open
// tracker, and the coverage record — the members the last read of that
// verdict covered, read back from the forest's slot beside its digest —
// beside the reference of the member under consideration
// (§forgejo/decisions/actions, §forgejo/state/forest-digest,
// s-git/maitred#332). Whether a standing approval covers a member is a
// fact about the graph and never about clocks: no field of this gate is
// a timestamp, and no rule reading one compares when an issue was
// touched with when a label was written. The reads belong to the
// pipeline, the answer to the predicate, keeping Decide pure: the record
// is carried here once, in the shape the slot holds it, and the
// predicate asks the one coverage question of it.
type ForestApprovalGate struct {
	// TrackerRepo and TrackerNumber name the forest's open outcome
	// tracker — the object the verdict stands on, and the name the
	// hold-off gives when the gate holds implementation work off.
	TrackerRepo   string
	TrackerNumber int
	// Approved and Unapproved state which verdict stands on that open
	// tracker, read through verdictStanding — so the approval is what
	// outranks a rejection standing beside it, the precedence the fold
	// states (§forgejo/decisions/transition-table, §forgejo/decisions/
	// actionable-state-digest, s-git/maitred#302).
	Approved   bool
	Unapproved bool
	// Member is the work item under consideration, by the reference the
	// coverage record is keyed by — the same shape the fold stamps.
	Member string
	// ApprovedMembers is the coverage record itself: the members the
	// last read that landed under an approval standing saw in the
	// forest. Absence is the answer to two different questions, and this
	// field states both — a member not in it is one the forest gained
	// since that read, and no record at all is a forest no approval has
	// ever stood over, whose members are dispatched as work items no
	// verdict speaks of, a review being no prerequisite for work to
	// start (s-git/maitred#332).
	ApprovedMembers []string
}

// coversMember is the one coverage question the gate answers: did a
// read that landed under an approval standing see this member in the
// forest (§forgejo/state/forest-digest, s-git/maitred#332)?
func (g *ForestApprovalGate) coversMember() bool {
	return slices.Contains(g.ApprovedMembers, g.Member)
}

// ForestDigestGate is what the re-fetch observed of one forest's
// actionable-state digest: the digest as it now stands with its
// per-component sub-digests, and the digest the store last observed
// with its sub-digests (§forgejo/decisions/actionable-state-digest,
// §forgejo/state/forest-digest). The decision function only compares
// them — the reads and the refresh belong to the pipeline, keeping
// Decide pure. The root names the forest: its repository and number
// key the store slot the refresh writes (§forgejo/state/forest-digest).
type ForestDigestGate struct {
	// RootRepo and RootNumber name the forest's ideation root.
	RootRepo   string
	RootNumber int
	// Current is the digest of the forest as the re-fetch found it;
	// CurrentParts its sub-digest per component
	// (§forgejo/decisions/actionable-state-digest).
	Current      string
	CurrentParts map[string]string
	// Stored is the forest slot's last observed digest; StoredParts its
	// sub-digests. Empty when the forest has never been observed.
	Stored      string
	StoredParts map[string]string
	// Unapproved states that an open tracker of the forest stands under
	// the reviewer's rejection, `unapproved-forest`, and no tracker under
	// the approval. It is a standing, not a movement — the fold reads the
	// verdict and folds it nowhere, so it answers for a forest whose
	// digest has not moved and is answered for by no digest at all
	// (§forgejo/decisions/actionable-state-digest, s-git/maitred#302).
	Unapproved bool
	// Declined states why the gate carries no observation because the
	// engine left it off on purpose: a gating root in a repository no
	// maitred role names is an exclusion, not a read that failed, and
	// asking the next sweep would decline identically. It is empty for
	// every gate that was armed, and for the unarmed ones no row
	// consults (§forgejo/webhook/repository-roles,
	// §forgejo/decisions/actionable-state-digest, s-git/maitred#261).
	Declined string
	// Approved states that an open tracker of the forest stands under
	// the approval, as this fold read it. It is what decides whether a
	// landed `forest-review` stamps the coverage record: a read covers
	// members only under an approval standing, never under a rejection
	// or under no verdict at all (§forgejo/state/forest-digest,
	// s-git/maitred#332).
	Approved bool
	// Members are the forest's member rows as this fold read them, by
	// reference; ApprovedMembers is the coverage record the slot holds —
	// the members the last approval-reading covered. The members a
	// standing approval does not cover are what the `forest-review` row
	// is owed a fresh read for (§forgejo/decisions/transition-table,
	// §forgejo/state/forest-digest, s-git/maitred#332).
	Members         []string
	ApprovedMembers []string
}

// movedComponents names the components of the forest's actionable
// state whose sub-digests differ between the two observations, in the
// fixed order foldComponents gives so the reason is deterministic, each
// named by its reporting phrase. A fold
// that gained or lost a component entirely shows as that component
// moving. A stored slot written before sub-digests existed carries no
// parts to compare against: its forest's digest moved — that much the
// overall digests say — but no component can be localised, so the
// reason names the digest as a whole and nothing else
// (§forgejo/state/forest-digest,
// §forgejo/decisions/actionable-state-digest, s-git/maitred#209).
func (g *ForestDigestGate) movedComponents() []string {
	if g.Stored != "" && len(g.StoredParts) == 0 {
		return []string{"the digest as a whole"}
	}
	var moved []string
	for _, component := range foldComponents() {
		if g.CurrentParts[component.key] != g.StoredParts[component.key] {
			moved = append(moved, component.phrase)
		}
	}
	return moved
}

// ConnectedIssue is one non-PR issue a pull request blocks, with the
// issues that block it: the input to the merge gate. The relationship
// is recorded on the blocker graph, never inferred from the PR body
// (§forgejo/webhook/re-fetch, §forgejo/decisions/merge-gate).
type ConnectedIssue struct {
	// Issue is the connected issue; its Repository may differ from
	// the PR's (cross-repo relationships).
	Issue Issue
	// Blockers are the issues that block Issue: one hop, no recursion,
	// each with its own state and repository.
	Blockers []Issue
	// SyncSets are the open sync issues this connected issue is a
	// member of — its outbound edges filtered to the grouping issues
	// carrying the sync label. Read only when the connected issue
	// carries agentic-sync-merge: the membership edges the approval
	// path emits the sync-set candidate against
	// (§forgejo/decisions/sync-set).
	SyncSets []Issue
}

// SyncMember is one member of a landing set: the member issue and
// the state of the PR that delivers it — the input to the sync
// predicate, which asks of every open member that its PR be
// mergeable and approved at its head while the issue carries
// agentic-sync-merge (§forgejo/decisions/sync-set). A member with
// several open PRs is read through its first one, the same
// projection the unblock cascade uses.
type SyncMember struct {
	Issue   Issue
	PR      *PullRequest
	Reviews []Review
}

// IssueNode is one issue in the blocker graph, as re-fetched for the
// unblock cascade (§forgejo/decisions/unblock-cascade).
type IssueNode struct {
	// Issue is the node's issue; its Repository may differ from the
	// root's (cross-repo blockers).
	Issue Issue
	// Blocks are the issues this issue blocks.
	Blocks []IssueNode
	// Blockers are the issues that block this issue.
	Blockers []IssueNode
}

// CascadeDispatch is one emission beside the object a decision is about:
// a key and the action its state calls for — implement, or wrap-up when
// the issue carries the outcome label: a tracker whose last blocker just
// closed is a tracker whose work is finished
// (§forgejo/decisions/unblock-cascade). The unblock cascade's walk is what
// produces them; a row's landing-set emission reuses the shape for the
// grouping issue it names (§forgejo/decisions/sync-set).
type CascadeDispatch struct {
	Key    Key
	Action Action
}

// CascadeHoldOff is one cascade outcome that dispatches nothing but
// belongs in the decision log: an open tracker the walk finds still
// blocked, its reason naming which blockers remain open
// (§forgejo/decisions/unblock-cascade). It carries the tracker as the
// graph showed it, so the record states the state and revision it was
// made at instead of blanking them (§forgejo/observability/the-decision-log,
// §forgejo/observability/the-dashboard-view).
type CascadeHoldOff struct {
	Key    Key
	Issue  *Issue
	Reason string
}

// Decision is the outcome of Decide: a dispatch (a named action for the
// event's own object) or a hold-off, always with a human-readable reason,
// plus the landing sets a row emitted beside its object. What a close readies
// is one entry of the invalidation map, which the pipeline resolves over the
// graph the re-fetch read (§forgejo/decisions/the-decision-function,
// §forgejo/decisions/invalidation-map, s-git/maitred#256).
type Decision struct {
	// Dispatched reports whether an action is dispatched for the
	// event's own object.
	Dispatched bool
	// Action is the named action to dispatch (meaningful when
	// Dispatched).
	Action Action
	// Reason is a human-readable explanation of the decision; it is
	// logged with every decision.
	Reason string
	// SyncSetEmissions lists the landing sets this decision emits for
	// evaluation: grouping issues beside the object delivered, each decided
	// through the set's own row (§forgejo/decisions/sync-set).
	SyncSetEmissions []CascadeDispatch
	// Lenses lists the review fan-out's dispatches for the event's own
	// object, in config order: one entry per lens whose approval is
	// outstanding at the current head (§forgejo/decisions/review-lenses).
	// Meaningful when Dispatched with Action == ActionReview; a
	// multi-emission decision is the shape SyncSetEmissions already shows.
	Lenses []LensDispatch
	// StateGoverned marks a dispatch whose row reached its answer on the
	// state, with no timestamp standing between the state and the
	// answer: the engine spaces its re-fire with the re-fire bound — one
	// per reconcile interval per key, action and digest — instead of a
	// watermark comparison. A row still gated on an object revision
	// leaves it false and consults no stamp
	// (§forgejo/reconciliation/the-state-is-the-watermark,
	// §forgejo/decisions/loop-prevention).
	StateGoverned bool
}

// LensDispatch is one emission of the review fan-out: the identity of
// the lens to dispatch, the reason its report is outstanding at the head,
// and the digest of that lens's declared inputs the dispatch is paced on
// (§forgejo/decisions/review-lenses, §forgejo/state/watermark).
type LensDispatch struct {
	// Lens is the configured lens identity to dispatch.
	Lens string
	// Reason is a human-readable explanation for this lens's dispatch.
	Reason string
	// Revision is the digest of this lens's declared inputs — the value
	// its subject slot, its task's dedup key and its re-fire stamp all
	// record (§forgejo/state/watermark, §forgejo/webhook/the-pipeline).
	Revision string
	// StateGoverned reports that the watermark already recorded this
	// lens at this digest, so the lens's re-fire is the bound's to pace
	// (§forgejo/decisions/loop-prevention).
	StateGoverned bool
}

// HoldOff reports whether the decision dispatches nothing for the
// event's own object.
func (d Decision) HoldOff() bool {
	return !d.Dispatched
}

// Decide maps an event, the re-fetched state, and the watermark to a
// decision. It is pure: no I/O — the inputs are the re-fetched state
// (Forgejo is the source of truth) and the watermark
// (§forgejo/decisions/the-decision-function).
func Decide(e Event, s State, w *Watermark) Decision {
	switch e.Type {
	case EventIssueOpened:
		return decideIssueOpened(e, s, w)
	case EventReconcile:
		if e.Kind == KindPR {
			return decidePRReconcile(e, s, w)
		}
		return decideIssueReconcile(e, s, w)
	case EventIssueEdited, EventIssueLabelsChanged, EventIssueCommented:
		return decideIssueActivity(e, s, w)
	case EventIssueClosed:
		return decideIssueClosed(s)
	case EventPROpened:
		return decidePROpened(e, s, w)
	case EventPRSynced:
		return decidePRSynced(e, s, w)
	case EventPRReviewed:
		return decidePRReviewed(e, s, w)
	case EventPRMerged:
		return decidePRMerged(s)
	case EventPRClosed:
		return holdOff("PR closed without merging; nothing to dispatch")
	case EventPRCommented:
		// A comment on a PR is the PR-side analogue of a comment on an
		// issue: something was said, re-evaluate what happens next. The
		// PR equivalent of reassess is the reconcile logic — the
		// re-fetched PR state decides the next action
		// (§forgejo/decisions/transition-table).
		if e.Kind == KindPR {
			return decidePRReconcile(e, s, w)
		}
		return holdOff(fmt.Sprintf("PR-commented event on kind %q", e.Kind))
	default:
		return holdOff(fmt.Sprintf("unhandled event type %q", e.Type))
	}
}

// decideIssueReconcile handles the reconciliation sweep's synthetic
// current-state event for an issue. Every issue-path row here is the
// row the event path takes: the same predicate, paced by the same
// digest of the declaration's input set, so the sweep and an event
// cannot answer one state two ways
// (§forgejo/reconciliation/the-state-is-the-watermark,
// s-git/maitred#259). What differs is only how a re-fire at a digest
// the watermark already records is paced, and that is the re-fire
// bound's to decide, not this function's. The `decompose` rows are the
// digest gate's: an open ideation root, and a tracker, dispatch
// decompose only when the forest's actionable-state digest
// moved since the store last observed it, on this path and on the event
// path alike (§forgejo/decisions/actionable-state-digest,
// s-git/maitred#209, s-git/maitred#319). A tracker holds decompose off
// only when there is nothing to curate — gated by no root at all, a root
// standing under the teardown order, or a forest whose every fact stands
// where the store last saw it — and the reason names that fact, so the
// decision log reads "state calls for no action", never "already
// dispatched at this revision". An issue carrying neither reserved label
// dispatches implement on the state, and an attempt that left no
// connected PR re-fires at that state once the bound's interval is spent
// (§forgejo/decisions/transition-table,
// §forgejo/reconciliation/the-state-is-the-watermark).
func decideIssueReconcile(e Event, s State, w *Watermark) Decision {
	issue := s.Issue
	if issue == nil || issue.State != "open" {
		return decideIssueOpened(e, s, w) // the same hold-offs as the event path
	}
	if hasLabel(issue, LabelSync) {
		// The sync row is tested before the other kind rows. `sync`
		// is a kind claim like `ideation` and `outcome`, and the sweep
		// is a landing set's only backstop: letting label enumeration
		// order decide which of two kind claims wins would run the
		// wrong prompt against the grouping issue — wrap-up against a
		// set that never lands, or a decompose every interval. The
		// conflict is named instead, the shape
		// already chosen for a member carrying both merge opt-ins
		// (§forgejo/decisions/sync-set).
		if other := otherKindLabel(issue); other != "" {
			return holdOffUnsatisfiedInput(fmt.Sprintf("issue %d is an open %s issue that also carries %s; two reserved kind labels claim the same issue and only the decomposer may retire one; nothing dispatched", issue.Number, LabelSync, other),
				"issue.labels")
		}
		// The sweep is the backstop for landing sets: a set that
		// changed through a delivery-less move (an edge edit, a
		// human closing a member) is found here, evaluated under the set's
		// own digest guard. The predicate answers the set question; this row
		// owns only its pacing (§forgejo/decisions/actions), and that pacing
		// is the digest of the set's declared inputs: it moves when a
		// member's pull request is approved at head or a member's opt-in
		// changes, and holds while nothing in the set moved
		// (§forgejo/decisions/sync-set, s-git/maitred#260).
		d, ready := readyAtRow(ActionSync, e, s)
		if !ready {
			return d
		}
		rev := digestFor(ActionSync, e, s)
		if alreadyDispatched(w, ActionSync, rev) {
			// The one row a digest suppresses says what the suppression
			// is: no declared fact of the set moved, not that a landing
			// was dispatched and waits (§forgejo/decisions/sync-set,
			// s-git/maitred#261).
			return holdOffInputsUnchanged(ActionSync, quotedRevision(ActionSync, e, s, rev))
		}
		return d
	}
	if hasLabel(issue, LabelIdeation) {
		if hasLabel(issue, LabelTeardownForest) {
			// The teardown row wins over the root's row: a forest being
			// deleted is never re-commissioned in the same breath
			// (§forgejo/decisions/forest-teardown). The predicate answers
			// whether the forest still stands — a member the order would
			// delete, so a spared tracker is not — which is also what ends
			// the re-firing: once nothing deletable remains, the sweep
			// stops asking. The sweep's row is state-governed pacing
			// territory (§forgejo/reconciliation/the-state-is-the-watermark).
			d, ready := readyAtRow(ActionTeardownForest, e, s)
			if !ready {
				return d
			}
			return dispatchOnDeclaredDigest(ActionTeardownForest, w, e, s, d)
		}
		// A root is decomposed even when a tracker's wrap-up would
		// also apply: decompose wins over wrap-up
		// (§forgejo/reconciliation/the-state-is-the-watermark). The digest
		// gate is this row's whole decision — the declaration's
		// predicate — the forest dispatching only when its
		// actionable-state digest moved since the store last observed
		// it (§forgejo/decisions/actionable-state-digest,
		// s-git/maitred#209). A sweep root always reaches this row with
		// the gate armed — a root whose kind labels conflict was held
		// off in the sync branch above — so a row arriving with no
		// observation is a wiring fault, and the predicate answers it
		// with the hold-off a missing digest owes
		// (§forgejo/webhook/re-fetch).
		d, ready := readyAtRow(ActionDecompose, e, s)
		if !ready {
			return d
		}
		return dispatchOnDeclaredDigest(ActionDecompose, w, e, s, d)
	}
	if hasLabel(issue, LabelOutcome) {
		// A forest is under curation while its tracker is open, so the
		// curation row asks first whatever the blocker rows hold: closing
		// the root removes it from the sweep's enumeration, and the last
		// member to close is no end to the forest's life
		// (§forgejo/reconciliation/rows-that-re-fire-at-a-digest-they-cannot-move,
		// s-git/maitred#279).
		// The decompose declaration's predicate is the whole question: no
		// gate, an open gate, or the digest comparison — one forest, one
		// answer, whichever row asks (§forgejo/decisions/actionable-state-digest).
		d, ready := readyAtRow(ActionDecompose, e, s)
		if !ready {
			// The curation row's hold-off is not a veto over the rest of
			// the tracker's rows: where the forest has nothing left to
			// curate and the tracker is fully unblocked, the close the
			// gate deferred lands this sweep. Where the curation row is
			// quiet, the forest-review row asks next — the declaration
			// whole, gate read where forestReviewReady states it — and
			// the close waits behind an owed read on every path the
			// close can arrive by (s-git/maitred#301). A tracker standing
			// under the reviewer's rejection never reaches that read:
			// where the curation row could not read the gate to answer
			// the verdict, the close that lands names the rejection it
			// lands under (§forgejo/decisions/actionable-state-digest,
			// s-git/maitred#309). Where none of the
			// three rows is ready, the curation row's reason is the one
			// worth logging — it names what the forest is waiting on.
			if review, owed := readyAtRow(ActionForestReview, e, s); owed {
				return dispatchOnDeclaredDigest(ActionForestReview, w, e, s, review)
			}
			if closed, ok := readyAtRow(ActionWrapUp, e, s); ok {
				return dispatchOnDeclaredDigest(ActionWrapUp, w, e, s, closed)
			}
			return d
		}
		return dispatchOnDeclaredDigest(ActionDecompose, w, e, s, d)
	}
	return decideIssueOpened(e, s, w)
}

// otherKindLabel returns the reserved kind label an issue carries
// besides `sync` — `ideation` first, since decompose wins over
// wrap-up wherever both apply — or "" when the issue claims exactly
// one kind (§forgejo/decisions/sync-set).
func otherKindLabel(issue *Issue) string {
	for _, label := range []string{LabelIdeation, LabelOutcome} {
		if hasLabel(issue, label) {
			return label
		}
	}
	return ""
}

// decideIssueOpened handles an issue that was opened (or the
// reconciliation sweep's synthetic current-state event): an open issue
// carrying the ideation label is a root and dispatches decompose — the
// label, not the repository and not the title, is what makes a root
// (§forgejo/decisions/transition-table); otherwise dispatch implement
// if the re-fetched issue is open, unblocked, and has no connected PR. The
// eligibility is the same on both paths, and so is the pacing: both
// compare the digest of the declaration's input set against the digest
// the watermark last recorded, and both leave a re-fire at an unchanged
// digest to the re-fire bound, so an attempt that left no connected PR
// recovers within one interval
// (§forgejo/reconciliation/the-state-is-the-watermark, s-git/maitred#259).
// Authorship is not a gate: what gates a forest member is the
// forest-seeding hold-off, and once the label is gone the member is
// an ordinary work item on every path — the sweep included, which is
// the cascade's backstop (s-git/maitred#135,
// §forgejo/decisions/transition-table).
func decideIssueOpened(e Event, s State, w *Watermark) Decision {
	issue := s.Issue
	if issue != nil && issue.State == "open" && hasLabel(issue, LabelIdeation) {
		return decideDecompose(e, issue, s, w)
	}
	d, ready := readyAtRow(ActionImplement, e, s)
	if !ready {
		return d
	}
	return dispatchOnDeclaredDigest(ActionImplement, w, e, s, d)
}

// decideIssueActivity handles an edited issue, a label change, or a
// feedback comment: on a forest's carrier the decomposer re-cures —
// attaching the label is the first trigger — and so is a comment
// (s-git/maitred#147, s-git/maitred#280). A forest has two carriers: the
// open `ideation` root, which asks this row whatever the activity was,
// and the open `outcome` tracker, which asks it of a comment alone — the
// tracker is where curation reports and where wrap-up and the operator's
// instructions land, so what is said there is weighed on arrival rather
// than one reconcile interval later, under a root that has closed or one
// that still stands (s-git/maitred#319). decideDecompose answers the
// dispatch from the forest's digest wherever the gate is armed; where it
// is unarmed — an event on a root whose kind labels conflict, an issue the
// sweep holds off as a conflict before any decompose row — the row is
// paced by its declared digest and the re-fire bound; a carrier's comment
// row is bounded per forest by the pipeline's pacing of the forest's own
// stamp, which either carrier's dispatch leaves and either carrier's row
// reads (§forgejo/decisions/loop-prevention, s-git/maitred#280,
// s-git/maitred#319). The comment row
// is author-scoped, not blanket: a comment authored by the configured
// decomposer identity holds off naming the authorship, so the
// decomposer's own question never re-triggers the forest, and the
// tracker's row fails closed when no identity is declared
// (§forgejo/decisions/loop-prevention).
// Otherwise dispatch reassess if the re-fetched issue is open and has no
// open blocker; activity on a blocked issue has nothing to reassess — the
// work is held by the blocker, so the decision holds off naming the open
// blockers. A forest member's comment is that reassess row and nothing
// more: immediacy is a property of a forest's carriers, not of every node
// in it, so the engine's noisiest thread folds as a fact the next sweep
// collects and asks no gate of its own (s-git/maitred#280).
func decideIssueActivity(e Event, s State, w *Watermark) Decision {
	issue := s.Issue
	// A tracker asks this row of a comment alone: of a tracker's own facts
	// the forest's fold carries its state and the comments its counted
	// authors wrote, so an edit or a relabel there moves no folded fact and
	// asking the gate there would read a forest that cannot have moved
	// (§forgejo/decisions/actionable-state-digest). A tracker claiming the
	// sync kind belongs to the sweep's sync row, which holds it off before
	// any decompose row and leaves the gate unarmed for it
	// (§forgejo/decisions/sync-set).
	if issue != nil && issue.State == "open" && (hasLabel(issue, LabelIdeation) ||
		(isTrackerCarrier(issue) && e.Type == EventIssueCommented)) {
		// The comment row is guarded by authorship, not blanket: the
		// decomposer's own comment on either carrier holds off silently,
		// every other author's comment reaches that carrier's row, where
		// the digest gate answers in place of the revision guard whenever
		// it is armed (§forgejo/decisions/actionable-state-digest,
		// s-git/maitred#147). One guard serves both carriers, because one
		// loop — the decomposition answering its own words — is the same
		// loop whoever wrote the thread, and the tracker's row asks that
		// guard fail-closed, so an undeclared composer holds the carrier
		// a run reports on off rather than dispatching the loop blind
		// (s-git/maitred#280). The fall-through is the carrier's row in
		// full: a root that also carries a teardown order takes the
		// teardown row, exactly as an edit does — the order is the label,
		// not the event (§forgejo/decisions/forest-teardown).
		if e.Type == EventIssueCommented && isTracker(issue) && s.DecomposerIdentity == "" {
			// The tracker is the carrier a decomposition reports on, so
			// with no composer declared the engine cannot tell its own
			// report from a human's fact and the fold would count it:
			// the row that could hear the loop fails closed on the
			// forest, and the sweep stays the recovery — the root's row
			// keeps the inert reading an unset identity has always had
			// (§forgejo/config/decomposer-identity,
			// §forgejo/decisions/loop-prevention, s-git/maitred#280).
			return holdOffUnsatisfiedInput(fmt.Sprintf("issue %d is an open %s tracker; no decomposer identity is declared: not asking the forest's gate of an unguarded authorship", issue.Number, LabelOutcome),
				"event.sender", "config.decomposer identity")
		}
		if e.Type == EventIssueCommented && s.DecomposerIdentity != "" && e.Sender == s.DecomposerIdentity {
			// The match is exact — no case folding, no substring —
			// the same rule the fix-feedback ownership gate applies
			// to the implementer identity
			// (§forgejo/config/decomposer-identity). One sentence
			// serves both carriers: among a forest's carriers there is
			// one guard, and naming which carrier asked would be a
			// second noun to keep in sync, not a second answer
			// (s-git/maitred#280).
			return holdOffUnsatisfiedInput(fmt.Sprintf("issue %d is an open carrier of a forest; comment authored by the decomposer identity %s: not re-curing on the decomposer's own words", issue.Number, e.Sender),
				"issue.comments", "event.sender")
		}
		return decideDecompose(e, issue, s, w)
	}
	// An open tracker's other activity — an edit, a label change —
	// asks the forest-review row on the event path, where the sweep is
	// not waiting an interval away: the same predicate, the same gate
	// and the same digest the sweep's tracker row answers with
	// (§forgejo/decisions/transition-table, s-git/maitred#301). The
	// condition here is routing, not eligibility: an ungated
	// tracker's edit belongs to the rows beside it, where the
	// declaration would answer with a hold-off no row asked for
	// (s-git/maitred#279).
	if issue != nil && issue.State == "open" && isTrackerCarrier(issue) && ideationGate(s.Blockers) != nil {
		d, owed := readyAtRow(ActionForestReview, e, s)
		if owed {
			return dispatchOnDeclaredDigest(ActionForestReview, w, e, s, d)
		}
		return d
	}
	d, ready := readyAtRow(ActionReassess, e, s)
	if !ready {
		return d
	}
	return dispatchOnDeclaredDigest(ActionReassess, w, e, s, d)
}

// decideDecompose is the event path's carriers' row: a root's row for
// every event that brings one here, and a tracker's row for the comment
// that asks this forest's gate (§forgejo/decisions/transition-table,
// s-git/maitred#280). Wherever the gate is armed it answers here, in
// place of any guard of its own: the gate is the same comparison the
// sweep's rows make, so both paths give the same answer for this
// action, and an edge move — which moves the digest and no delivery —
// cannot be suppressed by a watermark
// (§forgejo/reconciliation/the-state-is-the-watermark,
// §forgejo/decisions/actionable-state-digest, s-git/maitred#209).
// forestGate's doc comment is the arming rule's one statement; the
// states that reach this row with the gate unarmed are a root whose kind
// labels conflict — the sweep holds that issue off as a conflict before
// any decompose row, while its event row is paced by the digest of its
// declared inputs and the re-fire bound, one attempt per interval
// whichever path arrived (§forgejo/decisions/transition-table,
// s-git/maitred#259) — a tracker gated by no root at all, which holds off
// naming that absence, and a tracker whose root stands under the
// teardown order, whose row is the order's and not the curation's
// (§forgejo/decisions/actions, §forgejo/decisions/forest-teardown,
// s-git/maitred#279, s-git/maitred#280, s-git/maitred#319). A root is
// decomposed whatever blocks it, and a closed root holds off upstream,
// because closing it commissions the forest and the unblock cascade
// dispatches the forest members; a tracker's row is the forest's own row
// whatever the standing of the root that gates it
// (§forgejo/decisions/transition-table).
func decideDecompose(e Event, issue *Issue, s State, w *Watermark) Decision {
	// The order modifies the root's row, so only a root's row it stands
	// above: a tracker carrying it is decided as any other tracker would
	// be, exactly as the sweep's tracker row decides it
	// (§forgejo/decisions/forest-teardown, s-git/maitred#280).
	if hasLabel(issue, LabelIdeation) && hasLabel(issue, LabelTeardownForest) {
		return decideTeardown(e, issue, s, w)
	}
	d, ready := readyAtRow(ActionDecompose, e, s)
	if !ready {
		return d
	}
	// The gate's answer is the same one the sweep's rows give for this
	// forest, and the digest of the declaration's input set is what
	// paces the row on every path: an edge move moves that digest, so no
	// timestamp can suppress the re-curation the gate exists to allow
	// (§forgejo/reconciliation/the-state-is-the-watermark, s-git/maitred#209).
	return dispatchOnDeclaredDigest(ActionDecompose, w, e, s, d)
}

// decideTeardown is the event path's teardown row: an open root carrying
// the teardown label dispatches teardown-forest on the digest of the
// declaration's input set, which the downstream edges are part of — the
// same reading the sweep's row takes, so an order that arrived with no
// delivery still dispatches here
// (§forgejo/reconciliation/the-state-is-the-watermark,
// §forgejo/decisions/forest-teardown, s-git/maitred#259).
func decideTeardown(e Event, issue *Issue, s State, w *Watermark) Decision {
	d, ready := readyAtRow(ActionTeardownForest, e, s)
	if !ready {
		return d
	}
	return dispatchOnDeclaredDigest(ActionTeardownForest, w, e, s, d)
}

// isTracker reports whether the issue is an outcome tracker: the reserved
// `outcome` label makes it one, except beside `ideation`, where the issue
// is a root and decompose wins over wrap-up. This is the one reading of
// "tracker" the engine applies — the cascade's rows and the teardown's
// count both go through it, so they cannot disagree
// (§forgejo/decisions/unblock-cascade, §forgejo/decisions/forest-teardown).
func isTracker(issue *Issue) bool {
	return hasLabel(issue, LabelOutcome) && !hasLabel(issue, LabelIdeation)
}

// isTrackerCarrier reports whether the issue is a forest's tracker
// carrier: an outcome tracker claiming no sync kind — the carrier a
// comment asks on arrival, and the one whose edits and label changes
// ask the forest-review row (§forgejo/decisions/transition-table,
// s-git/maitred#280, s-git/maitred#301).
func isTrackerCarrier(issue *Issue) bool {
	return isTracker(issue) && !hasLabel(issue, LabelSync)
}

// countDeletableMembers is the teardown's emptiness test: how many of the
// issues downstream of a root the order would delete. A tracker is never
// deleted, by this order or by any walk that reaches it, so its membership
// edge is a standing edge that says nothing about whether a forest remains
// — counting it would re-fire the order on every sweep for ever. The test
// is a label test on the rows the IssueBlocks hop returns, so it holds
// only while that hop carries each blocked issue's labels
// (§forgejo/webhook/re-fetch) — a lighter projection of that hop would
// read a spared tracker as a deletable member and re-fire the order on
// every sweep (§forgejo/decisions/forest-teardown, s-git/maitred#173).
func countDeletableMembers(blocked []Issue) int {
	var remaining int
	for i := range blocked {
		if !isTracker(&blocked[i]) {
			remaining++
		}
	}
	return remaining
}

// holdOffTeardownWithoutRoot names the misapplied order: the label
// modifies the root row, so on an issue that is no root it retires
// nothing and must wake no work either. Kind labels are tested first:
// `outcome` and `human-task` say what an issue *is*, and this says what
// a label *modifies*, which is the weaker claim
// (§forgejo/decisions/forest-teardown, §forgejo/decisions/actions).
func holdOffTeardownWithoutRoot(a Action, number int) Decision {
	return holdOffUnsatisfied(a, fmt.Sprintf("issue %d carries %s without %s: the label modifies the root row and retires no work item", number, LabelTeardownForest, LabelIdeation), "issue.labels")
}

// decideIssueClosed is a close's own decision: the object that closed
// decides nothing and dispatches nothing. What the close readied beside it
// is the invalidation map's close entry, which the pipeline resolves over
// the graph the re-fetch read
// (§forgejo/decisions/unblock-cascade, §forgejo/decisions/invalidation-map).
func decideIssueClosed(s State) Decision {
	if s.Issue == nil {
		return holdOffUnreadIssueState(Action(""))
	}
	if s.Issue.State != "closed" {
		return holdOffUnsatisfiedInput(fmt.Sprintf("issue %d is %q, not closed", s.Issue.Number, s.Issue.State), "issue.state")
	}
	return holdOff(fmt.Sprintf("issue %d closed; unblock cascade", s.Issue.Number))
}

// decidePROpened handles an opened PR: dispatch review, or rebase when
// the re-fetched PR is not mergeable
// (§forgejo/decisions/transition-table).
func decidePROpened(e Event, s State, w *Watermark) Decision {
	pr := s.PR
	if pr == nil {
		return holdOffUnreadPRState(Action(""))
	}
	if !prOpen(pr) {
		return holdOffUnsatisfiedInput(fmt.Sprintf("PR %d is not open", pr.Number), "PR.state")
	}
	// Whether the PR's work is commissioned decides nothing here: the
	// open row dispatches review or rebase on the PR's own state, and a
	// forest whose gate has not opened is held off upstream, by the
	// seeding window (§forgejo/decisions/commissioning, s-git/maitred#151).
	if !pr.Mergeable {
		d, ready := readyAtRow(ActionRebase, e, s)
		if !ready {
			return d
		}
		return dispatchOnDeclaredDigest(ActionRebase, w, e, s, d)
	}
	return decideReviewFanOut(e, pr, s, w, false)
}

// decidePRSynced handles new commits on a PR (or the reconciliation
// sweep's synthetic current-state event): dispatch rebase when the
// re-fetched PR is not mergeable — on the sweep that row is
// state-governed, dispatching revision notwithstanding and bounded by the
// re-fire bound, so a rebase that died at an unmoved head recovers within
// one interval (§forgejo/reconciliation/the-state-is-the-watermark) —
// otherwise the review fan-out — the
// lenses with no undismissed review at the current head
// (§forgejo/decisions/review-lenses). A push invalidates every
// approval (stale-approval dismissal), so a sync re-fires the whole
// chain; a lens's own push does not re-fire that lens, while the
// other lenses' dispatches still go out
// (§forgejo/decisions/loop-prevention). A PR carrying the
// trigger-review label is the explicit request for an agentic review:
// the fan-out is asked for at the current revision whatever the
// per-lens sender guard would suppress — the label is a human
// request, not a lens's own push — while the revision-keyed
// per-subject watermark guard keeps the label merely present from
// re-firing (§forgejo/decisions/label-triggered-review).
// The fan-out row is owed per lens, on every path: a lens with no
// undismissed review at head is owed the dispatch — a run that went
// nowhere would otherwise strand a PR at a head it cannot move — and a
// lens whose report landed is owed none, whatever else moved
// (§forgejo/reconciliation/the-state-is-the-watermark,
// §forgejo/decisions/review-lenses, s-git/maitred#260).
func decidePRSynced(e Event, s State, w *Watermark) Decision {
	pr := s.PR
	if pr == nil {
		return holdOffUnreadPRState(Action(""))
	}
	if !prOpen(pr) {
		return holdOffUnsatisfiedInput(fmt.Sprintf("PR %d is not open", pr.Number), "PR.state")
	}
	if !pr.Mergeable {
		d, ready := readyAtRow(ActionRebase, e, s)
		if !ready {
			return d
		}
		return dispatchOnDeclaredDigest(ActionRebase, w, e, s, d)
	}
	return decideReviewFanOut(e, pr, s, w, carriesLabel(pr.Labels, LabelTriggerReview))
}

// decideReviewFanOut is the review dispatch predicate
// (§forgejo/decisions/review-lenses): the lenses to dispatch are the
// configured lenses that have reported nothing at the PR's current head.
// A lens whose report landed at head is not fanned again — that standing
// is one of the inputs this action declares, and from there the
// review-following rows own the PR. Holding that standing to the lens
// alone is what keeps a sibling's report from re-asking it
// (s-git/maitred#260). Each owed lens passes under the per-lens sender
// guard — a lens's own push does not re-fire that lens
// (§forgejo/decisions/loop-prevention) — and is paced by the digest of its
// own declared inputs, folded from that lens's side so a sibling's report
// cannot re-dispatch a lens whose task is already in flight. A digest the
// watermark records for that lens dispatches too, because a review
// dispatch that went nowhere leaves the lens's standing exactly as it was,
// and only the re-fire bound spaces the attempt
// (§forgejo/reconciliation/the-state-is-the-watermark). A lens whose report
// landed at head is re-asked only when a `trigger-review` request arrives
// at a digest the watermark does not record: the label merely present is
// not a request re-made (§forgejo/decisions/label-triggered-review). When
// every lens has reported the decision holds off naming that fact; when the
// owed lenses are all suppressed, the hold-off names them.
func decideReviewFanOut(e Event, pr *PullRequest, s State, w *Watermark, labelRequested bool) Decision {
	var dispatched []LensDispatch
	var suppressed []string
	for _, lens := range s.ReviewLenses {
		st := lensStandingAtHead(s.Reviews, lens, pr.HeadSHA)
		rev := digestForSubject(ActionReview, lens.Identity, e, s)
		guarded := alreadyDispatchedSubject(w, lens.Identity, ActionReview, rev)
		if st.reported {
			if !labelRequested {
				continue
			}
			if guarded {
				// The request arrived at a standing the engine already
				// dispatched against: nothing in the state moved, so the
				// label is merely present and no lens re-reads a head it
				// reported (§forgejo/decisions/label-triggered-review).
				suppressed = append(suppressed, fmt.Sprintf("%s (the %s request arrived at %s, the standing the engine dispatched it at)",
					lens.Identity, LabelTriggerReview,
					inputsUnchanged(quotedFacts(declaredInputFacts(ActionReview, lens.Identity, s), rev))))
				continue
			}
			dispatched = append(dispatched, LensDispatch{
				Lens:     lens.Identity,
				Revision: rev,
				Reason: fmt.Sprintf("lens %s carries the %s label's explicit request over its report at head %s",
					lens.Identity, LabelTriggerReview, pr.HeadSHA),
			})
			continue
		}
		if !labelRequested && lens.Identity == e.Sender && lensHasAnyReview(s.Reviews, lens) {
			// The per-lens sender guard, the per-lens shape of the retired
			// reviewing-author guard: a lens's own push does not re-fire
			// that lens, while the other lenses' dispatches go on. Like
			// the retired guard it speaks only when the lens has actually
			// reviewed — a push that no lens has looked at yet is reviewed
			// by everyone (§forgejo/decisions/loop-prevention).
			suppressed = append(suppressed, fmt.Sprintf("%s (its own push at head %s)", lens.Identity, pr.HeadSHA))
			continue
		}
		ld := LensDispatch{
			Lens:     lens.Identity,
			Revision: rev,
			Reason:   fmt.Sprintf("lens %s has reported nothing at head %s", lens.Identity, pr.HeadSHA),
		}
		if labelRequested {
			ld.Reason = fmt.Sprintf("lens %s is owed its report at head %s and the PR carries the %s label's request",
				lens.Identity, pr.HeadSHA, LabelTriggerReview)
		}
		if guarded {
			// A lens still owed arrives at the digest its own slot
			// already holds, since nothing that lens did moved it: the
			// state still calls for the report, so the row dispatches and
			// the re-fire bound spaces the attempt.
			ld.StateGoverned = true
			ld.Reason = refireAtInputsUnchanged(ld.Reason,
				quotedFacts(declaredInputFacts(ActionReview, lens.Identity, s), rev))
			if !lensHasAnyReview(s.Reviews, lens) {
				// No review by the lens's login has ever been seen — the
				// shape a mistyped identity produces (the lens can never
				// report, so the row re-fires at the bound's pace for as
				// long as the state stands), shared with a dispatch still
				// mid-flight. Name what the state shows so an operator can
				// tell them apart (§forgejo/config/review-lenses).
				ld.Reason += fmt.Sprintf("; no review by %s has been seen on this PR at all — if this persists, check the lens's configured identity", lens.Identity)
			}
		}
		dispatched = append(dispatched, ld)
	}
	if len(dispatched) > 0 {
		reasons := make([]string, len(dispatched))
		for i, ld := range dispatched {
			reasons[i] = ld.Reason
		}
		d := dispatch(ActionReview, fmt.Sprintf("PR %d at head %s: dispatching review lens(es) %s — %s", pr.Number, pr.HeadSHA, lensNames(dispatched), strings.Join(reasons, "; ")))
		d.Lenses = dispatched
		return d
	}
	if len(suppressed) > 0 {
		return holdOff(fmt.Sprintf("PR %d at head %s: no lens fanned — %s", pr.Number, pr.HeadSHA, strings.Join(suppressed, "; ")))
	}
	// Nothing was dispatched and nothing was suppressed, so every lens
	// holds an undismissed report at head: that is the declaration's
	// answer, and the row asks it rather than restating it
	// (§forgejo/decisions/actions). A label-requested fan-out re-asks a
	// reported lens, so it never reaches here
	// (§forgejo/decisions/label-triggered-review). Reaching this line
	// means the loop above classified every lens through the same facts
	// reviewReady reads — the same s.ReviewLenses, s.Reviews and head —
	// so the answer can only be readyNo here and the bool is agreement
	// rather than a branch. A ready answer would carry a dispatch whose
	// lens list is empty, which the pipeline routes to the singleton
	// branch outside the fan-out and its per-lens guards
	// (§forgejo/webhook/the-pipeline), so it is named here as the wiring
	// fault readyAtRow names an abstain as.
	held, ready := readyAtRow(ActionReview, e, s)
	if ready {
		return holdOff("the review declaration answered ready at the fan-out's tail, where every lens holds an undismissed report at head; a ready answer here would dispatch a review with no lenses, so this is a wiring fault")
	}
	return held
}

// lensStanding is one lens's standing against a revision.
type lensStanding struct {
	// reported is true when the lens has an undismissed review at the
	// revision.
	reported bool
	// approved is true when the lens's latest undismissed review at
	// the revision is an approval.
	approved bool
	// at is when that latest undismissed review was submitted; the zero
	// value when the lens has no undismissed review at the revision.
	at time.Time
}

// lensStandingAtHead classifies one lens against head: its latest
// undismissed review submitted at head decides its standing — an
// approval the forge has dismissed does not count, and a later
// non-approval supersedes an earlier approval by the same lens
// (§forgejo/decisions/review-lenses).
func lensStandingAtHead(reviews []Review, lens ReviewLens, head string) lensStanding {
	var st lensStanding
	var latest *Review
	for i := range reviews {
		r := &reviews[i]
		if reviewIsDismissed(r) || r.Author != lens.Identity || r.CommitID != head {
			continue
		}
		st.reported = true
		if latest == nil || r.SubmittedAt.After(latest.SubmittedAt) {
			latest = r
		}
	}
	if latest != nil {
		st.at = latest.SubmittedAt
	}
	st.approved = latest != nil && latest.Event == ReviewApproved
	return st
}

// lensHasAnyReview reports whether the lens authored any undismissed
// review of the pull request, at any revision — the standing the
// per-lens sender guard reads (§forgejo/decisions/loop-prevention).
func lensHasAnyReview(reviews []Review, lens ReviewLens) bool {
	for i := range reviews {
		if !reviewIsDismissed(&reviews[i]) && reviews[i].Author == lens.Identity {
			return true
		}
	}
	return false
}

// allLensesApproved reports whether every configured lens holds an
// undismissed approval at head — the review gate the fix-feedback,
// merge-or-wait, and landing-set rows consult before dispatching past
// the chain (§forgejo/decisions/review-lenses).
func allLensesApproved(reviews []Review, lenses []ReviewLens, head string) bool {
	for _, lens := range lenses {
		if !lensStandingAtHead(reviews, lens, head).approved {
			return false
		}
	}
	return len(lenses) > 0
}

// standingApprovalAt is the moment the chain became an approval at head:
// the latest of the standing approvals the lenses hold, so the wait is
// measured from the verdict that satisfied the gate rather than from the
// first of them. The zero value says the gate is not satisfied — some
// lens's latest undismissed review at head is not an approval — so a
// reader never ages something the chain has not approved
// (§forgejo/decisions/review-lenses).
func standingApprovalAt(reviews []Review, lenses []ReviewLens, head string) time.Time {
	var at time.Time
	for _, lens := range lenses {
		st := lensStandingAtHead(reviews, lens, head)
		if !st.approved {
			return time.Time{}
		}
		if st.at.After(at) {
			at = st.at
		}
	}
	return at
}

// nonApprovalAtHead reports whether some reviewer's latest undismissed
// review at head is not an approval, and separately whether one
// requests changes — the "the reports are not all approvals" half of
// the fix-feedback gate, split so the event path can act on a
// changes-requested alone while the sweep also reads comment reports
// (§forgejo/decisions/review-lenses, §forgejo/decisions/transition-table).
// It reads every author, not only the lenses, so a human's
// changes-requested at head keeps the fix loop the fix loop
// (§forgejo/decisions/loop-prevention). A reviewer whose approval is
// the latest of its own reviews at head clears its own earlier
// rejection, exactly as the retired single-reviewer rule did.
func nonApprovalAtHead(reviews []Review, head string) (nonApproval, changesRequested bool) {
	latest := map[string]*Review{}
	for i := range reviews {
		r := &reviews[i]
		if reviewIsDismissed(r) || r.CommitID != head {
			continue
		}
		if cur, ok := latest[r.Author]; !ok || r.SubmittedAt.After(cur.SubmittedAt) {
			latest[r.Author] = r
		}
	}
	for _, r := range latest {
		if r.Event != ReviewApproved {
			nonApproval = true
		}
		if r.Event == ReviewChangesRequested {
			changesRequested = true
		}
	}
	return nonApproval, changesRequested
}

func lensNames(ds []LensDispatch) string {
	names := make([]string, len(ds))
	for i, d := range ds {
		names[i] = d.Lens
	}
	return strings.Join(names, ", ")
}

func lensIdentities(lenses []ReviewLens) []string {
	ids := make([]string, len(lenses))
	for i, l := range lenses {
		ids[i] = l.Identity
	}
	return ids
}

// decidePRReconcile handles the reconciliation sweep's synthetic
// current-state event for a pull request: like PR synced, except that
// the sweep's re-fetch also reads the connected issues and their
// blockers, so the merge gate is fed wherever the sweep may dispatch a
// merge — and except when the chain has reported at the current head.
// The review-reading branch is per lens
// (§forgejo/decisions/review-lenses): when every lens holds an
// undismissed approval at head and no reviewer's latest undismissed
// review at head is a non-approval, the decision dispatches
// merge-or-wait — held off, naming the open blockers, when a
// connected issue has one (§forgejo/decisions/merge-gate), and held
// off, naming the missing opt-in and the connected issues, when
// the issue its body closes carries no
// agentic-auto-merge label — the pull request's own labels are no
// seat (s-git/maitred#228) — an approved PR with no
// merge opt-in waits on a human
// (§forgejo/decisions/merge-gate, s-git/maitred#179); when every
// lens has reported at head and the reports are not all approvals, it
// dispatches fix-feedback — a comment report moves the PR along on
// the sweep, triggering the implementer, not the reviewer
// (§forgejo/decisions/transition-table). While any lens has not
// reported at head, fix-feedback holds off and the synced-like
// fan-out row dispatches the outstanding lenses instead
// (§forgejo/decisions/review-lenses).
// Both fix-feedback rows sit behind the ownership gate: a PR whose
// author is not the configured implementer identity holds off
// (§forgejo/config/implementer-identity, §forgejo/decisions/loop-prevention,
// s-git/maitred#143).
// The fix-feedback row and the merge row are state-governed wherever
// they are reached: an approved PR once the work it delivers
// opts into merging — the agentic-auto-merge label on the issue its
// body closes (§forgejo/decisions/merge-gate) — its re-fire
// bounded by the engine rather than by the watermark
// (§forgejo/reconciliation/the-state-is-the-watermark,
// §forgejo/decisions/loop-prevention).
// A fix-feedback dispatch that died recovers on the next sweep the
// same way an approved auto-merge PR's merge does: the state — an
// open, mergeable PR whose chain reports feedback at head — is
// self-limiting, ending the moment the author pushes.
func decidePRReconcile(e Event, s State, w *Watermark) Decision {
	pr := s.PR
	if pr != nil && prOpen(pr) && pr.Mergeable {
		if d, ok := decideChainReported(e, s, w); ok {
			return d
		}
	}
	return decidePRSynced(e, s, w)
}

// decideChainReported routes the review-reading cluster once the chain
// has reported at head: the merge-or-wait and fix-feedback
// declarations' predicates answer whether the state calls for either,
// and the row owns only the pacing — fix-feedback's revision-keyed
// comparison on every path, merge-or-wait's being state-governed
// (§forgejo/decisions/review-lenses, §forgejo/decisions/actions).
// Whether a comment report counts towards "not all approvals" is the
// path's reading rule, derived from the event: the sweep and the
// PR-commented path trigger the implementer on a comment report,
// while the pure review-event path waits for a changes-requested
// (§forgejo/decisions/transition-table). ok is false when neither
// declaration's predicate applies — some lens has still not reported
// at head, or the comment-only chain the review-event path leaves to
// the sweep — and the caller falls through to the fan-out row, which
// names the outstanding lenses in its reason.
func decideChainReported(e Event, s State, w *Watermark) (Decision, bool) {
	pr := s.PR
	gate := prReviewGate(s.Reviews, s.ReviewLenses, pr.HeadSHA)
	if !gate.allReported {
		return Decision{}, false
	}
	if d, ans := readyTo(ActionMergeOrWait, e, s); ans != readyNotApplicable {
		if ans == readyYes {
			// An approved opted-in PR sits at a frozen head once the chain
			// reports, so the digest this row declares is a value the engine
			// cannot move: the row dispatches at a digest the watermark
			// records and leaves the pace to the re-fire bound, which is why
			// a merge run that died recovers within one interval instead of
			// stranding (§forgejo/decisions/loop-prevention,
			// §forgejo/reconciliation/the-state-is-the-watermark).
			return dispatchOnDeclaredDigest(ActionMergeOrWait, w, e, s, d), true
		}
		return d, true
	}
	d, ans := readyTo(ActionFixFeedback, e, s)
	switch ans {
	case readyNo, readyUnproven:
		return d, true
	case readyYes:
		return dispatchOnDeclaredDigest(ActionFixFeedback, w, e, s, d), true
	}
	return Decision{}, false
}

// reviewGate is the state the review-following rows read: how the
// lens chain and the other reviewers stand against the PR's head
// (§forgejo/decisions/review-lenses).
type reviewGate struct {
	// allReported is true when every configured lens has an
	// undismissed review at head — the chain has had its say.
	allReported bool
	// allApproved is true when every lens holds an undismissed
	// approval at head.
	allApproved bool
	// nonApproval is true when some reviewer's latest undismissed
	// review at head is not an approval.
	nonApproval bool
	// changesRequested is true when some reviewer's latest
	// undismissed review at head requests changes.
	changesRequested bool
	// outstanding names the lenses without an undismissed approval
	// at head.
	outstanding []string
}

func (g reviewGate) mergeFires() bool { return g.allApproved && !g.nonApproval }

// fixFires reports when the reports call for a fix: every lens has
// reported and the reports are not all approvals. sweepComments
// widens "not all approvals" to any non-approval (a comment report
// counts, the sweep triggering the implementer); the event path acts
// on a changes-requested alone, so a comment-only chain holds off
// until a verdict or the sweep (§forgejo/decisions/transition-table).
func (g reviewGate) fixFires(sweepComments bool) bool {
	if !g.allReported {
		return false
	}
	if sweepComments {
		return g.nonApproval
	}
	return g.changesRequested
}

// prReviewGate computes the gate from the PR's reviews, the
// configured lenses, and the head (§forgejo/decisions/review-lenses).
func prReviewGate(reviews []Review, lenses []ReviewLens, head string) reviewGate {
	g := reviewGate{allReported: len(lenses) > 0, allApproved: len(lenses) > 0}
	for _, lens := range lenses {
		st := lensStandingAtHead(reviews, lens, head)
		if !st.reported {
			g.allReported = false
		}
		if !st.approved {
			g.allApproved = false
			g.outstanding = append(g.outstanding, lens.Identity)
		}
	}
	g.nonApproval, g.changesRequested = nonApprovalAtHead(reviews, head)
	return g
}

// onSweep reports whether the event is the reconciliation sweep's
// synthetic current-state event. No row paces itself by the answer —
// every row asks the same predicate and is paced by the digest of the
// inputs its declaration names, whichever path arrived
// (§forgejo/reconciliation/the-state-is-the-watermark, s-git/maitred#260)
// — the helper remains where a reason line names the row that fired, as
// the decompose and teardown rows do.
func onSweep(e Event) bool {
	return e.Type == EventReconcile
}

// holdOffPRNotOwned is the fix-feedback ownership gate: the implementer
// is dispatched to fix review feedback only on PRs it owns — a PR
// authored by anyone else is that author's to fix, and dispatching the
// implementer onto it collides with a human handling their own review
// feedback (s-git/maitred#143, s-git/s-puppet#118). The gate covers
// fix-feedback alone: reviewing, reporting on, and merging a
// human-owned PR remain intended. When the implementer identity is
// unset the gate is inert — no identity is declared, so the dispatch
// proceeds as before (§forgejo/config/implementer-identity,
// §forgejo/decisions/loop-prevention). The match is exact — no case
// folding, no substring — mirroring the retired authorship guard.
func holdOffPRNotOwned(a Action, pr *PullRequest, identity string) (Decision, bool) {
	if identity == "" || pr.Author == identity {
		return Decision{}, false
	}
	return holdOffUnsatisfied(a, fmt.Sprintf("PR %d is authored by %s, not the implementer identity %s; fix-feedback is theirs to fix, not the implementer's", pr.Number, pr.Author, identity),
		"PR.author", "config.implementer identity"), true
}

// dispatchOnDeclaredDigest paces a row on either side of the engine: the
// declaration's predicate has answered that the state calls for the
// action, and the digest of the action's declared input set
// (§forgejo/decisions/actions) says whether this state is news or a state
// the engine has already reacted to. A digest the watermark does not record dispatches at
// once: some fact the predicate reads moved — including the relations
// that emit no delivery, a blocker edge attached or removed, which is
// why no issue timestamp is asked of at all here
// (§forgejo/reconciliation/the-state-is-the-watermark, s-git/maitred#259). A
// digest the watermark does record dispatches too, because no row may
// fall silent at a digest it cannot move: an attempt that landed with
// no visible effect left the state — and so the digest — exactly as it
// was, and the state still calls for the action. That leg is
// state-governed, which is to say its re-fire is the re-fire bound's to
// space, one attempt per interval, whichever path arrived
// (§forgejo/reconciliation/the-state-is-the-watermark,
// §forgejo/decisions/loop-prevention). Both legs answer the same
// question with the same value on every path: the row asks the
// declaration, and only the pacing differs.
func dispatchOnDeclaredDigest(a Action, w *Watermark, e Event, s State, d Decision) Decision {
	digest := digestFor(a, e, s)
	switch {
	case alreadyDispatched(w, a, digest):
		// Nothing the predicate reads moved, which is what "the state
		// still calls for the action" means for a relation the engine
		// has never seen move: the inputs are unchanged, not the action
		// already dispatched, and the re-fire bound is what spaces the
		// attempt (§forgejo/observability/the-decision-log,
		// s-git/maitred#261).
		d.Reason = refireAtInputsUnchanged(d.Reason, quotedRevision(a, e, s, digest))
	case recordsAction(w, a):
		d.Reason = fmt.Sprintf("%s; the inputs moved to %s", d.Reason, quotedRevision(a, e, s, digest))
	}
	return stateGoverned(d)
}

// stateGoverned marks a dispatch whose row answered on the state rather
// than on a revision the object carries: the engine spaces its re-fire
// with the re-fire bound, so a row that cannot move the value it is
// keyed on never falls silent
// (§forgejo/reconciliation/the-state-is-the-watermark,
// §forgejo/decisions/loop-prevention).
func stateGoverned(d Decision) Decision {
	d.StateGoverned = true
	return d
}

// decidePRReviewed handles a submitted review: the re-fetched lens
// chain at head decides (§forgejo/decisions/review-lenses). When the
// chain has reported — every lens holds an undismissed review at the
// current head — a non-approval anywhere dispatches fix-feedback
// behind the ownership gate (a PR authored by anyone but the
// configured implementer identity holds off: the human owns that PR
// and handles the feedback themselves —
// §forgejo/config/implementer-identity, §forgejo/decisions/loop-prevention,
// s-git/maitred#143), and approvals across the board dispatch
// merge-or-wait only when the issue its body closes carries the
// agentic-auto-merge opt-in and the merge gate lets it through, no
// connected issue having an open blocker
// (§forgejo/decisions/merge-gate, s-git/maitred#179).
// A comment-only chain holds off here — the sweep is the row that
// turns comment reports into fix-feedback — and while any lens has
// not reported at head the decision falls through to the fan-out row
// so the outstanding lenses are dispatched, the hold-off naming them
// (§forgejo/decisions/review-lenses).
func decidePRReviewed(e Event, s State, w *Watermark) Decision {
	pr := s.PR
	if pr == nil {
		return holdOffUnreadPRState(Action(""))
	}
	if !prOpen(pr) {
		return holdOffUnsatisfiedInput(fmt.Sprintf("PR %d is not open", pr.Number), "PR.state")
	}
	// A submitted review decides on the review chain's content. Work
	// whose forest has not been commissioned cannot be walked through
	// to a merge by approving reviews: the merge gate holds every
	// such merge off by naming its open blockers
	// (§forgejo/decisions/merge-gate).
	if len(s.Reviews) == 0 {
		return holdOffUnsatisfiedInput("no reviews on re-fetch", "reviews")
	}
	if d, ok := decideChainReported(e, s, w); ok {
		return d
	}
	// A fully reported chain that dispatches no merge or fix — the
	// comment-only report the event path deliberately leaves to the
	// sweep — is not an unreported lens, and the fan-out row would
	// ask it again (§forgejo/decisions/transition-table).
	for _, lens := range s.ReviewLenses {
		if !lensStandingAtHead(s.Reviews, lens, pr.HeadSHA).reported {
			// The chain has not finished reporting at head: this
			// review is one lens's verdict, and dispatching the lenses
			// still owed is what advances the chain
			// (§forgejo/decisions/review-lenses). The subject-keyed
			// guards keep a lens already dispatched at this head from
			// being duplicated, and the per-lens sender guard keeps the
			// submitting lens — the event's sender — from being re-fired
			// by its own verdict reaching the fan-out row
			// (§forgejo/decisions/loop-prevention).
			return decidePRSynced(e, s, w)
		}
	}
	return holdOffUnsatisfiedInput(fmt.Sprintf("PR %d: every review lens has reported at head %s and the reports do not all approve; the fix waits for a changes-requested or the sweep", pr.Number, pr.HeadSHA),
		"reviews", "config.review lenses")
}

// decidePRMerged is a merge's own decision: the merged pull request
// dispatches nothing itself, and the cascade for the connected issue it
// auto-closed is the map's close entry resolved by the pipeline
// (§forgejo/decisions/unblock-cascade, §forgejo/decisions/invalidation-map).
func decidePRMerged(s State) Decision {
	if s.PR == nil {
		return holdOffUnreadPRState(Action(""))
	}
	if !s.PR.Merged {
		return holdOffUnsatisfiedInput(fmt.Sprintf("PR %d is %q, not merged", s.PR.Number, s.PR.State), "PR.state")
	}
	return holdOff(fmt.Sprintf("PR %d merged; unblock cascade for the connected issue", s.PR.Number))
}

// unblockCascade is what the map's close entry resolves to: walking the
// blocker graph from the closed issue, it returns the dispatches for the
// objects it now unblocks — open issues with all their blockers closed
// (dispatched
// implement, or wrap-up when the issue carries the outcome label) —
// each exactly once, plus the hold-offs of the open outcome trackers the
// walk finds still blocked: every tracker it visits without emitting
// for it is named, so no tracker is passed over in silence. A delivery is
// no node in the graph, so every key the walk emits is an issue: the
// closure hands the change off through the issue, whose delivery the
// dispatch asks of the delivery relation
// (§forgejo/webhook/re-fetch, §forgejo/decisions/unblock-cascade,
// s-git/maitred#211). The dispatch's action is classified at
// emission from the node's labels (the walk itself stays
// label-blind); a newly unblocked tracker dispatches wrap-up, never
// implement. The walk is transitive (a blocked issue that is itself
// closed cascades onward) and terminates on cycles via a visited set
// (§forgejo/decisions/unblock-cascade).
func unblockCascade(root *IssueNode) ([]CascadeDispatch, []CascadeHoldOff) {
	if root == nil {
		return nil, nil
	}
	var (
		emissions []CascadeDispatch
		holds     []CascadeHoldOff
	)
	visited := map[Key]bool{
		{Repo: root.Issue.Repository, Kind: KindIssue, Number: root.Issue.Number}: true,
	}
	var walk func(n *IssueNode)
	walk = func(n *IssueNode) {
		for i := range n.Blocks {
			b := &n.Blocks[i]
			k := Key{Repo: b.Issue.Repository, Kind: KindIssue, Number: b.Issue.Number}
			if visited[k] {
				continue
			}
			visited[k] = true
			switch b.Issue.State {
			case "closed":
				walk(b) // transitive: a closed issue cascades onward
			case "open":
				// An open sync issue the walk finds is a grouping
				// issue a member's outbound edge points at: emit it
				// as a sync-set candidate when the graph in hand
				// cannot show the set stalled on a member awaiting a
				// human — the set's own re-fetched evaluation decides,
				// and an unready one stays silent
				// (§forgejo/decisions/sync-set).
				if hasLabel(&b.Issue, LabelSync) {
					if syncSetCouldBeReady(b.Blockers) {
						emissions = append(emissions, CascadeDispatch{Key: k, Action: ActionSync})
					}
					continue
				}
				if allClosed(b.Blockers) {
					emissions = append(emissions, CascadeDispatch{Key: k, Action: cascadeAction(&b.Issue)})
					continue
				}
				// A tracker the walk does not emit for is not silent
				// either: the hold-off names the open blockers that
				// still hold it (§forgejo/decisions/unblock-cascade).
				if h, ok := trackerStillBlocked(&b.Issue, b.Blockers); ok {
					holds = append(holds, h)
				}
			}
		}
	}
	walk(root)
	return emissions, holds
}

// syncSetCouldBeReady is the cascade walk's cheap necessary condition
// for a landing set. A set is blocked by construction, so the walk
// would otherwise pay the whole set read — the grouping issue, its
// dependency rows, and per open member its dependencies, its PR and
// that PR's reviews — for a set that cannot be ready, on every
// closure that cascades through any member while the set is authoring.
// What the graph already holds rules out one such case exactly: an
// open blocker carrying no agentic-sync-merge is a member awaiting a
// human, and the predicate holds off on that fact alone, so emitting
// would only buy an evaluation saying "not ready". The remaining
// not-ready readings cannot be told from graph data — a member's
// delivering PR hangs off the member, one hop deeper than the walk
// goes — so they stay the set's own read to make, the re-check in the
// dispatcher the authority and the sweep the backstop, unchanged
// (§forgejo/decisions/sync-set, §forgejo/decisions/unblock-cascade).
func syncSetCouldBeReady(blockers []IssueNode) bool {
	for i := range blockers {
		b := &blockers[i]
		if b.Issue.State != "open" {
			continue // landed, or finished by a human
		}
		if !hasLabel(&b.Issue, LabelAgenticSyncMerge) {
			return false // a member awaiting a human: the set cannot land
		}
	}
	return true
}

// cascadeAction classifies a newly unblocked cascade issue at
// emission: an issue carrying the outcome label is a tracker whose
// members are all finished, so it warrants wrap-up; everything else
// warrants implement. An issue carrying ideation as well does not
// warrant wrap-up — decompose wins over wrap-up — so it takes the
// implement emission, which the reserved-label insurance then holds
// off naming ideation (§forgejo/decisions/unblock-cascade).
func cascadeAction(issue *Issue) Action {
	if isTracker(issue) {
		return ActionWrapUp
	}
	return ActionImplement
}

// trackerStillBlocked is the cascade hold-off for an open outcome
// tracker the walk finds still blocked: the reason names the blockers
// holding it (cross-repo included) so the decision log says why
// wrap-up did not fire when one of several blockers closed. A blocker
// holds the tracker unless its state is closed — one the engine cannot
// read as closed holds as surely as an open one does, and is named
// rather than dropped. An ideation-carrying issue is not this hold-off's
// subject: decompose wins over wrap-up and the sweep's rows decide it.
// A tracker whose ideation root is closed is a commissioned forest,
// which the sweep curates, so the reason says that instead of
// promising a wrap-up the state does not call for
// (§forgejo/decisions/unblock-cascade,
// §forgejo/reconciliation/the-state-is-the-watermark).
func trackerStillBlocked(issue *Issue, blockers []IssueNode) (CascadeHoldOff, bool) {
	if !isTracker(issue) || allClosed(blockers) {
		return CascadeHoldOff{}, false
	}
	var (
		open  []Issue
		every = make([]Issue, 0, len(blockers))
	)
	for i := range blockers {
		every = append(every, blockers[i].Issue)
		if blockers[i].Issue.State != "closed" {
			open = append(open, blockers[i].Issue)
		}
	}
	reason := fmt.Sprintf("issue %d is an open %s tracker still blocked by %s", issue.Number, LabelOutcome, issueRefs(open))
	if gate := ideationGate(every); gate != nil && gate.State != "open" {
		reason = fmt.Sprintf("issue %d is an open %s tracker commissioned by %s %d and still blocked by %s; the sweep curates the forest",
			issue.Number, LabelOutcome, LabelIdeation, gate.Number, issueRefs(open))
	} else {
		reason += "; wrap-up held off"
	}
	return CascadeHoldOff{Key: issueKey(issue), Issue: issue, Reason: reason}, true
}

// cascadeActionFitsState re-checks a cascade emission against the
// re-fetched issue — the state wins over the graph data. An implement
// emission is covered by the reserved-label insurance: a tracker is
// never an implement candidate, the cascade included, and a newborn
// forest member carries its transient gate into the walk, which
// holds off there too; the forest approval gate stands beside those
// checks here, asked through the one seat that words its hold-offs, so
// a member the standing approval does not cover is held off naming the
// tracker whichever path the closure arrives by
// (§forgejo/decisions/unblock-cascade, §forgejo/decisions/actions,
// §forgejo/state/forest-digest, s-git/maitred#125, s-git/maitred#332). A wrap-up emission demands the issue still be an
// outcome tracker without ideation **and** that neither a
// `forest-review` the declaration reads — gate and all, per
// forestReviewReady — nor the verdict that review defers for stands
// against it: the close a newly unblocked tracker would land is the one
// row `forest-review` defers on every path, and the leg holds off
// naming the review the forest is owed
// (§forgejo/decisions/transition-table, s-git/maitred#301). Asking the
// declaration, and never a second copy of its eligibility, is what
// keeps this leg honest when the read is held off. The rejection's own
// leg asks the verdict's **presence**, not whether the run it woke has
// landed, because the cascade carries no digest gate to ask — and it
// cannot strand the close: the sweep decides the issue one row later,
// where the curation row reads the gate and answers the rejection, or
// — where the gate cannot read the verdict at all — a close lands
// naming the standing rejection it lands under (s-git/maitred#309).
// Where none of that holds, the sweep decides the issue afresh
// (§forgejo/decisions/unblock-cascade).
func cascadeActionFitsState(action Action, s State) (Decision, bool) {
	issue := s.Issue
	if action == ActionWrapUp {
		switch {
		case hasLabel(issue, LabelIdeation):
			return holdOffUnsatisfied(action, fmt.Sprintf("issue %d carries the %s label; decompose wins over wrap-up", issue.Number, LabelIdeation), "issue.labels"), false
		case !hasLabel(issue, LabelOutcome):
			return holdOffUnsatisfied(action, fmt.Sprintf("issue %d no longer carries the %s label; nothing to wrap up", issue.Number, LabelOutcome), "issue.labels"), false
		}
		if _, owed := readyAtRow(ActionForestReview, Event{}, s); owed {
			return holdOffUnsatisfied(action, fmt.Sprintf("issue %d is an open %s tracker whose forest is owed a forest review: the %s row asks before the close, and the sweep is where it asks", issue.Number, LabelOutcome, ActionForestReview),
				"issue.labels"), false
		}
		if hasLabel(issue, LabelUnapprovedForest) && !hasLabel(issue, LabelApprovedForest) {
			return holdOffUnsatisfied(action, fmt.Sprintf("issue %d is an open %s tracker standing under %s: curation answers the reviewer's rejection, and the close follows that run; the sweep is where it asks", issue.Number, LabelOutcome, LabelUnapprovedForest),
				"issue.labels"), false
		}
		return Decision{}, true
	}
	if label := neverWorkItemLabel(issue.Labels); label != "" {
		return holdOffNeverImplement(action, issue.Number, label), false
	}
	if label := transientHoldOffLabel(issue.Labels); label != "" {
		return holdOffForestSeeding(action, issue.Number, label), false
	}
	// The forest approval gate is the one standing the opened row and
	// the sweep consult before this action starts work, so the leg asks
	// it too — through the one seat that words its hold-offs — and no
	// path dispatches a member the others hold off
	// (§forgejo/decisions/actions, §forgejo/state/forest-digest,
	// s-git/maitred#332).
	if g := s.ForestApproval; g != nil {
		if d, held := forestApprovalHoldOff(action, issue.Number, g, s.ForestReviewerIdentity); held {
			return d, false
		}
	}
	return Decision{}, true
}

// allClosed reports whether every blocker is closed; no blockers is
// unblocked.
func allClosed(blockers []IssueNode) bool {
	for i := range blockers {
		if blockers[i].Issue.State != "closed" {
			return false
		}
	}
	return true
}

// ideationRoots are the blockers that name a forest: every blocker carrying
// the reserved ideation label, in the order the listing carries them. This
// states the membership relation — an `ideation` issue among an object's
// blockers names a forest the object belongs to — once, so no reader of the
// graph keeps a second copy of it (§forgejo/decisions/commissioning).
func ideationRoots(blockers []Issue) []Issue {
	roots := []Issue{}
	for i := range blockers {
		if hasLabel(&blockers[i], LabelIdeation) {
			roots = append(roots, blockers[i])
		}
	}
	return roots
}

// ideationGate returns the issue gating an issue's commissioning: the first
// blocker carrying the reserved ideation label, or nil when no blocker
// carries it. A tracker is gated one hop away because it is a member like
// any other and carries the membership edge from its root; the engine never
// walks a graph to find the gate. A closed gate is a commissioned forest; an
// open one is not (§forgejo/decisions/commissioning,
// §forgejo/reconciliation/the-state-is-the-watermark).
func ideationGate(blockers []Issue) *Issue {
	roots := ideationRoots(blockers)
	if len(roots) == 0 {
		return nil
	}
	return &roots[0]
}

// standsUnderTeardownOrder reports whether the root gating a forest
// carries the teardown order while it stands. The order is the root's own
// row, so a forest whose root stands under it is being retired and no
// carrier's row beneath it is curating anything — which is both the
// hold-off a tracker's row takes and the arming rule that gate's rows
// follow (§forgejo/decisions/forest-teardown, §forgejo/decisions/actions,
// s-git/maitred#319). A label that outlived its root is stale and no
// order: that root's row is no longer the order's, and the rows beneath
// it stay reachable.
func standsUnderTeardownOrder(root *Issue) bool {
	return root != nil && root.State == "open" && hasLabel(root, LabelTeardownForest)
}

// openBlockers returns the blockers that are still open.
func openBlockers(blockers []Issue) []Issue {
	var open []Issue
	for i := range blockers {
		if blockers[i].State == "open" {
			open = append(open, blockers[i])
		}
	}
	return open
}

// syncMemberSetHoldOff is the approval path's sync-set hold-off,
// consulted by every path about to dispatch merge-or-wait, ahead of
// the merge gate: when the PR is a member of an open landing set —
// through a connected issue carrying agentic-sync-merge — landing is
// the set's decision, not the individual PR's, and merge-or-wait must
// never merge it. The hold-off
// is silent (an unready set is not an event worth a comment) and
// emits the members' open sync sets as sync dispatches against the
// grouping issues, so the last approval that completes a set
// triggers it without waiting for the sweep
// (§forgejo/decisions/sync-set). Two readings of the label decide
// alone: a member issue that also carries agentic-auto-merge is the
// authoring error the hold-off exists to contain and holds off
// whatever sets exist, naming the set
// it belongs to and the member's merging opt-in. The pull request's
// own agentic-auto-merge label names no error and grants nothing: it
// is a label the member may carry, not a seat that opts anything in
// (s-git/maitred#228) — and a
// member of no open set — its set
// retired by the decomposer, which deletes rather than closes — has
// no set whose decision to wait for, and holding off would strand an
// approved deliverable with no backstop, so its stale label is no
// gate and ok is false, letting the caller's merge gate decide on.
// ok is likewise false when no connected issue is a member at all: a
// grouping issue the delivery merely happens to block holds nothing
// over it (§forgejo/decisions/sync-set, s-git/maitred#213).
func syncMemberSetHoldOff(pr *PullRequest, s State) (Decision, bool) {
	var members, dualLabelled []string
	var emissions []CascadeDispatch
	seen := map[Key]bool{}
	emit := func(set *Issue) {
		k := issueKey(set)
		if seen[k] {
			return // one emission per grouping issue, even from several members
		}
		seen[k] = true
		emissions = append(emissions, CascadeDispatch{Key: k, Action: ActionSync})
	}
	for i := range s.ConnectedIssues {
		c := &s.ConnectedIssues[i]
		if !hasLabel(&c.Issue, LabelAgenticSyncMerge) {
			continue
		}
		ref := fmt.Sprintf("%s#%d", c.Issue.Repository, c.Issue.Number)
		members = append(members, ref)
		if hasLabel(&c.Issue, LabelAgenticAutoMerge) {
			dualLabelled = append(dualLabelled, ref)
		}
		for j := range c.SyncSets {
			emit(&c.SyncSets[j])
		}
	}
	if len(members) == 0 {
		return Decision{}, false
	}
	if len(emissions) == 0 && len(dualLabelled) == 0 {
		// A member of no open set: the set was retired or its
		// membership edge removed. The label is stale authoring, not
		// a gate — fall through to the caller's merge gate rather
		// than hold off with nothing left to wait for
		// (§forgejo/decisions/sync-set).
		return Decision{}, false
	}
	reason := fmt.Sprintf("PR %d stands at an approved review, but its connected issue %s is a member of a sync set; landing is the set's decision, not the PR's", pr.Number, strings.Join(members, ", "))
	if len(dualLabelled) > 0 {
		// The membership clause is composed once, so the plain hold-off
		// and the authoring-error sentence name one membership state
		// with one sentence and cannot drift apart
		// (§forgejo/observability/the-decision-log).
		reason = fmt.Sprintf("PR %d stands at an approved review, but its connected issue %s carries both %s and %s%s", pr.Number, strings.Join(dualLabelled, ", "), LabelAgenticSyncMerge, LabelAgenticAutoMerge, dualOptInError)
	}
	d := holdOffUnsatisfiedInput(reason, "connected issues' sync sets")
	d.SyncSetEmissions = emissions
	return d, true
}

// mergeOptedIn answers the one question every merge row asks: did this
// work opt into merging on its own? It did when the issue the pull
// request's **own body** names as its delivery through the forge's
// closing-keyword grammar (prAutoClosesIssue) carries
// agentic-auto-merge, matched case-insensitively as every label read
// in this package is. The label means "this issue allows the PRs that
// implement it to be auto-merged", and implementing it is a relation
// the pull request states, not a relation the assembly happened to
// walk. A connected issue the body names nowhere — a grouping issue's
// blocker row, a co-delivered sibling, a blocking edge into a
// repository the body never mentions — is that work item's own
// authoring and opts nothing in, so the seat is never a relation the
// assembly walked in passing; what it cannot refuse is a body that
// claims someone else's labelled issue as its delivery, which is the
// relation the label's meaning requires the author to state
// (§forgejo/decisions/merge-gate). The pull request carries **no
// seat**: its own labels opt nothing in, so the opt-in is never a
// privilege the PR's author grants through a relation they fully
// control (s-git/maitred#228). prRepo is the pull request's
// repository, which is where the grammar resolves a bare #N. The
// reference of the issue the opt-in was found on is returned with it,
// and is empty exactly when ok is false, so the caller can name the
// granting work item in its reason; the caller decides exactly as it
// decides today (§forgejo/decisions/merge-gate).
func mergeOptedIn(pr *PullRequest, prRepo string, connected []ConnectedIssue) (issueRef string, ok bool) {
	for i := range connected {
		issue := &connected[i].Issue
		if !hasLabel(issue, LabelAgenticAutoMerge) {
			continue
		}
		if !prAutoClosesIssue(pr.Body, prRepo, issue.Repository, issue.Number) {
			continue
		}
		return fmt.Sprintf("%s#%d", issue.Repository, issue.Number), true
	}
	return "", false
}

// issueOptInClause renders the issue seat in a reason: the reference
// of the issue the opt-in was found on. One clause for every site
// that names that seat, so a reader's grep finds every row that does
// (§forgejo/observability/the-decision-log).
func issueOptInClause(ref string) string {
	return fmt.Sprintf("its issue %s carries %s", ref, LabelAgenticAutoMerge)
}

// dualOptInError ends every hold-off that names the authoring error of
// work opted into both landing routes at once. The clause is one
// constant rather than a sentence repeated at each site, so the
// wording a reader greps the decision log for cannot drift between
// them (§forgejo/decisions/sync-set,
// §forgejo/observability/the-decision-log).
const dualOptInError = "; a member is opted into the set, never into merging on its own — the double opt-in is an authoring error the decomposer must retire"

// mergeGateOpenBlockers is the merge gate's shared test, consulted by
// every path that dispatches merge-or-wait: the open blockers of the
// PR's connected issues, which must be none
// (§forgejo/decisions/merge-gate). Every open row the assembly handed
// over counts, cross-repo included. A pull request is no blocker and
// reaches its own merge decision through the auto-close relation its
// body carries, so no row of this listing is one
// (§forgejo/webhook/re-fetch, §forgejo/decisions/merge-gate,
// s-git/maitred#211).
func mergeGateOpenBlockers(s State) []Issue {
	var open []Issue
	for i := range s.ConnectedIssues {
		for j := range s.ConnectedIssues[i].Blockers {
			if b := s.ConnectedIssues[i].Blockers[j]; b.State == "open" {
				open = append(open, b)
			}
		}
	}
	return open
}

// connectedIssueNames renders a PR's connected issues as references
// for a hold-off reason; a PR connected to no issue says so, so the
// reason never ends in an empty list (§forgejo/decisions/merge-gate,
// s-git/maitred#179).
func connectedIssueNames(s State) string {
	if len(s.ConnectedIssues) == 0 {
		return "none"
	}
	issues := make([]Issue, len(s.ConnectedIssues))
	for i := range s.ConnectedIssues {
		issues[i] = s.ConnectedIssues[i].Issue
	}
	return issueRefs(issues)
}

// issueRefs renders issues as a comma-separated list of
// "repo#number" references, so a hold-off reason can name them —
// cross-repo references included (§forgejo/decisions/transition-table).
func issueRefs(issues []Issue) string {
	names := make([]string, len(issues))
	for i := range issues {
		names[i] = fmt.Sprintf("%s#%d", issues[i].Repository, issues[i].Number)
	}
	return strings.Join(names, ", ")
}

// prOpen reports whether the re-fetched PR is open (not closed, not
// merged).
func prOpen(pr *PullRequest) bool {
	return pr.State == "open" && !pr.Merged
}

// issueRevision is the issue's activity revision: its updated_at in
// RFC 3339 (§forgejo/state/watermark) — except for an outcome tracker, whose
// revision is the same facts with the region the engine owns masked out.
// updated_at cannot serve a tracker because the current-state write moves it
// on every tick, and a revision the engine moves itself is a revision no
// guard can pace (§forgejo/reconciliation/the-tracker-block,
// §forgejo/decisions/loop-prevention).
func issueRevision(issue *Issue) string {
	if isTracker(issue) {
		return trackerRevision(issue)
	}
	return issue.UpdatedAt.UTC().Format(time.RFC3339)
}

// trackerRevision is a tracker's revision: the facts trackerFacts folds,
// hashed through the one length-prefixed hash the declared digests use.
// The digest folds no tracker body at all for the mirror reason — the
// engine rewrites that region every tick, and a fact the engine moves by
// writing it cannot be the fact that decides whether to dispatch
// (§forgejo/decisions/actionable-state-digest). Everything a decision reads
// about a tracker still moves this revision: closing it, labelling it, and an
// edit to the outcome prose. The drawing never does.
func trackerRevision(issue *Issue) string {
	return hashInputFacts(trackerFacts(issue))
}

// trackerFacts are the facts an `outcome` tracker's revision folds, stated as a
// set: hashInputFacts sorts before hashing, so the order here is no order the
// digest sees. The facts are the issue's state, one line per label — sorted
// here, so the set folded and the lines rendered do not depend on how the forge
// listed them — and the description outside the fence pair as a digest, so the
// folded input is bounded whatever the description holds. This is the one
// statement of that set: the digest hashes these strings and the reason lines
// render them, so a fact added to the revision cannot fail to appear in the log
// line that explains it (§forgejo/state/watermark,
// §forgejo/observability/the-decision-log).
func trackerFacts(issue *Issue) []string {
	labels := append([]string(nil), issue.Labels...)
	sort.Strings(labels)
	folded := []string{"state " + issue.State}
	for _, label := range labels {
		folded = append(folded, "label "+label)
	}
	return append(folded, "body "+digestRevision(outsideFence(issue.Body)))
}

// digestRevision is a fact too long, or too little its own, to quote whole — a
// description, a landing prompt — as the hex the revision digests it to: one
// change anywhere inside it moves the digest, and its length says nothing about
// its content. A grouping issue's body reaches it as the text the landing prompt
// must honour, not the moment it was last touched, since a comment or a label
// toggle moves updated_at and says nothing about the order (§forgejo/state/watermark,
// §forgejo/decisions/sync-set).
func digestRevision(fact string) string {
	sum := sha256.Sum256([]byte(fact))
	return hex.EncodeToString(sum[:])
}

// quotedRevision is a revision in the words a reason line carries,
// naming what kind of value it is: every action's digest is now the fold
// of its declaration's input set, so a line stating a digest an operator
// cannot read still names the facts the engine saw
// (§forgejo/state/watermark, §forgejo/observability/the-decision-log,
// s-git/maitred#259, s-git/maitred#260). A value that is not that fold —
// an object revision named where no action was chosen to be folded — is
// quoted as it stands, being a value an operator can already place in the
// forge's history.
func quotedRevision(a Action, e Event, s State, rev string) string {
	if rev == digestFor(a, e, s) {
		facts := quoteThread(declaredInputFacts(a, "", s))
		if len(facts) > 0 {
			sort.Strings(facts)
			return "digest " + strings.Join(facts, ", ")
		}
	}
	return "revision " + rev
}

// quotedFacts states a digest as the facts behind it when the value in
// hand is that digest, and as a bare revision when it is not — which is
// how a fan-out subject's digest, folded from that subject's side, is
// quoted without pretending to be the whole action's
// (§forgejo/observability/the-decision-log).
func quotedFacts(facts []string, rev string) string {
	if len(facts) > 0 && rev == digestFacts(facts) {
		sort.Strings(facts)
		return "digest " + strings.Join(facts, ", ")
	}
	return "revision " + rev
}

// alreadyDispatched reports whether the watermark already records
// action at revision — the idempotency guard, keyed on the one value
// the action's declaration derives (§forgejo/state/watermark). What the
// caller makes of a true answer is the row's, not the guard's. Every
// row dispatched through dispatchOnDeclaredDigest dispatches anyway and
// leaves the pace of the re-fire to the re-fire bound, because no action
// may fall silent at a digest it cannot move; the landing set's row is
// the one that holds off, its digest naming the readiness its own
// dispatch lands (§forgejo/decisions/loop-prevention,
// §forgejo/reconciliation/the-state-is-the-watermark,
// §forgejo/reconciliation/the-landing-sets-row). The guard itself is
// where the comparison lives and not where that answer lives: keying the
// answer on the event kind instead of the declaration would hand a future
// path for the same action a suppression-free route by accident.
func alreadyDispatched(w *Watermark, action Action, revision string) bool {
	return w != nil && w.Action == string(action) && w.Revision == revision
}

// alreadyDispatchedSubject is the subject-keyed half of the same
// guard: whether the watermark's slot for one fan-out subject — a
// review lens's identity — already records action at revision, so two
// lenses dispatched at the same revision do not hold each other off
// and a lens mid-flight is not duplicated (§forgejo/state/watermark,
// §forgejo/decisions/review-lenses).
func alreadyDispatchedSubject(w *Watermark, subject string, action Action, revision string) bool {
	s, ok := w.subjectSlot(subject)
	return ok && s.Action == string(action) && s.Revision == revision
}

// recordsAction reports whether the watermark holds a dispatch of this
// action at any revision: where it does, the digest this row dispatches
// at is one the engine moved to, and the reason says so; where it holds
// nothing of the action, the engine has seen no earlier digest to move
// from and claims no move (§forgejo/observability/the-decision-log,
// s-git/maitred#261).
func recordsAction(w *Watermark, action Action) bool {
	return w != nil && w.Action == string(action)
}

// hasLabel reports whether the issue carries the label. Label names are
// user-authored strings, so the reserved names match
// case-insensitively: a label created as "Ideation" must not silently
// decide as implement (§forgejo/reconciliation/the-state-is-the-watermark).
func hasLabel(issue *Issue, label string) bool {
	return carriesLabel(issue.Labels, label)
}

// carriesLabel reports whether the label list carries the label, matching
// case-insensitively as hasLabel does — the same rule applies to the
// labels on a pull request, so a label created as "Trigger-Review" must
// not silently decide as no request (§forgejo/decisions/label-triggered-review).
func carriesLabel(labels []string, label string) bool {
	for _, l := range labels {
		if strings.EqualFold(l, label) {
			return true
		}
	}
	return false
}

// reservedLabel returns the reserved kind label the issue carries —
// the label that makes it something other than a work item — or the
// empty string when it carries none. Ideation is reported first: the
// decompose-wins precedence applies to the hold-off reason too
// (§forgejo/reconciliation/the-state-is-the-watermark, §forgejo/decisions/sync-set).
func reservedLabel(issue *Issue) string {
	switch {
	case hasLabel(issue, LabelIdeation):
		return LabelIdeation
	case hasLabel(issue, LabelOutcome):
		return LabelOutcome
	case hasLabel(issue, LabelSync):
		return LabelSync
	default:
		return ""
	}
}

// dispatch is the one seat a dispatching Decision is written from, so it is
// where the declaration is asked: an action the table does not declare cannot
// dispatch, and the refusal names it. The rows reach a predicate through the
// declaration already; this closes the seat a new row could otherwise take
// beside it (§forgejo/decisions/actions, s-git/maitred#263).
func dispatch(action Action, reason string) Decision {
	declarationFor(action)
	return Decision{Dispatched: true, Action: action, Reason: reason}
}

func holdOff(reason string) Decision {
	return Decision{Reason: reason}
}

// inputsUnchanged is the unchanged-digest vocabulary in one place: the
// digest quoted as the facts behind it. Every row that meets a digest it
// has never seen move composes its sentence from here, so the claim
// §forgejo/decisions/reconciliation makes — that every such row says so —
// is one sentence and not one per seat
// (§forgejo/observability/the-decision-log, s-git/maitred#261).
func inputsUnchanged(quoted string) string {
	return fmt.Sprintf("inputs unchanged at %s", quoted)
}

// holdOffInputsUnchanged is the hold-off a row a digest suppresses
// records: no declared fact moved, so nothing a fresh attempt could act
// on has happened, and the row claims no dispatch waiting behind it
// (§forgejo/decisions/sync-set, §forgejo/observability/the-decision-log,
// s-git/maitred#261).
func holdOffInputsUnchanged(a Action, quoted string) Decision {
	return holdOff(fmt.Sprintf("%s holds off: %s", a, inputsUnchanged(quoted)))
}

// refireAtInputsUnchanged is the clause a dispatch the state still calls
// for appends to the reason it already had: the digest it is paced on is
// the one the state stands at, so the re-fire bound — not a move in the
// state — is what spaces the next attempt
// (§forgejo/reconciliation/the-state-is-the-watermark,
// s-git/maitred#261).
func refireAtInputsUnchanged(reason, quoted string) string {
	return fmt.Sprintf("%s; %s, which the state still calls for: the re-fire bound spaces the attempt",
		reason, inputsUnchanged(quoted))
}

// holdOffUnreadInput is the one seat the unproven sentence is written
// at: the predicate, through holdOffUnproven, the pipeline whose
// re-fetch failed before any row was reached, and the scope test ahead
// of any action. subject names what the engine was trying to read — a
// declared input, or the repository's scope ahead of any action — and
// detail names the failure. The sentence says the engine could not tell,
// never that the state said no, and names the sweep that backstops the
// row (§forgejo/decisions/inputs, §forgejo/webhook/the-pipeline,
// §forgejo/observability/the-decision-log, s-git/maitred#261).
func holdOffUnreadInput(subject, detail string) Decision {
	return holdOff(fmt.Sprintf("%s could not be proven — %s; the reconciliation sweep asks again", subject, detail))
}

// holdOffDigestGateDeclined is the sentence for a digest gate the engine
// armed and then declined to read: the forest sits behind a repository
// the engine does not follow, so nothing failed and the next sweep would
// decline identically. It is deliberately not the unproven sentence — no
// read was attempted, and no retry is promised
// (§forgejo/webhook/repository-roles,
// §forgejo/decisions/actionable-state-digest, s-git/maitred#261).
func holdOffDigestGateDeclined(subject, detail string) Decision {
	return holdOff(fmt.Sprintf("%s: the digest gate is off — %s; the forest's digest asks nothing of this row, and asking again would decline the same", subject, detail))
}

// holdOffOutOfRemit is the admission hold-off: the repository holds no
// maitred role, so it is outside the engine's remit on either path
// (§forgejo/webhook/repository-roles, §forgejo/webhook/the-scope-cache).
func holdOffOutOfRemit(repo string) Decision {
	return holdOff(fmt.Sprintf("repo %s holds no maitred role (neither %s nor %s)", repo, maitredEnabledTopic, maitredOutcomesTopic))
}

// holdOffOutOfRemitWakesCascade is the admission hold-off of a close
// in a role-less repository whose issue sits in the blocker graph: the
// repository stays outside the engine's remit — nothing is acted on for
// the closed issue — but the graph may be read through it, and the
// reason names the unblock cascade the close woke. The two wordings
// distinguish inert-and-unrelated (the remit-only reason) from
// inert-but-in-the-graph (§forgejo/webhook/repository-roles,
// §forgejo/decisions/unblock-cascade).
func holdOffOutOfRemitWakesCascade(repo string, number int) Decision {
	return holdOff(fmt.Sprintf("%s; close of issue %d is in the blocker graph: unblock cascade woken", holdOffOutOfRemit(repo).Reason, number))
}

// workItemActions are the actions the maitred-enabled role grants
// admissibility to; outcomesActions are those the
// maitred-outcomes-repo role grants it to
// (§forgejo/webhook/repository-roles). decompose fires on the event
// path and on the sweep (#84); wrap-up fires on the sweep (#83, #85)
// and in the unblock cascade (#85).
var (
	workItemActions = map[Action]bool{
		ActionImplement:   true,
		ActionReassess:    true,
		ActionReview:      true,
		ActionFixFeedback: true,
		ActionMergeOrWait: true,
		ActionRebase:      true,
	}
	outcomesActions = map[Action]bool{
		ActionDecompose:      true,
		ActionWrapUp:         true,
		ActionTeardownForest: true,
		ActionForestReview:   true,
		ActionSync:           true,
	}
)

// admissibleInRoles reports whether the repository roles of the
// repository holding the object under consideration admit the action
// (§forgejo/webhook/repository-roles). An action no role admits — an
// unknown one — is inadmissible: the test fails closed.
func admissibleInRoles(a Action, r roles) bool {
	return (r.outcomes && outcomesActions[a]) || (r.workItems && workItemActions[a])
}

// roleTopicFor names the topic of a role admitting the action, for the
// hold-off reason (§forgejo/webhook/repository-roles). An action no
// table admits — an unknown one — has no such topic and returns the
// empty string, so its hold-off never names a role that
// admissibleInRoles has just denied.
func roleTopicFor(a Action) string {
	if outcomesActions[a] {
		return maitredOutcomesTopic
	}
	if workItemActions[a] {
		return maitredEnabledTopic
	}
	return ""
}

// holdOffActionInadmissible is the admissibility hold-off: the action
// may not fire for an object in this repository — the roles of the
// repository holding the object, never the repository the event
// arrived from, deny it (§forgejo/webhook/repository-roles). An action
// no role admits names that plainly, rather than a role that does not
// admit it.
func holdOffActionInadmissible(a Action, repo string) Decision {
	if topic := roleTopicFor(a); topic != "" {
		return holdOff(fmt.Sprintf("action %s is inadmissible for repo %s: requires the %s role", a, repo, topic))
	}
	return holdOff(fmt.Sprintf("action %s is admitted by no maitred role", a))
}

// holdOffReFireBound is the re-fire bound's hold-off: a state-governed
// row reached a state that calls for the action, but the engine already
// dispatched it at this revision inside one reconcile interval, so the
// bound — not the watermark — is what holds the re-fire off, and the
// reason says so (§forgejo/decisions/loop-prevention,
// §forgejo/reconciliation/the-state-is-the-watermark).
func holdOffReFireBound(action Action, revision string, interval time.Duration) Decision {
	return holdOff(fmt.Sprintf("%s re-fired at %s within the last %s: the re-fire is bounded to one per reconcile interval", action, revision, interval))
}

// holdOffForestReFireBound is the forest bound's hold-off: a forest's
// gated `decompose` row re-fires at one dispatch per forest per reconcile
// interval, whichever of its two carriers asked it, because a comment's
// arrival rate is not a fact about the forest and every counted comment
// is by construction a new digest — so the `(action, revision)` bound
// has nothing to space there, and neither has the verdict's re-fire,
// which both carriers ask at one digest they cannot move. The reason
// names the forest, not a revision, because the dispatch that spaced this
// one landed at a digest the thread has since moved
// (§forgejo/decisions/loop-prevention, §forgejo/observability/the-decision-log,
// s-git/maitred#147, s-git/maitred#280, s-git/maitred#319).
func holdOffForestReFireBound(a Action, g *ForestDigestGate, interval time.Duration) Decision {
	return holdOff(fmt.Sprintf("%s: forest %s re-fired within the last %s: a forest's decompose row is bounded to one dispatch per reconcile interval",
		a, forestRef(g.RootRepo, g.RootNumber), interval))
}

// holdOffNeverImplement and holdOffNeverReassess are the reserved-label
// insurance hold-offs: the permanent taxonomy, where the label says
// what the issue *is* (§forgejo/decisions/transition-table).
func holdOffNeverImplement(a Action, number int, label string) Decision {
	return holdOffUnsatisfied(a, fmt.Sprintf("issue %d carries the %s label; never an implement candidate", number, label), "issue.labels")
}

func holdOffNeverReassess(a Action, number int, label string) Decision {
	return holdOffUnsatisfied(a, fmt.Sprintf("issue %d carries the %s label; never a reassess candidate", number, label), "issue.labels")
}

// holdOffForestSeeding names the transient gate: the member exists,
// but the forest's gate — its blocking edges — is not yet wired, so
// neither implement nor reassess may dispatch until the decomposer
// removes the label. The reason names the seeding lifecycle, not a
// never- claim: the hold-off is a window the decomposer opens and
// closes, not a property of the issue. The reason names the label that
// was hit, so the two stay tied together as the list grows
// (§forgejo/decisions/transition-table, s-git/maitred#125).
func holdOffForestSeeding(a Action, number int, label string) Decision {
	return holdOffUnsatisfied(a, fmt.Sprintf("issue %d carries %s; forest is seeding, not yet gated", number, label), "issue.labels")
}

// holdOffScopeUnknown is the scope test's failure hold-off: the
// repository listing failed, so the engine cannot tell whether the
// repository is in its remit. The reason speaks the unproven vocabulary,
// never the topic, so a transient API failure does not read in the
// decision log as a deliberate exclusion
// (§forgejo/webhook/the-scope-cache, §forgejo/observability/the-decision-log,
// s-git/maitred#261).
func holdOffScopeUnknown(repo string, err error) Decision {
	return holdOffUnreadInput("scope of repo "+repo, fmt.Sprintf("repository listing failed: %v", err))
}

// holdOffEngineAuthoredEdit is the self-authored edit guard: the delivery is the
// engine's own handwriting, not a fact. It is the edited issue alone, not the
// identity: a whole login held off the path would go quiet in a deployment where
// one account wore two roles, and the sweep's own rows carry no sender at all
// (§forgejo/decisions/loop-prevention, §forgejo/reconciliation/the-sweep). The
// config refuses `engine_account` to name an actor or a lens so the login this
// compares against names one account and nothing else
// (§forgejo/config/identity-collapse).
func holdOffEngineAuthoredEdit(repo string, number int, account string) Decision {
	return holdOff(fmt.Sprintf("%s#%d was edited by %s, the engine's own account: a current-state write is the engine's own side effect and carries no fact, so it is not re-fetched and dispatches nothing", repo, number, account))
}

// unreadInput is the failure of one read, named by the declared input
// it left unread. refetch wraps every read's failure in it and the
// pipeline reads it back out, so the hold-off a failed read leaves in
// the decision log names the input the predicate would have asked of,
// not the endpoint that failed (§forgejo/webhook/re-fetch,
// §forgejo/decisions/inputs, s-git/maitred#261).
func unreadInput(input string, err error) error {
	return unreadInputError{input: input, err: err}
}

// unreadInputError is the error a failed read carries: its text is the
// read's own failure, unchanged, so nothing that logs or wraps it
// further loses what the forge said.
type unreadInputError struct {
	input string
	err   error
}

func (u unreadInputError) Error() string { return u.err.Error() }
func (u unreadInputError) Unwrap() error { return u.err }

// holdOffUnreadRead is the pipeline's hold-off for a re-fetch that
// failed: the input the read was buying, the failure that left it
// unread, and the sweep that asks again. A failure no read was named
// for states itself as the re-fetch's own failure rather than naming an
// input it cannot vouch for (§forgejo/webhook/the-pipeline,
// §forgejo/decisions/inputs, s-git/maitred#261).
func holdOffUnreadRead(err error) Decision {
	var u unreadInputError
	if errors.As(err, &u) {
		return holdOffUnreadInput(u.input, u.err.Error())
	}
	return holdOffUnreadInput("the re-fetched state", err.Error())
}
