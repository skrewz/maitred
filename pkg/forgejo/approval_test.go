package forgejo

import (
	"errors"
	"os"
	"slices"
	"strconv"
	"strings"
	"testing"
)

// Fixtures and tests for the forest approval gate: the rule that a
// member of a commissioned forest starts implementation work only when
// the tracker's standing approval covers it — a fact about the graph,
// the coverage record read back from the forest's slot beside its
// digest, and never a clock (§forgejo/decisions/actions,
// §forgejo/state/forest-digest, s-git/maitred#332).
//
// The fixture forest: root #51 (o/r, ideation, closed — commissioned)
// gates tracker #71 (o/out, outcome, open) and members #80, #81 and #82
// (o/r, work items), each member blocked by the closed root alone.
// Members #80 and #81 stood in the forest when the tracker last stood
// approved; #82 is the newcomer the gate holds.

const (
	approvalRoot     = 51
	approvalTracker  = 71
	approvalNewcomer = 82
)

func approvalIssue(repo string, number int, state string, labels ...string) Issue {
	return Issue{
		Number:     number,
		State:      state,
		Labels:     labels,
		Repository: repo,
		UpdatedAt:  testUpdatedAt,
	}
}

// approvalForest loads api with the fixture forest standing approved
// while member #82 — gained after the verdict — stands outside the
// coverage record. It returns the newcomer and the standing member.
func approvalForest(t *testing.T, api *fakeAPI) (newcomer, standing Issue) {
	t.Helper()
	api.repos = []Repository{testRepo("o/r"), outcomesRepo("o/out")}
	root := approvalIssue("o/r", approvalRoot, "closed", LabelIdeation)
	root.Body = "the commissioning ask"
	tracker := approvalIssue("o/out", approvalTracker, "open", LabelOutcome, LabelApprovedForest)
	standing = approvalIssue("o/r", 80, "open", LabelAgenticAutoMerge)
	other := approvalIssue("o/r", 81, "open", LabelAgenticAutoMerge)
	newcomer = approvalIssue("o/r", approvalNewcomer, "open", LabelAgenticAutoMerge)
	api.issues[root.Number] = &root
	api.issues[tracker.Number] = &tracker
	api.issues[standing.Number] = &standing
	api.issues[other.Number] = &other
	api.issues[newcomer.Number] = &newcomer
	api.blocks[approvalRoot] = []Issue{tracker, standing, other, newcomer}
	rootRow := root
	rootRow.Body = ""
	api.deps[tracker.Number] = []Issue{rootRow, standing, other, newcomer}
	for _, m := range []Issue{standing, other, newcomer} {
		api.deps[m.Number] = []Issue{rootRow}
	}
	return newcomer, standing
}

// approvalRecord writes the coverage record the last approval-reading
// landed: the members named, beside the digest given, into the forest's
// slot (§forgejo/state/forest-digest, s-git/maitred#332).
func approvalRecord(t *testing.T, store *Store, members []string, digest string) {
	t.Helper()
	if err := store.Save(ForestKey("o/r", approvalRoot), Watermark{
		Digest:          digest,
		ApprovedMembers: members,
	}); err != nil {
		t.Fatalf("save forest slot: %v", err)
	}
}

// approvalGate is the gate the assembly answers with for member #7 of a
// forest whose tracker stands under the labels given: the coverage
// record, in the shape the slot holds it, carrying that member exactly
// when covered says it does, and no record at all when everApproved
// says no approval ever stood (§forgejo/state/forest-digest,
// s-git/maitred#332).
func approvalGate(approved, unapproved, covered, everApproved bool) *ForestApprovalGate {
	g := &ForestApprovalGate{
		TrackerRepo:   "o/out",
		TrackerNumber: approvalTracker,
		Approved:      approved,
		Unapproved:    unapproved,
		Member:        "o/r#7",
	}
	if everApproved {
		g.ApprovedMembers = []string{"o/r#60"}
		if covered {
			g.ApprovedMembers = append(g.ApprovedMembers, g.Member)
		}
	}
	return g
}

// corruptForestSlot makes the forest's slot unreadable — a file that
// will not parse, which is what a torn write or a hand-edited store
// leaves — so a test can ask what the engine does when the coverage
// record cannot be read at all (§forgejo/state/lossiness,
// s-git/maitred#332).
func corruptForestSlot(t *testing.T, store *Store, repo string, rootNumber int) {
	t.Helper()
	if err := os.WriteFile(store.slotFile(ForestKey(repo, rootNumber)), []byte("{ not the slot's json"), 0o600); err != nil {
		t.Fatalf("corrupt the forest slot: %v", err)
	}
}

// approvalMemberState is the Decide-level state of an open, unblocked
// work item gated by the fixture's closed root.
func approvalMemberState(issue *Issue) State {
	return State{
		ReviewLenses:           testLenses,
		ForestReviewerIdentity: "forest-reviewer",
		Issue:                  issue,
		Blockers: []Issue{{
			Number: approvalRoot, State: "closed", Repository: "o/r", Labels: []string{LabelIdeation},
		}},
	}
}

