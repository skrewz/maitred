package forgejo

import (
	"errors"
	"os"
	"path/filepath"
	"reflect"
	"strconv"
	"strings"
	"testing"
	"time"
)

// The re-check is the event path acting on the invalidation map: the objects a
// delivery could have made ready, beside the object whose delivery arrived,
// are decided within that delivery rather than on the next sweep tick
// (§forgejo/webhook/the-re-check, §forgejo/decisions/invalidation-map).

// newlyUnblockedRoot wires a closed issue 7 whose only blocked issue is an
// open `ideation` root, issue 10 — the shape the cascade's emission cannot
// answer for, a root being never an implement candidate
// (§forgejo/decisions/unblock-cascade).
func newlyUnblockedRoot(api *fakeAPI, repo string) {
	// A forest's rows are asked in a repository holding the outcomes role,
	// which is where its root lives (§forgejo/webhook/repository-roles).
	api.repos = append(api.repos, testRepoBothRoles(repo))
	root := testIssue(10, "open")
	root.Labels = append(root.Labels, LabelIdeation)
	blocker := testIssue(7, "closed")
	if repo != "o/r" {
		root.Repository = repo
		root.HTMLURL = "https://forge.example.com/" + repo + "/issues/10"
		blocker.Repository = repo
	}
	api.issues[7] = blocker
	api.issues[10] = root
	api.blocks[7] = []Issue{*root}
	api.deps[10] = []Issue{*testIssue(7, "closed")}
}

// TestRecheck_CloseCommissionsTheRootItUnblocks: a close reaches the root it
// newly unblocks through the map, and the root's `decompose` row — digest gate
// and all — answers in that delivery instead of on the next tick
// (§forgejo/webhook/the-re-check, §forgejo/decisions/actionable-state-digest).
func TestRecheck_CloseCommissionsTheRootItUnblocks(t *testing.T) {
	eng, api, q, _ := newTestEngine(t)
	h := NewHandler(eng, "s3cret", nil)
	newlyUnblockedRoot(api, "o/r")

	if rec := serve(t, h, signedRequest(t, "s3cret", "issues", "closed", issuePayload("o/r", 7, "closed"))); rec.Code != 204 {
		t.Fatalf("status = %d, want 204", rec.Code)
	}
	tasks := q.all()
	if len(tasks) != 1 {
		t.Fatalf("got %d tasks, want 1 (decompose for the newly unblocked root); all = %+v", len(tasks), tasks)
	}
	if !strings.Contains(tasks[0].Prompt, "action="+string(ActionDecompose)+" repo=o/r kind=issue number=10") {
		t.Errorf("prompt = %q, want decompose for issue 10", tasks[0].Prompt)
	}
	row := decisionFor(t, eng, Key{Repo: "o/r", Kind: KindIssue, Number: 10})
	if !row.Dispatched {
		t.Errorf("the root's row = %+v, want the re-check's dispatch", row)
	}
	if want := "re-check readied by o/r#7 (issue_closed)"; !strings.Contains(row.Reason, want) {
		t.Errorf("reason = %q, want it to name %q", row.Reason, want)
	}
}

// TestRecheck_TheSweepAfterwardsDecidesNothingNew: the re-check is the decision
// the sweep would otherwise have made, so the tick that follows such a delivery
// finds the digest recorded and dispatches nothing
// (§forgejo/webhook/the-re-check, §forgejo/reconciliation/the-state-is-the-watermark).
func TestRecheck_TheSweepAfterwardsDecidesNothingNew(t *testing.T) {
	eng, api, q, _ := newTestEngine(t)
	h := NewHandler(eng, "s3cret", nil)
	newlyUnblockedRoot(api, "o/r")
	serve(t, h, signedRequest(t, "s3cret", "issues", "closed", issuePayload("o/r", 7, "closed")))
	if got := len(q.all()); got != 1 {
		t.Fatalf("got %d tasks from the delivery, want 1", got)
	}

	eng.HandleEvent(Event{Type: EventReconcile, Repo: "o/r", Kind: KindIssue, Number: 10, Sender: "alice"})
	if got := len(q.all()); got != 1 {
		t.Errorf("the sweep after the re-check added %d dispatches, want none", got-1)
	}
}

