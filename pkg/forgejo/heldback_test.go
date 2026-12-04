package forgejo

import (
	"bytes"
	"encoding/json"
	"errors"
	"log/slog"
	"strconv"
	"strings"
	"testing"
	"time"
)

// Fixtures and tests for the held-back view: the two waits the warning
// walk already asks, flattened across forests with the waited-on
// object's labels alongside
// (§forgejo/observability/the-held-back-view).

// heldBackForest loads api with a current forest of o/out — root 51,
// tracker 71 — carrying two members: a human task whose blockers are
// all closed and a landing member whose approved delivery has gone
// stale. Both waits the held-back view splits are therefore standing
// in the one forest (§forgejo/observability/the-held-back-view).
func heldBackForest(t *testing.T, api *fakeAPI) (human, delivery Issue, pr PullRequest) {
	t.Helper()
	human = warningsMember(80, LabelHumanTask)
	// The body is the canary declared below: prose the engine reads and
	// never serves (§forgejo/observability/the-held-back-view).
	human.Body = heldBackCanary
	landing := warningsMember(81, LabelAgenticAutoMerge)
	warningsForest(api, human)
	api.blocks[51] = append(api.blocks[51], landing)
	api.issues[landing.Number] = &landing
	closed := Issue{
		Number: 82, Title: "landed", State: "closed", Repository: "o/r",
		UpdatedAt: time.Now().Add(-90 * time.Minute),
	}
	api.deps[human.Number] = []Issue{closed}

	pr = *testPR(980, "open", true)
	pr.Body = "Fixes " + landing.Repository + "#" + strconv.Itoa(landing.Number)
	pr.Labels = []string{"enhancement"}
	api.openPulls["r"] = []PullRequest{pr}
	api.pulls[pr.Number] = &pr
	api.reviews[pr.Number] = []Review{{
		Event:       ReviewApproved,
		Author:      "bob",
		CommitID:    pr.HeadSHA,
		SubmittedAt: time.Now().Add(-2 * time.Hour),
	}}
	return human, landing, pr
}

// heldBackCanary is the sentence the fixtures leave in a walked
// object's body. Asserting its absence — rather than the absence of a
// `description` key — is what pins the rule that no row carries an
// object body: a row serving the prose under any other field name
// still shows it here (§forgejo/observability/the-held-back-view).
const heldBackCanary = "Waiting on the person the label names."

// TestHeldBack_RowsCarryLabels: each wait the walk records becomes a
// held-back row carrying the reference, kind and age the warning
// carries alongside the waited-on object's labels — and no object
// body, which the canary above names
// (§forgejo/observability/the-held-back-view,
// §forgejo/observability/the-warnings-a-forest-carries).
func TestHeldBack_RowsCarryLabels(t *testing.T) {
	eng, api, _, _ := newTestEngine(t)
	human, _, pr := heldBackForest(t, api)

	forests, err := eng.enumerateForests()
	if err != nil {
		t.Fatalf("enumerateForests: %v", err)
	}
	held := forests[0].heldBack
	if len(held) != 2 {
		t.Fatalf("heldBack = %+v, want the human wait and the stalled delivery", held)
	}
	byNumber := map[int]HeldBackItem{}
	for _, h := range held {
		byNumber[h.Number] = h
	}
	h := byNumber[human.Number]
	if h.Kind != WarningHumanTaskBlocking {
		t.Errorf("member row kind = %q, want %q", h.Kind, WarningHumanTaskBlocking)
	}
	if h.Repository != "o/r" || h.Title == "" || h.HTMLURL == "" {
		t.Errorf("member row reference = %+v, want the member with its fields", h)
	}
	if !containsLabel(h.Labels, LabelHumanTask) {
		t.Errorf("member row labels = %v, want the labels the object carries", h.Labels)
	}
	if h.AgeSeconds < 90*60-60 || h.AgeSeconds > 90*60+60 {
		t.Errorf("member row age_seconds = %v, want the ninety minutes since the last blocker closed", h.AgeSeconds)
	}
	d := byNumber[pr.Number]
	if d.Kind != WarningStaleAgenticMerge {
		t.Errorf("delivery row kind = %q, want %q", d.Kind, WarningStaleAgenticMerge)
	}
	if d.Repository != "o/r" || d.Number != pr.Number {
		t.Errorf("delivery row reference = %s#%d, want the delivering PR o/r#%d", d.Repository, d.Number, pr.Number)
	}
	if !containsLabel(d.Labels, "enhancement") {
		t.Errorf("delivery row labels = %v, want the pull request's labels", d.Labels)
	}
	// No row carries the walked object's prose, under this name or any
	// other: encoding the rows and naming the canary is what makes a
	// future field that smuggles a body back fail here rather than only
	// at the port (§forgejo/observability/the-held-back-view).
	encoded, err := json.Marshal(held)
	if err != nil {
		t.Fatalf("marshal rows: %v", err)
	}
	if strings.Contains(string(encoded), heldBackCanary) {
		t.Errorf("rows %s, want the walked object's prose on no field of any row", encoded)
	}
	// The rows ride alongside the warnings rather than replacing them:
	// the forest payload's warning list is unchanged
	// (§forgejo/observability/the-warnings-a-forest-carries).
	if len(forests[0].Warnings) != 2 {
		t.Errorf("warnings = %+v, want both waits still stated as warnings", forests[0].Warnings)
	}
}

