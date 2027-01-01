# Forest renderer

A forest — an ideation root, the rows it blocks, and the blocking edges
between them — has one drawing. The renderer turns that graph into the
`flowchart TD` source that draws it, so the drawing follows rules rather than
an agent's judgement (§forgejo/renderer/the-contract). The renderer reads no
forge and caches nothing: it is a function from a graph to a string, and the
caller that gathers the graph is where the freshness rules below are honoured.

The rendered source is the payload of a tracker's current-state block;
splicing it into the fence pair, writing the block, and gathering the graph's
facts from the forge belong to the caller, not here.

## The contract

- **Determinism.** The same graph renders to a byte-identical source, so a
  diff in the output means the graph moved. Nothing in the renderer depends on
  the wall clock, on map iteration order, or on the order the caller happened
  to gather rows in (§forgejo/renderer/determinism).
- **A drawing, not a judgement.** Every shape, prefix, colour and edge is
  decided by the rules below. The renderer never invents an identifier, a
  colour or an edge, and never draws what the graph does not state.
- **The vocabulary is the graph's.** An identifier is derived from a repository
  and a number, never from a title (§forgejo/renderer/identifiers-and-shapes);
  a colour is read from a label (§forgejo/renderer/classes-and-strokes); an
  edge exists because a blocking edge exists (§forgejo/renderer/edge-classes).

## The source

The source is, in this order:

1. `flowchart TD`,
2. the note lines (§forgejo/renderer/note-lines),
3. one declaration per node, in **node order**: the root, then the trackers,
   then the members — each group by repository name, then by number,
4. the work-order edges, sorted by source, then target,
5. the `classDef` declarations, in the order `root`, `tracker`, `member`,
   `human_blocking`, `closed`,
6. the `class` statements, in that same order, each naming its members in node
   order.

Every line but a note line is indented two spaces, and the source ends with a
single newline so a caller may splice it into a fence pair verbatim. No
`subgraph`, no `click` and no `/* */` comment appears anywhere, and a label
carries no HTML beyond `<br/>`, the anchor and the chip spans below.

## Identifiers and shapes

A node is an issue in the forest. Its identifier is `i_<name>_<number>`, where
`<name>` is the repository's name — the last `/`-separated element of its
`owner/repo`, lowercased — with every non-alphanumeric character folded to `_`,
and `<number>` is the issue's number. An identifier is never derived from a
title and never invented: an issue's two spellings share one identifier, and a
graph that names an issue twice — or names two issues whose identifiers fold
together — is an error rather than a silent overwrite.

The drawing's identity for a repository is its bare name read case-insensitively,
the owner never reaching the drawing (§forgejo/renderer/labels). Two
repositories whose bare names match — a fork or a mirror under a second owner —
therefore could not be drawn apart by either view, and guaranteeing a forest
holds none is the caller's work, like the graph's other facts.

The shape carries the role:

| Role | Shape |
|---|---|
| the ideation root | hexagon `{{"…"}}` |
| an outcome tracker | stadium `(["…"])` |
| a work item | rectangle `["…"]` |
| a sync issue | rectangle `["…"]`, its label carrying its members' numbers |
| a human task | rectangle `["…"]` prefixed `🧑` |

The role prefix sits outside the anchor, before the label text; where the node
is also closed the `✅` mark follows the role prefix
(§forgejo/renderer/closed-members).

## Labels

A label is the issue's reference and a summary of it:

    <repo>#<number> · <summary>

`<repo>` is the repository's name — the bare last element of its `owner/repo`, not
`owner/repo` — and `<summary>` is the summary the graph carries for the node,
whole and collapsed to single spaces: a caller that passes a whole title has
every word of it drawn, since a title cut short costs the reader more than a
tall node does. No word count bounds a label — the wrap stated below keeps a
long one readable, and the only length that changes the drawing is the source
ceiling that collapses a forest to one node per repository
(§forgejo/renderer/collapsing). A sync issue carries the numbers of the members
that block it after the summary, in ascending order, as
` (#<m1> #<m2> …)` — every member with a work-order edge into it, including one
the transitive reduction drops from the drawing. A tracker is not among them: a
tracker's blocking edges are counted into its fan and drawn nowhere
(§forgejo/renderer/edge-classes), so a tracker sharing a blocking edge with a
sync issue is stated neither in its label nor in the drawing. Whether a tracker
can block a sync issue in a real forest is the forest owner's to answer, and
this is where the answer lands.

The summary and the repository half of the reference are the graph's text, so
they are escaped: `&`, `<`, `>` and `"` become their HTML entity references,
and a character below the space — every line break included — is dropped rather
than left raw, since no printer should act on it — a chip's text escaped the
same way (§forgejo/renderer/label-chips). A label carries no other
markup. A repository name carrying whitespace or any other character that is
not printable is an error: no source line — label or note — could carry it.
Where the graph carries no summary for a node, its label is its reference
alone: the separator never stands without a summary to separate.