// TestRecheck_RecordedDecisionDispatchesNothing: re-checking an object whose
// decision the watermark already records dispatches nothing, and the record
// says a re-check decided nothing rather than the object's own delivery
// deciding it (§forgejo/webhook/the-re-check, §forgejo/state/watermark).
func TestRecheck_RecordedDecisionDispatchesNothing(t *testing.T) {
	eng, api, q, store := newTestEngine(t)
	h := NewHandler(eng, "s3cret", nil)
	api.issues[7] = testIssue(7, "closed")
	api.issues[10] = testIssue(10, "open")
	api.blocks[7] = []Issue{*testIssue(10, "open")}
	api.deps[10] = []Issue{*testIssue(7, "closed")}
	// The watermark records a landed implement at the digest the ordinary row
	// derives from this state, with the instant the re-fire bound paces on
	// (§forgejo/state/watermark, §forgejo/decisions/loop-prevention).
	ev, st, err := eng.refetch(Event{Type: EventReconcile, Repo: "o/r", Kind: KindIssue, Number: 10})
	if err != nil {
		t.Fatalf("refetch: %v", err)
	}
	fired := time.Now()
	key := Key{Repo: "o/r", Kind: KindIssue, Number: 10}
	if err := store.Save(key, Watermark{Action: string(ActionImplement), Revision: digestFor(ActionImplement, ev, st), FiredAt: &fired}); err != nil {
		t.Fatalf("Save: %v", err)
	}

	serve(t, h, signedRequest(t, "s3cret", "issues", "closed", issuePayload("o/r", 7, "closed")))
	if got := len(q.all()); got != 0 {
		t.Fatalf("got %d tasks, want none (already dispatched at this digest)", got)
	}
	row := decisionFor(t, eng, key)
	if row.Dispatched {
		t.Errorf("the re-check dispatched %+v, want nothing", row)
	}
	if want := "re-check readied by o/r#7 (issue_closed)"; !strings.Contains(row.Reason, want) {
		t.Errorf("reason = %q, want it to name %q", row.Reason, want)
	}
}

// TestRecheck_TheReachedObjectsOwnRepositoryDecidesAdmissibility: the close's
// own repository is not the one whose roles answer for the object reached —
// where those roles admit the action it dispatches there, and where they name
// no role at all the re-check holds off without paying the read
// (§forgejo/webhook/repository-roles, §forgejo/webhook/the-re-check).
func TestRecheck_TheReachedObjectsOwnRepositoryDecidesAdmissibility(t *testing.T) {
	t.Run("the roles admit it across the repository", func(t *testing.T) {
		eng, api, q, _ := newTestEngine(t)
		h := NewHandler(eng, "s3cret", nil)
		newlyUnblockedRoot(api, "o/other")
		serve(t, h, signedRequest(t, "s3cret", "issues", "closed", issuePayload("o/r", 7, "closed")))
		tasks := q.all()
		if len(tasks) != 1 {
			t.Fatalf("got %d tasks, want 1 (decompose for o/other#10); all = %+v", len(tasks), tasks)
		}
		if !strings.Contains(tasks[0].Prompt, "action="+string(ActionDecompose)+" repo=o/other") {
			t.Errorf("prompt = %q, want decompose for o/other's root", tasks[0].Prompt)
		}
	})
	t.Run("the repository holds no role", func(t *testing.T) {
		eng, api, q, _ := newTestEngine(t)
		h := NewHandler(eng, "s3cret", nil)
		newlyUnblockedRoot(api, "o/other")
		// o/other is out of the role set: the cascade still walks to it, and
		// the re-check asks its roles before its read
		// (§forgejo/webhook/repository-roles).
		api.repos = api.repos[:1]
		serve(t, h, signedRequest(t, "s3cret", "issues", "closed", issuePayload("o/r", 7, "closed")))
		if got := len(q.all()); got != 0 {
			t.Fatalf("got %d tasks, want none from a repository holding no role", got)
		}
		row := decisionFor(t, eng, Key{Repo: "o/other", Kind: KindIssue, Number: 10})
		if want := "holds no maitred role"; !strings.Contains(row.Reason, want) {
			t.Errorf("reason = %q, want it to name %q", row.Reason, want)
		}
		if n := api.callCount("GetIssue:o/other/10"); n != 0 {
			t.Errorf("the re-check paid %d reads of an object outside the remit, want none", n)
		}
	})
}

