package forgejo

import (
	"fmt"
	"slices"
)

// The re-check is the invalidation map's consumer on the event path: the
// objects a delivery could have made ready, beside the object whose delivery
// arrived, are decided within that delivery rather than on the next sweep tick
// (§forgejo/webhook/the-re-check, §forgejo/decisions/invalidation-map). Every
// one of them goes through the path every other decision goes through, so the
// sweep and the event path cannot answer one state two ways and the guards over
// the object whose delivery arrived are the guards over the object reached.

// recheckReadied re-checks the objects a delivery's entry named, each under its
// own key's lock. It runs once the delivered key's lock is released, so one
// delivery never holds two keys' locks at once and two deliveries re-checking
// each other cannot deadlock (§forgejo/webhook/serialisation).
func (e *Engine) recheckReadied(cause Event, reached []Key) {
	inv, ok := eventInvalidations[cause.Type]
	if !ok || len(inv.ready) == 0 {
		return // nothing readied, or no entry at all: the delivery decides its object alone
	}
	if inv.over != overNewlyUnblocked {
		return // the entry names the delivered object, which the pipeline just decided
	}
	for _, k := range reached {
		e.recheck(cause, k)
	}
}

// reachedKeys are the objects a delivery reached whose row the cascade's
// emission left for the sweep: an emission that landed has already decided the
// object the entry named, and one that held off handed the question on —
// which is why an issue the emission names a reserved label for is commissioned
// here rather than waiting out the interval (§forgejo/decisions/unblock-cascade,
// §forgejo/webhook/the-re-check). A landing set is not among them: its
// candidate's leg re-decides the grouping issue through the set's own row, and
// the whole-set read that row pays is bounded by the walk's own necessary
// condition (§forgejo/decisions/sync-set).
func reachedKeys(d Decision, landed []Key) []Key {
	var keys []Key
	for _, cd := range d.Cascade {
		if cd.Action == ActionSync || slices.Contains(landed, cd.Key) {
			continue
		}
		keys = append(keys, cd.Key)
	}
	return keys
}

// recheck decides one object the delivery reached. It is the same decision, not
// a second one: the object is reached with the synthetic current-state event
// the sweep feeds (§forgejo/reconciliation/the-sweep), so the rows answering it
// are the rows its own state calls for, digest gates included, and the next
// sweep finds nothing new for it. The repository holding the reached object —
// never the one whose close rooted the walk — is what the remit test and
// admissibility judge, and the read is not paid where those roles already
// answer (§forgejo/webhook/repository-roles).
func (e *Engine) recheck(cause Event, k Key) {
	if k == cause.KeyOf() {
		return // never a second decision of one object in one delivery
	}
	ev := Event{Type: EventReconcile, Repo: k.Repo, Kind: k.Kind, Number: k.Number, Sender: cause.Sender}
	r, err := e.repoRoles(k.Repo)
	if err != nil {
		e.recordDecision(k, ev, State{}, recheckRecord(&cause, holdOffScopeUnknown(k.Repo, err)))
		return
	}
	if !r.any() {
		e.recordDecision(k, ev, State{}, recheckRecord(&cause, holdOffOutOfRemit(k.Repo)))
		return
	}
	e.store.WithKeyLock(k, func() {
		e.decideUnderLock(k, ev, r, &cause)
	})
}

// recheckRecord names the delivery a decision was reached through, so the
// decision log tells a re-check from the object's own event and shows a
// re-check that decided nothing; a nil cause is the object's own delivery
// (§forgejo/observability/the-decision-log, §forgejo/webhook/the-re-check).
func recheckRecord(cause *Event, d Decision) Decision {
	if cause == nil {
		return d // the object's own delivery: its record needs no such prefix
	}
	d.Reason = fmt.Sprintf("re-check readied by %s#%d (%s): %s", cause.Repo, cause.Number, cause.Type, d.Reason)
	return d
}
