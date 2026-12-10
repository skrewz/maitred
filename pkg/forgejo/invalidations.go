package forgejo

// The invalidation map (§forgejo/decisions/invalidation-map) is the engine's
// one statement of which decision events can leave which actions newly ready.
//
// Every decision asks two questions — are this action's inputs satisfied, and
// has the watermark already recorded the digest they fold — and the second is
// answered today wherever an object with a delivery is reached, or wherever
// the sweep arrives. This table answers the other half: what an event could
// have readied, beside the object it was delivered for. It is the general
// shape of the question the unblock cascade already answers for one event type
// (§forgejo/decisions/unblock-cascade), so a close enters here as any other
// event does, over the issues it newly unblocks rather than over the object
// that closed.
//
// The event path consults it as a delivery ends, to ask what that delivery
// could have left newly ready beside the object whose delivery arrived, and
// decides the objects it names through the same path every other decision goes
// through (§forgejo/webhook/the-re-check). What the map never does is decide:
// no row and no predicate lives here, so an event answered through the decision
// function gives the dispatches and hold-offs the transition rows give it,
// whichever objects the delivery reaches
// (§forgejo/decisions/the-decision-function,
// §forgejo/decisions/transition-table).
var eventInvalidations = map[EventType]invalidation{
	// The issue-path rows an issue's own delivery can leave ready. The
	// `implement` row is readied by an opening and by an unblock, never by
	// an activity: a label the seeding window hangs on comes off as a
	// labels-changed delivery, which the activity row turns into
	// `reassess`, and the sweep is what dispatches the newly dispatchable
	// member (§forgejo/decisions/commissioning, s-git/maitred#135).
	EventIssueOpened: {
		ready: []Action{ActionImplement, ActionDecompose, ActionTeardownForest},
	},
	// An edit or a label change also asks the `forest-review` row of the
	// tracker it relabels, which a comment never does
	// (§forgejo/decisions/transition-table, s-git/maitred#279).
	EventIssueEdited: {
		ready: []Action{ActionReassess, ActionDecompose, ActionTeardownForest, ActionForestReview},
	},
	EventIssueLabelsChanged: {
		ready: []Action{ActionReassess, ActionDecompose, ActionTeardownForest, ActionForestReview},
	},
	EventIssueCommented: {
		ready: []Action{ActionReassess, ActionDecompose, ActionTeardownForest},
	},
	// A close readies nothing of the object that closed and everything the
	// graph now lets move: the issues it newly unblocks, dispatched
	// `implement`, the `outcome` tracker among them dispatched `wrap-up`,
	// and the open sync issue it visits as a landing-set candidate
	// (§forgejo/decisions/unblock-cascade, §forgejo/decisions/sync-set).
	EventIssueClosed: {
		ready: []Action{ActionImplement, ActionWrapUp, ActionSync},
		over:  overNewlyUnblocked,
	},
	EventPROpened: {
		ready: []Action{ActionReview, ActionRebase},
	},
	EventPRSynced: {
		ready: []Action{ActionReview, ActionRebase},
	},
	// The review event is the pull-request path's richest delivery: it
	// advances the fan-out's outstanding lenses, turns a chain's feedback
	// into `fix-feedback`, applies the merge gate, and emits the member's
	// landing set for its grouping issue
	// (§forgejo/decisions/review-lenses, §forgejo/decisions/merge-gate,
	// §forgejo/decisions/sync-set).
	EventPRReviewed: {
		ready: []Action{ActionReview, ActionFixFeedback, ActionMergeOrWait, ActionSync},
	},
	EventPRMerged: {
		ready: []Action{ActionImplement, ActionWrapUp, ActionSync},
		over:  overNewlyUnblocked,
	},
	// A pull request closed without merging arrives, decides nothing, and
	// readies nothing: the entry names nothing so that it is told apart
	// from a delivery the event mapping never turns into an event at all
	// (§forgejo/webhook/event-mapping).
	EventPRClosed: {},
	// A general comment on a pull request decides as the sweep's pull-request
	// path does, so the same rows stand ready afterwards
	// (§forgejo/decisions/transition-table).
	EventPRCommented: {
		ready: []Action{ActionReview, ActionFixFeedback, ActionMergeOrWait, ActionRebase},
	},
	// The sweep decides every object afresh, so it is the entry that readies
	// every action — and, for an action no other entry names, the entry that
	// says so out of the pair (§forgejo/reconciliation/the-sweep).
	EventReconcile: {
		ready: []Action{
			ActionImplement, ActionReassess, ActionReview, ActionFixFeedback,
			ActionMergeOrWait, ActionRebase, ActionDecompose, ActionWrapUp,
			ActionSync, ActionTeardownForest, ActionForestReview,
		},
	},
}