// TestDecide_ForestApprovalGate_ImplementRows states the gate member by
// member: the rejection holds the whole forest, the approval releases
// exactly the members its read covered, a forest gained since the read
// waits for the one the engine owes, and a forest no approval has ever
// stood over — and an issue no forest claims at all — is dispatched
// exactly as before, a review being no prerequisite for work to start
// (s-git/maitred#332).
func TestDecide_ForestApprovalGate_ImplementRows(t *testing.T) {
	member := approvalIssue("o/r", 7, "open", LabelAgenticAutoMerge)
	cases := []struct {
		name         string
		gate         *ForestApprovalGate
		wantDispatch bool
		wantReason   string
		noReviewer   bool
	}{
		{
			name:         "an issue no forest claims dispatches as today",
			gate:         nil,
			wantDispatch: true,
		},
		{
			name:       "a tracker standing under the rejection holds every member",
			gate:       approvalGate(false, true, true, true),
			wantReason: "standing under " + LabelUnapprovedForest,
		},
		{
			name:       "the rejection holds even the members an older approval covered",
			gate:       approvalGate(false, true, true, true),
			wantReason: "holds every member",
		},
		{
			name:         "a member the standing approval covers dispatches as today",
			gate:         approvalGate(true, false, true, true),
			wantDispatch: true,
		},
		{
			name:       "a member gained after the verdict waits for the fresh read",
			gate:       approvalGate(true, false, false, true),
			wantReason: "the standing approval does not cover the member",
		},
		{
			name:       "a verdict no read has stamped yet holds its members the same way",
			gate:       approvalGate(true, false, false, false),
			wantReason: "forest is owed the fresh read",
		},
		{
			name:         "a cleared verdict releases the members the last approval covered",
			gate:         approvalGate(false, false, true, true),
			wantDispatch: true,
		},
		{
			name:       "a member gained since any approval waits under a cleared verdict too",
			gate:       approvalGate(false, false, false, true),
			wantReason: "gained since the forest last stood approved",
		},
		{
			name:         "a forest no approval ever stood over is dispatched as before",
			gate:         approvalGate(false, false, false, false),
			wantDispatch: true,
		},
		{
			name:         "no reviewer identity declared, the read belongs to no login and no member waits on it",
			gate:         approvalGate(true, false, false, true),
			wantDispatch: true,
			noReviewer:   true,
		},
		{
			name:       "the rejection holds its members whatever the config declares",
			gate:       approvalGate(false, true, false, true),
			wantReason: "holds every member",
			noReviewer: true,
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			st := approvalMemberState(&member)
			if tc.noReviewer {
				st.ForestReviewerIdentity = ""
			}
			st.ForestApproval = tc.gate
			d := Decide(issueEvent(EventReconcile), st, nil)
			if tc.wantDispatch {
				if d.Action != ActionImplement || !d.Dispatched {
					t.Fatalf("decision = %+v, want the implement the row always landed", d)
				}
				return
			}
			if d.Dispatched {
				t.Fatalf("decision = %+v, want implement held off", d)
			}
			if !strings.Contains(d.Reason, "o/out#"+strconv.Itoa(approvalTracker)) || !strings.Contains(d.Reason, tc.wantReason) {
				t.Errorf("reason = %q, want it to name the tracker o/out/%d and %q",
					d.Reason, approvalTracker, tc.wantReason)
			}
		})
	}
}

