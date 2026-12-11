package forgejo

import (
	"fmt"
	"reflect"
	"strconv"
	"strings"
	"testing"
	"time"
)

// Fixtures for the decision function tests
// (§forgejo/decisions/transition-table).

var (
	testTime  = time.Date(2026, 9, 18, 12, 0, 0, 0, time.UTC)
	testTime2 = testTime.Add(time.Hour)
	testRev   = testTime.UTC().Format(time.RFC3339)
	testRev2  = testTime2.UTC().Format(time.RFC3339)
)

func openIssue() *Issue {
	return &Issue{
		Number:     7,
		Title:      "an issue",
		State:      "open",
		UpdatedAt:  testTime,
		HTMLURL:    "https://forge.example.com/o/r/issues/7",
		Repository: "o/r",
	}
}

func closedIssue() *Issue {
	issue := openIssue()
	issue.State = "closed"
	return issue
}

// authoredIssue is an open issue authored by the given login
// (§forgejo/decisions/transition-table).
func authoredIssue(author string) *Issue {
	issue := openIssue()
	issue.Author = author
	return issue
}

// labelledIssue is an open issue carrying the given labels
// (§forgejo/decisions/transition-table).
func labelledIssue(labels ...string) *Issue {
	issue := openIssue()
	issue.Labels = labels
	return issue
}

// trackerIssue returns an open issue carrying the reserved outcome
// label (§forgejo/reconciliation/the-state-is-the-watermark).
func trackerIssue() *Issue {
	issue := openIssue()
	issue.Labels = append(issue.Labels, LabelOutcome)
	return issue
}

// ideationIssue returns an open issue carrying the reserved ideation
// label (§forgejo/reconciliation/the-state-is-the-watermark).
func ideationIssue() *Issue {
	issue := openIssue()
	issue.Labels = append(issue.Labels, LabelIdeation)
	return issue
}

// syncIssueFixture returns an open issue carrying the reserved sync
// label: a grouping issue whose members must land together
// (§forgejo/decisions/sync-set).
func syncIssueFixture(number int) *Issue {
	issue := openIssue()
	issue.Number = number
	issue.Labels = append(issue.Labels, LabelSync)
	return issue
}

// syncIssueWithLabel returns an open issue carrying the sync label
// alongside a second reserved kind label — a grouping issue the
// decomposer misauthorised, since one issue cannot claim two kinds
// (§forgejo/decisions/sync-set).
func syncIssueWithLabel(number int, other string) *Issue {
	issue := syncIssueFixture(number)
	issue.Labels = append(issue.Labels, other)
	return issue
}

// syncMemberFixture is one ready member of a landing set: an open
// issue carrying agentic-sync-merge whose connected PR is mergeable
// and approved at its head (§forgejo/decisions/sync-set).
func syncMemberFixture(number, prNumber int) SyncMember {
	m := SyncMember{
		Issue: Issue{
			Number:     number,
			State:      "open",
			Repository: "o/r",
			Labels:     []string{LabelAgenticSyncMerge},
			UpdatedAt:  testTime,
		},
	}
	m.PR = openPR("sha-" + strconv.Itoa(prNumber))
	m.PR.Number = prNumber
	m.Reviews = []Review{{Event: ReviewApproved, Author: "carol", CommitID: m.PR.HeadSHA, SubmittedAt: testTime}}
	return m
}

// closedSyncMemberFixture is a member whose work has landed: closed,
// which makes it ready whatever its labels (§forgejo/decisions/sync-set).
func closedSyncMemberFixture(number int) SyncMember {
	return SyncMember{Issue: Issue{
		Number:     number,
		State:      "closed",
		Repository: "o/r",
		Labels:     []string{LabelAgenticSyncMerge},
		UpdatedAt:  testTime,
	}}
}

// syncMemberConnected builds the connected issue of a PR under test
// when it is a member of a landing set: it carries agentic-sync-merge
// and points at the open sync issue it belongs to. It carries no
// blocker row for the PR itself — a pull request is no blocker, so the
// assembly hands none (§forgejo/decisions/sync-set,
// §forgejo/webhook/re-fetch, s-git/maitred#212).
func syncMemberConnected(number, syncNumber int) ConnectedIssue {
	c := connectedIssueOf(number)
	c.Issue.Labels = []string{LabelAgenticSyncMerge}
	set := syncIssueFixture(syncNumber)
	c.SyncSets = []Issue{*set}
	return c
}

// syncMemberWithoutSets is the connected issue of a PR under test
// whose membership is gone: it carries agentic-sync-merge but stands
// in no open set — the decomposer retired it, deleting rather than
// closing — so the stale label is no gate
// (§forgejo/decisions/sync-set).
func syncMemberWithoutSets(number int) ConnectedIssue {
	c := syncMemberConnected(number, 11)
	c.SyncSets = nil
	return c
}

// dualLabelledSyncMember is the connected issue of a PR under test
// carrying both merge opt-ins with no open set behind them: the
// authoring error the approval hold-off contains
// (§forgejo/decisions/sync-set).
func dualLabelledSyncMember(number int) ConnectedIssue {
	c := syncMemberWithoutSets(number)
	c.Issue.Labels = append(c.Issue.Labels, LabelAgenticAutoMerge)
	return c
}

// connectedIssue is the non-PR issue a PR under test blocks — the
// connected issue the merge gate reads (§forgejo/decisions/merge-gate).
func connectedIssue() *Issue {
	issue := openIssue()
	issue.Number = 4
	issue.Title = "connected issue"
	return issue
}

func openPR(sha string) *PullRequest {
	return &PullRequest{
		Number:    9,
		Title:     "a PR",
		State:     "open",
		Mergeable: true,
		HeadSHA:   sha,
		HTMLURL:   "https://forge.example.com/o/r/pulls/9",
	}
}

// openPRBy returns an open PR authored by the given login: the input
// to the fix-feedback ownership gate (§forgejo/decisions/loop-prevention,
// s-git/maitred#143).
func openPRBy(author, sha string) *PullRequest {
	pr := openPR(sha)
	pr.Author = author
	return pr
}

// testImplementerIdentity is the configured implementer identity used
// by the ownership-gate fixtures (§forgejo/config/implementer-identity).
const testImplementerIdentity = "s-autonomics-implementer"

// gateBlocker returns an issue blocker on a connected issue, for the
// merge gate (§forgejo/decisions/merge-gate).
func gateBlocker(repo string, number int, state string) Issue {
	return Issue{Number: number, State: state, Repository: repo}
}

// connectedIssueOf builds one of the PR's connected issues, carrying
// its blockers, for the merge gate (§forgejo/decisions/merge-gate).
func connectedIssueOf(number int, blockers ...Issue) ConnectedIssue {
	return ConnectedIssue{
		Issue:    Issue{Number: number, State: "open", Repository: "o/r"},
		Blockers: blockers,
	}
}

func issueEvent(typ EventType) Event {
	return Event{Type: typ, Repo: "o/r", Kind: KindIssue, Number: 7, Sender: "alice"}
}

// issueEventBy is an issue event whose sender is the login given — the
// author of a comment, which is the relation the comment rows test
// (§forgejo/decisions/actions, s-git/maitred#262).
func issueEventBy(typ EventType, sender string) Event {
	e := issueEvent(typ)
	e.Sender = sender
	return e
}

func prEvent(typ EventType, sender string) Event {
	return Event{Type: typ, Repo: "o/r", Kind: KindPR, Number: 9, Sender: sender}
}

func review(event, author string, at time.Time) Review {
	return Review{Event: event, Author: author, CommitID: "abc", SubmittedAt: at}
}

// testLenses is the lens roster the fixtures default to: the single
// lens is carol, the reviewing author of the fixtures' reviews, so a
// fixture keeps the standing the retired single-reviewer rule gave it
// (§forgejo/decisions/review-lenses). Tests of the fan-out itself
// override the roster per case.
var testLenses = []ReviewLens{{Identity: "carol"}}

// lensWatermark returns a watermark whose subject slots record the
// fan-out dispatch of the named lenses at revision — the shape a
// dispatched review chain leaves behind (§forgejo/state/watermark).
func lensWatermark(revision string, lenses ...string) *Watermark {
	w := &Watermark{Subjects: map[string]Slot{}}
	for _, l := range lenses {
		w.Subjects[l] = Slot{Action: string(ActionReview), Revision: revision}
	}
	return w
}

// lensDigest is the digest one lens's dispatch is paced on: the fold of
// the review declaration's inputs read from that lens's side
// (§forgejo/state/watermark, §forgejo/decisions/review-lenses,
// s-git/maitred#260).
func lensDigest(pr *PullRequest, reviews []Review, lenses []ReviewLens, lens string) string {
	return digestForSubject(ActionReview, lens, Event{}, State{PR: pr, Reviews: reviews, ReviewLenses: lenses})
}

// reviewAt is a review submitted against a named commit — the shape a
// push leaves behind, the report standing at the head it was written
// against and not at the one the pull request now holds.
func reviewAt(event, author, sha string, at time.Time) Review {
	r := review(event, author, at)
	r.CommitID = sha
	return r
}

// standingWatermark is the watermark a singleton row leaves behind once
// it dispatched: the digest of the inputs its declaration names over st,
// which is the value the row's next arrival compares against
// (§forgejo/state/watermark, s-git/maitred#260).
func standingWatermark(a Action, st State) *Watermark {
	return &Watermark{Action: string(a), Revision: digestFor(a, Event{}, st)}
}

// lensStandingWatermark is the same record for a fan-out: one subject
// slot per lens, each holding that lens's own digest
// (§forgejo/state/watermark, §forgejo/decisions/review-lenses).
func lensStandingWatermark(st State, lenses ...string) *Watermark {
	w := &Watermark{Subjects: map[string]Slot{}}
	for _, l := range lenses {
		w.Subjects[l] = Slot{Action: string(ActionReview), Revision: digestForSubject(ActionReview, l, Event{}, st)}
	}
	return w
}

// TestActionNames pins the action names: they form the enum the engine
// config maps to canned prompts (§forgejo/decisions/actions).
func TestActionNames(t *testing.T) {
	want := map[Action]string{
		ActionImplement:      "implement",
		ActionReassess:       "reassess",
		ActionFixFeedback:    "fix-feedback",
		ActionMergeOrWait:    "merge-or-wait",
		ActionRebase:         "rebase",
		ActionDecompose:      "decompose",
		ActionWrapUp:         "wrap-up",
		ActionTeardownForest: "teardown-forest",
		ActionForestReview:   "forest-review",
		ActionSync:           "sync",
	}
	for action, name := range want {
		if string(action) != name {
			t.Errorf("action = %q, want %q", action, name)
		}
	}
	// The fan-out keeps the retired singleton's name in the log while
	// leaving the configured enum: review is dispatched per lens, never
	// configured as an action entry (§forgejo/decisions/review-lenses).
	if string(ActionReview) != "review" {
		t.Errorf("ActionReview = %q, want \"review\"", ActionReview)
	}
	// The map and AllActions are the same enum seen two ways: an action
	// added to one and not the other is a name waiting to be wrong
	// (§forgejo/decisions/actions).
	if len(want) != len(AllActions) {
		t.Fatalf("the name map holds %d actions, AllActions holds %d", len(want), len(AllActions))
	}
	for _, a := range AllActions {
		if _, ok := want[a]; !ok {
			t.Errorf("AllActions holds %q, which the name map does not name", a)
		}
	}
}