// TestHeldBack_RowsNameTheirForest: a held-back row names the forest
// its wait holds back — the tracker's title where the forest has a
// tracker, the root's title where it has none — beside the repository
// the forest grew in, so the page can head a row with what is waiting
// rather than with where the object lives
// (§forgejo/observability/the-held-back-view).
func TestHeldBack_RowsNameTheirForest(t *testing.T) {
	eng, api, _, _ := newTestEngine(t)
	heldBackForest(t, api)

	forests, err := eng.enumerateForests()
	if err != nil {
		t.Fatalf("enumerateForests: %v", err)
	}
	if len(forests[0].heldBack) != 2 {
		t.Fatalf("heldBack = %+v, want the human wait and the stalled delivery", forests[0].heldBack)
	}
	for _, h := range forests[0].heldBack {
		if h.ForestTitle != "forest tracker" || h.ForestRepository != "o/out" {
			t.Errorf("row %s#%d names the forest %q in %q, want the tracker's title in the forest's repository",
				h.Repository, h.Number, h.ForestTitle, h.ForestRepository)
		}
	}

	// A forest with no tracker is named by its root, the same fallback
	// the outcomes view's heading uses.
	api.blocks[51] = []Issue{*api.issues[80]}
	forests, err = eng.enumerateForests()
	if err != nil {
		t.Fatalf("enumerateForests (no tracker): %v", err)
	}
	if len(forests[0].heldBack) != 1 {
		t.Fatalf("heldBack = %+v, want the one human wait", forests[0].heldBack)
	}
	if h := forests[0].heldBack[0]; h.ForestTitle != "UI for human review" {
		t.Errorf("row of a trackerless forest names the forest %q, want the root's title", h.ForestTitle)
	}
}

// TestHeldBack_PastForestContributesNothing: a forest whose tickets
// are both closed contributes no held-back rows, as it contributes no
// walked warnings — and the view spells its silence as two empty
// lists rather than nulls (§forgejo/observability/the-held-back-view,
// §forgejo/observability/the-outcomes-view).
func TestHeldBack_PastForestContributesNothing(t *testing.T) {
	eng, api, _, _ := newTestEngine(t)
	human, _, _ := heldBackForest(t, api)
	// Close both of the forest's tickets: the walk stops warning for
	// it, and the view stops naming its waits.
	root := api.openIssues["out"][0]
	root.State = "closed"
	tracker := api.openIssues["out"][1]
	tracker.State = "closed"
	api.openIssues["out"] = []Issue{root, tracker}
	api.blocks[51] = []Issue{tracker, human}

	forests, err := eng.enumerateForests()
	if err != nil {
		t.Fatalf("enumerateForests: %v", err)
	}
	if forests[0].heldBack != nil {
		t.Errorf("heldBack = %+v, want nothing recorded for a past forest", forests[0].heldBack)
	}

	eng.recordForests()
	humans, stalled, err := eng.HeldBackSplit()
	if err != nil {
		t.Fatalf("HeldBackSplit: %v", err)
	}
	if humans == nil || len(humans) != 0 {
		t.Errorf("held_by_humans = %+v, want the honest empty", humans)
	}
	if stalled == nil || len(stalled) != 0 {
		t.Errorf("stalled_deliveries = %+v, want the honest empty", stalled)
	}
}