The summary text is wrapped in an anchor carrying `href` set to the issue's web
URL, `target='_blank'` and `style='color:inherit'`, in that order, quoted with
single quotes inside the double-quoted label. The URL is the graph's, never
composed from a host the renderer knows, and its scheme must be `http` or
`https` — the navigation the anchor exists for; a `javascript:` or `data:` URL
quotes cleanly yet turns the label into a clickable script. A URL that cannot
sit inside a single-quoted attribute, or whose scheme is neither, is an error.

The label is wrapped past about 30 characters: when the wrapped text would
exceed 30 characters the break falls after the `·` separator, and the remaining
text then breaks at spaces so no line runs past 30 characters. The `<br/>` this
produces sits inside the anchor.

### Label chips

A node's label may carry **chips**: the marks that state which labels apply to
the issue it draws. A chip carries its text and, optionally, a colour. Chips
are drawn after the anchor, in the order the graph carries them, one space
apart; the source puts no `<br/>` between them, so an overflowing line wraps as
chips by the forge's own renderer.

A chip's colour travels into the graph as the class strokes do — the forge's
label colour, read fresh by the caller — and the renderer invents none: a
malformed colour is an error rather than a guess, and a chip that travels with
no colour is drawn as its escaped text bare, carrying no background. That is
how a mark the graph states without any label colour to draw by reaches the
source.

A chip that carries a colour is drawn as
`<span style='background:#<hex>;color:#<contrast>'><text></span>`, quoted with
single quotes inside the double-quoted label as the anchor is. The contrast is
no invention either: it is `#000000` when the background is light and
`#ffffff` when it is not, the background counted light when its YIQ luminance
`(299R + 587G + 114B) / 1000`, over channels read `0`–`255`, reaches `128`.

Which of an issue's labels fold into chips, and what the fold draws for the
names it excepts, belongs to the gatherer rather than the drawing
(§forgejo/reconciliation/the-tracker-block): the chip is the drawing's form and
the fold is the graph's fact. A chip states one issue's labels, so a collapsed
node — which stands for a repository, not an issue — draws none.

## Edge classes

The graph states blocking edges: `from` blocks `to`. Only a member's blocking
edge reaches the source, drawn as a **work-order** edge `==>` — except into a
**set**: a sync issue the work order blocks with more than one edge gathers
those members to land together, and the work-order edges drawn into it are
dotted `-.->` rather than solid, so a gathering reads as one gathering rather
than unrelated chains meeting by chance. A sync issue the work order blocks
with one edge is a relay, not a set, and its edge stays `==>`. Set-ness
follows the work order before the transitive reduction drops any edge, as the
sync label's member list does: a set left with one drawn edge draws that edge
dotted, because the graph still says two members block it.

Two kinds of edge are stated elsewhere and drawn nowhere, because each says
what the drawing already says. A **membership** edge out of the ideation root —
into any row, a tracker included — states which issues the forest holds, which
the source's first note line states by naming the root
(§forgejo/renderer/note-lines): a forest hangs from its root by definition, so
one line per member adds nothing but lines crossing the chart. And every
blocking edge with a tracker at either end, the root's membership edge aside,
is never drawn either, the fan it would have drawn being stated in a note line
instead. So the forest's work order reads as a chain, and a tracker — which
every member waits on and which waits on nothing it must order — stays a single
node rather than a hub spraying lines across the chart.

Work-order edges carry no transitive edge: where a path of at least two
work-order edges already reaches the target, the direct edge is redundant and
is dropped. A work-order cycle has no reduction and is an error, as is an edge
naming an issue the graph holds no node for. An edge from an issue to itself
states nothing and is drawn nowhere. Edges that fold to the same pair are drawn
once.

## Classes and strokes

Five classes are declared, in the order `root`, `tracker`, `member`,
`human_blocking`, `closed`:

```
classDef root stroke:#<hex>,stroke-width:2px
classDef tracker stroke:#<hex>,stroke-width:2px
classDef member stroke:#<hex>
classDef human_blocking stroke:#<hex>
classDef closed stroke:#<hex>,stroke-dasharray:4 3,fill:#<hex>,fill-opacity:0.25
```

Five classes, five hexes: the `closed` dim's `fill` carries the same hex as
its own `stroke`, so no sixth hex travels in with the graph.

A node carries exactly one class: `root` for the root, `tracker` for a
tracker, `human_blocking` for a now-blocking human task, `member` for every
other member — a human task that is not now-blocking included, whose role
the `🧑` prefix carries — and `closed` for a closed member.

A human task is **now-blocking** while it stands open and every work-order
blocker the graph states for it is closed — a human task with no work-order
blocker at all included. The wait the border states is this forest's own work
order, which is not the listing the outcomes view reads: an open blocker that
stands in no row of this forest holds `human_task_blocking` back there while
the border still says the person is the wait
(§forgejo/observability/the-warnings-a-forest-carries,
§forgejo/reconciliation/the-tracker-block). A blocker here is a node with a
work-order edge into the human task, read before the transitive
reduction drops any edge (§forgejo/renderer/edge-classes). The class marks the
wait with nothing but the border: a now-blocking human task's orange stroke is
its only difference from `member`, and a closed human task keeps the `closed`
class whatever the border would have said.