// TestDecide_ForestReview_OwesAFreshReadForAnUncoveredMember states the
// one exception beside the stable state: a tracker standing approved
// while its forest holds a member the standing approval does not cover
// is dispatched for the read that would cover it, naming the member and
// the identity; a forest whose every member is covered stays as quiet
// as the stable state always kept it (§forgejo/decisions/transition-table,
// s-git/maitred#332).
func TestDecide_ForestReview_OwesAFreshReadForAnUncoveredMember(t *testing.T) {
	coveredGate := func(members, covered []string) *ForestDigestGate {
		g := digestGateObservation()
		g.Approved = true
		g.Members = members
		g.ApprovedMembers = covered
		return g
	}
	tracker := approvedTracker(trackerIssue())
	t.Run("an approved forest with an uncovered member is owed the read", func(t *testing.T) {
		st := commissionedTrackerFixture()
		st.Issue = tracker
		st.ForestGate = coveredGate([]string{"o/r#80", "o/r#82"}, []string{"o/r#80"})
		st.ForestReviewerIdentity = "forest-reviewer"
		d := Decide(issueEvent(EventReconcile), st, nil)
		if d.Action != ActionForestReview || !d.Dispatched {
			t.Fatalf("decision = %+v, want the fresh read the forest owes", d)
		}
		if !strings.Contains(d.Reason, "o/r#82") || !strings.Contains(d.Reason, "fresh read") ||
			!strings.Contains(d.Reason, "forest-reviewer") {
			t.Errorf("reason = %q, want it to name the uncovered member, the fresh read and the identity", d.Reason)
		}
	})
	t.Run("an approved forest whose members are all covered stays quiet", func(t *testing.T) {
		st := commissionedTrackerFixture()
		st.Issue = tracker
		st.ForestGate = coveredGate([]string{"o/r#80", "o/r#82"}, []string{"o/r#80", "o/r#82"})
		st.ForestReviewerIdentity = "forest-reviewer"
		if d := Decide(issueEvent(EventReconcile), st, nil); d.Action == ActionForestReview {
			t.Fatalf("decision = %+v, want the stable state a covered forest holds", d)
		}
	})
	t.Run("an approved forest with no observation stays quiet on this path", func(t *testing.T) {
		// The relabel's path arms no gate; the sweep, where the gate is
		// armed, is where the owed read is asked.
		st := commissionedTrackerFixture()
		st.Issue = tracker
		st.ForestReviewerIdentity = "forest-reviewer"
		if d := Decide(issueEvent(EventIssueLabelsChanged), st, nil); d.Action == ActionForestReview {
			t.Fatalf("decision = %+v, want the stable state an unarmed gate reads as today", d)
		}
	})
	t.Run("the exception is inert without a declared reviewer identity", func(t *testing.T) {
		st := commissionedTrackerFixture()
		st.Issue = tracker
		st.ForestGate = coveredGate([]string{"o/r#82"}, nil)
		if d := Decide(issueEvent(EventReconcile), st, nil); d.Action == ActionForestReview {
			t.Fatalf("decision = %+v, want the inert row an undeclared identity leaves", d)
		}
	})
}

