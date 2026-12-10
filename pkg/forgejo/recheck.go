package forgejo

import (
	"fmt"
)

// The re-check is the invalidation map's consumer on the event path: the
// objects a delivery could have made ready, beside the object whose delivery
// arrived, are decided within that delivery rather than on the next sweep tick
// (§forgejo/webhook/the-re-check, §forgejo/decisions/invalidation-map). Every
// one of them goes through the path every other decision goes through, so the
// sweep and the event path cannot answer one state two ways and the guards over
// the object whose delivery arrived are the guards over the object reached.

// maxRecheckObjects bounds the objects one delivery re-checks. The reached set
// is the cascade's legs that did not land, and the walk that assembled them is
// bounded by maxCascadeWalkReads — but each re-checked object pays a full
// re-fetch where the walk paid about one read to reach it, so the objects the
// re-check may re-fetch are a quarter of that bound: a delivery's whole re-check
// then costs it no more reads than the graph walk beside it is already bounded
// to. An object the budget cannot pay is recorded as left to the sweep, which
// is what every other read this package declines to buy resolves to
// (§forgejo/decisions/unblock-cascade, §forgejo/webhook/the-re-check,
// s-git/maitred#295).
const maxRecheckObjects = maxCascadeWalkReads / 4

// recheckReadied re-checks the objects a delivery's entry named, each under its
// own key's lock. It runs once the delivered key's lock is released, so a
// re-check holds one key's lock at a time and never the delivered key's with it,
// and two deliveries re-checking each other cannot deadlock
// (§forgejo/webhook/serialisation). Each object reached spends one unit of the
// delivery's re-check budget, so the fan-out the map opens is priced rather than
// paid on demand.
func (e *Engine) recheckReadied(cause Event, reached []Key) {
	inv, ok := eventInvalidations[cause.Type]
	if !ok || len(inv.ready) == 0 {
		return // nothing readied, or no entry at all: the delivery decides its object alone
	}
	if inv.over != overNewlyUnblocked {
		return // the entry names the delivered object, which the pipeline just decided
	}
	budget := maxRecheckObjects
	for _, k := range reached {
		if err := chargeRead(&budget, k.Repo, k.Number); err != nil {
			e.recordDecision(k, recheckEvent(k), State{}, recheckRecord(&cause, holdOffRecheckBudget(k)))
			continue
		}
		e.recheck(cause, k)
	}
}

// recheckEvent is the synthetic current-state event a re-check decides with:
// the sweep's own event shape, carrying no sender, so the guards that read a
// delivery's actor stay inert on this path
// (§forgejo/reconciliation/the-sweep, §forgejo/decisions/loop-prevention).
func recheckEvent(k Key) Event {
	return Event{Type: EventReconcile, Repo: k.Repo, Kind: k.Kind, Number: k.Number}
}

// holdOffRecheckBudget is the record of a reached object this delivery leaves to
// the tick because its re-check budget is spent: nothing failed, the delivery
// simply will not pay another re-fetch, and the sweep decides the object on the
// same rows it would have decided it on anyway
// (§forgejo/webhook/the-re-check, §forgejo/reconciliation/the-sweep).
func holdOffRecheckBudget(k Key) Decision {
	return holdOff(fmt.Sprintf("re-check budget spent before %s; the reconciliation sweep asks again", k.String()))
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
