# Forgejo reconciliation

The engine does **not** detect missed webhooks directly. It
**reconciles** periodically against Forgejo and re-derives from the
source of truth (eventual consistency): a missed event shows up as a
stale watermark relative to Forgejo's current state, and the sweep
dispatches the delta. The sweep also catches issues and pull requests
created while the engine was down.

## The sweep

`Reconcile()` on the engine:

1. **Enumerate the repositories.** List the org's repositories
   (§forgejo/config/canned-prompts names the org) and keep those holding
   at least one role — repositories whose topics include
   `maitred-enabled` **or** `maitred-outcomes-repo`
   (§forgejo/webhook/repository-roles). Visiting an outcomes-only
   repository is what makes a missed delivery there self-heal like
   anywhere else; what may be dispatched for its objects is gated by
   admissibility (§forgejo/webhook/repository-roles). The same listing
   refreshes the event path's **scope cache** — the snapshot of which
   roles each repository holds (§forgejo/webhook/the-scope-cache) — so the
   sweep adds no API call to the scope test, and a repository excluded
   here is held off on the event path too. The listing is also the one
   enumeration that can prove a repository **gone**: having established
   its own exhaustion (§forgejo/client/listing), it omits nothing of the
   org that still stands, so every watermark row keyed on an org
   repository it omits is **retired** here — deleted, the count logged
   (§forgejo/state/storage, maitred#341). That exhaustion is the org's
   rather than the caller's (§forgejo/client/listing), and retirement
   rests on that vouch rather than on the listing's silence: an
   enumeration that failed, or that named no repository at all, vouches
   nothing and retires nothing. Attribution is the store's own: a slot
   file is named for the repository its key escaped, so a name that could
   belong to two repositories belongs to neither and its row keeps its
   place, which makes the shrink guarantee partial for a
   repository whose owner or name holds `__` of its own. A repository the
   listing reports present but holding no role keeps its rows, which a
   cross-repository blocker can still reach
   (§forgejo/decisions/unblock-cascade); and a repository under
   another owner keeps its rows, the org listing saying nothing of it.
2. **Record the forest set.** Enumerate the forests — the
   `ideation` issues of the outcomes repositories, in either state,
   paired with the trackers their roots block — and record the set the
   **outcomes** view is served from; the split into **current** and
   **past** is the rows' own reading of their states
   (§forgejo/observability/the-outcomes-view). This is why the sweep,
   not an API request, pays the view's reads; a failed enumeration
   leaves the view saying so rather than serving a set it can no
   longer vouch for (§forgejo/webhook/the-scope-cache). The set carries
   the moment it was recorded, and the view serves it for at most one
   reconcile interval, so a sweep that returns before this step — the
   organisation listing of step 1 having failed — ages the view out
   instead of leaving it serving the set recorded before the outage.
   It is step 2 rather than a tail to the walk so that the walk, with
   the pipeline's re-fetches in it, keeps the sweep's slow work: a walk
   delays the next recording only by overrunning a whole reconcile
   interval — the ticks themselves belong to the interval as counted
   from the engine's start. Where a walk does overrun one, the set ages
   out while that walk runs, which is the one-interval bound holding
   rather than a hole in it.
3. **Enumerate the objects.** For each such repository, list **all**
   open issues and all open pull requests
   (§forgejo/client/operations). The issue list includes pull requests
   (Forgejo represents them as issues); the sweep skips the ones marked
   as pull requests — the pull request list covers them. The repository
   listing of step 1 reports each repository's units, so the sweep knows
   — **before** asking — whether a repository has the pull requests
   unit; where the unit is **off** the sweep does not list its pull
   requests at all: such a repository refuses the endpoint with a `404`
   and can hold no pull request, so asking would turn an ordinary state
   into an error line and no pull-request decision can come of it
   (§forgejo/client/operations). Issues are still listed and decided as
   usual. A `404` from the **issue** listing retires that repository's
   rows only where step 1 reported one of its two trackers on: that
   endpoint also refuses a caller who can read neither unit, so with both
   off the refusal says nothing about whether the repository stands, and
   retirement is on proof and by nothing else (§forgejo/state/storage,
   maitred#341). A `404` from the **pull request** listing retires
   nothing either way: that leg is asked only where `has_pull_requests`
   is on, and its refusal is reported as the failed read it is
   (§forgejo/client/errors).
4. **Decide and dispatch.** For each listed object, feed the synthetic
   `reconcile` event (§forgejo/decisions/inputs) through the **same
   pipeline as the event path** (§forgejo/webhook/the-pipeline):
   re-fetch, decide, dispatch, watermark — serialised on the watermark
   store's per-key lock (§forgejo/state/concurrency). The sweep shares
   the decision function and the event path; no logic is duplicated.
5. **Write the trackers' current-state blocks.** For every **current**
   forest step 2 enumerated, render its graph and land the drawing on
   that forest's tracker; a past forest — its tickets both closed —
   draws nothing, the engine not editing a finished forest's history
   (§forgejo/reconciliation/the-tracker-block). Like step 2 this is
   the tick paying so no request path has to: the chart is at least as current as
   the forest set the outcomes view is served from, the event path's redraw having
   drawn whatever moved between ticks (§forgejo/reconciliation/the-tracker-block). It comes **last** because it
   is the step that changes nothing the tick decides: a forge that has gone
   slow must not put the drawing between the sweep and a decision, and
   nothing downstream needs the block written first — the digest excludes a
   tracker's body and its `updated_at`
   (§forgejo/decisions/actionable-state-digest). A forest whose write fails
   is reported and skipped: it neither fails the tick nor delays a decision.
   The drawings it records replace every picture pair of the current forests
   in the set step 2 published; between the two steps the view serves the
   pairs that set carried across, never an empty one it has drawn no
   conclusion from, and a past forest's pair stands frozen at the drawing
   the forest held when it was last current
   (§forgejo/observability/the-outcomes-view). An event-path redraw that landed
   between the two steps is drawn over here: the tick's drawing reads the live
   graph, and so does the redraw's (§forgejo/reconciliation/the-tracker-block).

The synthetic event carries no sender.

## The tracker block

An outcome tracker's description carries its forest's drawing between a pair of
HTML comments — `<!-- maitred:forest:begin -->` and `<!-- maitred:forest:end -->`
— under a `## Current state` heading. On every tick the engine writes that
region for every current forest it enumerated (§forgejo/reconciliation/the-sweep), and
as part of handling any admissible event that lands on an object of a forest —
or whose cascade dispatches that forest's `wrap-up`, the event's object being
no member of it (§forgejo/decisions/unblock-cascade) — it writes that one
forest's region once more
(§forgejo/reconciliation/the-tracker-block, maitred#274): it gathers the
graph, renders it
(§forgejo/renderer/the-contract), and splices the
source under a `Last revisited by maître d' engine: <YYYY-MM-DD HH:MM> <TZ>`
stamp, the time rendered in the configured timezone
(§forgejo/config/tracker-chart). The attribution is the point: another author
redrawing the region still writes the plain `Last revisited:` line, so from the
stamp alone — without logs or a diff — a reader can say the engine drew the
picture (maitred#251). The tick's
rendering is recorded onto the forest set the outcomes view serves too, so the
payload carries the bytes it drew alongside the block they were spliced into —
and carries them even where the splice found no region to land in
(§forgejo/observability/the-outcomes-view): one drawing per forest per pass,
feeding both sinks. No engine path feeds one sink and not the other, so the two
sinks of one forest state the same drawing whenever the engine drew it last — and
a forest whose picture an event moved states that instant in both of them
(maitred#274).

- **The fence bounds the write.** Only a tracker's description is written, and
  only the bytes between one opener and its closer. The outcome prose around
  them, a member's body and a grouping issue's body are outside the region and
  stay byte-for-byte as found: a grouping issue's body drives a landing
  decision through its digest (§forgejo/decisions/sync-set), so a stamp written
  there would re-dispatch a merge. The digest excludes a tracker's body and its
  `updated_at` for the mirror reason — the engine rewrites that region every
  tick (§forgejo/decisions/actionable-state-digest). The description is read at
  the moment the block is spliced, not before the graph is gathered, so the
  window in which an edit outside the pair could be lost is one request rather
  than a forest's worth of reads; the body-write endpoint carries no conditional
  write, so within that one request the last writer wins and the next tick
  re-reads whatever it landed.
- **The row's labels ride the drawing as chips.** Every label a gathered row
  carries with a colour the forge reports folds into a chip beside the node's
  title: the chip's text is the label's name and its colour is the colour the
  forge reports for it, read fresh at the gather exactly as the role strokes
  are, in the order the row carries the labels so the same row draws the same
  chips every tick (§forgejo/renderer/label-chips). A label the forge reports
  no colour for folds into no chip, quietly: one fewer chip leaves the row
  truthful, while a role colour the forge does not report leaves no honest
  stroke and is the draw's error. Four reserved names are excepted from the
  fold because the
  drawing already says them another way: `ideation` and `outcome` are carried
  by the root's and the tracker's shape and stroke, and `human-task` by the
  `🧑` prefix and the wait's border. `goahead` is drawn inversely: a work item
  carrying it folds no mark at all, while an open work item missing it is led
  by `⛔`, so a reader sees at a glance which members of the forest are not yet
  ripe for implementation (maitred#343, maitred#350). The mark states
  implementation work, so it rides no other row: the root, a tracker, a
  grouping issue and a person's task are no implementation candidates, and
  neither is a closed row, whose implementation wait is over whichever way it
  ended. The reader that fold reaches is the tracker's own — whoever reads the
  tracker's description, which may stand in another repository than the row's —
  and whoever the deployment's network lets at the port the chart is served on
  (§forgejo/observability/the-outcomes-view). The repository-admission test is
  paid before a row becomes a node, so no label of an issue outside the
  forest's remit is drawn.
- **The write goes where a role admits it.** Which repository holds a tracker,
  and which repositories the graph's rows live in, is forge data the root's
  blocking edges name rather than configuration, so the tick's one drawing pays
  the admission test every other cross-repository hop pays
  (§forgejo/webhook/repository-roles): the enumeration's own repository is
  admitted by the enumeration, every other only where a maitred role names it. A
  tracker in a repository no role names is neither written nor drawn — the
  tick skips it and neither sink of the drawing receives a chart or a stamp
  from it, the tracker row itself standing — and the log names the repository
  refused at
  Debug, the level the engine's other cross-repository hops use for the
  sentence; a row no role admits draws no node, contributes no title to the
  picture the outcomes view publishes, and has no edges read. The fourth reader
  of the graph — the forest's actionable-state digest — pays the same test: a
  row, a blocker or a comment a blocking edge reaches in a repository no role
  names folds nowhere, so the gate decides on exactly the rows the chart draws
  or leaves out, never on rows it neither draws nor publishes
  (§forgejo/decisions/actionable-state-digest). The fold's root joins its walk
  as the other readers' roots join theirs: admitted by the walk that found it —
  the event path's role test of the event's repository, and, where the
  digest gate starts the walk at a tracker — on the sweep or on a
  comment's arrival — the gate's own test of the root
  before the fold reads anything of it. An unknown scope fails closed, naming
  the failure rather than reading as a repository holding no role — in the fold
  as in the drawing, at the first fact beyond the repository already admitted
  (§forgejo/webhook/the-scope-cache).
- **The stamp moves whatever the graph does.** A pass over an unchanged forest
  rewrites the stamp and nothing else. Where the composed body is byte-identical
  to the body read — two passes inside one minute over an unchanged graph,
  whichever of the two writers made them — nothing is written, so neither a sweep
  nor an event bumps a tracker for nothing. Past that
  minute the write does move the tracker's `updated_at`, and a timestamp the
  engine moves itself cannot be what the engine paces itself on: §forgejo/state/watermark
  states the digest that replaces it, and here that means the re-fire bound and
  the queue's dedup key both hold to one unchanged state however often the forest
  is redrawn, while the delivery the write provokes is the engine's own
  handwriting and holds off unread (§forgejo/decisions/loop-prevention). A redraw
  therefore re-fires no agent that the forest's state was not already calling
  for (§forgejo/reconciliation/the-state-is-the-watermark).
- **The write says so.** A tracker whose block landed is named at `Info` in
  the log, as every other side effect the engine has is, so a description that
  changed at an odd hour is attributable to the engine rather than to an agent;
  a tracker whose composed body was already there is named at `Debug`, so
  "nothing needed writing" never reads as "this forest was never reached"
  (§forgejo/observability/the-decision-log).
- **The event path draws the forest it touched.** This block's second call site
  is the pipeline itself: an admissible event whose object **is** a forest — an
  `ideation` root, open or closed — or **belongs** to one, by the membership
  relation every other reader of the graph applies (§forgejo/decisions/commissioning:
  an `ideation` issue among the object's blockers names the forest, and the
  object's own label names it when the object is the root), is redrawn as part of
  handling the event, whatever the event kind (§forgejo/webhook/the-pipeline,
  maitred#274). Nothing is asked of the decision first — no per-kind test of
  whether this event *could* have moved the picture — because the redraw reads the
  live graph: an event that changed no row composes the bytes already there and
  writes nothing. One drawing feeds both sinks, so the outcomes view's `chart`
  moves with the block instead of catching up at the next tick
  (§forgejo/observability/the-outcomes-view).

  Three events draw nothing, and each for a rule rather than a carve-out. The
  sweep's synthetic `reconcile` event, because the tick that sends it draws every
  current forest it enumerated at step 5 (§forgejo/reconciliation/the-sweep): the
  redraw is the event path's work, not a second drawing per row a sweep walks.
  An event on a pull request, which the drawing gives no node and no edge
  (§forgejo/renderer/edge-classes); what a merge delivers arrives as the issue
  events it causes. And an event on a forest whose tickets are both closed, a
  finished forest's history the engine does not edit — its pair stands frozen
  (§forgejo/observability/the-outcomes-view).

  The redraw stands at the pipeline's tail, after the dispatch and the cascade the
  event woke, for the reason step 5 gives for itself: the drawing is the one work
  no decision waits on (§forgejo/reconciliation/the-sweep). So a `wrap-up` task is
  queued before the block it describes is redrawn — the ordering the dispatch used
  to arrange for itself (maitred#232) — and the picture the finished forest
  leaves behind still states the graph the wrap-up was dispatched from, the graph
  being exactly what the redraw reads. Membership is a relation, not a label, so
  an object two roots' membership edges reach is drawn twice, once for each forest
  it belongs to; an object no membership edge reaches draws nothing, the
  repository's role being what admits the read rather than what makes a forest
  (§forgejo/webhook/repository-roles).

  Because a blocking edge names whichever repository it likes, the root's
  repository pays the admission test every other cross-repository hop pays
  (§forgejo/webhook/repository-roles) **before** its rows are read: a root
  standing where no maitred role names its repository is drawn nowhere, its titles
  left unpublished, and the event's decision is none the worse — and the same
  test is paid before the drawing reads a cascade `wrap-up`'s tracker rows, so a
  forest the cascade reaches through a role-less repository costs a comparison,
  not a read. The repository a drawing is admitted by is the one whose admission
  the pass established — the event's own, on the event path, where the pipeline's
  role test granted it ahead of any read. A pass that established no admission,
  the inert close among them, names none, and every repository such a drawing then
  reaches must be one a role names in its own right. A root the
  pairing reaches no tracker is a forest with no region to land in: nothing is
  drawn, the absence stated at `Debug` the way the tick states it. A failed read
  is named at `Warn` with the forest it could not read — the sweep is the
  backstop, as it is for every read that breaks — and a refused write, an
  ambiguous fence pair and an unreadable graph are the `Error` lines the tick
  already writes for the same failures. A drawing that failed erases nothing: the
  pair both sinks held stands under its own stamp, never dressed in a newer one.
  The delivery the write provokes is the engine's own handwriting, and the
  self-authored edit guard holds it off ahead of the read
  (§forgejo/decisions/loop-prevention), which is what keeps a redraw from drawing
  itself.
- **No fence pair is an empty region, not an absent one.** Where a description
  carries no pair, the block is inserted as the body's first heading and the
  body found follows it in the order it was in.
- **More than one pair is an ambiguity, not a choice.** Which region belongs to
  which forest is not guessable, so the engine writes nothing to that tracker
  and the log names it; a chart landing in the wrong region is worse than a
  stale one.
- **The graph is gathered on every pass, never remembered.** Every writer of the
  block — the tick and the event path alike — gathers the rows afresh before it
  splices. The rows are the root,
  the rows the root blocks — trackers included, the same reading the digest and
  the cascade apply (§forgejo/decisions/actionable-state-digest) — and the edges
  are the blocking edges found between those rows, read as the root's and each
  row's blocks. A row that is a pull request is a delivery, not a member: it
  draws no node and no edge (§forgejo/renderer/edge-classes). A closed row
  carries the close time the forge reports (§forgejo/client/operations), never
  its `updated_at`.
- **The strokes come from the forge's own labels.** `root` takes the colour of
  the `ideation` label on the root, `tracker` the colour of the `outcome` label
  on the tracker (§forgejo/renderer/classes-and-strokes). No label names the
  `member`, `human_blocking` or `closed` classes, so those three travel with
  the engine — the house hexes the drawing was converted from, `#6b7a8c` and
  `#3fb950`, and the orange border of a now-blocking human task — which is the
  only colouring the engine owns. Where a role label's colour cannot be
  read, nothing is written rather than a chart drawn in invented hexes.
- **A failure is one forest's own.** A read that fails, a graph the renderer
  refuses, a ceiling the source will not fit even collapsed
  (§forgejo/renderer/collapsing) and a write the forge refuses are each logged
  naming the forest and skipped: no partial region is ever written, and one
  ragged forest costs nothing to the others. What a failure does to the
  forest's picture fields in the outcomes payload follows what it broke
  (§forgejo/observability/the-outcomes-view): a failure of the **drawing** — a
  read the gathering needs, a graph refused, a role label colour that cannot be
  read, a ceiling the collapsed source will not fit, a tracker in a repository
  no maitred role admits — leaves **both** fields empty for that tick, while a
  failure of the **write** alone — the tracker read the splice needs, a fence
  pair too ambiguous to write between, a forge that refuses the body — leaves
  this tick's drawing in the payload under this tick's stamp, the description
  keeping the bytes of the tick before.

The block carries no verdict and no instruction, which is why writing it makes
the engine no less a decision loop than a task runner: it changes what a human
sees, never what the next tick decides (§overview/non-goals).

## Scheduling

The sweep runs once when the engine starts, then on a **configurable
interval** — the `reconcile_interval` config value
(§forgejo/config/canned-prompts), positive, validated at load time.
Overlapping sweeps do not run concurrently: a sweep that starts while
another is in flight is skipped. Alongside the schedule a sweep can
also be started by hand from the dashboard
(§forgejo/observability/triggering-a-sweep); a manual start is a sweep
start like any other, so the skip-if-in-flight rule applies to it
unchanged.

## Failure handling

A failure enumerating the org's repositories ends the sweep (it is
logged). A failure listing one repository's issues or pull requests is
logged, and the sweep continues with the repository's remaining list and
the remaining repositories. A repository whose pull requests unit is off
is **not** such a failure: its pull request listing is never attempted
(§forgejo/reconciliation/the-sweep), while a failing pull request
listing where the unit is on — a `404` from a renamed or deleted
repository included — stays an error (§forgejo/client/errors). Per-object
failures follow the event path's hold-off semantics
(§forgejo/webhook/the-pipeline). A sweep never aborts the engine.

Failure and retirement are separate questions. A retirement that fails —
an unreadable store directory, a row the filesystem will not give up — is
logged naming what it could not do, and costs the sweep nothing else: it
leaves rows outliving one more tick rather than failing the tick.

## Idempotency

Because the sweep feeds the same decision function the same watermark,
a state whose digest the watermark already recorded is not a new
dispatch — it is a re-fire of a state the engine has already acted on.
What makes that safe is the engine's **re-fire bound**: one unchanged
`(action, digest)` — and, for the review fan-out, one unchanged
`(action, lens, digest)` — dispatches at most once per
`reconcile_interval`, whichever path brought the event
(§forgejo/decisions/loop-prevention, §forgejo/reconciliation/scheduling,
maitred#259, maitred#260). Every row compares that digest,
and no row compares an object revision; the rows whose declared inputs
the act of dispatching cannot move dispatch at a digest the watermark
records and leave the pace to the bound
(§forgejo/reconciliation/the-state-is-the-watermark). The sweep is safe
to run at any time, and re-running it is a no-op until Forgejo's state
moves — or, on a state that will not move, until the re-fire bound's
interval is spent.

## The state is the watermark

The shape a row has is §forgejo/decisions/actions' to say; what this
section settles is what that rules out.

The time an object was last updated is never an eligibility criterion and,
on the issue path, never a suppression key either. Whether an object is
actionable is a predicate over its re-fetched state alone — open state,
labels, blockers, connected pull requests, mergeability, and the review
chain at head — and that predicate is asked **once**, through the action's
declaration, so the sweep and an event holding one state reach one answer
(§forgejo/decisions/actions, maitred#259). What the row compares
afterwards is the digest that declaration derives — never the instant the
object was last touched, never an object revision, and one value on both
paths because no fold states an event fact (§forgejo/decisions/inputs).
Which facts each row folds — the pull-request rows' and the landing
set's included — §forgejo/decisions/actions lists (maitred#260),
and what a digest the watermark already records means to a given row —
dispatch spaced by the **re-fire bound**, or a hold-off — is
§forgejo/reconciliation/rows-that-re-fire-at-a-digest-they-cannot-move's
to settle. A comment on a pull request joins that fold on no row: it is
no action's declared input, on any path, and a comment there is addressed
to a human (§forgejo/decisions/loop-prevention).

This is the engine's whole rule, not the rule for a favoured few; the
actions whose state relation emits no delivery — a blocker edge attached
or removed — are simply the ones the rule was invented for, since a digest
of the declared inputs moves when such an edge moves and a timestamp does
not. Because the sweep enumerates open objects only and each eligibility
predicate is cleared by the action's own success — a delivered
implementation opens a connected pull request, a rebase moves the head —
re-firing on the state is self-limiting wherever the action **can**
succeed, and a dispatch that died recovers within one interval instead of
stranding at a digest it cannot move.

"Connected" is exact here: a pull request is connected to an issue when
it is among that issue's blockers (§forgejo/webhook/re-fetch), an edge
the delivery itself wires. Where the predicate cannot be cleared by a
successful dispatch, the bound spaces a re-fire that never ends, and it
is honest to say so: an issue whose delivering pull request was closed
without merging is open, unblocked, unlabelled and without a connected
pull request from here to the archive; so is one whose implementation
the agent declined without labelling it; and a delivery that opened a
pull request but wired no edge reads as undelivered whatever happened
to the branch. What stops those loops is the state changing — a human
labelling the issue (`human-task`, §forgejo/decisions/actions) or
closing it — and nothing in the engine: the bound is a rate on one
unchanged `(action, digest)`, never a cap on the number of attempts.

## Rows that re-fire at a digest they cannot move

A digest the watermark records leaves the row one question: would
dispatching change a fact this row reads? For one row the answer is
yes — `sync` lands the set whose readiness its own fold states, so a set
the watermark recorded at readiness is a set already landed, and the row
holds off.

For every other row the answer is no, and a hold-off there would be a
fixed point: the state calls for the action, the watermark records the
digest its last dispatch derived, and nothing on either side can move it.
Every row but that one dispatches at a pair the watermark holds and
leaves the pace to the re-fire bound — the same answer on the sweep and on
an event, which is the split the pull-request rows used to be on the
wrong side of (maitred#260). Every row consults the digest and
every row consults the watermark: what differs is only what a true
comparison means to the row that made it, and that is settled once in the
declaration, not on the path that arrived.

The unblock cascade's legs are the one place the comparison still
suppresses beside the landing set's: a leg is a declaration that a
relation moved, not a re-read of the whole state, so a leg arriving at a
digest the watermark records does nothing and the sweep stays its
backstop (§forgejo/decisions/unblock-cascade). Since maitred#212
retired the cascade's only `merge-or-wait` leg, every leg of it
suppresses this way, and the merge a cascade cannot make is the sweep's
row to land (§forgejo/decisions/merge-gate,
§forgejo/reconciliation/the-sweep).

| Row | The state that re-calls it | Why the dispatch cannot move the digest |
|---|---|---|
| `review`, per lens | the PR is open, mergeable, and **this lens holds no undismissed review at the current head** — whether no dispatch reached it or the head moved past its last report (§forgejo/decisions/review-lenses) | the lens's own standing at head is the whole of its digest, so a report that lands ends that lens owing one, and a sibling's report moves no lens's digest but the review-following rows' |
| `fix-feedback` | the PR is open, mergeable, every lens has reported at head, and the chain at head holds no approval — a comment report counts here, as feedback the sweep hands to the implementer (§forgejo/decisions/review-lenses) | a push moves the head, a report changes the chain, and the row's own success is a fix push; a run that died left the chain exactly as it was |
| `merge-or-wait` | the PR is open, **every configured lens holds an undismissed approval at head**, no connected issue has an open blocker (the merge gate, §forgejo/decisions/merge-gate), and the issue its body closes carries `agentic-auto-merge` (§forgejo/decisions/merge-gate, maitred#179, maitred#228) | an approved opted-in PR sits at a **frozen head** — nothing more is pushed to it — so the chain, the labels and the head are all fixed until the merge lands, and a merge run that died would otherwise never be retried on an event |
| `rebase` | the pull request is open and not mergeable | a rebase that landed moved the head, which is in the digest; a head a dead rebase left unmoved is the same state that asked for it |
| `implement`, `reassess` | the issue is open, unblocked and awaiting its delivery, or edited or commented on since (§forgejo/decisions/actions) | an attempt that died before opening a pull request left every fact the fold states as it found it (§forgejo/reconciliation/the-state-is-the-watermark) |
| `decompose`, `wrap-up`, `teardown-forest` | the forest's or the tracker's state the row names — for `decompose`, with its **digest gate** asked first, and with the gate's verdict leg answering where the comparison holds off, a tracker carrying `unapproved-forest` being a state its own run cannot move (§forgejo/decisions/actionable-state-digest, maitred#302) | a run that died left those facts as it found them, and the gate is a suppression of its own, asked before the watermark and stated among these inputs when armed (§forgejo/state/forest-digest) |
| `forest-review` | the tracker is open, a root gates it, and it carries neither verdict label, under a declared forest reviewer identity — either label standing is a verdict already given, and `unapproved-forest` among them is one curation answers instead — with the one exception beside the stable state: an approved tracker whose forest holds a member the coverage record does not carry is owed the fresh read naming it (§forgejo/decisions/transition-table, maitred#301, maitred#309, maitred#332) | the tracker's labels and the rows gating it are the fold — an edge that arrives or goes moves it, the review's own run moves nothing until the verdict lands, and a review that died left the tracker exactly as it was, so the forest is owed the ask again — except beside the stable state, where the fresh read an approved tracker owes stamps its coverage at dispatch, so a run that died there leaves the members it never read covered until the forest gains another (§forgejo/state/forest-digest, maitred#332) |

The `merge-or-wait` row and the fan-out re-fire for the reason a
`teardown-forest` row does: the state that asks for them is one no
dispatch of theirs can move, and — unlike the dependency-edge case that
first needed this rule — the reason is a **frozen head** rather than a
delivery the forge never sends. Recovery latency is therefore one
`reconcile_interval`: the sweep that finds the unchanged digest dispatches
again, and a merge the forge never ran is retried there rather than left
for a push that cannot come (§forgejo/decisions/loop-prevention).

A PR waiting to be reviewed sits at a frozen head by definition — nobody
is pushing to it while it waits — so a row that suppressed at the digest
it recorded would strand a review dispatch that went nowhere. The fan-out
is owed per lens for that reason: **this lens has reported nothing at
head** is what re-calls it, and a report anywhere on the chain moves no
lens's digest except its own (§forgejo/decisions/review-lenses). Recovery
is self-limiting wherever the action can succeed — a lens reporting at
head ends its own fanning, a chain fully reported at head hands the PR to
the review-following rows (§forgejo/decisions/transition-table), a push
ends `fix-feedback`, a merge closes the PR, and the sweep enumerates
**open** pull requests only (§forgejo/reconciliation/the-sweep).

What that costs is steady-state noise, and the bound on it is stated
plainly: a row in this family re-fires on **every sweep while the state
holds**, and nothing in the engine bounds it further than one dispatch per
`reconcile_interval` per unchanged `(action, subject, digest)` — the
engine's own stamp, not the queue's `(action, subject, digest)` dedup key,
which bounds a task's overlap and never the re-fire's spacing
(§forgejo/webhook/the-pipeline). A re-fire that reaches a task while the
identical one is still `PENDING` is squelched by that key — a fact the
queue reports for pending tasks alone, which is what lets a re-fire
recover a lost dispatch rather than be blocked by the dead one — and every
canned prompt's timeout is minutes against an interval measured in hours,
so a re-fire cannot overtake a task still running
(§forgejo/config/canned-prompts). The agent's own silence-on-noop carries
whatever is left (§forgejo/decisions/loop-prevention). An operator
weighing that cost should read the re-firing as the mechanism working,
not as a fault.

A hold-off the state causes always names the declared input, and the
state fact beside it, that calls for no action (`blockers.states —
blocked by N open issue(s)`, `reviews — no configured lens approves PR 9
at abc`, `sync members — set #4 has 1 member(s) not ready`); an
unchanged digest is reported by every row that meets it as **inputs
unchanged** at the facts behind that digest, the landing set's
suppression included, so no row claims a state relation has already been
dispatched when the engine has merely never seen it move; a row the
re-fire bound caught says so, naming the bound that spaced it
(§forgejo/observability/the-decision-log, maitred#259,
maitred#260, maitred#261).

The digest gate is the exception that stays, and it is a suppression of
its own rather than a pacing rule. `decompose`'s rows ask first whether
anything a decomposition run could act on has moved: the forest's
actionable-state digest at re-fetch time against the digest the store last
observed for that forest (§forgejo/decisions/actionable-state-digest,
§forgejo/state/forest-digest). Unchanged, the row holds off, and a quiet
forest pays the fold — graph and comment reads, no task — unless an
open tracker of that forest carries `unapproved-forest` and none carries
`approved-forest`: the reviewer's rejection is a state no curation run
can move, so it wakes the row at the unchanged digest, its reason naming
the verdict label and the re-fire bound spacing the re-fires
(§forgejo/decisions/actionable-state-digest,
maitred#302). The fold is
computed once per gated row, not once per forest: a quiet forest pays one
digest computation per carrier row the sweep reaches, and one more for
each comment that arrives on a carrier;
moved, the row dispatches, naming the component that moved (a blocker's
state, a member's, the root's, a human comment); never observed, the
first run is commissioned and the observation is stored. The slot is
refreshed with the digest and its sub-digests once the dispatch lands, so
the next sweep asks its question of current values; a dispatch that
failed leaves the stale slot, and the following sweep retries. The gate is
armed wherever a `decompose` row is reachable — the root's row on every
path, the tracker's row on the sweep and on a comment whatever the
standing of the root that gates it — and an issue that reaches no such
row pays no digest reads: a root standing under a teardown order, a
kind-conflicting issue and everything that is not a root or a tracker
costs nothing extra. This trades recall for cost: a digest that
misses something a run could have acted on is recovered only by a change
to a folded fact or by a manually triggered sweep
(§forgejo/observability/triggering-a-sweep). Where the gate is armed it
answers before the watermark can, on every path — an
edge move changes the digest and emits no delivery, so a watermark
comparison beside the gate would suppress the re-curation the gate exists
to allow (maitred#209). A comment on an open root takes the root's
row under the same gate: a human comment is a folded fact and moves the
digest, while a comment by the configured decomposer identity folds
nowhere and holds off naming its authorship
(§forgejo/decisions/loop-prevention, maitred#147). A comment on an
open tracker takes the tracker's own row under that same gate, keyed to
the same root, whatever the standing of the root that gates it: the
tracker is where curation reports and where wrap-up and the operator's
instructions land, so what is said there is considered on arrival rather
than one interval later (maitred#280, maitred#319).
Arrival-time attention is bounded, however: because every counted comment
is by construction a new digest, each carrier's comment row re-fires at
the re-fire bound's pace **per forest** — one gated dispatch per forest
per interval, stamped on the forest's own re-fire slot whenever a gated
run lands from any carrier or path, so a thread's arrival rate is not
what commissions runs. The stamp either carrier's dispatch leaves is the
one the other's next arrival reads, so one forest gets one run per
interval whichever carrier asked for it (maitred#147,
maitred#280, maitred#319), and the pace is a rate rather
than a lock: it is checked and stamped under the event's own object key,
so two comments landing on one forest's two carriers at the same instant
can each land a run, as the digest gate's comparison has always allowed
(§forgejo/decisions/loop-prevention).
A comment on a
**member** is no carrier's row and consults no gate — it dispatches
`reassess` alone, its fact folded for the next sweep (maitred#280).

`decompose` has a second row, on the **tracker**, and it is what keeps a
forest alive after its commissioning (§forgejo/decisions/commissioning).
Closing the ideation issue is the commissioning gesture, and it also
removes the root from the sweep's enumeration of open issues: were the
root the only trigger, curation would end the moment the human
commissioned the work — while the work is exactly what reports the
discoveries a forest must absorb (a blocker nobody listed, a member that
turned out to need another, a landing set whose membership has moved). So
every open tracker is decomposed too, whatever the standing of the
`ideation` issue that gates it: the tracker is a carrier from the moment
it exists, and the root's closure is what makes the root's own row fall
silent, not what makes the tracker's row reachable. How many of
the forest's members still stand is no input to that question — the last
one to close ends the work, not the forest, whose lifetime is its
tracker's (maitred#279, maitred#319). The invariant holds of this row, not of
every path: the **unblock cascade** dispatches `wrap-up` the moment a
tracker's last blocker closes and consults no gate
(§forgejo/decisions/unblock-cascade), so a forest whose leg landed ends
there with no final look, and what this row backstops is the forest
whose leg was lost. A tracker whose `ideation` root still stands asks
that row at once rather than waiting a sweep for the root's row to
notice the forest; the one exception is a root standing under the
`teardown-forest` order, whose row is the order's and whose forest is
being retired rather than re-curated (§forgejo/decisions/forest-teardown,
maitred#319). A tracker with no `ideation` blocker at all holds off
naming that absence: a tracker not gated by a root is not a forest's
tracker, and the engine does not guess which root it belongs to
(§forgejo/decisions/transition-table). The test is one hop because the
tracker's own blocker set is the forest, and the tracker is itself a
member: it carries the membership edge from its root like every other
member does. The engine reads that edge as the forest's gate; it
never walks a graph to find one.

`decompose` and `wrap-up` are not symmetric, and not by oversight:
`wrap-up` waits for the tracker's blockers to close, because wrapping up
means collecting finished work; `decompose` on either carrier consults
no blockers, because a forest is under curation while
its tracker is open. The tracker's row therefore asks `decompose` before
it asks `wrap-up`, and where both are ready the rule an issue carrying
both reserved labels already states holds: decompose wins. That costs a
forest on the verge of closing one sweep, never more than one — the
dispatch refreshes the forest's stored digest, so the next sweep finds
nothing moved, the gate holds the curation row off and the close lands;
a close is never starved by the curation row (maitred#279). Where the
gate holds that row off on a tracker, the next row asks `forest-review`, and
this deferral is bounded differently, and on purpose: while a tracker a root
gates carries neither verdict label the close waits, however many sweeps ask
the review, because a forest no reviewer has read is not wrapped up unread —
a verdict is what ends the wait, and the verdict that says no hands the
forest to curation rather than back to the reviewer, so a tracker standing
under `unapproved-forest` waits on the run that verdict woke and not on a
second read of the graph it studied — or, where the gate cannot read the
verdict at all and no run can be commissioned, closes naming the standing
rejection, the veto recorded as overridden rather than satisfied
(maitred#301, maitred#309).
That is the one exception to #279's sentence, and the sentence speaks of
the curation row
alone — and of a standing forest's tracker alone: a tracker gated by no root
tracks no forest, owes no read, and its close lands as it always did — and
an order on the gate answers no part of this, the label modifying the root's
row alone (§forgejo/decisions/forest-teardown). Where no forest reviewer
identity is declared the review row is inert and, of a forest carrying
neither verdict, closes land exactly as they did before, so the read's wait
exists only where the operator declared an account
to do the reading (§forgejo/config/forest-reviewer-identity); where that
account is declared and silent, the state that asks the review re-fires at
the re-fire bound's pace rather than the close being dropped, which is how a
review that died before labelling is asked again
(§forgejo/reconciliation/rows-that-re-fire-at-a-digest-they-cannot-move).
For `wrap-up` the sweep stays the only row that fires it — an `outcome`
tracker's activity on the event path is a hold-off naming the label, save
the `forest-review` an edit or label change of an open tracker a root
gates and which carries neither verdict label asks (maitred#301,
maitred#309) — and the **unblock cascade** dispatches
it too when it newly unblocks a tracker, save where the review the
declaration reads is owed for its forest: the leg asks the declaration
itself, the gate included, and holds the close off naming the review, so the
sequence that closes a forest's last member cannot wrap a forest nobody has
read (§forgejo/decisions/unblock-cascade, maitred#301); where the
tracker instead stands under `unapproved-forest` with no `approved-forest`,
the leg names that verdict as what holds the close off, the sweep landing
the close that follows the run it woke (maitred#309). A tracker
gated by no root closes here as it always did (maitred#279). An order
on the gate changes this leg nowhere (§forgejo/decisions/forest-teardown).
A cascade leg applies the ordinary comparison for its own key, over the
issue and the blocker rows it reads before dispatching, and the sweep stays
the state-based backstop for the member the cascade's read could not see.

## The landing set's row

The sweep's `sync` row is the pull-request path's one row a digest
suppresses. Its declaration names the set: the grouping issue's state,
body and `sync` label's presence, and per member its number, state, the
member label's presence and its delivering pull request's head sha, open
and mergeable state and approval at that head
(§forgejo/decisions/inputs, §forgejo/decisions/sync-set). The grouping
issue's own number folds nowhere — the watermark keys the row by the
object — and no event fact joins the fold, so the sweep and an event
answer one digest for one state like every other row
(§forgejo/reconciliation/the-state-is-the-watermark). The members' and
the grouping issue's `updated_at` fold nowhere, and no label of the set
or its members folds beyond the two presences the row reads, so a
comment or a label toggle that moves no readiness does not re-run the
landing prompt; what the fold does carry is the grouping issue's
**body** — the merge order the landing run was told to honour — because
a ready set whose run reported an error is otherwise a fixed point the
backstop cannot fire on. The row is the backstop for set changes that carry no
delivery — an edge edit, a human closing a member, a human restating the
order: the candidate no event fired is caught within one reconcile
interval, and a set whose state has genuinely moved re-fires at once.