// TestForestApprovalGate_AssemblesTheStandingFromTheGraph reads the
// gate off the fixture graph the way every implement path assembles it:
// the verdict from the open tracker, the coverage from the forest's
// slot, and no read at all — no verdict, no tracker, no forest — on
// the boundaries the gate shares with the digest (s-git/maitred#332).
func TestForestApprovalGate_AssemblesTheStandingFromTheGraph(t *testing.T) {
	t.Run("a covered member under an approved tracker", func(t *testing.T) {
		eng, api, _, store := newTestEngine(t)
		_, standing := approvalForest(t, api)
		approvalRecord(t, store, []string{"o/r#80", "o/r#81"}, "d")
		g, err := eng.forestApprovalGate(Event{Type: EventIssueOpened, Repo: "o/r"}, &standing, api.deps[standing.Number])
		if err != nil {
			t.Fatalf("forestApprovalGate: %v", err)
		}
		if g == nil || !g.Approved || g.Unapproved || !g.coversMember() || g.ApprovedMembers == nil {
			t.Fatalf("gate = %+v, want the approval standing and the member covered by the record", g)
		}
		if g.TrackerRepo != "o/out" || g.TrackerNumber != approvalTracker {
			t.Errorf("gate tracker = %s/%d, want o/out/%d", g.TrackerRepo, g.TrackerNumber, approvalTracker)
		}
	})
	t.Run("the newcomer the record does not carry", func(t *testing.T) {
		eng, api, _, store := newTestEngine(t)
		newcomer, _ := approvalForest(t, api)
		approvalRecord(t, store, []string{"o/r#80", "o/r#81"}, "d")
		g, err := eng.forestApprovalGate(Event{Type: EventIssueOpened, Repo: "o/r"}, &newcomer, api.deps[newcomer.Number])
		if err != nil {
			t.Fatalf("forestApprovalGate: %v", err)
		}
		if g == nil || !g.Approved || g.coversMember() || g.ApprovedMembers == nil {
			t.Fatalf("gate = %+v, want the approval standing and the newcomer uncovered", g)
		}
	})
	t.Run("an issue no forest claims pays no read", func(t *testing.T) {
		eng, api, _, _ := newTestEngine(t)
		issue := approvalIssue("o/r", 90, "open", LabelAgenticAutoMerge)
		api.issues[90] = &issue
		g, err := eng.forestApprovalGate(Event{Type: EventIssueOpened, Repo: "o/r"}, &issue, nil)
		if err != nil {
			t.Fatalf("forestApprovalGate: %v", err)
		}
		if g != nil {
			t.Errorf("gate = %+v, want nil for an issue no forest claims", g)
		}
		if n := api.callCount("IssueBlocks"); n != 0 {
			t.Errorf("an unclaimed issue paid for %d IssueBlocks reads, want none at all", n)
		}
	})
	t.Run("a root blocking no open tracker stands on no verdict", func(t *testing.T) {
		eng, api, _, _ := newTestEngine(t)
		newcomer, _ := approvalForest(t, api)
		api.blocks[approvalRoot] = []Issue{
			approvalIssue("o/r", approvalRoot, "closed", LabelIdeation),
			newcomer,
		}
		g, err := eng.forestApprovalGate(Event{Type: EventIssueOpened, Repo: "o/r"}, &newcomer, api.deps[newcomer.Number])
		if err != nil {
			t.Fatalf("forestApprovalGate: %v", err)
		}
		if g != nil {
			t.Errorf("gate = %+v, want nil where no verdict can stand", g)
		}
	})
	t.Run("a closed tracker stands on no verdict either", func(t *testing.T) {
		eng, api, _, _ := newTestEngine(t)
		newcomer, _ := approvalForest(t, api)
		trackerRow := approvalIssue("o/out", approvalTracker, "closed", LabelOutcome, LabelApprovedForest)
		api.blocks[approvalRoot] = []Issue{trackerRow, newcomer}
		g, err := eng.forestApprovalGate(Event{Type: EventIssueOpened, Repo: "o/r"}, &newcomer, api.deps[newcomer.Number])
		if err != nil {
			t.Fatalf("forestApprovalGate: %v", err)
		}
		if g != nil {
			t.Errorf("gate = %+v, want nil on a verdict no open object carries", g)
		}
	})
	t.Run("an ordered forest asks its rows elsewhere", func(t *testing.T) {
		eng, api, _, _ := newTestEngine(t)
		newcomer, _ := approvalForest(t, api)
		blocked := api.blocks[approvalRoot]
		for i := range blocked {
			if blocked[i].Number == approvalRoot {
				blocked[i].Labels = append(blocked[i].Labels, LabelTeardownForest)
			}
		}
		rootRow := api.issues[approvalRoot]
		rootRow.Labels = append(rootRow.Labels, LabelTeardownForest)
		for i := range api.deps[newcomer.Number] {
			api.deps[newcomer.Number][i].State = "open"
			api.deps[newcomer.Number][i].Labels = append(api.deps[newcomer.Number][i].Labels, LabelTeardownForest)
		}
		g, err := eng.forestApprovalGate(Event{Type: EventIssueOpened, Repo: "o/r"}, &newcomer, api.deps[newcomer.Number])
		if err != nil {
			t.Fatalf("forestApprovalGate: %v", err)
		}
		if g != nil {
			t.Errorf("gate = %+v, want nil under the teardown order", g)
		}
	})
	t.Run("a tracker standing under the rejection says so", func(t *testing.T) {
		eng, api, _, store := newTestEngine(t)
		newcomer, _ := approvalForest(t, api)
		api.blocks[approvalRoot][0].Labels = []string{LabelOutcome, LabelUnapprovedForest}
		approvalRecord(t, store, []string{"o/r#80"}, "d")
		g, err := eng.forestApprovalGate(Event{Type: EventIssueOpened, Repo: "o/r"}, &newcomer, api.deps[newcomer.Number])
		if err != nil {
			t.Fatalf("forestApprovalGate: %v", err)
		}
		if g == nil || !g.Unapproved || g.Approved {
			t.Fatalf("gate = %+v, want the rejection standing", g)
		}
	})
	t.Run("an approval standing beside a stale rejection is the standing verdict", func(t *testing.T) {
		// The precedence verdictStanding states has two readers: the fold
		// beside the digest, and this gate, which pays no fold. A stale
		// rejection read as standing here would hold the whole forest off
		// while the fold that moved curation called the forest approved
		// (§forgejo/decisions/actionable-state-digest, s-git/maitred#332).
		eng, api, _, store := newTestEngine(t)
		newcomer, _ := approvalForest(t, api)
		api.blocks[approvalRoot][0].Labels = []string{LabelOutcome, LabelApprovedForest, LabelUnapprovedForest}
		approvalRecord(t, store, []string{"o/r#80"}, "d")
		g, err := eng.forestApprovalGate(Event{Type: EventIssueOpened, Repo: "o/r"}, &newcomer, api.deps[newcomer.Number])
		if err != nil {
			t.Fatalf("forestApprovalGate: %v", err)
		}
		if g == nil || !g.Approved || g.Unapproved {
			t.Fatalf("gate = %+v, want the approval outranking the rejection standing beside it", g)
		}
		if g.coversMember() {
			t.Error("the newcomer is covered by a record that does not carry it")
		}
	})
	t.Run("a failed membership read is a failed re-fetch", func(t *testing.T) {
		eng, api, _, _ := newTestEngine(t)
		newcomer, _ := approvalForest(t, api)
		api.issueBlocksErrOn = map[int]error{approvalRoot: errors.New("membership unavailable")}
		if _, err := eng.forestApprovalGate(Event{Type: EventIssueOpened, Repo: "o/r"}, &newcomer, api.deps[newcomer.Number]); err == nil {
			t.Fatal("forestApprovalGate answered, want the lost read to hold the leg back")
		}
	})
	t.Run("no approval ever stood when the slot carries no record", func(t *testing.T) {
		eng, api, _, _ := newTestEngine(t)
		newcomer, _ := approvalForest(t, api)
		api.blocks[approvalRoot][0].Labels = []string{LabelOutcome}
		g, err := eng.forestApprovalGate(Event{Type: EventIssueOpened, Repo: "o/r"}, &newcomer, api.deps[newcomer.Number])
		if err != nil {
			t.Fatalf("forestApprovalGate: %v", err)
		}
		if g == nil || g.ApprovedMembers != nil || g.Approved || g.Unapproved {
			t.Fatalf("gate = %+v, want a forest no approval has ever stood over", g)
		}
	})
	t.Run("a member whose read named no repository is keyed as the record holds it", func(t *testing.T) {
		// A single-object read may carry no repository object, and the
		// reference the fold stamped is the root's repository beside the
		// number: built from the empty field alone, the member would be
		// "#82", which no record can contain, and the hold-off would name
		// a read the engine had decided it did not owe
		// (§forgejo/webhook/re-fetch, s-git/maitred#332).
		eng, api, _, store := newTestEngine(t)
		newcomer, _ := approvalForest(t, api)
		approvalRecord(t, store, []string{"o/r#80", "o/r#81", "o/r#82"}, "d")
		unnamed := newcomer
		unnamed.Repository = ""
		g, err := eng.forestApprovalGate(Event{Type: EventIssueOpened, Repo: "o/r"}, &unnamed, api.deps[newcomer.Number])
		if err != nil {
			t.Fatalf("forestApprovalGate: %v", err)
		}
		if g == nil || !g.coversMember() {
			t.Fatalf("gate = %+v, want the event's repository to key the member's reference", g)
		}
	})
	t.Run("a slot that will not parse is a failed read, not a forest never approved", func(t *testing.T) {
		// Absence is a fact about the forest; an unreadable slot says
		// nothing, and reading it as "never approved" would release the
		// very member the record holds back.
		eng, api, _, store := newTestEngine(t)
		newcomer, _ := approvalForest(t, api)
		corruptForestSlot(t, store, "o/r", approvalRoot)
		if _, err := eng.forestApprovalGate(Event{Type: EventIssueOpened, Repo: "o/r"}, &newcomer, api.deps[newcomer.Number]); err == nil {
			t.Fatal("forestApprovalGate answered, want the unreadable record as a failed read")
		}
	})
}

