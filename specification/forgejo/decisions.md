# Forgejo decisions

The heart of the engine: a **pure** decision function that maps a
Forgejo event, the re-fetched state, and the watermark to a decision.
No I/O — the function never touches the network or the disk; its
inputs are the re-fetched state (Forgejo is the source of truth) and
the watermark (§forgejo/state/watermark).

## The decision function

`Decide(event, state, watermark) -> Decision`.

- **Event** — the notification: its type, the affected object (repo,
  kind, number), and the sender's login.
- **State** — the re-fetched authoritative state of the affected
  object, plus the blocker-graph data the unblock cascade needs.
- **Watermark** — the last dispatch recorded for the object's key, or
  none.

A **Decision** is either a **dispatch** — a named action for the
event's own object — or a **hold-off**; both carry a human-readable
**reason** (it is logged with every decision). A decision carries no
walk over the graph: what a close readies is one entry of the
invalidation map, and the pipeline — not the decision — resolves that
entry over the graph the re-fetch read, so a close's own decision says
only what the object that closed decided
(§forgejo/decisions/invalidation-map, §forgejo/webhook/the-pipeline,
s-git/maitred#256). A row may still emit a **landing set** beside its
own object, since the set's grouping issues arrive with the state this
function is given (§forgejo/decisions/sync-set).

When the event and the re-fetched state disagree (out-of-order or
stale delivery), the **state wins**: a transition whose preconditions
the state does not satisfy holds off.

The engine's own scope is tested **ahead** of this function, in the
pipeline (§forgejo/webhook/repository-roles, §forgejo/webhook/the-scope-cache):
an event whose repository holds no maitred role holds off with the
reason `repo <name> holds no maitred role (neither maitred-enabled nor
maitred-outcomes-repo)` and never reaches `Decide`;
whether an action is *admissible* in the roles of the repository holding
the object is applied by the pipeline after `Decide`
(§forgejo/webhook/the-pipeline). Either way the function stays pure —
repository roles are not among its inputs. When
the engine cannot establish scope because the repository listing failed,
the hold-off reason instead says the repository's scope **could not be
proven** and names the failure that left it unread
(`scope of repo <name> could not be proven — ...`), keeping exclusion
and API failure distinguishable in the decision log
(§forgejo/observability/the-decision-log, s-git/maitred#261).

## Commissioning

*Commissioning* is the specification's word for the human's gate. An ideation
issue carries the reserved `ideation` label while the human still owns the
idea; its closure **commissions** the forest, and that closure is what makes
every member startable (§forgejo/decisions/transition-table). The word
*release* is not used for this gate: it would name both the human's lift-of-hold
and a blocker closing, and those gate different things — commissioning lifts the
human's hold, unblocking says a blocker closed.

## Forest teardown

`teardown-forest` is the human's order to **un-make a forest**. It is a
modifier of the root row and nothing else: an open `ideation` issue that
also carries it dispatches `teardown-forest` where it would otherwise
dispatch `decompose`, and the decomposer deletes the member issues and
sets that root created, retracting the edges as it goes. **No tracker is
deleted**: the order tears down every other member and leaves any tracker it
reaches standing, its own forest's included. The root itself is never deleted
— it is the human's issue, and the human closes it once the teardown is
reported.

**A switch, not a message.** The label states what to do *now*; it
carries no history and no verdict on the idea, and both of its
transitions are ordinary events on the same root. **Adding** it orders
the teardown; **removing** it leaves an open `ideation` root, which is
the root row, which dispatches `decompose`
(§forgejo/decisions/transition-table). A human flips it often and
cheaply — an empty teardown is a run that deletes nothing, a rebuilt
forest is one curation run, and either can be reversed with the same two
clicks — so the engine draws no inference from the direction a label
moved, and offers no hold-off waiting for prose to explain what the
label already states. The two rows never fight: teardown wins while the
label stands and the root row resumes the moment it does not. The order
is a modifier of the root's row and, beside that row, of the tracker's
own curation hold-off alone: a tracker whose root stands under the order
holds `decompose` off naming that order, that root's row being the
order's and the forest retiring rather than being re-curated
(§forgejo/decisions/actions, s-git/maitred#319). Every other tracker row
is untouched — a tracker an ordered root gates is read by
`forest-review` as any other forest carrying neither verdict label would
be, and while the deletion runs the close of that spared tracker is held
off by the root's own open edge and by nothing else
(s-git/maitred#301).

**Pre-closure only.** An `ideation` issue's closure *commissions* the
forest (§forgejo/decisions/commissioning), and commissioning is one way.
A closed root holds off on every row, teardown label included: the
forest it made is history, its members may have landed, and no label
retroactively un-happens a commission.

**Idempotent by construction.** The trigger is a state relation — the
label standing on an open root — so the sweep re-fires it until the
forest is gone (§forgejo/reconciliation/rows-that-re-fire-at-a-digest-they-cannot-move), and a run
that finds nothing left deletes nothing and says nothing. Re-running the
teardown is therefore the recovery from a teardown that died half way
through, which is why the engine re-fires rather than trusting one
delivery.

**What the label cannot reach.** On an issue carrying no `ideation`
label the label decides nothing: it is no kind of work item and it
retires no ticket. The decision holds off naming that the label modifies
the root row, so a misapplied teardown reads in the decision log as a
misapplied teardown rather than waking the implementer on the very
ticket the human meant to retire.

**One root names the forest, and only through its membership edges.** The
dispatch carries a single issue, so the forest is **exactly** the issues the
recorded `blocks` edges out of that root reach — a membership edge is what
makes a member, and the enumeration is one hop, not a closure. A work-order
edge between two members orders work and admits no member; an edge out of a
tracker gates work belonging to whichever forest asked for that dependency,
and admits no member either. The repository names nothing — other roots share
it; the labels name nothing — they are shared vocabulary, not a membership
test; and the root's prose names nothing, however many numbers it cites. An
issue that another root also blocks belongs to that forest: this order
retracts the edge and leaves the issue, because deletion is the one act no
cascade rehearses and no watermark can undo. The traversal rules live in the
canned prompt (§forgejo/config/canned-prompts); the boundary belongs here so
the contract the engine offers — one root, its membership edges, nothing
inferred — is specified rather than implied.

**The engine counts what the order can delete.** Whether a forest still stands
is not a matter of opinion: the root blocks members the order would delete, or
it blocks none. A root carrying the order therefore has its **downstream**
edges read on the re-fetch — one `IssueBlocks` hop, and only when both labels
are present, so an ordinary root pays nothing — and the count is of the issues
that hop names **other than an `outcome` tracker**: a tracker survives the
order, so its membership edge is a standing edge that says nothing about
whether a forest remains. A root whose only downstream edge reaches its tracker
dispatches no agent, naming what it still blocks. This is what ends the
re-firing: the row asks again while a deletable member stands, and a
forest an earlier run tore down, or one never made, stops the asking by itself.
The spared tracker is why the count excludes trackers at all: it keeps the root
blocking one issue for the life of that root, so a count that included it would
re-fire the order on every sweep for ever — the waste this paragraph exists to
prevent. A root labelled before it was ever decomposed, the common case, would
likewise cost a run per sweep to report that there is nothing to report. The
empty forest is not a defect and not a hold-off worth an agent; the closed
member is neither, since a member that landed still owes the report the run
makes for it.

**A tracker is left in peace.** The order deletes the members that deliver
something and spares every tracker it reaches, because a tracker's outbound
edges are not this forest's. Once an outcome is worth waiting on, other graphs
point at it — an initiative, a small fix, or a member of another root blocked
by the tracker before that forest was commissioned — and deleting the issue
beneath those edges retracts them without asking, opening a gate another forest
is standing on. A tracker is therefore never deleted, by this order or by any
walk that reaches it: the record, and whatever waits behind it, stay where the
human can read them. The spared tracker stays **gated**, not finished: its
membership edge from the root survives, the order is pre-closure so that root
is open, and an open root is an open blocker — so `wrap-up` does not fire on the
emptiness the teardown just caused, and nothing downstream of the tracker moves
(§forgejo/reconciliation/rows-that-re-fire-at-a-digest-they-cannot-move). The tracker's own
curation row holds off beside it, naming the order rather than the root's
open edge, because a forest being retired is not being re-curated
(§forgejo/decisions/actions, s-git/maitred#319). The human's next act decides:
closing the root lets the cascade unblock the tracker and dispatch its
`wrap-up`; removing the label lets the next curation run rebuild the forest
onto the tracker already standing, rather than making a second one. A label
that reaches a **closed** root therefore changes nothing anywhere — a stale
label must not freeze its tracker's `wrap-up` or its curation rows forever,
naming a terminal state as though it were transient. If a commissioned forest
must be retired, the human reopens the root or the label is removed; the label
has no power past the gate.

**Deletion is a right the engine does not hold, and cannot check.** Deleting an
issue is not the same right as creating one: a forge grants it to owners, and to
collaborators holding admin on that repository, and to nobody else. Here that grant
is held **per repository, by allowlist** — an account with admin across the
organisation is a wider risk than a forest left standing, and no unit-scoped
permission expresses "admin, but only for issues". So the permission is a fact about
the *dispatched identity*, not about the decision, and the engine neither holds nor
can probe it: it has no write access of any kind. The canned prompt therefore proves
the right **before it creates** (§forgejo/config/canned-prompts) — one read of every
repository a create would land in, and the whole commission refused if any one of
them withholds it — so the refusal surfaces while the forest is still an idea rather
than after six members exist in a repository the persona cannot empty. A teardown
that is refused anyway reports the repositories that refused it, changes nothing, and
is asked again next sweep, because a standing forest is an instruction and the engine
has no way to tell a refusal that will pass tomorrow from one that never will.

## Actions

**An action is a predicate over a declared input set, watermarked on the
digest of that set.** This section is where that shape is stated once;
every other section that needs it refers here rather than restating it.

The action names form the enum the engine config maps to canned
prompts. Each action carries exactly one declaration in the decision
code: its input set — named in the vocabulary of
§forgejo/decisions/inputs —, its ready predicate over that set, and the
digest the fold of that set gives. The decision path reaches an
action's predicate and digest through that declaration, so no row
states those facts beside it a second time. The digest a declaration
gives is the one value its dispatch is watermarked on, the decision log
names, the task's dedup key carries and the re-fire bound is a rate on,
so re-keying an action edits this declaration and nothing beside it —
the tests keep those four answering with the value the declaration
derives (§forgejo/state/watermark, s-git/maitred#259). A declaration
names the facts its predicate reads — state facts, event facts and
configuration inputs alike — plus, on the issue rows that carry one, the
activity timestamp the fold states and no predicate reads
(§forgejo/decisions/inputs). The fold states each fact a declaration
names and nothing beside it, except the event facts and configuration
inputs §forgejo/decisions/inputs says fold nothing; the pull-request
rows fold the head, the chain at head and the set's readiness rather
than naming a forge revision as a shortcut, so one state answers one
digest whichever path asked (s-git/maitred#260).

The predicate is the only seat a hold-off's or a dispatch's reason is
written from, and it answers **three ways** over the declared inputs:
**satisfied**, **unsatisfied**, or **unproven** — the engine having
failed to read the input at all. An unproven answer is never satisfied:
the row holds off naming the input that could not be proven and the
read that failed, the next sweep is asked again, and a failed read is
never the empty listing it would have stood for
(§forgejo/decisions/inputs, s-git/maitred#261). An unsatisfied answer
names the declared inputs the state did not satisfy; an answer the
watermark's digest has already recorded reads as **inputs unchanged**,
never as the action having already been dispatched
(§forgejo/observability/the-decision-log). No row states a hold-off
beside its declaration in words of its own, and none dispatches while
its predicate is unsatisfied or its answer unproven.

Two checks keep this table and the code from drifting apart, each run
from the repository's ordinary test targets, each failing loudly rather
than passing when the source or the enum it reads cannot be read: an
action the enum names that carries no declaration cannot dispatch, and
the refusal names the action; and the check over a predicate's reads
refuses, by file, field and action, a read of a fact its declaration does
not name — and an activity-timestamp read whatever the declaration says,
since the fold states it and no predicate reads it
(§forgejo/decisions/inputs, s-git/maitred#263). The Inputs column below
names each action's declared set, in lockstep with the declaration that
records it (§forgejo/decisions/inputs, s-git/maitred#264).

| Action | Dispatched when | Inputs |
|---|---|---|
| `implement` | the issue is open, unblocked (all its blockers closed), has no open pull request auto-closing it, carries no reserved label and does not carry `forest-seeding`, and is not an `outcome` tracker (one that becomes unblocked is a `wrap-up` candidate) — the issue was opened, became unblocked, or was reconciled into that state; **the row is state-governed on every path, dispatching on the digest of these inputs rather than on any timestamp, and a digest the watermark already records re-fires at the re-fire bound's pace**, so an attempt that died before opening a connected pull request recovers within one interval (§forgejo/reconciliation/the-state-is-the-watermark, §forgejo/decisions/loop-prevention, §forgejo/decisions/commissioning, s-git/maitred#259). Where a forest claims the work item — an `ideation` root stands among its blockers and that root blocks an open `outcome` tracker — the row's **last leg** is the forest's standing approval, read member by member and never by a clock: `unapproved-forest` holds every member of the forest, `approved-forest` releases exactly the members its coverage record carries and holds any member the forest gained since that record, and under neither verdict the record alone decides — a member it covers carries on, one gained since any approval waits for the read the verdict will come from, and where no approval has ever stood the member is dispatched exactly as before, a review being no prerequisite for work to start (s-git/maitred#332). With no forest reviewer identity declared the read the wait would end with belongs to no login, the row that owes it is inert, and no member waits on it (§forgejo/config/forest-reviewer-identity). A forest whose root blocks no open tracker reads no verdict at all, and an issue no forest claims pays no read: a verdict stands on no object that does not stand (s-git/maitred#332) | `issue.state`, `issue.labels`, `issue.updated_at`, `blockers.states`, `connected PRs`, `forest approval gate`, `config.forest reviewer identity` |
| `reassess` | an open issue with no open blockers was edited, had its labels changed, or received a comment authored by anyone other than the account `engine_account` names or the configured decomposer identity (the prompt decides whether to implement), and it carries no reserved label — the **forest approval gate holds nothing off on this row**: it dispatches an agent to read the issue rather than starting implementation work itself, and what that prompt says about a member its forest's approval does not cover is the other member of this forest's change (s-git/maitred#332, s-puppet#420) — **the row is state-governed on every path, dispatching on the digest of these inputs, so a comment the fold excludes fires nothing, a comment it counts fires at once, and a comment that arrives in the same moment as another input fires once, the re-fire bound spacing the second arrival. An edit moves the row through the description it rewords; an edit that moves no declared fact — a title reworded alone, which no fold states — dispatches nothing until another input moves** (§forgejo/decisions/loop-prevention, §forgejo/config/engine-account, §forgejo/config/decomposer-identity, §forgejo/reconciliation/the-state-is-the-watermark, s-git/maitred#262) | `issue.state`, `issue.labels`, `issue.body`, `issue.comments`, `blockers.states`, `config.decomposer identity`, `config.engine account`, `event.type`, `event.sender` |
| `review` | the **fan-out over the configured lenses**: a mergeable PR opened, or synced, dispatches each lens with no undismissed review at the head (§forgejo/decisions/review-lenses); so does an open mergeable PR carrying the `trigger-review` label, at the current revision (§forgejo/decisions/label-triggered-review)— **the fan-out is owed per lens, on every path**: a lens with no undismissed review at head is owed the dispatch whatever else moved, and one whose report landed is not owed it whatever else moved; the re-fire of a lens still owed is paced by the re-fire bound on that lens's own digest (§forgejo/decisions/review-lenses, §forgejo/reconciliation/rows-that-re-fire-at-a-digest-they-cannot-move) | `PR.state`, `PR.mergeable`, `PR.head sha`, `PR.labels`, `reviews` **scoped to the lens**, `config.review lenses`, `event.type`, `event.sender` |
| `fix-feedback` | every configured review lens has reported at the PR's current head and the reports are not all approvals (§forgejo/decisions/review-lenses) — **and** the PR's author is the configured implementer identity; a PR authored by anyone else holds off, its feedback theirs to fix (§forgejo/config/implementer-identity, §forgejo/decisions/loop-prevention, s-git/maitred#143); while any lens has not reported at head the action holds off naming the outstanding lenses, whose dispatches the fan-out row advances; **state-governed on every path**, the chain reporting feedback at the current head being a state no dispatch of this row can move, its re-fire paced by the re-fire bound (§forgejo/reconciliation/rows-that-re-fire-at-a-digest-they-cannot-move) | `PR.state`, `PR.mergeable`, `PR.head sha`, `PR.author`, `reviews`, `config.review lenses`, `config.implementer identity`, `event.type` |
| `merge-or-wait` | **every configured lens holds an undismissed approval at the PR's current head**, no reviewer's latest undismissed review at head is a non-approval (§forgejo/decisions/review-lenses), **the issue its body closes carries the `agentic-auto-merge` opt-in** — the label is a precondition of the dispatch on every path, so an approved PR whose delivered issue carries no merge opt-in holds off, its reason naming the missing label and the connected issues (§forgejo/decisions/merge-gate, s-git/maitred#179, s-git/maitred#228) — **and no connected issue has an open blocker** — the merge gate (§forgejo/decisions/merge-gate); the merge policy is the prompt's; never for a PR whose connected issue is a member of an open sync set — landing is the set's decision (§forgejo/decisions/sync-set); a labelled member of no open set — its set retired — reads as stale authoring, not a gate, and the merge gate decides on (§forgejo/decisions/sync-set); **state-governed on every path** when the issue its body closes carries `agentic-auto-merge` — an approved opted-in PR sits at a frozen head, so the row dispatches at the digest the watermark records and the re-fire bound spaces it, which is what keeps a merge run that died recoverable (§forgejo/reconciliation/rows-that-re-fire-at-a-digest-they-cannot-move, §forgejo/decisions/loop-prevention) | `PR.state`, `PR.mergeable`, `PR.head sha`, `reviews`, `connected issues`, `connected issues' blockers`, `connected issues' sync sets`, `config.review lenses`, `event.kind`, `event.repo`, `event.number` |
| `rebase` | an open PR is not mergeable (conflicts); **the row is state-governed on every path**, an unmoved head being a fact the fold carries, so a rebase that died recovers within one interval at the re-fire bound's pace (§forgejo/reconciliation/the-state-is-the-watermark, §forgejo/decisions/loop-prevention) | `PR.state`, `PR.mergeable`, `PR.head sha`, `event.type` |
| `decompose` | an open issue carrying the `ideation` label was opened, edited, had its labels changed, or received a comment authored by anyone other than the configured decomposer identity (§forgejo/decisions/loop-prevention, s-git/maitred#147); or an open `outcome` tracker received such a comment — the tracker is the forest's other **carrier**, the two carriers being the root that commissions the forest and the tracker that reports on it, and a comment on either asks the same gate on the event path whatever the standing of the root that gates the tracker (s-git/maitred#319). A carrier's comment row is bounded **per forest** — at most one dispatch per forest per reconcile interval, stamped on the forest's own slot whenever a gated run lands, from whichever row or carrier — so a comment on either carrier inside one interval arrives at the stamp the other's run left rather than an allowance beside it; and the tracker's comment row asks the guard fail-closed: no declared composer identity holds it off rather than read the decomposition's own report as a fact (§forgejo/decisions/loop-prevention, s-git/maitred#147, s-git/maitred#280, s-git/maitred#319); or the reconciliation sweep finds an open issue carrying the `ideation` label, or an open `outcome` tracker — a forest is under curation while one of its carriers is open, and how many of its members still block that tracker, or whether the root that gates it has closed, is no input to the row (s-git/maitred#279, s-git/maitred#319). The `teardown-forest` order is asked of the root's own row: a root carrying it is the teardown row's forest, a tracker carrying it is decided as any other tracker would be, and a tracker whose root stands under the order is held off naming that order, because a forest being retired is not being re-curated (§forgejo/decisions/forest-teardown). Every row consults the forest's **actionable-state digest gate**: the dispatch fires only when the digest moved since the store last observed it, naming the component that moved; the gate is a suppression of its own, asked before the watermark, and the event path's row for a kind-conflicting root — where the gate is unarmed — is paced by the digest of these declared inputs alone (§forgejo/decisions/actionable-state-digest, §forgejo/reconciliation/rows-that-re-fire-at-a-digest-they-cannot-move, s-git/maitred#209). The gate has a second leg beside the comparison, and it is a **presence**, not a movement: an open tracker of the forest carrying `unapproved-forest`, with no tracker carrying `approved-forest`, makes the forest eligible on the sweep **whatever else stands** — root open or closed, digest unmoved, blockers as they are — the reason naming the verdict label as what woke the row, the row state-governed so the re-fire bound spaces it and the forest's own stamp spaces every sibling row asking the same verdict, one curation run per forest per interval; `approved-forest` standing is the stable state, and attaching it dispatches no curation on either path because no verdict label folds, the comment the reviewer posts beside it being what wakes the run (s-git/maitred#302, s-git/maitred#319) | `issue.state`, `issue.labels`, `issue.body`, `blockers.states`, `forest digest gate`, `event.type`, `event.sender` |
| `wrap-up` | the reconciliation sweep finds an open issue carrying the `outcome` label with no open blockers — and, on a tracker whose forest is commissioned, with that forest's actionable-state digest unchanged, because the curation row asks first and wins where both are ready (§forgejo/reconciliation/the-state-is-the-watermark, s-git/maitred#279) — the row dispatching on the digest these inputs fold and leaving a re-fire at an unchanged digest to the re-fire bound (§forgejo/reconciliation/the-state-is-the-watermark, s-git/maitred#259); or the unblock cascade newly unblocks an open issue carrying the `outcome` label (§forgejo/decisions/unblock-cascade) — where the review the declaration reads is owed for the tracker's forest, a root-gated tracker carrying neither verdict label under a declared forest reviewer identity, the leg holds the close off naming the review, which is the sweep's row to ask, while a tracker gated by no root closes as it always did (s-git/maitred#279, s-git/maitred#301). A tracker standing under `unapproved-forest` and not under `approved-forest` has its close held off by this leg naming the verdict, not the reading: the read this leg would defer for is one the `forest-review` row below forbids while that verdict stands, so there it is curation that answers the rejection and the sweep that lands the close following that run; where the forest's digest gate could not read the verdict at all, and the run that answers it cannot be commissioned, the sweep lands the close naming the rejection it lands under, the decision log recording the veto as overridden rather than satisfied (§forgejo/decisions/transition-table, §forgejo/decisions/actionable-state-digest, s-git/maitred#309). Neither row's dispatch draws anything of its own: the forest's picture is landed by the pipeline's drawing step — the tick's step 5 for the sweep's row, the event's redraw for the cascade's — from the graph, with the tick's own render function, and a failed draw never gates the dispatch (§forgejo/reconciliation/the-tracker-block, s-git/maitred#232, s-git/maitred#274) | `issue.state`, `issue.labels`, `issue.updated_at`, `blockers.states` |
| `teardown-forest` | an open issue carrying the `ideation` label **also** carries the `teardown-forest` label, **and blocks at least one issue that is not an `outcome` tracker**: the human has ordered the forest that root commissioned to be deleted, and a member the order would delete remains to delete (§forgejo/decisions/forest-teardown); the downstream edges are among these inputs, so a member that arrived or went quiet with no delivery moves the digest the row dispatches on (§forgejo/reconciliation/the-state-is-the-watermark, s-git/maitred#259) | `issue.state`, `issue.labels`, `issue.updated_at`, `blocked downstream edges` |
| `forest-review` | the forest's open `outcome` tracker carries **neither** verdict label and the config declares a forest reviewer identity (§forgejo/config/forest-reviewer-identity, s-git/maitred#301, s-git/maitred#309) — no reviewer has read the forest, whichever way its root stands and whatever else blocks or completes the tracker. **A verdict label's presence is the whole test**, stated in the same terms the actionable-state digest states it (§forgejo/decisions/actionable-state-digest): `approved-forest` standing is the stable state, dispatching neither curation nor review, and `unapproved-forest` standing is curation's turn rather than the reviewer's — the read is held off naming that label as what holds it off, because a second read of the graph a rejection was written about answers nothing until curation has acted on that verdict (s-git/maitred#309). A tracker carrying both labels is read as standing approved, the precedence the fold states beside the digest (§forgejo/decisions/actionable-state-digest, s-git/maitred#302). The gate is the declaration's own read, not a guard beside the asking rows: a tracker gated by no root is no forest's tracker, and its rows answer as they did before (s-git/maitred#279) — and the `teardown-forest` order decides nothing here, that label modifying the root's own row and nothing else, so an ordered forest is read as any other would be (s-git/maitred#301); the verdict **is** the label's presence — a fact of the tracker the forge's label rights govern, not a signature this engine reads, so any account the forge lets label the tracker ends a forest's wait (s-git/maitred#301); **the row is state-governed on every path**: a review's own dispatch moves no fact this fold states, so a review that went nowhere re-fires at the re-fire bound's pace and a forest carrying neither verdict label is asked once per interval until a verdict lands; the read is owed **again** when a touch clears both labels — which is what a curation run does with its report where the reviewer declined the forest — that ask drawn from the state the clearing left, asked by the sweep or by the relabel that made it with no person in between, and the close either verdict deferred, the cascade's leg included, lands with the verdict it waits on (§forgejo/decisions/unblock-cascade, s-git/maitred#309). Standing under `approved-forest` has **one exception** beside the stable state, and it is a state rather than a touch: a tracker whose forest holds a member the approval's coverage record does not carry is owed the fresh read that would cover it, the dispatch naming the member and going out under the declared identity, no implementation work starting for that member meanwhile — so no member waits on a label nobody was asked to set, and the wait ends with a review the engine owes (s-git/maitred#332) | `issue.state`, `issue.labels`, `blockers.states`, `forest digest gate`, `config.forest reviewer identity` |
| `sync` | an open issue carrying the `sync` label — a **landing set**: changes that must land together — has every blocking issue either closed or standing with its delivering PR approved at head and mergeable while carrying `agentic-sync-merge`; "approved at head" is the lens gate — every configured lens holds an undismissed approval at that PR's head (§forgejo/decisions/review-lenses); dispatched from the reconciliation sweep, from the unblock cascade's sync-set candidate, and from the approval path's emission re-checked on re-fetch; **this is the pull-request path's one row a digest suppresses**, the fold of the set's own facts answering what the readiness event cannot carry (§forgejo/decisions/sync-set, §forgejo/reconciliation/the-landing-sets-row) | `issue.state`, `issue.sync label`, `issue.body`, `sync members`, `members' PRs`, `members' PR reviews`, `config.review lenses` |

Reviews are the fan-out over the configured lenses, not a configured
action entry: `review` names the fan-out's dispatch in the decision
log, one emission per lens, and `re-review` is retired with the
single-reviewer model (§forgejo/config/review-lenses). The `decompose`
row's declaration also carries the fold's component set — `root`,
`member`, `tracker`, `blocker` and `comment` — which the digest gate
reads from the declaration rather than from a list beside it
(§forgejo/decisions/actionable-state-digest), and which states no input
the predicate reads. The two **verdict labels** a forest reviewer leaves
on a tracker — `approved-forest` and `unapproved-forest` — stand in no
component: no movement of either label folds, and the fold reports the
negative verdict's **presence** beside the digest instead of folding it
(§forgejo/decisions/actionable-state-digest, s-git/maitred#302).

## Review lenses

A pull request is reviewed by the **ordered lens list** the config
declares (§forgejo/config/review-lenses). The whole model reduces to
one predicate:

> **The lenses to dispatch are the configured lenses with no
> undismissed review at the PR's current head.**

A lens's standing is read from the reviews the forge reports: the
lens — compared by its configured `identity`, exact and case-sensitive,
never inferred — has **reported** at head when it holds an undismissed
review there, and holds an **approval** at head when its latest
undismissed review there approves. The dispatch test is the report;
the approval is what the review-following gates below read.
Stale-approval dismissal is what makes a push invalidate the chain:
after a push no lens holds an undismissed review at the new head, so
the fan-out re-fires **all** of them — parallel at first, only the
invalidated ones after a push, the whole chain again whenever a fix
round ends with rejections (the fix pushes
new commits, and the push is the re-ask). The fan-out dispatches one
task per outstanding lens, in config order; the task's dedup key
carries the lens (§forgejo/webhook/the-pipeline), so three review
tasks over one head are three tasks, and a lens mid-flight when the
head moves gets at most a queued duplicate it walks away from on
seeing its own approval at head — a task wasted, not correctness
lost.

Each outstanding lens passes under its own half of the watermark —
the subject slot for its identity
(§forgejo/state/watermark) — so two lenses dispatched at the same head
do not hold each other off, and the comparison speaks only for the lens
it names. The row's selection is per lens on every path: a lens that has
reported **nothing** at head is owed the dispatch, so a dispatch that
went nowhere recovers on the next sweep, and a lens that has spoken at
head is owed none, so no sibling's report and no quiet re-fire asks it
to read the same head twice. A lens owes a dispatch at a digest its own
slot already holds, so that re-fire is state-governed and the bound
spaces it; the queue's `(action, subject, digest)` key squelches it
while the identical task is still `PENDING`
(§forgejo/decisions/loop-prevention,
§forgejo/reconciliation/rows-that-re-fire-at-a-digest-they-cannot-move,
s-git/maitred#260). While the slot
names a dispatch at the current head yet the PR carries no review by
that login anywhere, the reason says so — the state cannot tell a
dispatch still mid-flight from a mistyped `identity` that can never
report, but the operator can (§forgejo/config/review-lenses).

The review-following gates read the chain, not "the latest review":

- **fix-feedback** fires only when every lens has reported at head
  and the reports are not all approvals — a reviewer's latest
  undismissed review at head asking for changes (or a comment report,
  on the sweep's row) is feedback for the implementer. While any lens
  has not reported at head the action holds off, the reason naming
  the outstanding lenses, because a fix pushes commits and would
  silence the lenses still reading the old head.
- **merge-or-wait** fires when every lens holds an undismissed
  approval at head, no reviewer's latest undismissed review at
  head is a non-approval, **and the issue the PR's body closes
  carries the `agentic-auto-merge` opt-in** — alongside the sync-set and
  open-blocker gates it consults today
  (§forgejo/decisions/merge-gate,
  §forgejo/decisions/sync-set, s-git/maitred#179).
- A lens's own push does not re-fire **that lens**; the other lenses'
  dispatches go on (§forgejo/decisions/loop-prevention).
- The landing-set member test is the same gate over the member's
  delivering PR (§forgejo/decisions/sync-set).

The `trigger-review` label overrides the *trigger*, not the chain: it
re-asks the lenses for the current revision — including one that
already approved, which is the point of the human's explicit request —
while the subject-slot guard keeps the label's mere presence from
re-firing (§forgejo/decisions/label-triggered-review).

## Transition table

A row is a predicate over the re-fetched state and the decision that
predicate answers. The moment a row is asked is not part of it: the map
states once which events leave which actions newly ready
(§forgejo/decisions/invalidation-map), and the third column here is that
statement read from the row's side: the deliveries that reach *this*
row, each entry's actions read against the row the routing asks. The
map's `reconcile` entry readies every action, so an object no delivery
reaches is asked again the next tick
(§forgejo/reconciliation/the-sweep), and the sweep is named in no row:
what a row's column leaves out is never missed, only noticed an interval
later.

Where a column continues in **bold**, it names the inputs the map records
as moving with no delivery at all, which makes the sweep that row's
**primary detector** rather than the backstop for an event path that
never fires (§forgejo/decisions/invalidation-map). A column that says
**none** names no delivery because no event readies that part of the
state, and every row so marked here is an object the sweep cannot see —
an issue not open, a pull request closed without merging — the sweep
enumerating open objects alone, so the delivery that arrived is all such
a row will ever be asked with (§forgejo/reconciliation/the-sweep).

A row's predicate is its action's declaration read as a state
(§forgejo/decisions/actions), stated here without the pacing the
declaration carries beside it, and the rows that dispatch an action are
complete on their own terms: each carries the refusals its own inputs
make rather than leaving one to the row above it. A hold-off row has no
declaration beside it, so its predicate is the routing's residue and
names the rows it stands beneath.
The rows stand in the taxonomy's order rather than a dispatch order:
what an issue *is* outweighs what it is *not yet*, so the kind labels
and `human-task` are tested before the transient `forest-seeding` gate
and a `teardown-forest` order after it. Where two predicates hold at
once the path that reaches them decides, and two divergences are worth
naming: the sweep refuses an issue whose kind labels conflict before any
kind's own row, while an event path has no such hold-off and that row
says what happens there instead; and a pull-request path that reaches
both the review-following rows and the fan-out row asks the former
first, so a chain that has reported at head is answered there and the
fan-out's `trigger-review` re-ask is reached wherever the routing reaches
the fan-out (§forgejo/decisions/merge-gate,
§forgejo/decisions/label-triggered-review). A row quiet at a digest it
cannot move hands its object on rather than refusing it — which is why a
tracker's close lands beside a curation row that has fallen silent.

| Predicate | Decision | Invalidated by |
|---|---|---|
| open issue carrying both `ideation` and `teardown-forest`, blocking at least one issue that is not an `outcome` tracker | `teardown-forest` on the digest of its declared inputs, the downstream edges among them (§forgejo/reconciliation/the-state-is-the-watermark) — the order wins over the root's row beside it, so a forest under teardown is never re-commissioned while it is being deleted (§forgejo/decisions/forest-teardown) | issue opened, edited, labels changed, commented; **the root's downstream edges**, so a member that arrives or goes quiet moves the digest the row dispatches on (§forgejo/decisions/invalidation-map) |
| open issue carrying both labels, blocking no issue other than a tracker | hold off, naming what the root still blocks — the engine can see there is nothing left to delete, so no agent is asked to discover it, and a tracker standing by the order's own rule is that state (§forgejo/decisions/forest-teardown) | as the row above |
| issue carrying `teardown-forest` without `ideation` | hold off, naming that the label modifies the root row and retires no work item — a kind label carried alongside is named first, since what an issue *is* outweighs what a label *modifies* (§forgejo/decisions/forest-teardown) | issue opened, edited, labels changed, commented |
| open issue carrying the `sync` label beside `ideation` or `outcome` | hold off, naming both kind claims: two kind claims are one row's to refuse, no label order may settle which prompt runs, and only the decomposer may retire one (§forgejo/decisions/sync-set). Where an event hands the issue on to a kind's own row, that row's digest gate arrives unarmed and is paced by the digest of its declared inputs (§forgejo/decisions/actionable-state-digest, s-git/maitred#259) | issue opened, edited, labels changed, commented |
| open issue carrying `ideation`, and not `teardown-forest` | `decompose` — the label makes the root, whatever the repository and the title, and attaching it is the *first* trigger; the forest's actionable-state digest gate is this row's whole decision, dispatching where the digest moved and naming the component that moved, or where an open tracker of the forest carries `unapproved-forest` with none carrying `approved-forest`, and otherwise holding off naming the unchanged digest (§forgejo/decisions/actionable-state-digest, §forgejo/reconciliation/rows-that-re-fire-at-a-digest-they-cannot-move). A root whose kind labels conflict reaches the gate unarmed and is paced by the digest of its declared inputs; a row arriving with no observation holds off naming it (§forgejo/decisions/actions, §forgejo/config/engine-account, s-git/maitred#209, s-git/maitred#261) | issue opened, edited, labels changed, commented by an author other than the configured decomposer identity; **a blocking edge**, which moves that digest with nothing arriving (§forgejo/decisions/invalidation-map) |
| comment authored by the configured decomposer identity on either carrier of a forest — its root, or an open `outcome` tracker | hold off, naming the authorship: neither carrier re-cures on the decomposer's own words (§forgejo/decisions/loop-prevention, s-git/maitred#147). An unset identity leaves the root's row inert as §forgejo/config/decomposer-identity documents, but a comment on the tracker a decomposition reports on holds off naming the undeclared identity — the row that could hear the loop fails closed on the forest, the sweep staying the recovery (§forgejo/config/decomposer-identity, s-git/maitred#280) | issue commented |
| open `outcome` tracker claiming no `sync` kind, gated by an `ideation` issue | the forest's other carrier asks the same gate keyed to the same root, whatever the standing of that root: `decompose` where the digest moved, naming the component that moved; hold off naming the unchanged digest where it did not; hold off naming the `teardown-forest` order where the root gating it stands under one, that root's row being the order's and the forest retiring rather than being re-curated (an order label that outlived its root is stale and holds nothing off) (§forgejo/decisions/forest-teardown); and hold off naming the absence where the issue is gated by no `ideation` issue at all — one forest gets one answer whichever row asks (§forgejo/decisions/actionable-state-digest, s-git/maitred#209, s-git/maitred#279, s-git/maitred#319). A comment on either carrier is bounded to one dispatch per forest per reconcile interval, stamped on the forest's own slot from whichever row or carrier landed it, so the carrier that arrives second inside one interval reads the stamp the other's run left (§forgejo/decisions/loop-prevention, s-git/maitred#147, s-git/maitred#280, s-git/maitred#319); a tracker whose kind claims `sync` too is no carrier's row, the conflict's row above answering it (§forgejo/decisions/sync-set) | issue commented by an author other than the configured decomposer identity; **a blocking edge** (§forgejo/decisions/invalidation-map). Of the tracker's own facts the fold states its state and its counted comments, so an edit or a labels change there moves nothing this row reads and asks the row below instead (§forgejo/decisions/actionable-state-digest) |
| open `outcome` tracker a root gates | the read the forest is owed: `forest-review` on the digest of its declared inputs while the tracker carries neither verdict label, however its root stands, a forest not yet commissioned being read before anyone builds it, its reason naming the review and the identity it dispatches under (§forgejo/config/forest-reviewer-identity, s-git/maitred#301); the `teardown-forest` order decides nothing here, that label modifying the root's row alone, so an ordered forest is read as any other (s-git/maitred#301). Standing under `approved-forest` is the stable state and the row is silent on every path — save where the forest holds a member the standing approval's coverage record does not carry, which is the one state owing the fresh read that would cover it, named in the dispatch (s-git/maitred#332); standing under `unapproved-forest` holds the read off naming that label, a second read of the graph a rejection was written about answering nothing until curation has acted on the verdict, and the curation it waits on being the row above (s-git/maitred#309). An undeclared forest reviewer identity leaves the row inert, naming that (§forgejo/config/forest-reviewer-identity, s-git/maitred#301) | issue edited, labels changed — the change that clears both verdict labels, the strip a curation report carries with it, asks the read the clearing owes, while attaching `approved-forest` asks nothing at all, the stable state arriving with the label (s-git/maitred#302, s-git/maitred#309); **a blocking edge** among the gate's inputs (§forgejo/decisions/invalidation-map). No verdict label folds, so a change that only attaches or removes one moves no digest and wakes no `decompose` row here |
| open `outcome` issue, every blocker closed | `wrap-up` on the digest of its declared inputs, a digest the watermark records re-firing at the bound's pace — the close the moved digest deferred, and the close an owed read defers the same way, which is while a tracker carries neither verdict label (§forgejo/reconciliation/the-state-is-the-watermark, s-git/maitred#259, s-git/maitred#279). A tracker standing under `unapproved-forest` waits on the curation that verdict woke rather than on a read, and where the curation row could not read the verdict at all the close lands naming the rejection it lands under, the veto recorded as overridden rather than satisfied (§forgejo/decisions/actionable-state-digest, s-git/maitred#301, s-git/maitred#309) | a close or a merge that clears its last blocker, over the issues it newly unblocks (§forgejo/decisions/unblock-cascade); **a blocking edge** (§forgejo/decisions/invalidation-map) |
| open `outcome` issue gated by no `ideation` issue, which the rows beside it leave | hold off, naming the absence — a tracker not gated by a root is not a forest's tracker, and the engine does not guess which root it belongs to; the hold-off is no veto over the rows beside it, so a fully unblocked tracker among them still wraps up, and no `forest-review` is owed of a forest there is none of (s-git/maitred#279, s-git/maitred#301) | issue opened, edited, labels changed, commented; **a blocking edge** (§forgejo/decisions/invalidation-map) |
| issue carrying the `human-task` label; or the `outcome` label, where no tracker row above answered it | hold off, naming the label — this is the `implement` and `reassess` rows' own negative answer, for the label says what the issue *is* and an issue carrying it is never an implement or reassess candidate, the unblock cascade included (§forgejo/decisions/unblock-cascade); the sweep is where `wrap-up` fires (§forgejo/reconciliation/the-state-is-the-watermark) and where a landing set is read (§forgejo/reconciliation/the-landing-sets-row, s-git/maitred#280) | issue opened, edited, labels changed, commented |
| open issue carrying `forest-seeding` | hold off, naming the seeding window — a newborn forest member is dispatchable neither for `implement` nor for `reassess` until its blocking edges are wired and the decomposer removes the label, and a comment on a carrier is the forest's row above, this gate saying nothing of `decompose` (§forgejo/decisions/transition-table, §forgejo/decisions/commissioning, s-git/maitred#125, s-git/maitred#280) | issue opened, edited, labels changed — the label coming off is itself a labels change — commented |
| open issue carrying no reserved label, no `human-task`, no `forest-seeding` and no `teardown-forest`, every blocker closed | `implement`, state-governed on the digest of these inputs and re-fired at the bound's pace, so an attempt that died before opening a pull request recovers within one interval (§forgejo/decisions/actions, §forgejo/reconciliation/the-state-is-the-watermark, §forgejo/decisions/commissioning); where the issue is already delivered by an open pull request the row holds off naming that delivery, the work being in flight (§forgejo/decisions/actions); where a forest claims the work item, the standing approval speaks last — the rejection holds every member, the approval releases the members its coverage record carries, and a member the forest gained since holds off naming the tracker and the fresh read the forest is owed, on every path that starts work — the opened row, the cascade's leg and the sweep alike (s-git/maitred#332) | issue opened; a close or a merge that clears its last blocker, over the issues it newly unblocks (§forgejo/decisions/unblock-cascade); **a blocking edge authored or removed**, which is what the digest was made to move on (§forgejo/decisions/invalidation-map) |
| open issue carrying no reserved label, no `human-task`, no `forest-seeding` and no `teardown-forest`, every blocker closed, and one of its declared facts moved since the last dispatch | `reassess`, the prompt deciding whether to implement; a comment the fold excludes fires nothing, one it counts fires at once, and an edit that moves no declared fact — a title reworded alone — dispatches nothing until another input moves (§forgejo/decisions/loop-prevention, §forgejo/config/engine-account, §forgejo/config/decomposer-identity, §forgejo/reconciliation/the-state-is-the-watermark, s-git/maitred#262) | issue edited, labels changed, commented by an author whose word counts; **a blocking edge** (§forgejo/decisions/invalidation-map). The sweep asks the row above rather than this one, its synthetic event carrying no authorship to fold (§forgejo/webhook/re-fetch) |
| open issue with an open blocker | hold off, naming each open blocker as `repo#number`, cross-repo included: the work is held by the blocker, not by what happened to the issue, which is what makes attaching go-ahead labels to forest members in any order safe; when the issue becomes unblocked it is the cascade, not the activity, that dispatches `implement` | issue opened, edited, labels changed, commented; a close or a merge that leaves a blocker open, over the trackers the walk visits (§forgejo/decisions/unblock-cascade); **a blocking edge authored or removed** (§forgejo/decisions/invalidation-map) |
| comment authored by the account `engine_account` names, or by the configured decomposer identity, on an open issue no carrier row above claims, with no open blocker and no reserved label | hold off, naming the authorship — the comment folds no fact, and a row that dispatched it anyway would re-fire at the bound's pace for as long as the issue stands (§forgejo/decisions/actions, §forgejo/decisions/loop-prevention, s-git/maitred#262) | issue commented |
| issue not open on re-fetch | hold off on every row: closing a root commissions the forest (§forgejo/decisions/commissioning), no label reaches back past that gate (§forgejo/decisions/forest-teardown), and the members move through the cascade | **none**: a close readies only the issues it unblocks, and a reopening is no decision event at all (§forgejo/decisions/invalidation-map, §forgejo/webhook/event-mapping) |
| open issue carrying `sync` whose every member is closed or stands approved at head, mergeable and carrying `agentic-sync-merge` | `sync` on the digest of the set's own facts — the pull-request path's one row a digest suppresses, so a set the watermark already recorded at readiness holds off as inputs unchanged rather than landing twice; members that are not ready hold off naming them (§forgejo/decisions/sync-set, §forgejo/reconciliation/the-landing-sets-row); an event about the grouping issue itself holds off naming the label, since a set is read by the sweep or by a re-check arriving on the sweep's event rather than by a delivery for the issue that groups it (§forgejo/reconciliation/the-landing-sets-row, s-git/maitred#280) | a review submitted, whose approval path emits the grouping issue; a close or a merge that visits the set as a candidate (§forgejo/decisions/unblock-cascade); **a membership edge, a member's pull request and its review standing**, each a fact of the set rather than of any object a delivery is about, which makes the sweep this row's primary detector (§forgejo/decisions/invalidation-map) |
| open, mergeable pull request at a head some configured lens holds no undismissed review at | `review` fan-out for exactly those lenses, each owed on its own standing and paced on its own digest (§forgejo/decisions/review-lenses, §forgejo/reconciliation/rows-that-re-fire-at-a-digest-they-cannot-move); an open mergeable pull request carrying `trigger-review` re-asks even a lens that reported at head, and only at a digest the watermark does not yet record — the label merely present is no request re-made (§forgejo/decisions/label-triggered-review) | pull request opened, synced, reviewed, commented; **mergeability and a review standing dismissed**, neither of which carries anything, which makes the sweep this row's primary detector (§forgejo/decisions/invalidation-map) |
| open pull request that is not mergeable | `rebase`, state-governed on the head the fold carries, so a rebase that died recovers within one interval at the bound's pace (§forgejo/decisions/actions, §forgejo/decisions/loop-prevention) | pull request opened, synced, commented; **mergeability** (§forgejo/decisions/invalidation-map) |
| open pull request at a head every configured lens has reported, the reports not all approvals, authored by the configured implementer identity | `fix-feedback`, the chain reporting feedback at head being a state no dispatch of this row can move and the bound spacing its re-fire (§forgejo/decisions/review-lenses, §forgejo/reconciliation/rows-that-re-fire-at-a-digest-they-cannot-move). Authored by anyone else it holds off naming the pull request's author and the configured identity, that feedback being the author's to fix (§forgejo/config/implementer-identity, s-git/s-puppet#118, s-git/maitred#143); while a lens has reported nothing at head it holds off naming the lenses outstanding, whose dispatches the fan-out row advances; a chain whose reports are comments only holds off here, this being the row that waits for a changes-requested, the sweep's turning those reports into feedback (§forgejo/decisions/review-lenses, §forgejo/decisions/transition-table) | a review submitted, a comment on the pull request; **the chain at head and mergeability** (§forgejo/decisions/invalidation-map) |
| open pull request at a head every lens approves, the issue its body closes carrying `agentic-auto-merge`, no connected issue with an open blocker, no connected issue a member of an open landing set | `merge-or-wait` — the merge gate's two halves asked by one test on every path (§forgejo/decisions/merge-gate, s-git/maitred#179, s-git/maitred#228) — state-governed because an approved opted-in PR sits at a frozen head, which is what keeps a merge run that died recoverable (§forgejo/reconciliation/rows-that-re-fire-at-a-digest-they-cannot-move); the merge policy is the prompt's (§forgejo/decisions/actions) | a review submitted, a comment on the pull request; **the chain, mergeability, and the connected issues with their blockers and their sync sets**, which makes the sweep the gate's primary detector (§forgejo/decisions/invalidation-map) |
| open pull request at a head every lens approves, the issue its body closes carrying no `agentic-auto-merge` | hold off, naming the missing opt-in and the connected issues — an approved pull request with no merge opt-in waits on a human (§forgejo/decisions/merge-gate, s-git/maitred#179) | as the row above |
| open pull request at a head every lens approves, a connected issue with an open blocker | hold off, naming each open blocker as `repo#number`, cross-repo included — the gate holds work from landing and never closes it (§forgejo/decisions/merge-gate) | as `merge-or-wait` above; **a connected issue's own delivery**, which is about that issue and never about the pull request whose gate reads it (§forgejo/decisions/invalidation-map) |
| pull request with a connected issue carrying `agentic-sync-merge` | hold off, naming the sync set — the member never merges on its own, and the member's open sets are emitted for a `sync` dispatch against their grouping issues. A member of no open set has its set retired, its label stale rather than a gate, and decides on through the merge gate; a member also carrying `agentic-auto-merge` holds off whatever sets exist, the reason naming the set and the member's merging opt-in; an opt-in carried by a different work item the pull request merely co-delivers is that item's own and names no authoring error (§forgejo/decisions/sync-set, §forgejo/decisions/merge-gate) | a review submitted, a comment on the pull request; **the connected issues' sync sets**, which a set's own delivery never touches (§forgejo/decisions/invalidation-map) |
| pull request closed without merging | hold off — the delivery that arrives, decides nothing and readies nothing, told apart from a delivery the event mapping ignores by carrying an entry at all (§forgejo/decisions/invalidation-map, §forgejo/webhook/event-mapping) | **none**: the entry names no action (§forgejo/decisions/invalidation-map) |

A comment on a pull request is no action's declared input on any path:
it changes no digest and decides nothing, so the delivery asks the
pull-request rows above on the re-fetched state, a comment there being
addressed to a human (§forgejo/decisions/loop-prevention,
§forgejo/state/watermark).

The **merge gate is the only place work is stopped**, and it stops it
by holding off, never by closing: whichever path can dispatch
`merge-or-wait` — the review event, a PR comment and the sweep's PR path
— reads the connected issues' open blockers first
(§forgejo/decisions/merge-gate) and requires the
`agentic-auto-merge` opt-in on the issue its body closes
(s-git/maitred#179, s-git/maitred#228), and the
review, rebase, fix and merge rows decide everything else. A pull request opened against work
whose forest has not been commissioned is therefore closed nowhere,
commented on nowhere, and treated no differently from any other pull
request — reviewed or rebased on its own state — while its merge is held
off naming the blocker for as long as the blocker stands, and the
decision log is the engine's only remark about it. Un-commissioned work
is held off upstream, where the `forest-seeding` window gates the
member's `implement` (§forgejo/decisions/commissioning); a branch and a
pull request that a human can read are not what the gate exists to
forbid. The paths that dispatch no merge read no graph at all — the
`PR synced` and `PR opened` events grow no hop, keeping those paths
cheap — and the next review submission, PR comment or sweep applies the
gate (§forgejo/webhook/re-fetch).

A PR's **connected issues** are the issues its body auto-closes and the
issues it blocks (§forgejo/webhook/re-fetch). The blocking edges among
them are **recorded** relationships: Forgejo creates no dependency from a
`Fixes #NN` keyword in a PR body, and the engine's client writes no edges
(§forgejo/client/operations), so every edge that exists was authored — by
a person, or by the decomposer wiring a forest — and the engine only
reads it. What nothing authors is an edge from a pull request to the
issue it delivers: a pull request is a delivery, and a delivery is not
something a work item waits on, so no prompt, agent or person records
`issue-block <PR> → <issue>` (s-git/maitred#171, s-git/maitred#211). A
dependency row of that shape is therefore read as absent — dropped as it
enters the engine and named in the decision log, its row left in the
forge's data and retired by being unread (§forgejo/webhook/re-fetch).
The relation that connects a delivery to the work it delivers is the
auto-close reference its body carries, read through the forge's own
grammar wherever a merge or an `implement` may be dispatched, so a PR
whose opening recorded nothing still connects the issues it closes, and
their blockers are the gate's rows (§forgejo/webhook/re-fetch,
s-git/maitred#180).

There is no longer a single "latest review" that decides: the
review-following rows read the **chain** — each lens's latest
undismissed review at head, and each author's latest undismissed
review at head (§forgejo/decisions/review-lenses). An
issue that *became unblocked* is dispatched `implement` through the
unblock cascade, under the same conditions as an opened issue — except
that a newly unblocked issue carrying the `outcome` label is a
`wrap-up` candidate instead: its work is the sum of its members, and
wrapping up, not implementing, is what finishes it.

**Reserved labels.** An issue carrying the `ideation`, `outcome`, or
`human-task` label is **never** an `implement` or `reassess` candidate:
whatever the repository's roles — a mislabelled outcomes ticket, or one
in a repository holding both roles, must not wake the implementer. The
`ideation` label makes its issue a **root**: an open issue carrying it
is decided `decompose` by the root's row, whichever event arrives — the
label, not the repository and not the title, is what makes a root. The
body of an edit is the revision of intent the
decomposer re-cures against, so an edit re-fires `decompose`; so does a
comment, whose authorship is a fact the fold carries — except when its
author is the configured decomposer
identity, whose own comment holds off naming the authorship, so the
decomposer's clarifying question never re-triggers it
(§forgejo/decisions/loop-prevention, s-git/maitred#147).
A root that is closed on re-fetch holds off on every row: closing it
commissions the forest; the unblock cascade dispatches its members.
The `outcome` and `human-task` labels keep their hold-offs, naming the
label: the `human-task` label marks a ticket claimed by a human and is
never an `implement` candidate anywhere in the engine, the unblock
cascade included (§forgejo/decisions/unblock-cascade). The role model
(§forgejo/webhook/repository-roles) is the load-bearing boundary; this
rule is insurance.

The `forest-seeding` label is a **transient hold-off**, not a kind
claim and not a claim of *never*: the decomposer attaches it atomically
at a newborn forest member's creation, wires the member's blocking
edges, then removes it, and while it stands the member holds off from
`implement` and `reassess` on every path — every row an event asks, the
sweep, and the unblock cascade — so no event can dispatch
work past a forest gate that does not yet exist. The label is therefore
recognised by a **hold-off-label check separate from the
never-work-item taxonomy**, called alongside it wherever that taxonomy
is consulted: the two lists carry different semantics for future
labels — *never work item* is permanent taxonomy, *hold off* a
transient gate the decomposer opens and closes. The member WILL need
`reassess` once commissioned, which is why the gate is a label the
decomposer opens and closes rather than the authorship hold-off the
engine once read (s-git/maitred#135). The kind labels and `human-task` are tested first — what an
issue *is* outweighs the window it happens to be seeding in — and
`teardown-forest` after the transient gate. The hold-off reason names
the window — `issue N carries forest-seeding; forest is seeding, not
yet gated` — and the label's lifecycle belongs to the decomposer, the
engine only observing it (§forgejo/decisions/commissioning,
s-git/maitred#125).

The `teardown-forest` label is a **modifier of the root row**, not a
kind label: it makes no issue a root, a tracker or a claim,
and on an issue without `ideation` it holds off naming that it modifies
the root row. The kind labels are tested first, so an issue carrying
`human-task` or `outcome` alongside it is described by what it *is*
(§forgejo/decisions/forest-teardown).
When an issue carries `ideation` alongside another
reserved label, `decompose` wins — unless the issue also carries
`teardown-forest`, in which case teardown wins: a root is decomposed before anything
else is decided for it — a `human-task` claim on a root withholds
`implement`, not `decompose`, since decomposition is precisely the work
a human may have claimed on a root.

Activity on a **blocked** issue — an edit, a label change, a comment on
an issue with an open blocker — has nothing to reassess: the work is
held by the blocker, not by the activity, so the decision holds off and
names the open blockers (each as `repo#number`, cross-repo included).
This is what makes it safe to attach go-ahead labels to forest members
in any order: labelling a blocked issue wakes no implementer. When the
issue becomes unblocked, the cascade — not the activity — dispatches
`implement`.

**Seeding, not authorship, gates a forest member.** A forest member's authorship is not a gate: an open, unblocked member with no delivery in flight and no `forest-seeding` label is an `implement` candidate on every path — the row an issue's opening asks, the cascade's leg and the reconciliation sweep alike. The window in which `implement` would be vacuously correct is the creation race, and it is closed by the label, not by the author: the decomposer attaches `forest-seeding` atomically as it creates the member, wires the member's blocking edges, then removes the label (§forgejo/decisions/transition-table, §forgejo/decisions/commissioning). Authorship is the operator's declaration of *who made* the issue, and what an issue *is* — a work item awaiting its gate — is not a property of who opened it; the engine therefore reads the label and never the identity. The corollary is the sweep's role: because the sweep asks the same predicate, it is the backstop for a member whose unblocking delivery was lost, was never delivered, or was dispatched at a revision that cannot recur (§forgejo/reconciliation/the-sweep, §forgejo/decisions/unblock-cascade, s-git/maitred#135). The cascade is un-narrowed, not widened: the closure that removes a member's last issue-side blocker dispatches `implement` as before, whether that blocker is the ideation ticket or a work-order issue.

A reconciled PR whose **chain has reported at head** — every
configured lens with an undismissed review submitted against the PR's
current head (the review's commit ID equals the head SHA), so no commit
has been pushed since the chain spoke — decides through the
review-following rows: approvals across the board dispatch
`merge-or-wait` unless the merge gate holds it off on an open
blocker (§forgejo/decisions/merge-gate) or the issue
its body closes carries no `agentic-auto-merge` opt-in, the hold-off
naming the missing label
and the connected issues (s-git/maitred#179, s-git/maitred#228); reports that are not
all approvals
dispatch `fix-feedback`, a comment report counting on the sweep's row
(the sweep moves the PR along by triggering the implementer, not the
reviewer) where the pure review event waits for a changes-requested
(§forgejo/decisions/review-lenses, §forgejo/decisions/transition-table).
A PR whose chain has not reported at head — some lens silent at the
current revision, or reports the head has moved past — is answered by
the fan-out row, which dispatches those lenses, while fix-feedback
holds off naming the outstanding ones
(§forgejo/decisions/review-lenses).

Both `fix-feedback` dispatches that follow a review — the one a review
event reaches and the one the sweep reaches — sit behind the **ownership
gate**: when the implementer identity is configured
(§forgejo/config/implementer-identity)
and the PR's author is not that identity, the action holds off, the
reason naming both. The PR belongs to its author, who may be handling
the review feedback themselves; dispatching the implementer onto it
collides with them (s-git/s-puppet#118, s-git/maitred#143). With the
identity unset the gate is inert, and the review-following rows decide
exactly as before.

The **Invalidated by** column states nothing the map does not: it is that
statement read from the row's side, an entry's actions read against the
row the routing asks, so a cell narrower than its action's entries is
that narrowing and not a second, contradicting statement
(§forgejo/decisions/invalidation-map). The map stays the authority on
what a delivery readies; what it never does is decide, so collapsing the
rows onto it retires words and no dispatch.

## Invalidation map

Every decision asks two questions — are this action's inputs satisfied, and
have we already acted on the digest they fold (§forgejo/decisions/actions) —
and the second is answered wherever an object is reached: on its own delivery,
or by the sweep (§forgejo/reconciliation/the-sweep). This section answers the
question beside them, once: **which decision events can leave which actions
newly ready**, and so worth re-checking. The decision code carries it once —
one table, in the same package as the action declarations it names
(§forgejo/decisions/actions) — so the event path consumes
that relation rather than re-derive it from the rows above; this section is how
the specification cites the same one statement, and it states no predicate of
its own.

One entry is one event type's answer, and an entry reads four ways:

- **An entry naming actions over the delivered object** is the ordinary case:
  the issue-path deliveries ready the issue's own rows, and the pull-request
  deliveries ready the pull request's.
- **An entry naming actions over the issues a close newly unblocks** is the
  unblock cascade's shape (§forgejo/decisions/unblock-cascade) entered as any
  other event's would be: a close readies nothing of the object that closed,
  and `implement`, `wrap-up` or a landing set's `sync` over every issue the
  graph now lets move.
- **An entry naming nothing** is a delivery the engine receives and that
  decides nothing, so it readies nothing: a pull request closed without
  merging (§forgejo/decisions/transition-table).
- **No entry at all** is a delivery the event mapping ignores, which never
  becomes a decision event and so enters no reading here
  (§forgejo/webhook/event-mapping).

The last two are different answers on purpose: "arrives and readies nothing"
is not "never arrives".

**Silence is answered by name.** Beside the relation the inputs that move with
no delivery are listed by name, each naming the actions that move leaves to the
reconciliation sweep — where the sweep is then that row's **primary detector**
rather than a backstop for an event path that never fires. Two are the
plainest: a base branch moving makes a pull request mergeable, or no longer
mergeable, with no delivery at all, and a review standing dismissed has no
event either. The rest are edges: a blocking
edge is authored by a person or by the decomposer and never by this engine
(§forgejo/client/operations), and a membership edge and a member's delivery are
facts of a landing set rather than of any object a delivery is about. Every
name in that list is a fact the action it names declares
(§forgejo/decisions/inputs), which is what keeps the list from promising a read
no declaration makes. Asking the map and the list together answers, for any
action, the question a reader actually has: will the event path ever be the
thing that notices?

The sweep's entry readies every action, so an action no other entry names is
the map's way of saying no event invalidates it, and the list names why.

The event path consults it as a delivery ends, and the entry it names is what
tells that path whether anything beside the delivered object is worth deciding
and over which objects (§forgejo/webhook/the-re-check). What the map never does
is decide: no row and no predicate lives here, so replaying today's events
through the decision function yields the same dispatches and the same hold-offs
as before it, wherever the delivery reaches. Where an entry is stated over the
issues a close newly unblocked, resolving it **is** the unblock cascade: the
pipeline walks the graph the re-fetch read and emits what the walk finds, so the
cascade has no path of its own beside the map
(§forgejo/decisions/unblock-cascade, §forgejo/webhook/the-pipeline,
s-git/maitred#256).

**What answering costs one delivery** stands beside the table, because "what did
this make ready" is the question the entry asks and the only deep read a
delivery pays for asking it. An entry stated over the newly unblocked may read
at most sixty-four graph nodes (`maxCascadeWalkReads`) while resolving its
`over`, charged beside each read, and the objects that walk reaches may be
re-fetched at most a quarter of that many times (`maxRecheckObjects`) — a
burst's overlap is therefore affordable because one delivery's reach is priced,
not because the queue trims it (§forgejo/decisions/unblock-cascade,
§forgejo/webhook/the-re-check). A walk that reaches its bound **fails the read**
and the delivery holds off naming the failure; an object past the re-check's
bound is recorded as left to the tick. Either way the next sweep backstops it,
and no bound stands on the queue: five closes arriving at once over one forest
are five deliveries whose reached sets overlap, and the watermark and the
dispatch's dedup key are what make that one dispatch per newly ready object
rather than five (§forgejo/webhook/the-pipeline, s-git/maitred#256).

## Label-triggered review

The `trigger-review` label is the **explicit request for an agentic review**.
When an open, mergeable pull request carries it, the decision dispatches
the lens fan-out for the current revision regardless of the review state
the transition table would otherwise produce — including lenses that
already hold an undismissed approval at head, whose re-ask is the point
of the human's request (§forgejo/decisions/review-lenses). The label is
an *override of the trigger*, not of the review's content — the
reviewing agents decide the outcome (approve, request changes, comment)
and the merge policy applies unchanged (§forgejo/decisions/actions).

Being an override of the trigger, the label reaches the fan-out wherever
the routing does. A path that asks the review-following rows first is
answered by whichever of them holds once every lens has reported at
head: the merge where the delivered issue opts in, the hold-off naming
the opt-in that is missing, or `fix-feedback` where the reports are not
all approvals — and there the labelled re-ask waits for a head some lens
has reported nothing at (§forgejo/decisions/merge-gate,
§forgejo/decisions/review-lenses).

The label restores the pre-engine affordance where a human, by labelling, asked
for a review that the state transitions alone would not have raised. The
dispatch is keyed to the label's presence at the current revision — each
lens through its subject slot — so it does not re-fire the review while
the label is merely present (§forgejo/decisions/loop-prevention,
§forgejo/state/watermark); removing and re-applying the label at a new
revision is how an explicit re-ask is made. The per-lens sender guard
does not suppress a label-requested review — the label is an explicit
request, not a lens's own push.

`trigger-review` is **additive**: it never suppresses the state-driven
fan-out, and it is distinct from the reserved labels
(`ideation`, `outcome`, `human-task`), which gate work items rather than
request reviews (§forgejo/decisions/transition-table).

## Merge gate

`merge-or-wait` is dispatched **only when the work the PR delivers
carries the `agentic-auto-merge` label and no connected issue of the PR
has an open blocker**. The label is the opt-in and the precondition
of the dispatch on every path that can reach it — the review event, a
PR comment and the sweep's approved row: an approved chain with no
opt-in holds off, its reason naming
the missing label and the connected issues, so the wait is visible on
the dashboard rather than merely unwitnessed (s-git/maitred#179). A
PR's **connected issues** are the issues its body auto-closes,
resolved through the forge's closing-keyword grammar, and the non-PR
issues it blocks (its dependency rows, read cross-repo where the
connected issue lives elsewhere) — the two relations that connect a
delivery, read as one list (§forgejo/webhook/re-fetch); an issue's
**blockers** are the issues that block it. Both relations are admitted
by the same test: a relation into a repository no maitred role names
connects nothing and pays no further read, so the gate takes neither a
hold-off nor a permission from a repository the engine was never told
to work in, whichever way found the issue; a repository whose scope or
state cannot be read holds the merge off naming the failure — never a
merge decided over a graph it could not read (§forgejo/webhook/
repository-roles, s-git/maitred#298). The go-ahead label sits on
the **work item** and is read from there alone: it authorises merging
on its own — it does not authorise merging **past a blocker** — and
the pull request delivering the work carries no seat: its own labels
opt nothing in, because a pull request must not grant itself the
merge privilege through a relation its author fully controls
(s-git/maitred#228). The go-ahead is one question, asked by one
test: the work is opted into merging when the issue the pull
request's own body closes carries `agentic-auto-merge`, matched
case-insensitively. "Implements"
is the relation the pull request itself states: the issue the PR's own
body names with a closing keyword — `Fixes owner/repo#N`, `Closes #N`,
and the rest of the forge's grammar (§forgejo/webhook/re-fetch) — is
what the label authorises, because that is what the label says: the
issue allows the pull requests that implement it to be auto-merged. A
connected issue the body names nowhere — a grouping issue's blocker
row, a co-delivered sibling, a blocking edge into a repository the
body never mentions — is that work item's own authoring and opts
nothing in: the seat is never a relation the PR's author picked in
passing, which is the difference between an operator opting a forest
into merging and a forest opting itself. Where the body names no such
issue, the work is not opted into merging. Every row that asks the
question
asks it through that one test — the precondition every path consults,
the sweep's `merge-or-wait` row, and the landing-set
hold-off's both-opt-ins test alike — so no row keeps a private copy of
it and two paths cannot disagree about the same pull request. The
dispatch's reason names the delivered issue by its `repo#number`
reference, so the decision log names the work item that opted the
merge in (§forgejo/observability/the-decision-log). The gate is
the merge-path twin of the open-blocker rule that holds off `reassess`
(§forgejo/decisions/transition-table), and every path that dispatches
`merge-or-wait` consults both halves of the gate through one shared
branch (`decideChainReported`): the review event, a PR comment and the
sweep's PR path.

A pull request is never among the blockers the gate counts: a
dependency row resolving to one is read as absent wherever the engine
assembles what blocks an issue, so the rows the gate sees are the work a
delivery waits on, and every open one of them counts (§forgejo/webhook/
re-fetch, s-git/maitred#211).

A blocked merge **holds off**. The engine closes no pull request on any
path: work that should not land is held from landing, and work that
should not have started is held off upstream, at the member's
`implement` (§forgejo/decisions/commissioning). A PR whose gate closed
after it opened is therefore legitimate work waiting to land — it holds
off silently on the merge path, the hold-off reason names each open
blocker as `repo#number`, cross-repo included — and the sweep moves it when
its blockers close (§forgejo/decisions/unblock-cascade, s-git/maitred#212).

The gate reads dependency rows of the connected issues; where none are
recorded, the gate sees no blockers and merges as before — it never
blocks more than the graph states. Nothing records an edge between a
delivery and the issue it delivers (§forgejo/decisions/merge-gate), so
the connection needs no recording to be seen: where the body carries an
auto-close reference, that reference is the record, and the issue's own
blockers still decide (§forgejo/webhook/re-fetch, s-git/maitred#180).

## Sync set

A **sync issue** — an open issue carrying the reserved `sync` label —
groups changes that must land together: its blocking issues are the
members of a **landing set**, and the engine dispatches `sync` against
the grouping issue when every member is closed, or stands with its
delivering PR approved at head and mergeable while carrying
`agentic-sync-merge`. No new relation is needed: `blocks` keeps its
one meaning — *you cannot proceed while this is open* — and standing
on a sync issue, proceeding means landing the set. The sync issue is
therefore blocked by construction, and the predicate is the unblock
cascade's, read off a different object.

Three reserved labels, each with a distinct job — Go constants, as
the topics are; none appears in engine config:

| Label | Sits on | Meaning |
|---|---|---|
| `sync` | the grouping issue | this issue is a sync issue, a kind like `ideation` and `outcome`: never a work item |
| `agentic-sync-merge` | a member | its PR may land automatically as part of the set, and is never merged by `merge-or-wait` on its own |
| `agentic-auto-merge` | the work item | the merge opt-in, and the precondition of every `merge-or-wait` dispatch: it says the pull requests that implement the issue may auto-merge, and the issue the pull request's own body closes is its only seat — a pull request's own labels opt nothing in (s-git/maitred#228); an approved, unblocked PR whose delivered issue carries no such label waits on a human (s-git/maitred#179); once opted in, the merge policy is the prompt's, not the decision function's |

The predicate is **one function** (`considerSyncIssue`), called from
whichever direction the set state moved: from the reconciliation
sweep, as the backstop for changes that carry no delivery; from the
unblock cascade's walk of outbound edges, since a member's outbound
edges already point at the sync issue it belongs to — there the walk
emits the grouping issue only when the dependency rows it already
holds cannot show the set stalled on a member awaiting a human (one
open without `agentic-sync-merge` is enough to know it is not ready,
and the read it saves is the whole set: the grouping issue, its
members, and per open member its PR and that PR's reviews); and from
the approval path, ahead of `merge-or-wait`, so the last approval that
completes a set triggers it without waiting for a sweep — there the
candidate is emitted and the set's own re-fetch decides it, the same
insurance shape the cascade keys pay. An empty set dispatches
nothing: there is nothing to land. Emission is only ever a
*candidate*: the dispatcher re-reads the set and enqueues nothing
unless the row decides `sync`, and the sweep stays the backstop for
any set the walk held back.

A member's delivery is read through the one walk every reader of the
delivery relation walks: a repository whose pull requests unit is off
is not asked — it holds no delivery, the way the sweep does not ask
it — and a repository the scope listing does not name is read
nowhere. Both answer *delivers nothing*, which the predicate
reads as *not ready*: a member whose delivery the engine cannot see
must not make a set look ready to land
(§forgejo/reconciliation/the-sweep, §forgejo/webhook/repository-roles,
§forgejo/decisions/merge-gate). A delivery the listing named but whose own
pull-request read answers the forge's definitive `404` answers *delivers
nothing* the same way — deleted since the listing, so there is no open head to
land — which is the absence the outcomes view holds a stale warning back for,
and one read at the delivery's own read rather than at any `404` the fan-out
past it meets (§forgejo/observability/the-warnings-a-forest-carries,
§forgejo/webhook/re-fetch).

`sync` is a **kind claim**, like `ideation` and `outcome`, so one
issue cannot make two of them. Where a grouping issue carries `sync`
alongside either of the others the sweep's row **names the conflict
and dispatches nothing**, whatever the label order: the sweep is the
set's only backstop, and a row that let the other kind branch decide
first would run the wrap-up prompt against a set that then never
lands, or re-decompose a root every interval. The shape is
the one a member carrying both merge opt-ins already takes. The
candidate path holds the same line, so no path dispatches a fork of
what the row decided.

The engine's hold-off is **silent**: a set that is not ready is not
an event worth a comment, and an unready evaluation leaves nothing on
the wire — one line in the decision log naming the members that are
not ready (§forgejo/observability/the-decision-log). Once dispatched,
the landing prompt's agent holds the remaining checks the engine
cannot make cheaply: merge rights in every repository of the set,
joint conflicts between individually-mergeable members, and the
merge order the sync issue's body names.

The hold-off sits on **every path that dispatches `merge-or-wait`** —
the review event, a PR comment and the sweep's PR path alike — so a
member's PR cannot be landed by whichever direction its
approval arrived from (§forgejo/decisions/unblock-cascade, s-git/maitred#211).
The approval hold-off fires on **set membership, not on the label
alone**. A labelled member of no open set — the decomposer retired
the set, or a membership edge went away — has no set whose decision
to wait for, and a silent hold-off would strand its approved,
mergeable PR with no backstop; such a stale label is no gate, and
the merge gate decides on as if the member carried no set label. What
the merge gate then requires is the merging opt-in on the issue the
PR's body closes (§forgejo/decisions/merge-gate): a stale-labelled
member's PR with no such opt-in waits on a human, its reason naming
the missing label (§forgejo/decisions/merge-gate,
s-git/maitred#179). A member carrying `agentic-auto-merge`
alongside `agentic-sync-merge` is the error state the hold-off exists
to contain: it holds off whatever sets exist, the reason naming the set
the member belongs to and the member's merging opt-in.

A member delivers its change through the open pull request that
**auto-closes** it: an open pull request of the member's own
repository whose body carries a closing reference to the member —
`Fixes #N`, `Closes owner/repo#N`, the forge's default keyword set,
read as the forge itself reads it
(https://forgejo.org/docs/latest/user/linked-references/). This is
the relation the forge honours by closing the member when the
delivery merges, and it sits wholly on the pull-request side. The
approval path reads the same relation: its connected-issue read
includes the issues the pull request's body auto-closes, so a member
that records no blocking edge stays visible to the hold-off, the set is
emitted on the approval that completes it instead of at the next sweep,
and `merge-or-wait` never lands a set's delivery out of turn — one
relation for a delivery, read one way by the predicate, the hold-off and
the merge gate alike (§forgejo/webhook/re-fetch, s-git/maitred#180). No
blocking edge between a member and its delivery is required,
recorded, or consulted: `blocks` keeps its one meaning — *you cannot
proceed while this is open* — and the edge that would make a pull
request *deliver* an issue is one no implementer records and no
author is meant to hand-author; a predicate gated on it strands
every set in silence (s-git/maitred#171). The instance's configured
keyword set is a known limitation of what the API reports: the engine
mirrors the forge's defaults. A member delivers through **one** open
pull request — the authoring contract the decomposer keeps. Where a
member nonetheless stands with several auto-closing open pull
requests, the engine reads it through the first one in the
repository's listing; it does not gather reviews across deliveries.
An open member without `agentic-sync-merge` is read no further: the
label holds the set off whatever its pull requests say, and the read
the unready member would cost is the read the cascade's gate already
saves.

A pull request is never a member of a landing set. A row resolving to
one among a grouping issue's blockers is read as absent — the assembly
drops it and the decision log names it — so the set is the issues beside
it, each judged by its own auto-closing delivery, and no review of a pull
request makes it one (§forgejo/webhook/re-fetch, s-git/maitred#211). The
membership the hold-off reads is the label on a connected issue: a
grouping issue the delivery merely happens to block holds nothing over
it, so the presence of a `sync` issue among the connected issues is not
by itself a gate, and a **closed** grouping issue is no gate either —
the set landed or was retired, and with no set whose decision to wait
for the merge gate decides on.

The dispatch's watermark is the **digest of the set's declared
inputs** — the grouping issue's state, the `sync` label's presence and
body, and for each member what the predicate reads about it: its state,
whether it carries `agentic-sync-merge`, and its delivering PR's head
sha, open and mergeable state, and approval at that head — so the sweep
does not re-fire at an unchanged set state, and any member's readiness
moving re-fires (§forgejo/state/watermark, §forgejo/decisions/inputs). The members' `updated_at` is
**not** part of it: it records any edit to
any member — a comment, a title fix, an unrelated label toggle — and
a digest that moved with it would run the landing prompt again on an
unchanged predicate, most noisily for a set stalled on a member
awaiting a human. Narrowing costs nothing: the sweep re-evaluates the
set every interval whatever the digest says, so a change that does
move readiness still re-fires within one interval and one that does
not stops re-firing at all. The grouping issue's **body** is part of
it, on the other side of the same argument: the object that digest
describes is the set, whose body names the order the landing prompt
must honour. Its `updated_at` is not, for the reason that argued the
members off — in Forgejo it moves on a comment, a title fix or an
unrelated label toggle, and a ready set whose run reported an error
would otherwise re-run its landing prompt on every touch of the
grouping issue: merge attempts, and a re-report of a condition the
last run already diagnosed. Without the body in the digest that ready
set — a joint conflict, a repository the agent cannot merge in — would
be a fixed point, and the row this section calls the set's backstop
could never re-fire the state it had just confirmed; restating the
order on the grouping issue is the human's lever on such
a report (§forgejo/reconciliation/the-landing-sets-row,
§forgejo/decisions/sync-set). `sync` is
admissible by the **outcomes
role** of the repository holding the grouping issue, like `decompose`
and `wrap-up` (§forgejo/webhook/repository-roles); evaluating a set
reads PR state in enabled repositories and the sync issue's own state
in the outcomes one — reads cross edges, but no decision is ever
emitted for an out-of-scope repository.

**Authorship belongs to the decomposer**, not the engine: the agent
that curates the forest creates a sync issue when it derives members
that are not deployable alone, retires one whose members have become
independently deployable (delete, never close), and keeps the member
list, the `blocks` edges, and the stated merge order honest. The
engine never creates, edits, or deletes a sync issue; it only
evaluates and dispatches. A member carrying `agentic-auto-merge` when
it joins a set
has the label removed by the decomposer — a member
with both labels is the error state the approval hold-off exists to
contain: it is never merged by `merge-or-wait`; landing is the set's
decision, and the hold-off names the set the member belongs to and
the member's merging opt-in.
Retiring a set therefore includes removing `agentic-sync-merge` from
its former members: the label is only ever a gate while an open set
stands behind it.

## Unblock cascade

On closure — an issue closed, or a PR merged whose connected issue
auto-closes — the **event path** follows the blocker graph from the closed
issue, the invalidation map's close entry resolved over the graph the
re-fetch read rather than a walk the decision carries
(§forgejo/decisions/invalidation-map, s-git/maitred#256), including
**cross-repo** blockers (each node carries its own
repository), and adds one dispatch per issue that is now unblocked:
open, with **all** its blockers closed — `implement`, or `wrap-up`
when the issue carries the `outcome` label: a tracker whose last
blocker just closed is a tracker whose work is finished. An issue
carrying both `ideation` and `outcome` is not a `wrap-up` candidate
(`decompose` wins over `wrap-up`); it takes the `implement` dispatch
and the reserved-label hold-off naming `ideation`. What a close readies is
one entry of the invalidation map like any other event type's
(§forgejo/decisions/invalidation-map): the actions of the issues the close
newly unblocks, described by that relation rather than by prose living only in
this section. The graph it walks is the one the re-fetch handed over, and that
is in hand only where the read confirmed the close, so **the state wins over
the walk's trigger** too: on every path that re-fetches, a stale or replayed
close buys no graph and records nothing about trackers it never reached
(§forgejo/webhook/re-fetch, §forgejo/decisions/the-decision-function). One close
path re-fetches nothing: a close in a repository holding no maitred role buys no
issue read, so its walk runs on the graph read from the delivery's own identity
and is decided by the graph's live rows — each visited issue judged as it is
wherever a walk runs, and each emission re-checked before it dispatches
(§forgejo/webhook/repository-roles).

The cascade is **transitive**: a blocked issue that is itself closed
cascades onward to the issues it blocks (A→B→C). It **terminates**
without double-dispatching: each issue is visited once. The engine
applies each cascaded key's own watermark before dispatching, so an
already-dispatched `(action, digest)` is not re-dispatched — a digest the
leg derives over the state the action's declaration names, which is why
the leg reads the issue's blocker rows before deriving it, the read the
priority walk pays anyway (§forgejo/webhook/vip-priority,
§forgejo/decisions/actions). A
cascaded key carrying `ideation` or `human-task` holds off, naming
the label: it is decided by the sweep
(§forgejo/reconciliation/the-state-is-the-watermark); a key carrying
`forest-seeding` holds off, naming the seeding window — and the sweep
*is* a backstop for such a member: once the label is gone an unblocked
member is dispatched by the sweep's row like any other work item,
which is what recovers a member whose seeding-window or unblock
delivery was lost (§forgejo/decisions/transition-table,
§forgejo/decisions/commissioning, s-git/maitred#135); it is decided
when the seeding window ends — the label removal is itself a
`labels-changed` delivery, which the `reassess` row a relabel asks turns
into `reassess` once the member is unblocked; a key carrying `outcome`
dispatches `wrap-up`.

An issue the walk emits for **without dispatching** is decided through the
ordinary rows within the same delivery (§forgejo/webhook/the-re-check): an
emission that landed has already answered for the object the map named, one that
held off handed the question on — which is where a newly unblocked root is
commissioned and a commissioned tracker asks for the read its forest owes,
rather than waiting for the next tick.

The walk is also **bounded per event**, the bound being the cost one
delivery pays for answering "what did this make ready" and standing stated
beside the map whose question it answers
(§forgejo/decisions/invalidation-map): one cascade walk pays at most
sixty-four graph reads — a closed node's blocks listing and an open
row's dependencies, each charged once per issue however many edges
reach it — so a node the visited set prunes and a repeated open row
spend nothing (s-git/maitred#246). A walk's cost is therefore the
number of distinct issues it reaches, never the number of edges between
them; reads here means graph reads, not the HTTP pages each read
paginates through, whose cost belongs to the client's listing
(§forgejo/client/operations). The bound exists for graphs the engine
does not serve: an honest graph reached from one close costs about the
size of its forest, and a graph wide or deep enough to exhaust the
budget is one no single delivery may stream reads from for ever. A walk
that reaches the bound **fails the read** rather than answering with
the rows it happened to collect — a partial graph presented as a
complete one is the fail-open form #180 exists to close — and the event
resolves as a hold-off naming the failure, which the next sweep
backstops (§forgejo/webhook/re-fetch). Forests within the bound cascade
exactly as they did before: the bound costs no correctness on the
ordinary path.

The cascade is **idempotent under a burst**. Five members of one forest
closing at once is five deliveries whose walks reach the same objects,
and each object the burst leaves ready is dispatched once: the watermark
records the digest the first leg dispatched at, the queue's dedup key is
that same dispatch identity, and the re-fire bound spaces what the
watermark leaves standing (§forgejo/state/watermark,
§forgejo/decisions/loop-prevention). No bound is placed on the queue for
this: a burst is affordable because what one delivery may read is priced,
not because the queue trims what arrives (s-git/maitred#256).

A newly unblocked `outcome` tracker dispatches `wrap-up`, never
`implement`: a tracker is never an implement candidate anywhere in
the engine, the cascade included (§forgejo/decisions/transition-table).
The exceptions are the review and the verdict that review defers for:
a tracker a root gates whose forest is
owed a read — one carrying neither verdict label, under a declared forest
reviewer identity — dispatches nothing here, because the close this leg
lands would be the close `forest-review` defers wherever it is asked, and
the tracker's review row needs the tracker open — the last member's
closure is the ordinary
way a forest reaches its close, so a cascade that answered this
question one way and the sweep another would wrap forests nobody has
read (s-git/maitred#301). The leg asks the review's own declaration
rather than a second copy of its eligibility, the gate included: a
tracker gated by no root tracks no forest, and its close lands here as
it always did (s-git/maitred#279); the sweep — where that row lives
beside the curation row — stays the recovery. A tracker standing under
`unapproved-forest`, and not under `approved-forest`, likewise lands
nothing here: its close waits on the curation run the rejection woke,
and — because the cascade carries no digest gate to ask whether that
run arrived — the leg asks only the label's presence, the sweep
deciding the issue afresh one row later to land the close following
the run that answered, or, where the gate cannot read the verdict at
all, a close naming the rejection it lands under (s-git/maitred#309).
Each cascaded key's admissibility is judged by the roles of the
repository **holding the key**, never the repository whose closure
rooted the cascade (§forgejo/webhook/repository-roles) — which is how
a cascade rooted at an issue in a work-item repository can emit
`wrap-up` into an outcomes repository: the cascaded action is judged
against the roles of the repository holding the tracker, whatever
rooted the walk. The walk may also be **rooted at a close in a
role-less repository**: such a repository is inert, not opaque — the
root itself is never acted on (not re-fetched, not dispatched for, not
watermarked), and admissibility is judged on the **blocked** object
alone, exactly as for any other root. This is what makes the cascade
half of the `wrap-up` row reachable when the last blocker lived
outside the role set (§forgejo/webhook/repository-roles); a close that
blocks nothing wakes nothing, and the sweep remains the backstop for
reads that fail. The dispatch re-checks the action against the
re-fetched issue — the state wins over the graph data: an `implement`
key carrying any reserved label holds off, naming the label; a
`wrap-up` key whose issue no longer carries `outcome`, or now carries
`ideation`, holds off saying so, and so does one whose tracker's forest
is owed a `forest-review` under a declared forest reviewer identity,
naming the review, or — where the tracker stands under
`unapproved-forest` and no `approved-forest` — naming that verdict
(§forgejo/decisions/transition-table, s-git/maitred#301,
s-git/maitred#309). Either way the sweep decides the issue afresh:
there the curation row reads the gate and wakes the run that answers
the rejection, and the close follows it; where the gate could not read
the verdict at all, no run can be commissioned and the close arrives
naming the standing rejection it lands under — the veto overridden,
not satisfied (s-git/maitred#309).

A still-blocked open tracker the walk visits is **not silent**: the
cascade records a hold-off for its key naming which blockers remain
open (each as `repo#number`), so closing one of several blockers logs
why `wrap-up` did not fire. A blocker **holds** the tracker unless its
state is `closed`: a state the engine does not recognise holds as
surely as `open` does, and is named rather than passed over in silence.
This holds for every way the walk can visit a tracker without emitting
for it. A tracker whose remaining open rows were pull-request rows is
not among them: those rows are read as absent, the tracker is unblocked,
and its `wrap-up` dispatches as any newly unblocked tracker's does
(§forgejo/webhook/re-fetch, s-git/maitred#211). The
hold-off carries the tracker as the graph showed it, so the decision
log entry records the state and revision it was made at instead of
blanking them (§forgejo/observability/the-decision-log,
§forgejo/observability/the-dashboard-view) — an unrelated close event
must not downgrade a tracker's dashboard row. Where the tracker's
`ideation` root is **closed** the forest is commissioned and unfinished,
so the hold-off says the sweep curates it
(§forgejo/reconciliation/rows-that-re-fire-at-a-digest-they-cannot-move) rather than promising a
`wrap-up` the state does not call for. An unlabelled issue found still
blocked stays silent — the walk merely passes through.

An issue the closure unblocks is dispatched `implement` under the same
conditions as an opened one, and one of them is that the work does not
already exist as a pull request: the leg reads the issue's delivery
through the auto-close relation, since no row of the graph can say it
(§forgejo/decisions/actions, §forgejo/webhook/re-fetch,
s-git/maitred#211). Where a delivery stands open the `implement` holds
off naming it, and the merge waits on the sweep — the backstop the
specification already names for a hand-off the cascade could not make
(§forgejo/reconciliation/the-sweep). The walk emits no key of the
pull-request kind: no row reaches one, a delivery being no node in the
graph, so the cascade dispatches nothing for pull requests and the
merge's paths are the review event, the PR comment and the sweep
(§forgejo/decisions/merge-gate). The dispatcher holds that rule at its
own entry, refusing a key of any kind but an issue rather than fetching
the number through the issue surface: the forge represents a pull
request as an issue, so a wrong-kind key read that way would decide,
dispatch and watermark an object no caller named
(§forgejo/client/operations).

The walk itself is label-blind: labelled nodes are visited and
traversed, so graph walking stays independent of what is finally
dispatched; labels are consulted only at emission — at emission the
walk also emits an **open sync issue it visits** as a sync-set
candidate, gated only on what its dependency rows already show: an
open blocker carrying no `agentic-sync-merge` is a member awaiting a
human, which holds the set off whatever its deliveries, and such a
set is not emitted at all (the grouping issue is a permanent
neighbour of its members' forests while the set is authoring, and the
read the candidate pays is the whole set). Any other open sync issue
is emitted and its own re-fetched evaluation decides, an unready set
staying silent (§forgejo/decisions/sync-set).

## Loop prevention

Six mechanisms, in this order. None of them rests on an agent being told
to stand down: each makes its loop impossible in the state the engine
reads, so a dispatch happens only while a fact the predicate declares
still calls for one.

1. **The machine is terminating.** Each action's side-effect maps to
   the *next* transition, never a re-run of the same one: a review
   does not push commits; a commit push triggers a review; a
   changes-requested review triggers a fix; a fix pushes commits. A
   loop would need an action whose success left its own predicate
   standing exactly as it found it.
2. **Idempotency, the watermark and the re-fire bound.** The same
   `(event, state, digest)` does not re-dispatch the same action ahead
   of what the record holds. The revision every row keys on is the
   digest of its declared inputs (§forgejo/decisions/actions,
   §forgejo/state/watermark) — the landing set's fold stating that
   set's own facts rather than a revision derived from the whole set
   (§forgejo/decisions/sync-set) — and for the review fan-out the guard
   is **subject-keyed** as well: each lens holds its own slot at the
   digest, so three lenses dispatched at one head are three dispatches
   and a lens already mid-flight at the head is not duplicated
   (§forgejo/state/watermark, §forgejo/decisions/review-lenses).
   What that record can stop is settled once per row, and the row
   answers the same way on both paths
   (§forgejo/reconciliation/rows-that-re-fire-at-a-digest-they-cannot-move):
   the landing set's row suppresses at a digest the store holds, because
   dispatching moves the readiness its own fold states, and the cascade's
   own legs suppress because a leg states that a relation moved rather
   than re-reading the state, so the sweep stays their backstop
   (§forgejo/decisions/unblock-cascade); every other row — `implement`,
   `reassess`, `decompose`, `wrap-up`, `teardown-forest` and every
   pull-request row — dispatches at a digest the store holds, because a
   digest the row itself cannot move would otherwise be a fixed point no
   path could ever fire on again (s-git/maitred#259, s-git/maitred#260).
   What limits `decompose` further, on every path, is the forest's
   **actionable-state digest gate**: an unchanged fold holds the row
   off, so the forest's state bounds it rather than any revision
   (§forgejo/decisions/actionable-state-digest, s-git/maitred#209).
   A row that re-fires at an unchanged digest is paced by the **re-fire
   bound** — an engine guard applied after the decision, its hold-off
   recorded in the decision log like any other — which admits one
   dispatch of one unchanged `(action, digest)` per
   `reconcile_interval`, whichever path arrived. The bound reads the
   engine's own stamp: the fire instant a dispatch records beside its
   **declared digest** — the same value its watermark records and its
   task's dedup key carries — in memory and in the watermark's slot for
   that `(action, digest)`, so neither a store the engine cannot read
   nor a restart that empties its memory admits a re-fire the interval
   has not already paid for (§forgejo/state/watermark). The action
   belongs to the stamp because the bound is a rate on one unchanged
   `(action, digest)`: a dispatch may pace its own action's re-fire and
   never a sibling's, so an event that landed one action at one digest
   holds no other action's row off and erases no sibling's pacing. A
   slot holding no instant at all — which only an earlier release can
   leave behind on a pull-request row — bounds nothing: it answers as a
   first dispatch, and the row's next write stamps it
   (§forgejo/state/watermark). Only a state-governed row consults a
   stamp; a row a digest suppresses — the landing set's — consults
   none, because the digest it records is a set already landed. The
   queue's `(action, digest)` dedup key is not that bound: it squelches
   a submission whose match is still pending, so it bounds the overlap
   of two tasks at one head and not their spacing
   (§forgejo/webhook/the-pipeline).
   Two states look like a loop and are not one. A PR whose chain has
   approved sits at a **frozen head sha**, and `merge-or-wait` — on the
   review event, a PR comment and the sweep alike — dispatches an approved, unblocked PR whose work is
   opted into merging (the issue its body closes carries
   `agentic-auto-merge`, §forgejo/decisions/merge-gate) whatever the
   watermark records; the row stops firing the moment the PR closes,
   the sync-set hold-off and the merge gate having been decided ahead
   of it. A PR awaiting review, or standing at feedback whose fix has
   not landed, is frozen the same way, and each of those states ends
   itself: a lens reporting at head ends its own re-ask, a chain fully
   reported at head hands the PR to the review-following rows, and a
   push ends `fix-feedback`. Without the bound the pace of those
   dispatches would be set by whoever comments on the PR, or closes an
   issue the graph leads back to, rather than by the sweep's cadence;
   with it, a dispatch that went nowhere recovers within one interval
   and a push or a review never re-fires on its own.
3. **Targeted per-transition sender guards**, only where an agent's
   *own* action would re-trigger the *same* action: a commit pushed by
   a review lens must not re-fire **that lens** — the fan-out carries
   on with the other lenses (§forgejo/decisions/review-lenses); a
   comment on an open `ideation` root or an open `outcome` tracker — a
   forest's two carriers — authored by the configured
   decomposer identity must not re-dispatch `decompose` — every other
   author's comment re-cures the forest, which is what makes answering
   the decomposer's clarifying questions work event-driven
   (s-git/maitred#147, s-git/maitred#280). That guard is the carriers'
   comment rows' only bound, and every counted comment is a new digest,
   so those rows are bounded **per forest** instead of per
   `(action, digest)`: at most one `decompose` dispatch per forest per
   reconcile interval, paced on the forest's own stamp of its last landed
   gated run, whichever carrier or path left it — the comments a spaced
   arrival folded are all read by the run the
   bound permits, so the bound costs latency, never a fact
   (s-git/maitred#280). The bound is a rate, not a lock: it is checked
   and stamped under the event's own object key, so two comments landing
   on one forest's two carriers at the same instant can each land a run,
   as the digest gate's own comparison has always allowed — the pace
   stays a constant bound per interval, the sweep the backstop. The
   bound is shared rather than carried beside it: the stamp either
   carrier's dispatch leaves spaces the other's next arrival, so one
   forest gets one run per interval whichever row asked for it, and the
   verdict's re-fire — a digest no carrier's row can move, which both
   carriers ask at once — is spaced the same way
   (s-git/maitred#147, s-git/maitred#280, s-git/maitred#319); and where
   that guard cannot speak because the composer identity is undeclared,
   the tracker's comment row — the
   carrier a run reports on, so the loop closes in one hop — holds off
   naming the undeclared identity rather than dispatching the loop
   blind (s-git/maitred#280); a comment on an ordinary work item authored by
   the account `engine_account` names or by the configured decomposer
   identity must not re-dispatch `reassess`, whose comment input folds
   neither of them (§forgejo/decisions/actions, s-git/maitred#262). The
   guards that read a *declared* identity —
   the root-comment author guard, the fix-feedback ownership gate of
   mechanism 5, and the per-lens sender guard, which compares the
   payload's login to each lens's configured `identity` — match by
   exact, case-sensitive equality, no case folding, no substring
   (§forgejo/config/decomposer-identity,
   §forgejo/config/implementer-identity, §forgejo/config/review-lenses);
   the guard fires only where the lens has actually reviewed, as the
   retired reviewing-author guard did. Each of these guards answers the
   way every guard does over the identities and senders it can read —
   satisfied, unsatisfied, or unproven — so a read that failed holds the
   row off rather than letting the guard pass
   (§forgejo/decisions/actions, s-git/maitred#261). What the operator
   has left unconfigured is not a failed read: an unset identity, or a
   delivery carrying no sender, leaves that guard inert rather than
   holding — the cost of leaving `decomposer_identity` or
   `implementer_identity` unset is the guard, not a hold-off
   (§forgejo/config/decomposer-identity,
   §forgejo/config/implementer-identity). The account
   `engine_account` names carries no such cost: a required key, refused
   at load, it leaves its leg of the `reassess` guard never inert
   (§forgejo/config/engine-account).
   The guard yields to an explicit request: a PR carrying the
   `trigger-review` label is reviewed whatever a lens pushed
   (§forgejo/decisions/label-triggered-review).
   Cross-persona triggering (a lens's changes-requested leading to
   the implementer's fix) is intended and unguarded.
4. **The seeding hold-off**, where a delivery that is new to a key
   would otherwise dispatch work that is not yet commissioned: the
   decomposer attaches `forest-seeding` atomically as it creates a
   forest member, wires its blocking edges, and removes the label, and
   while the label stands the issue holds off from `implement` and
   `reassess` on every path (§forgejo/decisions/transition-table, and
   s-git/maitred#135, which retired the authorship guard that used to
   sit here). What holds the row off is a label in the state, not who
   opened the issue: authorship guards nothing, and cross-persona
   triggering (a reviewer's changes-requested leading to the
   implementer's fix, a decomposer's member reaching the implementer
   once gated) is intended and unguarded.
5. **The fix-feedback ownership gate**, where the implementer would
   otherwise be dispatched onto a pull request it does not own: with
   the implementer identity configured
   (§forgejo/config/implementer-identity), `fix-feedback` fires only
   when the PR's author is that identity — a human (or their bot)
   handling review feedback on their own PR must not be collided with
   an implementer answering the same reviews (s-git/s-puppet#118,
   s-git/maitred#143). The gate covers `fix-feedback` alone: reviewing,
   reporting on, and merging a human-owned PR stay intended, and the
   author's own push does not suppress a review. Unset identity keeps
   the gate inert. This is a PR-side ownership read, not the retired
   issue-side authorship guard (s-git/maitred#136): it asks who *owns
   the pull request*, not who opened the issue.
6. **The self-authored side-effect guard**, the mirror of the digest's
   exclusion of the engine's own comments, and read in two halves because the
   engine's one mutation is a write to an issue the engine also decides on
   (§forgejo/reconciliation/the-tracker-block). **The revision masks the
   written region out**, so one unchanged state is one revision however often
   the forest is redrawn and a drawing dispatches no second agent while the
   first is still pending; what that digest folds is §forgejo/state/watermark's
   to state. **The delivery
   holds off unread**: an `issues`/`edited` delivery whose sender is the
   account `engine_account` names holds off **before the re-fetch**, since the
   only edit that account authors is the drawing — a re-fetch and a decision
   that could only say "nothing moved". The guard is on the edited issue alone,
   because that is the only delivery the mutation provokes — holding an entire
   identity off the path would go quiet in a deployment where one account wore
   two roles — and the sweep's own rows carry no sender to guard
   (§forgejo/webhook/event-mapping, §forgejo/reconciliation/the-sweep). That the
   login names one account and nothing else is a load-time rule, stated once at
   §forgejo/config/engine-account.

## Inputs

**Event** — type, the affected object (repo, kind, number), and the
sender's login. The event types are: issue opened / edited / labels
changed / commented / closed; PR opened / synced / reviewed / merged /
closed / commented; and the synthetic `reconcile` event of the
reconciliation sweep. A general comment on a pull request arrives as
`pull_request_comment` — the PR-side analogue of an issue comment — and
asks the pull-request rows on the re-fetched state
(§forgejo/decisions/transition-table).

**State** — the re-fetched state of the affected object: the issue or
PR itself (an issue or pull request carrying its **author**, the login
of whoever opened it, §forgejo/client/operations); the issue's blockers (with their states)
for the `implement` and `reassess` conditions, and the issue's delivery —
the open pull request of the issue's own repository whose body auto-closes
it, read from the pull-request side and never from a blocker row, so a
delivery opened in another repository holds nothing over this row and the
prompt's pre-flight is the guard there — for the `implement` condition
(§forgejo/webhook/re-fetch, s-git/maitred#211); **the issue's comments**, read on the paths whose row can
dispatch `reassess` — an edit, a label change or a comment — for the
`reassess` condition, whose declaration counts the comments authored
outside the excluded identities and folds their number beside them, a
thread being append-only so that a comment repeating an earlier one's
text is one fact more, not the same fact twice
(§forgejo/decisions/actions, s-git/maitred#262); the PR's reviews,
for the review transitions; the PR's labels, for the label-triggered review override
(§forgejo/decisions/label-triggered-review); for PR reviewed, PR
commented and the sweep's PR path, the
**connected issues** — the union of the issues the PR's body
auto-closes and the issues it blocks, each with its blockers
(§forgejo/webhook/re-fetch) — for the merge gate
(§forgejo/decisions/merge-gate) and the landing-set read
(§forgejo/decisions/sync-set); and, for close events, the blocker-graph
root — the closed issue — with
each node carrying the issues it blocks and the issues that block it.
For a sync issue under the sweep's gaze, the state carries the
blocking issues as **set members**, each with its delivering PR and
that PR's reviews; for a PR whose connected issue is a member, the
membership edges — the open sync issues that issue blocks
(§forgejo/decisions/sync-set). Where the issue under consideration can
reach a digest-gated `decompose` row — an open `ideation` root, or an
open tracker, on the sweep or on a comment's arrival — the
state carries the **digest gate observation**: the forest's digest as the re-fetch found it and the
stored one, each with its per-component sub-digests
(§forgejo/decisions/actionable-state-digest,
s-git/maitred#209).

**Activity timestamp** — an issue's `updated_at`, one of the facts a
declaration may name, the one §forgejo/decisions/actions says the fold
states and no predicate reads: the fold states it so the digest a row
dispatches on moves when the object was touched, and the check over a
predicate's reads refuses a row that turned on the cursor itself
(§forgejo/reconciliation/the-state-is-the-watermark, s-git/maitred#263).
An `outcome` tracker states no timestamp at all, because the engine's
own drawing moves it (§forgejo/reconciliation/the-tracker-block).
Elsewhere in the specification `updated_at` is a cursor over deliveries
or a timestamp a human reads: never a criterion an object is actionable
by, never a key a row suppresses on.

The function consults **four declared configuration inputs**: the
configured **implementer identity**
(§forgejo/config/implementer-identity), which the engine passes
verbatim on the state and the `fix-feedback` rows alone read
(§forgejo/decisions/loop-prevention, s-git/maitred#143), the configured
**decomposer identity**
(§forgejo/config/decomposer-identity), passed verbatim on the state as
well and read by two rows alone: the comment on one of a forest's two
carriers — its open `ideation` root, or its open `outcome` tracker —
where the author *is* the relation being tested — a human answering the
decomposer re-cures; the decomposer's own comment holds off
(§forgejo/decisions/loop-prevention, s-git/maitred#147, s-git/maitred#280) —,
the configured **forest reviewer identity**
(§forgejo/config/forest-reviewer-identity), passed verbatim on the
state as well and read by the `forest-review` row and the approval leg
of the `implement` row: the login a review's dispatch goes out under,
the login its reason names, and the test that decides whether a member
whose approval stands uncovered waits on a read the engine can dispatch
or is released as any work item no verdict speaks of is — with no
identity declared the read belongs to no login, the row that owes it is
inert naming that, and no member waits on a read nobody can ask for
(s-git/maitred#301, s-git/maitred#332) —
and the account
`engine_account` names (§forgejo/config/engine-account), which the state
carries for one purpose alone: naming whose comments are no input to
`reassess`, alongside the decomposer identity
(§forgejo/decisions/actions, s-git/maitred#262). Issue
authorship still gates nothing — #135 stands for work items; a carrier's
comment is a different relation. Every other row decides on state
alone. Both guards are inert when the identity is unset. The forest
reviewer identity is no guard: it names who a review goes out under,
and an undeclared one leaves that row inert with a hold-off naming the
key (§forgejo/config/forest-reviewer-identity, s-git/maitred#301).

**Forest approval gate** — what the re-fetch observed of the forest
claiming the work item under consideration: the verdict standing on that
forest's open tracker, whether the coverage record stored beside the
forest's digest carries the member, and whether any approval has ever
stood over the forest at all (§forgejo/state/forest-digest,
s-git/maitred#332). It is assembled exactly where an `implement` row can
reach an issue a forest claims — an opened work item, the sweep's
synthetic event for one, and the unblock cascade's leg — and nowhere
else: an issue no forest claims, and a forest whose root blocks no
**open** tracker, pay no read, since a verdict can stand on no object
that does not stand. The gate states no timestamp and no rule reading it
compares when an issue was touched with when a label was written: which
members a standing approval covers is a fact of the graph, held in the
store rather than inferred from a clock (s-git/maitred#332). Absent — the
gate unarmed — is not unproven: it is a forest no verdict of this kind
speaks of, which the row answers as any other work item. **The gate is
asked by the `implement` row alone**, on the three paths that dispatch
it — the opened row, the sweep and the cascade's leg — and the
`reassess` row asks nothing of it, because that row dispatches an agent
to read the issue rather than starting the work itself; what its prompt
says about a member no approval covers is this forest's other member
(§forgejo/decisions/actions, s-git/maitred#332, s-puppet#420). A failed
membership read, and a coverage record that will not parse, are re-fetch
failures like any other: a hold-off the next sweep backstops, never a
decision from a half-read forest, and never the reading "never
approved" that would release the member the record holds back
(§forgejo/webhook/re-fetch, §forgejo/state/lossiness, s-git/maitred#332).

**Watermark** — the last dispatch for the object's key
(§forgejo/state/watermark), or none.

The enumeration above is the vocabulary the declarations name. The
shape one declaration takes is §forgejo/decisions/actions' to state,
once; this section says two things about the facts it names: what an
input the engine could not read answers with, and which of them the fold
carries.

An input the engine **could not read** — an object that was never
re-fetched, a dependency, comment, review or membership listing that
failed, a forest whose digest gate assembled no observation, a
repository whose scope the failed repository listing left unknown — is
**unproven**, and unproven is never satisfied
(§forgejo/decisions/actions). What that comes to in code: a failed read
is never the empty listing it would have stood for, and no guard's
absence is read anywhere in the decision code as that guard being
satisfied (s-git/maitred#261). A digest gate the engine armed and then
left off on purpose is not an unproven input: a forest whose root stands
in a repository no maitred role names is the exclusion
§forgejo/webhook/repository-roles specifies, so the row holds off naming
that exclusion, naming the root's repository, and promising no retry the
next sweep could only decline identically (s-git/maitred#261).

The fold carries every fact a declaration names
(§forgejo/decisions/actions); of the kinds enumerated here, two fold
nothing, for one reason each. An **event fact** folds nothing: which row
fired is not part of the state, and a digest both the sweep and an event
must answer with cannot contain it. A declared **configuration input**
folds nothing for the same reason in turn: it states the operator's
choice, not a fact of the work item, and a fold that stated the
operator's file would move every row the day it was edited. The
issue-path fold is a
**set**, so an input a predicate reads cannot move without the row that
asks it noticing, whatever order the listings arrived in
(§forgejo/state/watermark, s-git/maitred#259). The refusal of undeclared
reads checks each predicate's reads against the set its action declares,
refusing by file, field and action a read that set does not name
(s-git/maitred#263).

## Actionable-state digest

The engine can compute an **actionable-state digest** of one forest: a
hex-encoded SHA-256 over exactly the facts a `decompose` re-run could act
on. The digest is deterministic and order-insensitive — the same state
yields a byte-identical digest whatever order the listings arrive in, and
a change to any folded fact moves it. A forest's last observed digest
is stored (§forgejo/state/forest-digest), and the digest **gates**
`decompose`: every row that dispatches `decompose` — an open root's row
on every path, and an open tracker's row on the sweep and on
a comment — compares the forest's digest as the re-fetch found it against
the stored one and dispatches only when the two differ
(§forgejo/reconciliation/rows-that-re-fire-at-a-digest-they-cannot-move, s-git/maitred#209). The
fold also reports a **sub-digest per component** (root, member, tracker,
blocker, comment) — the `decompose` declaration's component set, which
the fold draws from the declaration rather than from a list beside it
(§forgejo/decisions/actions); the stored slot carries them alongside the digest, so
the dispatch reason can name which component of the forest's actionable
state moved — the diagnosis the gate owes a run that fires at an
unexpected time (s-git/maitred#209). With the digest equal the row
holds off naming that nothing a decompose run could act on has moved,
save where an open tracker of the forest stands under
`unapproved-forest` and none stands under `approved-forest` — the leg
beside the comparison, which dispatches naming the verdict
instead (s-git/maitred#302); the forest has never been observed, the
first dispatch commissions it and the observation is stored; and a
digest that moved dispatches, the slot refreshed to the new observation
once the dispatch landed — a
dispatch that failed leaves the stale slot, so the next sweep retries
the run the queue never got.

The gate reads the **engine's own account**
(§forgejo/config/engine-account) to tell the engine's own comments from
a human's. That account is a **required** config key
(§forgejo/config/engine-account): a digest that folded the engine's own
report comments would move every sweep and buy nothing, so there is no
unset path and no inert reading of the gate. The gate is **armed**
exactly where a gated row is reachable — the root's own rows, except
under a teardown order or a kind conflict, and a tracker's rows, on the
sweep and on a comment, whatever the standing of the issue that gates
them — and **unarmed** elsewhere: a forest whose root stands under a
teardown order reads no gate, because no gated row is reachable beneath
that order. A
comment on a forest member therefore pays no forest read at all: it is a
folded fact the next sweep's row collects, because immediacy is a
property of a forest's carriers and not of every node in it
(s-git/maitred#280). The sweep has no gated row for an
issue it holds off before reaching one (a kind-conflicting issue is
held off as a conflict); on the event path such an issue does still
reach its root row, and there the row consults no gate and dispatches on
the digest of its declared inputs (§forgejo/decisions/transition-table). A gated row arriving with no
observation because no read of the forest was ever paid for holds off
naming that missing observation — through the pipeline it cannot happen,
and like any missing digest it decides nothing. A gated row arriving at a
gate the engine armed and then declined to read holds off naming the
exclusion instead, the root's repository among it: a standing exclusion
promises the next sweep nothing
(§forgejo/webhook/repository-roles, s-git/maitred#261). A failed digest
read is a re-fetch failure: a hold-off the
next sweep backstops, never a decision from a partial digest.

The forest is named by its `ideation` root and read through the issues
the root **blocks**: `isTracker`'s reading of those rows — `outcome`
without `ideation` — names the forest's trackers, the rest its members,
so the digest and the decision code cannot disagree about what a row is
(§forgejo/decisions/transition-table). The folded facts:

- the root's state, its labels as listed, and its body;
- every member's state and its kind/landing labels — `ideation`,
  `outcome`, `sync`, `human-task`, `agentic-auto-merge` and
  `agentic-sync-merge` — matched as everywhere else in the engine
  case-insensitively (§forgejo/decisions/transition-table);
- the state of every blocker of every member, read through
  issue-dependencies so blockers **outside the forest** are included: a
  member becoming implementable because an unrelated issue closed is
  exactly the kind of move that should change the plan — wherever the
  blocker stands, provided a maitred role names its repository, since
  the admission test below bounds the fold as much as it bounds the
  drawing;
- comments on the root, the trackers and the members whose author is
  neither the engine's own account nor the configured decomposer
  identity (§forgejo/config/decomposer-identity): the operator's comment
  must be a trigger, not a side effect. Each counts as its author and
  its body.

The fold pays the **admission test** the drawing's three readers pay, over
exactly the graph the drawing reads: the rule — including how the root's
own repository joins the walk — lives once in
§forgejo/reconciliation/the-tracker-block, and this section's stake in it
is that the gate decides on exactly the rows the chart draws or leaves
out, never on rows it neither draws nor publishes
(§forgejo/webhook/repository-roles, §forgejo/webhook/the-scope-cache).

This exclusion is a **self-trigger guard** and nothing more. A digest
that moves says a fact changed; it does not say the sender of that fact
is authorised to commission work. On an instance anyone may register on,
"someone commented" is no authorisation at all, so the member that gates
dispatch on the digest must establish the sender's authority before it
dispatches — the digest is change detection, not an allowlist.

Deliberately excluded — because each would re-trigger the run that wrote
it — are the trackers' bodies (which carry the current-state block the
engine rewrites every run), the trackers' `updated_at`, and any comment
authored by the configured decomposer identity or the engine's own
account. Members' bodies are not folded either: the member's state and
kind/landing labels are what make it actionable.

The two **verdict labels** a forest reviewer writes on a tracker —
`approved-forest` and `unapproved-forest` (§forgejo/decisions/transition-table,
s-git/maitred#301) — are excluded the same way and read differently.
Neither label's **movement** folds, in either direction, and neither
stands in the declaration's component set: both roles move those two
labels, the reviewer attaching them and the curation run stripping them
with every update, so folding either — attachments only, detachments
only, or both — would wake one role out of the forest it had just
answered (s-git/maitred#302). What the fold reports instead is a
**presence**: it states, beside the digest and never among the folded
facts, whether an open tracker of the forest carries `unapproved-forest`
and no tracker carries `approved-forest`, each matched
case-insensitively as every reserved label is. Two rules come with that
presence: it is read of an **open** tracker, because the row that flips
a verdict holds a closed tracker off and a rejection worn by a closed
forest would re-fire with no row left that could end it; and the
approval outranks a rejection standing beside it, the stable state being
the one where neither row asks, and a tracker carrying both a forest the
reviewer read while the rejection still stood (s-git/maitred#302).
Eligibility is therefore a standing and not a label movement, and what
wakes the decomposer is this, event by event:

- everything the folded-facts list and the exclusions above name: a
  comment on the root, a tracker or a member by anyone the two
  configured identities do not exclude — a human's, or the reviewer
  saying what it found — the root's state, labels or body, a member's
  state or kind/landing label, the state of any blocker of any member,
  and a tracker's state. Those fold, move the digest and start a run;
  the exclusions beside them start nothing, the curation report the
  decomposer identity writes among them;
- a verdict label **attached** moves no fold: `unapproved-forest`
  standing on an open tracker starts a run — on the sweep, whatever else
  the forest's state is, the reason naming the verdict label — holds the
  `forest-review` row off for as long as it stands, and `approved-forest`
  standing starts nothing, there or beside a rejection;
- a verdict label **removed** by the curation run moves no fold and
  starts no curation: the strip that accompanies a report is a side
  effect, the same reading an engine-authored comment has. Clearing both
  of them is a state the `forest-review` predicate reads, though, and the
  read it owes of that state is asked from it on either path — the sweep
  once its curation row is quiet, or the relabel itself — which is how a
  forest the reviewer declined is read again after the run that answered
  the rejection, with no person in between
  (§forgejo/decisions/transition-table, s-git/maitred#309).

The fold also reports, beside the digest and the verdict presence, the
forest's **member set** as this read saw it, because one question the
digest cannot answer belongs to the approval rather than to movement:
comparing what the slot holds says that a component of the forest
moved, not whether a given member stood in the forest when someone read
it. The durable answer lives in the same slot (§forgejo/state/forest-digest):
a `forest-review` that lands while the fold observes `approved-forest`
stamps into the slot the members its own fold read — those are the
members **that reading covered** — and a read that lands under no
approval, the reviewer's rejection among them, stamps nothing, so the
record of the last approval that stood stays readable and a curation
run which retires a verdict before touching a member stalls no work
already in flight. The `implement` row consults that record — never a
clock — when it asks whether a member's implementation work may start,
and the `forest-review` row's one exception beside the stable verdict is
a member this record does not carry (§forgejo/decisions/transition-table,
s-git/maitred#332).

The verdict leg is asked wherever the digest comparison is, on the
gate's rows only, and **after** the comparison: an unchanged digest whose
forest stands rejected dispatches where it would otherwise hold off, and
a moved digest dispatches on the components that moved with no need of
the leg. It is a suppression lifted, not a suppression added, and it
folds nowhere. It does move the digest of the tracker's own row, since
that row dispatches on the digest of its **declared inputs** and
`issue.labels` stands among them, so the arrival dispatches at once;
what the verdict leaves unmoved is the actionable-state digest every
re-fire asks of — a revision the row cannot move, so the row stays
state-governed and the re-fire bound spaces it: one curation run per
forest per interval until the verdict changes
(§forgejo/reconciliation/rows-that-re-fire-at-a-digest-they-cannot-move,
s-git/maitred#302).

The two identities do not fail the same way, so they are not taken the
same way. The engine's own account is **required**: an unset one would
fold the engine's own report comments, so the digest would move on every
sweep and each run would re-trigger the run that wrote it — the very
pathology this exclusion list exists to prevent. That is why it is a
parameter the caller must supply, and its absence an error, rather than a
blank the optional-identity convention quietly opts out of. The decomposer
identity stays optional (§forgejo/config/decomposer-identity): an unset
one excludes nothing, which is a liveness wart rather than a loop.

The digest reads no other fact about any issue: no timestamp of a folded
issue, no member body, and no pull-request-only field (a pull request
seen among a member's blockers contributes its issue row's state, not its
mergeability or head sha). A failed read is an error, not an omission:
the digest reports no value rather than a partial one, and the caller
decides what a missing digest means.
