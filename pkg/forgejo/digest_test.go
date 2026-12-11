package forgejo

import (
	"errors"
	"io"
	"log/slog"
	"strings"
	"testing"
)

// Fixtures for the actionable-state digest tests
// (§forgejo/decisions/actionable-state-digest).
//
// The forest these tests fold: root #1 (ideation, built by digestRoot)
// blocks tracker #2 (outcome) and members #3 and #5; member #3 is
// blocked by in-forest blocker #4 and by cross-repo blocker #10; member
// #5 is blocked by #3. Comments live on the root, the tracker, and
// member #3.

const (
	digestEngine     = "engine-bot"
	digestDecomposer = "decomposer"
)

func digestIssue(repo string, number int, state string, labels ...string) Issue {
	return Issue{
		Number:     number,
		State:      state,
		Labels:     labels,
		UpdatedAt:  testTime,
		Repository: repo,
	}
}

// digestForest is the unchanged forest: digests of this fixture must
// agree wherever it is used, and each mutation test changes one fact
// from it.
func digestForest() *fakeAPI {
	f := newFakeAPI()
	// Every repository the fixture's edges reach holds a maitred role, so
	// the fold admits each of its rows: a blocking edge into a repository
	// no role names would otherwise empty the fold
	// (§forgejo/webhook/repository-roles, §forgejo/decisions/actionable-state-digest).
	f.repos = []Repository{testRepo("o/r"), testRepo("o/other")}
	tracker := digestIssue("o/r", 2, "open", LabelOutcome)
	tracker.Body = "current-state block, rewritten every run"
	member := digestIssue("o/r", 3, "open", LabelAgenticAutoMerge)
	member.Body = "member three's plan"
	blocker := digestIssue("o/r", 4, "closed")
	syncMember := digestIssue("o/r", 5, "open", LabelSync)
	outside := digestIssue("o/other", 10, "open")

	f.blocks[1] = []Issue{tracker, member, syncMember}
	f.deps[3] = []Issue{blocker, outside}
	f.deps[5] = []Issue{digestIssue("o/r", 3, "open")}
	f.comments = map[int][]Comment{
		1: {{Author: "operator", Body: "do it properly"}},
		2: {{Author: digestDecomposer, Body: "a clarifying reply"}},
		3: {{Author: digestEngine, Body: "a side-effect report"}},
	}
	return f
}

// digestRoot is the fixture forest's root. Every test that needs the
// root — whole or with one fact mutated — starts here, so a fixture
// change cannot half-land.
func digestRoot() Issue {
	root := digestIssue("o/r", 1, "open", LabelIdeation)
	root.Body = "the root's intent"
	return root
}

// digestFold is one test fold of a fixture forest: everything the fold
// reports — the digest, its component sub-digests and the reviewer's
// standing verdict beside them — and any error it reported.
func digestFold(t *testing.T, f *fakeAPI, root *Issue) (*forestObservation, error) {
	t.Helper()
	return digestScopeEngine(f).observeForest(root, digestEngine, digestDecomposer)
}

// digestObservation folds a fixture forest and hands back what the fold
// reports, failing the test over a read that went wrong.
func digestObservation(t *testing.T, f *fakeAPI) *forestObservation {
	t.Helper()
	root := digestRoot()
	obs, err := digestFold(t, f, &root)
	if err != nil {
		t.Fatalf("observeForest: %v", err)
	}
	return obs
}

// digestScopeEngine is the minimal engine a fixture fold needs: the digest
// pays the admission test the chart's readers pay, which it asks of the scope
// cache (§forgejo/webhook/repository-roles), so the cache is seeded from the
// fixture's own listing rather than left for the fold to list
// (§forgejo/webhook/the-scope-cache).
func digestScopeEngine(f *fakeAPI) *Engine {
	eng := NewEngine(f, nil, testConfig(), nil, slog.New(slog.NewTextHandler(io.Discard, nil)))
	eng.refreshScopeCache(f.repos)
	return eng
}

func digest(t *testing.T, f *fakeAPI) string {
	t.Helper()
	root := digestRoot()
	return digestOf(t, f, &root)
}

func digestOf(t *testing.T, f *fakeAPI, root *Issue) string {
	t.Helper()
	got, err := digestFold(t, f, root)
	if err != nil {
		t.Fatalf("observeForest: %v", err)
	}
	if len(got.digest) != 64 || strings.TrimLeft(got.digest, "0123456789abcdef") != "" {
		t.Fatalf("digest = %q, want a 64-hex-character SHA-256", got.digest)
	}
	return got.digest
}

func TestForestDigestDeterministic(t *testing.T) {
	first := digest(t, digestForest())
	second := digest(t, digestForest())
	if first != second {
		t.Errorf("digest moved across identical runs: %s vs %s", first, second)
	}
}

// TestForestDigestExcludedFacts pins the exclusions: every fact the
// engine rewrites each run — the tracker's body and updated_at — and
// every comment authored by the decomposer identity or the engine's own
// account must leave the digest byte-identical
// (§forgejo/decisions/actionable-state-digest).
func TestForestDigestExcludedFacts(t *testing.T) {
	base := digest(t, digestForest())
	t.Run("tracker body rewritten", func(t *testing.T) {
		f := digestForest()
		f.blocks[1][0].Body = "current-state block, restated"
		if got := digest(t, f); got != base {
			t.Errorf("tracker body moved the digest: %s vs %s", got, base)
		}
	})
	t.Run("tracker updated_at bumped", func(t *testing.T) {
		f := digestForest()
		f.blocks[1][0].UpdatedAt = testTime2
		if got := digest(t, f); got != base {
			t.Errorf("tracker updated_at moved the digest: %s vs %s", got, base)
		}
	})
	t.Run("decomposer comment added", func(t *testing.T) {
		f := digestForest()
		f.comments[2] = append(f.comments[2], Comment{Author: digestDecomposer, Body: "another reply"})
		f.comments[1] = append(f.comments[1], Comment{Author: digestDecomposer, Body: "a clarifying question"})
		if got := digest(t, f); got != base {
			t.Errorf("decomposer comment moved the digest: %s vs %s", got, base)
		}
	})
	t.Run("engine account comment added", func(t *testing.T) {
		f := digestForest()
		f.comments[3] = append(f.comments[3], Comment{Author: digestEngine, Body: "a report"})
		if got := digest(t, f); got != base {
			t.Errorf("engine-account comment moved the digest: %s vs %s", got, base)
		}
	})
	t.Run("member body edited", func(t *testing.T) {
		f := digestForest()
		f.blocks[1][1].Body = "member three's plan, restated"
		if got := digest(t, f); got != base {
			t.Errorf("member body moved the digest: %s vs %s", got, base)
		}
	})
}