// invalidation is one event type's entry: the actions the event can leave
// newly ready, and whose actions those are.
type invalidation struct {
	// ready names every action the event can make newly ready. An entry
	// naming none is a delivery that decides nothing; a delivery the engine
	// never receives has no entry at all (§forgejo/webhook/event-mapping).
	ready []Action
	// over says whose objects the actions listed are asked over. The zero
	// value is the event's own object, which is what every delivery but a
	// close reaches.
	over readyOver
}

// readyOver names the objects an entry's actions are re-asked over.
type readyOver uint8

const (
	// overEventObject is the object the delivery is about.
	overEventObject readyOver = iota
	// overNewlyUnblocked is every issue a close leaves with all its
	// blockers closed — the objects a walk over the graph reaches, never the
	// object that closed (§forgejo/decisions/unblock-cascade).
	overNewlyUnblocked
)

// silentInputs completes the map by naming the inputs that move with no
// delivery at all, and the actions each leaves to the reconciliation sweep.
// Where an input stands here, the event path will never be the thing that
// notices, so the sweep is that row's primary detector rather than a backstop
// for an event path that never fires (§forgejo/reconciliation/the-sweep).
// Each key is a fact of §forgejo/decisions/inputs, and each action named
// declares it; the guard over that keeps the list from promising a read no
// declaration makes (§forgejo/decisions/actions).
var silentInputs = map[string][]Action{
	// A base branch moving makes a pull request mergeable, or no longer
	// mergeable, and no delivery says so.
	"PR.mergeable": {ActionReview, ActionFixFeedback, ActionMergeOrWait, ActionRebase},
	// A review standing dismissed — a verdict voided by the forge, not by
	// any event the engine receives — empties a lens's standing at head.
	"reviews": {ActionReview, ActionFixFeedback, ActionMergeOrWait},
	// A blocking edge is authored by a person or by the decomposer: the
	// engine's client writes none, so an edge added or removed moves a
	// blocker's standing over the issue it gates with no delivery for that
	// issue (§forgejo/decisions/transition-table, s-git/maitred#259).
	"blockers.states": {ActionImplement, ActionReassess, ActionWrapUp, ActionForestReview, ActionDecompose},
	// The same authorship seen from the root that orders a forest deleted:
	// the member that arrives or goes quiet is a fact of the edges.
	"blocked downstream edges": {ActionTeardownForest},
	// A membership edge, and a member's own delivery, are facts of the set
	// rather than of any object the delivery is about. A member's review
	// standing is named too, since a dismissal — like a base branch moving —
	// carries nothing (§forgejo/decisions/sync-set).
	"sync members":        {ActionSync},
	"members' PRs":        {ActionSync},
	"members' PR reviews": {ActionSync},
	// A connected issue's delivery is about that issue and never about the
	// pull request whose merge gate reads it, so the gate notices on the next
	// review, PR comment or sweep (§forgejo/decisions/merge-gate).
	"connected issues":            {ActionMergeOrWait},
	"connected issues' blockers":  {ActionMergeOrWait},
	"connected issues' sync sets": {ActionMergeOrWait},
}