// TestHeldBack_OneObjectHeldBackTwiceIsOneRow: two forests whose
// members include the same waited-on object hold the organisation back
// once, so the flattened view states the wait once
// (§forgejo/observability/the-held-back-view).
func TestHeldBack_OneObjectHeldBackTwiceIsOneRow(t *testing.T) {
	eng, api, _, _ := newTestEngine(t)
	human, _, _ := heldBackForest(t, api)
	// A second forest — another root and tracker — blocks the same
	// human task the first forest's root does.
	root2 := outcomesRoot(55, "sibling root")
	tracker2 := outcomesTracker(75, "sibling tracker")
	api.openIssues["out"] = append(api.openIssues["out"], root2, tracker2)
	api.blocks[root2.Number] = []Issue{tracker2, human}
	api.issues[root2.Number] = &root2
	api.issues[tracker2.Number] = &tracker2

	eng.recordForests()
	humans, stalled, err := eng.HeldBackSplit()
	if err != nil {
		t.Fatalf("HeldBackSplit: %v", err)
	}
	if len(humans) != 1 {
		t.Errorf("held_by_humans = %+v, want the shared member stated once", humans)
	}
	// The one row wears the name of the first forest the walk reached,
	// so deduplicating a row never leaves it unnamed.
	if humans[0].ForestTitle != "forest tracker" {
		t.Errorf("shared row names the forest %q, want the first forest the walk reached", humans[0].ForestTitle)
	}
	if len(stalled) != 1 {
		t.Errorf("stalled_deliveries = %+v, want the one stalled delivery", stalled)
	}
}

// TestHeldBack_ViewIsTheLastSweepsSet: the view serves the set the
// sweep tick recorded under the forest snapshot's own discipline —
// unavailable before the first enumeration, free of forge reads once
// recorded, and stale rather than served-as-fresh once the set has
// aged past one reconcile interval
// (§forgejo/observability/the-held-back-view,
// §forgejo/observability/the-outcomes-view).
func TestHeldBack_ViewIsTheLastSweepsSet(t *testing.T) {
	eng, api, _, _ := newTestEngine(t)
	heldBackForest(t, api)

	if humans, stalled, err := eng.HeldBackSplit(); !errors.Is(err, errForestsUnavailable) || humans != nil || stalled != nil {
		t.Fatalf("HeldBackSplit = %+v, %+v, %v, want errForestsUnavailable and nils before the first enumeration", humans, stalled, err)
	}

	eng.Reconcile()
	humans, stalled, err := eng.HeldBackSplit()
	if err != nil {
		t.Fatalf("HeldBackSplit after Reconcile: %v", err)
	}
	if len(humans) != 1 || humans[0].Kind != WarningHumanTaskBlocking {
		t.Errorf("held_by_humans = %+v, want the one human wait", humans)
	}
	if len(stalled) != 1 || stalled[0].Kind != WarningStaleAgenticMerge {
		t.Errorf("stalled_deliveries = %+v, want the one stalled delivery", stalled)
	}
	readsBefore := api.callCount("")
	if _, _, err := eng.HeldBackSplit(); err != nil {
		t.Fatalf("HeldBackSplit (second read): %v", err)
	}
	if n := api.callCount("") - readsBefore; n != 0 {
		t.Errorf("serving the view made %d API call(s), want 0: the request path reads no forge", n)
	}

	eng.forestsMu.Lock()
	eng.forestsAt = time.Now().Add(-eng.cfg.ReconcileInterval - time.Minute)
	eng.forestsMu.Unlock()
	if humans, stalled, err := eng.HeldBackSplit(); !errors.Is(err, errForestsStale) || humans != nil || stalled != nil {
		t.Errorf("HeldBackSplit = %+v, %+v, %v, want errForestsStale and nils on an aged set", humans, stalled, err)
	}
}