// TestDecide covers every transition in the table, the idempotency
// (watermark) guard, and the sender guard
// (§forgejo/decisions/transition-table, §forgejo/decisions/loop-prevention).
// A row may name the phrase its hold-off reason must carry, so a decision
// an acceptance criterion pins in its words is pinned here rather than in
// a function of its own.
func TestDecide(t *testing.T) {
	tests := []struct {
		name         string
		event        Event
		state        State
		watermark    *Watermark
		wantAction   Action
		wantReason   string
		wantSyncSets []CascadeDispatch
	}{
		{
			name:       "issue opened dispatches implement",
			event:      issueEvent(EventIssueOpened),
			state:      State{ReviewLenses: testLenses, Issue: openIssue()},
			wantAction: ActionImplement,
		},
		{
			name:  "issue opened with an open blocker holds off",
			event: issueEvent(EventIssueOpened),
			state: State{ReviewLenses: testLenses, Issue: openIssue(), Blockers: []Issue{{Number: 3, State: "open", Repository: "o/r"}}},
		},
		{
			name:       "issue opened with only closed blockers dispatches implement",
			event:      issueEvent(EventIssueOpened),
			state:      State{ReviewLenses: testLenses, Issue: openIssue(), Blockers: []Issue{{Number: 3, State: "closed", Repository: "o/r"}}},
			wantAction: ActionImplement,
		},
		{
			name:  "issue opened with a connected PR holds off",
			event: issueEvent(EventIssueOpened),
			state: State{ReviewLenses: testLenses, Issue: openIssue(), ConnectedPRs: []PullRequest{*openPR("abc")}},
		},
		{
			name:  "issue opened but closed on re-fetch holds off",
			event: issueEvent(EventIssueOpened),
			state: State{ReviewLenses: testLenses, Issue: closedIssue()},
		},
		{
			name:  "issue opened carrying human-task holds off",
			event: issueEvent(EventIssueOpened),
			state: State{ReviewLenses: testLenses, Issue: labelledIssue(LabelHumanTask)},
		},
		{
			// The seeding hold-off: a forest member created by the
			// decomposer is not dispatchable until its blocking edges
			// are wired and the label is removed (#125).
			name:  "issue opened carrying forest-seeding holds off",
			event: issueEvent(EventIssueOpened),
			state: State{ReviewLenses: testLenses, Issue: labelledIssue(LabelForestSeeding)},
		},
		{
			name:  "reconciled issue carrying forest-seeding holds off",
			event: issueEvent(EventReconcile),
			state: State{ReviewLenses: testLenses, Issue: labelledIssue(LabelForestSeeding)},
		},
		{
			// The ideation branch is evaluated before the connected-PR
			// check: a root is decomposed whatever else hangs off it.
			name:       "an open ideation root with a connected open PR dispatches decompose",
			event:      issueEvent(EventIssueOpened),
			state:      State{ReviewLenses: testLenses, Issue: ideationIssue(), ConnectedPRs: []PullRequest{*openPR("abc")}},
			wantAction: ActionDecompose,
		},
		{
			// Authorship is no gate (s-git/maitred#135): a seed-less,
			// unblocked member the decomposer authored is an ordinary
			// work item on the opened path and on the sweep alike.
			name:       "issue opened authored by the decomposer dispatches implement",
			event:      issueEvent(EventIssueOpened),
			state:      State{ReviewLenses: testLenses, Issue: authoredIssue("decomposer")},
			wantAction: ActionImplement,
		},
		{
			name:       "issue opened authored by anyone else dispatches implement",
			event:      issueEvent(EventIssueOpened),
			state:      State{ReviewLenses: testLenses, Issue: authoredIssue("alice")},
			wantAction: ActionImplement,
		},
		{
			// The seeding hold-off is the gate, whatever the author:
			// the differently cased login is no longer a distinction
			// the engine reads at all.
			name:       "issue opened authored by a differently cased login dispatches implement",
			event:      issueEvent(EventIssueOpened),
			state:      State{ReviewLenses: testLenses, Issue: authoredIssue("Decomposer")},
			wantAction: ActionImplement,
		},
		{
			name:  "issue opened authored by the decomposer with closed blockers dispatches implement",
			event: issueEvent(EventIssueOpened),
			state: State{
				ReviewLenses: testLenses,
				Issue:        authoredIssue("decomposer"),
				Blockers:     []Issue{{Number: 3, State: "closed", Repository: "o/r"}},
			},
			wantAction: ActionImplement,
		},
		{
			// The sweep is the cascade's backstop: the reconciliation
			// row decides a mature decomposer-authored member like any
			// other work item (s-git/maitred#135).
			name:       "reconciled issue authored by the decomposer dispatches implement",
			event:      issueEvent(EventReconcile),
			state:      State{ReviewLenses: testLenses, Issue: authoredIssue("decomposer")},
			wantAction: ActionImplement,
		},
		{
			name:  "issue opened without re-fetched state holds off",
			event: issueEvent(EventIssueOpened),
		},
		{
			name:       "issue edited dispatches reassess",
			event:      issueEvent(EventIssueEdited),
			state:      State{ReviewLenses: testLenses, Issue: openIssue()},
			wantAction: ActionReassess,
		},
		{
			name:       "issue labels changed dispatches reassess",
			event:      issueEvent(EventIssueLabelsChanged),
			state:      State{ReviewLenses: testLenses, Issue: openIssue()},
			wantAction: ActionReassess,
		},
		{
			// Neither identity the declaration excludes is configured,
			// so the guard is inert and any author's comment is an input.
			name:       "issue feedback comment dispatches reassess",
			event:      issueEvent(EventIssueCommented),
			state:      State{ReviewLenses: testLenses, Issue: openIssue()},
			wantAction: ActionReassess,
		},
		{
			// Comments count as an input only when their author stands
			// outside the engine's own identities: the row holds off and
			// names whose authorship it is (§forgejo/decisions/actions,
			// §forgejo/decisions/loop-prevention, s-git/maitred#262).
			name:       "issue comment authored by the engine account holds off, naming the authorship",
			event:      issueEventBy(EventIssueCommented, "maitred"),
			state:      State{ReviewLenses: testLenses, Issue: openIssue(), EngineAccount: "maitred"},
			wantReason: "comment authored by maitred, whose comments are no input",
		},
		{
			name:       "issue comment authored by the configured decomposer holds off, naming the authorship",
			event:      issueEventBy(EventIssueCommented, "decomposer"),
			state:      State{ReviewLenses: testLenses, Issue: openIssue(), DecomposerIdentity: "decomposer"},
			wantReason: "comment authored by decomposer, whose comments are no input",
		},
		{
			// An empty sender names no identity, so the guard is inert on
			// it — the shape a delivery with no user object arrives as.
			name:       "issue comment delivered with no sender dispatches reassess",
			event:      issueEventBy(EventIssueCommented, ""),
			state:      State{ReviewLenses: testLenses, Issue: openIssue(), EngineAccount: "maitred"},
			wantAction: ActionReassess,
		},
		{
			// The exclusion is a comment rule alone: an edit delivered by
			// the same account decides on the state, as any edit does.
			name:       "issue edited whose delivery came from the engine account dispatches reassess",
			event:      issueEventBy(EventIssueEdited, "maitred"),
			state:      State{ReviewLenses: testLenses, Issue: openIssue(), EngineAccount: "maitred"},
			wantAction: ActionReassess,
		},
		{
			// A comment the fold excludes is no input even beside a
			// watermark that records nothing: nothing dispatches.
			name:  "issue comment authored by the engine account dispatches nothing at an empty watermark",
			event: issueEventBy(EventIssueCommented, "maitred"),
			state: State{ReviewLenses: testLenses, Issue: openIssue(), EngineAccount: "maitred", Comments: []Comment{{Author: "maitred", Body: "my own report"}}},
		},
		{
			name:  "issue edited with an open blocker holds off",
			event: issueEvent(EventIssueEdited),
			state: State{ReviewLenses: testLenses, Issue: openIssue(), Blockers: []Issue{{Number: 3, State: "open", Repository: "o/r"}}},
		},
		{
			name:  "issue labels changed with an open blocker holds off",
			event: issueEvent(EventIssueLabelsChanged),
			state: State{ReviewLenses: testLenses, Issue: openIssue(), Blockers: []Issue{{Number: 3, State: "open", Repository: "o/r"}}},
		},
		{
			name:  "issue commented with an open blocker holds off",
			event: issueEvent(EventIssueCommented),
			state: State{ReviewLenses: testLenses, Issue: openIssue(), Blockers: []Issue{{Number: 3, State: "open", Repository: "o/r"}}},
		},
		{
			name:       "issue edited with only closed blockers dispatches reassess",
			event:      issueEvent(EventIssueEdited),
			state:      State{ReviewLenses: testLenses, Issue: openIssue(), Blockers: []Issue{{Number: 3, State: "closed", Repository: "o/r"}}},
			wantAction: ActionReassess,
		},
		{
			name:  "issue edited but closed on re-fetch holds off",
			event: issueEvent(EventIssueEdited),
			state: State{ReviewLenses: testLenses, Issue: closedIssue()},
		},
		{
			name:       "issue edited carrying ideation dispatches decompose",
			event:      issueEvent(EventIssueEdited),
			state:      State{ReviewLenses: testLenses, Issue: labelledIssue("ideation")},
			wantAction: ActionDecompose,
		},
		{
			name:  "issue labels changed carrying outcome holds off",
			event: issueEvent(EventIssueLabelsChanged),
			state: State{ReviewLenses: testLenses, Issue: labelledIssue("outcome")},
		},
		{
			name:  "issue commented carrying human-task holds off",
			event: issueEvent(EventIssueCommented),
			state: State{ReviewLenses: testLenses, Issue: labelledIssue(LabelHumanTask)},
		},
		{
			name:  "issue labels changed carrying forest-seeding holds off — reassess is denied during seeding",
			event: issueEvent(EventIssueLabelsChanged),
			state: State{ReviewLenses: testLenses, Issue: labelledIssue(LabelForestSeeding)},
		},
		{
			name:       "issue edited carrying an ordinary label dispatches reassess",
			event:      issueEvent(EventIssueEdited),
			state:      State{ReviewLenses: testLenses, Issue: labelledIssue("bug")},
			wantAction: ActionReassess,
		},
		{
			name:  "issue closed holds off; what it readied is the map's entry, not a cascade this answer carries",
			event: issueEvent(EventIssueClosed),
			state: State{ReviewLenses: testLenses, Issue: closedIssue(), CascadeRoot: cascadeFixture()},
		},
		{
			name:  "issue closed but open on re-fetch holds off",
			event: issueEvent(EventIssueClosed),
			state: State{ReviewLenses: testLenses, Issue: openIssue()},
		},
		{
			name:       "PR opened dispatches review",
			event:      prEvent(EventPROpened, "alice"),
			state:      State{ReviewLenses: testLenses, PR: openPR("abc")},
			wantAction: ActionReview,
		},
		{
			name:       "PR opened not mergeable dispatches rebase",
			event:      prEvent(EventPROpened, "alice"),
			state:      State{ReviewLenses: testLenses, PR: notMergeablePR("abc")},
			wantAction: ActionRebase,
		},
		{
			// Nothing about a connected issue's blockers decides a PR's
			// opening: un-commissioned work is held off upstream, by the
			// seeding window, and the merge gate is where a blocked merge
			// is stopped (§forgejo/decisions/commissioning,
			// §forgejo/decisions/merge-gate, s-git/maitred#151).
			name:  "PR opened whose connected issue is blocked by an open ideation issue dispatches review",
			event: prEvent(EventPROpened, "alice"),
			state: State{
				ReviewLenses: testLenses,
				PR:           openPR("abc"),
				ConnectedIssues: []ConnectedIssue{{
					Issue:    *connectedIssue(),
					Blockers: []Issue{{Number: 1, State: "open", Repository: "o/r", Labels: []string{LabelIdeation}}},
				}},
			},
			wantAction: ActionReview,
		},
		{
			name:  "PR opened whose second connected issue is blocked by an open ideation issue dispatches review",
			event: prEvent(EventPROpened, "alice"),
			state: State{
				ReviewLenses: testLenses,
				PR:           openPR("abc"),
				ConnectedIssues: []ConnectedIssue{
					{
						Issue:    *connectedIssue(),
						Blockers: []Issue{{Number: 1, State: "open", Repository: "o/r"}},
					},
					{
						Issue:    Issue{Number: 5, Title: "second connected issue", State: "open", Repository: "o/r"},
						Blockers: []Issue{{Number: 2, State: "open", Repository: "o/r", Labels: []string{LabelIdeation}}},
					},
				},
			},
			wantAction: ActionReview,
		},
		{
			name:  "PR opened whose two connected issues have no open ideation blocker dispatches review",
			event: prEvent(EventPROpened, "alice"),
			state: State{
				ReviewLenses: testLenses,
				PR:           openPR("abc"),
				ConnectedIssues: []ConnectedIssue{
					{
						Issue:    *connectedIssue(),
						Blockers: []Issue{{Number: 1, State: "closed", Repository: "o/r", Labels: []string{LabelIdeation}}},
					},
					{
						Issue:    Issue{Number: 5, Title: "second connected issue", State: "open", Repository: "o/r"},
						Blockers: []Issue{{Number: 2, State: "open", Repository: "o/r"}},
					},
				},
			},
			wantAction: ActionReview,
		},
		{
			// The connected issue's own state decides nothing either: the
			// open row reads the PR alone.
			name:  "PR opened against a closed connected issue blocked by an open ideation issue dispatches review",
			event: prEvent(EventPROpened, "alice"),
			state: State{
				ReviewLenses: testLenses,
				PR:           openPR("abc"),
				ConnectedIssues: []ConnectedIssue{{
					Issue: func() Issue {
						issue := *connectedIssue()
						issue.State = "closed"
						return issue
					}(),
					Blockers: []Issue{{Number: 1, State: "open", Repository: "o/r", Labels: []string{LabelIdeation}}},
				}},
			},
			wantAction: ActionReview,
		},
		{
			// The reserved name is matched exactly and case-sensitively
			// (§forgejo/decisions/transition-table).
			name:  "PR opened whose connected issue is blocked by an open issue labelled Ideation dispatches review",
			event: prEvent(EventPROpened, "alice"),
			state: State{
				ReviewLenses: testLenses,
				PR:           openPR("abc"),
				ConnectedIssues: []ConnectedIssue{{
					Issue:    *connectedIssue(),
					Blockers: []Issue{{Number: 1, State: "open", Repository: "o/r", Labels: []string{"Ideation"}}},
				}},
			},
			wantAction: ActionReview,
		},
		{
			name:  "PR opened whose connected issue is blocked only by a closed ideation issue dispatches review",
			event: prEvent(EventPROpened, "alice"),
			state: State{
				ReviewLenses: testLenses,
				PR:           openPR("abc"),
				ConnectedIssues: []ConnectedIssue{{
					Issue:    *connectedIssue(),
					Blockers: []Issue{{Number: 1, State: "closed", Repository: "o/r", Labels: []string{LabelIdeation}}},
				}},
			},
			wantAction: ActionReview,
		},
		{
			name:  "PR opened whose connected issue has an open blocker without the ideation label dispatches review",
			event: prEvent(EventPROpened, "alice"),
			state: State{
				ReviewLenses: testLenses,
				PR:           openPR("abc"),
				ConnectedIssues: []ConnectedIssue{{
					Issue:    *connectedIssue(),
					Blockers: []Issue{{Number: 1, State: "open", Repository: "o/r"}},
				}},
			},
			wantAction: ActionReview,
		},
		{
			name:  "PR opened with no connected issue dispatches review",
			event: prEvent(EventPROpened, "alice"),
			state: State{
				ReviewLenses: testLenses,
				PR:           openPR("abc"),
			},
			wantAction: ActionReview,
		},
		{
			name:  "PR opened but closed on re-fetch holds off",
			event: prEvent(EventPROpened, "alice"),
			state: State{ReviewLenses: testLenses, PR: closedPR("abc")},
		},
		{
			name:  "PR opened without re-fetched state holds off",
			event: prEvent(EventPROpened, "alice"),
		},
		{
			name:       "PR synced without prior review dispatches review",
			event:      prEvent(EventPRSynced, "alice"),
			state:      State{ReviewLenses: testLenses, PR: openPR("abc")},
			wantAction: ActionReview,
		},
		{
			// The lens's report landed at head: its standing is an
			// input the declaration names, the fan-out has nothing left
			// to ask it for, and the review-following rows own the PR
			// (§forgejo/decisions/review-lenses, s-git/maitred#260).
			name:  "PR synced where the lens reported a comment at head holds off — its dispatch landed",
			event: prEvent(EventPRSynced, "alice"),
			state: State{ReviewLenses: testLenses, PR: openPR("abc"), Reviews: []Review{review("COMMENT", "carol", testTime)}},
		},
		{
			name:       "PR synced not mergeable dispatches rebase",
			event:      prEvent(EventPRSynced, "alice"),
			state:      State{ReviewLenses: testLenses, PR: notMergeablePR("abc")},
			wantAction: ActionRebase,
		},
		{
			name:  "PR synced pushed by the reviewing author holds off",
			event: prEvent(EventPRSynced, "carol"),
			state: State{ReviewLenses: testLenses, PR: openPR("abc"), Reviews: []Review{review("APPROVED", "carol", testTime)}},
		},
		{
			name:       "PR synced pushed by the reviewing author of an older review dispatches every lens — the push predates any lens standing at head",
			event:      prEvent(EventPRSynced, "bob"),
			state:      State{ReviewLenses: testLenses, PR: openPR("abc"), Reviews: []Review{reviewAt("APPROVED", "bob", "sha-prev", testTime), reviewAt("COMMENT", "carol", "sha-prev", testTime2)}},
			wantAction: ActionReview,
		},
		{
			name:  "PR synced pushed by the latest reviewing author holds off",
			event: prEvent(EventPRSynced, "carol"),
			state: State{ReviewLenses: testLenses, PR: openPR("abc"), Reviews: []Review{reviewAt("APPROVED", "bob", "sha-prev", testTime), reviewAt("COMMENT", "carol", "sha-prev", testTime2)}},
		},
		{
			name:       "PR synced pushed by the implementer after a review dispatches every lens",
			event:      prEvent(EventPRSynced, "alice"),
			state:      State{ReviewLenses: testLenses, PR: openPR("abc"), Reviews: []Review{reviewAt(ReviewChangesRequested, "carol", "sha-prev", testTime)}},
			wantAction: ActionReview,
		},
		{
			// The trigger-review label is the explicit request for an
			// agentic review (§forgejo/decisions/label-triggered-review).
			name:       "PR synced carrying trigger-review without a review dispatches review",
			event:      prEvent(EventPRSynced, "alice"),
			state:      State{ReviewLenses: testLenses, PR: labelledPR("abc", LabelTriggerReview)},
			wantAction: ActionReview,
		},
		{
			name:       "PR synced carrying trigger-review with a review re-fires the lens",
			event:      prEvent(EventPRSynced, "alice"),
			state:      State{ReviewLenses: testLenses, PR: labelledPR("abc", LabelTriggerReview), Reviews: []Review{review("APPROVED", "carol", testTime)}},
			wantAction: ActionReview,
		},
		{
			// The label is an explicit request, not the author's own
			// push: the reviewing-author sender guard does not
			// suppress a label-requested review
			// (§forgejo/decisions/label-triggered-review).
			name:       "PR synced carrying trigger-review pushed by the reviewing author dispatches the lens review",
			event:      prEvent(EventPRSynced, "carol"),
			state:      State{ReviewLenses: testLenses, PR: labelledPR("abc", LabelTriggerReview), Reviews: []Review{review("APPROVED", "carol", testTime)}},
			wantAction: ActionReview,
		},
		{
			name:       "PR synced carrying a differently cased trigger-review label dispatches the fan-out at the current revision",
			event:      prEvent(EventPRSynced, "carol"),
			state:      State{ReviewLenses: testLenses, PR: labelledPR("abc", "Trigger-Review"), Reviews: []Review{review("APPROVED", "carol", testTime)}},
			wantAction: ActionReview,
		},
		{
			// Keyed to the label's presence at a standing the engine has
			// not dispatched against: the label merely present does not
			// re-fire the review (§forgejo/decisions/label-triggered-review,
			// §forgejo/decisions/loop-prevention, s-git/maitred#260).
			name:      "PR synced carrying trigger-review already dispatched at this standing holds off",
			event:     prEvent(EventPRSynced, "alice"),
			state:     State{ReviewLenses: testLenses, PR: labelledPR("abc", LabelTriggerReview), Reviews: []Review{review("APPROVED", "carol", testTime)}},
			watermark: lensWatermark(lensDigest(labelledPR("abc", LabelTriggerReview), []Review{review("APPROVED", "carol", testTime)}, testLenses, "carol"), "carol"),
		},
		{
			// The label requests a review of mergeable work; a
			// conflicting PR is rebased first
			// (§forgejo/decisions/label-triggered-review).
			name:       "PR synced carrying trigger-review but not mergeable dispatches rebase",
			event:      prEvent(EventPRSynced, "alice"),
			state:      State{ReviewLenses: testLenses, PR: labelledPRNotMergeable("abc", LabelTriggerReview)},
			wantAction: ActionRebase,
		},
		{
			name:       "PR review changes-requested dispatches fix-feedback",
			event:      prEvent(EventPRReviewed, "carol"),
			state:      State{ReviewLenses: testLenses, PR: openPR("abc"), Reviews: []Review{review(ReviewChangesRequested, "carol", testTime)}},
			wantAction: ActionFixFeedback,
		},
		{
			// The ownership gate: fix-feedback is the implementer's
			// action, dispatched only when the PR's author is the
			// configured implementer identity — a human handling their
			// own PR must not be collided with
			// (§forgejo/decisions/loop-prevention, s-git/maitred#143).
			name:  "PR review changes-requested on a PR not authored by the implementer identity holds off",
			event: prEvent(EventPRReviewed, "carol"),
			state: State{
				ReviewLenses:        testLenses,
				PR:                  openPRBy("skrewz-bot", "abc"),
				Reviews:             []Review{review(ReviewChangesRequested, "carol", testTime)},
				ImplementerIdentity: testImplementerIdentity,
			},
		},
		{
			name:  "PR review changes-requested on a PR authored by the implementer identity dispatches fix-feedback",
			event: prEvent(EventPRReviewed, "carol"),
			state: State{
				ReviewLenses:        testLenses,
				PR:                  openPRBy(testImplementerIdentity, "abc"),
				Reviews:             []Review{review(ReviewChangesRequested, "carol", testTime)},
				ImplementerIdentity: testImplementerIdentity,
			},
			wantAction: ActionFixFeedback,
		},
		{
			// An unset identity keeps the gate inert: dispatch exactly
			// as before, whatever the author (§forgejo/config/implementer-identity).
			name:       "PR review changes-requested with no implementer identity configured dispatches fix-feedback whatever the author",
			event:      prEvent(EventPRReviewed, "carol"),
			state:      State{ReviewLenses: testLenses, PR: openPRBy("skrewz-bot", "abc"), Reviews: []Review{review(ReviewChangesRequested, "carol", testTime)}},
			wantAction: ActionFixFeedback,
		},
		{
			// A PR whose author is empty (no user in the API
			// response) reads as not owned when an identity is
			// configured: the fail-closed exact match, pinned at
			// the decision level so a future TrimSpace- or
			// EqualFold-style tweak to the comparison cannot
			// silently widen who gets dispatched
			// (§forgejo/client/operations, s-git/maitred#143).
			name:  "PR review changes-requested with an empty author and a configured implementer identity holds off",
			event: prEvent(EventPRReviewed, "carol"),
			state: State{
				ReviewLenses:        testLenses,
				PR:                  openPRBy("", "abc"),
				Reviews:             []Review{review(ReviewChangesRequested, "carol", testTime)},
				ImplementerIdentity: testImplementerIdentity,
			},
		},
		{
			// The gate covers fix-feedback alone: reviewing and
			// reporting on a human-owned PR remain intended
			// (s-git/maitred#143).
			name:  "PR review approved on a PR not authored by the implementer identity dispatches merge-or-wait",
			event: prEvent(EventPRReviewed, "carol"),
			state: optedIntoMerge(State{
				ReviewLenses:        testLenses,
				PR:                  openPRBy("skrewz-bot", "abc"),
				Reviews:             []Review{review("APPROVED", "carol", testTime)},
				ImplementerIdentity: testImplementerIdentity,
			}),
			wantAction: ActionMergeOrWait,
		},
		{
			name:       "PR review approved dispatches merge-or-wait",
			event:      prEvent(EventPRReviewed, "carol"),
			state:      optedIntoMerge(State{ReviewLenses: testLenses, PR: openPR("abc"), Reviews: []Review{review("APPROVED", "carol", testTime)}}),
			wantAction: ActionMergeOrWait,
		},
		{
			// A submitted review decides on the review's own content: what
			// stops an un-commissioned merge is the merge gate, named by
			// its open blockers, not a rejection decided ahead of the row
			// (§forgejo/decisions/merge-gate, s-git/maitred#151).
			name:  "PR review approved whose connected issue is blocked by an open ideation issue holds off at the merge gate",
			event: prEvent(EventPRReviewed, "carol"),
			state: State{
				ReviewLenses: testLenses,
				PR:           openPR("abc"),
				Reviews:      []Review{review("APPROVED", "carol", testTime)},
				ConnectedIssues: []ConnectedIssue{{
					Issue:    *connectedIssue(),
					Blockers: []Issue{{Number: 1, State: "open", Repository: "o/r", Labels: []string{LabelIdeation}}},
				}},
			},
		},
		{
			name:  "PR review changes-requested whose connected issue is blocked by an open ideation issue dispatches fix-feedback",
			event: prEvent(EventPRReviewed, "carol"),
			state: State{
				ReviewLenses: testLenses,
				PR:           openPR("abc"),
				Reviews:      []Review{review(ReviewChangesRequested, "carol", testTime)},
				ConnectedIssues: []ConnectedIssue{{
					Issue:    *connectedIssue(),
					Blockers: []Issue{{Number: 1, State: "open", Repository: "o/r", Labels: []string{LabelIdeation}}},
				}},
			},
			wantAction: ActionFixFeedback,
		},
		{
			name:  "PR review approved whose connected issue is blocked only by a closed ideation issue dispatches merge-or-wait",
			event: prEvent(EventPRReviewed, "carol"),
			state: optedIntoMerge(State{
				ReviewLenses: testLenses,
				PR:           openPR("abc"),
				Reviews:      []Review{review("APPROVED", "carol", testTime)},
				ConnectedIssues: []ConnectedIssue{{
					Issue:    *connectedIssue(),
					Blockers: []Issue{{Number: 1, State: "closed", Repository: "o/r", Labels: []string{LabelIdeation}}},
				}},
			}),
			wantAction: ActionMergeOrWait,
		},
		{
			name:  "PR review comment holds off",
			event: prEvent(EventPRReviewed, "carol"),
			state: State{ReviewLenses: testLenses, PR: openPR("abc"), Reviews: []Review{review("COMMENT", "carol", testTime)}},
		},
		{
			name:  "PR review without reviews on re-fetch holds off",
			event: prEvent(EventPRReviewed, "carol"),
			state: State{ReviewLenses: testLenses, PR: openPR("abc")},
		},
		{
			name:       "PR review latest review wins",
			event:      prEvent(EventPRReviewed, "carol"),
			state:      optedIntoMerge(State{ReviewLenses: testLenses, PR: openPR("abc"), Reviews: []Review{review(ReviewChangesRequested, "carol", testTime), review("APPROVED", "carol", testTime2)}}),
			wantAction: ActionMergeOrWait,
		},
		// The merge gate: merge-or-wait only when no connected
		// issue has an open blocker (§forgejo/decisions/merge-gate).
		{
			name:  "PR review approved with a connected issue blocked by an open issue holds off",
			event: prEvent(EventPRReviewed, "carol"),
			state: State{
				ReviewLenses: testLenses,
				PR:           openPR("abc"), Reviews: []Review{review("APPROVED", "carol", testTime)},
				ConnectedIssues: []ConnectedIssue{connectedIssueOf(7, gateBlocker("o/r", 3, "closed"), gateBlocker("o/r", 4, "open"))},
			},
		},
		{
			name:  "PR review approved with a connected issue's blockers all closed dispatches merge-or-wait",
			event: prEvent(EventPRReviewed, "carol"),
			state: optedIntoMerge(State{
				ReviewLenses: testLenses,
				PR:           openPR("abc"), Reviews: []Review{review("APPROVED", "carol", testTime)},
				ConnectedIssues: []ConnectedIssue{connectedIssueOf(7, gateBlocker("o/r", 3, "closed"))},
			}),
			wantAction: ActionMergeOrWait,
		},
		{
			name:  "PR review approved with the second connected issue blocked holds off",
			event: prEvent(EventPRReviewed, "carol"),
			state: State{
				ReviewLenses: testLenses,
				PR:           openPR("abc"), Reviews: []Review{review("APPROVED", "carol", testTime)},
				ConnectedIssues: []ConnectedIssue{
					connectedIssueOf(7, gateBlocker("o/r", 3, "closed")),
					connectedIssueOf(8, gateBlocker("other/repo", 5, "open")),
				},
			},
		},
		{
			name:  "PR review changes-requested with a connected issue blocked still dispatches fix-feedback",
			event: prEvent(EventPRReviewed, "carol"),
			state: State{
				ReviewLenses: testLenses,
				PR:           openPR("abc"), Reviews: []Review{review(ReviewChangesRequested, "carol", testTime)},
				ConnectedIssues: []ConnectedIssue{connectedIssueOf(7, gateBlocker("o/r", 3, "open"))},
			},
			wantAction: ActionFixFeedback,
		},
		{
			name:  "PR synced with a connected issue blocked dispatches the fan-out — the push path decides no merge",
			event: prEvent(EventPRSynced, "alice"),
			state: State{
				ReviewLenses: testLenses,
				PR:           openPR("abc"), Reviews: []Review{reviewAt("COMMENT", "carol", "sha-prev", testTime)},
				ConnectedIssues: []ConnectedIssue{connectedIssueOf(7, gateBlocker("o/r", 3, "open"))},
			},
			wantAction: ActionReview,
		},
		{
			name:  "PR opened with a connected issue blocked dispatches review — the open path decides no merge",
			event: prEvent(EventPROpened, "alice"),
			state: State{
				ReviewLenses:    testLenses,
				PR:              openPR("abc"),
				ConnectedIssues: []ConnectedIssue{connectedIssueOf(7, gateBlocker("o/r", 3, "open"))},
			},
			wantAction: ActionReview,
		},
		// The sync set: a member PR's approval never merges on its
		// own — landing is the set's decision — and the approval
		// emits the set it belongs to for evaluation
		// (§forgejo/decisions/sync-set).
		{
			name:  "PR review approved on a sync-set member PR holds off and emits its sync set",
			event: prEvent(EventPRReviewed, "carol"),
			state: State{
				ReviewLenses:    testLenses,
				PR:              openPR("abc"),
				Reviews:         []Review{review("APPROVED", "carol", testTime)},
				ConnectedIssues: []ConnectedIssue{syncMemberConnected(7, 11)},
			},
			wantSyncSets: []CascadeDispatch{{Key: Key{Repo: "o/r", Kind: KindIssue, Number: 11}, Action: ActionSync}},
		},
		{
			name:  "reconcile PR approved at head on a sync-set member holds off and emits its sync set",
			event: prEvent(EventReconcile, "maitred"),
			state: State{
				ReviewLenses:    testLenses,
				PR:              openPR("abc"),
				Reviews:         []Review{review("APPROVED", "carol", testTime)},
				ConnectedIssues: []ConnectedIssue{syncMemberConnected(7, 11)},
			},
			wantSyncSets: []CascadeDispatch{{Key: Key{Repo: "o/r", Kind: KindIssue, Number: 11}, Action: ActionSync}},
		},
		{
			name:  "PR review changes-requested on a sync-set member still dispatches fix-feedback",
			event: prEvent(EventPRReviewed, "carol"),
			state: State{
				ReviewLenses:    testLenses,
				PR:              openPR("abc"),
				Reviews:         []Review{review(ReviewChangesRequested, "carol", testTime)},
				ConnectedIssues: []ConnectedIssue{syncMemberConnected(7, 11)},
			},
			wantAction: ActionFixFeedback,
		},
		{
			name:  "PR review approved on a member of no open sync set dispatches merge-or-wait — a retired set is no gate",
			event: prEvent(EventPRReviewed, "carol"),
			state: optedIntoMerge(State{
				ReviewLenses:    testLenses,
				PR:              openPR("abc"),
				Reviews:         []Review{review("APPROVED", "carol", testTime)},
				ConnectedIssues: []ConnectedIssue{syncMemberWithoutSets(7)},
			}),
			wantAction: ActionMergeOrWait,
		},
		{
			name:  "reconcile PR approved at head on a member of no open sync set dispatches merge-or-wait",
			event: prEvent(EventReconcile, "maitred"),
			state: optedIntoMerge(State{
				ReviewLenses:    testLenses,
				PR:              openPR("abc"),
				Reviews:         []Review{review("APPROVED", "carol", testTime)},
				ConnectedIssues: []ConnectedIssue{syncMemberWithoutSets(7)},
			}),
			wantAction: ActionMergeOrWait,
		},
		{
			name:  "PR review approved on a member carrying both merge opt-ins holds off with no open set — the error state is contained",
			event: prEvent(EventPRReviewed, "carol"),
			state: State{
				ReviewLenses:    testLenses,
				PR:              openPR("abc"),
				Reviews:         []Review{review("APPROVED", "carol", testTime)},
				ConnectedIssues: []ConnectedIssue{dualLabelledSyncMember(7)},
			},
		},
		{
			name:  "reconcile issue carrying the sync label with no members holds off — an empty set has nothing to land",
			event: issueEvent(EventReconcile),
			state: State{ReviewLenses: testLenses, Issue: syncIssueFixture(7)},
		},
		{
			// The sweep is the set's only backstop, so the sync row
			// is tested first: a second kind claim is authoring the
			// engine names rather than resolves by label order
			// (§forgejo/decisions/sync-set).
			name:  "reconcile issue carrying sync alongside outcome holds off naming both kind labels",
			event: issueEvent(EventReconcile),
			state: State{
				ReviewLenses: testLenses,
				Issue:        syncIssueWithLabel(7, LabelOutcome),
				SyncMembers:  []SyncMember{syncMemberFixture(4, 40), closedSyncMemberFixture(5)},
				Blockers:     []Issue{{Number: 4, State: "closed", Repository: "o/r"}, {Number: 5, State: "closed", Repository: "o/r"}},
			},
		},
		{
			name:  "reconcile issue carrying sync alongside ideation holds off naming both kind labels",
			event: issueEvent(EventReconcile),
			state: State{
				ReviewLenses: testLenses,
				Issue:        syncIssueWithLabel(7, LabelIdeation),
				Blockers:     []Issue{{Number: 4, State: "closed", Repository: "o/r"}},
			},
		},
		{
			name:       "reconcile sync issue with every member closed or approved dispatches sync",
			event:      issueEvent(EventReconcile),
			state:      State{ReviewLenses: testLenses, Issue: syncIssueFixture(7), SyncMembers: []SyncMember{syncMemberFixture(4, 40), closedSyncMemberFixture(5)}},
			wantAction: ActionSync,
		},
		{
			name:  "reconcile sync issue with an unlabelled open member holds off — the member awaits a human",
			event: issueEvent(EventReconcile),
			state: State{ReviewLenses: testLenses, Issue: syncIssueFixture(7), SyncMembers: []SyncMember{
				syncMemberFixture(4, 40),
				{Issue: Issue{Number: 5, State: "open", Repository: "o/r", UpdatedAt: testTime}},
			}},
		},
		{
			name:  "reconcile sync issue with a member whose PR is not approved at head holds off",
			event: issueEvent(EventReconcile),
			state: State{ReviewLenses: testLenses, Issue: syncIssueFixture(7), SyncMembers: []SyncMember{
				syncMemberFixture(4, 40),
				func() SyncMember {
					m := syncMemberFixture(5, 50)
					m.Reviews = []Review{{Event: ReviewChangesRequested, Author: "carol", CommitID: m.PR.HeadSHA, SubmittedAt: testTime}}
					return m
				}(),
			}},
		},
		{
			name:  "reconcile sync issue with a member whose PR has merge conflicts holds off",
			event: issueEvent(EventReconcile),
			state: State{ReviewLenses: testLenses, Issue: syncIssueFixture(7), SyncMembers: []SyncMember{
				func() SyncMember {
					m := syncMemberFixture(4, 40)
					m.PR.Mergeable = false
					return m
				}(),
				closedSyncMemberFixture(5),
			}},
		},
		{
			name:  "reconcile sync issue already dispatched at the set digest holds off",
			event: issueEvent(EventReconcile),
			state: State{ReviewLenses: testLenses, Issue: syncIssueFixture(7), SyncMembers: []SyncMember{syncMemberFixture(4, 40), closedSyncMemberFixture(5)}},
			watermark: &Watermark{Action: string(ActionSync), Revision: setDigest(syncIssueFixture(7),
				closedSyncMemberFixture(5), syncMemberFixture(4, 40))},
		},
		{
			name:       "reconcile sync issue whose set state moved re-dispatches over the watermark",
			event:      issueEvent(EventReconcile),
			state:      State{ReviewLenses: testLenses, Issue: syncIssueFixture(7), SyncMembers: []SyncMember{syncMemberFixture(4, 40), syncMemberFixture(5, 50)}},
			watermark:  &Watermark{Action: string(ActionSync), Revision: setDigest(syncIssueFixture(7), []SyncMember{syncMemberFixture(4, 40), closedSyncMemberFixture(5)}...)},
			wantAction: ActionSync,
		},
		{
			name:  "issue opened carrying the sync label holds off — never an implement candidate",
			event: issueEvent(EventIssueOpened),
			state: State{ReviewLenses: testLenses, Issue: syncIssueFixture(7)},
		},
		{
			name:  "PR merged holds off; the cascade for the issue it auto-closed is the map's close entry",
			event: prEvent(EventPRMerged, "alice"),
			state: State{ReviewLenses: testLenses, PR: mergedPR("abc"), CascadeRoot: cascadeFixture()},
		},
		{
			name:  "PR merged but not merged on re-fetch holds off",
			event: prEvent(EventPRMerged, "alice"),
			state: State{ReviewLenses: testLenses, PR: openPR("abc")},
		},
		{
			name:  "PR closed without merging holds off",
			event: prEvent(EventPRClosed, "alice"),
			state: State{ReviewLenses: testLenses, PR: closedPR("abc")},
		},
		{
			name:       "reconcile issue behaves like issue opened",
			event:      issueEvent(EventReconcile),
			state:      State{ReviewLenses: testLenses, Issue: openIssue()},
			wantAction: ActionImplement,
		},
		{
			name:  "reconcile blocked issue holds off",
			event: issueEvent(EventReconcile),
			state: State{ReviewLenses: testLenses, Issue: openIssue(), Blockers: []Issue{{Number: 3, State: "open", Repository: "o/r"}}},
		},
		{
			name:       "reconcile PR behaves like PR synced",
			event:      prEvent(EventReconcile, "maitred"),
			state:      State{ReviewLenses: testLenses, PR: openPR("abc")},
			wantAction: ActionReview,
		},
		{
			name:       "reconcile PR standing at a comment review dispatches fix-feedback",
			event:      prEvent(EventReconcile, "maitred"),
			state:      State{ReviewLenses: testLenses, PR: openPR("abc"), Reviews: []Review{review("COMMENT", "carol", testTime)}},
			wantAction: ActionFixFeedback,
		},
		{
			// The sweep follows a changes-requested review into
			// fix-feedback only for a PR the implementer identity owns
			// (§forgejo/decisions/loop-prevention, s-git/maitred#143).
			name:  "reconcile PR standing at a changes-requested review on a PR not authored by the implementer identity holds off",
			event: prEvent(EventReconcile, "maitred"),
			state: State{
				ReviewLenses:        testLenses,
				PR:                  openPRBy("skrewz-bot", "abc"),
				Reviews:             []Review{review(ReviewChangesRequested, "carol", testTime)},
				ImplementerIdentity: testImplementerIdentity,
			},
		},
		{
			name:  "reconcile PR standing at a comment review on a PR not authored by the implementer identity holds off",
			event: prEvent(EventReconcile, "maitred"),
			state: State{
				ReviewLenses:        testLenses,
				PR:                  openPRBy("skrewz-bot", "abc"),
				Reviews:             []Review{review("COMMENT", "carol", testTime)},
				ImplementerIdentity: testImplementerIdentity,
			},
		},
		{
			name:  "reconcile PR standing at a comment review authored by the implementer identity dispatches fix-feedback",
			event: prEvent(EventReconcile, "maitred"),
			state: State{
				ReviewLenses:        testLenses,
				PR:                  openPRBy(testImplementerIdentity, "abc"),
				Reviews:             []Review{review("COMMENT", "carol", testTime)},
				ImplementerIdentity: testImplementerIdentity,
			},
			wantAction: ActionFixFeedback,
		},
		{
			// The sweep's other PR rows are untouched by the gate:
			// an approved human-owned PR still reaches
			// merge-or-wait, a synced one still reaches review
			// (s-git/maitred#143).
			name:  "reconcile PR standing at an approved review on a PR not authored by the implementer identity dispatches merge-or-wait",
			event: prEvent(EventReconcile, "maitred"),
			state: optedIntoMerge(State{
				ReviewLenses:        testLenses,
				PR:                  openPRBy("skrewz-bot", "abc"),
				Reviews:             []Review{review("APPROVED", "carol", testTime)},
				ImplementerIdentity: testImplementerIdentity,
			}),
			wantAction: ActionMergeOrWait,
		},
		{
			name:       "PR synced on a PR not authored by the implementer identity dispatches review",
			event:      prEvent(EventPRSynced, "skrewz-bot"),
			state:      State{ReviewLenses: testLenses, PR: openPRBy("skrewz-bot", "abc"), ImplementerIdentity: testImplementerIdentity},
			wantAction: ActionReview,
		},
		{
			name:       "reconcile PR standing at a changes-requested review dispatches fix-feedback",
			event:      prEvent(EventReconcile, "maitred"),
			state:      State{ReviewLenses: testLenses, PR: openPR("abc"), Reviews: []Review{review(ReviewChangesRequested, "carol", testTime)}},
			wantAction: ActionFixFeedback,
		},
		{
			name:       "reconcile PR standing at an approved review dispatches merge-or-wait",
			event:      prEvent(EventReconcile, "maitred"),
			state:      optedIntoMerge(State{ReviewLenses: testLenses, PR: openPR("abc"), Reviews: []Review{review("APPROVED", "carol", testTime)}}),
			wantAction: ActionMergeOrWait,
		},
		{
			name:  "reconcile PR standing at an approved review with a connected issue blocked holds off",
			event: prEvent(EventReconcile, "maitred"),
			state: State{
				ReviewLenses: testLenses,
				PR:           openPR("abc"), Reviews: []Review{review("APPROVED", "carol", testTime)},
				ConnectedIssues: []ConnectedIssue{connectedIssueOf(7, gateBlocker("o/r", 3, "open"))},
			},
		},
		{
			name:  "reconcile PR standing at a changes-requested review with a connected issue blocked still dispatches fix-feedback",
			event: prEvent(EventReconcile, "maitred"),
			state: State{
				ReviewLenses: testLenses,
				PR:           openPR("abc"), Reviews: []Review{review(ReviewChangesRequested, "carol", testTime)},
				ConnectedIssues: []ConnectedIssue{connectedIssueOf(7, gateBlocker("o/r", 3, "open"))},
			},
			wantAction: ActionFixFeedback,
		},
		{
			name:       "reconcile PR standing at a dismissed review dispatches that lens again — a dismissed approval is no approval",
			event:      prEvent(EventReconcile, "maitred"),
			state:      State{ReviewLenses: testLenses, PR: openPR("abc"), Reviews: []Review{review("DISMISSED", "carol", testTime)}},
			wantAction: ActionReview,
		},
		{
			name:       "reconcile PR whose reviews predate the head dispatches the fan-out at the new head",
			event:      prEvent(EventReconcile, "maitred"),
			state:      State{ReviewLenses: testLenses, PR: openPR("def"), Reviews: []Review{review(ReviewChangesRequested, "carol", testTime)}},
			wantAction: ActionReview,
		},
		{
			// The sweep's PR path decides as PR synced and as the
			// review-following rows do; a connected issue blocked by an
			// open ideation issue is the merge gate's business alone
			// (§forgejo/decisions/merge-gate, s-git/maitred#151).
			name:  "reconcile PR whose connected issue is blocked by an open ideation issue dispatches review",
			event: prEvent(EventReconcile, "maitred"),
			state: State{
				ReviewLenses: testLenses,
				PR:           openPR("abc"),
				ConnectedIssues: []ConnectedIssue{{
					Issue:    *connectedIssue(),
					Blockers: []Issue{{Number: 1, State: "open", Repository: "o/r", Labels: []string{LabelIdeation}}},
				}},
			},
			wantAction: ActionReview,
		},
		{
			// The label overrides the trigger, not the review's
			// content: a label-requested review that has landed and
			// approves at head decides on under the merge policy
			// (§forgejo/decisions/label-triggered-review).
			name:       "reconcile PR carrying trigger-review standing at an approved review dispatches merge-or-wait",
			event:      prEvent(EventReconcile, "alice"),
			state:      optedIntoMerge(State{ReviewLenses: testLenses, PR: labelledPR("abc", LabelTriggerReview), Reviews: []Review{review("APPROVED", "carol", testTime)}}),
			wantAction: ActionMergeOrWait,
		},
		{
			name:  "reconcile PR standing at an approved review whose connected issue is blocked by an open ideation issue holds off at the merge gate",
			event: prEvent(EventReconcile, "maitred"),
			state: State{
				ReviewLenses: testLenses,
				PR:           openPR("abc"),
				Reviews:      []Review{review("APPROVED", "carol", testTime)},
				ConnectedIssues: []ConnectedIssue{{
					Issue:    *connectedIssue(),
					Blockers: []Issue{{Number: 1, State: "open", Repository: "o/r", Labels: []string{LabelIdeation}}},
				}},
			},
		},
		{
			// The issue-path rows pace themselves on the digest of their
			// declared inputs, so a watermark recording a revision
			// records no digest the row can answer with, and the state
			// dispatches (s-git/maitred#259).
			name:       "implement watermarked at a revision dispatches: the digest is what the row compares",
			event:      issueEvent(EventIssueOpened),
			state:      State{ReviewLenses: testLenses, Issue: openIssue()},
			watermark:  &Watermark{Action: "implement", Revision: testRev},
			wantAction: ActionImplement,
		},
		{
			name:       "reassess watermarked at a revision dispatches for the same reason",
			event:      issueEvent(EventIssueEdited),
			state:      State{ReviewLenses: testLenses, Issue: openIssue()},
			watermark:  &Watermark{Action: "reassess", Revision: testRev},
			wantAction: ActionReassess,
		},
		{
			// A pull-request row reads the digest of its declared inputs
			// the way an issue-path row does, so a watermark holding an
			// older kind of value records nothing this row can answer with
			// and the state dispatches; its re-fire is the bound's to pace
			// (s-git/maitred#260).
			name:       "review watermarked at a revision dispatches: the digest is what the row compares",
			event:      prEvent(EventPROpened, "alice"),
			state:      State{ReviewLenses: testLenses, PR: openPR("abc")},
			watermark:  lensWatermark("abc", "carol"),
			wantAction: ActionReview,
		},
		{
			name:      "lens review already dispatched at the revision holds off",
			event:     prEvent(EventPRSynced, "alice"),
			state:     State{ReviewLenses: testLenses, PR: openPR("abc"), Reviews: []Review{review("COMMENT", "carol", testTime)}},
			watermark: lensWatermark("abc", "carol"),
		},
		{
			name:       "fix-feedback watermarked at a revision dispatches: the digest is what the row compares",
			event:      prEvent(EventPRReviewed, "carol"),
			state:      State{ReviewLenses: testLenses, PR: openPR("abc"), Reviews: []Review{review(ReviewChangesRequested, "carol", testTime)}},
			watermark:  &Watermark{Action: "fix-feedback", Revision: "abc"},
			wantAction: ActionFixFeedback,
		},
		{
			// A PR with no merge opt-in holds off on the event path
			// whatever the watermark records: the opt-in gates the
			// dispatch on every path, the re-fire is scoped to the
			// labelled PR (§forgejo/decisions/merge-gate,
			// s-git/maitred#179, s-git/maitred#197).
			name:      "merge-or-wait already dispatched at the revision holds off without the opt-in",
			event:     prEvent(EventPRReviewed, "carol"),
			state:     State{ReviewLenses: testLenses, PR: openPR("abc"), Reviews: []Review{review("APPROVED", "carol", testTime)}},
			watermark: &Watermark{Action: "merge-or-wait", Revision: "abc"},
		},
		{
			name:       "reconcile PR fix-feedback already dispatched at the revision re-fires: the state at head is the watermark",
			event:      prEvent(EventReconcile, "maitred"),
			state:      State{ReviewLenses: testLenses, PR: openPR("abc"), Reviews: []Review{review(ReviewChangesRequested, "carol", testTime)}},
			watermark:  &Watermark{Action: "fix-feedback", Revision: "abc"},
			wantAction: ActionFixFeedback,
		},
		{
			name:       "reconcile PR standing at a comment review, fix-feedback already dispatched at the revision, re-fires",
			event:      prEvent(EventReconcile, "maitred"),
			state:      State{ReviewLenses: testLenses, PR: openPR("abc"), Reviews: []Review{review("COMMENT", "carol", testTime)}},
			watermark:  &Watermark{Action: "fix-feedback", Revision: "abc"},
			wantAction: ActionFixFeedback,
		},
		{
			name:       "PR commented decides as reconcile: approved at head dispatches merge-or-wait",
			event:      prEvent(EventPRCommented, "alice"),
			state:      optedIntoMerge(State{ReviewLenses: testLenses, PR: openPR("abc"), Reviews: []Review{review("APPROVED", "carol", testTime)}}),
			wantAction: ActionMergeOrWait,
		},
		{
			name:       "PR commented decides as reconcile: changes-requested at head dispatches fix-feedback",
			event:      prEvent(EventPRCommented, "alice"),
			state:      State{ReviewLenses: testLenses, PR: openPR("abc"), Reviews: []Review{review(ReviewChangesRequested, "carol", testTime)}},
			wantAction: ActionFixFeedback,
		},
		{
			name:       "PR commented decides as reconcile: comment review at head dispatches fix-feedback",
			event:      prEvent(EventPRCommented, "alice"),
			state:      State{ReviewLenses: testLenses, PR: openPR("abc"), Reviews: []Review{review("COMMENT", "carol", testTime)}},
			wantAction: ActionFixFeedback,
		},
		{
			name:       "PR commented decides as reconcile: no review dispatches review",
			event:      prEvent(EventPRCommented, "alice"),
			state:      State{ReviewLenses: testLenses, PR: openPR("abc")},
			wantAction: ActionReview,
		},
		{
			name:      "PR commented, merge-or-wait already dispatched at the revision, holds off without the opt-in",
			event:     prEvent(EventPRCommented, "alice"),
			state:     State{ReviewLenses: testLenses, PR: openPR("abc"), Reviews: []Review{review("APPROVED", "carol", testTime)}},
			watermark: &Watermark{Action: "merge-or-wait", Revision: "abc"},
		},
		{
			name:  "PR commented but closed on re-fetch holds off",
			event: prEvent(EventPRCommented, "alice"),
			state: State{ReviewLenses: testLenses, PR: closedPR("abc")},
		},
		{
			name:  "commented event on an issue kind holds off",
			event: issueEvent(EventPRCommented),
			state: State{ReviewLenses: testLenses, Issue: openIssue()},
		},
		{
			name:       "rebase watermarked at a revision dispatches: the digest is what the row compares",
			event:      prEvent(EventPRSynced, "alice"),
			state:      State{ReviewLenses: testLenses, PR: notMergeablePR("abc")},
			watermark:  &Watermark{Action: "rebase", Revision: "abc"},
			wantAction: ActionRebase,
		},
		{
			name:       "a different revision dispatches",
			event:      issueEvent(EventIssueOpened),
			state:      State{ReviewLenses: testLenses, Issue: openIssue()},
			watermark:  &Watermark{Action: "implement", Revision: testRev2},
			wantAction: ActionImplement,
		},
		{
			name:       "a different action dispatches",
			event:      issueEvent(EventIssueOpened),
			state:      State{ReviewLenses: testLenses, Issue: openIssue()},
			watermark:  &Watermark{Action: "reassess", Revision: testRev},
			wantAction: ActionImplement,
		},
		{
			name:       "a review watermark does not block the fan-out at a new revision",
			event:      prEvent(EventPRSynced, "alice"),
			state:      State{ReviewLenses: testLenses, PR: openPR("abc"), Reviews: []Review{reviewAt("COMMENT", "carol", "sha-prev", testTime)}},
			watermark:  &Watermark{Action: "review", Revision: "abc"},
			wantAction: ActionReview,
		},
		{
			name:  "an unknown event type holds off",
			event: Event{Type: EventType("bogus"), Repo: "o/r", Kind: KindIssue, Number: 7},
		},
		// State is the watermark for the rows whose dispatch
		// actions, revision notwithstanding
		// (§forgejo/reconciliation/the-state-is-the-watermark).
		{
			name:       "reconcile open fully unblocked outcome tracker dispatches wrap-up",
			event:      issueEvent(EventReconcile),
			state:      State{ReviewLenses: testLenses, Issue: trackerIssue()},
			wantAction: ActionWrapUp,
		},
		{
			name:       "reconcile re-fires wrap-up for a tracker already dispatched at an unchanged revision",
			event:      issueEvent(EventReconcile),
			state:      State{ReviewLenses: testLenses, Issue: trackerIssue()},
			watermark:  &Watermark{Action: "wrap-up", Revision: testRev},
			wantAction: ActionWrapUp,
		},
		{
			name:  "reconcile outcome tracker with an open blocker and no ideation blocker holds off",
			event: issueEvent(EventReconcile),
			state: State{ReviewLenses: testLenses, Issue: trackerIssue(), Blockers: []Issue{{Number: 3, State: "open", Repository: "o/r"}}},
		},
		// A commissioned forest stays under curation: closing the ideation issue
		// removes the root from the sweep's enumeration, so the tracker's own
		// row carries the curation until the forest is finished
		// (§forgejo/reconciliation/the-state-is-the-watermark).
		{
			name:  "reconcile commissioned unfinished tracker dispatches decompose",
			event: issueEvent(EventReconcile),
			state: State{ReviewLenses: testLenses, Issue: trackerIssue(), ForestGate: firstObservation(), Blockers: []Issue{
				{Number: 3, State: "closed", Repository: "o/r", Labels: []string{LabelIdeation}},
				{Number: 8, State: "open", Repository: "o/r"},
			}},
			wantAction: ActionDecompose,
		},
		{
			name:  "reconcile dispatches decompose for a commissioned tracker whose forest the store has not observed, whatever the watermark records",
			event: issueEvent(EventReconcile),
			state: State{ReviewLenses: testLenses, Issue: trackerIssue(), ForestGate: firstObservation(), Blockers: []Issue{
				{Number: 3, State: "closed", Repository: "o/r", Labels: []string{LabelIdeation}},
				{Number: 8, State: "open", Repository: "o/r"},
			}},
			watermark:  &Watermark{Action: "decompose", Revision: testRev},
			wantAction: ActionDecompose,
		},
		{
			name:  "reconcile not-yet-commissioned tracker holds off naming its open root",
			event: issueEvent(EventReconcile),
			state: State{ReviewLenses: testLenses, Issue: trackerIssue(), Blockers: []Issue{
				{Number: 3, State: "open", Repository: "o/r", Labels: []string{LabelIdeation}},
				{Number: 8, State: "open", Repository: "o/r"},
			}},
		},
		{
			name:  "reconcile fully unblocked tracker whose commissioning edge is closed dispatches wrap-up",
			event: issueEvent(EventReconcile),
			state: State{ReviewLenses: testLenses, Issue: trackerIssue(), Blockers: []Issue{
				{Number: 3, State: "closed", Repository: "o/r", Labels: []string{LabelIdeation}},
				{Number: 8, State: "closed", Repository: "o/r"},
			}},
			wantAction: ActionWrapUp,
		},
		{
			name:  "reconcile outcome tracker closed on re-fetch holds off",
			event: issueEvent(EventReconcile),
			state: State{ReviewLenses: testLenses, Issue: func() *Issue { i := trackerIssue(); i.State = "closed"; return i }()},
		},
		{
			name:       "reconcile open ideation issue dispatches decompose",
			event:      issueEvent(EventReconcile),
			state:      State{ReviewLenses: testLenses, Issue: ideationIssue(), ForestGate: firstObservation()},
			wantAction: ActionDecompose,
		},
		{
			name:       "reconcile dispatches decompose for an ideation issue whose forest the store has not observed, whatever the watermark records",
			event:      issueEvent(EventReconcile),
			state:      State{ReviewLenses: testLenses, Issue: ideationIssue(), ForestGate: firstObservation()},
			watermark:  &Watermark{Action: "decompose", Revision: testRev},
			wantAction: ActionDecompose,
		},
		{
			name:  "reconcile ideation issue closed on re-fetch holds off",
			event: issueEvent(EventReconcile),
			state: State{ReviewLenses: testLenses, Issue: func() *Issue { i := ideationIssue(); i.State = "closed"; return i }()},
		},
		{
			name:       "an ideation label takes precedence over an outcome label",
			event:      issueEvent(EventReconcile),
			state:      State{ReviewLenses: testLenses, Issue: &Issue{Number: 7, State: "open", UpdatedAt: testTime, Repository: "o/r", Labels: []string{LabelOutcome, LabelIdeation}}, ForestGate: firstObservation()},
			wantAction: ActionDecompose,
		},
		// The event path dispatches `decompose` for an open ideation
		// root — the label, not the repository and not the title, is
		// what makes a root — but never implements or reassesses an
		// issue carrying a reserved label
		// (§forgejo/decisions/transition-table).
		{
			name:       "issue opened carrying the ideation label dispatches decompose",
			event:      issueEvent(EventIssueOpened),
			state:      State{ReviewLenses: testLenses, Issue: ideationIssue()},
			wantAction: ActionDecompose,
		},
		{
			name:       "labels changed on an issue carrying the ideation label dispatches decompose",
			event:      issueEvent(EventIssueLabelsChanged),
			state:      State{ReviewLenses: testLenses, Issue: ideationIssue()},
			wantAction: ActionDecompose,
		},
		{
			// A comment authored by the decomposer itself on a root
			// holds off on authorship (s-git/maitred#147).
			name: "feedback comment on an issue carrying the ideation label by the decomposer holds off",
			event: Event{
				Type:   EventIssueCommented,
				Repo:   "o/r",
				Kind:   KindIssue,
				Number: 7,
				Sender: "decomposer",
			},
			state: State{ReviewLenses: testLenses, Issue: ideationIssue(), DecomposerIdentity: "decomposer"},
		},
		{
			// The root's row compares the digest of its declaration's
			// inputs, so a watermark recording the old revision-keyed
			// shape holds nothing off: the gate, where it is armed, and
			// the re-fire bound pace the row
			// (§forgejo/decisions/actionable-state-digest, s-git/maitred#259).
			name:       "decompose watermarked at a revision dispatches on the event path",
			event:      issueEvent(EventIssueOpened),
			state:      State{ReviewLenses: testLenses, Issue: ideationIssue()},
			watermark:  &Watermark{Action: string(ActionDecompose), Revision: testRev},
			wantAction: ActionDecompose,
		},
		{
			name:  "decompose already dispatched at an older revision re-fires on an edit at a new revision",
			event: issueEvent(EventIssueEdited),
			state: State{ReviewLenses: testLenses, Issue: func() *Issue {
				i := ideationIssue()
				i.UpdatedAt = testTime2
				return i
			}()},
			watermark: &Watermark{
				Action:   string(ActionDecompose),
				Revision: testRev,
			},
			wantAction: ActionDecompose,
		},
		{
			name:       "a root is decomposed whatever blocks it",
			event:      issueEvent(EventIssueOpened),
			state:      State{ReviewLenses: testLenses, Issue: ideationIssue(), Blockers: []Issue{{Number: 3, State: "open", Repository: "o/r"}}},
			wantAction: ActionDecompose,
		},
		{
			name:       "an ideation label takes precedence over human-task on the event path",
			event:      issueEvent(EventIssueLabelsChanged),
			state:      State{ReviewLenses: testLenses, Issue: labelledIssue(LabelHumanTask, LabelIdeation)},
			wantAction: ActionDecompose,
		},
		{
			name:       "an ideation label takes precedence over outcome on the event path",
			event:      issueEvent(EventIssueOpened),
			state:      State{ReviewLenses: testLenses, Issue: labelledIssue(LabelOutcome, LabelIdeation)},
			wantAction: ActionDecompose,
		},
		{
			name:  "an ideation root authored by the decomposer dispatches decompose",
			event: issueEvent(EventIssueOpened),
			state: State{ReviewLenses: testLenses, Issue: func() *Issue {
				i := ideationIssue()
				i.Author = "decomposer"
				return i
			}()},
			wantAction: ActionDecompose,
		},
		{
			name:       "issue opened carrying a differently cased ideation label dispatches decompose",
			event:      issueEvent(EventIssueOpened),
			state:      State{ReviewLenses: testLenses, Issue: &Issue{Number: 7, State: "open", UpdatedAt: testTime, Repository: "o/r", Labels: []string{"Ideation"}}},
			wantAction: ActionDecompose,
		},
		{
			name:  "ideation issue closed on re-fetch holds off",
			event: issueEvent(EventIssueOpened),
			state: State{ReviewLenses: testLenses, Issue: func() *Issue {
				i := ideationIssue()
				i.State = "closed"
				return i
			}()},
		},
		{
			name:  "edited ideation issue closed on re-fetch holds off",
			event: issueEvent(EventIssueEdited),
			state: State{ReviewLenses: testLenses, Issue: func() *Issue {
				i := ideationIssue()
				i.State = "closed"
				return i
			}()},
		},
		{
			name:  "feedback comment on an issue carrying the outcome label holds off",
			event: issueEvent(EventIssueCommented),
			state: State{ReviewLenses: testLenses, Issue: trackerIssue()},
		},
		{
			name:  "issue opened carrying the outcome label holds off",
			event: issueEvent(EventIssueOpened),
			state: State{ReviewLenses: testLenses, Issue: trackerIssue()},
		},
		{
			// Reserved label names match case-insensitively: label
			// names are user-authored strings, and a miss must not
			// silently decide as implement
			// (§forgejo/reconciliation/the-state-is-the-watermark).
			name:       "reconcile open issue carrying a differently cased ideation label dispatches decompose",
			event:      issueEvent(EventReconcile),
			state:      State{ReviewLenses: testLenses, Issue: &Issue{Number: 7, State: "open", UpdatedAt: testTime, Repository: "o/r", Labels: []string{"Ideation"}}, ForestGate: firstObservation()},
			wantAction: ActionDecompose,
		},
		{
			name:       "reconcile open tracker carrying an upper-cased outcome label dispatches wrap-up",
			event:      issueEvent(EventReconcile),
			state:      State{ReviewLenses: testLenses, Issue: &Issue{Number: 7, State: "open", UpdatedAt: testTime, Repository: "o/r", Labels: []string{"OUTCOME"}}},
			wantAction: ActionWrapUp,
		},
		{
			name:  "issue opened carrying a differently cased reserved label holds off",
			event: issueEvent(EventIssueOpened),
			state: State{ReviewLenses: testLenses, Issue: &Issue{Number: 7, State: "open", UpdatedAt: testTime, Repository: "o/r", Labels: []string{"Outcome"}}},
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			d := Decide(tt.event, tt.state, tt.watermark)
			if tt.wantAction != "" {
				if d.HoldOff() {
					t.Fatalf("HoldOff() = true, want dispatch of %q (reason: %s)", tt.wantAction, d.Reason)
				}
				if d.Action != tt.wantAction {
					t.Errorf("Action = %q, want %q (reason: %s)", d.Action, tt.wantAction, d.Reason)
				}
			} else if !d.HoldOff() {
				t.Fatalf("HoldOff() = false with action %q, want hold-off (reason: %s)", d.Action, d.Reason)
			}
			if tt.wantReason != "" && !strings.Contains(d.Reason, tt.wantReason) {
				t.Errorf("reason %q names no %q", d.Reason, tt.wantReason)
			}
			if !reflect.DeepEqual(d.SyncSetEmissions, tt.wantSyncSets) {
				t.Errorf("SyncSetEmissions = %v, want %v", d.SyncSetEmissions, tt.wantSyncSets)
			}
			if d.Reason == "" {
				t.Error("Reason is empty; every decision carries a reason")
			}
		})
	}
}