No `stroke` hex is invented by the renderer: each is read **fresh at each
render** — from the colour of the label that names the role on a forest
issue, or supplied by the caller where no role label names the class, as is
the way with `member`, `closed` and `human_blocking` — and travels into the
graph as the graph's own data. The renderer reads no forge and caches no
hex, which is what makes a label recoloured in the forge show in the next
chart. Beyond the `closed` dim no `fill` is set, no `color` is set and no
`stroke-width` above `2px` is set — the inline background and contrast a
coloured chip carries aside (§forgejo/renderer/label-chips).

## Closed members

A node that is closed carries:

- the `✅` mark before its label text,
- `text-decoration:line-through` on the anchor's inline style, after
  `color:inherit`, and never on the node, so the strike crosses the words and
  not the box, and
- a `<br/>closed <YYYY-MM-DD HH:MM> <TZ>` line after the anchor, rendered in
  the configured timezone from the issue's close time.

The `closed` class itself goes to a closed **member**: the root and a tracker
keep the classes that name their roles, since a node carries one class. A
closed node whose close time the graph does not carry is an error: a chart that
says "closed" without a time is a chart that guessed.

## Note lines

Every note is a `%%` line at column zero, so it states rather than draws:

1. always, first: `%% forest <repo>#<number> rendered by maitred`, naming the
   root — which is what states the forest's membership now its own edges are
   drawn nowhere (§forgejo/renderer/edge-classes),
2. one per tracker sharing a blocking edge with at least one row other than the
   root, in tracker order: `%% tracker <repo>#<number> fans to <K> issues (fan
   stated, not drawn)`, where `<K>` counts the distinct rows on those undrawn
   edges, whatever side of the edge each of them is on,
3. one when the source was collapsed (§forgejo/renderer/collapsing).

## Collapsing

The renderer renders the whole forest and, only when that source would exceed
the configured ceiling of characters, renders the forest again collapsed to one
node per repository. A collapsed node's identifier is `i_<name>`, its label is
`<repo> (N)` — the bare name and the count of forest issues in that repository
— and it carries no anchor, because no single issue owns it. The root's
repository is declared first and the rest follow by name. Its shape and
class follow the roles it holds: the root's shape wins over a tracker's, a
tracker's over a member's. An edge between two issues in one repository is not
drawn, edges between two repositories are drawn once apiece, and the collapse
is named in a note line. A collapsed node carries the
`✅` mark and the `closed` class when every issue it stands for is closed, and
nothing of closedness otherwise: which of the issues it stands for is closed is
the graph's, not the drawing's. No now-blocking border is drawn there either:
the wait on a person is one issue's state, and a collapsed node stands for a
repository, so its class follows the roles and closedness of the issues it
stands for and no member's now-blocking state reaches it. No label chip is
drawn there either: a chip states the labels one issue carries
(§forgejo/renderer/label-chips).

Raising the ceiling is a config decision; inventing a second, shorter drawing
for large forests is not — one graph has one drawing at a given ceiling.

Collapsing is the remedy, not a second and unbounded drawing: where even one
node per repository exceeds the ceiling, that is an error, so a caller that
reads the ceiling as the limit on what it may write is never handed source past
it.

And because a collapsed node stands for a whole repository, two repositories
whose names fold to one identifier make the collapsed view an error too —
declared under one identifier they would draw as one node, stating that one
repository blocks itself (§forgejo/renderer/identifiers-and-shapes). Two
spellings of one repository are no such pair — and one repository means one
`owner/repo`, the case aside, the owner being the half the drawing leaves out:
`example/Tasks` and `example/tasks` share the node the fold already gives their
issues, while `alice/maitred` and `bob/Maitred` are two repositories the
collapsed view refuses rather than merges.

## Determinism

The renderer's output depends on the graph, the ceiling and the timezone, and
on nothing else: rendering the same graph twice yields byte-identical source,
and a diff between two renderings means the graph, the ceiling or a close time
moved. A caller deciding whether a chart needs rewriting therefore compares
rendered sources, not graph hashes — the digest of
§forgejo/decisions/actionable-state-digest answers the separate question of
whether the graph moved at all.

Each of these is an error, named, and none of them yields partial source: a
graph with no root, a node that names no issue, a repository name carrying
whitespace or any other character that is not printable, two issues folding to
one identifier, an edge naming an issue the graph holds no node for, a
work-order cycle, a closed node with no close time, a URL that cannot be quoted
or whose scheme is neither http nor https, a stroke hex that is not a six-digit
`#rrggbb`, a ceiling of zero or less which
no graph can fit, a graph whose collapsed form still exceeds that ceiling, or
two repositories that are not two spellings of one `owner/repo` yet fold to an
identifier the collapsed view would have to share.