// containsLabel reports whether names holds label.
func containsLabel(names []string, label string) bool {
	for _, n := range names {
		if n == label {
			return true
		}
	}
	return false
}

// holdBackTickets registers a warningsForest's root and tracker where
// the single-object reads can resolve them, so an event's drawing step
// finds the forest whole.
func holdBackTickets(api *fakeAPI) {
	for _, row := range api.openIssues["out"] {
		issue := row
		if issue.Repository == "" {
			issue.Repository = "o/out"
		}
		api.issues[issue.Number] = &issue
	}
}

// TestHeldBack_EventUpdatesTheRowsItDraws: closing a waited-on object
// updates both shapes of its wait inside its own delivery — the event
// path's drawing step re-pays the warning walk for the current forest
// it reaches and records it onto the snapshot — so the page says what
// the next tick would say as soon as the close arrives
// (§forgejo/webhook/the-pipeline, §forgejo/observability/the-held-back-view,
// s-git/maitred#293).
func TestHeldBack_EventUpdatesTheRowsItDraws(t *testing.T) {
	eng, api, _, _ := newTestEngine(t)
	human, _, _ := heldBackForest(t, api)
	holdBackTickets(api)
	// The membership edge the close's one blocker read reads through
	// to name the forest the waited-on object belongs to
	// (§forgejo/decisions/commissioning).
	api.deps[human.Number] = append(api.deps[human.Number], *api.issues[51])

	eng.recordForests()
	if humans, _, err := eng.HeldBackSplit(); err != nil || len(humans) != 1 {
		t.Fatalf("held_by_humans before the close = %+v, %v, want the one human wait", humans, err)
	}

	// The human finishes the ticket: o/r#80 closes, and the live rows
	// say so the way the forge's next read will.
	api.issues[human.Number].State = "closed"
	rows := api.blocks[51]
	for i := range rows {
		if rows[i].Number == human.Number {
			rows[i].State = "closed"
		}
	}

	eng.HandleEvent(Event{Type: EventIssueClosed, Repo: "o/r", Kind: KindIssue, Number: human.Number, Sender: "alice"})

	humans, stalled, err := eng.HeldBackSplit()
	if err != nil {
		t.Fatalf("HeldBackSplit: %v", err)
	}
	if len(humans) != 0 {
		t.Errorf("held_by_humans after the close = %+v, want the honest empty the next tick would say", humans)
	}
	if len(stalled) != 1 || stalled[0].Kind != WarningStaleAgenticMerge {
		t.Errorf("stalled_deliveries = %+v, want the stalled delivery the walk still finds", stalled)
	}
	// The row's forest name comes from this delivery's walk, not from
	// the tick that last named it: the drawing passes the tracker its
	// own pairing resolved, so a row re-named here wears the tracker's
	// title beside the forest's repository — a walk handed no tracker
	// would spell the row by the root's title instead
	// (§forgejo/observability/the-held-back-view).
	if h := stalled[0]; h.ForestTitle != "forest tracker" || h.ForestRepository != "o/out" {
		t.Errorf("stalled row names the forest %q in %q, want the tracker this delivery's pairing resolved",
			h.ForestTitle, h.ForestRepository)
	}
	// One record in two shapes: the outcomes row's warning list loses
	// the same wait in the same moment, under a walked flag the event
	// path itself set (§forgejo/observability/the-warnings-a-forest-carries).
	current, _, err := eng.ForestSplit()
	if err != nil || len(current) != 1 {
		t.Fatalf("ForestSplit = %+v, %v, want the one current forest", current, err)
	}
	if len(current[0].Warnings) != 1 || current[0].Warnings[0].Kind != WarningStaleAgenticMerge {
		t.Errorf("warnings = %+v, want only the stalled delivery", current[0].Warnings)
	}
	if !current[0].WarningsWalked {
		t.Error("warnings_walked = false after a walk the event path paid, want true")
	}
}