// TestForestFold_ReportsTheMembersAndTheApproval: the fold a read makes
// states which rows it saw as members and whether an approval stood —
// the two facts a landed `forest-review` stamps into the coverage
// record (§forgejo/state/forest-digest, s-git/maitred#332).
func TestForestFold_ReportsTheMembersAndTheApproval(t *testing.T) {
	_, api, _, _ := newTestEngine(t)
	approvalForest(t, api)
	obs, err := digestFold(t, api, api.issues[approvalRoot])
	if err != nil {
		t.Fatalf("fold: %v", err)
	}
	if !obs.approved {
		t.Error("a forest whose tracker stands approved reported no approval")
	}
	want := []string{"o/r#80", "o/r#81", "o/r#82"}
	if !slices.Equal(obs.members, want) {
		t.Errorf("members = %v, want %v", obs.members, want)
	}
	api.blocks[approvalRoot][0].Labels = []string{LabelOutcome}
	obs, err = digestFold(t, api, api.issues[approvalRoot])
	if err != nil {
		t.Fatalf("fold after the verdict: %v", err)
	}
	if obs.approved {
		t.Error("a tracker carrying no verdict reported an approval")
	}
	if !slices.Equal(obs.members, want) {
		t.Errorf("members = %v, want the membership the forest still holds", obs.members)
	}
	// A pull-request edge into the root is a delivery, not a member, the
	// way every other reading of a forest's members holds pull requests
	// out; naming one would owe the forest a read for it
	// (§forgejo/state/forest-digest, s-git/maitred#332).
	pull := approvalIssue("o/r", 95, "open")
	pull.IsPull = true
	api.blocks[approvalRoot] = append(api.blocks[approvalRoot], pull)
	obs, err = digestFold(t, api, api.issues[approvalRoot])
	if err != nil {
		t.Fatalf("fold beside a pull-request edge: %v", err)
	}
	if !slices.Equal(obs.members, want) {
		t.Errorf("members = %v, want the pull-request edge left out of the membership", obs.members)
	}
	// A closed row is no member a standing approval covers, the way every
	// other reading of a forest's members holds closed rows out: it waits
	// for no implementation work, so naming it would owe the forest a
	// fresh read for nothing and would leave it covered unread were it
	// reopened later (§forgejo/state/forest-digest, s-git/maitred#332).
	api.blocks[approvalRoot] = append(api.blocks[approvalRoot],
		approvalIssue("o/r", 96, "closed", LabelAgenticAutoMerge))
	obs, err = digestFold(t, api, api.issues[approvalRoot])
	if err != nil {
		t.Fatalf("fold beside a closed member: %v", err)
	}
	if !slices.Equal(obs.members, want) {
		t.Errorf("members = %v, want the closed row left out of the membership", obs.members)
	}
}