// TestDecide_ReassessHoldOffNamesTheInputs checks the reason a
// `reassess` row leaves at a digest the watermark already records
// quotes the inputs themselves — including the comment that moved
// them — rather than a revision no reader can place in the forge's
// history (§forgejo/observability/the-decision-log,
// §forgejo/state/watermark, s-git/maitred#262).
func TestDecide_ReassessHoldOffNamesTheInputs(t *testing.T) {
	st := State{
		ReviewLenses: testLenses,
		Issue:        openIssue(),
		Comments:     []Comment{{Author: "alice", Body: "and add this too"}},
	}
	ev := issueEventBy(EventIssueCommented, "alice")
	d := Decide(ev, st, &Watermark{Action: "reassess", Revision: digestFor(ActionReassess, ev, st)})
	if !strings.Contains(d.Reason, "comment alice "+digestRevision("and add this too")) {
		t.Errorf("reason %q does not name the comment among the unchanged inputs", d.Reason)
	}
	if strings.Contains(d.Reason, "revision ") {
		t.Errorf("reason %q names a revision where the inputs can be quoted", d.Reason)
	}
}

// TestDecide_FixFeedbackOwnershipHoldOffNamesAuthor pins the
// acceptance that a fix-feedback transition on a PR whose author is
// not the configured implementer identity holds off with a reason
// naming both the PR's author and the identity
// (§forgejo/decisions/loop-prevention, s-git/maitred#143).
func TestDecide_FixFeedbackOwnershipHoldOffNamesAuthor(t *testing.T) {
	cases := []struct {
		name  string
		event Event
		state State
	}{
		{
			name:  "review submitted, changes requested",
			event: prEvent(EventPRReviewed, "carol"),
			state: State{ReviewLenses: testLenses, PR: openPRBy("skrewz-bot", "abc"), Reviews: []Review{review(ReviewChangesRequested, "carol", testTime)}, ImplementerIdentity: testImplementerIdentity},
		},
		{
			name:  "reconcile standing at a changes-requested review",
			event: prEvent(EventReconcile, "maitred"),
			state: State{ReviewLenses: testLenses, PR: openPRBy("skrewz-bot", "abc"), Reviews: []Review{review(ReviewChangesRequested, "carol", testTime)}, ImplementerIdentity: testImplementerIdentity},
		},
		{
			name:  "reconcile standing at a comment review",
			event: prEvent(EventReconcile, "maitred"),
			state: State{ReviewLenses: testLenses, PR: openPRBy("skrewz-bot", "abc"), Reviews: []Review{review("COMMENT", "carol", testTime)}, ImplementerIdentity: testImplementerIdentity},
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			d := Decide(tc.event, tc.state, nil)
			if !d.HoldOff() {
				t.Fatalf("HoldOff() = false with action %q, want hold-off (reason: %s)", d.Action, d.Reason)
			}
			for _, want := range []string{"skrewz-bot", testImplementerIdentity} {
				if !strings.Contains(d.Reason, want) {
					t.Errorf("reason %q does not name %q", d.Reason, want)
				}
			}
		})
	}
}

// TestDecide_ActivityBlockerHoldOffNamesBlockers pins the acceptance
// that activity on an issue with an open blocker holds off with a
// reason naming the open blockers — cross-repo included — and not the
// closed ones (§forgejo/decisions/transition-table).
func TestDecide_ActivityBlockerHoldOffNamesBlockers(t *testing.T) {
	state := State{
		ReviewLenses: testLenses,
		Issue:        openIssue(),
		Blockers: []Issue{
			{Number: 3, State: "open", Repository: "o/r"},
			{Number: 12, State: "open", Repository: "other/repo"},
			{Number: 5, State: "closed", Repository: "o/r"},
		},
	}
	for _, typ := range []EventType{EventIssueEdited, EventIssueLabelsChanged, EventIssueCommented} {
		d := Decide(issueEvent(typ), state, nil)
		if !d.HoldOff() {
			t.Fatalf("%s: dispatched %q, want hold-off", typ, d.Action)
		}
		for _, want := range []string{"o/r#3", "other/repo#12"} {
			if !strings.Contains(d.Reason, want) {
				t.Errorf("%s: reason %q does not name blocker %s", typ, d.Reason, want)
			}
		}
		if strings.Contains(d.Reason, "o/r#5") {
			t.Errorf("%s: reason %q names a closed blocker", typ, d.Reason)
		}
	}
}

// TestDecide_MergeGateHoldOffNamesBlockers pins the acceptance that an
// approved, mergeable PR whose connected issue has an open blocker
// dispatches no merge-or-wait — on the review event and on the sweep —
// with a reason naming the open blockers, cross-repo included, and not
// the closed ones (§forgejo/decisions/merge-gate).
func TestDecide_MergeGateHoldOffNamesBlockers(t *testing.T) {
	state := State{
		ReviewLenses: testLenses,
		PR:           openPR("abc"),
		Reviews:      []Review{review("APPROVED", "carol", testTime)},
		ConnectedIssues: []ConnectedIssue{connectedIssueOf(7,
			gateBlocker("o/r", 3, "open"),
			gateBlocker("other/repo", 12, "open"),
			gateBlocker("o/r", 5, "closed"),
		)},
	}
	for _, tt := range []struct {
		name  string
		event Event
	}{
		{"review event", prEvent(EventPRReviewed, "carol")},
		{"sweep", prEvent(EventReconcile, "maitred")},
	} {
		d := Decide(tt.event, state, nil)
		if d.Action == ActionMergeOrWait {
			t.Errorf("%s: dispatched merge-or-wait, want hold-off (reason %q)", tt.name, d.Reason)
		}
		if d.Dispatched {
			t.Errorf("%s: dispatched %q, want hold-off", tt.name, d.Action)
		}
		for _, want := range []string{"o/r#3", "other/repo#12"} {
			if !strings.Contains(d.Reason, want) {
				t.Errorf("%s: reason %q does not name blocker %s", tt.name, d.Reason, want)
			}
		}
		for _, not := range []string{"o/r#5"} {
			if strings.Contains(d.Reason, not) {
				t.Errorf("%s: reason %q names a closed blocker (%s)", tt.name, d.Reason, not)
			}
		}
	}
}

// TestDecide_HoldOffReasons distinguishes the hold-off families: the one
// row a digest suppresses — the landing set's — names the facts behind the
// digest, and every other hold-off names the state fact that calls for no
// action. No row any longer names a revision it has reacted to: every
// action is keyed on the digest of the inputs its declaration names, and
// the rows the digest does not suppress are paced by the re-fire bound
// (§forgejo/observability/the-decision-log, s-git/maitred#260).
func TestDecide_HoldOffReasons(t *testing.T) {
	t.Run("the digest-suppressed row names the facts behind its digest", func(t *testing.T) {
		set := syncIssueFixture(7)
		members := []SyncMember{syncMemberFixture(4, 40), closedSyncMemberFixture(5)}
		d := Decide(issueEvent(EventReconcile), State{ReviewLenses: testLenses, Issue: set, SyncMembers: members},
			&Watermark{Action: string(ActionSync), Revision: setDigest(set, members...)})
		if !d.HoldOff() {
			t.Fatalf("expected hold-off, got dispatch of %q", d.Action)
		}
		if !strings.Contains(d.Reason, "inputs unchanged at digest ") {
			t.Errorf("reason = %q, want it to name the digest's facts", d.Reason)
		}
		if !strings.Contains(d.Reason, "body ") {
			t.Errorf("reason = %q, want the set's declared facts stated, not a bare hex", d.Reason)
		}
	})
	t.Run("a state hold-off names the state, not a digest", func(t *testing.T) {
		d := Decide(issueEvent(EventReconcile), State{ReviewLenses: testLenses, Issue: trackerIssue(), Blockers: []Issue{{Number: 3, State: "open", Repository: "o/r"}}}, &Watermark{Action: "wrap-up", Revision: testRev})
		if !d.HoldOff() {
			t.Fatalf("expected hold-off, got dispatch of %q", d.Action)
		}
		if !strings.Contains(d.Reason, "blocked by 1 open issue") {
			t.Errorf("reason = %q, want it to name the open blockers", d.Reason)
		}
		if strings.Contains(d.Reason, "already dispatched") {
			t.Errorf("reason = %q, must not read as an already-dispatched hold-off", d.Reason)
		}
	})
	t.Run("an event-path hold-off for a reserved label names the label", func(t *testing.T) {
		d := Decide(issueEvent(EventIssueOpened), State{ReviewLenses: testLenses, Issue: trackerIssue()}, nil)
		if !d.HoldOff() {
			t.Fatalf("expected hold-off, got dispatch of %q", d.Action)
		}
		if !strings.Contains(d.Reason, LabelOutcome) {
			t.Errorf("reason = %q, want it to name the reserved label", d.Reason)
		}
	})
}

// TestAlreadyDispatched pins the idempotency guard as a plain comparison
// of one digest against the one the watermark records, on every path
// (§forgejo/decisions/loop-prevention, §forgejo/state/watermark). What a
// row makes of a true answer is the row's: the landing set holds off,
// every other row dispatches and leaves the pace to the re-fire bound
// (§forgejo/reconciliation/the-state-is-the-watermark).
func TestAlreadyDispatched(t *testing.T) {
	if alreadyDispatched(&Watermark{Action: "implement", Revision: testRev2}, ActionImplement, testRev) {
		t.Error("a different revision must not suppress implement")
	}
	if !alreadyDispatched(&Watermark{Action: "implement", Revision: testRev}, ActionImplement, testRev) {
		t.Error("implement at a matching revision must be suppressed")
	}
	if alreadyDispatched(&Watermark{Action: "wrap-up", Revision: testRev2}, ActionWrapUp, testRev) {
		t.Error("a different revision must not suppress wrap-up")
	}
	if !alreadyDispatched(&Watermark{Action: "wrap-up", Revision: testRev}, ActionWrapUp, testRev) {
		t.Error("the guard compares one digest on every path")
	}
	if alreadyDispatched(nil, ActionImplement, testRev) {
		t.Error("a key with no watermark recorded must never be suppressed")
	}
}

// TestCascadeActionFitsState pins the cascade dispatch's re-check of
// its emission against the re-fetched issue: the state wins over the
// graph data — implement is denied to any reserved label, wrap-up
// only survives while the issue is an outcome tracker without
// ideation (§forgejo/decisions/unblock-cascade).
func TestCascadeActionFitsState(t *testing.T) {
	tests := []struct {
		name       string
		action     Action
		issue      *Issue
		blockers   []Issue
		reviewer   string
		wantOK     bool
		wantReason string
	}{
		{
			name:   "implement fits an ordinary issue",
			action: ActionImplement,
			issue:  &Issue{Number: 2, State: "open", Repository: "o/r"},
			wantOK: true,
		},
		{
			name:       "implement is denied to a tracker that gained the outcome label",
			action:     ActionImplement,
			issue:      &Issue{Number: 2, State: "open", Repository: "o/r", Labels: []string{LabelOutcome}},
			wantReason: "implement holds off: issue.labels — issue 2 carries the outcome label; never an implement candidate",
		},
		{
			name:       "implement is denied to an ideation root",
			action:     ActionImplement,
			issue:      &Issue{Number: 2, State: "open", Repository: "o/r", Labels: []string{LabelIdeation}},
			wantReason: "implement holds off: issue.labels — issue 2 carries the ideation label; never an implement candidate",
		},
		{
			name:       "implement is denied to a newborn forest member carrying forest-seeding",
			action:     ActionImplement,
			issue:      &Issue{Number: 2, State: "open", Repository: "o/r", Labels: []string{LabelForestSeeding}},
			wantReason: "implement holds off: issue.labels — issue 2 carries forest-seeding; forest is seeding, not yet gated",
		},
		{
			name:   "wrap-up fits the tracker it was classified for",
			action: ActionWrapUp,
			issue:  &Issue{Number: 2, State: "open", Repository: "o/r", Labels: []string{LabelOutcome}},
			wantOK: true,
		},
		{
			name:       "wrap-up holds off when ideation arrived: decompose wins",
			action:     ActionWrapUp,
			issue:      &Issue{Number: 2, State: "open", Repository: "o/r", Labels: []string{LabelIdeation, LabelOutcome}},
			wantReason: "wrap-up holds off: issue.labels — issue 2 carries the ideation label; decompose wins over wrap-up",
		},
		{
			name:       "wrap-up holds off when the outcome label is gone",
			action:     ActionWrapUp,
			issue:      &Issue{Number: 2, State: "open", Repository: "o/r"},
			wantReason: "wrap-up holds off: issue.labels — issue 2 no longer carries the outcome label; nothing to wrap up",
		},
		{
			name:     "wrap-up fits the tracker whose forest stands approved",
			action:   ActionWrapUp,
			issue:    approvedTracker(&Issue{Number: 2, State: "open", Repository: "o/r", Labels: []string{LabelOutcome}}),
			blockers: closedRootBlockers(),
			reviewer: "forest-reviewer",
			wantOK:   true,
		},
		{
			// The close a newly unblocked tracker lands is the one the
			// review defers while the forest stands unread: this leg holds
			// off naming the review, the sweep staying the row that asks
			// it (s-git/maitred#301).
			name:       "wrap-up holds off behind the review a tracker carrying neither verdict owes",
			action:     ActionWrapUp,
			issue:      &Issue{Number: 2, State: "open", Repository: "o/r", Labels: []string{LabelOutcome}},
			blockers:   closedRootBlockers(),
			reviewer:   "forest-reviewer",
			wantReason: "wrap-up holds off: issue.labels — issue 2 is an open outcome tracker whose forest is owed a forest review: the forest-review row asks before the close, and the sweep is where it asks",
		},
		{
			// The close a rejection defers is deferred on curation, not
			// on the read the hold-off forbids: the leg asks the verdict's
			// presence — the cascade carries no digest gate to ask
			// whether the run has landed — and the sweep, one row later,
			// is where that run answers and the close follows
			// (§forgejo/decisions/transition-table, s-git/maitred#309).
			name:       "wrap-up holds off the tracker standing under the reviewer's rejection",
			action:     ActionWrapUp,
			issue:      &Issue{Number: 2, State: "open", Repository: "o/r", Labels: []string{LabelOutcome, LabelUnapprovedForest}},
			blockers:   closedRootBlockers(),
			reviewer:   "forest-reviewer",
			wantReason: "wrap-up holds off: issue.labels — issue 2 is an open outcome tracker standing under unapproved-forest: curation answers the reviewer's rejection, and the close follows that run; the sweep is where it asks",
		},
		{
			// The precedence the fold states beside the digest: an
			// approval beside a rejection is the stable state, so the
			// verdict leg above holds off for it and this close lands
			// (§forgejo/decisions/actionable-state-digest, s-git/maitred#302).
			name:     "wrap-up lands the tracker whose approval stands beside the rejection",
			action:   ActionWrapUp,
			issue:    approvedTracker(&Issue{Number: 2, State: "open", Repository: "o/r", Labels: []string{LabelOutcome, LabelUnapprovedForest}}),
			blockers: closedRootBlockers(),
			reviewer: "forest-reviewer",
			wantOK:   true,
		},
		{
			// A tracker gated by no root is no forest's tracker: the read
			// is owed of a forest alone, and this close lands as it did
			// before (s-git/maitred#279).
			name:     "wrap-up fits the tracker gated by no root",
			action:   ActionWrapUp,
			issue:    &Issue{Number: 2, State: "open", Repository: "o/r", Labels: []string{LabelOutcome}},
			blockers: []Issue{{Number: 4, State: "closed", Repository: "o/r"}},
			reviewer: "forest-reviewer",
			wantOK:   true,
		},
		{
			// The order modifies the root's row and nothing else:
			// the tracker an ordered root gates is owed the read
			// like any other forest carrying neither verdict label, and
			// this close waits behind it (§forgejo/decisions/forest-teardown,
			// s-git/maitred#301).
			name:       "wrap-up holds off behind the read an ordered tracker owes",
			action:     ActionWrapUp,
			issue:      &Issue{Number: 2, State: "open", Repository: "o/r", Labels: []string{LabelOutcome}},
			blockers:   []Issue{{Number: 3, State: "open", Repository: "o/r", Labels: []string{LabelIdeation, LabelTeardownForest}}},
			reviewer:   "forest-reviewer",
			wantReason: "wrap-up holds off: issue.labels — issue 2 is an open outcome tracker whose forest is owed a forest review: the forest-review row asks before the close, and the sweep is where it asks",
		},
		{
			// With no reviewer declared the review row is inert, so the
			// close this leg lands is no starved (§forgejo/config/
			// forest-reviewer-identity, s-git/maitred#301).
			name:     "wrap-up lands a tracker no deployment can review",
			action:   ActionWrapUp,
			issue:    &Issue{Number: 2, State: "open", Repository: "o/r", Labels: []string{LabelOutcome}},
			blockers: closedRootBlockers(),
			wantOK:   true,
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			d, ok := cascadeActionFitsState(tt.action, State{Issue: tt.issue, Blockers: tt.blockers, ForestReviewerIdentity: tt.reviewer})
			if ok != tt.wantOK {
				t.Fatalf("fitsState = %v (reason %q), want %v", ok, d.Reason, tt.wantOK)
			}
			if !tt.wantOK && d.Reason != tt.wantReason {
				t.Errorf("reason = %q, want %q", d.Reason, tt.wantReason)
			}
		})
	}
}

// TestEvent_KeyOf checks the watermark key derived from an event
// (§forgejo/state/storage).
func TestEvent_KeyOf(t *testing.T) {
	tests := []struct {
		event Event
		want  Key
	}{
		{issueEvent(EventIssueOpened), Key{Repo: "o/r", Kind: KindIssue, Number: 7}},
		{prEvent(EventPRSynced, "alice"), Key{Repo: "o/r", Kind: KindPR, Number: 9}},
	}
	for _, tt := range tests {
		if got := tt.event.KeyOf(); got != tt.want {
			t.Errorf("KeyOf() = %v, want %v", got, tt.want)
		}
	}
}

func notMergeablePR(sha string) *PullRequest {
	pr := openPR(sha)
	pr.Mergeable = false
	return pr
}

// labelledPR is an open mergeable PR carrying the given labels
// (§forgejo/decisions/label-triggered-review).
func labelledPR(sha string, labels ...string) *PullRequest {
	pr := openPR(sha)
	pr.Labels = labels
	return pr
}

// optedIntoMerge opts the state's PR into merging through the issue
// seat — the only seat the merge rows read: the delivered issue o/r#4
// carries the agentic-auto-merge label and the PR body names it as
// the one it delivers, the relation the opt-in is read from
// (§forgejo/decisions/merge-gate, s-git/maitred#228). A state already
// connected to o/r#4 has that issue labelled rather than a second one
// added.
func optedIntoMerge(s State) State {
	s.PR = closesIssues(s.PR, "o/r#4")
	for i := range s.ConnectedIssues {
		c := &s.ConnectedIssues[i]
		if c.Issue.Repository == "o/r" && c.Issue.Number == 4 {
			c.Issue.Labels = append(c.Issue.Labels, LabelAgenticAutoMerge)
			return s
		}
	}
	s.ConnectedIssues = append(s.ConnectedIssues, connectedIssueLabelled("o/r", 4, LabelAgenticAutoMerge))
	return s
}

// labelledPRNotMergeable is an open PR carrying the given labels with
// merge conflicts (§forgejo/decisions/label-triggered-review).
func labelledPRNotMergeable(sha string, labels ...string) *PullRequest {
	pr := notMergeablePR(sha)
	pr.Labels = labels
	return pr
}

func closedPR(sha string) *PullRequest {
	pr := openPR(sha)
	pr.State = "closed"
	return pr
}

func mergedPR(sha string) *PullRequest {
	pr := openPR(sha)
	pr.State = "closed"
	pr.Merged = true
	return pr
}