// TestHeldBack_EventWalkFailureKeepsTheTickedRows: a warning walk the
// event path cannot establish is not a walk that found nothing — the
// row stands as the tick recorded it, the log names the forest, and
// the sweep stays the backstop, the discipline the drawing's failed
// read already keeps (§forgejo/webhook/the-pipeline,
// s-git/maitred#293).
func TestHeldBack_EventWalkFailureKeepsTheTickedRows(t *testing.T) {
	var log bytes.Buffer
	api := newFakeAPI()
	q := &fakeQueue{api: api}
	store, err := NewStore(t.TempDir())
	if err != nil {
		t.Fatalf("NewStore: %v", err)
	}
	eng := NewEngine(api, store, testConfig(), q, slog.New(slog.NewTextHandler(&log, nil)))
	human, landing, pr := heldBackForest(t, api)
	holdBackTickets(api)
	api.deps[landing.Number] = []Issue{*api.issues[51]}

	eng.recordForests()
	// The next walk's member read breaks: the walk that would have
	// followed this close cannot be vouched for.
	api.issueDepsErrOn = map[int]error{
		human.Number: &APIError{StatusCode: 500, Message: "blockers unread"},
	}

	eng.HandleEvent(Event{Type: EventIssueClosed, Repo: "o/r", Kind: KindIssue, Number: landing.Number, Sender: "alice"})

	humans, stalled, err := eng.HeldBackSplit()
	if err != nil {
		t.Fatalf("HeldBackSplit: %v", err)
	}
	if len(humans) != 1 || humans[0].Number != human.Number {
		t.Errorf("held_by_humans = %+v, want the row as the tick recorded it", humans)
	}
	if len(stalled) != 1 || stalled[0].Number != pr.Number {
		t.Errorf("stalled_deliveries = %+v, want the row as the tick recorded it", stalled)
	}
	if !strings.Contains(log.String(), "o/out#51") || !strings.Contains(log.String(), "blockers unread") {
		t.Errorf("log = %s, want the failed walk naming the forest and the read", log.String())
	}
}

// TestHeldBack_EventWalkBudgetSpentLeavesRowsToTheTick: the walk's
// member reads draw down one read budget per delivery, and a spent
// budget is one more walk that cannot be established — the row keeps
// the tick's record, the log names the member the budget broke on,
// and the sweep is the backstop (§forgejo/webhook/the-pipeline,
// s-git/maitred#295 review).
func TestHeldBack_EventWalkBudgetSpentLeavesRowsToTheTick(t *testing.T) {
	var log bytes.Buffer
	api := newFakeAPI()
	q := &fakeQueue{api: api}
	store, err := NewStore(t.TempDir())
	if err != nil {
		t.Fatalf("NewStore: %v", err)
	}
	eng := NewEngine(api, store, testConfig(), q, slog.New(slog.NewTextHandler(&log, nil)))
	human, _, pr := heldBackForest(t, api)
	holdBackTickets(api)

	eng.recordForests()

	// One unit of budget cannot pay this forest's two waited-on
	// members: the walk fails at the second, exactly as a read that
	// could not answer would.
	budget := 1
	root := *api.issues[51]
	eng.redrawForest(&root, "o/out", time.Now(), &budget)

	humans, stalled, err := eng.HeldBackSplit()
	if err != nil {
		t.Fatalf("HeldBackSplit: %v", err)
	}
	if len(humans) != 1 || humans[0].Number != human.Number {
		t.Errorf("held_by_humans = %+v, want the row as the tick recorded it", humans)
	}
	if len(stalled) != 1 || stalled[0].Number != pr.Number {
		t.Errorf("stalled_deliveries = %+v, want the row as the tick recorded it", stalled)
	}
	if !strings.Contains(log.String(), "forest warnings unwalked") || !strings.Contains(log.String(), "budget is spent") {
		t.Errorf("log = %s, want the spent budget named as a walk the sweep must re-pay", log.String())
	}
}

