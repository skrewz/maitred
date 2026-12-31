# Forgejo config

The engine is configured through canned prompts: every named action the
decision function can dispatch (§forgejo/decisions/actions) is mapped, in the
config, to the canned prompt that implements it. The engine code decides
*when* to act; the config decides *what* is dispatched. Alongside the
prompts sit a small number of scalar keys — the org, the reconciliation
interval, and the optional identities: the **decomposer identity**
(§forgejo/config/decomposer-identity), the **implementer identity**
(§forgejo/config/implementer-identity) and the **forest reviewer
identity** (§forgejo/config/forest-reviewer-identity). Config is
therefore no longer exclusively canned prompts.

## Canned prompts

The config maps each action — `implement`, `reassess`,
`fix-feedback`, `merge-or-wait`, `rebase`, `decompose`, `wrap-up`,
`teardown-forest`, `forest-review`, `sync` — to:

- a **prompt template** — the canned prompt: the hotelier task invocation
  (e.g. the `/issue-implementer`, `/pr-merger`, `/pr-feedback-fixer`
  invocations) plus their pre-flight checks,
- an **identity** — the single declared Forgejo login the task runs as
  (§forgejo/config/identity-collapse),
- a **timeout** — how long the task may run.

Pi expands a prompt template only when the dispatched message **starts
with `/<template-name>`** — the first byte must be the slash. A prompt
that opens with bare words travels to the agent verbatim: the identity's
canned prompt is never invoked and its parameter values are never
filled, which is how a `decompose` dispatch once reached the decomposer
with no issue URL at all. Every prompt template therefore begins with
the slash invocation and passes the object of the dispatch as its
argument — `.IssueURL` for the issue-path actions, `.PRURL` for the
PR-path ones. Text the config must state besides the URL (the fan-out
cap below, for instance) rides along as further arguments, **quoted**.
Pi tokenises an invocation's arguments on whitespace, respecting quotes
only, and a template body renders just the placeholders it names, so
unquoted text arrives as a scatter of positional arguments a template
that reads `$1` for the URL never renders — the extra text would vanish
as quietly as a missing slash does. One pair of double quotes makes the
sentence one argument, and the fan-out cap contract below rides whole in
exactly one such argument **that the deployment's template renders**: where
a template expands only the dispatch's URL and a site-vocabulary argument,
that vocabulary argument is where the contract rides. Which argument carries
the contract is beside the point to a run that reads every argument it is
handed; that its own template renders the argument holding it is the
deployment's duty. A deployment may render quoted arguments of its own in
the placeholders it names beside that one — the site vocabulary declaring
*the operator* reaches a run that way (§forgejo/config/loading) — but only
the contract states the cap, and no argument beside it may restate any part
of it: the contract is those numbers' one home, so a deployment whose site
vocabulary states them moves them into the contract beside the declaration
it carries there.

The numbers reach a run through no other door, so a template that renders
the contract in no argument it expands ships no cap at all — an uncapped
fan-out no run could notice from its own dispatch. What keeps that shut is
a duty of the deployment repository, not a check this repository holds: it
must check its rendered prompts before it dispatches — never a rule a run
that never met the cap could keep.

The template name is part of the contract. The identity's Pi prompt
directory must hold a template of that name, because Pi falls back to
passing the message verbatim when no template matches: a typo or a
missing command reproduces the silent no-expansion failure above, with no
error anywhere. This repository pins the names the deployment is expected
to follow; where a deployment uses others, it records them with the
config it deploys (§forgejo/config/loading).

| Action | Canned prompt |
|---|---|
| `implement` | `/issue-implementer` |
| `reassess` | `/issue-reassess` |
| `fix-feedback` | `/pr-feedback-fixer` |
| `merge-or-wait` | `/pr-merger` |
| `rebase` | `/pr-rebase` |
| `decompose` | `/issue-decomposer` |
| `wrap-up` | `/issue-wrapper` |
| `teardown-forest` | `/forest-teardown` |
| `sync` | `/set-lander` |