// cascadeFixture is a small blocker graph: the closed issue 1 blocks the
// open issue 2 (whose only blocker is issue 1) and the open issue 4
// (which is also blocked by the still-open issue 3).
func cascadeFixture() *IssueNode {
	root := IssueNode{
		Issue: Issue{Number: 1, State: "closed", Repository: "o/r"},
		Blocks: []IssueNode{
			{
				Issue: Issue{Number: 2, State: "open", Repository: "o/r"},
				Blockers: []IssueNode{
					{Issue: Issue{Number: 1, State: "closed", Repository: "o/r"}},
				},
			},
			{
				Issue: Issue{Number: 4, State: "open", Repository: "o/r"},
				Blockers: []IssueNode{
					{Issue: Issue{Number: 1, State: "closed", Repository: "o/r"}},
					{Issue: Issue{Number: 3, State: "open", Repository: "o/r"}},
				},
			},
		},
	}
	return &root
}

// TestUnblockCascade covers the cascade's graph walking: cross-repo
// blockers, transitivity, and termination without double-dispatching
// (§forgejo/decisions/unblock-cascade).
func TestUnblockCascade(t *testing.T) {
	node := func(repo string, number int, state string) IssueNode {
		return IssueNode{Issue: Issue{Number: number, State: state, Repository: repo}}
	}

	tests := []struct {
		name      string
		root      *IssueNode
		want      []CascadeDispatch
		wantHolds []CascadeHoldOff
	}{
		{
			name: "nil root yields no cascade",
		},
		{
			name: "closed issue with no blocks yields no cascade",
			root: &IssueNode{Issue: Issue{Number: 1, State: "closed", Repository: "o/r"}},
		},
		{
			name: "a closed issue with all blockers closed is unblocked",
			root: &IssueNode{
				Issue: Issue{Number: 1, State: "closed", Repository: "o/r"},
				Blocks: []IssueNode{
					{
						Issue:    Issue{Number: 2, State: "open", Repository: "o/r"},
						Blockers: []IssueNode{node("o/r", 1, "closed")},
					},
				},
			},
			want: []CascadeDispatch{{Key: Key{Repo: "o/r", Kind: KindIssue, Number: 2}, Action: ActionImplement}},
		},
		{
			// A tracker whose last blocker just closed is a tracker whose
			// work is finished: the cascade emits wrap-up, never implement
			// (§forgejo/decisions/unblock-cascade).
			name: "a newly unblocked outcome tracker emits wrap-up",
			root: &IssueNode{
				Issue: Issue{Number: 1, State: "closed", Repository: "o/r"},
				Blocks: []IssueNode{
					{
						Issue:    Issue{Number: 2, State: "open", Repository: "o/r", Labels: []string{LabelOutcome}},
						Blockers: []IssueNode{node("o/r", 1, "closed")},
					},
				},
			},
			want: []CascadeDispatch{{Key: Key{Repo: "o/r", Kind: KindIssue, Number: 2}, Action: ActionWrapUp}},
		},
		{
			// decompose wins over wrap-up: an issue carrying both labels
			// takes the implement emission, which the reserved-label
			// insurance then holds off naming ideation
			// (§forgejo/decisions/unblock-cascade).
			name: "ideation outranks outcome in the cascade classification",
			root: &IssueNode{
				Issue: Issue{Number: 1, State: "closed", Repository: "o/r"},
				Blocks: []IssueNode{
					{
						Issue:    Issue{Number: 2, State: "open", Repository: "o/r", Labels: []string{LabelIdeation, LabelOutcome}},
						Blockers: []IssueNode{node("o/r", 1, "closed")},
					},
				},
			},
			want: []CascadeDispatch{{Key: Key{Repo: "o/r", Kind: KindIssue, Number: 2}, Action: ActionImplement}},
		},
		{
			// The still-blocked tracker is not silent: the hold-off names
			// which blockers remain open (§forgejo/decisions/unblock-cascade).
			name: "a still-blocked outcome tracker records a cascade hold-off naming its blockers",
			root: &IssueNode{
				Issue: Issue{Number: 1, State: "closed", Repository: "o/r"},
				Blocks: []IssueNode{
					{
						Issue: Issue{Number: 2, State: "open", Repository: "o/r", Labels: []string{LabelOutcome}},
						Blockers: []IssueNode{
							node("o/r", 1, "closed"),
							node("other/repo", 3, "open"),
						},
					},
				},
			},
			wantHolds: []CascadeHoldOff{{
				Key:    Key{Repo: "o/r", Kind: KindIssue, Number: 2},
				Issue:  &Issue{Number: 2, State: "open", Repository: "o/r", Labels: []string{LabelOutcome}},
				Reason: "issue 2 is an open outcome tracker still blocked by other/repo#3; wrap-up held off",
			}},
		},
		{
			// #101 widened the commissioned forest to a tracker gated by a
			// closed root one hop away: the sweep curates it, so the hold-off
			// must not promise a wrap-up the state does not call for
			// (§forgejo/reconciliation/the-state-is-the-watermark).
			name: "a tracker in a commissioned forest names the curation, not wrap-up",
			root: &IssueNode{
				Issue: Issue{Number: 1, State: "closed", Repository: "o/r", Labels: []string{LabelIdeation}},
				Blocks: []IssueNode{
					{
						Issue: Issue{Number: 2, State: "open", Repository: "o/r", Labels: []string{LabelOutcome}},
						Blockers: []IssueNode{
							{Issue: Issue{Number: 1, State: "closed", Repository: "o/r", Labels: []string{LabelIdeation}}},
							node("other/repo", 3, "open"),
						},
					},
				},
			},
			wantHolds: []CascadeHoldOff{{
				Key:    Key{Repo: "o/r", Kind: KindIssue, Number: 2},
				Issue:  &Issue{Number: 2, State: "open", Repository: "o/r", Labels: []string{LabelOutcome}},
				Reason: "issue 2 is an open outcome tracker commissioned by ideation 1 and still blocked by other/repo#3; the sweep curates the forest",
			}},
		},
		{
			// A blocker the engine cannot read as closed holds the tracker as
			// surely as an open one does: it is named, not dropped
			// (§forgejo/decisions/unblock-cascade).
			name: "a blocker in an unrecognised state still holds the tracker and is named",
			root: &IssueNode{
				Issue: Issue{Number: 1, State: "closed", Repository: "o/r"},
				Blocks: []IssueNode{
					{
						Issue: Issue{Number: 2, State: "open", Repository: "o/r", Labels: []string{LabelOutcome}},
						Blockers: []IssueNode{
							node("o/r", 1, "closed"),
							node("o/r", 3, "blocked"),
						},
					},
				},
			},
			wantHolds: []CascadeHoldOff{{
				Key:    Key{Repo: "o/r", Kind: KindIssue, Number: 2},
				Issue:  &Issue{Number: 2, State: "open", Repository: "o/r", Labels: []string{LabelOutcome}},
				Reason: "issue 2 is an open outcome tracker still blocked by o/r#3; wrap-up held off",
			}},
		},
		{
			// Closing the tracker roots its own cascade: its members are
			// closed, the walk cycles back to the visited root, and nothing
			// is emitted — termination is tested, not assumed
			// (§forgejo/decisions/unblock-cascade).
			name: "a closed tracker cascades to nothing",
			root: &IssueNode{
				Issue: Issue{Number: 1, State: "closed", Repository: "o/r", Labels: []string{LabelOutcome}},
				Blocks: []IssueNode{
					{
						Issue:  Issue{Number: 2, State: "closed", Repository: "o/r"},
						Blocks: []IssueNode{node("o/r", 1, "closed")},
					},
				},
			},
		},
		{
			name: "cross-repo blockers are followed",
			root: &IssueNode{
				Issue: Issue{Number: 1, State: "closed", Repository: "o/r"},
				Blocks: []IssueNode{
					{
						Issue:    Issue{Number: 2, State: "open", Repository: "other/repo"},
						Blockers: []IssueNode{node("o/r", 1, "closed")},
					},
				},
			},
			want: []CascadeDispatch{{Key: Key{Repo: "other/repo", Kind: KindIssue, Number: 2}, Action: ActionImplement}},
		},
		{
			name: "the cascade is transitive through closed issues",
			root: &IssueNode{
				Issue: Issue{Number: 1, State: "closed", Repository: "o/r"},
				Blocks: []IssueNode{
					{
						Issue: Issue{Number: 2, State: "closed", Repository: "o/r"},
						Blocks: []IssueNode{
							{
								Issue:    Issue{Number: 3, State: "open", Repository: "o/r"},
								Blockers: []IssueNode{node("o/r", 2, "closed")},
							},
						},
					},
				},
			},
			want: []CascadeDispatch{{Key: Key{Repo: "o/r", Kind: KindIssue, Number: 3}, Action: ActionImplement}},
		},
		{
			// A member's outbound edges point at the sync issue it
			// belongs to: the walk emits it as a sync candidate,
			// whatever its readiness — the set's own evaluation
			// decides (§forgejo/decisions/sync-set).
			name: "a closed issue blocking a sync issue emits the sync-set candidate, not implement",
			root: &IssueNode{
				Issue: Issue{Number: 1, State: "closed", Repository: "o/r"},
				Blocks: []IssueNode{
					{
						Issue:    Issue{Number: 11, State: "open", Repository: "o/r", Labels: []string{LabelSync}},
						Blockers: []IssueNode{node("o/r", 1, "closed")},
					},
				},
			},
			want: []CascadeDispatch{{Key: Key{Repo: "o/r", Kind: KindIssue, Number: 11}, Action: ActionSync}},
		},
		{
			// A set stalled on a member awaiting a human is not ready
			// whatever its deliveries: the graph says so without a set
			// read, and a candidate that can only hold off costs the
			// whole set fetch for nothing
			// (§forgejo/decisions/sync-set).
			name: "a sync issue with an open member lacking the member label emits no candidate",
			root: &IssueNode{
				Issue: Issue{Number: 1, State: "closed", Repository: "o/r"},
				Blocks: []IssueNode{
					{
						Issue:    Issue{Number: 11, State: "open", Repository: "o/r", Labels: []string{LabelSync}},
						Blockers: []IssueNode{node("o/r", 1, "closed"), node("o/r", 3, "open")},
					},
				},
			},
		},
		{
			name: "a sync issue whose open members are all opted in emits the candidate",
			root: &IssueNode{
				Issue: Issue{Number: 1, State: "closed", Repository: "o/r"},
				Blocks: []IssueNode{
					{
						Issue:    Issue{Number: 11, State: "open", Repository: "o/r", Labels: []string{LabelSync}},
						Blockers: []IssueNode{node("o/r", 1, "closed"), {Issue: Issue{Number: 3, State: "open", Repository: "o/r", Labels: []string{LabelAgenticSyncMerge}}}},
					},
				},
			},
			want: []CascadeDispatch{{Key: Key{Repo: "o/r", Kind: KindIssue, Number: 11}, Action: ActionSync}},
		},
		{
			name: "an issue with an open blocker is not unblocked",
			root: &IssueNode{
				Issue: Issue{Number: 1, State: "closed", Repository: "o/r"},
				Blocks: []IssueNode{
					{
						Issue: Issue{Number: 2, State: "open", Repository: "o/r"},
						Blockers: []IssueNode{
							node("o/r", 1, "closed"),
							node("o/r", 3, "open"),
						},
					},
				},
			},
		},
		{
			name: "a diamond unblocks the shared issue exactly once",
			root: &IssueNode{
				Issue: Issue{Number: 1, State: "closed", Repository: "o/r"},
				Blocks: []IssueNode{
					{
						Issue: Issue{Number: 2, State: "closed", Repository: "o/r"},
						Blocks: []IssueNode{
							{
								Issue: Issue{Number: 4, State: "open", Repository: "o/r"},
								Blockers: []IssueNode{
									node("o/r", 2, "closed"),
									node("o/r", 3, "closed"),
								},
							},
						},
					},
					{
						Issue: Issue{Number: 3, State: "closed", Repository: "o/r"},
						Blocks: []IssueNode{
							{
								Issue: Issue{Number: 4, State: "open", Repository: "o/r"},
								Blockers: []IssueNode{
									node("o/r", 2, "closed"),
									node("o/r", 3, "closed"),
								},
							},
						},
					},
				},
			},
			want: []CascadeDispatch{{Key: Key{Repo: "o/r", Kind: KindIssue, Number: 4}, Action: ActionImplement}},
		},
		{
			// The walk is label-blind: labels are consulted only at
			// emission, and a human-task emission — classified implement —
			// is held off by the reserved-label insurance at dispatch
			// (§forgejo/decisions/unblock-cascade).
			name: "a reserved label does not blind the walk",
			root: &IssueNode{
				Issue: Issue{Number: 1, State: "closed", Repository: "o/r"},
				Blocks: []IssueNode{
					{
						Issue:    Issue{Number: 2, State: "open", Repository: "o/r", Labels: []string{LabelHumanTask}},
						Blockers: []IssueNode{node("o/r", 1, "closed")},
					},
				},
			},
			want: []CascadeDispatch{{Key: Key{Repo: "o/r", Kind: KindIssue, Number: 2}, Action: ActionImplement}},
		},
		{
			name: "a cycle terminates",
			root: &IssueNode{
				Issue: Issue{Number: 1, State: "closed", Repository: "o/r"},
				Blocks: []IssueNode{
					{
						Issue: Issue{Number: 2, State: "closed", Repository: "o/r"},
						Blocks: []IssueNode{
							node("o/r", 1, "closed"),
						},
					},
				},
			},
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got, gotHolds := unblockCascade(tt.root)
			if !reflect.DeepEqual(got, tt.want) {
				t.Errorf("unblockCascade() = %v, want %v", got, tt.want)
			}
			if !reflect.DeepEqual(gotHolds, tt.wantHolds) {
				t.Errorf("unblockCascade() hold-offs = %v, want %v", gotHolds, tt.wantHolds)
			}
		})
	}
}

// TestDecide_ReservedLabelHoldOffsNameTheLabel pins that the label
// insurance hold-offs name the reserved label that denied the action
// (§forgejo/decisions/transition-table).
func TestDecide_ReservedLabelHoldOffsNameTheLabel(t *testing.T) {
	tests := []struct {
		name       string
		event      Event
		state      State
		wantReason string
	}{
		{
			name:       "opened: implement denied by the label",
			event:      issueEvent(EventIssueOpened),
			state:      State{ReviewLenses: testLenses, Issue: labelledIssue(LabelHumanTask)},
			wantReason: "never an implement candidate",
		},
		{
			// An `outcome` issue is a forest's carrier, so a comment on it
			// asks that forest's row — the label insurance below it is what
			// the other reserved labels still answer (s-git/maitred#280).
			name:       "activity: reassess denied by the label",
			event:      issueEvent(EventIssueCommented),
			state:      State{ReviewLenses: testLenses, Issue: labelledIssue(LabelSync)},
			wantReason: "never a reassess candidate",
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			d := Decide(tt.event, tt.state, nil)
			if !d.HoldOff() {
				t.Fatalf("decision = %+v, want a hold-off", d)
			}
			label := tt.state.Issue.Labels[0]
			if !strings.Contains(d.Reason, label) || !strings.Contains(d.Reason, tt.wantReason) {
				t.Errorf("hold-off reason = %q, want it to name %q and %q", d.Reason, label, tt.wantReason)
			}
		})
	}
}

// TestDecide_ForestSeedingHoldOff pins the seeding-window hold-off: an
// issue carrying the transient forest-seeding label holds off on every
// path — opened, activity, and the sweep — with a reason naming the
// seeding window rather than a never- claim, and the kind and claim
// labels are still named first when carried alongside
// (§forgejo/decisions/transition-table, s-git/maitred#125).
func TestDecide_ForestSeedingHoldOff(t *testing.T) {
	tests := []struct {
		name       string
		event      Event
		state      State
		wantReason string
	}{
		{
			name:       "opened: implement denied while seeding",
			event:      issueEvent(EventIssueOpened),
			state:      State{ReviewLenses: testLenses, Issue: labelledIssue(LabelForestSeeding)},
			wantReason: "implement holds off: issue.labels — issue 7 carries forest-seeding; forest is seeding, not yet gated",
		},
		{
			name:       "activity: reassess denied while seeding",
			event:      issueEvent(EventIssueLabelsChanged),
			state:      State{ReviewLenses: testLenses, Issue: labelledIssue(LabelForestSeeding)},
			wantReason: "reassess holds off: issue.labels — issue 7 carries forest-seeding; forest is seeding, not yet gated",
		},
		{
			name:       "sweep: the reconcile fall-through holds off too",
			event:      issueEvent(EventReconcile),
			state:      State{ReviewLenses: testLenses, Issue: labelledIssue(LabelForestSeeding)},
			wantReason: "implement holds off: issue.labels — issue 7 carries forest-seeding; forest is seeding, not yet gated",
		},
		{
			// The seeding label matches case-insensitively, as every
			// reserved name does.
			name:       "a label created as Forest-Seeding holds off too",
			event:      issueEvent(EventIssueOpened),
			state:      State{ReviewLenses: testLenses, Issue: labelledIssue("Forest-Seeding")},
			wantReason: "implement holds off: issue.labels — issue 7 carries forest-seeding; forest is seeding, not yet gated",
		},
		{
			// A transient hold-off does not outrank what an issue *is*:
			// the kind or claim label is named first. The row is the
			// opened one because a comment on a tracker is the forest's
			// carrier row — the row the sweep already asks of it, seeding
			// window or no (§forgejo/decisions/transition-table,
			// s-git/maitred#280).
			name:       "outcome carried alongside forest-seeding is named first",
			event:      issueEvent(EventIssueOpened),
			state:      State{ReviewLenses: testLenses, Issue: labelledIssue(LabelForestSeeding, LabelOutcome)},
			wantReason: "implement holds off: issue.labels — issue 7 carries the outcome label; never an implement candidate",
		},
		{
			name:       "human-task carried alongside forest-seeding is named first",
			event:      issueEvent(EventIssueOpened),
			state:      State{ReviewLenses: testLenses, Issue: labelledIssue(LabelForestSeeding, LabelHumanTask)},
			wantReason: "implement holds off: issue.labels — issue 7 carries the human-task label; never an implement candidate",
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			d := Decide(tt.event, tt.state, nil)
			if !d.HoldOff() {
				t.Fatalf("decision = %+v, want a hold-off", d)
			}
			if d.Reason != tt.wantReason {
				t.Errorf("hold-off reason = %q, want %q", d.Reason, tt.wantReason)
			}
		})
	}
}

// TestDecide_DecomposerAuthoredMemberIsAnOrdinaryWorkItem pins the
// retired authorship guard: on the event path and on the sweep, an
// open, unblocked member the decomposer authored — seed-less, no
// connected PR — dispatches implement; the sweep is the cascade's
// backstop (s-git/maitred#135, §forgejo/decisions/transition-table).
func TestDecide_DecomposerAuthoredMemberIsAnOrdinaryWorkItem(t *testing.T) {
	tests := []struct {
		name  string
		event Event
	}{
		{name: "issue opened", event: issueEvent(EventIssueOpened)},
		{name: "reconcile — the sweep's synthetic current-state event", event: issueEvent(EventReconcile)},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			d := Decide(tt.event, State{ReviewLenses: testLenses, Issue: authoredIssue("decomposer")}, nil)
			if !d.Dispatched || d.Action != ActionImplement {
				t.Errorf("decision = %+v, want a dispatch of %v", d, ActionImplement)
			}
		})
	}
}

// TestReadiedBy_CascadeUnblocksDecomposerAuthoredMember pins that seeding,
// not authorship, gates a member: the ideation ticket closing unblocks the
// member the decomposer authored exactly as before
// (§forgejo/decisions/transition-table, §forgejo/decisions/unblock-cascade).
func TestReadiedBy_CascadeUnblocksDecomposerAuthoredMember(t *testing.T) {
	root := &IssueNode{
		Issue: Issue{Number: 3, State: "closed", Repository: "o/r"},
		Blocks: []IssueNode{
			{
				Issue:    Issue{Number: 7, State: "open", Repository: "o/r", Author: "decomposer"},
				Blockers: []IssueNode{{Issue: Issue{Number: 3, State: "closed", Repository: "o/r"}}},
			},
		},
	}
	emissions, _ := readiedBy(issueEvent(EventIssueClosed), State{CascadeRoot: root})
	want := []CascadeDispatch{{Key: Key{Repo: "o/r", Kind: KindIssue, Number: 7}, Action: ActionImplement}}
	if !reflect.DeepEqual(emissions, want) {
		t.Errorf("emissions = %v, want %v (the cascade is not narrowed by authorship)", emissions, want)
	}
}

// TestDecide_IdeationRowsReasons pins the reasons of the ideation event
// rows: an opened, edited, re-labelled root — and a root a non-decomposer
// commented on — dispatches decompose naming the root
// (§forgejo/decisions/transition-table, s-git/maitred#147).
func TestDecide_IdeationRowsReasons(t *testing.T) {
	for _, typ := range []EventType{EventIssueOpened, EventIssueEdited, EventIssueLabelsChanged, EventIssueCommented} {
		d := Decide(issueEvent(typ), State{ReviewLenses: testLenses, Issue: ideationIssue()}, nil)
		if d.HoldOff() || d.Action != ActionDecompose {
			t.Fatalf("%s: decision = %+v, want a dispatch of %q", typ, d, ActionDecompose)
		}
		if !strings.Contains(d.Reason, LabelIdeation) {
			t.Errorf("%s: reason = %q, want it to name the ideation label", typ, d.Reason)
		}
	}
}

// TestDecide_IdeationCommentAuthorGuard pins the author-scoped comment
// row at an open ideation root: a comment authored by anyone other than
// the configured decomposer identity dispatches decompose under the
// ordinary revision-keyed watermark guard, while the decomposer's own
// comment holds off naming the authorship — the guard that keeps the
// decomposer's clarifying question from re-triggering itself. An unset
// identity leaves the guard inert, the same idiom as the fix-feedback
// ownership gate (§forgejo/decisions/loop-prevention,
// §forgejo/config/decomposer-identity, s-git/maitred#147).
func TestDecide_IdeationCommentAuthorGuard(t *testing.T) {
	root := ideationIssue()
	st := State{ReviewLenses: testLenses, Issue: root, DecomposerIdentity: "decomposer"}
	byDecomposer := func(issue *Issue) Event {
		return Event{Type: EventIssueCommented, Repo: "o/r", Kind: KindIssue, Number: issue.Number, Sender: "decomposer"}
	}

	t.Run("a comment by any other author dispatches decompose", func(t *testing.T) {
		d := Decide(issueEvent(EventIssueCommented), st, nil)
		if d.HoldOff() || d.Action != ActionDecompose {
			t.Fatalf("decision = %+v, want a dispatch of %q", d, ActionDecompose)
		}
		// The author guard is this row's whole loop prevention, so the
		// dispatch reason names the comment's author: a stream of
		// decompose dispatches authored by the account the operator
		// meant to declare — but did not, so the guard fails open — is
		// legible in the decision log
		// (§forgejo/config/decomposer-identity).
		if !strings.Contains(d.Reason, "alice") {
			t.Errorf("reason = %q, want it to name the comment's author", d.Reason)
		}
	})

	t.Run("the decomposer's own comment holds off naming the authorship", func(t *testing.T) {
		d := Decide(byDecomposer(root), st, nil)
		if !d.HoldOff() {
			t.Fatalf("dispatched %q, want a hold-off", d.Action)
		}
		if !strings.Contains(d.Reason, "decomposer") {
			t.Errorf("reason = %q, want it to name the decomposer identity as the comment's author", d.Reason)
		}
	})

	t.Run("a comment the digest already records re-fires paced by the bound", func(t *testing.T) {
		// The root's row asks the same question on both paths and is
		// paced by the declared digest, not by the issue's timestamp: a
		// digest the watermark records dispatches, and the re-fire bound
		// spaces it (§forgejo/reconciliation/the-state-is-the-watermark,
		// s-git/maitred#259).
		w := &Watermark{Action: string(ActionDecompose), Revision: digestFor(ActionDecompose, issueEvent(EventIssueCommented), st)}
		d := Decide(issueEvent(EventIssueCommented), st, w)
		if d.HoldOff() || d.Action != ActionDecompose {
			t.Fatalf("decision = %+v, want the state-governed re-fire", d)
		}
		if !d.StateGoverned {
			t.Errorf("decision = %+v, want the re-fire marked state-governed", d)
		}
		if !strings.Contains(d.Reason, "the re-fire bound") {
			t.Errorf("reason = %q, want it to name the bound that paces the re-fire", d.Reason)
		}
	})

	t.Run("an unset identity leaves the guard inert", func(t *testing.T) {
		d := Decide(byDecomposer(root), State{ReviewLenses: testLenses, Issue: root}, nil)
		if d.HoldOff() || d.Action != ActionDecompose {
			t.Fatalf("decision = %+v, want a dispatch of %q with no identity configured", d, ActionDecompose)
		}
	})

	t.Run("a comment by the decomposer on a root under teardown also holds off", func(t *testing.T) {
		d := Decide(byDecomposer(teardownRoot()), State{ReviewLenses: testLenses, Issue: teardownRoot(), DecomposerIdentity: "decomposer"}, nil)
		if !d.HoldOff() {
			t.Fatalf("dispatched %q, want the authorship hold-off even under a teardown order", d.Action)
		}
	})
}

// TestAdmissibleInRoles pins the action-to-role table: the work-item
// actions are admitted by the maitred-enabled role, the outcomes
// actions by the maitred-outcomes-repo role, and an unknown action is
// inadmissible anywhere (§forgejo/webhook/repository-roles).
func TestAdmissibleInRoles(t *testing.T) {
	workItem := roles{workItems: true}
	outcomes := roles{outcomes: true}
	both := roles{workItems: true, outcomes: true}
	tests := []struct {
		action Action
		r      roles
		want   bool
	}{
		{ActionImplement, workItem, true},
		{ActionReassess, workItem, true},
		{ActionReview, workItem, true},
		{ActionRebase, workItem, true},
		{ActionFixFeedback, workItem, true},
		{ActionMergeOrWait, workItem, true},
		{ActionImplement, outcomes, false},
		{ActionReassess, outcomes, false},
		{ActionReview, outcomes, false},
		// The outcomes actions: decompose fires on the event path and
		// on the sweep, wrap-up on the sweep (#83, #84, #85).
		{Action("decompose"), outcomes, true},
		{Action("wrap-up"), outcomes, true},
		{Action("decompose"), workItem, false},
		{Action("wrap-up"), workItem, false},
		// The forest's own two rows, named by constant so a later edit
		// that moves either into the work-item set fails here
		// (§forgejo/webhook/repository-roles).
		{ActionForestReview, outcomes, true},
		{ActionForestReview, workItem, false},
		{ActionTeardownForest, outcomes, true},
		{ActionTeardownForest, workItem, false},
		{ActionImplement, both, true},
		{Action("wrap-up"), both, true},
		{ActionSync, outcomes, true},
		{ActionSync, workItem, false},
		{Action("frobnicate"), both, false},
		{Action("frobnicate"), roles{}, false},
		{ActionImplement, roles{}, false},
	}
	for _, tt := range tests {
		if got := admissibleInRoles(tt.action, tt.r); got != tt.want {
			t.Errorf("admissibleInRoles(%q, %+v) = %v, want %v", tt.action, tt.r, got, tt.want)
		}
	}
}

// TestHoldOffActionInadmissibleNamesTheRole pins the hold-off wording:
// a known action names the topic of the role that would admit it; an
// action no role admits states exactly that rather than pointing at a
// role admissibleInRoles has just denied — the fail-closed case
// (§forgejo/webhook/repository-roles).
func TestHoldOffActionInadmissibleNamesTheRole(t *testing.T) {
	tests := []struct {
		action Action
		want   string
	}{
		{ActionImplement, "action implement is inadmissible for repo o/r: requires the maitred-enabled role"},
		{ActionReview, "action review is inadmissible for repo o/r: requires the maitred-enabled role"},
		{Action("wrap-up"), "action wrap-up is inadmissible for repo o/r: requires the maitred-outcomes-repo role"},
		{ActionSync, "action sync is inadmissible for repo o/r: requires the maitred-outcomes-repo role"},
		{Action("frobnicate"), "action frobnicate is admitted by no maitred role"},
	}
	for _, tt := range tests {
		if got := holdOffActionInadmissible(tt.action, "o/r").Reason; got != tt.want {
			t.Errorf("holdOffActionInadmissible(%q) reason = %q, want %q", tt.action, got, tt.want)
		}
	}
}

// teardownRoot returns an open ideation root carrying the reserved
// teardown-forest label: the human has ordered the forest it commissioned
// to be deleted (§forgejo/decisions/forest-teardown).
// standingForest is the downstream edge that makes a root's forest
// stand: the emptiness test the teardown rows read
// (§forgejo/decisions/forest-teardown).
func standingForest() []Issue {
	return []Issue{{Number: 9, State: "open", Repository: "o/r"}}
}

func teardownRoot() *Issue {
	root := ideationIssue()
	root.Labels = append(root.Labels, LabelTeardownForest)
	return root
}

// TestDecide_ForestTeardownRows pins the teardown rows: the label on an
// open root dispatches teardown-forest where the root row would dispatch
// decompose, it decides nothing without `ideation`, and it never fires on
// a closed root (§forgejo/decisions/forest-teardown).
func TestDecide_ForestTeardownRows(t *testing.T) {
	for _, typ := range []EventType{EventIssueOpened, EventIssueEdited, EventIssueLabelsChanged} {
		e := issueEvent(typ)
		d := Decide(e, State{ReviewLenses: testLenses, Issue: teardownRoot(), Blocked: standingForest()}, nil)
		if d.Action != ActionTeardownForest {
			t.Errorf("%s on a root carrying the label: action = %q, want %q (%s)",
				typ, d.Action, ActionTeardownForest, d.Reason)
		}
	}

	// The author-guarded comment row falls through to the root rows
	// like an edit, so a human comment on a root under a teardown
	// order takes the teardown row rather than holding off: the order
	// is the label, not the event, and the row wins over the root's
	// decompose row exactly as it does for an edit
	// (§forgejo/decisions/forest-teardown, s-git/maitred#147).
	t.Run("a human comment on a root under teardown takes the teardown row, as an edit does", func(t *testing.T) {
		d := Decide(issueEvent(EventIssueCommented), State{ReviewLenses: testLenses, Issue: teardownRoot(), Blocked: standingForest(), DecomposerIdentity: "decomposer"}, nil)
		if d.Action != ActionTeardownForest {
			t.Errorf("action = %q, want %q (%s)", d.Action, ActionTeardownForest, d.Reason)
		}
	})

	for _, tc := range []struct {
		name  string
		event Event
		issue *Issue
	}{
		{
			// Closing commissions the forest; no label un-happens it
			// (§forgejo/decisions/commissioning).
			name:  "a closed root carrying the label holds off",
			event: issueEvent(EventIssueLabelsChanged),
			issue: func() *Issue {
				root := teardownRoot()
				root.State = "closed"
				return root
			}(),
		},
		{
			// A modifier, not a kind label: it retires no work item.
			name:  "the label without ideation holds off",
			event: issueEvent(EventIssueLabelsChanged),
			issue: labelledIssue(LabelTeardownForest),
		},
		{
			// Kind labels are named first: what an issue is outweighs
			// what a label modifies (§forgejo/decisions/actions).
			name:  "the label beside a kind label names the kind label",
			event: issueEvent(EventIssueLabelsChanged),
			issue: labelledIssue(LabelHumanTask, LabelTeardownForest),
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			d := Decide(tc.event, State{ReviewLenses: testLenses, Issue: tc.issue}, nil)
			if d.Action != "" {
				t.Errorf("action = %q, want the hold-off (%s)", d.Action, d.Reason)
			}
			if tc.name == "the label beside a kind label names the kind label" &&
				!strings.Contains(d.Reason, LabelHumanTask) {
				t.Errorf("reason = %q, want the kind label named first", d.Reason)
			}
		})
	}
}

// setDigest is the digest a landing set is suppressed by: the fold of
// the sync declaration's own inputs, so the test states the set and the
// declaration derives the value (s-git/maitred#260).
func setDigest(set *Issue, members ...SyncMember) string {
	return digestFor(ActionSync, Event{}, State{Issue: set, SyncMembers: members, ReviewLenses: testLenses})
}