// TestRecheck_ACloseFromAnInertRepositoryReachesIntoTheRemit: the inert close
// runs the cascade through the graph, so the objects it newly unblocked are
// re-checked on that path too — each judged by the roles of the repository it
// stands in, while the close's own repository, holding no role, admits nothing
// (§forgejo/webhook/repository-roles, §forgejo/webhook/the-re-check).
func TestRecheck_ACloseFromAnInertRepositoryReachesIntoTheRemit(t *testing.T) {
	eng, api, q, _ := newTestEngine(t)
	h := NewHandler(eng, "s3cret", nil)
	newlyUnblockedRoot(api, "o/r")
	// The closing issue stands in a repository no maitred role names; the root
	// it newly unblocked stands in one that does.
	inert := testIssue(7, "closed")
	inert.Repository = "o/off"
	inert.HTMLURL = "https://forge.example.com/o/off/issues/7"
	api.issues[7] = inert

	if rec := serve(t, h, signedRequest(t, "s3cret", "issues", "closed", issuePayload("o/off", 7, "closed"))); rec.Code != 204 {
		t.Fatalf("status = %d, want 204", rec.Code)
	}
	tasks := q.all()
	if len(tasks) != 1 {
		t.Fatalf("got %d tasks, want 1 (decompose for the newly unblocked root); all = %+v", len(tasks), tasks)
	}
	if !strings.Contains(tasks[0].Prompt, "action="+string(ActionDecompose)+" repo=o/r kind=issue number=10") {
		t.Errorf("prompt = %q, want decompose for issue 10", tasks[0].Prompt)
	}
	row := decisionFor(t, eng, Key{Repo: "o/r", Kind: KindIssue, Number: 10})
	if want := "re-check readied by o/off#7 (issue_closed)"; !strings.Contains(row.Reason, want) {
		t.Errorf("reason = %q, want it to name %q", row.Reason, want)
	}
}

// TestRecheck_AFailedReadIsAHoldOffTheSweepAsksAgain: a re-check whose
// re-fetch fails dispatches nothing, records the unread read by name, and
// leaves the object to the next sweep — a partial read never reaches the queue
// (§forgejo/webhook/the-pipeline, §forgejo/webhook/the-re-check).
func TestRecheck_AFailedReadIsAHoldOffTheSweepAsksAgain(t *testing.T) {
	eng, api, q, _ := newTestEngine(t)
	h := NewHandler(eng, "s3cret", nil)
	newlyUnblockedRoot(api, "o/r")
	api.getIssueErrOn = map[int]error{10: errors.New("issue endpoint down")}

	serve(t, h, signedRequest(t, "s3cret", "issues", "closed", issuePayload("o/r", 7, "closed")))
	if got := len(q.all()); got != 0 {
		t.Fatalf("got %d tasks, want none from a read that failed", got)
	}
	row := decisionFor(t, eng, Key{Repo: "o/r", Kind: KindIssue, Number: 10})
	if row.Dispatched {
		t.Errorf("the re-check dispatched %+v, want a hold-off", row)
	}
	for _, want := range []string{"re-check readied by o/r#7", "could not be proven", "reconciliation sweep"} {
		if !strings.Contains(row.Reason, want) {
			t.Errorf("reason = %q, want it to name %q", row.Reason, want)
		}
	}
}