// TestRefreshForestDigest_StampsTheReadThatLanded states who writes the
// coverage record: a forest-review landing while an approval stands
// stamps the members that read covered, beside the digest it folded;
// every other landing — and a read that landed under no approval —
// carries the stored record forward untouched (§forgejo/state/forest-digest,
// s-git/maitred#332).
func TestRefreshForestDigest_StampsTheReadThatLanded(t *testing.T) {
	// stampedGate is the state a refresh is asked with: the fold's own
	// observation; the refresh loads the slot itself, under the key's
	// lock, and writes the digest beside either the members it stamped
	// or the record the slot holds.
	stampedGate := func(approved bool, current string, members []string) State {
		return State{ForestGate: &ForestDigestGate{
			RootRepo: "o/r", RootNumber: approvalRoot,
			Current: current, Stored: "stored-digest",
			Approved: approved, Members: members,
		}}
	}
	readSlot := func(t *testing.T, store *Store) *Watermark {
		t.Helper()
		w, err := store.Load(ForestKey("o/r", approvalRoot))
		if err != nil {
			t.Fatalf("load forest slot: %v", err)
		}
		return w
	}
	t.Run("a review landing under an approval stamps the members it read", func(t *testing.T) {
		eng, _, _, store := newTestEngine(t)
		approvalRecord(t, store, []string{"o/r#80"}, "stored-digest")
		eng.refreshForestDigest(stampedGate(true, "current-digest", []string{"o/r#80", "o/r#82"}), ActionForestReview)
		w := readSlot(t, store)
		if w.Digest != "current-digest" {
			t.Errorf("digest = %q, want the observation the read made", w.Digest)
		}
		if !slices.Equal(w.ApprovedMembers, []string{"o/r#80", "o/r#82"}) {
			t.Errorf("record = %v, want the members the read covered", w.ApprovedMembers)
		}
	})
	t.Run("a review landing that stamps writes beside an unmoved digest", func(t *testing.T) {
		eng, _, _, store := newTestEngine(t)
		approvalRecord(t, store, []string{"o/r#80"}, "stored-digest")
		eng.refreshForestDigest(stampedGate(true, "stored-digest", []string{"o/r#80", "o/r#82"}), ActionForestReview)
		w := readSlot(t, store)
		if !slices.Equal(w.ApprovedMembers, []string{"o/r#80", "o/r#82"}) {
			t.Errorf("record = %v, want the stamp to survive the digest-equality skip", w.ApprovedMembers)
		}
	})
	t.Run("a review landing under no verdict stamps nothing", func(t *testing.T) {
		eng, _, _, store := newTestEngine(t)
		approvalRecord(t, store, []string{"o/r#80"}, "stored-digest")
		eng.refreshForestDigest(stampedGate(false, "current-digest", []string{"o/r#80", "o/r#82"}), ActionForestReview)
		w := readSlot(t, store)
		if !slices.Equal(w.ApprovedMembers, []string{"o/r#80"}) {
			t.Errorf("record = %v, want the last approval's coverage kept by a read that covers none", w.ApprovedMembers)
		}
	})
	t.Run("any other refresh carries the record forward", func(t *testing.T) {
		eng, _, _, store := newTestEngine(t)
		approvalRecord(t, store, []string{"o/r#80"}, "stored-digest")
		eng.refreshForestDigest(stampedGate(true, "current-digest", []string{"o/r#80", "o/r#82"}), ActionDecompose)
		w := readSlot(t, store)
		if w.Digest != "current-digest" {
			t.Errorf("digest = %q, want the moved digest refreshed", w.Digest)
		}
		if !slices.Equal(w.ApprovedMembers, []string{"o/r#80"}) {
			t.Errorf("record = %v, want the curation run to leave the standing coverage as it found it", w.ApprovedMembers)
		}
	})
	t.Run("an unreadable slot is carried past, and never read by a stamp", func(t *testing.T) {
		// The digest gate hands a corrupt slot back as an unobserved
		// forest: the moved digest beside no stored value and no record.
		// A carrying refresh writing that silence back would erase the
		// coverage durably, so it leaves the slot as the fault made it. A
		// stamp needs no read of the slot — the members it writes are this
		// read's own — so the fault holds nothing back from a landing that
		// stamps; what does land while the fault lasts is the end-to-end
		// test's (§forgejo/state/forest-digest, s-git/maitred#332).
		eng, _, _, store := newTestEngine(t)
		approvalRecord(t, store, []string{"o/r#80", "o/r#81"}, "stored-digest")
		corruptForestSlot(t, store, "o/r", approvalRoot)
		eng.refreshForestDigest(State{ForestGate: &ForestDigestGate{
			RootRepo: "o/r", RootNumber: approvalRoot, Current: "current-digest",
		}}, ActionDecompose)
		if _, err := store.Load(ForestKey("o/r", approvalRoot)); err == nil {
			t.Fatal("the carrying refresh wrote over a slot it could not read, erasing the coverage record")
		}
		eng.refreshForestDigest(stampedGate(true, "current-digest", []string{"o/r#80", "o/r#81", "o/r#82"}), ActionForestReview)
		w, err := store.Load(ForestKey("o/r", approvalRoot))
		if err != nil {
			t.Fatalf("load the slot the stamp wrote: %v", err)
		}
		if w.Digest != "current-digest" || !slices.Equal(w.ApprovedMembers, []string{"o/r#80", "o/r#81", "o/r#82"}) {
			t.Errorf("slot = %+v, want the landing's digest beside the members its fold read", w)
		}
	})
}