// TestForestDigestVerdictLabels: the two verdict labels a forest reviewer
// leaves on its tracker fold nowhere, in either direction, because both
// roles move them — the reviewer attaching them and the curation run
// stripping them with every update — and either direction folded would
// wake one role out of the forest it had just answered. What the fold
// reports instead is the negative verdict's **presence**, stated beside
// the digest; the comment the reviewer posts alongside counts as the
// input any other author's comment is
// (§forgejo/decisions/actionable-state-digest, s-git/maitred#302).
func TestForestDigestVerdictLabels(t *testing.T) {
	base := digest(t, digestForest())
	t.Run("a verdict label's movement folds nowhere", func(t *testing.T) {
		// There is no axis here: the fold states no verdict, so a label
		// attached and a label stripped leave the same digest.
		for _, verdict := range []string{LabelApprovedForest, LabelUnapprovedForest} {
			f := digestForest()
			f.blocks[1][0].Labels = append(f.blocks[1][0].Labels, verdict)
			if got := digest(t, f); got != base {
				t.Errorf("moving %s on the tracker moved the digest: %s vs %s", verdict, got, base)
			}
		}
	})
	t.Run("a verdict attached with a comment moves the digest by the comment", func(t *testing.T) {
		withComment := digestForest()
		withComment.blocks[1][0].Labels = append(withComment.blocks[1][0].Labels, LabelApprovedForest)
		withComment.comments[2] = append(withComment.comments[2], Comment{Author: "reviewer", Body: "the forest omits the rollback"})
		if got := digest(t, withComment); got == base {
			t.Error("the reviewer's comment on the tracker folded nowhere: the verdict would be all the reviewer ever said that counted")
		}
	})
	t.Run("the fold reports a tracker standing unapproved", func(t *testing.T) {
		f := digestForest()
		f.blocks[1][0].Labels = append(f.blocks[1][0].Labels, LabelUnapprovedForest)
		obs := digestObservation(t, f)
		if !obs.unapproved {
			t.Error("a forest whose tracker carries unapproved-forest was reported as standing approved")
		}
		if obs.digest != base {
			t.Errorf("reporting the verdict moved the digest: %s vs %s", obs.digest, base)
		}
	})
	t.Run("a forest standing approved or under no verdict reports none", func(t *testing.T) {
		if digestObservation(t, digestForest()).unapproved {
			t.Error("a forest standing under no verdict reported the reviewer's rejection")
		}
		f := digestForest()
		f.blocks[1][0].Labels = append(f.blocks[1][0].Labels, LabelApprovedForest)
		if digestObservation(t, f).unapproved {
			t.Error("a forest standing under approved-forest reported the reviewer's rejection")
		}
	})
	t.Run("the verdict is a tracker's label", func(t *testing.T) {
		// The verdict is written on the tracker, so a member carrying it
		// says nothing of the reviewer's standing (§forgejo/decisions/transition-table).
		f := digestForest()
		f.blocks[1][1].Labels = append(f.blocks[1][1].Labels, LabelUnapprovedForest)
		if digestObservation(t, f).unapproved {
			t.Error("a verdict label carried by a member was reported as the forest's verdict")
		}
	})
	t.Run("a closed tracker states no verdict", func(t *testing.T) {
		// Every other reading of the verdict is of an open tracker, and
		// the row that could change one holds a closed tracker off, so a
		// rejection worn by a closed forest would pace the sweep with no
		// row left that could end it.
		f := digestForest()
		f.blocks[1][0].State = "closed"
		f.blocks[1][0].Labels = append(f.blocks[1][0].Labels, LabelUnapprovedForest)
		if digestObservation(t, f).unapproved {
			t.Error("a closed tracker carrying unapproved-forest was reported as the forest's verdict")
		}
	})
	t.Run("the approval outranks a rejection standing beside it", func(t *testing.T) {
		// A reviewer approving without stripping the rejection, or a human
		// labelling around the reviewer, leaves both verdicts on one
		// tracker; the stable state is the answer, as it is wherever the
		// approval is read (§forgejo/decisions/transition-table).
		f := digestForest()
		f.blocks[1][0].Labels = append(f.blocks[1][0].Labels, LabelUnapprovedForest, LabelApprovedForest)
		obs := digestObservation(t, f)
		if obs.unapproved {
			t.Error("a tracker carrying both verdicts was reported as standing rejected: the rejection outranked the approval that ends the forest's wait")
		}
		if obs.digest != base {
			t.Errorf("the two verdicts standing together moved the digest: %s vs %s", obs.digest, base)
		}
	})
	t.Run("the verdict is matched case-insensitively", func(t *testing.T) {
		f := digestForest()
		f.blocks[1][0].Labels = append(f.blocks[1][0].Labels, strings.ToUpper(LabelUnapprovedForest))
		if !digestObservation(t, f).unapproved {
			t.Error("a verdict label written another case was not the verdict")
		}
	})
}