// TestRecheck_ALegWhoseWatermarkCouldNotBeSavedIsDecidedInThatDelivery: a
// cascade leg whose dispatch reached the queue but whose watermark save failed
// did not land cleanly, so the object it emitted for is decided by the re-check
// rather than left to the tick — and the re-fire bound, not the watermark, is
// what keeps that second attempt from being a second dispatch
// (§forgejo/webhook/the-re-check, §forgejo/state/lossiness).
func TestRecheck_ALegWhoseWatermarkCouldNotBeSavedIsDecidedInThatDelivery(t *testing.T) {
	eng, api, q, store := newTestEngine(t)
	h := NewHandler(eng, "s3cret", nil)
	api.issues[7] = testIssue(7, "closed")
	api.issues[10] = testIssue(10, "open")
	api.blocks[7] = []Issue{*testIssue(10, "open")}
	api.deps[10] = []Issue{*testIssue(7, "closed")}
	// The leg's dispatch lands and the save that follows it does not: the key's
	// watermark file is a directory, so the atomic rename cannot replace it and
	// the store reports the failure it reports anywhere else
	// (§forgejo/state/storage).
	key := Key{Repo: "o/r", Kind: KindIssue, Number: 10}
	if err := os.Mkdir(filepath.Join(store.dir, key.fileName()), 0o755); err != nil {
		t.Fatalf("Mkdir: %v", err)
	}

	if rec := serve(t, h, signedRequest(t, "s3cret", "issues", "closed", issuePayload("o/r", 7, "closed"))); rec.Code != 204 {
		t.Fatalf("status = %d, want 204", rec.Code)
	}
	if got := len(q.all()); got != 1 {
		t.Fatalf("got %d tasks, want the leg's one dispatch, not a second from the re-check", got)
	}
	row := decisionFor(t, eng, key)
	if want := "re-check readied by o/r#7 (issue_closed)"; !strings.Contains(row.Reason, want) {
		t.Errorf("reason = %q, want the leg that lost its save to hand the object to the re-check (%q)", row.Reason, want)
	}
}

// TestRecheck_ADeliveryReachesOnlyWhatItsBudgetPays: the objects one delivery
// re-checks are bounded, and the object the budget cannot pay is recorded as
// left to the sweep rather than read on demand — the fan-out the map opens is
// priced, not free (§forgejo/webhook/the-re-check,
// §forgejo/decisions/unblock-cascade, s-git/maitred#295).
func TestRecheck_ADeliveryReachesOnlyWhatItsBudgetPays(t *testing.T) {
	eng, api, _, _ := newTestEngine(t)
	var reached []Key
	for n := 10; n < 10+maxRecheckObjects+1; n++ {
		api.issues[n] = testIssue(n, "open")
		api.deps[n] = []Issue{*testIssue(7, "closed")}
		reached = append(reached, Key{Repo: "o/r", Kind: KindIssue, Number: n})
	}
	cause := Event{Type: EventIssueClosed, Repo: "o/r", Kind: KindIssue, Number: 7}
	eng.recheckReadied(cause, reached)

	for _, k := range reached[:maxRecheckObjects] {
		if n := api.callCount("GetIssue:r/" + strconv.Itoa(k.Number)); n != 1 {
			t.Errorf("%s paid %d reads, want the one the budget pays", k, n)
		}
	}
	left := reached[maxRecheckObjects]
	if n := api.callCount("GetIssue:r/" + strconv.Itoa(left.Number)); n != 0 {
		t.Errorf("%s paid %d reads past the budget, want none", left, n)
	}
	row := decisionFor(t, eng, left)
	if row.Dispatched {
		t.Errorf("the object past the budget dispatched %+v, want a hold-off", row)
	}
	for _, want := range []string{"re-check budget spent", "reconciliation sweep", "re-check readied by o/r#7"} {
		if !strings.Contains(row.Reason, want) {
			t.Errorf("reason = %q, want it to name %q", row.Reason, want)
		}
	}
}