The `implement` prompt's pre-flight checks must, before creating any
branch or pull request, establish whether a delivery already exists for
the issue and, if one does, report and stay silent rather than start a
second one: the sweep re-fires `implement` at a state it has already
reacted to, spaced by the re-fire bound, so what keeps a re-fire of a
delivered implementation quiet is the **pair** — the engine's eligibility
predicate (no open pull request auto-closing the issue,
§forgejo/decisions/actions) and this pre-flight. Neither replaces the
other, and neither is the guard on its own: a prompt's instruction is
defence in depth rather than enforcement, and the predicate is one read
of the pull-request side that no graph row can substitute for — the
delivery is not a blocker, so an issue's blocker list says nothing about
whether its work already exists (§forgejo/reconciliation/the-state-is-the-watermark,
§forgejo/config/canned-prompts, maitred#211).

Reviews are configured separately, as the ordered lens list
(§forgejo/config/review-lenses); the retired `review` and `re-review`
entries have no row here, and `/pr-reviewer` is retired with them.

A prompt that asks for a URL the state cannot fill is a dispatch with no
object: the invocation would read `/issue-implementer ` and Pi reports
nothing over a command with no parameters. The engine therefore fails
such a dispatch at dispatch time rather than enqueueing it
(§forgejo/webhook/the-pipeline) — loud where a mis-set state would
otherwise be silent. It is a dispatch-time rule, not a load-time one: it
catches the state that carries no object without ever refusing to start
over a config that has yet to be rewritten (§forgejo/config/validation).

The `decompose` prompt template is held to one content requirement: it
must **name the fan-out cap** — the **default** of 20 members per
forest, and the **override** raising one forest to a **maximum of 50** —
and require the agent to **cite the cap it applied, and where it read
that override, whenever it fans out above the default and when refusing
to fan out further** (a root whose forest would exceed the cap in force
must be refused by name, not silently trimmed; a refusal under the
default says the forest carried no ask, or names the ask it could not
read as standing unedited). The override is the ask the operator
recorded in a comment on the forest's `ideation` or tracker issue, and
the comment counts as that ask only when **both** hold: its **author of
record** (§forgejo/client/operations) is the login the deployment
declares as the operator, **and** it still stands on its carrier
unedited since it was filed. Authorship alone is a gate an edit
rewords out from under: an edit leaves that record where the first write
put it — [Forgejo's comment-edit path rewrites the text of the row it
loaded, not its
poster](https://codeberg.org/forgejo/forgejo/src/commit/a6161221d8ee540e12e947f9ce8deca6acde2404/routers/api/v1/repo/issue_comment.go#L596)
— so an edited comment keeps the operator's authorship while no longer
carrying the operator's words.

The run settles the never-edited half from its own read of the comments on
the forest's two carriers, taken directly from the forge, whose comment
representation answers both timestamps — [the comment struct the API returns
carries a `created_at` and an `updated_at` for every
comment](https://codeberg.org/forgejo/forgejo/src/commit/a6161221d8ee540e12e947f9ce8deca6acde2404/modules/structs/issue_comment.go#L11)
— so `created_at` equal to `updated_at` is no edit since filing, and a
comment whose `updated_at` has moved past its `created_at` carries no ask
whatever its author of record. A comment whose record shows no readable
`updated_at` at all — the forge answering none, or the zero instant behind
it (§forgejo/observability/the-outcomes-view) — is no ask either, and
settles as an edited ask settles, so a record the forge answered short of a
timestamp cannot keep a raise in force unseen: the forest settles at the
default, and where a refusal follows the report says which comment and why.
The engine's own comment read returns author and body and no timestamps
(§forgejo/client/operations), so this is the run reading the forge, not the
dispatch handing it timestamped records.

The operator is the single login the site vocabulary the `decompose`
dispatch renders — the deployment's own configuration, never this
specification — declares **as the operator**; a login that configuration
names as any of its identities, `engine_account` included, is never that
login, so no run resolves the phrase to itself. No key declares the
operator, so what a run reads is the text its own dispatch renders, and
where that text declares no login as the operator, no forest is raised
at all. Words of that author instruct, words of any other author, a
dispatched run included, are context; the phrase *the operator's
comment* in §forgejo/decisions/actionable-state-digest settles when
curation wakes, never what the cap is.

Where that author left more than one ask, the most recent on either
carrier settles the cap, measured by when a comment was filed, so a
revised ask is a new comment, and a later one that lowers an earlier
raise within that span, or withdraws it, is the ask in force. An edited
ask settles no ask either: it is still the most recent comment by that
author that would have settled the cap, and the forest settles at the
default rather than at any ask behind it — an edit that retires an ask
must fail the same way an edit that rewords one does, or a hand that
cannot reword an ask need only edit the withdraw that ended it.

The governing ask sets the cap to the number it names, between the
default and the ceiling: an ask that raises and names no number raises
to the ceiling, one that lowers or withdraws and names no number raises
nothing, and one naming a number outside that span is no ask, leaving
the default standing rather than reviving an earlier ask.

An edited raise fails closed and fails loudly on top of settling: the
run applies the default, refuses an over-cap fan-out by name rather than
trimming it, and records on the forest's tracker the comment it refused
and why, so a tampered raise leaves its mark on the page where the
operator already reads the forest's state. The report links the refused
comment by its own address rather than repeating its text, which an edit
left no longer the words of the author it names.

That report is a write onto a carrier a forest's dispatch reads, so it is
filed under the same login the `decompose` entry dispatches under, and
`decomposer_identity` must name that same login: the digest excludes
comments authored by the login that key names, and by the engine's own
account, and reads nothing from the `decompose` entry's identity
(§forgejo/decisions/actionable-state-digest), so a deployment that spells
them apart files every refusal under an author the digest counts and wakes
the very forest the refusal refused. Leaving that key unset fails the same
duty from the other side: unset it names no author to exclude, so the
report this clause demands is an input like any human's words, and the
next sweep dispatches the run that filed it to refuse the same standing
ask again — the event path holds a tracker's comment row off naming an
undeclared composer, so it is the sweep that fires
(§forgejo/config/decomposer-identity). No loader check compares the two —
the equality is the deployment's to keep, as
§forgejo/config/forest-reviewer-identity records of the pair it names
there.

This widened test narrows paths rather than closing them. An account
holding admin or owner on the repository hosting the forest may set
comment timestamps as it writes its words — the edit route guards that
write on no other check — and a later withdraw or lower may be deleted
by any account the forge lets comment on the carrier, because removal
asks only for write and leaves no mark on either path this gate reads:
the engine's event path maps a comment's creation alone, so a deletion
arrives as no event, and on the sweep path the deleted comment simply
drops out of what the run reads, so a deleted withdraw revives the raise
behind it in silence; the never-edited half asks only that a counted ask
be a comment standing where the run reads it, and supplies no trace of a
removal.

What closes both routes is a carrier no dispatched identity may write,
and that closure takes this clause's mark with it: the refusal's report
and the decomposition's own are both writes such an identity makes on the
carrier, so a deployment choosing it owes both a home elsewhere — the
operator's ask still lands, since a person files it. For the timestamp
route it takes, additionally, that no dispatched identity holds admin or
owner there. Neither is anything but a fact of the site this
specification does not speak for, to be settled before these words are
deployed.

What this clause leans on is a run's compliance, not a rule the forge
enforces: the engine stays cap-blind, reading no number and counting no
members against a cap, and the mark a refusal leaves is one comment the
refusing run files itself. A body attests only to who opened it, so no
body carries an ask — neither an operator's words parked in one nor the
tracker's machine-written current-state block
(§forgejo/reconciliation/the-tracker-block). The cap belongs to the
outcomes design, not to the engine.

The config also names the **org** the engine tracks (the organisation
whose role-holding repositories it watches
(§forgejo/webhook/repository-roles)), sets the
**reconciliation interval** (`reconcile_interval`): how often the
reconciliation sweep runs (§forgejo/reconciliation/scheduling), carries
the ordered **review lens list** (§forgejo/config/review-lenses), and may
set the **stale-merge threshold** (`stale_merge_threshold`): how long an
approved, mergeable and still-unmerged pull request delivering a
landing-labelled forest member may stand before the outcomes view warns
the forest is waiting on a human
(§forgejo/observability/the-warnings-a-forest-carries). The key is
optional and its absence is the one-hour default, never zero — an unset
bound would make every approved head stale the moment it was approved. A
negative value is a load error, not a silently defaulted one.

## Review lenses

Reviews are not one action with one prompt: the config declares an
ordered list of **review lenses**, each with its own identity, canned
prompt, and timeout:

```yaml
reviews:
  - identity: reviewer-minimalism
    prompt: '/pr-minimalism-reviewer {{.PRURL}}'
    timeout: 30m
  - identity: reviewer-maintainability
    prompt: '/pr-maintainability-reviewer {{.PRURL}}'
    timeout: 30m
  - identity: reviewer-security
    prompt: '/pr-security-reviewer {{.PRURL}}'
    timeout: 30m
```

Extending or contracting the chain is an edit here, not a code change.
The list is **ordered**, and the order is the chain's: the first lens
biases the implementation before the later ones see it, and because
approvals do not survive a push, complexity added to satisfy a later
lens comes back through the earlier ones (§forgejo/decisions/review-lenses).

`identity` is a **declaration in the operator's voice**, the same
standing as `implementer_identity` and `decomposer_identity`: the
decision function compares it against review authors by exact,
case-sensitive equality to decide which lenses owe a verdict, and the
engine never infers the roster from the reviews it reads. It grants no
privilege **on the forge** — a lens's rights live there, not in this
key. It is not privilege-free in the deployment, though: this key is
also the persona name the queue resolves, so it decides whose
environment variables and file copies land in the task's working
directory, and the login it names must not be an actor's
(§forgejo/config/identity-collapse). An audit of which config keys name
credentials therefore reads every `identity` in the file, not just the
ones spelled `persona` elsewhere.

Per lens: `identity` and `prompt` are required, `timeout` must be
positive, and the prompt is held to the same canned-prompt
contract as an action's. A lens identity appears at most once; in a
directory merge the lists concatenate in sorted file order and a
repeated identity is a conflict, exactly as with the scalar keys. A lens
identity must also be **no actor's login**: it may not equal
`implementer_identity`, `decomposer_identity`, or the `identity` of any
action entry, because one declared name is both what the decisions
compare a review author against and the persona the task runs as — a
lens naming an actor would let that account satisfy its own gate
(§forgejo/config/identity-collapse). Repeated and colliding identities
are plain validation failures, not the config-or-binary mismatch: the
binary and the config agree about the schema; the deployment wrote a
config that contradicts itself.
At least one lens is required (§forgejo/config/validation): with no
lenses nothing reviews, and a chain of zero would silently pass every
gate that reads the chain.

## Identity collapse

Every entry that declares a prompt — each action and each review lens —
declares **exactly one** name: `identity`, whose value is the Forgejo
login. There is no second key.

Before the collapse an entry could carry two: `identity`, the login the
decisions compare, and `persona`, the name handed to the queue system
and thence to hotelier. Two keys holding one string by convention alone
are a fact about the deployment rather than about the schema — they can
disagree while nothing anywhere reports anything wrong — so the pair is
collapsed into the one field the login belongs in. What the engine
enqueues as the task's persona name is now the entry's declared login,
verbatim, and downstream consumers key on that login and on nothing
else: never a derived value such as an email hash, which moves when an
email is regenerated while the login stands still.

The collapse is a **schema change validated as an exact set of keys in
both directions**, the same stance the action set already takes: an entry
with no `identity` fails the load as a missing required field — the field
is never defaulted — and a key the binary does not declare fails it,
naming that key. The full list of load-time failures, and the category a
key the binary does not declare classifies into, belong to
§forgejo/config/validation.

One rule the collapse itself puts on the load: **the login whose verdict
a gate counts must not be a login the config declares as an actor**; the
enumeration of those logins, and the refusal of a lens identity equal to
one, belong to §forgejo/config/review-lenses. Before the collapse that
collision needed two coincidences to matter; with one name that is
simultaneously what the decisions compare review authors against and the
persona the task is materialised with, one mistyped lens entry would hand the
implementing account a gate whose whole job is to be somebody else's verdict.
The reasoning holds for `engine_account` too, whose own rule belongs to
§forgejo/config/engine-account.

**The name travels, so the pairing downstream must fail closed.** The
persona name the queue system receives is read off a key the operator
thinks of as a login, so renaming or recreating that account silently
re-points every task in the role at a different persona — a different set
of environment variables and file copies on the runner. The engine cannot
ask whether a persona of that name exists. What makes the coupling safe
is one deployment-side property: a task whose persona name resolves to
nothing must be refused, never run under the runner's own identity. That
property belongs to the deployment, not to this binary; it is stated here
so the failure mode has a home in the specification.

**The deployed config must land in the same window as the binary.** A
deployment that ships this binary over a config that still carries
`persona:` does not start — loudly, with the mismatch named — and a
config written for this binary run by the older one does not start
either, but as *other fault* for want of a persona: only the newer binary
has the key-set check that names the mismatch. The engine-side half lives
here; the deployment half belongs to the deployment repository, and the
two land together as the landing set named on the forest's tracker. In the
meantime the in-repo sample (`config/forgejoeng.yaml`) carries the new shape, so anything
built from this repository is already speaking it.

What the collapse does **not** touch: the queue payload's `persona`
field, which is the queue system's name for the actor and now simply
carries the login; the trigger config's `persona`, which belongs to the
trigger subsystem and never named a forge account
(`specification/overview.md`); and the decision comparisons, which read the
same declared logins they always did.

## Decomposer identity

One optional key names the Forgejo identity that performs decomposition —
the author of forest members:

| Key | Required | Value |
|---|---|---|
| `decomposer_identity` | no | the login of the decomposer account; read by one guard alone — a comment on one of a forest's two **carriers** (its open `ideation` root, or its open `outcome` tracker) authored by this identity holds off, any other author's asks that forest's digest gate, save that a tracker's comment row fails closed when the key is unset (§forgejo/decisions/transition-table, §forgejo/decisions/loop-prevention, maitred#147, maitred#280); issue authorship still gates nothing (maitred#135) |

The key is **optional**: an unset optional key is never a load error
(§forgejo/config/validation). The key grants no privilege and admits
nothing by itself — it names the account that composes forests; the
engine retains it as the operator's declaration of who composes forests
and reads it in exactly one place: the author guard on a comment at a
forest's carrier — its open `ideation` root, or its open `outcome`
tracker — where the decomposer's own comment must not
re-trigger the forest (§forgejo/decisions/loop-prevention,
maitred#147, maitred#280). The guard compares the delivery's `sender.login`
against the declared key by **exact, case-sensitive equality** — the
same rule the `fix-feedback` ownership gate applies to
`implementer_identity` below. What the loader keeps is the pair inside
this repository: where the key is set, it and the `decompose` entry's
`identity` name **one account**, and a config that spells them apart is
refused at load, naming both logins (§forgejo/config/validation,
maitred#330) — an unset key is no divergence, and declaring it stays
optional. The two must agree because the run that fans a forest out files
its refusal report — the record naming the ask it would not read as
standing — on the forest's tracker, the carrier a decomposition reports on
under the login its dispatch runs as (§forgejo/config/canned-prompts,
§forgejo/decisions/transition-table), while the digest that gates the
forest counts every author this key does not exclude: spell the pair apart
and each refusal moves the digest that gates the forest the refusal
refused, waking it and re-firing the filing run each interval
(§forgejo/decisions/actionable-state-digest). What stays the operator's is
the pair's **currency** against the account on the forge: a declaration
that does not match the account that actually posts (a stale key, a
renamed account) leaves the guard silently fail-open, because no loader
here can ask a forge what its logins are; the dispatch reason on the root's
comment row names the comment's author, so such a mis-declaration is
legible in the decision log. Unset, the guard excludes nothing and
the fold counts the decomposition's own words as facts; on the root's
row that is the documented inert reading, but the tracker's comment
row **fails closed**: with no composer declared the engine cannot
tell the decomposition's report from a human's fact on the carrier
the report lands on, so the row holds off naming the undeclared
identity and the sweep stays the recovery (maitred#280). No
other decision compares it — what gates a forest member is still the
`forest-seeding` hold-off, and issue authorship gates nothing
(maitred#135). In a directory merge, files that set the key
must agree, exactly as with the org; a conflict is a load error.
Whether the same comparison should reach `implementer_identity`,
`forest_reviewer_identity`, or the pair
§forgejo/config/forest-reviewer-identity names is **left open** here:
neither required nor foreclosed.

Why a config key and not a repository topic: topics mark *repositories*
(the discovery vocabulary, exactly as `maitred-enabled` works), not users.
"Who authored this issue?" is a fact about the account, which the
repository-marking vocabulary cannot answer; and the identity must be the
operator's declaration, not something the engine infers. The key records
who composes forests; it gates no work item — only the author guard on a
comment at one of a forest's two carriers
(maitred#135, maitred#147, maitred#280).

## Implementer identity

One optional key names the Forgejo identity that implements work and
fixes review feedback:

| Key | Required | Value |
|---|---|---|
| `implementer_identity` | no | the login of the implementer account; the `fix-feedback` dispatch compares the PR's author against it — a PR authored by anyone else holds the action off (§forgejo/decisions/loop-prevention, maitred#143) |

The key is **optional**: an unset optional key is never a load error
(§forgejo/config/validation). Unset, the ownership gate is **inert**:
`fix-feedback` dispatches exactly as before, whatever the PR's author
— a missing declaration is not treated as a gate. In a directory
merge, files that set the key must agree, exactly as with the org and
the decomposer identity; a conflict is a load error.

Why a config key follows the decomposer identity's reasoning: topics
mark repositories, not users, and the gate must be the operator's
declaration, not something the engine infers. The two keys name
different roles: the decomposer composes forests and its identity
guards one row alone — a comment at a root (maitred#135,
maitred#147); the implementer implements and fixes, and its
identity holds `fix-feedback` off the pull requests it does not own —
the churn of an implementer dispatched onto a human's PR, answering
reviews the human is handling themselves, is what the gate prevents
(maitred#143).

## Forest reviewer identity

One optional key names the Forgejo identity that reviews forests:

| Key | Required | Value |
|---|---|---|
| `forest_reviewer_identity` | no | the login of the forest-reviewer account; the `forest-review` row dispatches under it and names it in its reason, and the `implement` row's forest approval leg reads it (§forgejo/decisions/transition-table, §forgejo/decisions/actions, maitred#301, maitred#332) |

The key is **optional**: an unset optional key is never a load error
(§forgejo/config/validation). Unset, the `forest-review` row is
**inert**: its hold-off names the undeclared key, and the engine never
dispatches a review under a login it guessed at — a review authored by
a login nobody declared would attribute a verdict to an account whose
credentials may not even exist. Unset, no member of a forest waits on
the fresh read that row owes either: the `implement` row dispatches such
a member as it dispatches a work item no verdict speaks of, and the
rejection's hold-off stands either way (maitred#332). In a
directory merge, files that set the key must agree, exactly as with the
org and the other identity keys; a conflict is a load error. This
section is that rule's one statement: the rows, the predicates and the
other specification sections cross-reference here rather than restating
it.

Why a config key follows the decomposer identity's reasoning: topics
mark repositories, not users, and which account reads a forest must be
the operator's declaration, not something the engine infers. The key
and the `forest-review` entry's `identity` name the same account — the
key is what the decision names in its reason, the entry's identity the
persona the task runs as (§forgejo/config/identity-collapse) — and a
deployment that wired them to different logins would log a dispatch
under a name that did not perform it, so the two spellings are the
operator's to keep identical, where the composer's pair —
`decomposer_identity` and the `decompose` entry's identity — is refused at
load instead (§forgejo/config/decomposer-identity, maitred#147,
maitred#330). Like `engine_account` the login is refused at load
if it equals the engine's own account, and it joins the enumerated set of
actor logins a review lens may not share (§forgejo/config/engine-account,
§forgejo/config/review-lenses, §forgejo/config/identity-collapse).

## Engine account

One required key names the Forgejo login of the engine's own account —
the identity its reads and direct writes are authored as:

| Key | Required | Value |
|---|---|---|
| `engine_account` | yes | the login of the engine's own account; the forest's actionable-state digest excludes its comments, so the digest gate needs it to tell the engine's own reports from a human's words, and the same login is half of the exclusion that names which comments are an input to `reassess` (§forgejo/decisions/actionable-state-digest, §forgejo/decisions/actions, maitred#209, maitred#262) |

The key is **required**: an unset one is a load error
(§forgejo/config/validation), never a silently inert gate. Without it
the digest would fold the engine's own report comments, move on every
sweep and re-trigger the run that wrote them — the pathology the
digest's exclusion list exists to prevent — so a blank is worse than
no digest at all, and the digest refuses to read a forest without an
account (§forgejo/decisions/actionable-state-digest, maitred#209).
In a directory merge, files that set the key must agree, exactly as
with the org and the scalar identity keys; a conflict is a load error.

The key grants no privilege and admits nothing: like the scalar identity
keys it is the operator's declaration, and it is stale in the same way
— a renamed account folds its old login's comments forever, a
reproducible diagnosis in the decision log rather than a silent loop
(§forgejo/config/decomposer-identity, maitred#147). Unlike them
it names no persona that runs a task: the queue resolves the actions'
and lenses' identities, never this one (§forgejo/config/identity-collapse).

It must also name **no login the config declares elsewhere**: the key is
refused at load if it equals any action's or lens's `identity`, or any
scalar identity. Both guards that read a delivery's sender — the digest's
exclusion of the engine's own comments and the hold-off on the current-state
edit the tick provokes (§forgejo/decisions/loop-prevention) — read this login
as a fact about *who authored the delivery*, so a config that named an
implementing account here would drop that account's own edits before the
re-fetch, quietly discarding the prose change the tracker's revision exists to
capture. Those two comparisons, like every comparison of a declared identity,
are by exact, case-sensitive equality (§forgejo/config/decomposer-identity,
§forgejo/config/review-lenses), so the key must be spelled as the forge spells
the account: a differently-cased spelling leaves the guard fail-open, and the
churn is what shows in the decision log. Load-time is the only place the
property can be established: the sender alone cannot tell the engine's
handwriting from an agent's (§forgejo/config/identity-collapse).

## Tracker chart

The engine writes one thing to the forge: a tracker's current-state block
(§forgejo/reconciliation/the-tracker-block). Two optional keys shape what that
block says, and neither opens a door: the write itself is authored by the
account `engine_account` names under the token its reads already use, so no
key here is a secret and no second identity exists for it (§forgejo/config/engine-account,
§forgejo/client/the-one-mutation).

| Key | Required | Value |
|---|---|---|
| `tracker_timezone` | no | the zone the block's stamps are rendered in — the `Last revisited by maître d' engine:` line and a closed member's `closed` line alike. An IANA name (`Australia/Sydney`); unset means UTC |
| `mermaid_max_source_characters` | no | the ceiling past which a rendered source collapses to one node per repository (§forgejo/renderer/collapsing). Unset means `50000`, the length the forge's own Mermaid renderer draws by default — the collapse threshold is worth no more than what the forge will actually draw |

Both keys are inert when unset — the zone is then UTC and the ceiling the
default above — and never a load failure on their own. A timezone that will not
load and a negative ceiling are load errors (§forgejo/config/validation): a
stamp rendered in a zone the deployment did not ask for, and a ceiling no graph
can fit, are both a deployment that believes it configured something. A ceiling
of zero is the same as saying nothing, since YAML gives a key no other shape.

In a directory merge, files that set either key must agree, exactly as with
the org, the interval and the identity keys: a conflict is a load error.

## Placeholders

Prompt templates are Go `text/template` templates. The engine fills the
placeholders at dispatch time, from the event and the re-fetched state:

| Placeholder | Value |
|---|---|
| `.Repo` | the affected repository's `owner/repo` full name |
| `.Kind` | `issue` or `pr` |
| `.Number` | the issue or pull request number |
| `.IssueURL` | the issue's `html_url` (empty for PR dispatches) |
| `.PRURL` | the pull request's `html_url` (empty for issue dispatches) |
| `.Sender` | the login of the user who caused the event |
| `.Action` | the dispatched action's name |

## Loading

The config is loaded from a file, or from a directory of `.yaml`/`.yml`
files merged in sorted order (an action may be defined in only one file),
located by `MAITRED_FORGEJOENG_DIR` (default
`/etc/maitred/forgejoeng.yaml`). The config is deployed by the
deployment repository.

## Validation

Loading **fails at load time** — mirroring the trigger `Validate()` — when:

- an action the decision function references has no entry (a missing prompt
  is a load error, never a runtime surprise),
- an entry's identity or prompt is missing, or its timeout is not positive
  (§forgejo/config/identity-collapse),
- the config carries a key the binary does not declare at that depth — the
  retired `persona` among them, refused by name
  (§forgejo/config/identity-collapse),
- `reconcile_interval` is missing or not positive,
- `stale_merge_threshold` is negative: the option is optional, so a
  negative value states nothing the default does not already state, and a
  config that guesses on the operator's behalf is a load error
  (§forgejo/observability/the-warnings-a-forest-carries),
- a prompt template does not parse, or references a placeholder that is not
  in the placeholder table above,
- the config names an action the decision function does not dispatch,
- the org is missing, or a directory's files disagree about it, about
  `reconcile_interval`, about `stale_merge_threshold`, about
  `decomposer_identity`, about `implementer_identity`, or about
  `forest_reviewer_identity`,
- the engine's own account (`engine_account`) is missing: the digest
  gate cannot exclude the engine's own comments without it
  (§forgejo/config/engine-account),
- `decomposer_identity` is set and names a login the `decompose` entry
  does not dispatch under: the composer's report must be authored by a
  login the forest's digest excludes, so a deployment whose two spellings
  of that account differ is a load error naming both logins
  (§forgejo/config/decomposer-identity, maitred#330),
- `engine_account` names a login the config declares elsewhere: the guards
  that read a delivery's sender would hold that account's own work off unread
  (§forgejo/config/engine-account),
- `tracker_timezone` is set to a zone that will not load, or
  `mermaid_max_source_characters` is set to something that is not positive
  (§forgejo/config/tracker-chart),
- a directory's files define the same action twice.

The lens list is validated with the actions: it must hold at least one
lens, every lens must carry its one declared identity and a prompt with a
positive timeout, identities must be unique and none may be a login an
actor already declares (§forgejo/config/review-lenses), and a lens prompt
is parsed like an action's (§forgejo/config/review-lenses). A config that
still names the retired `review` or `re-review` action entry fails the
unknown-action check, and a config with no `reviews:` list fails the
empty-list check: either way the failure is the config-or-binary
mismatch (§forgejo/config/validation) — the loud half of the
config-before-binary rule, telling the deployment to write the lens
list before the binary that retired the singletons is deployed.

Optional keys are the exception: `decomposer_identity`,
`implementer_identity` and `forest_reviewer_identity` unset are valid
and never a load error
(§forgejo/config/decomposer-identity, §forgejo/config/implementer-identity,
§forgejo/config/forest-reviewer-identity).

The two exact-set failures — an entry missing for an action the binary
knows, and an entry the binary does not know — are one named cause, the
**config-or-binary mismatch**, distinguishable from every other load
failure without matching text. It is the signature of half a
config-and-binary change having landed, and surfaces must be able to say
so (§forgejo/observability/why-the-engine-is-off). A failure that is
neither that mismatch nor one of the loading kinds — no config at the
location, a config that cannot be read or parsed
(§forgejo/config/loading) — is a third thing: a fault, but not one of the
named ones.

Loading fails **closed**, and that fixes the upgrade ordering: a binary
that references a new action requires every deployment's config to
carry that entry **first**. Extending the enum is therefore a
config-before-binary change — a deployment whose config has not gained
the entry does not start, which is the loud failure; a prompt that
merely went missing at runtime would be the quiet one.

Shrinking the enum is the mirror image, and the same rule: a config
that still names an action the binary no longer dispatches fails the
unknown-action check above, so the deployment's config must **stop**
naming the action before the binary that has forgotten it is deployed
(maitred#151).