// TestForestDigestTracksActionableFacts pins the inclusions: each fact a
// decompose re-run could act on must move the digest on its own
// (§forgejo/decisions/actionable-state-digest).
func TestForestDigestTracksActionableFacts(t *testing.T) {
	base := digest(t, digestForest())
	t.Run("blocker state flipped in forest", func(t *testing.T) {
		f := digestForest()
		f.deps[3][0].State = "open"
		if got := digest(t, f); got == base {
			t.Error("an in-forest blocker opening did not move the digest")
		}
	})
	t.Run("blocker state flipped outside forest", func(t *testing.T) {
		f := digestForest()
		f.deps[3][1].State = "closed"
		if got := digest(t, f); got == base {
			t.Error("a cross-repo blocker closing did not move the digest")
		}
	})
	t.Run("root state flipped", func(t *testing.T) {
		root := digestRoot()
		root.State = "closed"
		if got := digestOf(t, digestForest(), &root); got == base {
			t.Error("closing the root did not move the digest")
		}
	})
	t.Run("root body edited", func(t *testing.T) {
		root := digestRoot()
		root.Body = "the root's intent, restated"
		if got := digestOf(t, digestForest(), &root); got == base {
			t.Error("editing the root's body did not move the digest")
		}
	})
	t.Run("root label changed", func(t *testing.T) {
		root := digestRoot()
		root.Labels = append(root.Labels, LabelVIP)
		if got := digestOf(t, digestForest(), &root); got == base {
			t.Error("adding a label to the root did not move the digest")
		}
	})
	t.Run("member state flipped", func(t *testing.T) {
		f := digestForest()
		f.blocks[1][1].State = "closed"
		if got := digest(t, f); got == base {
			t.Error("closing a member did not move the digest")
		}
	})
	t.Run("member landing label moved", func(t *testing.T) {
		f := digestForest()
		f.blocks[1][1].Labels = []string{LabelAgenticSyncMerge}
		if got := digest(t, f); got == base {
			t.Error("moving a member's landing label did not move the digest")
		}
	})
	t.Run("member kind label gained", func(t *testing.T) {
		f := digestForest()
		f.blocks[1][1].Labels = append(f.blocks[1][1].Labels, LabelHumanTask)
		if got := digest(t, f); got == base {
			t.Error("a member becoming a human task did not move the digest")
		}
	})
	t.Run("member gained", func(t *testing.T) {
		f := digestForest()
		f.blocks[1] = append(f.blocks[1], digestIssue("o/r", 9, "open"))
		if got := digest(t, f); got == base {
			t.Error("gaining a member did not move the digest")
		}
	})
	t.Run("row labelled outcome and ideation folds as a member", func(t *testing.T) {
		// The digest reads "tracker" through isTracker, the one reading
		// the decision code applies, so a row carrying both labels — a
		// root to the order, decompose winning over wrap-up — keeps its
		// labels and its blockers folded rather than being spared as a
		// tracker (§forgejo/decisions/transition-table).
		withLanding := digestForest()
		withLanding.blocks[1] = append(withLanding.blocks[1],
			digestIssue("o/r", 6, "open", LabelOutcome, LabelIdeation, LabelAgenticAutoMerge))
		moved := digestForest()
		moved.blocks[1] = append(moved.blocks[1],
			digestIssue("o/r", 6, "open", LabelOutcome, LabelIdeation, LabelAgenticSyncMerge))
		if digest(t, withLanding) == digest(t, moved) {
			t.Error("moving the landing label of a row carrying both outcome and ideation did not move the digest")
		}
		if got := moved.callCount("IssueDependencies:r/6"); got != 1 {
			t.Errorf("a row carrying both labels was spared as a tracker: IssueDependencies:r/6 called %d times, want 1", got)
		}
	})
	t.Run("human comment added on root", func(t *testing.T) {
		f := digestForest()
		f.comments[1] = append(f.comments[1], Comment{Author: "operator", Body: "one more thing"})
		if got := digest(t, f); got == base {
			t.Error("a comment on the root did not move the digest")
		}
	})
	t.Run("human comment added on tracker", func(t *testing.T) {
		f := digestForest()
		f.comments[2] = append(f.comments[2], Comment{Author: "operator", Body: "hold this one"})
		if got := digest(t, f); got == base {
			t.Error("a comment on the tracker did not move the digest")
		}
	})
	t.Run("human comment added on member", func(t *testing.T) {
		f := digestForest()
		f.comments[3] = append(f.comments[3], Comment{Author: "operator", Body: "look here instead"})
		if got := digest(t, f); got == base {
			t.Error("a comment on a member did not move the digest")
		}
	})
	t.Run("identical comment added twice differs from once", func(t *testing.T) {
		f := digestForest()
		f.comments[1] = append(f.comments[1], Comment{Author: "operator", Body: "do it properly"})
		if got := digest(t, f); got == base {
			t.Error("a repeated human comment did not move the digest")
		}
	})
}