// TestHeldBack_PastForestPaysNoEventWalk: a finished forest contributes
// no walked warnings and so nothing to refresh — the event path walks
// nothing for it, the way the tick walks nothing
// (§forgejo/observability/the-held-back-view, s-git/maitred#293).
func TestHeldBack_PastForestPaysNoEventWalk(t *testing.T) {
	eng, api, _, _ := newTestEngine(t)
	human, _, _ := heldBackForest(t, api)
	root, tracker := api.openIssues["out"][0], api.openIssues["out"][1]
	root.State, tracker.State = "closed", "closed"
	human.Repository = "o/r"
	api.openIssues["out"] = []Issue{root, tracker}
	api.blocks[51] = []Issue{tracker, human}
	holdBackTickets(api)
	rootRow := *api.issues[51]
	api.deps[human.Number] = []Issue{rootRow}

	eng.recordForests()

	api.issues[human.Number].State = "closed"
	eng.HandleEvent(Event{Type: EventIssueClosed, Repo: "o/r", Kind: KindIssue, Number: human.Number, Sender: "alice"})

	_, past, err := eng.ForestSplit()
	if err != nil || len(past) != 1 {
		t.Fatalf("ForestSplit past = %+v, %v, want the one past forest", past, err)
	}
	if past[0].WarningsWalked || past[0].heldBack != nil {
		t.Errorf("past forest = walked %v, waits %+v, want the event path to have walked nothing",
			past[0].WarningsWalked, past[0].heldBack)
	}
}

// TestHeldBack_EventWalkRecordsNothingOnPastRows: the walked flag is
// the view's promise, not this walk's reading of the graph — when the
// snapshot's row and the live graph disagree about currency (a root
// reopened between the tick and the event), the walk runs for the live
// forest but records nothing onto the row the set reads as past, which
// keeps its honest unwalked empty (§forgejo/observability/the-warnings-a-forest-carries,
// s-git/maitred#295 review).
func TestHeldBack_EventWalkRecordsNothingOnPastRows(t *testing.T) {
	eng, api, _, _ := newTestEngine(t)
	human, _, _ := heldBackForest(t, api)
	root, tracker := api.openIssues["out"][0], api.openIssues["out"][1]
	root.State, tracker.State = "closed", "closed"
	human.Repository = "o/r"
	api.openIssues["out"] = []Issue{root, tracker}
	api.blocks[51] = []Issue{tracker, human}
	holdBackTickets(api)
	api.deps[human.Number] = []Issue{*api.issues[51]}

	// The tick sees a finished forest: its row is past, its empty
	// unwalked.
	eng.recordForests()

	// The root reopens — the row has not heard — and an event closes
	// the forest's remaining member. The live forest is current, so the
	// drawing step walks it; the row must stay as the tick left it.
	reopened := *api.issues[51]
	reopened.State = "open"
	api.issues[51] = &reopened
	api.deps[human.Number] = []Issue{reopened}
	api.issues[human.Number].State = "closed"
	rows := api.blocks[51]
	for i := range rows {
		if rows[i].Number == human.Number {
			rows[i].State = "closed"
		}
	}
	eng.HandleEvent(Event{Type: EventIssueClosed, Repo: "o/r", Kind: KindIssue, Number: human.Number, Sender: "alice"})

	_, past, err := eng.ForestSplit()
	if err != nil || len(past) != 1 {
		t.Fatalf("ForestSplit past = %+v, %v, want the one past forest", past, err)
	}
	if past[0].WarningsWalked || past[0].heldBack != nil || len(past[0].Warnings) != 0 {
		t.Errorf("past forest = walked %v, waits %+v, warnings %+v, want the tick's unwalked record untouched by the event path",
			past[0].WarningsWalked, past[0].heldBack, past[0].Warnings)
	}
}

