package forgejo

import (
	"strings"
	"time"
)

// maitredEnabledTopic is the repository topic marking a repository as
// a work-item source (§forgejo/webhook/repository-roles).
const maitredEnabledTopic = "maitred-enabled"

// maitredOutcomesTopic is the repository topic marking a repository as
// an outcomes source (§forgejo/webhook/repository-roles).
const maitredOutcomesTopic = "maitred-outcomes-repo"

// Reconcile runs one reconciliation sweep
// (§forgejo/reconciliation/the-sweep): it enumerates the org's
// repositories holding at least one role — the union of the
// work-item and outcomes role sets — retires the watermark rows of the
// repositories its enumeration proves gone (§forgejo/state/storage),
// then lists their open issues and pull requests (a repository whose pull
// requests unit is off is not asked for pull requests at all), and feeds
// each a synthetic reconcile event through the same pipeline as the event
// path — re-fetch, decide, dispatch, watermark, serialised on the
// watermark store's per-key lock.
// Before the walk it records the forest set the outcomes view is served
// from (§forgejo/observability/the-outcomes-view); after the walk it
// lands each current forest's drawing on its tracker
// (§forgejo/reconciliation/the-tracker-block). A sweep that starts while
// another is in flight is skipped (§forgejo/reconciliation/scheduling).
func (e *Engine) Reconcile() {
	if !e.sweeping.CompareAndSwap(false, true) {
		e.log.Info("reconciliation already in flight; skipping")
		return
	}
	defer e.sweeping.Store(false)

	repos, err := e.api.ListOrgRepositories(e.cfg.Org)
	if err != nil {
		e.log.Error("reconciliation: list repositories", "org", e.cfg.Org, "error", err)
		return
	}
	// The listing is the scope cache: the event path consults it instead
	// of fetching per delivery (§forgejo/webhook/the-scope-cache).
	e.refreshScopeCache(repos)
	// Absence retires only on a vouched exhaustion: a listing that errored
	// returned above, and one that named no repository rests on an empty
	// page rather than a reported total (§forgejo/client/listing), which
	// names no absence at all. A listing that named one proves every org
	// repository it omits gone, and those rows retire; a repository present
	// but holding no role is in the set below and keeps its rows
	// (§forgejo/state/storage, maitred#341).
	if len(repos) > 0 {
		present := make(map[string]bool, len(repos))
		for i := range repos {
			present[strings.ToLower(repos[i].FullName)] = true
		}
		e.retireRows(func(k Key) bool {
			owner, _ := splitRepo(k.Repo)
			return strings.EqualFold(owner, e.cfg.Org) && !present[strings.ToLower(k.Repo)]
		})
	}
	// The tick records the forest set before the walk below dispatches
	// any event (§forgejo/reconciliation/the-sweep,
	// §forgejo/observability/the-outcomes-view). The same set is what the
	// trackers' current-state blocks are written from — step 5 below,
	// after the walk (§forgejo/reconciliation/the-tracker-block).
	forests, enumErr := e.recordForests()
	for i := range repos {
		repo := &repos[i]
		// The sweep visits the union of both role sets, so a missed
		// delivery in an outcomes-only repository self-heals too
		// (§forgejo/reconciliation/the-sweep, §forgejo/webhook/repository-roles).
		if !rolesFromTopics(repo.Topics).any() {
			continue
		}
		issues, err := e.api.ListOpenIssues(repo.Owner, repo.Name)
		if err != nil {
			e.log.Error("reconciliation: list open issues", "repo", repo.FullName, "error", err)
			// A 404 from this endpoint also refuses a caller who can read
			// neither of the repository's trackers, so it is proof the
			// repository has gone only where this sweep's listing reported a
			// tracker on (§forgejo/client/operations, §forgejo/state/storage).
			if isNotFound(err) && (repo.HasIssues || repo.HasPullRequests) {
				e.retireRows(func(k Key) bool { return strings.EqualFold(k.Repo, repo.FullName) })
			}
		} else {
			for j := range issues {
				if issues[j].IsPull {
					continue // a pull request: the pull request list covers it
				}
				e.HandleEvent(Event{Type: EventReconcile, Repo: repo.FullName, Kind: KindIssue, Number: issues[j].Number})
			}
		}
		// A repository with the pull requests unit off refuses the pull
		// request endpoint outright (it answers 404) and cannot hold a
		// pull request, so the sweep does not ask it: the refusal is an
		// ordinary state, not a failed read
		// (§forgejo/reconciliation/the-sweep). The unit comes from the
		// listing the sweep already made; the client keeps reporting a
		// 404 as an error, so a renamed or deleted repository — whose
		// unit is on — still fails loudly (§forgejo/client/errors).
		if !repo.HasPullRequests {
			continue
		}
		pulls, err := e.api.ListOpenPullRequests(repo.Owner, repo.Name)
		if err != nil {
			e.log.Error("reconciliation: list open pull requests", "repo", repo.FullName, "error", err)
		} else {
			for j := range pulls {
				e.HandleEvent(Event{Type: EventReconcile, Repo: repo.FullName, Kind: KindPR, Number: pulls[j].Number})
			}
		}
	}
	// Step 5: the tick pays for the drawings so no request path does
	// (§forgejo/reconciliation/the-tracker-block). The walk comes first
	// because the drawing is the one step no decision waits on: on a forge
	// that has gone slow, gathering N forests' graphs — one blocks read per
	// row, each behind the client's timeout — must not stand between the
	// sweep and its first decision. A forest whose write fails is logged and
	// skipped, never fatal to the tick.
	if enumErr == nil {
		e.writeTrackerBlocks(forests, time.Now())
	}
}