// TestForestDigestOrderInsensitive pins that the digest folds a set of
// facts, not a transcript: permuting the listings moves nothing
// (§forgejo/decisions/actionable-state-digest).
func TestForestDigestOrderInsensitive(t *testing.T) {
	base := digest(t, digestForest())
	t.Run("blocked listing reversed", func(t *testing.T) {
		f := digestForest()
		b := f.blocks[1]
		f.blocks[1] = []Issue{b[2], b[1], b[0]}
		if got := digest(t, f); got != base {
			t.Errorf("listing order moved the digest: %s vs %s", got, base)
		}
	})
	t.Run("member labels reordered", func(t *testing.T) {
		f := digestForest()
		f.blocks[1][1].Labels = []string{LabelAgenticAutoMerge, LabelVIP, "zzz"}
		got := digest(t, f)
		f2 := digestForest()
		f2.blocks[1][1].Labels = []string{"zzz", LabelVIP, LabelAgenticAutoMerge}
		if want := digest(t, f2); got != want {
			t.Errorf("label order moved the digest: %s vs %s", got, want)
		}
	})
	t.Run("comments reordered", func(t *testing.T) {
		f := digestForest()
		f.comments[1] = []Comment{
			{Author: "operator", Body: "do it properly"},
			{Author: "second", Body: "and again"},
		}
		got := digest(t, f)
		f2 := digestForest()
		f2.comments[1] = []Comment{
			{Author: "second", Body: "and again"},
			{Author: "operator", Body: "do it properly"},
		}
		if want := digest(t, f2); got != want {
			t.Errorf("comment order moved the digest: %s vs %s", got, want)
		}
	})
	t.Run("blocker listing reordered", func(t *testing.T) {
		f := digestForest()
		d := f.deps[3]
		f.deps[3] = []Issue{d[1], d[0]}
		if got := digest(t, f); got != base {
			t.Errorf("blocker order moved the digest: %s vs %s", got, base)
		}
	})
	t.Run("blocker shared by two members folds once", func(t *testing.T) {
		// The digest folds a blocker's state, not which member's dependency
		// listing names it, so blocker #4 appearing in member #5's listing
		// alongside member #3's adds no fact. Folding each dependency as it
		// comes would double the fact, and blocking-edge churn would then
		// move the digest with no state having moved — the false re-trigger
		// this feature exists to remove.
		shared := digestIssue("o/r", 4, "closed")
		namedByBoth := digestForest()
		namedByBoth.deps[5] = append(namedByBoth.deps[5], shared)
		if got := digest(t, namedByBoth); got != base {
			t.Errorf("a blocker named by a second member moved the digest: %s vs %s", got, base)
		}
		namedByOtherOnly := digestForest()
		namedByOtherOnly.deps[3] = []Issue{namedByOtherOnly.deps[3][1]}
		namedByOtherOnly.deps[5] = append(namedByOtherOnly.deps[5], shared)
		if got := digest(t, namedByOtherOnly); got != base {
			t.Errorf("which member names a shared blocker moved the digest: %s vs %s", got, base)
		}
	})
	t.Run("shared blocker's listings reordered", func(t *testing.T) {
		shared := digestIssue("o/r", 4, "closed")
		f := digestForest()
		f.deps[5] = append(f.deps[5], shared)
		d3, d5 := f.deps[3], f.deps[5]
		f.deps[3] = []Issue{d3[1], d3[0]}
		f.deps[5] = []Issue{d5[1], d5[0]}
		if got := digest(t, f); got != base {
			t.Errorf("order of the listings naming a shared blocker moved the digest: %s vs %s", got, base)
		}
	})
}

// TestForestDigestPaysTheAdmissionTest: the digest is the fourth reader of a
// forest's graph, and it pays the admission test the chart's three readers pay
// — the write, the gather and the carry (§forgejo/webhook/repository-roles,
// §forgejo/reconciliation/the-tracker-block). A row, a blocker or a comment the
// root's blocking edges reach in a repository no maitred role names folds
// nowhere: where an edge leaves the roles, the digest cannot decide on rows the
// drawing neither draws nor publishes (§forgejo/decisions/actionable-state-digest).
// The root's own repository is admitted by the walk that found it, so the
// sweep's commissioned-tracker gate — the one walk that starts at the tracker
// — tests the root before its fold reads anything of it.
func TestForestDigestPaysTheAdmissionTest(t *testing.T) {
	// restrictToRoles leaves one fixture repository standing — the fold's
	// baseline and its mutation differ by one fact and nothing else, so a
	// fact from outside the roles is the only thing that could move it.
	restrictToRoles := func(f *fakeAPI) {
		f.repos = []Repository{testRepo("o/r"), testRepoDisabled("o/other")}
	}
	t.Run("a blocker outside the roles moves nothing", func(t *testing.T) {
		f := digestForest()
		restrictToRoles(f)
		base := digest(t, f)
		f.deps[3][1].State = "closed" // o/other#10, in a repository no role names
		if got := digest(t, f); got != base {
			t.Errorf("a blocker in an unadmitted repository moved the digest: %s vs %s", got, base)
		}
	})
	t.Run("a row outside the roles folds nowhere", func(t *testing.T) {
		f := digestForest()
		restrictToRoles(f)
		base := digest(t, f)
		f.blocks[1] = append(f.blocks[1], digestIssue("o/other", 20, "open"))
		f.comments[20] = []Comment{{Author: "operator", Body: "a foreign comment"}}
		if got := digest(t, f); got != base {
			t.Errorf("a row in an unadmitted repository moved the digest: %s vs %s", got, base)
		}
		if got := f.callCount("Comments:other/20"); got != 0 {
			t.Errorf("the fold read an unadmitted row's comments %d times, want no read there at all", got)
		}
		if got := f.callCount("IssueDependencies:other/20"); got != 0 {
			t.Errorf("the fold read an unadmitted row's blockers %d times, want no read there at all", got)
		}
	})
	t.Run("an unknown scope is a failed read", func(t *testing.T) {
		f := digestForest()
		f.listReposErr = errors.New("boom")
		// No snapshot of the roles, and a listing the fold cannot make:
		// the first edge past the root's own repository asks the scope
		// the cache cannot answer, and the fold reports it rather than
		// folding an edge it cannot vouch for. As with the write, the
		// gather and the carry, a forest whose facts all stand in the
		// root's own repository needs no listing at all
		// (§forgejo/webhook/the-scope-cache).
		eng := NewEngine(f, nil, testConfig(), nil, slog.New(slog.NewTextHandler(io.Discard, nil)))
		root := digestRoot()
		if _, err := eng.observeForest(&root, digestEngine, digestDecomposer); err == nil {
			t.Fatal("the fold digested on an unknown scope")
		}
	})
	t.Run("a root outside the roles leaves the gate off", func(t *testing.T) {
		// The sweep's commissioned-tracker path starts the walk at the
		// tracker, so the root's repository is the fold's one fact no
		// edge has admitted: a closed ideation root standing in a
		// repository no role names must leave the digest gate off — no
		// fact of that root, and no read of it, reaches the decision
		// that gates a curation run (§forgejo/webhook/repository-roles,
		// §forgejo/reconciliation/the-tracker-block).
		f := digestForest()
		restrictToRoles(f)
		gate := digestIssue("o/other", 30, "closed", LabelIdeation)
		f.issues[30] = &gate
		f.deps[2] = []Issue{gate, digestIssue("o/r", 3, "open")}
		tracker := f.blocks[1][0]
		if tracker.Number != 2 {
			t.Fatalf("fixture moved: blocks[1][0] is %d, want the tracker 2", tracker.Number)
		}
		eng := digestScopeEngine(f)
		ev := Event{Kind: KindIssue, Type: EventReconcile, Repo: "o/r", Number: 2}
		g, err := eng.forestGate(ev, &tracker, f.deps[2])
		if err != nil {
			t.Fatalf("forestGate on an unadmitted root: %v", err)
		}
		if !unarmedDigestGate(g) || g == nil || g.Declined == "" {
			t.Errorf("the digest gate armed on a root in a repository no maitred role names: %+v, want an armed gate carrying no observation and stating why it was left off", g)
		}
		if got := f.callCount("GetIssue:other/30"); got != 0 {
			t.Errorf("the gate read the unadmitted root %d times, want no read there at all", got)
		}
	})
}