// TestEvent_ForestMemberApprovalGate walks the three paths that start a
// member's implementation work over one fixture: the opening that the
// standing approval does not cover holds off naming the tracker, the
// fresh read the forest owes lands its coverage, and the sweep then
// dispatches the member exactly as it dispatches a covered one
// (s-git/maitred#332).
func TestEvent_ForestMemberApprovalGate(t *testing.T) {
	eng, api, q, store := newTestEngine(t)
	eng.cfg.ForestReviewerIdentity = "forest-reviewer"
	newcomer, standing := approvalForest(t, api)
	eng.refreshScopeCache(api.repos)
	folded, err := eng.observeForest(api.issues[approvalRoot], "maitred-engine", "decomposer")
	if err != nil {
		t.Fatalf("fold the fixture forest: %v", err)
	}
	approvalRecord(t, store, []string{"o/r#80", "o/r#81"}, folded.digest)

	t.Run("the opening the approval does not cover is held off", func(t *testing.T) {
		eng.HandleEvent(Event{Type: EventIssueOpened, Repo: "o/r", Kind: KindIssue, Number: newcomer.Number, Sender: "alice"})
		if tasks := q.all(); len(tasks) != 0 {
			t.Fatalf("got %d tasks, want the newcomer held off", len(tasks))
		}
		d := decisionFor(t, eng, Key{Repo: "o/r", Kind: KindIssue, Number: newcomer.Number})
		if !strings.Contains(d.Reason, "o/out#"+strconv.Itoa(approvalTracker)) ||
			!strings.Contains(d.Reason, "the standing approval does not cover the member") {
			t.Errorf("reason = %q, want the tracker named and the coverage stated", d.Reason)
		}
	})

	t.Run("a covered member's opening dispatches as today", func(t *testing.T) {
		eng.HandleEvent(Event{Type: EventIssueOpened, Repo: "o/r", Kind: KindIssue, Number: standing.Number, Sender: "alice"})
		if tasks := q.all(); len(tasks) != 1 {
			t.Fatalf("got %d tasks, want the covered member dispatched", len(tasks))
		}
	})

	t.Run("the sweep's review for the forest lands the coverage the newcomer waits on", func(t *testing.T) {
		eng.HandleEvent(Event{Type: EventReconcile, Repo: "o/out", Kind: KindIssue, Number: approvalTracker, Sender: "alice"})
		w, err := store.Load(ForestKey("o/r", approvalRoot))
		if err != nil {
			t.Fatalf("load forest slot: %v", err)
		}
		if w == nil || !slices.Contains(w.ApprovedMembers, "o/r#82") {
			t.Fatalf("slot = %+v, want the landed read to cover the newcomer", w)
		}
	})

	t.Run("the sweep then dispatches the newcomer", func(t *testing.T) {
		before := len(q.all())
		eng.HandleEvent(Event{Type: EventReconcile, Repo: "o/r", Kind: KindIssue, Number: newcomer.Number, Sender: "alice"})
		if len(q.all()) != before+1 {
			t.Fatalf("got %d tasks, want the sweep to dispatch the now-covered member", len(q.all()))
		}
	})
}

