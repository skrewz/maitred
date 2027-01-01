# Forgejo state

The engine persists a small **"what have I dispatched" watermark** per
issue/PR, and one digest slot per forest in the same store
([Forest digest](#forest-digest)).

## Watermark

The record described here is the one an action's declaration calls for
(§forgejo/decisions/actions); this section states what the record holds
and what it is compared against.

A watermark records, for one issue or pull request:

- the last dispatched **action** (the named action from the decision
  function), and
- the **revision** it was dispatched at, which is that action's
  **declared digest** (§forgejo/decisions/actions): the digest of the input
  set the action's declaration names, so the question the row asks and the
  value its guard compares are derived from one place. For an issue-path
  action that digest is a hex SHA-256 over the state facts the declaration
  names — the issue's state and labels, its body outside the region the
  engine owns, the state of each of its blockers, the pull requests
  connected to it, the downstream edges a teardown order reads, the forest
  digest the `decompose` gate observed — folded as a **set**, so the same
  state yields a byte-identical digest whatever order the listings arrive in
  and any fact a predicate reads moves it
  (§forgejo/decisions/actionable-state-digest,
  §forgejo/reconciliation/the-tracker-block, maitred#259). No event
  fact folds into it: which row fired is the event's business, and a digest
  the sweep and an event must answer with one value cannot contain a fact
  only one of them carries. No issue timestamp folds in whole either — the
  `updated_at` of an `outcome` tracker moves when the engine rewrites its
  current-state region, and a fact the engine moves by writing it is a fact
  no guard can pace, so a tracker folds the facts its masked revision folds
  instead (§forgejo/reconciliation/the-tracker-block,
  §forgejo/decisions/loop-prevention). A pull-request row folds the facts
  its row reads, as §forgejo/decisions/actions lists them, and no row's
  revision is a forge revision any longer (maitred#260). No comment
  on a pull request folds into any digest, on either path — it is no
  action's declared input — so no comment there moves the sweep's or an
  event's decision (§forgejo/decisions/loop-prevention).

The digest is the one value the idempotency guard compares, the re-fire
bound is a rate on, and the task's dedup key carries; the decision log
names it for a dispatch, and names the object's own revision for a
hold-off, which reaches no declaration to derive a digest from
(§forgejo/webhook/the-pipeline, §forgejo/observability/the-decision-log).
Re-keying an action is an edit to its declaration and to nothing beside
it — but a revision the store recorded before a re-key is a digest no
state of that row folds, so the first sweep after a re-key reads every
tracked object as a state the engine has never reacted to and re-fires
each once. That is the cost of the deploy that re-keys the pull-request
rows and the landing set's (maitred#260), and it is paid once: the
digest a re-fire records is the one the new declaration derives, and the
rows whose state calls for nothing hold off without dispatching. The
landing set's row, whose digest suppresses, re-fires only where the set
is genuinely ready; a row whose digest did not move afterwards is not
re-fired again, and the cost falls on the re-keyed action alone.

Alongside the digest the main slot records **when** its action last
fired at it. That instant is the re-fire bound's durable stamp: the
engine keeps a stamp in memory too, but memory empties at a restart, and
what the bound paces is a rate rather than a recollection
(§forgejo/decisions/loop-prevention). A slot with no recorded instant
bounds nothing, exactly as an unrecorded revision does, and two write
one. A forest's digest slot carries an observation and never a
dispatch, so the bound never reads it for an instant at all. The slot
an earlier release wrote for a pull-request row is the case that does
reach that read holding nothing: its action and revision are the pair
the bound matches, and it stores no instant, so the first sweep after
that release's deploy re-fires each such row whose state still calls
for an action, and that row's own next dispatch rewrites the slot with
an instant. A row a digest suppresses never reaches this read, and the
one row of that kind on the pull-request side is the landing set's
(§forgejo/reconciliation/the-landing-sets-row). The durable stamp
is a wall clock, the monotonic reading not surviving the store, so an
instant that reads as not yet arrived — the clock corrected backwards at
boot, a store restored from a host whose clock ran ahead — is an expired
one: the bound spaces a re-fire and never holds a row quiet, and read the
other way it would hold every state-governed row on that key off until the
clock caught up, restarts included, which is an action falling silent at a
digest it cannot move (maitred#259).

The revision records *what the engine last reacted to*, never whether an
object is actionable: eligibility is a predicate over re-fetched state
alone (§forgejo/reconciliation/the-state-is-the-watermark). A digest the
watermark does not record is new information and dispatches; one it does
record means the state has not moved since the engine last acted on it,
and what the row makes of that is the declaration's: the rows whose
dispatch cannot move the digest they just derived — every pull-request
row included — dispatch anyway rather than fall silent at a digest they
cannot move, leaving the pace of the re-fire to the re-fire bound, and
the one row whose digest names facts its own dispatch does move — the
landing set's — holds off (§forgejo/decisions/loop-prevention,
§forgejo/reconciliation/rows-that-re-fire-at-a-digest-they-cannot-move).
This is the same on both paths, which is the point of keying on a digest
rather than a timestamp, or on a pull request's head sha: the sweep and
the event ask one question of one state and get one answer
(§forgejo/reconciliation/the-state-is-the-watermark, maitred#259,
maitred#260).

Fan-out dispatches — the review lenses (§forgejo/decisions/review-lenses) —
give the record a **per-subject dimension**: alongside that main
`(action, revision)` slot sits one `(action, revision)` **slot per
subject**, keyed by the subject's identity (the lens's configured
login), and **the revision each subject slot holds is that subject's own
digest** — the fold scoped to the inputs the row reads about that lens,
which is its standing at head, over the pull request's facts the row
reads whatever the lens — so two lenses dispatched at one head carry two
digests, neither one the value a sibling's report moves. The idempotency
guard for a fan-out dispatch reads its own subject's slot, so two lenses
dispatched at the same head do not hold each other off, and a singleton
dispatch's write keeps the subject slots a previous fan-out left behind
(§forgejo/state/storage, §forgejo/decisions/review-lenses,
maitred#260). The
fan-out's own write keeps that main slot whole, its fire instant included,
so the pace a singleton dispatch stamped outlives the fan-out that follows
it, and each subject slot it writes carries that write's own fire instant
beside its digest — the instant the re-fire bound reads for the lens when
memory is gone and only the file remains, so a restart inside one interval
buys no lens a second dispatch (§forgejo/decisions/loop-prevention,
maitred#260).
Storage stays **one file per object**: the slots live in the same
record, and the per-key lock stays on the object.

## Storage

The watermark is stored as local JSON under the data directory (e.g.
`/var/lib/maitred/forgejoeng/`), keyed by
`repo + kind(issue|pr|forest) + number` (the forest kind is the
[Forest digest](#forest-digest) slot below). A dispatched slot carries
its action, the digest it dispatched at, and the instant it fired
(§forgejo/state/watermark).
Writes are **atomic**: a reader never observes a torn or partially written
watermark.

A row is **retired** when an enumeration that has established its own
exhaustion (§forgejo/client/listing) proves its object's repository gone —
reported absent by the org listing, or answering `404` — and by nothing
else. A repository present but out of scope (§forgejo/webhook/repository-roles)
keeps its rows. Retirement deletes the row and logs the count.

A `404` proves a repository gone through what the listing reports of its
trackers, which are the repository's own facts; the endpoint behind that
`404` asks about the caller too, and refuses one whose grants read neither
tracker. A token narrowed to nothing then reads a live repository as gone,
and its rows retire — loss, not contradiction
(§forgejo/state/lossiness, §forgejo/reconciliation/the-sweep).

## Persistence

The watermark must **survive a maitred restart**: a store newly opened on
the same directory sees the watermarks a previous instance saved.

## Forest digest

A forest has **one slot per forest** in the same store — keyed by
`repo + kind(forest) + number`, where the repository and number name the
forest's **ideation root**, so the `decompose` decision made on that root
finds the slot (§forgejo/decisions/actionable-state-digest). The slot is
an ordinary watermark record whose **digest** field carries the forest's
last observed actionable-state digest and whose **digest_parts** field
carries the same fold's sub-digest per component — root, member, tracker,
blocker and comment — so the gate that finds a moved digest can name
which component moved (§forgejo/decisions/actionable-state-digest,
maitred#209). Beside them the slot carries the **approval coverage
record** — **approved_members** — the references of the members the last
read of the tracker's verdict covered: the forest's **open** rows, a
closed row and a pull request held out as every other reading of its
members holds them, so a row closed at the read and reopened later is
owed the read it never had. A `forest-review` whose dispatch
lands while the fold observes `approved-forest` standing stamps into the
slot the members its own fold read, and every other write carries the
stored record forward untouched, so the coverage survives the digest
moving under it, a curation run clearing a verdict, and a restart
(§forgejo/decisions/actionable-state-digest, maitred#332). The
stamp rides the read's **dispatch** and not its report: the dispatch is
the one moment the engine both holds the member set the read would see
and knows the read was owed, and certifying the report instead would
need a record of reads asked but never answered, which this rule does
not carry. The cost is stated here for the same reason: a review run
that dies in the queue leaves the members it never read covered, and the
next member the forest gains is where the ask comes from again
(maitred#332). The record is the durable answer to the question
the digest cannot ask — not whether a
component moved since the last observation, but which members stood in
the forest when an approval was read — and the `implement` row consults
it, never a clock, when it asks whether a member's implementation work
may start (§forgejo/decisions/actions, maitred#332). `action` and `revision` are unused
there, and the forest kind keeps the slot's file distinct from the root
issue's own watermark. Like watermarks, forest slots are written
**atomically**, serialised through the same **per-key lock**, and
survive a restart (§forgejo/state/storage, §forgejo/state/persistence,
§forgejo/state/concurrency). The gate reads the slot on the paths whose
rows dispatch `decompose`; a newer observation is written to the slot
once the dispatch it justified has landed, a digest that has not moved
writes nothing — the stored slot already holds it — and a dispatch that
failed or was refused leaves the stale slot so the next sweep retries
(maitred#209).

The slot is **lossy** like the watermark: a lost slot simply makes the
next comparison see a digest that moved, and the cost is one redundant
(decompose) run (§forgejo/state/lossiness). A slot whose parts are
absent — written by a build predating them, say — reads as a forest
whose digest moved but whose components cannot be localised, so the
gate dispatches with its reason naming no component beyond the digest
itself. A slot carrying no coverage record reads as a forest no
approval has ever stood over: under no verdict its members are
dispatched as any work item no verdict speaks of is, and under a
standing approval they wait for the fresh read the `forest-review` row
owes, which lands the record again — the loss costs a read, not a person
hunting for a label (maitred#332). A slot that will not parse at
all states no such fact: reading it is a re-fetch failure, held off and
asked again by the next sweep, never the "never approved" reading that
would release the member that record holds back
(§forgejo/webhook/the-pipeline, maitred#332). The same fault on
the refresh's side is met by the refresh's own read under the key's
lock: a refresh that only carries the record forward leaves an
unreadable slot alone rather than rewriting it from what a failed read
left unread, so the fault never erases the coverage beside the digest.
Nothing lands that heals it either: the digest gate reads such a slot as
an unobserved forest, so the forest's `decompose` row wins and re-fires
at the re-fire bound's pace while its members stay held by the gate's
own read — the fault's remedy is the slot file, which a person repairs
or removes
(§forgejo/webhook/the-pipeline, §forgejo/state/storage,
maitred#332).

## Lossiness

It is acceptable for the watermark to be **lossy**: losing it only causes a
redundant, idempotent re-dispatch (the canned prompts keep their pre-flight
checks), never a correctness failure.

## Concurrency

Watermark updates for the same key are **serialised** (a per-key lock or
equivalent), so the event path and the reconciliation sweep cannot race a
watermark update for the same issue/PR.

Where one critical section reaches into another key the order is
**root first, target second**, and never the inverse. The engine's only
such nesting is the unblock cascade's legs — sync and issue — both
reached while `HandleEvent` still holds the cascade root's key lock, and
the only holder allowed to take a second key's lock while holding one,
so a future leg that dispatched from inside another key's lock would be
out of bounds. Inverting the order would need one object to be a cascade
root in one delivery and a cascade target in another at the same
instant — a cycle in the blocker graph, which the forge's blocker check
rejects and which the walk's own visited set would break whatever the
forge allowed (§forgejo/decisions/unblock-cascade).