// TestForestGate_ArmsOnTheCommentPath: the gate's arming rule serves every
// row that dispatches `decompose`, so the tracker's carrier row arms it on
// the event path exactly as the sweep's does — and an issue that reaches no
// such row still pays no forest read. A tracker's edited row and a member's
// thread are both of those: the first asks no gate at all, the second folds
// its fact for the next sweep
// (§forgejo/decisions/actionable-state-digest,
// §forgejo/reconciliation/rows-that-re-fire-at-a-digest-they-cannot-move,
// s-git/maitred#280).
func TestForestGate_ArmsOnTheCommentPath(t *testing.T) {
	eng, api, _, _ := newTestEngine(t)
	root := Issue{Number: 1, State: "closed", Repository: "o/r", UpdatedAt: testTime, Labels: []string{LabelIdeation}}
	tracker := Issue{Number: 2, State: "open", Repository: "o/r", UpdatedAt: testTime, Labels: []string{LabelOutcome}}
	member := Issue{Number: 3, State: "open", Repository: "o/r", UpdatedAt: testTime}
	api.issues[1], api.issues[2], api.issues[3] = &root, &tracker, &member
	api.blocks[1] = []Issue{tracker, member}
	api.deps[2] = []Issue{root}
	api.deps[3] = []Issue{root}
	eng.refreshScopeCache(api.repos)

	t.Run("a comment on a commissioned tracker arms it keyed to the root", func(t *testing.T) {
		g, err := eng.forestGate(Event{Kind: KindIssue, Type: EventIssueCommented, Repo: "o/r", Number: tracker.Number, Sender: "alice"}, &tracker, api.deps[2])
		if err != nil {
			t.Fatalf("forestGate on a commented tracker: %v", err)
		}
		if g == nil {
			t.Fatal("the gate stayed off for the tracker's own comment row")
		}
		if g.RootRepo != "o/r" || g.RootNumber != 1 {
			t.Errorf("gate observed %s %d, want the forest's own root o/r 1", g.RootRepo, g.RootNumber)
		}
		if g.Current == "" {
			t.Error("the gate armed with no observation of the forest")
		}
	})

	t.Run("the tracker's edited row asks no gate", func(t *testing.T) {
		g, err := eng.forestGate(Event{Kind: KindIssue, Type: EventIssueEdited, Repo: "o/r", Number: tracker.Number, Sender: "alice"}, &tracker, api.deps[2])
		if err != nil {
			t.Fatalf("forestGate on a tracker edit: %v", err)
		}
		if g != nil {
			t.Errorf("the gate armed for a row that never consults it: %+v, want no observation read", g)
		}
	})

	t.Run("a member's comment asks no gate", func(t *testing.T) {
		g, err := eng.forestGate(Event{Kind: KindIssue, Type: EventIssueCommented, Repo: "o/r", Number: member.Number, Sender: "alice"}, &member, api.deps[3])
		if err != nil {
			t.Fatalf("forestGate on a member's comment: %v", err)
		}
		if g != nil {
			t.Errorf("the gate armed for a member's thread: %+v, want the engine's noisiest path to read no forest", g)
		}
	})

	t.Run("a tracker claiming the sync kind asks no gate", func(t *testing.T) {
		// The routing clause's sync carve-out has the arming leg too:
		// the sweep holds a kind-conflicted tracker off before any
		// decompose row, so arming for its comment would read a forest
		// no row on this event consults (§forgejo/decisions/sync-set,
		// s-git/maitred#280).
		conflicted := tracker
		conflicted.Labels = []string{LabelOutcome, LabelSync}
		g, err := eng.forestGate(Event{Kind: KindIssue, Type: EventIssueCommented, Repo: "o/r", Number: conflicted.Number, Sender: "alice"}, &conflicted, api.deps[2])
		if err != nil {
			t.Fatalf("forestGate on a kind-conflicted tracker's comment: %v", err)
		}
		if g != nil {
			t.Errorf("the gate armed for a row the sweep holds off as a conflict: %+v", g)
		}
	})

	t.Run("a tracker whose root stands under an order asks no gate", func(t *testing.T) {
		// The order stands above that root's row, so no gated decompose row
		// is reachable beneath it and arming would read a forest no row
		// consults (§forgejo/decisions/forest-teardown, s-git/maitred#319).
		ordered := root
		ordered.State = "open"
		ordered.Labels = []string{LabelIdeation, LabelTeardownForest}
		g, err := eng.forestGate(Event{Kind: KindIssue, Type: EventIssueCommented, Repo: "o/r", Number: tracker.Number, Sender: "alice"}, &tracker, []Issue{ordered})
		if err != nil {
			t.Fatalf("forestGate on a tracker under an ordered root: %v", err)
		}
		if g != nil {
			t.Errorf("the gate armed for a forest being retired: %+v, want no observation read", g)
		}
	})

	t.Run("a stale order label on a closed root does not disarm it", func(t *testing.T) {
		// The order retires with its root: an order label that outlived
		// the close is stale and no order, decomposeReady's hold-off
		// fires only under a root that stands, and the tracker's row
		// beneath a closed labelled root stays reachable — an unarmed
		// gate there would leave that row failing closed on an
		// observation it was never paid for, freezing the forest's
		// curation on the real path while the decision layer stayed
		// green (§forgejo/decisions/forest-teardown, s-git/maitred#319).
		stale := root
		stale.Labels = []string{LabelIdeation, LabelTeardownForest}
		g, err := eng.forestGate(Event{Kind: KindIssue, Type: EventIssueCommented, Repo: "o/r", Number: tracker.Number, Sender: "alice"}, &tracker, []Issue{stale})
		if err != nil {
			t.Fatalf("forestGate on a tracker under a root carrying a stale order: %v", err)
		}
		if g == nil {
			t.Fatal("the gate stayed off for a reachable tracker row under a stale order label")
		}
		if g.RootRepo != "o/r" || g.RootNumber != 1 {
			t.Errorf("gate observed %s %d, want the forest's own root o/r 1", g.RootRepo, g.RootNumber)
		}
		if g.Current == "" {
			t.Error("the gate armed with no observation of the forest")
		}
	})

	t.Run("the order reads the same on either carrier", func(t *testing.T) {
		// Arming asks standsUnderTeardownOrder of the root whichever carrier
		// arrived. An open root carrying the order reaches no gated row —
		// that root's row is the order's — and a closed one reaches no
		// decompose row at all, so an order label that outlived its root
		// arms nothing here and freezes nothing beneath it
		// (§forgejo/decisions/forest-teardown, s-git/maitred#319).
		ordered := root
		ordered.State = "open"
		ordered.Labels = []string{LabelIdeation, LabelTeardownForest}
		g, err := eng.forestGate(Event{Kind: KindIssue, Type: EventIssueCommented, Repo: "o/r", Number: ordered.Number, Sender: "alice"}, &ordered, nil)
		if err != nil {
			t.Fatalf("forestGate on a root standing under an order: %v", err)
		}
		if g != nil {
			t.Errorf("the gate armed for a root the order owns: %+v, want no observation read", g)
		}

		stale := ordered
		stale.State = "closed"
		g, err = eng.forestGate(Event{Kind: KindIssue, Type: EventIssueCommented, Repo: "o/r", Number: stale.Number, Sender: "alice"}, &stale, nil)
		if err != nil {
			t.Fatalf("forestGate on a root carrying a stale order: %v", err)
		}
		if g != nil {
			t.Errorf("the gate armed for a closed root: %+v, want no observation read", g)
		}
	})

	t.Run("a tracker whose root still stands asks the same gate", func(t *testing.T) {
		// The row this gate answers is reachable whatever the standing of
		// the root that gates it, so leaving the gate off here would hand
		// that row an input it never paid for
		// (§forgejo/reconciliation/the-state-is-the-watermark, s-git/maitred#319).
		standing := root
		standing.State = "open"
		g, err := eng.forestGate(Event{Kind: KindIssue, Type: EventIssueCommented, Repo: "o/r", Number: tracker.Number, Sender: "alice"}, &tracker, []Issue{standing})
		if err != nil {
			t.Fatalf("forestGate on a tracker under a standing root: %v", err)
		}
		if g == nil {
			t.Fatal("the gate stayed off for the tracker's own comment row while its root stood")
		}
		if g.RootRepo != "o/r" || g.RootNumber != 1 {
			t.Errorf("gate observed %s %d, want the forest's own root o/r 1", g.RootRepo, g.RootNumber)
		}
		if g.Current == "" {
			t.Error("the gate armed with no observation of the forest")
		}
	})
}