// TestRecheck_AnEntryNamingNothingCostsNoRead: what the map leaves alone costs
// nothing. An entry stated over the delivered object, an entry naming
// nothing, and an entry the map never states over the newly unblocked all reach
// no other object's read (§forgejo/decisions/invalidation-map,
// §forgejo/webhook/event-mapping).
func TestRecheck_AnEntryNamingNothingCostsNoRead(t *testing.T) {
	t.Run("an entry over the delivered object", func(t *testing.T) {
		eng, api, q, _ := newTestEngine(t)
		h := NewHandler(eng, "s3cret", nil)
		api.issues[7] = testIssue(7, "open")
		api.issues[10] = testIssue(10, "open")
		api.blocks[7] = []Issue{*testIssue(10, "open")}
		serve(t, h, signedRequest(t, "s3cret", "issue_comment", "created", issuePayload("o/r", 7, "created")))
		// What a whole delivery costs when its entry is stated over the delivered
		// object: the step reads nothing, so the re-check adds no read to the
		// path it is on. The guard that refuses a reached object for any other
		// entry is pinned by its own subtest below, since no delivery but a close
		// or a merge populates the reached set at all.
		if n := api.callCount("GetIssue:o/r/10"); n != 0 {
			t.Errorf("the delivery paid %d reads of issue 10, want none: an activity readies the delivered object alone", n)
		}
		if len(q.all()) == 0 {
			t.Error("the delivered object's own decision dispatched nothing; the re-check must not replace it")
		}
	})
	t.Run("an entry the map does not state over the newly unblocked", func(t *testing.T) {
		eng, api, _, _ := newTestEngine(t)
		api.issues[10] = testIssue(10, "open")
		// Reached beside the delivered object, though this entry is not stated
		// over what a close newly unblocked: the map is what decides whether
		// anything happens at all, whatever the reached slice happens to hold
		// (§forgejo/decisions/invalidation-map).
		eng.recheckReadied(Event{Type: EventIssueCommented, Repo: "o/r", Kind: KindIssue, Number: 7},
			[]Key{{Repo: "o/r", Kind: KindIssue, Number: 10}})
		if n := api.callCount("GetIssue:r/10"); n != 0 {
			t.Errorf("the delivery paid %d reads of issue 10, want none: no entry but the close's reaches beside its object", n)
		}
	})
	t.Run("an entry naming nothing", func(t *testing.T) {
		eng, api, q, _ := newTestEngine(t)
		h := NewHandler(eng, "s3cret", nil)
		api.pulls[9] = testPR(9, "closed", false)
		api.issues[10] = testIssue(10, "open")
		serve(t, h, signedRequest(t, "s3cret", "pull_request", "closed", prPayload("o/r", 9, "closed")))
		if len(q.all()) != 0 {
			t.Errorf("got %d tasks, want none: a pull request closed without merging decides nothing", len(q.all()))
		}
		if n := api.callCount("GetIssue:o/r/10"); n != 0 {
			t.Errorf("the delivery paid %d reads of issue 10, want none", n)
		}
	})
}

// TestRecheck_AMergedDeliveryReachesThroughTheRefinedEvent: a pull request
// closed is a merge only once the re-fetch says so, and it is the merge's
// entry — not the close's empty one — that says what the delivery readied
// (§forgejo/webhook/re-fetch, §forgejo/webhook/the-re-check).
func TestRecheck_AMergedDeliveryReachesThroughTheRefinedEvent(t *testing.T) {
	eng, api, q, _ := newTestEngine(t)
	h := NewHandler(eng, "s3cret", nil)
	api.repos = []Repository{testRepoBothRoles("o/r")}
	pr := testPR(9, "closed", true)
	pr.Merged = true
	api.pulls[9] = pr
	root := testIssue(10, "open")
	root.Labels = append(root.Labels, LabelIdeation)
	api.issues[7] = testIssue(7, "closed")
	api.issues[10] = root
	api.blocks[9] = []Issue{*testIssue(7, "closed")}
	api.blocks[7] = []Issue{*root}
	api.deps[10] = []Issue{*testIssue(7, "closed")}

	serve(t, h, signedRequest(t, "s3cret", "pull_request", "closed", prPayload("o/r", 9, "closed")))
	tasks := q.all()
	if len(tasks) != 1 {
		t.Fatalf("got %d tasks, want 1 (decompose for the root the merge unblocked); all = %+v", len(tasks), tasks)
	}
	if !strings.Contains(tasks[0].Prompt, "action="+string(ActionDecompose)) {
		t.Errorf("prompt = %q, want decompose for the newly unblocked root", tasks[0].Prompt)
	}
}