// retireRows deletes the stored rows match selects and logs each
// repository's count, so a retirement says how many rows left the store
// (§forgejo/state/storage, maitred#341).
func (e *Engine) retireRows(match func(Key) bool) {
	counts, err := e.store.retire(match)
	if err != nil {
		e.log.Error("reconciliation: retire watermark rows", "error", err)
	}
	for repo, n := range counts {
		e.log.Info("reconciliation: retired watermark rows", "repo", repo, "count", n)
	}
}

// Start begins the reconciliation sweep: it runs once immediately, then
// on every ReconcileInterval tick — and on every manual start this
// process signals through FireSweep
// (§forgejo/reconciliation/scheduling,
// §forgejo/observability/triggering-a-sweep).
func (e *Engine) Start() {
	e.schedMu.Lock()
	defer e.schedMu.Unlock()
	if e.stopCh != nil {
		return
	}
	e.stopCh = make(chan struct{})
	e.doneCh = make(chan struct{})
	e.startCh = make(chan struct{}, 1)
	go e.sweepLoop()
}

// Stop halts the reconciliation sweep and waits for the in-flight
// sweep, if any, to finish — including one started by hand, because
// the sweep loop owns every start (§forgejo/reconciliation/scheduling,
// §forgejo/observability/triggering-a-sweep). The scheduling channel
// values are all read and written under schedMu here, as they are in
// Start and FireSweep; the wait on done happens outside the lock, so
// the mutex is never held through a sweep. It is a no-op when the
// engine was never started.
func (e *Engine) Stop() {
	e.schedMu.Lock()
	if e.stopCh == nil {
		e.schedMu.Unlock()
		return
	}
	close(e.stopCh)
	done := e.doneCh
	e.schedMu.Unlock()
	<-done
	e.schedMu.Lock()
	e.stopCh, e.doneCh, e.startCh = nil, nil, nil
	e.schedMu.Unlock()
}

// sweepLoop runs the sweep once, then on every tick and on every
// manual start signal, until Stop. A manual start is a sweep start
// like any other. The signal carries no id, so every id the catalog
// accepts runs the reconciliation sweep it holds today; a second entry
// (§forgejo/observability/triggering-a-sweep) leaves the dashboard and
// the endpoint alone but must give startCh an id to carry and dispatch
// on it here.
// The ticker is created before the first sweep so that every tick
// belongs to the interval as counted from the engine's start: a first
// sweep that keeps busy would otherwise push the whole schedule out by
// its own length, and with it the moment the outcomes view's set is
// next refreshed (§forgejo/observability/the-outcomes-view).
func (e *Engine) sweepLoop() {
	defer close(e.doneCh)
	t := time.NewTicker(e.cfg.ReconcileInterval)
	defer t.Stop()
	e.Reconcile()
	for {
		select {
		case <-t.C:
			e.Reconcile()
		case <-e.startCh:
			e.Reconcile()
		case <-e.stopCh:
			// A start accepted before Stop closed stopCh may still sit
			// buffered: run it rather than drop it, because Stop is
			// already waiting doneCh and so waits this sweep out
			// (§forgejo/observability/triggering-a-sweep: no start is
			// ever accepted that nothing would wait out).
			select {
			case <-e.startCh:
				e.Reconcile()
			default:
			}
			return
		}
	}
}

// hasTopic reports whether topics contains topic.
func hasTopic(topics []string, topic string) bool {
	for _, t := range topics {
		if t == topic {
			return true
		}
	}
	return false
}