// TestForestGate_CommissionedTrackerWithNoOpenBlockers: the arming rule
// reads the tracker's state, not its blocker count. Every member of a
// commissioned forest may have closed while its tracker stays open, and
// that tracker's row is still a decompose row the gate must answer — an
// unarmed gate there would leave the forest unreachable
// (§forgejo/reconciliation/rows-that-re-fire-at-a-digest-they-cannot-move,
// s-git/maitred#279).
func TestForestGate_CommissionedTrackerWithNoOpenBlockers(t *testing.T) {
	eng, api, _, _ := newTestEngine(t)
	root := Issue{Number: 1, State: "closed", Repository: "o/r", UpdatedAt: testTime, Labels: []string{LabelIdeation}}
	tracker := Issue{Number: 2, State: "open", Repository: "o/r", UpdatedAt: testTime, Labels: []string{LabelOutcome}}
	member := Issue{Number: 3, State: "closed", Repository: "o/r", UpdatedAt: testTime}
	api.issues[1], api.issues[2], api.issues[3] = &root, &tracker, &member
	api.blocks[1] = []Issue{tracker, member}
	api.deps[2] = []Issue{root, member}
	eng.refreshScopeCache(api.repos)

	g, err := eng.forestGate(Event{Kind: KindIssue, Type: EventReconcile, Repo: "o/r", Number: tracker.Number}, &tracker, api.deps[2])
	if err != nil {
		t.Fatalf("forestGate on a fully unblocked tracker: %v", err)
	}
	if g == nil {
		t.Fatal("the gate stayed off for an open tracker of a commissioned forest with nothing left blocking it")
	}
	if g.RootRepo != "o/r" || g.RootNumber != 1 {
		t.Errorf("gate observed %s %d, want the forest's own root o/r 1", g.RootRepo, g.RootNumber)
	}
	if g.Current == "" {
		t.Error("the gate armed with no observation of the forest")
	}
}