// TestReadiedBy_TheMapDecidesWhetherTheWalkRuns pins that the cascade's walk is
// the close entry's `over` resolved rather than a path the close rows walk
// beside the map: where the entry is stated over the issues a close newly
// unblocked, its emissions and hold-offs are the delivery's answer, and where
// the entry is stated over the delivered object, names nothing, or stands no at
// all, the graph in hand is never walked — the map is what decides whether the
// walk runs at all (§forgejo/decisions/invalidation-map,
// §forgejo/decisions/unblock-cascade, s-git/maitred#256).
func TestReadiedBy_TheMapDecidesWhetherTheWalkRuns(t *testing.T) {
	// Issue 7 closed, gating a work item 10 it leaves free to move and a
	// tracker 11 an open sibling still holds: one emission and one still-
	// blocked hold-off, whichever delivery asks the graph of them.
	root := &IssueNode{
		Issue: Issue{Number: 7, State: "closed", Repository: "o/r"},
		Blocks: []IssueNode{
			{
				Issue:    Issue{Number: 10, State: "open", Repository: "o/r"},
				Blockers: []IssueNode{{Issue: Issue{Number: 7, State: "closed", Repository: "o/r"}}},
			},
			{
				Issue: Issue{Number: 11, State: "open", Repository: "o/r", Labels: []string{LabelOutcome}},
				Blockers: []IssueNode{
					{Issue: Issue{Number: 7, State: "closed", Repository: "o/r"}},
					{Issue: Issue{Number: 8, State: "open", Repository: "o/r"}},
				},
			},
		},
	}
	st := State{CascadeRoot: root}
	want := []CascadeDispatch{{Key: Key{Repo: "o/r", Kind: KindIssue, Number: 10}, Action: ActionImplement}}

	t.Run("the close's entry walks the graph", func(t *testing.T) {
		emissions, holds := readiedBy(Event{Type: EventIssueClosed, Repo: "o/r", Kind: KindIssue, Number: 7}, st)
		if !reflect.DeepEqual(emissions, want) {
			t.Errorf("emissions = %v, want %v", emissions, want)
		}
		if len(holds) != 1 || holds[0].Key.Number != 11 {
			t.Errorf("holds = %+v, want the tracker the walk left still blocked", holds)
		}
	})

	// A merged pull request's entry is stated over the same objects, and the
	// connected issue the merge auto-closed is the root it walks from
	// (§forgejo/webhook/re-fetch, §forgejo/decisions/unblock-cascade).
	t.Run("the merge's entry walks the same graph", func(t *testing.T) {
		emissions, _ := readiedBy(Event{Type: EventPRMerged, Repo: "o/r", Kind: KindPR, Number: 9}, st)
		if !reflect.DeepEqual(emissions, want) {
			t.Errorf("emissions = %v, want %v", emissions, want)
		}
	})

	for _, tt := range []struct {
		name string
		typ  EventType
	}{
		{"an entry stated over the delivered object", EventIssueCommented},
		{"an entry naming nothing", EventPRClosed},
	} {
		t.Run(tt.name, func(t *testing.T) {
			ev := Event{Type: tt.typ, Repo: "o/r", Kind: KindIssue, Number: 7}
			emissions, holds := readiedBy(ev, st)
			if emissions != nil || holds != nil {
				t.Errorf("readiedBy(%v) = %v, %+v, want nothing: the entry does not reach beside its object", tt.typ, emissions, holds)
			}
		})
	}

	// The entry's `over` says the walk runs; the graph in hand is what says it
	// can. A close the re-fetch disproved left no root, and with none the entry
	// resolves to nothing rather than to a graph the delivery never read
	// (§forgejo/webhook/re-fetch).
	t.Run("an entry whose graph the delivery does not hold", func(t *testing.T) {
		emissions, holds := readiedBy(Event{Type: EventIssueClosed, Repo: "o/r", Kind: KindIssue, Number: 7}, State{Issue: openIssue()})
		if emissions != nil || holds != nil {
			t.Errorf("readiedBy with no graph in hand = %v, %+v, want nothing", emissions, holds)
		}
	})
}