// TestSyncSetRevision pins the landing set's digest: it depends on what
// the sync predicate reads about every member — state, member label, PR
// open and mergeable, approval at head — and on the grouping issue's
// body as the content a landing decision must honour, never on the
// moment any of them was touched, and never on the order the members are
// enumerated in, so the sweep does not re-fire at an unchanged set state,
// any member's readiness moving re-fires, and an edit that cannot move
// readiness does not (§forgejo/decisions/sync-set,
// §forgejo/state/watermark, s-git/maitred#260).
func TestSyncSetRevision(t *testing.T) {
	setIssue := syncIssueFixture(7)
	members := []SyncMember{syncMemberFixture(4, 40), closedSyncMemberFixture(5)}
	reversed := []SyncMember{closedSyncMemberFixture(5), syncMemberFixture(4, 40)}
	if setDigest(setIssue, members...) != setDigest(setIssue, reversed...) {
		t.Error("the set's declared digest must not depend on member order")
	}

	pushed := []SyncMember{syncMemberFixture(4, 40), closedSyncMemberFixture(5)}
	pushed[0].PR.HeadSHA = "sha-new"
	if setDigest(setIssue, members...) == setDigest(setIssue, pushed...) {
		t.Error("a member PR head moving must change the set's declared digest")
	}

	edited := []SyncMember{syncMemberFixture(4, 40), closedSyncMemberFixture(5)}
	edited[1].Issue.UpdatedAt = testTime2
	if setDigest(setIssue, members...) != setDigest(setIssue, edited...) {
		t.Error("an edit that cannot move readiness must not change the set's declared digest: the digest records what the predicate reads, not the members' activity")
	}

	unlabelled := []SyncMember{syncMemberFixture(4, 40), closedSyncMemberFixture(5)}
	unlabelled[0].Issue.Labels = nil
	if setDigest(setIssue, members...) == setDigest(setIssue, unlabelled...) {
		t.Error("a member losing the member label must change the set's declared digest")
	}

	staleApproval := []SyncMember{syncMemberFixture(4, 40), closedSyncMemberFixture(5)}
	staleApproval[0].Reviews = []Review{{Event: ReviewApproved, Author: "carol", CommitID: "sha-before-the-push", SubmittedAt: testTime}}
	if setDigest(setIssue, members...) == setDigest(setIssue, staleApproval...) {
		t.Error("a member PR no longer approved at head must change the set's declared digest")
	}

	conflicted := []SyncMember{syncMemberFixture(4, 40), closedSyncMemberFixture(5)}
	conflicted[0].PR.Mergeable = false
	if setDigest(setIssue, members...) == setDigest(setIssue, conflicted...) {
		t.Error("a member PR that stopped being mergeable must change the set's declared digest")
	}

	if setDigest(setIssue, nil...) == setDigest(setIssue, members...) {
		t.Error("an empty set must not share a revision with a populated one")
	}

	// The grouping issue's **body** is in the digest: a ready set whose
	// landing run reported an error is re-dispatched when the body — the
	// order the prompt must honour — is restated, which is the human's
	// only lever on such a report
	// (§forgejo/decisions/sync-set, §forgejo/reconciliation/the-state-is-the-watermark).
	restated := syncIssueFixture(7)
	restated.Body = "Land 4, then 5."
	if setDigest(setIssue, members...) == setDigest(restated, members...) {
		t.Error("restating the grouping issue's body must change the set's declared digest: a ready set that never landed must not be a fixed point")
	}
	// The grouping issue's activity is not: its updated_at moves on a
	// comment, a title fix, or an unrelated label toggle, and the
	// members were narrowed off exactly that signal — the lever is the
	// restatement, not the touch (§forgejo/decisions/sync-set).
	touched := syncIssueFixture(7)
	touched.UpdatedAt = testTime2
	if setDigest(setIssue, members...) != setDigest(touched, members...) {
		t.Error("a touch of the grouping issue that restates nothing must not change the set's declared digest: the landing prompt would re-run on activity")
	}
}

// TestDecide_SyncSetApprovalHoldOffNamesTheSet pins the approval
// path's hold-off reason: the PR stands approved but its connected
// issue is a set member — landing is the set's decision, not the
// PR's (§forgejo/decisions/sync-set).
func TestDecide_SyncSetApprovalHoldOffNamesTheSet(t *testing.T) {
	tests := []struct {
		name  string
		event Event
		state State
	}{
		{
			name:  "review event",
			event: prEvent(EventPRReviewed, "carol"),
			state: State{
				ReviewLenses:    testLenses,
				PR:              openPR("abc"),
				Reviews:         []Review{review("APPROVED", "carol", testTime)},
				ConnectedIssues: []ConnectedIssue{syncMemberConnected(7, 11)},
			},
		},
		{
			name:  "sweep PR path standing at an approved head",
			event: prEvent(EventReconcile, "maitred"),
			state: State{
				ReviewLenses:    testLenses,
				PR:              openPR("abc"),
				Reviews:         []Review{review("APPROVED", "carol", testTime)},
				ConnectedIssues: []ConnectedIssue{syncMemberConnected(7, 11)},
			},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			d := Decide(tt.event, tt.state, nil)
			if d.Action != "" || !d.HoldOff() {
				t.Fatalf("decision = %+v, want a hold-off dispatching nothing", d)
			}
			if !strings.Contains(d.Reason, "sync set") || !strings.Contains(d.Reason, "o/r#7") {
				t.Errorf("hold-off reason = %q, want it to name the sync set and the member o/r#7", d.Reason)
			}
		})
	}
}

// TestDecide_SyncSetApprovalGroupingIssueGatesNothing: the membership
// the hold-off reads is the label on a connected issue. An open sync
// issue among the connected issues is not by itself a gate — a
// grouping issue a delivery merely happens to block holds nothing over
// it — so the approval decides on through the merge gate, the opt-in on
// the delivered issue carrying the merge through
// (§forgejo/decisions/sync-set, §forgejo/decisions/merge-gate,
// s-git/maitred#213).
func TestDecide_SyncSetApprovalGroupingIssueGatesNothing(t *testing.T) {
	set := syncIssueFixture(11)
	set.Repository = "o/outcomes"
	state := optedIntoMerge(State{
		ReviewLenses: testLenses,
		PR:           openPR("abc"),
		Reviews:      []Review{review("APPROVED", "carol", testTime)},
		ConnectedIssues: []ConnectedIssue{{
			Issue:    *set,
			Blockers: []Issue{{Number: 5, State: "closed", Repository: "o/r"}},
		}},
	})
	d := Decide(prEvent(EventPRReviewed, "carol"), state, nil)
	if d.Action != ActionMergeOrWait {
		t.Errorf("action = %q, want %q: a sync issue among the connected issues gates nothing (%s)", d.Action, ActionMergeOrWait, d.Reason)
	}
	if len(d.SyncSetEmissions) != 0 {
		t.Errorf("sync sets = %+v, want no sync-set candidate from a grouping issue the delivery merely blocks", d.SyncSetEmissions)
	}
}

// TestDecide_TeardownProtectsTheTrackerThroughTheRootsOwnEdge pins where
// the tracker's protection actually comes from while a teardown runs.
// The order is pre-closure, so the root is open throughout, and an open
// root is an open blocker: that is what holds the tracker's `wrap-up`
// row off. Its curation row is held off by the order itself, which asks
// the root's row and no carrier's — a forest being retired is not being
// re-curated. The label reaching a *closed* root changes nothing
// anywhere: a stale label must freeze neither the tracker's wrap-up nor
// its curation (§forgejo/decisions/forest-teardown). Each row names the
// gate observation its sweep asks, because the closed-root rows differ
// only in what the forest's digest did meanwhile
// (§forgejo/decisions/actionable-state-digest, s-git/maitred#319).
func TestDecide_TeardownProtectsTheTrackerThroughTheRootsOwnEdge(t *testing.T) {
	member := func(state string) Issue {
		return Issue{Number: 11, State: state, Repository: "o/r"}
	}
	root := func(state string) Issue {
		r := teardownRoot()
		r.Number = 3
		r.State = state
		return *r
	}
	tracker := func() *Issue {
		tr := trackerIssue()
		return tr
	}

	for _, tc := range []struct {
		name       string
		blockers   []Issue
		gate       *ForestDigestGate
		wantAction Action
		wantReason string
	}{
		{
			name:       "a labelled root still open holds the tracker's rows off",
			blockers:   []Issue{root("open"), member("closed")},
			gate:       firstObservation(),
			wantAction: "",
			wantReason: LabelTeardownForest,
		},
		{
			name:       "deleting members cannot empty the tracker while the root is open",
			blockers:   []Issue{root("open")},
			gate:       firstObservation(),
			wantAction: "",
			wantReason: LabelTeardownForest,
		},
		{
			// The forest is quiet, so the curation row holds off and the
			// close lands: an open tracker is under curation, not under a
			// rule that keeps wrap-up from ever firing (s-git/maitred#279).
			name:       "a stale label on a closed root does not freeze wrap-up",
			blockers:   []Issue{root("closed")},
			gate:       digestGateObservation(),
			wantAction: ActionWrapUp,
		},
		{
			name:       "a stale label on a closed root does not freeze curation",
			blockers:   []Issue{root("closed"), member("open")},
			gate:       firstObservation(),
			wantAction: ActionDecompose,
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			tr := tracker()
			d := Decide(Event{Type: EventReconcile, Repo: "o/r", Kind: KindIssue, Number: tr.Number},
				State{ReviewLenses: testLenses, Issue: tr, Blockers: tc.blockers, ForestGate: tc.gate}, nil)
			if d.Action != tc.wantAction {
				t.Errorf("action = %q, want %q (%s)", d.Action, tc.wantAction, d.Reason)
			}
			if tc.wantReason != "" && !strings.Contains(d.Reason, tc.wantReason) {
				t.Errorf("reason = %q, want it to name %s as what holds the row off", d.Reason, tc.wantReason)
			}
		})
	}
}

// TestDecide_TrackerUnderAnOrderedRootNamesTheOrder pins the one state
// where a standing root still holds the tracker's curation row off: that
// root's own row is the teardown order's, so no carrier of that forest is
// curating it, and the hold-off names the order rather than the root's
// standing (§forgejo/decisions/forest-teardown, s-git/maitred#319).
func TestDecide_TrackerUnderAnOrderedRootNamesTheOrder(t *testing.T) {
	ordered := teardownRoot()
	ordered.Number = 3
	st := State{
		ReviewLenses:       testLenses,
		Issue:              trackerIssue(),
		DecomposerIdentity: "decomposer",
		ForestGate:         digestGateObservation("comment"),
		Blockers:           []Issue{*ordered},
	}
	d := Decide(issueEventBy(EventIssueCommented, "alice"), st, nil)
	if d.Action == ActionDecompose || !d.HoldOff() {
		t.Fatalf("decision = %+v, want a forest under an order to dispatch no curation from its tracker", d)
	}
	if !strings.Contains(d.Reason, LabelTeardownForest) {
		t.Errorf("reason = %q, want the order named as what holds the row off", d.Reason)
	}
}

// TestDecide_TeardownNamesTheLabelAndTheRoot states the reason: the
// decision log must say which root is being retired and why the state
// calls for it (§forgejo/decisions/forest-teardown).
func TestDecide_TeardownNamesTheLabelAndTheRoot(t *testing.T) {
	root := teardownRoot()
	d := Decide(issueEvent(EventIssueLabelsChanged), State{ReviewLenses: testLenses, Issue: root, Blocked: standingForest()}, nil)
	if !strings.Contains(d.Reason, LabelTeardownForest) || !strings.Contains(d.Reason, LabelIdeation) {
		t.Errorf("reason = %q, want both reserved label names", d.Reason)
	}
	if !strings.Contains(d.Reason, fmt.Sprintf("%d", root.Number)) {
		t.Errorf("reason = %q, want the root's number", d.Reason)
	}
}

// TestDecide_TeardownRefiresOnTheSweepWhateverTheWatermark pins the
// state-governed re-fire: the trigger is the forest still standing, so a
// teardown that died half way through re-fires until the graph is empty
// (§forgejo/reconciliation/the-state-is-the-watermark).
func TestDecide_TeardownRefiresOnTheSweepWhateverTheWatermark(t *testing.T) {
	root := teardownRoot()
	w := &Watermark{Action: string(ActionTeardownForest), Revision: issueRevision(root)}
	d := Decide(Event{Type: EventReconcile, Repo: "o/r", Kind: KindIssue, Number: root.Number}, State{ReviewLenses: testLenses, Issue: root, Blocked: standingForest()}, w)
	if d.Action != ActionTeardownForest {
		t.Errorf("action = %q, want %q (%s)", d.Action, ActionTeardownForest, d.Reason)
	}
	if strings.Contains(d.Reason, "already dispatched") {
		t.Errorf("reason = %q, want the state fact, not a revision guard", d.Reason)
	}
}

// TestDecide_TeardownLabelRemovalIsTheRootRowResuming pins the
// switch's other transition: an open ideation root that no longer
// carries teardown-forest is the root row, not a third state needing
// explanation. It dispatches decompose arriving as a labels-changed
// event and as a sweep row, the reason names the root, and a watermark
// already holding a teardown-forest key for the revision stops neither:
// the label states what to do now and carries no history
// (§forgejo/decisions/forest-teardown, §forgejo/decisions/transition-table).
func TestDecide_TeardownLabelRemovalIsTheRootRowResuming(t *testing.T) {
	root := ideationIssue()
	w := &Watermark{Action: string(ActionTeardownForest), Revision: issueRevision(root)}
	for _, tc := range []struct {
		name  string
		event Event
	}{
		{"a labels-changed event dropping the label is the root row", issueEvent(EventIssueLabelsChanged)},
		{"the sweep row resumes whatever the watermark holds", Event{Type: EventReconcile, Repo: "o/r", Kind: KindIssue, Number: root.Number}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			d := Decide(tc.event, State{ReviewLenses: testLenses, Issue: root, Blocked: standingForest(), ForestGate: firstObservation()}, w)
			if d.Action != ActionDecompose {
				t.Errorf("action = %q, want %q (%s)", d.Action, ActionDecompose, d.Reason)
			}
			if !strings.Contains(d.Reason, fmt.Sprintf("%d", root.Number)) {
				t.Errorf("reason = %q, want the root named by number", d.Reason)
			}
		})
	}
}

// TestDecide_TeardownDispatchesOnlyWhileTheForestStands pins the
// emptiness test: the engine can see whether the root blocks anything,
// so an empty forest — never decomposed, or already deleted — dispatches
// nothing. The order still stands, so the hold-off names the state fact
// rather than a revision, and any blocked issue, closed included, is a
// forest worth an agent's report (§forgejo/decisions/forest-teardown).
func TestDecide_TeardownDispatchesOnlyWhileTheForestStands(t *testing.T) {
	for _, tc := range []struct {
		name       string
		blocked    []Issue
		wantAction Action
	}{
		{"the root blocks nothing: there is no forest to delete", nil, ""},
		{
			"a closed member is still a member, and a report is owed",
			[]Issue{{Number: 9, State: "closed", Repository: "o/r"}},
			ActionTeardownForest,
		},
		{
			"an open member is the ordinary case",
			[]Issue{{Number: 9, State: "open", Repository: "o/r"}},
			ActionTeardownForest,
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			root := teardownRoot()
			d := Decide(issueEvent(EventIssueLabelsChanged), State{ReviewLenses: testLenses, Issue: root, Blocked: tc.blocked}, nil)
			if d.Action != tc.wantAction {
				t.Errorf("action = %q, want %q (%s)", d.Action, tc.wantAction, d.Reason)
			}
			if tc.wantAction == "" && !strings.Contains(d.Reason, "forest") {
				t.Errorf("reason = %q, want the state fact naming the empty forest", d.Reason)
			}
		})
	}
}

// TestDecide_EmptyForestStopsTheTeardownRefiring is the re-fire's
// terminus: the sweep re-fires a teardown while the forest stands, and
// stops the moment it does not — so a completed teardown costs no further
// agent runs, and a label left standing on a root that never had a forest
// costs none at all (§forgejo/reconciliation/the-state-is-the-watermark).
func TestDecide_EmptyForestStopsTheTeardownRefiring(t *testing.T) {
	root := teardownRoot()
	for i := 0; i < 2; i++ {
		d := Decide(Event{Type: EventReconcile, Repo: "o/r", Kind: KindIssue, Number: root.Number},
			State{ReviewLenses: testLenses, Issue: root, Blocked: nil}, nil)
		if d.Action != "" {
			t.Fatalf("sweep %d dispatched %q (%s), want nothing: an empty forest is not a state that calls for the action",
				i+1, d.Action, d.Reason)
		}
	}
}

// TestDecide_SyncSetMemberEdgeCaseReasons: the hold-off reasons for
// the two readings of the member label that decide alone — the
// double opt-in names both labels; the member of no open set is not
// held off at all, the merge gate deciding on
// (§forgejo/decisions/sync-set).
func TestDecide_SyncSetMemberEdgeCaseReasons(t *testing.T) {
	t.Run("dual-labelled member names both labels", func(t *testing.T) {
		d := Decide(prEvent(EventPRReviewed, "carol"), State{
			ReviewLenses:    testLenses,
			PR:              openPR("abc"),
			Reviews:         []Review{review("APPROVED", "carol", testTime)},
			ConnectedIssues: []ConnectedIssue{dualLabelledSyncMember(7)},
		}, nil)
		if !d.HoldOff() {
			t.Fatalf("decision = %+v, want a hold-off", d)
		}
		for _, want := range []string{LabelAgenticSyncMerge, LabelAgenticAutoMerge, "o/r#7"} {
			if !strings.Contains(d.Reason, want) {
				t.Errorf("hold-off reason = %q, want it to name %q", d.Reason, want)
			}
		}
	})
	t.Run("member of no open set is not held off", func(t *testing.T) {
		d := Decide(prEvent(EventPRReviewed, "carol"), optedIntoMerge(State{
			ReviewLenses:    testLenses,
			PR:              openPR("abc"),
			Reviews:         []Review{review("APPROVED", "carol", testTime)},
			ConnectedIssues: []ConnectedIssue{syncMemberWithoutSets(7)},
		}), nil)
		if d.Action != ActionMergeOrWait {
			t.Errorf("decision = %+v, want merge-or-wait: a stale member label is no gate", d)
		}
	})
}

// TestDecide_MergeRowIsStateGovernedOnEveryPath: the merge-or-wait row
// dispatches whenever the state calls for it — the PR is open, every lens
// approves at head, no connected issue has an open blocker, and its
// delivered issue carries the agentic-auto-merge label — on the review
// event, the PR-commented event and the
// sweep alike (s-git/maitred#197, s-git/maitred#228). An approved
// opted-in PR sits at a frozen head once the chain approves, so the
// digest the row declares is a value the engine cannot move: the row
// dispatches at a digest the watermark records and the re-fire bound
// spaces the attempt, which is what keeps a merge run that died
// recoverable on an event (s-git/maitred#260). The label is the opt-in
// and the precondition of the dispatch on every path: an approved PR
// without it waits on a human, its hold-off naming the missing label and
// the connected issues (§forgejo/decisions/merge-gate,
// §forgejo/decisions/loop-prevention, §forgejo/decisions/review-lenses,
// s-git/maitred#179, s-git/maitred#197).
func TestDecide_MergeRowIsStateGovernedOnEveryPath(t *testing.T) {
	// bare is an approved chain at head abc with no merge opt-in —
	// the shape the opt-in precondition holds off; the opted-in shape
	// is this one's, opted into merging through the issue seat.
	bare := func() State {
		return State{
			ReviewLenses: testLenses,
			PR:           openPR("abc"),
			Reviews:      []Review{review("APPROVED", "carol", testTime)},
		}
	}
	approvedAtHead := func() State {
		return optedIntoMerge(bare())
	}
	watermark := standingWatermark(ActionMergeOrWait, approvedAtHead())

	t.Run("every path re-fires the labelled PR at the digest it records", func(t *testing.T) {
		for _, ev := range []Event{
			prEvent(EventPRReviewed, "carol"),
			prEvent(EventPRCommented, "alice"),
			prEvent(EventReconcile, ""),
		} {
			d := Decide(ev, approvedAtHead(), watermark)
			if d.Action != ActionMergeOrWait {
				t.Errorf("event %q: decision = %+v, want merge-or-wait: an approved auto-merge PR at a frozen head is not a fixed point on any path", ev.Type, d)
				continue
			}
			if strings.Contains(d.Reason, "already dispatched") {
				t.Errorf("event %q: reason = %q, want the state that calls for the action, not the watermark", ev.Type, d.Reason)
			}
			if !strings.Contains(d.Reason, "inputs unchanged at digest ") {
				t.Errorf("event %q: reason = %q, want it to name the digest the state still calls for", ev.Type, d.Reason)
			}
			if !d.StateGoverned {
				t.Errorf("event %q: decision = %+v, want the re-fire bound to pace this row", ev.Type, d)
			}
		}
	})

	t.Run("every path holds off a PR without the opt-in", func(t *testing.T) {
		for _, ev := range []Event{
			prEvent(EventPRReviewed, "carol"),
			prEvent(EventPRCommented, "alice"),
			prEvent(EventReconcile, ""),
		} {
			d := Decide(ev, bare(), watermark)
			if !d.HoldOff() {
				t.Errorf("event %q: decision = %+v, want a hold-off: auto-merge is an opt-in", ev.Type, d)
				continue
			}
			if !strings.Contains(d.Reason, LabelAgenticAutoMerge) {
				t.Errorf("event %q: reason = %q, want it to name the missing opt-in, not merely the watermark", ev.Type, d.Reason)
			}
		}
	})

	t.Run("a labelled PR with a connected open blocker holds off naming the blocker on every path", func(t *testing.T) {
		for _, ev := range []Event{
			prEvent(EventPRReviewed, "carol"),
			prEvent(EventPRCommented, "alice"),
			prEvent(EventReconcile, ""),
		} {
			s := approvedAtHead()
			s.ConnectedIssues = append(s.ConnectedIssues, connectedIssueOf(7, gateBlocker("o/r", 3, "open")))
			d := Decide(ev, s, watermark)
			if !d.HoldOff() {
				t.Errorf("event %q: decision = %+v, want a hold-off: the merge gate holds on every path", ev.Type, d)
				continue
			}
			if !strings.Contains(d.Reason, "o/r#3") {
				t.Errorf("event %q: reason = %q, want it to name the open blocker", ev.Type, d.Reason)
			}
			if strings.Contains(d.Reason, "already dispatched") {
				t.Errorf("event %q: reason = %q, want the state that calls for no action, not the watermark", ev.Type, d.Reason)
			}
		}
	})

	t.Run("a labelled PR that is already merged holds off: the re-fire ends where the PR does", func(t *testing.T) {
		for _, ev := range []Event{
			prEvent(EventPRReviewed, "carol"),
			prEvent(EventPRCommented, "alice"),
			prEvent(EventReconcile, ""),
		} {
			s := approvedAtHead()
			s.PR.State, s.PR.Merged = "closed", true
			d := Decide(ev, s, watermark)
			if !d.HoldOff() {
				t.Errorf("event %q: decision = %+v, want a hold-off: the re-fire ends where the PR does", ev.Type, d)
				continue
			}
			if !strings.Contains(d.Reason, "not open") {
				t.Errorf("event %q: reason = %q, want it to name the PR's state", ev.Type, d.Reason)
			}
		}
	})
}

// connectedIssueLabelled is a connected issue of a PR under test
// carrying the given labels and no blockers: the work item whose
// `agentic-auto-merge` opt-in the merge rows must read as the PR's own
// (§forgejo/decisions/merge-gate).
func connectedIssueLabelled(repo string, number int, labels ...string) ConnectedIssue {
	c := connectedIssueOf(number)
	c.Issue.Repository = repo
	c.Issue.Labels = labels
	return c
}

// closesIssues names on the pull request's body the issues it delivers,
// each through the forge's closing-keyword grammar: the relation the
// opt-in's issue seat is read from, so a fixture that means "the issue
// this PR delivers" says so on the body rather than relying on the
// assembly that connected it (§forgejo/decisions/merge-gate,
// §forgejo/webhook/re-fetch).
func closesIssues(pr *PullRequest, refs ...string) *PullRequest {
	lines := make([]string, 0, len(refs))
	for _, ref := range refs {
		lines = append(lines, "Fixes "+ref)
	}
	if len(lines) == 0 {
		return pr
	}
	if pr.Body != "" {
		pr.Body += "\n\n"
	}
	pr.Body += strings.Join(lines, "\n")
	return pr
}

// TestMergeOptedIn pins the shapes of the one predicate that answers
// "did this work opt into merging?" the decision-level tables cannot
// see: case-folding on the issue seat, which delivered issue is named
// when several are in play, and the closing-keyword condition the issue
// seat carries — the maintainer's reading of the label, "this issue
// allows PRs that implement it" being the PR that carries a closing
// reference to it. Every other shape — a self-labelled pull request, a
// delivered issue alone, another repository, no opt-in, nothing
// delivered — is
// pinned at the level #196's "How to verify" asks for, through Decide,
// in TestDecide_MergeOptInReadFromTheIssueSeat
// (§forgejo/decisions/merge-gate).
func TestMergeOptedIn(t *testing.T) {
	for _, tc := range []struct {
		name      string
		pr        *PullRequest
		connected []ConnectedIssue
		wantRef   string
		want      bool
	}{
		{
			name:      "the issue's label is matched case-insensitively",
			pr:        closesIssues(openPR("abc"), "o/r#4"),
			connected: []ConnectedIssue{connectedIssueLabelled("o/r", 4, "AGENTIC-AUTO-MERGE")},
			wantRef:   "o/r#4",
			want:      true,
		},
		{
			name:      "the first delivered issue naming it wins",
			pr:        closesIssues(openPR("abc"), "o/r#4", "o/r#5"),
			connected: []ConnectedIssue{connectedIssueLabelled("o/r", 4), connectedIssueLabelled("o/r", 5, LabelAgenticAutoMerge)},
			wantRef:   "o/r#5",
			want:      true,
		},
		{
			// A bare reference names an issue of the pull request's own
			// repository, which is how the grammar resolves it.
			name:      "a bare closing reference names the issue in the PR's repository",
			pr:        closesIssues(openPR("abc"), "#4"),
			connected: []ConnectedIssue{connectedIssueLabelled("o/r", 4, LabelAgenticAutoMerge)},
			wantRef:   "o/r#4",
			want:      true,
		},
		{
			// The issue reached only through a blocking edge, or one the
			// body never claims to deliver, is not the PR's work item: its
			// label is that item's own authoring and cannot opt this pull
			// request into merging.
			name:      "a labelled issue the body names nowhere is no opt-in",
			pr:        openPR("abc"),
			connected: []ConnectedIssue{connectedIssueLabelled("o/r", 4, LabelAgenticAutoMerge)},
			want:      false,
		},
		{
			name:      "a closing reference to a different issue is no opt-in",
			pr:        closesIssues(openPR("abc"), "o/r#99"),
			connected: []ConnectedIssue{connectedIssueLabelled("o/r", 4, LabelAgenticAutoMerge)},
			want:      false,
		},
		{
			// The pull request carries no seat: a self-labelled PR
			// opts nothing in, whatever else stands nearby
			// (s-git/maitred#228).
			name:      "the PR's own label is no opt-in",
			pr:        labelledPR("abc", LabelAgenticAutoMerge),
			connected: []ConnectedIssue{connectedIssueLabelled("o/r", 4, LabelAgenticAutoMerge)},
			want:      false,
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ref, ok := mergeOptedIn(tc.pr, "o/r", tc.connected)
			if ok != tc.want || ref != tc.wantRef {
				t.Errorf("mergeOptedIn = (%q, %t), want (%q, %t)", ref, ok, tc.wantRef, tc.want)
			}
		})
	}
}

// TestDecide_MergeOptInReadFromTheIssueSeat: the merge-or-wait row asks
// one question through one predicate, and the question has one seat:
// the issue the PR's body delivers. A pull request carrying the label
// on itself with no opted-in issue behind it now waits on a human —
// the seat the PR author controls grants nothing
// (s-git/maitred#228). Where no seat carries the label the merge opt-in
// precondition holds off, naming the missing label and the connected
// issues exactly as a PR-only read holds off (s-git/maitred#179), and
// the delivered issues never widen the merge gate itself
// (§forgejo/decisions/merge-gate, §forgejo/reconciliation/the-state-is-the-watermark).
func TestDecide_MergeOptInReadFromTheIssueSeat(t *testing.T) {
	watermark := &Watermark{Action: string(ActionMergeOrWait), Revision: "abc"}
	const missingHoldOff = "an approved PR with no merge opt-in waits on a human"

	// sweepState is an approved chain at head abc whose PR carries
	// the given (inert) labels and delivers the given issues — the
	// delivered issues' labels are the opt-in's only seat, named on
	// the body the way the forge's closing grammar names a delivery
	// (s-git/maitred#228).
	sweepState := func(prLabels []string, connected ...ConnectedIssue) State {
		refs := make([]string, 0, len(connected))
		for i := range connected {
			refs = append(refs, fmt.Sprintf("%s#%d", connected[i].Issue.Repository, connected[i].Issue.Number))
		}
		s := State{
			ReviewLenses: testLenses,
			PR:           closesIssues(labelledPR("abc", prLabels...), refs...),
			Reviews:      []Review{review("APPROVED", "carol", testTime)},
		}
		if len(connected) > 0 {
			s.ConnectedIssues = connected
		}
		return s
	}

	for _, tc := range []struct {
		name        string
		state       State
		wantFire    bool
		wantSeat    string
		wantHoldOff string
	}{
		{
			// The change's red case: a pull request that labels
			// itself, with no labelled issue behind it, waits on a
			// human — exactly as an unlabelled approved pull request
			// already does (s-git/maitred#228).
			name:        "the PR's own label no longer fires the row",
			state:       sweepState([]string{LabelAgenticAutoMerge}),
			wantHoldOff: missingHoldOff + " (connected issues: none)",
		},
		{
			name:     "the opt-in on a delivered issue fires the row too",
			state:    sweepState(nil, connectedIssueLabelled("o/r", 4, LabelAgenticAutoMerge)),
			wantFire: true,
			wantSeat: "its issue o/r#4 carries agentic-auto-merge",
		},
		{
			name:     "the opt-in across repositories is found",
			state:    sweepState(nil, connectedIssueLabelled("other/repo", 12, LabelAgenticAutoMerge)),
			wantFire: true,
			wantSeat: "its issue other/repo#12 carries agentic-auto-merge",
		},
		{
			name:        "no opt-in holds off",
			state:       sweepState(nil, connectedIssueLabelled("o/r", 4, LabelSync)),
			wantHoldOff: missingHoldOff + " (connected issues: o/r#4)",
		},
		{
			name:        "nothing is delivered",
			state:       sweepState(nil),
			wantHoldOff: missingHoldOff + " (connected issues: none)",
		},
		{
			// A self-labelled PR atop an unlabelled delivery is the
			// change's red case at the table's level: the PR's label
			// grants nothing, the unlabelled issue grants nothing
			// (s-git/maitred#228).
			name:        "a self-labelled PR with an unlabelled delivery waits on a human",
			state:       sweepState([]string{"Agentic-Auto-Merge"}, connectedIssueLabelled("o/r", 4)),
			wantHoldOff: missingHoldOff + " (connected issues: o/r#4)",
		},
		{
			// Case-folding moves with the seat: the label is matched
			// case-insensitively where it now sits — on the delivered
			// issue.
			name:     "the label on the delivered issue is matched case-insensitively",
			state:    sweepState(nil, connectedIssueLabelled("o/r", 4, "AGENTIC-AUTO-MERGE")),
			wantFire: true,
			wantSeat: "its issue o/r#4 carries agentic-auto-merge",
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			d := Decide(prEvent(EventReconcile, ""), tc.state, watermark)
			if !tc.wantFire {
				if !strings.Contains(d.Reason, tc.wantHoldOff) {
					t.Errorf("decision = %+v, want the precondition hold-off naming the missing opt-in %q", d, tc.wantHoldOff)
				}
				return
			}
			if d.Action != ActionMergeOrWait {
				t.Fatalf("decision = %+v, want merge-or-wait", d)
			}
			if !strings.Contains(d.Reason, tc.wantSeat) {
				t.Errorf("reason = %q, want it to name where the opt-in was found: %q", d.Reason, tc.wantSeat)
			}
			if strings.Contains(d.Reason, "already dispatched") {
				t.Errorf("reason = %q, want the state that calls for the action, never a hold-off", d.Reason)
			}
		})
	}

	t.Run("a delivered issue's opt-in never merges past a blocker", func(t *testing.T) {
		gate := connectedIssueLabelled("o/r", 4, LabelAgenticAutoMerge)
		gate.Blockers = []Issue{gateBlocker("o/r", 3, "open")}
		d := Decide(prEvent(EventReconcile, ""), sweepState(nil, gate), watermark)
		if !d.HoldOff() {
			t.Fatalf("decision = %+v, want a hold-off: the opt-in authorises merging, not merging past a blocker", d)
		}
		if !strings.Contains(d.Reason, "o/r#3") {
			t.Errorf("reason = %q, want it to name the open blocker", d.Reason)
		}
	})

	t.Run("the issue seat is the issue the body names as its delivery", func(t *testing.T) {
		// A connected issue the pull request's own body carries no
		// closing reference to — one reached only through a blocking edge,
		// or a work item this PR merely co-delivers — is not the work this
		// PR implements, so its label cannot satisfy the precondition on
		// the pull request author's own choosing
		// (§forgejo/decisions/merge-gate).
		s := sweepState(nil, connectedIssueLabelled("o/r", 4, LabelAgenticAutoMerge))
		s.PR.Body = ""
		d := Decide(prEvent(EventReconcile, ""), s, watermark)
		if !strings.Contains(d.Reason, missingHoldOff) {
			t.Errorf("decision = %+v, want the precondition hold-off naming the missing opt-in %q", d, missingHoldOff)
		}
	})

	t.Run("the event paths pace the row the same way", func(t *testing.T) {
		// The pacing is a property of the row, not of the path that
		// reaches it: "every lens approves at head" answers as truly on
		// an event as on the sweep, so an approved PR whose opt-in sits on
		// the issue it delivers re-fires merge-or-wait whatever the
		// watermark records, and the engine's re-fire bound — not the
		// watermark — is what keeps one unchanged head to one dispatch
		// per reconcile interval
		// (§forgejo/decisions/loop-prevention,
		// §forgejo/reconciliation/the-state-is-the-watermark,
		// s-git/maitred#260).
		for _, ev := range []Event{prEvent(EventPRReviewed, "carol"), prEvent(EventPRCommented, "alice")} {
			s := sweepState(nil, connectedIssueLabelled("o/r", 4, LabelAgenticAutoMerge))
			d := Decide(ev, s, standingWatermark(ActionMergeOrWait, s))
			if d.Action != ActionMergeOrWait || !d.StateGoverned {
				t.Errorf("event %q: decision = %+v, want merge-or-wait paced by the re-fire bound, as on the sweep", ev.Type, d)
			}
		}
	})
}