// TestForestGate_ObservesTheVerdictBesideTheDigest: the arming leg that
// reads the forest also reads the reviewer's standing verdict on its
// tracker, and states it beside the digest rather than among the folded
// facts — so the gate can answer for a forest whose digest has not moved
// because a verdict label moves nothing
// (§forgejo/decisions/actionable-state-digest, s-git/maitred#302).
func TestForestGate_ObservesTheVerdictBesideTheDigest(t *testing.T) {
	observe := func(t *testing.T, labels ...string) *ForestDigestGate {
		t.Helper()
		eng, api, _, _ := newTestEngine(t)
		root := Issue{Number: 1, State: "closed", Repository: "o/r", UpdatedAt: testTime, Labels: []string{LabelIdeation}}
		tracker := Issue{Number: 2, State: "open", Repository: "o/r", UpdatedAt: testTime, Labels: labels}
		api.issues[1], api.issues[2] = &root, &tracker
		api.blocks[1] = []Issue{tracker}
		api.deps[2] = []Issue{root}
		eng.refreshScopeCache(api.repos)
		g, err := eng.forestGate(Event{Kind: KindIssue, Type: EventReconcile, Repo: "o/r", Number: tracker.Number}, &tracker, api.deps[2])
		if err != nil {
			t.Fatalf("forestGate on a tracker standing under a verdict: %v", err)
		}
		if g == nil || g.Current == "" {
			t.Fatalf("the gate armed with no observation: %+v", g)
		}
		return g
	}

	if g := observe(t, LabelOutcome, LabelUnapprovedForest); !g.Unapproved {
		t.Error("a tracker carrying unapproved-forest armed a gate that reports no rejection")
	}
	if g := observe(t, LabelOutcome, LabelApprovedForest); g.Unapproved {
		t.Error("a tracker carrying approved-forest armed a gate reporting the forest rejected")
	}
	if g := observe(t, LabelOutcome); g.Unapproved {
		t.Error("a tracker standing under no verdict armed a gate reporting the forest rejected")
	}
	if g := observe(t, LabelOutcome, LabelUnapprovedForest, LabelApprovedForest); g.Unapproved {
		t.Error("a tracker carrying both verdicts armed a gate reporting the forest rejected")
	}

	// A closed tracker is the one state whose verdict no row could
	// change, so the root's own gate must report nothing for it: the
	// alternative is that row re-firing on the verdict every interval
	// with no row left that could end it.
	t.Run("a closed tracker arms the root's gate with no verdict", func(t *testing.T) {
		eng, api, _, _ := newTestEngine(t)
		root := Issue{Number: 1, State: "open", Repository: "o/r", UpdatedAt: testTime, Labels: []string{LabelIdeation}}
		tracker := Issue{Number: 2, State: "closed", Repository: "o/r", UpdatedAt: testTime, Labels: []string{LabelOutcome, LabelUnapprovedForest}}
		api.issues[1], api.issues[2] = &root, &tracker
		api.blocks[1] = []Issue{tracker}
		api.deps[2] = []Issue{root}
		eng.refreshScopeCache(api.repos)
		g, err := eng.forestGate(Event{Kind: KindIssue, Type: EventReconcile, Repo: "o/r", Number: root.Number}, &root, api.blocks[1])
		if err != nil {
			t.Fatalf("forestGate over a closed tracker: %v", err)
		}
		if g == nil || g.Current == "" {
			t.Fatalf("the gate armed with no observation: %+v", g)
		}
		if g.Unapproved {
			t.Error("a closed tracker carrying unapproved-forest armed the root's gate reporting the forest rejected")
		}
	})
}

// TestForestDigestReadFailures pins that a failed read is an error, not
// an omission: the digest reports no value rather than a partial one
// (§forgejo/decisions/actionable-state-digest).
func TestForestDigestReadFailures(t *testing.T) {
	root := digestRoot()
	t.Run("no root", func(t *testing.T) {
		if _, err := digestFold(t, digestForest(), nil); err == nil {
			t.Fatal("a forest with no root digested without error")
		}
	})
	t.Run("blocks listing fails", func(t *testing.T) {
		f := digestForest()
		f.issueBlocksErr = errors.New("boom")
		if _, err := digestFold(t, f, &root); err == nil {
			t.Fatal("a failed blocks read digested without error")
		}
	})
	t.Run("dependencies fail", func(t *testing.T) {
		f := digestForest()
		f.depsErr = errors.New("boom")
		if _, err := digestFold(t, f, &root); err == nil {
			t.Fatal("a failed dependencies read digested without error")
		}
	})
	t.Run("comments fail", func(t *testing.T) {
		f := digestForest()
		f.commentsErr = errors.New("boom")
		if _, err := digestFold(t, f, &root); err == nil {
			t.Fatal("a failed comments read digested without error")
		}
	})
}

// TestForestDigestIdentities pins the two identities' different
// semantics: the decomposer identity is optional, so with it empty its
// comments fold like any other author's
// (§forgejo/config/decomposer-identity), while the engine's own account
// is required — an unset one would fold the engine's own report comments
// and re-trigger every run once dispatch is gated on the digest
// (§forgejo/decisions/actionable-state-digest).
func TestForestDigestIdentities(t *testing.T) {
	root := digestRoot()
	f := digestForest()
	eng := digestScopeEngine(f)
	withDecomposer, err := eng.observeForest(&root, digestEngine, digestDecomposer)
	if err != nil {
		t.Fatalf("observeForest: %v", err)
	}
	withoutDecomposer, err := eng.observeForest(&root, digestEngine, "")
	if err != nil {
		t.Fatalf("observeForest: %v", err)
	}
	if withDecomposer.digest == withoutDecomposer.digest {
		t.Error("an unset decomposer identity still excluded the decomposer's comments")
	}
	if _, err := eng.observeForest(&root, "", digestDecomposer); err == nil {
		t.Error("an unset engine account digested without error")
	}
}

