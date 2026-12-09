package forgejo

// The guards over the invalidation map (§forgejo/decisions/invalidation-map).
//
// The map is the engine's one statement of which decision events can leave
// which actions newly ready, so the guards keep it a statement the enums and
// the declarations answer to rather than prose beside them:
//
//   - every event type the engine receives has an entry, and an event it never
//     receives has none — the difference "no entry" and "an entry naming
//     nothing" exists to keep;
//   - every action the enum names is answered for, and no entry names an
//     action the enum does not have;
//   - a close enters the map through the same relation as any other event,
//     naming the issues it newly unblocks rather than itself;
//   - every input the silent list names is a fact each action it names
//     declares, so the list cannot promise a read no declaration makes; and
//   - an action no event readies is named by the silent list, so the answer
//     "nothing, and the sweep is the detector here" is never left unsaid.

import (
	"slices"
	"testing"
)

// everyEventType is the event enum read from the source that declares it, for
// the guards that walk every event: a list beside the enum is one a new event
// type can miss (§forgejo/decisions/inputs).
var everyEventType = readEventTypeEnum()

func TestInvalidationMapAnswersEveryEventTheEngineReceives(t *testing.T) {
	for _, et := range everyEventType {
		if _, ok := eventInvalidations[et]; !ok {
			t.Errorf("event type %q has no entry, so one reading cannot answer what it readies", et)
		}
	}
	names := make([]EventType, 0, len(everyEventType))
	for _, et := range everyEventType {
		names = append(names, et)
	}
	for et := range eventInvalidations {
		if !slices.Contains(names, et) {
			t.Errorf("the map has an entry for %q, which the event enum does not name", et)
		}
	}
	if _, ok := eventInvalidations[EventType("push")]; ok {
		t.Error("a delivery the event mapping ignores has an entry; an ignored delivery is stated by having none")
	}
}

func TestInvalidationMapAnswersEveryAction(t *testing.T) {
	for _, a := range everyAction {
		if !someEntryReadies(a) {
			t.Errorf("action %q is named by no entry, so no event answers for it", a)
		}
	}
	for et, entry := range eventInvalidations {
		for _, a := range entry.ready {
			if !slices.Contains(everyAction, a) {
				t.Errorf("entry %v names %q, which the action enum does not name", et, a)
			}
		}
	}
}

func TestEntryNamingNothingIsNotAnAbsentEntry(t *testing.T) {
	entry, ok := eventInvalidations[EventPRClosed]
	if !ok {
		t.Fatal("a closed pull request has no entry; it arrives and readies nothing, which is an entry naming nothing")
	}
	if len(entry.ready) != 0 {
		t.Errorf("a closed pull request readies %v; it dispatches nothing", entry.ready)
	}
}

func TestACloseEntersTheMapLikeEveryOtherEvent(t *testing.T) {
	want := []Action{ActionImplement, ActionSync, ActionWrapUp}
	for _, close := range []EventType{EventIssueClosed, EventPRMerged} {
		entry, ok := eventInvalidations[close]
		if !ok {
			t.Fatalf("close %v has no entry", close)
		}
		if entry.over != overNewlyUnblocked {
			t.Errorf("close %v is stated over the object that closed, not the issues it newly unblocks", close)
		}
		got := append([]Action(nil), entry.ready...)
		slices.Sort(got)
		if !slices.Equal(got, want) {
			t.Errorf("close %v readies %v, want %v", close, got, want)
		}
	}
	for et, entry := range eventInvalidations {
		unblocks := entry.over == overNewlyUnblocked
		isClose := et == EventIssueClosed || et == EventPRMerged
		if unblocks && !isClose {
			t.Errorf("event %v is stated over the issues a close unblocks, though it closes nothing", et)
		}
		if isClose && !unblocks {
			t.Errorf("close %v is stated over its own object; a close readies the issues it newly unblocks", et)
		}
	}
}

func TestSilentInputsNameFactsTheyDeclare(t *testing.T) {
	for input, readies := range silentInputs {
		if len(readies) == 0 {
			t.Errorf("silent input %q names no action, so the sweep catches nothing there", input)
		}
		for _, a := range readies {
			decl, ok := actionDecls[a]
			if !ok {
				t.Errorf("silent input %q names %q, which carries no declaration", input, a)
				continue
			}
			if !slices.Contains(decl.inputs, input) {
				t.Errorf("silent input %q names %q, whose declaration does not name that input", input, a)
			}
		}
	}
}

func TestAnActionNoEventReadiesIsLeftToTheSweepByName(t *testing.T) {
	for _, a := range everyAction {
		if someEntryReadiesApartFromTheSweep(a) {
			continue
		}
		if !someSilentInputNames(a) {
			t.Errorf("action %q is readied by no event and named by no silent input, so nothing says the sweep detects it", a)
		}
	}
}

// someEntryReadies reports whether any event entry names the action.
func someEntryReadies(a Action) bool {
	for _, entry := range eventInvalidations {
		if slices.Contains(entry.ready, a) {
			return true
		}
	}
	return false
}

// someEntryReadiesApartFromTheSweep reports whether an event other than the
// sweep's synthetic current-state event names the action.
func someEntryReadiesApartFromTheSweep(a Action) bool {
	for et, entry := range eventInvalidations {
		if et != EventReconcile && slices.Contains(entry.ready, a) {
			return true
		}
	}
	return false
}

// someSilentInputNames reports whether the silent list names the action among
// those an input moving with no delivery leaves to the sweep.
func someSilentInputNames(a Action) bool {
	for _, readies := range silentInputs {
		if slices.Contains(readies, a) {
			return true
		}
	}
	return false
}