// TestDecide_SyncSetDualOptInReadFromTheIssueSeat: the hold-off that
// contains a member opted into both landing routes asks the merging
// question through the same predicate the merge row asks it, so the
// two reads cannot disagree about the same pull request. The merging
// seat is always an issue's (s-git/maitred#228): the error is named
// when the member issue itself carries both labels. The pull request's
// own labels pair with nothing: an opt-in on a work item the pull
// request co-delivers is that item's own and names no authoring error
// (§forgejo/decisions/sync-set, §forgejo/decisions/merge-gate).
func TestDecide_SyncSetDualOptInReadFromTheIssueSeat(t *testing.T) {
	for _, tc := range []struct {
		name        string
		state       State
		want        []string
		wantNoError bool
	}{
		{
			// The membership the approval side reads off a connected
			// issue's labels: the PR's own label is not one of the
			// member's seats, so membership holds alone.
			name: "a member's opt-in on the pull request names no error",
			state: State{
				ReviewLenses:    testLenses,
				PR:              labelledPR("abc", LabelAgenticAutoMerge),
				Reviews:         []Review{review("APPROVED", "carol", testTime)},
				ConnectedIssues: []ConnectedIssue{syncMemberConnected(4, 11)},
			},
			want: []string{"sync set", "landing is the set's decision"},
		},
		{
			name: "a member co-delivering an opted-in issue names no authoring error",
			state: State{
				ReviewLenses:    testLenses,
				PR:              openPR("abc"),
				Reviews:         []Review{review("APPROVED", "carol", testTime)},
				ConnectedIssues: []ConnectedIssue{syncMemberConnected(4, 11), connectedIssueLabelled("o/r", 5, LabelAgenticAutoMerge)},
			},
			wantNoError: true,
			want:        []string{"sync set", "landing is the set's decision"},
		},
		{
			// The opt-in's issue seat is read, but it sits on a
			// co-delivered work item and never on the member: the
			// member is opted into the set alone, so there is no
			// double opt-in to name
			// (§forgejo/decisions/sync-set).
			name: "a member delivering an opted-in issue names no authoring error",
			state: func() State {
				return State{
					ReviewLenses:    testLenses,
					PR:              closesIssues(openPR("abc"), "o/r#5"),
					Reviews:         []Review{review("APPROVED", "carol", testTime)},
					ConnectedIssues: []ConnectedIssue{syncMemberConnected(4, 11), connectedIssueLabelled("o/r", 5, LabelAgenticAutoMerge)},
				}
			}(),
			wantNoError: true,
			want:        []string{"sync set", "landing is the set's decision"},
		},
		{
			name: "a member with no merging opt-in is held off by membership alone",
			state: State{
				ReviewLenses:    testLenses,
				PR:              openPR("abc"),
				Reviews:         []Review{review("APPROVED", "carol", testTime)},
				ConnectedIssues: []ConnectedIssue{syncMemberConnected(4, 11)},
			},
			wantNoError: true,
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			d := Decide(prEvent(EventPRReviewed, "carol"), tc.state, nil)
			if d.Action != "" || !d.HoldOff() {
				t.Fatalf("decision = %+v, want a hold-off dispatching nothing", d)
			}
			if len(tc.want) == 0 && !tc.wantNoError {
				t.Fatal("case names neither an expected reason nor the no-opt-in control: set want or wantNoError")
			}
			if tc.wantNoError {
				if strings.Contains(d.Reason, "authoring error") {
					t.Errorf("hold-off reason = %q, want no double opt-in named: the work is opted into the set alone", d.Reason)
				}
			}
			for _, want := range tc.want {
				if !strings.Contains(d.Reason, want) {
					t.Errorf("hold-off reason = %q, want it to name %q", d.Reason, want)
				}
			}
		})
	}
}

// TestDecide_PullRequestRowsAreStateGovernedOnEveryPath: the rows for
// the lens fan-out, fix-feedback and rebase dispatch on the state — the
// digest of their declared inputs — so a dispatch that went nowhere
// recovers on the next sweep while the head stands still, and the
// re-fire bound spaces the attempt. Each state is self-limiting: a lens
// reporting at head ends its own fanning, a push ends fix-feedback, and
// the sweep enumerates open pull requests only. The pacing is the same
// on the event paths (pr_synced, pr_reviewed, pr_commented), which is
// what closes the split between the sweep's rows and the event's
// (§forgejo/decisions/loop-prevention,
// §forgejo/reconciliation/the-state-is-the-watermark, s-git/maitred#260).
func TestDecide_PullRequestRowsAreStateGovernedOnEveryPath(t *testing.T) {
	// standing is the watermark a row leaves behind once it dispatched:
	// the digest of the inputs its declaration names, which is the value
	// its next arrival compares against (s-git/maitred#260).
	standing := func(a Action, st State) *Watermark {
		return &Watermark{Action: string(a), Revision: digestFor(a, Event{}, st)}
	}
	lensStanding := func(st State, lenses ...string) *Watermark {
		w := &Watermark{Subjects: map[string]Slot{}}
		for _, l := range lenses {
			w.Subjects[l] = Slot{Action: string(ActionReview), Revision: digestForSubject(ActionReview, l, Event{}, st)}
		}
		return w
	}
	oldReview := func(event string) Review {
		return Review{Event: event, Author: "carol", CommitID: "old", SubmittedAt: testTime}
	}

	t.Run("sweep re-fires review for a PR whose lens has still reported nothing", func(t *testing.T) {
		st := State{ReviewLenses: testLenses, PR: openPR("abc")}
		d := Decide(prEvent(EventReconcile, ""), st, lensStanding(st, "carol"))
		if d.Action != ActionReview {
			t.Fatalf("decision = %+v, want review: the review the sweep asked for has still not happened", d)
		}
		if strings.Contains(d.Reason, "already dispatched") {
			t.Errorf("reason = %q, want the state that calls for the action, not a hold-off", d.Reason)
		}
		if !strings.Contains(d.Reason, "the re-fire bound spaces the attempt") {
			t.Errorf("reason = %q, want it to name the pacing the digest leaves to the bound", d.Reason)
		}
	})

	t.Run("sweep re-fires the lens review when the latest review stands at an older revision", func(t *testing.T) {
		st := State{ReviewLenses: testLenses, PR: openPR("abc"), Reviews: []Review{oldReview(ReviewApproved)}}
		d := Decide(prEvent(EventReconcile, ""), st, lensStanding(st, "carol"))
		if d.Action != ActionReview {
			t.Fatalf("decision = %+v, want review: the head carries work no reviewer has looked at", d)
		}
		if !strings.Contains(d.Reason, "the re-fire bound spaces the attempt") {
			t.Errorf("reason = %q, want the owed lens's standing named as the state that re-calls it", d.Reason)
		}
	})

	t.Run("sweep re-fires fix-feedback at a changes-requested review standing at head", func(t *testing.T) {
		st := State{ReviewLenses: testLenses, PR: openPR("abc"), Reviews: []Review{review(ReviewChangesRequested, "carol", testTime)}}
		d := Decide(prEvent(EventReconcile, ""), st, standing(ActionFixFeedback, st))
		if d.Action != ActionFixFeedback {
			t.Fatalf("decision = %+v, want fix-feedback: feedback was asked for and the head has not moved since", d)
		}
		if !d.StateGoverned {
			t.Errorf("decision = %+v, want the re-fire bound to pace this row", d)
		}
	})

	t.Run("sweep re-fires fix-feedback at a comment review standing at head", func(t *testing.T) {
		st := State{ReviewLenses: testLenses, PR: openPR("abc"), Reviews: []Review{review(ReviewComment, "carol", testTime)}}
		d := Decide(prEvent(EventReconcile, ""), st, standing(ActionFixFeedback, st))
		if d.Action != ActionFixFeedback {
			t.Fatalf("decision = %+v, want fix-feedback: the sweep moves the PR along by triggering the implementer", d)
		}
	})

	t.Run("the trigger-review label is not needed to ask again on the sweep", func(t *testing.T) {
		st := State{ReviewLenses: testLenses, PR: labelledPR("abc", LabelTriggerReview)}
		d := Decide(prEvent(EventReconcile, ""), st, lensStanding(st, "carol"))
		if d.Action != ActionReview {
			t.Fatalf("decision = %+v, want review: a labelled PR whose lens never reported is owed the dispatch like an unlabelled one", d)
		}
	})

	// Green controls: a lens whose report landed at head is not owed a
	// dispatch, and the review-following rows decide the PR.

	t.Run("an approving review at head still belongs to merge-or-wait and none of the three fires", func(t *testing.T) {
		st := State{ReviewLenses: testLenses, PR: openPR("abc"), Reviews: []Review{review(ReviewApproved, "carol", testTime)}}
		d := Decide(prEvent(EventReconcile, ""), st, standing(ActionMergeOrWait, st))
		if d.Dispatched {
			t.Fatalf("decision = %+v, want the merge-or-wait hold-off: an approved PR without the opt-in waits on a human", d)
		}
		if d.Action == ActionReview || d.Action == ActionFixFeedback {
			t.Errorf("decision = %+v, want no review-side action: a report at head ends the review rows", d)
		}
		if !strings.Contains(d.Reason, LabelAgenticAutoMerge) {
			t.Errorf("reason = %q, want the merge-side hold-off naming the missing opt-in", d.Reason)
		}
	})

	t.Run("a PR that is not mergeable decides rebase on the sweep, state-governed", func(t *testing.T) {
		st := State{ReviewLenses: testLenses, PR: notMergeablePR("abc")}
		d := Decide(prEvent(EventReconcile, ""), st, standing(ActionRebase, st))
		if d.HoldOff() {
			t.Fatalf("decision = %+v, want the sweep's rebase row to dispatch: a head a dead rebase left unmoved is the state that calls for it again", d)
		}
		if d.Action != ActionRebase {
			t.Errorf("decision = %+v, want rebase", d)
		}
		if !d.StateGoverned {
			t.Errorf("decision = %+v, want the dispatch marked state-governed so the re-fire bound spaces it", d)
		}
	})

	t.Run("a PR whose connected issue is blocked by an open ideation issue still dispatches the fan-out", func(t *testing.T) {
		st := State{
			ReviewLenses: testLenses,
			PR:           openPR("abc"),
			ConnectedIssues: []ConnectedIssue{{
				Issue:    *connectedIssue(),
				Blockers: []Issue{{Number: 1, State: "open", Repository: "o/r", Labels: []string{LabelIdeation}}},
			}},
		}
		d := Decide(prEvent(EventReconcile, ""), st, lensStanding(st, "carol"))
		if d.Action != ActionReview {
			t.Fatalf("decision = %+v, want review: nothing about a connected issue's blockers decides ahead of the fan-out (s-git/maitred#151)", d)
		}
	})

	t.Run("a closed PR holds off: the re-fire ends where the PR does", func(t *testing.T) {
		st := State{ReviewLenses: testLenses, PR: closedPR("abc")}
		d := Decide(prEvent(EventReconcile, ""), st, lensStanding(st, "carol"))
		if !d.HoldOff() {
			t.Fatalf("decision = %+v, want a hold-off: the sweep enumerates open pull requests only", d)
		}
		if !strings.Contains(d.Reason, "not open") {
			t.Errorf("reason = %q, want it to name the PR's state", d.Reason)
		}
	})

	t.Run("the event paths pace themselves the same way", func(t *testing.T) {
		// The same states reached from an event dispatch as the sweep
		// does; what spaces them is the bound, not a guard the sweep
		// alone skips (s-git/maitred#260).
		states := []struct {
			ev   Event
			st   State
			want Action
		}{
			{prEvent(EventPRSynced, "alice"), State{ReviewLenses: testLenses, PR: openPR("abc")}, ActionReview},
			{prEvent(EventPRReviewed, "bob"), State{ReviewLenses: testLenses, PR: openPR("abc"), Reviews: []Review{review(ReviewChangesRequested, "carol", testTime)}}, ActionFixFeedback},
			{prEvent(EventPRSynced, "alice"), State{ReviewLenses: testLenses, PR: notMergeablePR("abc")}, ActionRebase},
		}
		for _, tc := range states {
			st := tc.st
			w := standing(tc.want, st)
			if tc.want == ActionReview {
				w = lensStanding(st, "carol")
			}
			d := Decide(tc.ev, st, w)
			if d.Action != tc.want {
				t.Errorf("event %q: decision = %+v, want %s", tc.ev.Type, d, tc.want)
				continue
			}
			governed := d.StateGoverned
			for _, ld := range d.Lenses {
				governed = governed || ld.StateGoverned
			}
			if !governed {
				t.Errorf("event %q: decision = %+v, want %s paced by the re-fire bound", tc.ev.Type, d, tc.want)
			}
		}
	})
}

// TestDecide_FanOutReasonFlagsNeverSeenLensIdentity: a subject slot
// at head with no review by the lens's login anywhere on the PR is
// the shape a mistyped identity produces — the lens can never report,
// so the sweep re-fires it forever. The reason says what the state
// shows so an operator can tell that from a dispatch still
// mid-flight (§forgejo/config/review-lenses).
func TestDecide_FanOutReasonFlagsNeverSeenLensIdentity(t *testing.T) {
	t.Run("the sweep reason names a lens identity never seen on the PR", func(t *testing.T) {
		st := State{ReviewLenses: testLenses, PR: openPR("abc")}
		d := Decide(prEvent(EventReconcile, ""), st, lensStandingWatermark(st, "carol"))
		if d.Action != ActionReview {
			t.Fatalf("decision = %+v, want the owed lens re-fired", d)
		}
		if !strings.Contains(d.Reason, "no review by carol has been seen on this PR at all") {
			t.Errorf("reason = %q, want it to name the identity the PR has never seen", d.Reason)
		}
	})

	t.Run("a lens whose earlier reviews simply went stale keeps the plain reason", func(t *testing.T) {
		d := Decide(prEvent(EventReconcile, ""), State{
			ReviewLenses: testLenses,
			PR:           openPR("abc"),
			Reviews:      []Review{{Event: ReviewApproved, Author: "carol", CommitID: "old", SubmittedAt: testTime}},
		}, lensWatermark("abc", "carol"))
		if d.Action != ActionReview {
			t.Fatalf("decision = %+v, want the lens still owed its report re-fired", d)
		}
		if strings.Contains(d.Reason, "has been seen on this PR at all") {
			t.Errorf("reason = %q, want no identity warning: the login has reviewed, its approval is merely stale", d.Reason)
		}
	})
}

// TestDecide_ReviewLenses pins the dispatch predicate end to end on
// the pure decision function: the lenses to dispatch are the
// configured lenses with no undismissed review at the current head —
// all outstanding at first, partial as verdicts land, the whole chain
// again after a push invalidated the standing at head, and nothing
// once every lens has reported at head (§forgejo/decisions/review-lenses).
func TestDecide_ReviewLenses(t *testing.T) {
	lenses := []ReviewLens{{Identity: "lens-min"}, {Identity: "lens-maint"}, {Identity: "lens-sec"}}
	pr := openPR("head-1")
	at := func(lens, event, sha string, minute int) Review {
		return Review{
			Event:       event,
			Author:      lens,
			CommitID:    sha,
			SubmittedAt: testTime.Add(time.Duration(minute) * time.Minute),
		}
	}
	stateWith := func(reviews ...Review) State {
		// The merge grant sits on the delivered issue, the only seat
		// the merge rows read (§forgejo/decisions/merge-gate,
		// s-git/maitred#228).
		return optedIntoMerge(State{ReviewLenses: lenses, PR: pr, Reviews: reviews})
	}

	t.Run("all outstanding: every lens dispatches in order", func(t *testing.T) {
		d := Decide(prEvent(EventPROpened, "alice"), stateWith(), nil)
		if d.Action != ActionReview || len(d.Lenses) != 3 {
			t.Fatalf("decision = %+v, want a fan-out over all three lenses", d)
		}
		if d.Lenses[0].Lens != "lens-min" || d.Lenses[2].Lens != "lens-sec" {
			t.Errorf("fan-out = %+v, want config order", d.Lenses)
		}
	})

	t.Run("partial: mid-flight lenses are re-asked only at the bound's pace", func(t *testing.T) {
		// All three were dispatched at the head; lens-min approved.
		// The other two still owe a report, so the row asks them again
		// and marks them state-governed: their own standing has not
		// moved, so the re-fire bound spaces them and the queue's
		// (action, subject, digest) key squelches a task still pending
		// (§forgejo/decisions/review-lenses,
		// §forgejo/decisions/loop-prevention, §forgejo/webhook/the-pipeline,
		// s-git/maitred#260).
		st := stateWith(at("lens-min", ReviewApproved, "head-1", 1))
		d := Decide(prEvent(EventPRReviewed, "lens-min"), st, lensStandingWatermark(st, "lens-min", "lens-maint", "lens-sec"))
		if d.Action != ActionReview || len(d.Lenses) != 2 {
			t.Fatalf("decision = %+v, want the two lenses still owed a report", d)
		}
		for _, ld := range d.Lenses {
			if !ld.StateGoverned {
				t.Errorf("lens %s = %+v, want the re-fire bound to pace it", ld.Lens, ld)
			}
		}
		// Without the slots — a dispatch that went nowhere — the
		// sweep re-fires exactly those two.
		d = Decide(prEvent(EventReconcile, ""), st, nil)
		if d.Action != ActionReview || len(d.Lenses) != 2 || d.Lenses[0].Lens != "lens-maint" || d.Lenses[1].Lens != "lens-sec" {
			t.Fatalf("sweep decision = %+v, want lens-maint and lens-sec re-dispatched", d)
		}
	})

	t.Run("stale after push: the whole chain re-fires", func(t *testing.T) {
		// Approvals stand at the pre-push head; the push dismissed
		// them, so no lens holds an undismissed approval at head.
		st := State{ReviewLenses: lenses, PR: openPR("head-2"), Reviews: []Review{
			at("lens-min", ReviewApproved, "head-1", 1),
			at("lens-maint", ReviewApproved, "head-1", 2),
			at("lens-sec", ReviewApproved, "head-1", 3),
		}}
		d := Decide(prEvent(EventPRSynced, "implementer-bot"), st, lensWatermark("head-1", "lens-min", "lens-maint", "lens-sec"))
		if d.Action != ActionReview || len(d.Lenses) != 3 {
			t.Fatalf("decision = %+v, want all three lenses re-dispatched at the new head", d)
		}
	})

	t.Run("a dismissed approval is no approval", func(t *testing.T) {
		st := stateWith(
			Review{Event: ReviewApproved, Author: "lens-min", CommitID: "head-1", SubmittedAt: testTime, Dismissed: true},
			at("lens-maint", ReviewApproved, "head-1", 2),
			at("lens-sec", ReviewApproved, "head-1", 3),
		)
		d := Decide(prEvent(EventReconcile, ""), st, nil)
		if d.Action != ActionReview || len(d.Lenses) != 1 || d.Lenses[0].Lens != "lens-min" {
			t.Fatalf("decision = %+v, want only the dismissed lens re-dispatched", d)
		}
	})

	t.Run("all approved: merge-or-wait decides, the fan-out holds off", func(t *testing.T) {
		st := stateWith(
			at("lens-min", ReviewApproved, "head-1", 1),
			at("lens-maint", ReviewApproved, "head-1", 2),
			at("lens-sec", ReviewApproved, "head-1", 3),
		)
		d := Decide(prEvent(EventPRReviewed, "lens-sec"), st, nil)
		if d.Action != ActionMergeOrWait {
			t.Fatalf("decision = %+v, want merge-or-wait once every lens approves at head", d)
		}
	})

	t.Run("fix-feedback waits for every lens and names the outstanding", func(t *testing.T) {
		// lens-min rejected, lens-maint approved, lens-sec silent:
		// the round is unfinished, so no fix dispatches yet and the
		// hold-off names who still owes a report.
		st := stateWith(
			at("lens-min", ReviewChangesRequested, "head-1", 1),
			at("lens-maint", ReviewApproved, "head-1", 2),
		)
		d := Decide(prEvent(EventPRReviewed, "lens-maint"), st, lensStandingWatermark(st, "lens-maint"))
		// lens-min's report landed — a rejection is still a report — so
		// the round owes only lens-sec, and the rejection waits for the
		// review-following rows rather than for a second reading
		// (§forgejo/decisions/review-lenses, s-git/maitred#260).
		if d.Action != ActionReview || len(d.Lenses) != 1 || d.Lenses[0].Lens != "lens-sec" {
			t.Fatalf("decision = %+v, want the one lens still owing a report dispatched, not fix-feedback", d)
		}
		if strings.Contains(d.Reason, "fix") {
			t.Errorf("reason = %q, must not dispatch fix-feedback while the round is open", d.Reason)
		}
		// Once every lens has reported and the reports are not all
		// approvals, the fix fires.
		st.Reviews = append(st.Reviews, at("lens-sec", ReviewChangesRequested, "head-1", 3))
		d = Decide(prEvent(EventPRReviewed, "lens-sec"), st, lensWatermark("head-1", "lens-min", "lens-maint", "lens-sec"))
		if d.Action != ActionFixFeedback {
			t.Fatalf("decision = %+v, want fix-feedback once the round closed with rejections", d)
		}
		if !strings.Contains(d.Reason, "lens-min") || !strings.Contains(d.Reason, "lens-sec") {
			t.Errorf("reason = %q, want the lenses without an approval named", d.Reason)
		}
	})

	t.Run("a lens's own push does not re-fire that lens", func(t *testing.T) {
		st := stateWith(at("lens-min", ReviewApproved, "head-0", 1))
		d := Decide(prEvent(EventPRSynced, "lens-min"), st, nil)
		if d.Action != ActionReview {
			t.Fatalf("decision = %+v, want the fan-out", d)
		}
		for _, ld := range d.Lenses {
			if ld.Lens == "lens-min" {
				t.Errorf("the pushing lens was re-fired: %+v", d.Lenses)
			}
		}
		if len(d.Lenses) != 2 {
			t.Errorf("fan-out = %+v, want the other two lenses", d.Lenses)
		}
	})
}

// blockedTracker is the tracker's membership edge out of the root: the
// tracker stands by the order's own rule, so this edge is a standing edge
// that says nothing about whether a forest remains
// (§forgejo/decisions/forest-teardown, s-git/maitred#173).
func blockedTracker() Issue {
	return Issue{Number: 30, State: "open", Labels: []string{LabelOutcome}, Repository: "o/r"}
}

// TestDecide_TeardownSparesTheTrackerInCount pins the exclusion: the
// engine counts what the order can delete, and a tracker is never
// deleted — so a root whose only downstream edge reaches its tracker
// holds off on the event path and on the sweep, naming the state fact,
// while a root still blocking a work item dispatches on both paths
// (§forgejo/decisions/forest-teardown,
// §forgejo/reconciliation/the-state-is-the-watermark, s-git/maitred#173).
func TestDecide_TeardownSparesTheTrackerInCount(t *testing.T) {
	sweep := func(root *Issue, blocked []Issue, w *Watermark) Decision {
		return Decide(Event{Type: EventReconcile, Repo: "o/r", Kind: KindIssue, Number: root.Number},
			State{Issue: root, Blocked: blocked}, w)
	}

	t.Run("a root blocking only its tracker holds off on both paths", func(t *testing.T) {
		root := teardownRoot()
		d := Decide(issueEvent(EventIssueLabelsChanged), State{Issue: root, Blocked: []Issue{blockedTracker()}}, nil)
		if d.Action != "" {
			t.Errorf("event path dispatched %q (%s), want the hold-off", d.Action, d.Reason)
		}
		if !strings.Contains(d.Reason, LabelOutcome) {
			t.Errorf("reason = %q, want the spared tracker named", d.Reason)
		}
		w := &Watermark{Action: string(ActionTeardownForest), Revision: issueRevision(root)}
		sd := sweep(root, []Issue{blockedTracker()}, w)
		if sd.Action != "" {
			t.Errorf("sweep dispatched %q (%s), want the hold-off whatever the watermark", sd.Action, sd.Reason)
		}
		if strings.Contains(sd.Reason, "already dispatched") {
			t.Errorf("reason = %q, want the state fact, not a revision guard", sd.Reason)
		}
		if !strings.Contains(sd.Reason, LabelOutcome) {
			t.Errorf("reason = %q, want the spared tracker named", sd.Reason)
		}
	})

	t.Run("a root blocking a tracker and a work item still dispatches on both paths", func(t *testing.T) {
		root := teardownRoot()
		blocked := []Issue{blockedTracker(), {Number: 9, State: "open", Repository: "o/r"}}
		d := Decide(issueEvent(EventIssueLabelsChanged), State{Issue: root, Blocked: blocked}, nil)
		if d.Action != ActionTeardownForest {
			t.Errorf("event path action = %q, want %q (%s)", d.Action, ActionTeardownForest, d.Reason)
		}
		sd := sweep(root, blocked, nil)
		if sd.Action != ActionTeardownForest {
			t.Errorf("sweep action = %q, want %q (%s)", sd.Action, ActionTeardownForest, sd.Reason)
		}
	})

	// The `ideation` carve-out in isTracker is what makes a downstream
	// issue carrying both reserved labels a member the order would
	// delete rather than a tracker it spares — the graph the one-hop
	// membership rule invites, a root blocking another root
	// (§forgejo/decisions/forest-teardown, s-git/maitred#173).
	t.Run("a downstream issue carrying both reserved labels is a member, not a tracker", func(t *testing.T) {
		root := teardownRoot()
		blocked := []Issue{{Number: 12, State: "open", Labels: []string{LabelOutcome, LabelIdeation}, Repository: "o/r"}}
		d := Decide(issueEvent(EventIssueLabelsChanged), State{Issue: root, Blocked: blocked}, nil)
		if d.Action != ActionTeardownForest {
			t.Errorf("event path action = %q, want %q (%s)", d.Action, ActionTeardownForest, d.Reason)
		}
		sd := sweep(root, blocked, nil)
		if sd.Action != ActionTeardownForest {
			t.Errorf("sweep action = %q, want %q (%s)", sd.Action, ActionTeardownForest, sd.Reason)
		}
	})
}

// TestDecide_ApprovedPRWithoutMergeOptInHoldsOff: the
// agentic-auto-merge label on the delivered issue is a precondition of
// merge-or-wait on
// every path that can dispatch it — the review event, PR commented
// (which decides as the sweep's PR path) and the sweep's approved row
// (§forgejo/decisions/merge-gate). An
// approved, mergeable PR with no opt-in holds off, its reason naming
// the missing label and the connected issue; the labelled PR still
// dispatches, and the sync-set hold-off still sits ahead of this row
// whatever it decides (§forgejo/decisions/merge-gate,
// s-git/maitred#179).
func TestDecide_ApprovedPRWithoutMergeOptInHoldsOff(t *testing.T) {
	// The opt-in sits on the connected issue — the only seat the merge
	// rows read; a labelled pull request grants nothing
	// (s-git/maitred#228).
	state := func(optedIn bool) State {
		pr := openPR("abc")
		connected := connectedIssueOf(7)
		if optedIn {
			connected.Issue.Labels = append(connected.Issue.Labels, LabelAgenticAutoMerge)
			closesIssues(pr, "o/r#7")
		}
		return State{
			ReviewLenses:    testLenses,
			PR:              pr,
			Reviews:         []Review{review(ReviewApproved, "carol", testTime)},
			ConnectedIssues: []ConnectedIssue{connected},
		}
	}
	paths := []struct {
		name string
		ev   Event
	}{
		{"the review event", prEvent(EventPRReviewed, "carol")},
		{"the PR-commented event", prEvent(EventPRCommented, "alice")},
		{"the sweep's approved row", prEvent(EventReconcile, "maitred")},
	}
	for _, p := range paths {
		t.Run("no opt-in holds off on "+p.name, func(t *testing.T) {
			d := Decide(p.ev, state(false), nil)
			if !d.HoldOff() {
				t.Fatalf("decision = %+v, want a hold-off: an approved PR with no merge opt-in waits on a human", d)
			}
			if !strings.Contains(d.Reason, LabelAgenticAutoMerge) {
				t.Errorf("reason = %q, want it to name the missing opt-in label", d.Reason)
			}
			if !strings.Contains(d.Reason, "o/r#7") {
				t.Errorf("reason = %q, want it to name the connected issue", d.Reason)
			}
		})
		t.Run("the opt-in still dispatches on "+p.name, func(t *testing.T) {
			d := Decide(p.ev, state(true), nil)
			if d.Action != ActionMergeOrWait {
				t.Fatalf("decision = %+v, want merge-or-wait: the opted-in delivery is unchanged", d)
			}
		})
		t.Run("the pull request's own label waits on a human on "+p.name, func(t *testing.T) {
			s := state(false)
			s.PR.Labels = append(s.PR.Labels, LabelAgenticAutoMerge)
			d := Decide(p.ev, s, nil)
			if !d.HoldOff() {
				t.Fatalf("decision = %+v, want a hold-off: the pull request carries no seat (s-git/maitred#228)", d)
			}
			if !strings.Contains(d.Reason, LabelAgenticAutoMerge) {
				t.Errorf("reason = %q, want it to name the missing opt-in label", d.Reason)
			}
		})
	}
	t.Run("the sync-set hold-off sits ahead of the opt-in row", func(t *testing.T) {
		for _, p := range paths {
			s := state(false)
			s.ConnectedIssues = []ConnectedIssue{syncMemberConnected(7, 11)}
			d := Decide(p.ev, s, nil)
			if !d.HoldOff() {
				t.Fatalf("%s: decision = %+v, want the set's hold-off", p.name, d)
			}
			if !strings.Contains(d.Reason, "sync set") {
				t.Errorf("%s: reason = %q, want it to name the sync set, not this row", p.name, d.Reason)
			}
			if strings.Contains(d.Reason, LabelAgenticAutoMerge) {
				t.Errorf("%s: reason = %q, want the set's decision, not the missing opt-in", p.name, d.Reason)
			}
		}
	})
	t.Run("a PR connected to no issue names that in the hold-off", func(t *testing.T) {
		s := state(false)
		s.ConnectedIssues = nil
		d := Decide(prEvent(EventPRReviewed, "carol"), s, nil)
		if !d.HoldOff() {
			t.Fatalf("decision = %+v, want a hold-off", d)
		}
		if !strings.Contains(d.Reason, LabelAgenticAutoMerge) {
			t.Errorf("reason = %q, want it to name the missing opt-in label", d.Reason)
		}
		if !strings.Contains(d.Reason, "connected issues: none") {
			t.Errorf("reason = %q, want it to say the PR is connected to no issue", d.Reason)
		}
	})
}