// TestForestDigestReadsOnlyTheNamedReads pins the digest's read surface:
// the forest is folded from the blocks listing, the members'
// dependencies and the comments of root, tracker and members — and
// nothing else, so no excluded fact can slip in through an unlisted read
// (§forgejo/decisions/actionable-state-digest).
func TestForestDigestReadsOnlyTheNamedReads(t *testing.T) {
	f := digestForest()
	digest(t, f)
	want := map[string]int{
		"IssueBlocks:r/1":       1,
		"IssueDependencies:r/3": 1,
		"IssueDependencies:r/5": 1,
		"Comments:r/1":          1,
		"Comments:r/2":          1,
		"Comments:r/3":          1,
		"Comments:r/5":          1,
		"IssueDependencies:r/2": 0,
		"IssueDependencies:r/1": 0,
		"GetIssue":              0,
	}
	for op, countWant := range want {
		if got := f.callCount(op); got != countWant {
			t.Errorf("op %s called %d times, want %d (calls: %v)", op, got, countWant, f.calls)
		}
	}
}

// TestForestDigestRowsWithoutRepository pins the two repository
// fallbacks: a blocks row listing none lives where the root does, and a
// blocker listing none lives where the member naming it does, so a blank
// repository cannot move the digest from the explicit spelling
// (§forgejo/decisions/actionable-state-digest).
func TestForestDigestRowsWithoutRepository(t *testing.T) {
	base := digest(t, digestForest())
	t.Run("member listing no repository", func(t *testing.T) {
		f := digestForest()
		f.blocks[1][1].Repository = ""
		if got := digest(t, f); got != base {
			t.Errorf("a member listing no repository digested differently: %s vs %s", got, base)
		}
	})
	t.Run("blocker listing no repository", func(t *testing.T) {
		f := digestForest()
		f.deps[3][0].Repository = ""
		if got := digest(t, f); got != base {
			t.Errorf("a blocker listing no repository digested differently: %s vs %s", got, base)
		}
	})
}

// digestPartsOf folds the fixture forest's digest with its component
// sub-digests (§forgejo/decisions/actionable-state-digest).
func digestPartsOf(t *testing.T, f *fakeAPI, root *Issue) (string, map[string]string) {
	t.Helper()
	obs, err := digestFold(t, f, root)
	if err != nil {
		t.Fatalf("observeForest: %v", err)
	}
	if len(obs.digest) != 64 || strings.TrimLeft(obs.digest, "0123456789abcdef") != "" {
		t.Fatalf("overall digest = %q, want a 64-hex-character SHA-256", obs.digest)
	}
	return obs.digest, obs.parts
}

// TestForestDigestPartsCoverTheFixtureComponents pins the fixture's
// component set: root, tracker, member, blocker and comment facts all
// stand in the fixture, and each names a component the gate can report
// (§forgejo/decisions/actionable-state-digest).
func TestForestDigestPartsCoverTheFixtureComponents(t *testing.T) {
	root := digestRoot()
	_, parts := digestPartsOf(t, digestForest(), &root)
	for _, component := range foldComponents() {
		if parts[component.key] == "" {
			t.Errorf("component %q has no sub-digest in the fixture fold (parts: %v)", component, parts)
		}
	}
	if len(parts) != len(foldComponents()) {
		t.Errorf("parts carry %d components, want %d (%v)", len(parts), len(foldComponents()), parts)
	}
}

// TestForestDigestPartsLocaliseMoves is the gate's diagnostic
// foundation: each single actionable change moves exactly its own
// component's sub-digest and no other, so a dispatch reason can name
// what moved (§forgejo/decisions/actionable-state-digest).
func TestForestDigestPartsLocaliseMoves(t *testing.T) {
	root := digestRoot()
	_, base := digestPartsOf(t, digestForest(), &root)
	cases := []struct {
		name   string
		mutate func(f *fakeAPI, root *Issue)
		want   string
	}{
		{"blocker opens", func(f *fakeAPI, _ *Issue) { f.deps[3][0].State = "open" }, "blocker"},
		{"member closes", func(f *fakeAPI, _ *Issue) { f.blocks[1][1].State = "closed" }, "member"},
		{"member landing label moves", func(f *fakeAPI, _ *Issue) {
			f.blocks[1][1].Labels = []string{LabelAgenticSyncMerge}
		}, "member"},
		{"tracker closes", func(f *fakeAPI, _ *Issue) { f.blocks[1][0].State = "closed" }, "tracker"},
		{"root body edited", func(_ *fakeAPI, root *Issue) { root.Body = "restated intent" }, "root"},
		{"root label added", func(_ *fakeAPI, root *Issue) { root.Labels = append(root.Labels, LabelVIP) }, "root"},
		{"human comment added", func(f *fakeAPI, _ *Issue) {
			f.comments[1] = append(f.comments[1], Comment{Author: "operator", Body: "wake up"})
		}, "comment"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			f := digestForest()
			mutated := digestRoot()
			c.mutate(f, &mutated)
			_, parts := digestPartsOf(t, f, &mutated)
			for _, component := range foldComponents() {
				moved := parts[component.key] != base[component.key]
				if moved != (component.key == c.want) {
					t.Errorf("component %q moved = %v, want %v (base %v, got %v)",
						component.key, moved, component.key == c.want, base, parts)
				}
			}
		})
	}
}

// TestForestDigestPartsDeterministic pins the sub-digests' determinism:
// identical folds agree component by component, whatever the listing
// order (§forgejo/decisions/actionable-state-digest).
func TestForestDigestPartsDeterministic(t *testing.T) {
	root := digestRoot()
	_, first := digestPartsOf(t, digestForest(), &root)
	_, second := digestPartsOf(t, digestForest(), &root)
	for component, want := range first {
		if second[component] != want {
			t.Errorf("component %q moved across identical folds: %s vs %s", component, want, second[component])
		}
	}
}