// TestHeldBack_OlderWalkRecordsNothingOnNewerRow: the walked record
// carries the instant of the walk that produced it, and a record whose
// walk started earlier than that is an older observation of the graph —
// it lands on nothing, where a newer one takes the row
// (§forgejo/observability/the-warnings-a-forest-carries,
// s-git/maitred#295 review).
func TestHeldBack_OlderWalkRecordsNothingOnNewerRow(t *testing.T) {
	eng, api, _, _ := newTestEngine(t)
	heldBackForest(t, api)
	eng.recordForests()

	eng.forestsMu.Lock()
	row := eng.forestsSnap[0]
	eng.forestsMu.Unlock()

	// A walk that started before the tick's walk, arriving after it:
	// the tick's newer record stands.
	older := []ForestWarning{{Kind: WarningHumanTaskBlocking, Repository: "o/r", Number: 999}}
	eng.recordForestWarnings(row, row.warningsAt.Add(-time.Minute), older, []HeldBackItem{{ForestWarning: older[0], Labels: []string{}}})
	eng.forestsMu.Lock()
	held := eng.forestsSnap[0].Warnings
	eng.forestsMu.Unlock()
	if len(held) != len(row.Warnings) {
		t.Fatalf("warnings = %+v, want the tick's record untouched by an older walk", held)
	}

	// The same record from a walk that started after the tick's takes
	// the row: the refusal is the ordering, not the event path.
	eng.recordForestWarnings(row, row.warningsAt.Add(time.Minute), older, []HeldBackItem{{ForestWarning: older[0], Labels: []string{}}})
	eng.forestsMu.Lock()
	held, walked := eng.forestsSnap[0].Warnings, eng.forestsSnap[0].WarningsWalked
	eng.forestsMu.Unlock()
	if !walked || len(held) != 1 || held[0].Number != 999 {
		t.Errorf("warnings = %+v walked %v, want the newer walk's record on the row", held, walked)
	}
}

// TestHeldBack_EventWalksOnlyTheForestsItReaches: an event re-pays the
// walk for the forests its membership and cascade roads name and costs
// an untouched forest no read, exactly as the drawing step already
// draws only what it reaches (§forgejo/webhook/the-pipeline,
// s-git/maitred#293).
func TestHeldBack_EventWalksOnlyTheForestsItReaches(t *testing.T) {
	eng, api, _, _ := newTestEngine(t)
	human, _, _ := heldBackForest(t, api)
	holdBackTickets(api)
	api.deps[human.Number] = append(api.deps[human.Number], *api.issues[51])

	// A second forest, reached by no edge of this event.
	other := warningsMember(90, LabelHumanTask)
	root2, tracker2 := outcomesRoot(55, "sibling root"), outcomesTracker(75, "sibling tracker")
	root2.Repository, tracker2.Repository = "o/out", "o/out"
	api.openIssues["out"] = append(api.openIssues["out"], root2, tracker2)
	api.blocks[root2.Number] = []Issue{tracker2, other}
	api.issues[other.Number] = &other
	api.deps[other.Number] = []Issue{{Number: 82, State: "closed", Repository: "o/r"}}

	eng.recordForests()
	if humans, _, err := eng.HeldBackSplit(); err != nil || len(humans) != 2 {
		t.Fatalf("held_by_humans before the close = %+v, %v, want both forests' waits", humans, err)
	}
	readsBefore := api.callCount("IssueDependencies:r/90")

	api.issues[human.Number].State = "closed"
	rows := api.blocks[51]
	for i := range rows {
		if rows[i].Number == human.Number {
			rows[i].State = "closed"
		}
	}
	eng.HandleEvent(Event{Type: EventIssueClosed, Repo: "o/r", Kind: KindIssue, Number: human.Number, Sender: "alice"})

	humans, _, err := eng.HeldBackSplit()
	if err != nil {
		t.Fatalf("HeldBackSplit: %v", err)
	}
	if len(humans) != 1 || humans[0].Number != other.Number {
		t.Errorf("held_by_humans after the close = %+v, want the untouched forest's wait alone", humans)
	}
	if n := api.callCount("IssueDependencies:r/90") - readsBefore; n != 0 {
		t.Errorf("the event cost the untouched forest %d member read(s), want none", n)
	}
}