// TestDecide_ReconcileImplementIsStateGoverned: the sweep's implement
// row dispatches revision notwithstanding — the state (open, unblocked,
// unlabelled, no connected PR) is the watermark, so an attempt that died
// before opening a connected pull request recovers on the next sweep
// instead of stranding at the revision the watermark records
// (§forgejo/reconciliation/the-state-is-the-watermark,
// §forgejo/decisions/actions).
func TestDecide_ReconcileImplementIsStateGoverned(t *testing.T) {
	w := &Watermark{Action: string(ActionImplement), Revision: testRev}
	d := Decide(issueEvent(EventReconcile), State{ReviewLenses: testLenses, Issue: openIssue()}, w)
	if !d.Dispatched || d.Action != ActionImplement {
		t.Fatalf("decision = %+v, want the sweep re-dispatching implement at the recorded revision", d)
	}
	if !d.StateGoverned {
		t.Errorf("decision = %+v, want the dispatch marked state-governed so the re-fire bound spaces it", d)
	}
	if strings.Contains(d.Reason, "already dispatched") {
		t.Errorf("reason = %q, want the state fact, not a revision-keyed hold-off", d.Reason)
	}
}

// TestDecide_IssuePathRowsPaceOnTheDeclaredDigest: the event path and
// the sweep ask one question and pace one way — the digest of the
// declaration's input set. A digest the watermark records dispatches
// state-governed, which is to say at the re-fire bound's pace; a digest
// it does not record — because a blocker edge moved, no delivery and no
// timestamp with it — dispatches as new information
// (§forgejo/reconciliation/the-state-is-the-watermark, s-git/maitred#259).
func TestDecide_IssuePathRowsPaceOnTheDeclaredDigest(t *testing.T) {
	st := State{ReviewLenses: testLenses, Issue: openIssue()}
	ev := issueEvent(EventIssueOpened)

	t.Run("the digest the watermark records re-fires state-governed", func(t *testing.T) {
		w := &Watermark{Action: string(ActionImplement), Revision: digestFor(ActionImplement, ev, st)}
		d := Decide(ev, st, w)
		if d.HoldOff() || d.Action != ActionImplement {
			t.Fatalf("decision = %+v, want the re-fire to dispatch", d)
		}
		if !d.StateGoverned {
			t.Errorf("decision = %+v, want the re-fire marked state-governed", d)
		}
		if !strings.Contains(d.Reason, "the re-fire bound") {
			t.Errorf("reason = %q, want it to name what paces the re-fire", d.Reason)
		}
	})

	t.Run("the sweep and an event give one answer for one state", func(t *testing.T) {
		// One question, one value, whichever path arrived: the sweep's
		// synthetic current-state event and a delivery holding the same
		// state and the same watermark decide alike — the same action or
		// the same hold-off, the same reason, and the same marking for
		// the pacing that follows
		// (§forgejo/reconciliation/the-state-is-the-watermark,
		// s-git/maitred#259).
		gate := &ForestDigestGate{RootRepo: "o/r", RootNumber: 7, Current: "forest", Stored: "forest"}
		cases := []struct {
			name  string
			state State
			event Event
			want  Action
		}{
			{"implement", st, issueEvent(EventIssueOpened), ActionImplement},
			{"decompose with a forest at rest", State{ReviewLenses: testLenses, Issue: ideationIssue(), ForestGate: gate}, issueEvent(EventIssueOpened), ActionDecompose},
			{"teardown-forest", State{ReviewLenses: testLenses, Issue: teardownRoot(), Blocked: []Issue{{Number: 8, State: "open", Repository: "o/r"}}}, issueEvent(EventIssueOpened), ActionTeardownForest},
		}
		for _, tc := range cases {
			recorded := &Watermark{Action: string(tc.want), Revision: digestFor(tc.want, tc.event, tc.state)}
			fromEvent := Decide(tc.event, tc.state, recorded)
			fromSweep := Decide(issueEvent(EventReconcile), tc.state, recorded)
			// The prose may name the delivery that asked; the answer,
			// and the marking that paces a re-fire of it, may not.
			if fromEvent.Action != fromSweep.Action ||
				fromEvent.StateGoverned != fromSweep.StateGoverned {
				t.Errorf("%s: event = %+v, sweep = %+v: one state answered two ways",
					tc.name, fromEvent, fromSweep)
			}
			if strings.HasPrefix(tc.name, "decompose with") {
				// The gate's own question comes first, and a forest at
				// rest answers it the same way on both paths
				// (§forgejo/decisions/actionable-state-digest).
				if !fromEvent.HoldOff() {
					t.Errorf("%s = %+v, want the digest gate's hold-off on both paths", tc.name, fromEvent)
				}
				continue
			}
			if fromEvent.HoldOff() || fromEvent.Action != tc.want {
				t.Errorf("%s = %+v, want the row re-firing at the digest the watermark records", tc.name, fromEvent)
			}
			if !fromEvent.StateGoverned {
				t.Errorf("%s = %+v, want the re-fire marked state-governed for the bound to pace", tc.name, fromEvent)
			}
		}
	})

	t.Run("a blocker edge move is a new digest on the event path", func(t *testing.T) {
		// The watermark records the digest the state carried while the
		// blocker stood open; the edge was then removed, which moves no
		// delivery and no updated_at. The row must dispatch rather than
		// be suppressed by a timestamp it no longer consults
		// (§forgejo/reconciliation/the-state-is-the-watermark).
		blocker := Issue{Number: 3, State: "open", Repository: "o/r"}
		at := digestFor(ActionImplement, ev, State{ReviewLenses: testLenses, Issue: openIssue(), Blockers: []Issue{blocker}})
		w := &Watermark{Action: string(ActionImplement), Revision: at}
		d := Decide(ev, st, w)
		if d.HoldOff() || d.Action != ActionImplement {
			t.Fatalf("decision = %+v, want the edge removal to dispatch implement", d)
		}
		if strings.Contains(d.Reason, "re-fire bound") {
			t.Errorf("reason = %q, want new information, not a paced re-fire", d.Reason)
		}
	})
}

// TestDecide_PRSyncedRebaseIsStateGoverned: an event at a head a dead
// rebase left unmoved dispatches again, marked state-governed — the same
// answer the sweep's row gives, its pace the re-fire bound's
// (§forgejo/reconciliation/the-state-is-the-watermark,
// s-git/maitred#260).
func TestDecide_PRSyncedRebaseIsStateGoverned(t *testing.T) {
	pr := openPR("abc")
	pr.Mergeable = false
	st := State{ReviewLenses: testLenses, PR: pr}
	d := Decide(prEvent(EventPRSynced, "alice"), st, standingWatermark(ActionRebase, st))
	if d.Action != ActionRebase {
		t.Fatalf("decision = %+v, want the rebase the state still calls for", d)
	}
	if !d.StateGoverned {
		t.Errorf("decision = %+v, want the dispatch marked state-governed so the bound spaces it", d)
	}
}

// TestDecide_ReassessGainsNoSweepRow: reassess stays an event-path
// action — the sweep's unlabelled-issue row is implement, whether or not
// the watermark records a reassess at this revision
// (§forgejo/decisions/actions). It is why the sweep's re-fetch reads no
// comments: no row on that path derives reassess's digest, and the sweep
// test that counts the call is TestReconcile_CatchesMissedIssueOpened
// (s-git/maitred#262).
func TestDecide_ReassessGainsNoSweepRow(t *testing.T) {
	w := &Watermark{Action: string(ActionReassess), Revision: testRev}
	d := Decide(issueEvent(EventReconcile), State{ReviewLenses: testLenses, Issue: openIssue()}, w)
	if d.Action == ActionReassess {
		t.Fatalf("decision = %+v, want the sweep to dispatch no reassess row", d)
	}
	if !d.Dispatched || d.Action != ActionImplement {
		t.Fatalf("decision = %+v, want implement on the sweep's unlabelled-issue row", d)
	}
}

// The digest gate fixtures (§forgejo/decisions/actionable-state-digest,
// s-git/maitred#209): the gate observation carries the forest's current
// digest and component sub-digests beside the stored ones, and a test
// names the components it wants to have moved.

func gateParts() map[string]string {
	return map[string]string{"root": "r1", "member": "m1", "tracker": "t1", "blocker": "b1", "comment": "c1"}
}

// digestGateObservation is the gate as re-fetch assembly hands it to the
// decision: stored at the base values, current with the named components
// moved. With no moved components the two digests agree.
func digestGateObservation(moved ...string) *ForestDigestGate {
	current, stored := gateParts(), gateParts()
	for _, component := range moved {
		current[component] = "moved-" + component
	}
	overall := "stored-digest"
	if len(moved) > 0 {
		overall = "current-digest"
	}
	return &ForestDigestGate{
		RootRepo:     "o/r",
		RootNumber:   3,
		Current:      overall,
		CurrentParts: current,
		Stored:       "stored-digest",
		StoredParts:  stored,
	}
}

// firstObservation is the gate over a forest the store has never seen.
func firstObservation() *ForestDigestGate {
	g := digestGateObservation()
	g.Stored = ""
	g.StoredParts = nil
	return g
}

// commissionedTrackerFixture is the sweep's commissioned tracker: open,
// carrying the outcome label, still blocked by an open member, its
// ideation gate closed (§forgejo/reconciliation/the-state-is-the-watermark).
func commissionedTrackerFixture() State {
	return State{
		ReviewLenses: testLenses,
		Issue:        trackerIssue(),
		Blockers: []Issue{
			{Number: 3, State: "closed", Repository: "o/r", Labels: []string{LabelIdeation}},
			{Number: 4, State: "open", Repository: "o/r"},
		},
	}
}

// TestDecide_DecomposeDigestGate_SweepRoot: the sweep's open-root row
// dispatches only when the forest's actionable-state digest moved, the
// reason naming which component moved; an unchanged digest dispatches
// nothing, and a row arriving with no observation holds off like any
// missing digest does (§forgejo/reconciliation/the-state-is-the-watermark,
// §forgejo/decisions/actionable-state-digest, s-git/maitred#209).
func TestDecide_DecomposeDigestGate_SweepRoot(t *testing.T) {
	t.Run("unchanged digest dispatches nothing", func(t *testing.T) {
		d := Decide(issueEvent(EventReconcile), State{ReviewLenses: testLenses, Issue: ideationIssue(), ForestGate: digestGateObservation()}, &Watermark{Action: string(ActionDecompose), Revision: testRev})
		if !d.HoldOff() {
			t.Fatalf("decision = %+v, want the hold-off the quiet forest earns", d)
		}
		if !strings.Contains(d.Reason, "digest is unchanged") {
			t.Errorf("reason = %q, want it to name the unchanged digest", d.Reason)
		}
	})
	t.Run("first observation dispatches", func(t *testing.T) {
		d := Decide(issueEvent(EventReconcile), State{ReviewLenses: testLenses, Issue: ideationIssue(), ForestGate: firstObservation()}, nil)
		if d.Action != ActionDecompose {
			t.Fatalf("decision = %+v, want decompose for a forest never observed", d)
		}
		if !strings.Contains(d.Reason, "observed for the first time") {
			t.Errorf("reason = %q, want it to name the first observation", d.Reason)
		}
	})
	t.Run("a moved blocker dispatches naming the component", func(t *testing.T) {
		d := Decide(issueEvent(EventReconcile), State{ReviewLenses: testLenses, Issue: ideationIssue(), ForestGate: digestGateObservation("blocker")}, &Watermark{Action: string(ActionDecompose), Revision: testRev})
		if d.Action != ActionDecompose {
			t.Fatalf("decision = %+v, want decompose: a blocker moved", d)
		}
		if !strings.Contains(d.Reason, "blocker") || strings.Contains(d.Reason, "comment") {
			t.Errorf("reason = %q, want it to name the blocker state alone as the component that moved", d.Reason)
		}
	})
	t.Run("several components moved are all named", func(t *testing.T) {
		d := Decide(issueEvent(EventReconcile), State{ReviewLenses: testLenses, Issue: ideationIssue(), ForestGate: digestGateObservation("root", "comment")}, nil)
		if d.Action != ActionDecompose {
			t.Fatalf("decision = %+v, want decompose", d)
		}
		for _, want := range []string{"root", "comment"} {
			if !strings.Contains(d.Reason, want) {
				t.Errorf("reason = %q, want it to name the %s component", d.Reason, want)
			}
		}
	})
	t.Run("a moved tracker dispatches naming the component", func(t *testing.T) {
		d := Decide(issueEvent(EventReconcile), State{ReviewLenses: testLenses, Issue: ideationIssue(), ForestGate: digestGateObservation("tracker")}, nil)
		if d.Action != ActionDecompose {
			t.Fatalf("decision = %+v, want decompose: a tracker closed", d)
		}
		if !strings.Contains(d.Reason, "tracker") {
			t.Errorf("reason = %q, want it to name the tracker component", d.Reason)
		}
	})
	t.Run("a stored slot with no parts dispatches naming no component", func(t *testing.T) {
		// The upgrade reading: a slot written by a build predating
		// the sub-digests (§forgejo/state/forest-digest) says the
		// digest moved and nothing more.
		g := digestGateObservation("root")
		g.StoredParts = nil
		d := Decide(issueEvent(EventReconcile), State{ReviewLenses: testLenses, Issue: ideationIssue(), ForestGate: g}, nil)
		if d.Action != ActionDecompose {
			t.Fatalf("decision = %+v, want decompose: the stored digest differs", d)
		}
		if !strings.Contains(d.Reason, "the digest as a whole") || strings.Contains(d.Reason, "root's state") {
			t.Errorf("reason = %q, want it to name no component beyond the digest itself", d.Reason)
		}
	})
	t.Run("no observation on a gated row holds off", func(t *testing.T) {
		// The pipeline always arms the sweep's gated rows; a row
		// arriving with no observation is a wiring fault, and it
		// holds off like any missing digest does.
		d := Decide(issueEvent(EventReconcile), State{ReviewLenses: testLenses, Issue: ideationIssue()}, nil)
		if !d.HoldOff() {
			t.Fatalf("decision = %+v, want the missing-observation hold-off", d)
		}
		if !strings.Contains(d.Reason, "no observation") {
			t.Errorf("reason = %q, want it to name the missing observation", d.Reason)
		}
	})
}

// landedForestFixture is a commissioned forest whose every member has
// closed: the tracker is open, its ideation gate is closed and nothing
// blocks it. The forest is still under curation — a forest's lifetime is
// its tracker's, not its blocker count — so its row is the gate's, and
// only when the gate says nothing has moved is the tracker ready to
// close (§forgejo/reconciliation/rows-that-re-fire-at-a-digest-they-
// cannot-move, s-git/maitred#279).
func landedForestFixture() State {
	return State{
		ReviewLenses: testLenses,
		Issue:        trackerIssue(),
		Blockers: []Issue{
			{Number: 3, State: "closed", Repository: "o/r", Labels: []string{LabelIdeation}},
			{Number: 4, State: "closed", Repository: "o/r"},
		},
	}
}

// closedRootBlockers are the blocker rows of a commissioned forest:
// gated by its root, the forest's read owed of the tracker it gates
// (§forgejo/decisions/transition-table, s-git/maitred#279,
// s-git/maitred#301).
func closedRootBlockers() []Issue {
	return []Issue{{Number: 3, State: "closed", Repository: "o/r", Labels: []string{LabelIdeation}}}
}

// TestDecide_DecomposeDigestGate_SweepTracker: the commissioned
// tracker's row consults the same gate — one forest, one answer
// (§forgejo/reconciliation/the-state-is-the-watermark, s-git/maitred#209).
func TestDecide_DecomposeDigestGate_SweepTracker(t *testing.T) {
	t.Run("unchanged digest dispatches nothing", func(t *testing.T) {
		st := commissionedTrackerFixture()
		st.ForestGate = digestGateObservation()
		d := Decide(issueEvent(EventReconcile), st, &Watermark{Action: string(ActionDecompose), Revision: testRev})
		if !d.HoldOff() {
			t.Fatalf("decision = %+v, want the hold-off the quiet forest earns", d)
		}
		if !strings.Contains(d.Reason, "digest is unchanged") {
			t.Errorf("reason = %q, want it to name the unchanged digest", d.Reason)
		}
	})
	t.Run("a moved member dispatches naming the component", func(t *testing.T) {
		st := commissionedTrackerFixture()
		st.ForestGate = digestGateObservation("member")
		d := Decide(issueEvent(EventReconcile), st, nil)
		if d.Action != ActionDecompose {
			t.Fatalf("decision = %+v, want decompose: a member moved", d)
		}
		if !strings.Contains(d.Reason, "member") {
			t.Errorf("reason = %q, want it to name the member component", d.Reason)
		}
	})
	t.Run("a fully unblocked tracker whose digest moved dispatches", func(t *testing.T) {
		// The blocker count is not an input to this decision: a forest
		// whose every member has closed is still under curation while
		// its tracker is open, and a moved digest is the state that
		// calls for the run (s-git/maitred#279).
		st := landedForestFixture()
		st.ForestGate = digestGateObservation("comment")
		d := Decide(issueEvent(EventReconcile), st, nil)
		if d.Action != ActionDecompose {
			t.Fatalf("decision = %+v, want decompose: the forest moved even though nothing blocks the tracker", d)
		}
		if !strings.Contains(d.Reason, "comment") {
			t.Errorf("reason = %q, want it to name the comment component", d.Reason)
		}
	})
	t.Run("a moved digest defers the close by one sweep", func(t *testing.T) {
		// Both rows are ready here, and decompose wins over wrap-up
		// (§forgejo/reconciliation/rows-that-re-fire-at-a-digest-they-cannot-move,
		// s-git/maitred#279).
		st := landedForestFixture()
		st.ForestGate = digestGateObservation("member")
		d := Decide(issueEvent(EventReconcile), st, nil)
		if d.Action != ActionDecompose {
			t.Fatalf("decision = %+v, want decompose over wrap-up", d)
		}
		// The dispatch refreshed the stored digest, so the next sweep
		// asks the same row of an unchanged forest and the close lands:
		// a forest on the verge of closing costs one sweep, never more
		// than one (§forgejo/reconciliation/rows-that-re-fire-at-a-digest-they-
		// cannot-move).
		st.ForestGate = digestGateObservation()
		d = Decide(issueEvent(EventReconcile), st, nil)
		if d.Action != ActionWrapUp {
			t.Fatalf("decision = %+v, want wrap-up the sweep after the digest moved", d)
		}
	})
	t.Run("a quiet fully unblocked tracker closes", func(t *testing.T) {
		// The gate's hold-off is the decompose row's answer, not a veto
		// over the rest of the tracker's rows: nothing moved, so the
		// forest's outcome has landed and the tracker closes.
		st := landedForestFixture()
		st.ForestGate = digestGateObservation()
		d := Decide(issueEvent(EventReconcile), st, nil)
		if d.Action != ActionWrapUp {
			t.Fatalf("decision = %+v, want wrap-up for a forest with nothing left to curate", d)
		}
	})
	t.Run("no observation on a gated row holds off", func(t *testing.T) {
		// The twin of the root row's wiring guard: re-fetch arms this
		// row too, so a tracker arriving with no observation is a
		// wiring fault, and it holds off like any missing digest does.
		d := Decide(issueEvent(EventReconcile), commissionedTrackerFixture(), nil)
		if !d.HoldOff() {
			t.Fatalf("decision = %+v, want the missing-observation hold-off", d)
		}
		if !strings.Contains(d.Reason, "no observation") {
			t.Errorf("reason = %q, want it to name the missing observation", d.Reason)
		}
	})
}

// TestDecide_DecomposeDigestGate_EventPath: the event path's decompose
// row consults the same gate wherever the gate is armed, so both paths
// give the same answer for this action — and the gate replaces the
// revision-keyed guard there, because an edge move changes the digest
// and no revision (§forgejo/reconciliation/the-state-is-the-watermark,
// s-git/maitred#209). Where the gate is unarmed — an event on a root
// whose kind labels conflict, an issue the sweep holds off as a
// conflict before any decompose row — the row is paced by the declared
// digest and the re-fire bound, one attempt per interval on every path.
func TestDecide_DecomposeDigestGate_EventPath(t *testing.T) {
	edited := func() *Issue {
		i := ideationIssue()
		i.UpdatedAt = testTime2
		return i
	}
	t.Run("an edit at a fresh revision with an unchanged digest holds off", func(t *testing.T) {
		st := State{ReviewLenses: testLenses, Issue: edited(), ForestGate: digestGateObservation()}
		d := Decide(issueEvent(EventIssueEdited), st, &Watermark{Action: string(ActionDecompose), Revision: testRev})
		if !d.HoldOff() {
			t.Fatalf("decision = %+v, want the gate's hold-off over the revision guard", d)
		}
		if strings.Contains(d.Reason, "already dispatched") {
			t.Errorf("reason = %q, want the digest's answer, not the watermark's", d.Reason)
		}
	})
	t.Run("an edit whose digest moved dispatches naming the root", func(t *testing.T) {
		st := State{ReviewLenses: testLenses, Issue: edited(), ForestGate: digestGateObservation("root")}
		d := Decide(issueEvent(EventIssueEdited), st, &Watermark{Action: string(ActionDecompose), Revision: testRev})
		if d.Action != ActionDecompose {
			t.Fatalf("decision = %+v, want decompose: the root's intent moved", d)
		}
		if !strings.Contains(d.Reason, "root") {
			t.Errorf("reason = %q, want it to name the root component", d.Reason)
		}
	})
	t.Run("a human comment whose digest moved names the comment", func(t *testing.T) {
		ev := Event{Type: EventIssueCommented, Repo: "o/r", Kind: KindIssue, Number: 7, Sender: "alice"}
		st := State{ReviewLenses: testLenses, Issue: edited(), DecomposerIdentity: "decomposer", ForestGate: digestGateObservation("comment")}
		d := Decide(ev, st, &Watermark{Action: string(ActionDecompose), Revision: testRev})
		if d.Action != ActionDecompose {
			t.Fatalf("decision = %+v, want decompose: a human comment moved the digest", d)
		}
		if !strings.Contains(d.Reason, "a comment by alice") || !strings.Contains(d.Reason, "comment") {
			t.Errorf("reason = %q, want it to name the comment's author and component", d.Reason)
		}
	})
	t.Run("the decomposer's own comment still holds off on authorship", func(t *testing.T) {
		ev := Event{Type: EventIssueCommented, Repo: "o/r", Kind: KindIssue, Number: 7, Sender: "decomposer"}
		st := State{ReviewLenses: testLenses, Issue: ideationIssue(), DecomposerIdentity: "decomposer", ForestGate: digestGateObservation("comment")}
		d := Decide(ev, st, nil)
		if !d.HoldOff() || !strings.Contains(d.Reason, "the decomposer identity decomposer") {
			t.Errorf("decision = %+v, want the authorship hold-off kept ahead of the gate", d)
		}
	})
	t.Run("a kind-conflicting root is paced by the re-fire bound", func(t *testing.T) {
		// The gate arms only where a gated row is reachable; the sweep
		// holds this issue off as a conflict before any decompose row,
		// so the event path's root row is the digest's alone — and the
		// bound's, since the row may not fall silent at a digest it
		// cannot move. The sweep's refusal of the same issue is
		// pre-existing routing, unchanged here.
		conflicted := labelledIssue(LabelIdeation, LabelSync)
		conflicted.Number = 7
		st := State{ReviewLenses: testLenses, Issue: conflicted}
		ev := issueEvent(EventIssueEdited)
		d := Decide(ev, st, nil)
		if d.Action != ActionDecompose || !strings.Contains(d.Reason, "the label makes the root") {
			t.Errorf("decision = %+v, want the unarmed row's dispatch", d)
		}
		// StateGoverned is the flag the bound reads: without it the row
		// would re-fire on every arrival rather than once per interval.
		if !d.StateGoverned {
			t.Errorf("decision = %+v, want a state-governed dispatch the re-fire bound spaces", d)
		}
		// A digest the watermark already records still dispatches — no
		// suppression returns to this row — and says who spaces it.
		d = Decide(ev, st, &Watermark{Action: string(ActionDecompose), Revision: digestFor(ActionDecompose, ev, st)})
		if d.Action != ActionDecompose {
			t.Errorf("decision = %+v, want the recorded digest to dispatch, paced rather than suppressed", d)
		}
		if !strings.Contains(d.Reason, "re-fire bound") {
			t.Errorf("reason = %q, want it to name the bound that paces the re-fire", d.Reason)
		}
	})
}

// TestDecide_DecomposeDigestGate_TrackerComment: a comment on a forest's
// other carrier asks that forest's gate on the event path. The tracker is
// where curation reports, wraps up and takes the operator's instructions,
// so what is said there is considered on arrival rather than one reconcile
// interval later — and the row is the sweep's tracker row read the same
// way, keyed to the forest's root, so one forest gets one answer whichever
// row asks (§forgejo/decisions/transition-table,
// §forgejo/decisions/actionable-state-digest,
// §forgejo/reconciliation/rows-that-re-fire-at-a-digest-they-cannot-move,
// s-git/maitred#280).
func TestDecide_DecomposeDigestGate_TrackerComment(t *testing.T) {
	commented := func(issue *Issue, gate *ForestDigestGate) State {
		st := State{
			ReviewLenses:       testLenses,
			Issue:              issue,
			DecomposerIdentity: "decomposer",
			Blockers: []Issue{
				{Number: 3, State: "closed", Repository: "o/r", Labels: []string{LabelIdeation}},
				{Number: 4, State: "open", Repository: "o/r"},
			},
		}
		st.ForestGate = gate
		return st
	}

	t.Run("a comment whose digest moved dispatches naming the component", func(t *testing.T) {
		d := Decide(issueEventBy(EventIssueCommented, "alice"), commented(trackerIssue(), digestGateObservation("comment")), nil)
		if d.Action != ActionDecompose {
			t.Fatalf("decision = %+v, want decompose: a comment on the tracker moved the forest", d)
		}
		if !strings.Contains(d.Reason, "comment") {
			t.Errorf("reason = %q, want it to name the component that moved", d.Reason)
		}
		if !strings.Contains(d.Reason, "tracker") {
			t.Errorf("reason = %q, want it to name the tracker whose row asked", d.Reason)
		}
	})

	t.Run("a comment whose digest is unchanged holds off naming the digest", func(t *testing.T) {
		d := Decide(issueEventBy(EventIssueCommented, "alice"), commented(trackerIssue(), digestGateObservation()), nil)
		if !d.HoldOff() {
			t.Fatalf("decision = %+v, want the hold-off the quiet forest earns", d)
		}
		if !strings.Contains(d.Reason, "digest is unchanged") {
			t.Errorf("reason = %q, want it to name the unchanged digest", d.Reason)
		}
		if strings.Contains(d.Reason, "already dispatched") {
			t.Errorf("reason = %q, want the digest's answer, not the watermark's", d.Reason)
		}
	})

	t.Run("the decomposer's own comment dispatches nothing", func(t *testing.T) {
		// The author guard is the carriers' shared loop prevention: the
		// decomposition's own words fold no fact, and a row that fired on
		// them would re-ask the forest for as long as the thread stands
		// (§forgejo/decisions/loop-prevention, s-git/maitred#280).
		d := Decide(issueEventBy(EventIssueCommented, "decomposer"), commented(trackerIssue(), digestGateObservation("comment")), nil)
		if !d.HoldOff() {
			t.Fatalf("decision = %+v, want the authorship hold-off ahead of the gate", d)
		}
		if !strings.Contains(d.Reason, "the decomposer identity decomposer") {
			t.Errorf("reason = %q, want it to name the authorship it read", d.Reason)
		}
	})

	t.Run("a comment with no composer declared fails closed", func(t *testing.T) {
		// The root's row keeps the inert reading an unset identity has
		// always carried; the tracker's row does not, because the tracker
		// is the carrier the decomposition reports on and an unset
		// declaration leaves the fold counting its own report — the loop
		// the guard exists to break, closing in one hop
		// (§forgejo/config/decomposer-identity,
		// §forgejo/decisions/loop-prevention, s-git/maitred#280).
		st := commented(trackerIssue(), digestGateObservation("comment"))
		st.DecomposerIdentity = ""
		d := Decide(issueEventBy(EventIssueCommented, "alice"), st, nil)
		if !d.HoldOff() {
			t.Fatalf("decision = %+v, want the hold-off of an unguarded authorship on the reporting carrier", d)
		}
		if !strings.Contains(d.Reason, "no decomposer identity is declared") {
			t.Errorf("reason = %q, want it to name the undeclared identity behind the fail-closed", d.Reason)
		}
		root := commented(ideationIssue(), digestGateObservation("comment"))
		root.DecomposerIdentity = ""
		if got := Decide(issueEventBy(EventIssueCommented, "alice"), root, nil); got.HoldOff() || got.Action != ActionDecompose {
			t.Errorf("root decision = %+v, want the root's row to keep its documented inert reading of an unset identity", got)
		}
	})

	t.Run("a tracker claiming the sync kind is no carrier's row", func(t *testing.T) {
		// The routing clause's sync carve-out is load-bearing: a tracker
		// claiming both kinds would otherwise reach the forest's row from
		// a comment while the sweep holds the same issue off as a kind
		// conflict before any decompose row — one state, two answers
		// (§forgejo/decisions/sync-set, §forgejo/decisions/transition-table,
		// s-git/maitred#280).
		st := commented(labelledIssue(LabelOutcome, LabelSync), digestGateObservation("comment"))
		d := Decide(issueEventBy(EventIssueCommented, "alice"), st, nil)
		if d.Action == ActionDecompose || !d.HoldOff() {
			t.Fatalf("decision = %+v, want the kind conflict's hold-off, not the forest's row", d)
		}
		if !strings.Contains(d.Reason, "never a reassess candidate") {
			t.Errorf("reason = %q, want the label hold-off the sweep's conflict reads the same way", d.Reason)
		}
	})

	t.Run("a tracker carrying forest-seeding is the forest's row", func(t *testing.T) {
		// The seeding gate holds `implement` and `reassess` off and says
		// nothing of `decompose`; the carrier's comment row the seeding
		// label never gated stays the forest's own
		// (§forgejo/decisions/commissioning, s-git/maitred#125,
		// s-git/maitred#280 — the claim this case pins).
		st := commented(labelledIssue(LabelOutcome, LabelForestSeeding), digestGateObservation("comment"))
		d := Decide(issueEventBy(EventIssueCommented, "alice"), st, nil)
		if d.Action != ActionDecompose {
			t.Fatalf("decision = %+v, want the forest's row, not the seeding hold-off", d)
		}
	})

	// underStandingRoot is the same carrier under a root that has not
	// closed: the forest is being brainstormed still, and the tracker is
	// the object the operator is writing on.
	underStandingRoot := func(moved ...string) State {
		st := commented(trackerIssue(), digestGateObservation(moved...))
		st.Blockers = []Issue{{Number: 3, State: "open", Repository: "o/r", Labels: []string{LabelIdeation}}}
		return st
	}

	t.Run("a tracker whose root still stands asks the same gate", func(t *testing.T) {
		// The tracker is a carrier whatever the standing of its root, so
		// the operator's words on the object that carries the reports ask
		// the gate the root's row asks rather than waiting a sweep: one
		// forest, one answer, whichever carrier is written on
		// (§forgejo/decisions/transition-table, s-git/maitred#319).
		d := Decide(issueEventBy(EventIssueCommented, "alice"), underStandingRoot("comment"), nil)
		if d.HoldOff() || d.Action != ActionDecompose {
			t.Fatalf("decision = %+v, want the forest's own row, not a hold-off naming the root's row", d)
		}
		if !strings.Contains(d.Reason, "a comment authored outside the engine") {
			t.Errorf("reason = %q, want it to name the component of the forest's state that moved", d.Reason)
		}
		if strings.Contains(d.Reason, "still open") {
			t.Errorf("reason = %q, want no hold-off naming the standing root", d.Reason)
		}
	})

	t.Run("a standing root takes nothing the carrier's row suppresses", func(t *testing.T) {
		// The three suppressions this row earns with its root closed it
		// earns with its root open: an unmoved digest, the guard's
		// authorship, and — with no composer declared — the fail-closed on
		// the carrier a run reports on (s-git/maitred#319).
		if d := Decide(issueEventBy(EventIssueCommented, "alice"), underStandingRoot(), nil); !d.HoldOff() || !strings.Contains(d.Reason, "digest is unchanged") {
			t.Errorf("decision = %+v, want the unchanged digest's hold-off with the root standing", d)
		}
		if d := Decide(issueEventBy(EventIssueCommented, "decomposer"), underStandingRoot("comment"), nil); !d.HoldOff() || !strings.Contains(d.Reason, "the decomposer identity decomposer") {
			t.Errorf("decision = %+v, want the authorship hold-off with the root standing", d)
		}
		unguarded := underStandingRoot("comment")
		unguarded.DecomposerIdentity = ""
		if d := Decide(issueEventBy(EventIssueCommented, "alice"), unguarded, nil); !d.HoldOff() || !strings.Contains(d.Reason, "no decomposer identity is declared") {
			t.Errorf("decision = %+v, want the fail-closed on the reporting carrier with the root standing", d)
		}
	})

	t.Run("a tracker gated by no root names that absence", func(t *testing.T) {
		st := commented(trackerIssue(), digestGateObservation("comment"))
		st.Blockers = nil
		d := Decide(issueEventBy(EventIssueCommented, "alice"), st, nil)
		if !d.HoldOff() {
			t.Fatalf("decision = %+v, want the hold-off naming no forest to fold", d)
		}
		if !strings.Contains(d.Reason, "gated by no") {
			t.Errorf("reason = %q, want it to name the absent ideation gate", d.Reason)
		}
	})

	t.Run("a comment on a closed carrier holds off as it does today", func(t *testing.T) {
		issue := trackerIssue()
		issue.State = "closed"
		d := Decide(issueEventBy(EventIssueCommented, "alice"), commented(issue, nil), nil)
		if !d.HoldOff() {
			t.Fatalf("decision = %+v, want a closed carrier to ask nothing of the forest", d)
		}
		if !strings.Contains(d.Reason, "not open") {
			t.Errorf("reason = %q, want the state hold-off the closed carrier earns", d.Reason)
		}
	})

	t.Run("a tracker under a teardown order is decided as any other tracker", func(t *testing.T) {
		// The order modifies the root's row, so it retires nothing here and
		// takes no row of its own either (§forgejo/decisions/forest-teardown).
		issue := labelledIssue(LabelOutcome, LabelTeardownForest)
		d := Decide(issueEventBy(EventIssueCommented, "alice"), commented(issue, digestGateObservation("comment")), nil)
		if d.Action != ActionDecompose {
			t.Fatalf("decision = %+v, want the tracker's own row, not the teardown's", d)
		}
	})

	t.Run("an edit on a tracker is no carrier's row", func(t *testing.T) {
		// Immediacy belongs to the comment: the forest's carriers answer
		// the gate. An edit asks the forest-review row instead of the
		// carrier's — and with no reviewer identity declared that row is
		// inert, its hold-off naming the undeclared key rather than
		// dispatching under a guessed login
		// (§forgejo/decisions/transition-table, s-git/maitred#301).
		d := Decide(issueEvent(EventIssueEdited), commented(trackerIssue(), digestGateObservation("comment")), nil)
		if !d.HoldOff() {
			t.Fatalf("decision = %+v, want the inert review row's hold-off an edit still earns", d)
		}
		if !strings.Contains(d.Reason, "forest reviewer identity") {
			t.Errorf("reason = %q, want the inert row to name the undeclared identity", d.Reason)
		}
	})

	t.Run("a comment on a member stays reassess alone", func(t *testing.T) {
		// The member's thread is the engine's noisiest path: it folds as a
		// fact the next sweep collects and asks no gate of its own
		// (§forgejo/decisions/transition-table, s-git/maitred#280).
		st := State{ReviewLenses: testLenses, Issue: openIssue()}
		d := Decide(issueEventBy(EventIssueCommented, "alice"), st, nil)
		if d.HoldOff() || d.Action != ActionReassess {
			t.Fatalf("decision = %+v, want reassess alone for a member's thread", d)
		}
	})
}