// TestDispatchCascade_ForestMemberOutsideTheApproval holds the
// cascade's leg to the same standing as the opened row and the sweep:
// the closure that unblocks an uncovered member dispatches nothing and
// names the tracker; the same closure over a covered member lands as
// it always did (§forgejo/decisions/actions, s-git/maitred#332).
func TestDispatchCascade_ForestMemberOutsideTheApproval(t *testing.T) {
	run := func(t *testing.T, record []string) {
		t.Helper()
		eng, api, q, store := newTestEngine(t)
		eng.cfg.ForestReviewerIdentity = "forest-reviewer"
		newcomer, _ := approvalForest(t, api)
		approvalRecord(t, store, record, "a-digest-no-path-recalls")
		closed := approvalIssue("o/r", 60, "closed")
		root := *api.issues[approvalRoot]
		api.deps[newcomer.Number] = []Issue{root, closed}

		key := Key{Repo: "o/r", Kind: KindIssue, Number: newcomer.Number}
		if _, err := eng.dispatchCascade(CascadeDispatch{Key: key, Action: ActionImplement}, "alice"); err != nil {
			t.Fatalf("dispatchCascade: %v", err)
		}
		tasks := len(q.all())
		if record != nil && !slices.Contains(record, "o/r#82") {
			if tasks != 0 {
				t.Fatalf("got %d tasks, want the cascade to hold the uncovered member off", tasks)
			}
			d := decisionFor(t, eng, key)
			if !strings.Contains(d.Reason, "o/out#"+strconv.Itoa(approvalTracker)) {
				t.Errorf("reason = %q, want the cascade's hold-off to name the tracker", d.Reason)
			}
			return
		}
		if tasks != 1 {
			t.Fatalf("got %d tasks, want the covered member dispatched by the closure", tasks)
		}
	}
	t.Run("the uncovered member waits for the sweep's read", func(t *testing.T) {
		run(t, []string{"o/r#80", "o/r#81"})
	})
	t.Run("a covered member lands from the closure as today", func(t *testing.T) {
		run(t, []string{"o/r#80", "o/r#81", "o/r#82"})
	})
}

// TestEvent_ForestApproval_UnreadableRecordHoldsTheMember states the
// failure mode the gate must not have: a slot that cannot be read is no
// forest that was never approved. The member the record holds back is
// dispatched by nothing until the slot can be read again — the
// hold-off names the input that went unread, and the sweep asks
// again (§forgejo/state/lossiness, §forgejo/webhook/the-pipeline,
// s-git/maitred#332).
func TestEvent_ForestApproval_UnreadableRecordHoldsTheMember(t *testing.T) {
	eng, api, q, store := newTestEngine(t)
	eng.cfg.ForestReviewerIdentity = "forest-reviewer"
	newcomer, _ := approvalForest(t, api)
	approvalRecord(t, store, []string{"o/r#80", "o/r#81"}, "a-digest-no-path-recalls")
	corruptForestSlot(t, store, "o/r", approvalRoot)

	eng.HandleEvent(Event{Type: EventIssueOpened, Repo: "o/r", Kind: KindIssue, Number: newcomer.Number, Sender: "alice"})
	if tasks := q.all(); len(tasks) != 0 {
		t.Fatalf("got %d tasks, want no work started on a record the engine could not read", len(tasks))
	}
	d := decisionFor(t, eng, Key{Repo: "o/r", Kind: KindIssue, Number: newcomer.Number})
	if !strings.Contains(d.Reason, "forest approval gate could not be proven") {
		t.Errorf("reason = %q, want it to name the input that went unread", d.Reason)
	}
}

// TestEvent_ForestApproval_UnreadableSlotSurvivesALandedRefresh states
// the same fault at the other seat, and the boundary that comes with it:
// the digest gate reads a slot that will not parse as an unobserved
// forest, so the row that lands beside the fault is the curation row,
// which carries the record rather than stamping it — and so writes
// nothing at all to a slot it cannot read. The fault therefore outlasts
// every landing it causes: the slot stays unreadable and no read that
// stamps arrives, which is a state a person clears rather than the
// sweep. What that costs the member the record would have cleared is
// TestEvent_ForestApproval_UnreadableRecordHoldsTheMember's
// (§forgejo/state/lossiness, §forgejo/state/forest-digest,
// s-git/maitred#332).
func TestEvent_ForestApproval_UnreadableSlotSurvivesALandedRefresh(t *testing.T) {
	eng, api, q, store := newTestEngine(t)
	eng.cfg.ForestReviewerIdentity = "forest-reviewer"
	approvalForest(t, api)
	approvalRecord(t, store, []string{"o/r#80", "o/r#81"}, "a-digest-no-path-recalls")
	corruptForestSlot(t, store, "o/r", approvalRoot)

	// The tracker's sweep row lands a run whose row consulted the digest
	// gate — the swallowed load says the forest moved. What the refresh
	// carries, it must first be able to read.
	eng.HandleEvent(Event{Type: EventReconcile, Repo: "o/out", Kind: KindIssue, Number: approvalTracker, Sender: "alice"})
	if _, err := store.Load(ForestKey("o/r", approvalRoot)); err == nil {
		t.Fatal("the landed refresh rewrote the unreadable slot, erasing the coverage record")
	}
	// The row that landed is the one the swallowed load answers for, and
	// the read that stamps is not on its way: this is the state a person
	// clears, not the sweep.
	tasks := q.all()
	if len(tasks) != 1 {
		t.Fatalf("got %d tasks, want the curation row alone to land beside the fault", len(tasks))
	}
	if !strings.HasPrefix(tasks[0].Title, "Decompose") {
		t.Errorf("task = %q, want the row the swallowed load answers for", tasks[0].Title)
	}
	if got := callIndex(api, "AddTask:Forest-review"); got != -1 {
		t.Errorf("call %q at %d, want no fresh read dispatched beside an unreadable slot", api.calls[got], got)
	}
}