// TestDecide_DigestVocabulary pins the two digest wordings the decision
// log speaks: an unchanged digest reads as inputs unchanged — never as
// something the engine has already dispatched, which a state relation
// it has merely never seen move is not — and a dispatch states the
// digest it moved to, the value the watermark now records
// (§forgejo/observability/the-decision-log, s-git/maitred#261).
func TestDecide_DigestVocabulary(t *testing.T) {
	t.Run("an unchanged digest reads as inputs unchanged", func(t *testing.T) {
		set := syncIssueFixture(7)
		members := []SyncMember{syncMemberFixture(4, 40), closedSyncMemberFixture(5)}
		d := Decide(issueEvent(EventReconcile), State{ReviewLenses: testLenses, Issue: set, SyncMembers: members},
			&Watermark{Action: string(ActionSync), Revision: setDigest(set, members...)})
		if !d.HoldOff() {
			t.Fatalf("expected hold-off, got dispatch of %q", d.Action)
		}
		if !strings.Contains(d.Reason, "inputs unchanged") {
			t.Errorf("reason = %q, want it stated as inputs unchanged", d.Reason)
		}
		if strings.Contains(d.Reason, "already dispatched") {
			t.Errorf("reason = %q, want no already-dispatched wording for a state relation", d.Reason)
		}
	})
	t.Run("a state-governed re-fire reads as inputs unchanged", func(t *testing.T) {
		tracker := trackerIssue()
		st := State{ReviewLenses: testLenses, Issue: tracker}
		d := Decide(issueEvent(EventReconcile), st, &Watermark{Action: string(ActionWrapUp), Revision: digestFor(ActionWrapUp, issueEvent(EventReconcile), st)})
		if !d.Dispatched || d.Action != ActionWrapUp {
			t.Fatalf("decide dispatched %q (reason %q), want the state-governed re-fire", d.Action, d.Reason)
		}
		if !strings.Contains(d.Reason, "inputs unchanged") {
			t.Errorf("reason = %q, want it stated as inputs unchanged", d.Reason)
		}
	})
	t.Run("a dispatch names the digest it moved to", func(t *testing.T) {
		tracker := trackerIssue()
		d := Decide(issueEvent(EventReconcile), State{ReviewLenses: testLenses, Issue: tracker},
			&Watermark{Action: string(ActionWrapUp), Revision: "a digest the state has since moved past"})
		if !d.Dispatched {
			t.Fatalf("decide held off: %q", d.Reason)
		}
		if !strings.Contains(d.Reason, "inputs moved to digest ") {
			t.Errorf("reason = %q, want the digest the inputs moved to, stated as facts", d.Reason)
		}
	})
	t.Run("a first dispatch names no move it cannot see", func(t *testing.T) {
		tracker := trackerIssue()
		d := Decide(issueEvent(EventReconcile), State{ReviewLenses: testLenses, Issue: tracker}, nil)
		if !d.Dispatched {
			t.Fatalf("decide held off: %q", d.Reason)
		}
		if strings.Contains(d.Reason, "moved to") || strings.Contains(d.Reason, "inputs unchanged") {
			t.Errorf("reason = %q, want no claim about a digest the engine has never observed", d.Reason)
		}
	})
}

// declinedGate is a digest gate the engine armed and then left off, as
// forestGate hands one back when the gating root's repository carries no
// maitred role (§forgejo/webhook/repository-roles).
func declinedGate(rootRepo string, rootNumber int) *ForestDigestGate {
	return &ForestDigestGate{
		RootRepo:   rootRepo,
		RootNumber: rootNumber,
		Declined:   fmt.Sprintf("no maitred role names %s", forestRef(rootRepo, rootNumber)),
	}
}

// TestDecide_PRMerged_StatesTheFetchedState: the merged PR's defensive
// branch is where a PR the forge says is not merged lands, and the
// re-fetch read the PR's state to get here — so the hold-off states that
// state rather than asserting a closed one the branch never read
// (§forgejo/observability/the-decision-log, s-git/maitred#261).
func TestDecide_PRMerged_StatesTheFetchedState(t *testing.T) {
	d := Decide(prEvent(EventPRMerged, "alice"), State{ReviewLenses: testLenses, PR: openPR("abc")}, nil)
	if d.Dispatched {
		t.Fatalf("decision = %+v, want the hold-off a merge the re-fetch did not find", d)
	}
	if !strings.Contains(d.Reason, `PR 9 is "open", not merged`) {
		t.Errorf("hold-off = %q, want the state the re-fetch read", d.Reason)
	}
}

// TestDecide_TriggerReviewSuppressionNamesTheDigest puts the fan-out's
// suppressed note beside the other seats meeting an unchanged digest, so
// the vocabulary §forgejo/decisions/reconciliation promises has one
// owner across all of them rather than one literal per row
// (§forgejo/decisions/label-triggered-review,
// §forgejo/observability/the-decision-log, s-git/maitred#261).
func TestDecide_TriggerReviewSuppressionNamesTheDigest(t *testing.T) {
	pr := labelledPR("abc", LabelTriggerReview)
	reviews := []Review{review(ReviewApproved, "carol", testTime)}
	st := State{ReviewLenses: testLenses, PR: pr, Reviews: reviews}
	d := Decide(prEvent(EventPRSynced, "alice"), st, lensWatermark(lensDigest(pr, reviews, testLenses, "carol"), "carol"))
	if d.Dispatched {
		t.Fatalf("decision = %+v, want the label merely present to suppress the lens", d)
	}
	if !strings.Contains(d.Reason, "inputs unchanged at digest ") {
		t.Errorf("hold-off = %q, want the suppressed lens to quote the digest the request arrived at", d.Reason)
	}
}

// approvedTracker adds the reviewer's verdict label to an issue — the
// stable state §forgejo/decisions/transition-table holds quiet until
// something moves (s-git/maitred#301).
func approvedTracker(issue *Issue) *Issue {
	issue.Labels = append(issue.Labels, LabelApprovedForest)
	return issue
}

// TestDecide_ForestReviewRows: a forest whose tracker carries neither
// verdict label is owed a forest review — its root open or closed, the
// row arriving from the sweep or from an event — and the dispatch names
// the review and the identity it goes out under. Once a verdict label
// stands the forest is quiet, and the read is owed again when a touch
// clears it; a config that declares no reviewer identity leaves the row
// inert (s-git/maitred#301, s-git/maitred#309).
func TestDecide_ForestReviewRows(t *testing.T) {
	quietCommissionedTracker := func() State {
		st := commissionedTrackerFixture()
		st.ForestGate = digestGateObservation()
		st.ForestReviewerIdentity = "forest-reviewer"
		return st
	}

	t.Run("the sweep's commissioned tracker carrying no verdict is owed a review", func(t *testing.T) {
		d := Decide(issueEvent(EventReconcile), quietCommissionedTracker(), nil)
		if d.Action != ActionForestReview {
			t.Fatalf("decision = %+v, want the forest review a quiet unread tracker is owed", d)
		}
		if !strings.Contains(d.Reason, LabelApprovedForest) || !strings.Contains(d.Reason, "forest-reviewer") {
			t.Errorf("reason = %q, want it to name the missing verdict and the identity dispatched under", d.Reason)
		}
	})

	t.Run("an uncommissioned forest carrying no verdict is reviewed while its root stands open", func(t *testing.T) {
		st := commissionedTrackerFixture()
		st.Blockers = []Issue{
			{Number: 3, State: "open", Repository: "o/r", Labels: []string{LabelIdeation}},
			{Number: 4, State: "open", Repository: "o/r"},
		}
		st.ForestReviewerIdentity = "forest-reviewer"
		d := Decide(issueEvent(EventReconcile), st, nil)
		if d.Action != ActionForestReview {
			t.Fatalf("decision = %+v, want the review owed whatever the root's own state", d)
		}
	})

	t.Run("a tracker carrying no verdict and ready for wrap-up is reviewed before it closes", func(t *testing.T) {
		st := landedForestFixture()
		st.ForestGate = digestGateObservation()
		st.ForestReviewerIdentity = "forest-reviewer"
		d := Decide(issueEvent(EventReconcile), st, nil)
		if d.Action != ActionForestReview {
			t.Fatalf("decision = %+v, want the review row to ask before the close of a forest never reviewed", d)
		}
	})

	t.Run("an approved tracker is quiet, and owed again once the verdict goes", func(t *testing.T) {
		st := quietCommissionedTracker()
		approvedTracker(st.Issue)
		if d := Decide(issueEvent(EventReconcile), st, nil); d.Action == ActionForestReview || !d.HoldOff() {
			t.Fatalf("decision = %+v, want the stable state an approved forest holds", d)
		}
		// A tracker carrying neither verdict label is owed the read
		// again — the fixture before the verdict is that state, and the
		// sweep asked it from eight lines above (s-git/maitred#301).
		if d := Decide(issueEvent(EventReconcile), quietCommissionedTracker(), nil); d.Action != ActionForestReview {
			t.Fatalf("decision = %+v, want the review owed again once the verdict is cleared", d)
		}
	})

	t.Run("the sweep's close lands with the verdict", func(t *testing.T) {
		// The same fully unblocked tracker standing under the verdict
		// asks wrap-up: the close the review deferred is pinned by the
		// same row that fell silent (s-git/maitred#301).
		st := landedForestFixture()
		approvedTracker(st.Issue)
		st.ForestReviewerIdentity = "forest-reviewer"
		if d := Decide(issueEvent(EventReconcile), st, nil); d.Action != ActionWrapUp {
			t.Fatalf("decision = %+v, want the deferred close to land with the verdict", d)
		}
	})

	t.Run("a tracker gated by no root owes no read and closes as before", func(t *testing.T) {
		// The read is owed of a forest, and a tracker gated by no root
		// tracks none: the close #279 guarantees lands where it always
		// landed, and a relabel there asks the rows beside it, not the
		// review (s-git/maitred#279, s-git/maitred#301).
		st := landedForestFixture()
		st.Blockers = nil
		st.ForestReviewerIdentity = "forest-reviewer"
		if d := Decide(issueEvent(EventReconcile), st, nil); d.Action != ActionWrapUp {
			t.Fatalf("decision = %+v, want the close a rootless tracker's sweep always landed", d)
		}
		if d := Decide(issueEvent(EventIssueLabelsChanged), st, nil); d.Dispatched {
			t.Fatalf("decision = %+v, want the rootless tracker's relabel answered by the rows beside it", d)
		}
	})

	t.Run("a forest mid-teardown carrying no verdict is owed the read as any other", func(t *testing.T) {
		// The order modifies the root's row and nothing else: the
		// tracker an ordered root gates is owed the read like any
		// other forest carrying no verdict label, and while the deletion runs it is
		// the root's own open edge that holds the close
		// (§forgejo/decisions/forest-teardown, s-git/maitred#301).
		ordered := func(state string) State {
			st := landedForestFixture()
			st.ForestGate = digestGateObservation()
			st.ForestReviewerIdentity = "forest-reviewer"
			st.Blockers[0].State = state
			st.Blockers[0].Labels = append(st.Blockers[0].Labels, LabelTeardownForest)
			return st
		}
		if d := Decide(issueEvent(EventReconcile), ordered("open"), nil); d.Action != ActionForestReview {
			t.Fatalf("decision = %+v, want the read an unread forest owes order or no order", d)
		}
		st := ordered("closed")
		if d := Decide(issueEvent(EventReconcile), st, nil); d.Action != ActionForestReview {
			t.Fatalf("decision = %+v, want a stale-labelled root's close to wait behind the read", d)
		}
		if d := Decide(issueEvent(EventIssueLabelsChanged), st, nil); d.Action != ActionForestReview {
			t.Fatalf("decision = %+v, want the ordered tracker's relabel to ask the same row", d)
		}
		// A tracker standing under the verdict is held off the read
		// under an order exactly as it is without one: the run the
		// rejection wakes answers, order or none (s-git/maitred#309).
		rejected := ordered("open")
		rejected.Issue.Labels = append(rejected.Issue.Labels, LabelUnapprovedForest)
		rejected.ForestGate = verdictGate()
		if d := Decide(issueEvent(EventReconcile), rejected, nil); d.Dispatched || d.Action == ActionForestReview {
			t.Fatalf("decision = %+v, want the ordered tracker's rejection held off the read, the root's row carrying the curation that answers it", d)
		}
	})

	t.Run("a label change asks the row event-driven", func(t *testing.T) {
		d := Decide(issueEvent(EventIssueLabelsChanged), quietCommissionedTracker(), nil)
		if d.Action != ActionForestReview {
			t.Fatalf("decision = %+v, want the same row and answer the sweep gives", d)
		}
	})

	t.Run("no declared reviewer identity leaves the row inert", func(t *testing.T) {
		st := quietCommissionedTracker()
		st.ForestReviewerIdentity = ""
		if d := Decide(issueEvent(EventReconcile), st, nil); d.Dispatched {
			t.Fatalf("decision = %+v, want the inert row of an undeclared identity", d)
		}
		d := Decide(issueEvent(EventIssueLabelsChanged), st, nil)
		if d.Dispatched {
			t.Fatalf("decision = %+v, want the inert row of an undeclared identity", d)
		}
		if !strings.Contains(d.Reason, "forest reviewer identity") {
			t.Errorf("reason = %q, want it to say the identity is undeclared", d.Reason)
		}
	})

	t.Run("the re-fire at an unchanged digest keeps asking until the verdict lands", func(t *testing.T) {
		st := quietCommissionedTracker()
		rev := digestFor(ActionForestReview, Event{}, st)
		d := Decide(issueEvent(EventReconcile), st, &Watermark{Action: string(ActionForestReview), Revision: rev})
		if d.Action != ActionForestReview || !d.StateGoverned {
			t.Fatalf("decision = %+v, want the state-governed re-fire: a review that went nowhere leaves the tracker exactly as it was", d)
		}
	})
}

// verdictGate is the digest gate as re-fetch assembly reports a forest
// standing under the reviewer's rejection: the actionable-state digest
// unchanged — a verdict label folds nowhere — and the verdict stated
// beside it (§forgejo/decisions/actionable-state-digest, s-git/maitred#302).
func verdictGate(moved ...string) *ForestDigestGate {
	g := digestGateObservation(moved...)
	g.Unapproved = true
	return g
}

// rejectedForestState is the sweep's commissioned tracker whose reviewer
// attached unapproved-forest to it: the forest's digest has not moved,
// because nothing but the verdict did
// (§forgejo/decisions/actionable-state-digest, s-git/maitred#302).
func rejectedForestState() State {
	st := commissionedTrackerFixture()
	st.ForestGate = verdictGate()
	st.ForestReviewerIdentity = "forest-reviewer"
	st.Issue.Labels = append(st.Issue.Labels, LabelUnapprovedForest)
	return st
}

// approvedForestState is the stable state: a commissioned tracker standing
// under approved-forest at a digest nothing has moved
// (§forgejo/decisions/transition-table, s-git/maitred#302).
func approvedForestState(moved ...string) State {
	st := commissionedTrackerFixture()
	st.ForestGate = digestGateObservation(moved...)
	st.ForestReviewerIdentity = "forest-reviewer"
	approvedTracker(st.Issue)
	return st
}

// TestDecide_DecomposeVerdict: the forest's review verdict decides what
// wakes curation. A tracker carrying unapproved-forest is dispatched for
// curation on the sweep at an unchanged digest — the root's row or the
// tracker's, whatever else the forest's state holds — the reason naming
// the verdict as what woke it; a forest standing under approved-forest
// wakes neither curation nor review until a folded fact moves; and the
// verdict's own movement wakes nothing, because no verdict label folds
// (§forgejo/decisions/actionable-state-digest, s-git/maitred#302).
func TestDecide_DecomposeVerdict(t *testing.T) {
	t.Run("the sweep's tracker is curated on the verdict at an unchanged digest", func(t *testing.T) {
		d := Decide(issueEvent(EventReconcile), rejectedForestState(), nil)
		if d.Action != ActionDecompose {
			t.Fatalf("decision = %+v, want the curation a rejected forest is owed", d)
		}
		if !strings.Contains(d.Reason, LabelUnapprovedForest) {
			t.Errorf("reason = %q, want it to name the verdict label as what woke the row", d.Reason)
		}
	})

	t.Run("the root's row is curated on its tracker's verdict", func(t *testing.T) {
		// A tracker exists from the first curation run, so a forest the
		// reviewer rejected while its root still stands is rejected
		// whatever way its root stands: the root's row carries that
		// curation, and the gate it consults read the tracker's verdict.
		st := State{ReviewLenses: testLenses, Issue: ideationIssue(), ForestGate: verdictGate()}
		d := Decide(issueEvent(EventReconcile), st, nil)
		if d.Action != ActionDecompose {
			t.Fatalf("decision = %+v, want the curation a rejected forest is owed under a standing root", d)
		}
		if !strings.Contains(d.Reason, LabelUnapprovedForest) {
			t.Errorf("reason = %q, want it to name the verdict label as what woke the row", d.Reason)
		}
	})

	t.Run("the verdict outranks the close it would otherwise land", func(t *testing.T) {
		// A forest whose every member has closed is ready to close, and
		// a forest the reviewer found wanting is not done: the curation
		// row asks first and the verdict is what makes it ready.
		st := landedForestFixture()
		st.ForestGate = verdictGate()
		st.ForestReviewerIdentity = "forest-reviewer"
		st.Issue.Labels = append(st.Issue.Labels, LabelUnapprovedForest)
		d := Decide(issueEvent(EventReconcile), st, nil)
		if d.Action != ActionDecompose {
			t.Fatalf("decision = %+v, want curation over the close a rejected forest cannot land", d)
		}
	})

	t.Run("a moved digest still dispatches on the components that moved", func(t *testing.T) {
		st := rejectedForestState()
		st.ForestGate = verdictGate("member")
		d := Decide(issueEvent(EventReconcile), st, nil)
		if d.Action != ActionDecompose {
			t.Fatalf("decision = %+v, want decompose: a member moved", d)
		}
		if !strings.Contains(d.Reason, "member") {
			t.Errorf("reason = %q, want the component that moved, which the verdict leg never replaces", d.Reason)
		}
	})

	t.Run("a forest at rest under the verdict dispatches neither row", func(t *testing.T) {
		st := approvedForestState()
		d := Decide(issueEvent(EventReconcile), st, nil)
		if d.Dispatched {
			t.Fatalf("decision = %+v, want the stable state an approved forest holds", d)
		}
		if d.Action == ActionDecompose || d.Action == ActionForestReview {
			t.Errorf("decision = %+v, want neither curation nor review from an approved, unmoved forest", d)
		}
	})

	t.Run("the same forest wakes curation when a folded fact moves", func(t *testing.T) {
		for _, moved := range []struct {
			component string
			fact      string
		}{{"comment", "a human comment"}, {"member", "a member's state or label"}} {
			st := approvedForestState(moved.component)
			d := Decide(issueEvent(EventReconcile), st, nil)
			if d.Action != ActionDecompose {
				t.Fatalf("decision = %+v, want curation once %s moved", d, moved.fact)
			}
		}
	})

	t.Run("attaching a verdict label dispatches no curation", func(t *testing.T) {
		// The reviewer's label is no folded fact, so the relabel that
		// carries the verdict asks the rows beside the curation row and
		// leaves that row where the digest left it.
		st := approvedForestState()
		d := Decide(issueEvent(EventIssueLabelsChanged), st, nil)
		if d.Action == ActionDecompose {
			t.Fatalf("decision = %+v, want no curation from a verdict label's arrival", d)
		}
		if d.Dispatched {
			t.Fatalf("decision = %+v, want attaching the verdict to a stable forest to dispatch nothing at all", d)
		}
	})

	t.Run("the verdict re-fire is paced by the bound", func(t *testing.T) {
		// A verdict the curation run cannot move leaves the row at a
		// revision it cannot move, which is the re-fire bound's to pace
		// rather than one dispatch per sweep
		// (§forgejo/reconciliation/rows-that-re-fire-at-a-digest-they-cannot-move).
		st := rejectedForestState()
		rev := digestFor(ActionDecompose, Event{}, st)
		d := Decide(issueEvent(EventReconcile), st, &Watermark{Action: string(ActionDecompose), Revision: rev})
		if d.Action != ActionDecompose {
			t.Fatalf("decision = %+v, want the re-fire a rejected forest re-asks", d)
		}
		// The clause that carries the information here is the quoted
		// half of the reason: this row's every dispatch is
		// state-governed, so that flag says nothing about whether the
		// re-fire sits at a revision the row cannot move.
		if !strings.Contains(d.Reason, "inputs unchanged at digest ") {
			t.Errorf("reason = %q, want the re-fire stated at the revision the row cannot move", d.Reason)
		}
		if !strings.Contains(d.Reason, LabelUnapprovedForest) {
			t.Errorf("reason = %q, want the re-fire to keep naming the verdict as what woke it", d.Reason)
		}
	})
}

// TestDecide_ForestReviewHeldOffByRejection: a tracker standing under
// unapproved-forest dispatches no forest review on either path — curation
// answers a rejection, so a forest nobody has changed since that verdict is
// never read twice — and the hold-off names the verdict label as what holds
// the read off. The close a rejection defers is deferred on curation, never
// on the read this hold-off forbids, and once the curation run that verdict
// woke has cleared both labels the read is owed again with no person in
// between (§forgejo/decisions/transition-table, s-git/maitred#309).
func TestDecide_ForestReviewHeldOffByRejection(t *testing.T) {
	t.Run("the sweep asks no read of a rejected forest at a standing root", func(t *testing.T) {
		// A rejection is answered by curation, not by a second read, and
		// the standing root no longer keeps that answer off the tracker's
		// own row: the carrier asks the same gate the root asks
		// (§forgejo/decisions/transition-table, s-git/maitred#319).
		st := rejectedForestState()
		st.Blockers[0].State = "open"
		d := Decide(issueEvent(EventReconcile), st, nil)
		if d.Action == ActionForestReview {
			t.Fatalf("decision = %+v, want no review of a forest the reviewer already declined", d)
		}
		if d.Action != ActionDecompose {
			t.Fatalf("decision = %+v, want curation as the answer to the rejection", d)
		}
		if !d.Dispatched {
			t.Fatalf("decision = %+v, want the carrier's own row dispatched whatever the standing of its root", d)
		}
	})

	t.Run("a rejected forest moved by a member is curated, not read twice", func(t *testing.T) {
		st := rejectedForestState()
		st.ForestGate = verdictGate("member")
		if d := Decide(issueEvent(EventReconcile), st, nil); d.Action != ActionDecompose {
			t.Fatalf("decision = %+v, want the curation the moved digest dispatches, not a second read", d)
		}
	})

	t.Run("a label change on a rejected tracker names the verdict as the hold-off", func(t *testing.T) {
		d := Decide(issueEvent(EventIssueLabelsChanged), rejectedForestState(), nil)
		if d.Action == ActionForestReview || d.Dispatched {
			t.Fatalf("decision = %+v, want the event path to hold the read off too", d)
		}
		if !strings.Contains(d.Reason, LabelUnapprovedForest) {
			t.Errorf("reason = %q, want it to name the verdict label as what holds the read off", d.Reason)
		}
	})

	t.Run("an edit of a rejected tracker asks no read", func(t *testing.T) {
		d := Decide(issueEvent(EventIssueEdited), rejectedForestState(), nil)
		if d.Action == ActionForestReview || d.Dispatched {
			t.Fatalf("decision = %+v, want the read held off of an edit of a declined forest", d)
		}
	})

	t.Run("the read stays off where the gate could not read the verdict", func(t *testing.T) {
		// The curation row cannot see the rejection of a forest no role
		// names, so it holds off naming the exclusion; the read is held
		// off all the same, because a second read of the graph that
		// rejection studied answers nothing either.
		st := rejectedForestState()
		st.ForestGate = &ForestDigestGate{RootRepo: "o/r", RootNumber: 3, Declined: "no maitred role names o/r#3"}
		for _, e := range []EventType{EventReconcile, EventIssueLabelsChanged} {
			if d := Decide(issueEvent(e), st, nil); d.Action == ActionForestReview || d.Dispatched {
				t.Fatalf("%s decision = %+v, want no read of a declined forest", e, d)
			}
		}
	})

	t.Run("a fully unblocked rejected forest at a readable gate is curated before it closes", func(t *testing.T) {
		// The state the cascade holds off on and the sweep must answer:
		// every member closed while the rejection stands — the curation
		// row reads the verdict, wins over the close, and the close
		// follows that run (s-git/maitred#309).
		st := rejectedForestState()
		st.Blockers[1].State = "closed"
		if d := Decide(issueEvent(EventReconcile), st, nil); d.Action != ActionDecompose {
			t.Fatalf("decision = %+v, want the curation the verdict wakes, not the close the unblocking offers", d)
		}
	})

	t.Run("a fully unblocked rejected forest at an unreadable gate closes naming the standing rejection", func(t *testing.T) {
		// Where no role names the forest, no curation run can be
		// commissioned, and a close that waited on one would wait
		// forever: the close lands, and its reason names the rejection
		// so the decision log records the veto as overridden, not
		// satisfied (s-git/maitred#309).
		st := rejectedForestState()
		st.Blockers[1].State = "closed"
		st.ForestGate = &ForestDigestGate{RootRepo: "o/r", RootNumber: 3, Declined: "no maitred role names o/r"}
		d := Decide(issueEvent(EventReconcile), st, nil)
		if d.Action != ActionWrapUp {
			t.Fatalf("decision = %+v, want the close that must not wait on a run that can never arrive", d)
		}
		if !strings.Contains(d.Reason, LabelUnapprovedForest) {
			t.Errorf("reason = %q, want it to name the rejection the close lands under", d.Reason)
		}
	})

	t.Run("the strip that clears the verdict owes the read again", func(t *testing.T) {
		// A curation report leaves the tracker carrying neither verdict
		// label, and the read is owed of that state on either path with
		// no person in between (s-git/maitred#309).
		cleared := rejectedForestState()
		cleared.ForestGate = digestGateObservation()
		cleared.Issue.Labels = trackerIssue().Labels
		for _, e := range []EventType{EventReconcile, EventIssueLabelsChanged} {
			if d := Decide(issueEvent(e), cleared, nil); d.Action != ActionForestReview {
				t.Fatalf("%s decision = %+v, want the read the clearing owes", e, d)
			}
		}
	})

	t.Run("an approval beside a rejection is the stable state", func(t *testing.T) {
		// The precedence the fold states beside the digest: a tracker
		// carrying both labels is a forest the reviewer read again while
		// the rejection still stood, so neither row asks
		// (§forgejo/decisions/actionable-state-digest, s-git/maitred#302).
		st := approvedForestState()
		st.Issue.Labels = append(st.Issue.Labels, LabelUnapprovedForest)
		if d := Decide(issueEvent(EventReconcile), st, nil); d.Dispatched {
			t.Fatalf("decision = %+v, want the stable state an approval holds", d)
		}
	})
}
