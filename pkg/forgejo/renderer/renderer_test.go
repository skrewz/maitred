package renderer

import (
	"flag"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"
)

// Goldens are the drawing each rule set produces. Regenerating one is a
// deliberate act (§forgejo/renderer/the-contract): a golden that moves without
// a specification change is a regression, not a fact about the graph.
var update = flag.Bool("update", false, "rewrite the golden files from the rendered source")

func aedt() *time.Location { return time.FixedZone("AEDT", 11*3600) }

func strokes() Strokes {
	return Strokes{
		Root:          "#5319e7",
		Tracker:       "#1d76db",
		Member:        "#6b7a8c",
		HumanBlocking: "#f0883e",
		Closed:        "#3fb950",
	}
}

func ref(repo string, number int) Ref { return Ref{Repository: repo, Number: number} }

func url(repo string, number int) string {
	return "https://example.com/" + repo + "/issues/" + strconv.Itoa(number)
}

// simpleForest is the forest a tracker's current-state block draws: a root
// whose membership edges reach a tracker and three members, a work order that
// chains the members, and the members' blocking edges into the tracker — the
// fan the source states rather than draws (§forgejo/renderer/note-lines).
// The issues are fictional: a golden demonstrates rules, never live tracker
// state a renaming could invite anyone to "refresh".
func simpleForest() Graph {
	root := Node{Ref: ref("example/outcomes", 63), Summary: "ideation", HTMLURL: url("outcomes", 63)}
	tracker := Node{Ref: ref("example/outcomes", 66), Role: RoleTracker, Summary: "tracker", HTMLURL: url("outcomes", 66)}
	render := Node{Ref: ref("example/tasks", 182), Summary: "deterministic forest renderer", HTMLURL: url("tasks", 182)}
	write := Node{Ref: ref("example/tasks", 183), Summary: "engine writes tracker block", HTMLURL: url("tasks", 183)}
	retire := Node{Ref: ref("example/tasks", 184), Role: RoleHumanTask, Summary: "retire prompt chart authoring", HTMLURL: url("tasks", 184)}
	return Graph{
		Root:    root,
		Members: []Node{tracker, retire, render, write},
		Edges: []Edge{
			{From: root.Ref, To: tracker.Ref},
			{From: root.Ref, To: render.Ref},
			{From: root.Ref, To: write.Ref},
			{From: root.Ref, To: retire.Ref},
			{From: render.Ref, To: write.Ref},
			{From: write.Ref, To: retire.Ref},
			{From: render.Ref, To: tracker.Ref},
			{From: write.Ref, To: tracker.Ref},
			{From: retire.Ref, To: tracker.Ref},
		},
		Strokes: strokes(),
	}
}

func wideCeiling() Config { return Config{MaxSourceCharacters: 100000, Location: aedt()} }

func TestRenderGoldens(t *testing.T) {
	t.Parallel()

	closed := simpleForest()
	for i := range closed.Members {
		if closed.Members[i].Number == 183 {
			closed.Members[i].Closed = true
			closed.Members[i].ClosedAt = time.Date(2026, 11, 14, 12, 11, 0, 0, time.UTC)
		}
	}

	syncSet := Graph{
		Root: Node{Ref: ref("example/outcomes", 1), Summary: "ideation", HTMLURL: url("outcomes", 1)},
		Members: []Node{
			{Ref: ref("example/tasks", 200), Role: RoleSync, Summary: "land together", HTMLURL: url("tasks", 200)},
			{Ref: ref("example/tasks", 201), Summary: "first of the set", HTMLURL: url("tasks", 201)},
			{Ref: ref("example/tasks", 202), Summary: "second of the set", HTMLURL: url("tasks", 202)},
		},
		Edges: []Edge{
			{From: ref("example/outcomes", 1), To: ref("example/tasks", 200)},
			{From: ref("example/outcomes", 1), To: ref("example/tasks", 201)},
			{From: ref("example/outcomes", 1), To: ref("example/tasks", 202)},
			{From: ref("example/tasks", 201), To: ref("example/tasks", 200)},
			{From: ref("example/tasks", 202), To: ref("example/tasks", 200)},
		},
		Strokes: strokes(),
	}

	collapsed := Graph{
		Root: Node{Ref: ref("example/forest", 1), Summary: "ideation", HTMLURL: "https://example.com/forest/issues/1"},
		Members: []Node{
			{Ref: ref("example/outcomes", 30), Role: RoleTracker, Summary: "outcomes tracker", HTMLURL: "https://example.com/outcomes/issues/30"},
			{Ref: ref("example/outcomes", 21), Summary: "later outcomes work", HTMLURL: "https://example.com/outcomes/issues/21"},
			{Ref: ref("example/tasks", 12), Role: RoleHumanTask, Summary: "third tasks work", HTMLURL: "https://example.com/tasks/issues/12"},
			{Ref: ref("example/outcomes", 20), Summary: "first outcomes work", HTMLURL: "https://example.com/outcomes/issues/20"},
			{Ref: ref("example/tasks", 10), Summary: "first tasks work", HTMLURL: "https://example.com/tasks/issues/10"},
			{
				Ref:      ref("example/tasks", 11),
				Summary:  "second tasks work",
				HTMLURL:  "https://example.com/tasks/issues/11",
				Closed:   true,
				ClosedAt: time.Date(2026, 11, 14, 9, 30, 0, 0, time.UTC),
			},
		},
		Edges: []Edge{
			{From: ref("example/forest", 1), To: ref("example/outcomes", 30)},
			{From: ref("example/forest", 1), To: ref("example/tasks", 10)},
			{From: ref("example/forest", 1), To: ref("example/tasks", 11)},
			{From: ref("example/forest", 1), To: ref("example/tasks", 12)},
			{From: ref("example/forest", 1), To: ref("example/outcomes", 20)},
			{From: ref("example/forest", 1), To: ref("example/outcomes", 21)},
			{From: ref("example/tasks", 12), To: ref("example/outcomes", 20)},
			{From: ref("example/tasks", 11), To: ref("example/tasks", 12)},
		},
		Strokes: strokes(),
	}

	fanOut := simpleForest()
	fanOut.Members = append(fanOut.Members, Node{
		Ref:     ref("example/outcomes", 90),
		Role:    RoleTracker,
		Summary: "second tracker",
		HTMLURL: url("outcomes", 90),
	})
	fanOut.Edges = append(fanOut.Edges,
		Edge{From: ref("example/outcomes", 63), To: ref("example/outcomes", 90)},
		Edge{From: ref("example/tasks", 182), To: ref("example/outcomes", 90)},
	)

	for _, tt := range []struct {
		name  string
		graph Graph
		cfg   Config
	}{
		{"simple", simpleForest(), wideCeiling()},
		{"closed-member", closed, wideCeiling()},
		{"sync-set", syncSet, wideCeiling()},
		{"collapsed", collapsed, Config{MaxSourceCharacters: 600, Location: aedt()}},
		{"tracker-fan", fanOut, wideCeiling()},
	} {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			got, err := Render(tt.graph, tt.cfg)
			if err != nil {
				t.Fatalf("Render: %v", err)
			}
			path := filepath.Join("testdata", tt.name+".golden")
			if *update {
				if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
					t.Fatalf("creating testdata: %v", err)
				}
				if err := os.WriteFile(path, []byte(got), 0o600); err != nil {
					t.Fatalf("writing golden: %v", err)
				}
			}
			want, err := os.ReadFile(path)
			if err != nil {
				t.Fatalf("reading golden: %v", err)
			}
			if got != string(want) {
				t.Errorf("rendered source does not match %s:\n--- got ---\n%s\n--- want ---\n%s", path, got, want)
			}
		})
	}
}

// TestRenderIsDeterministic renders one graph twice, and again with its rows
// and edges gathered in another order: the source is the graph's, never the
// caller's (§forgejo/renderer/determinism).
func TestRenderIsDeterministic(t *testing.T) {
	t.Parallel()
	cfg := wideCeiling()

	first, err := Render(simpleForest(), cfg)
	if err != nil {
		t.Fatalf("Render: %v", err)
	}
	second, err := Render(simpleForest(), cfg)
	if err != nil {
		t.Fatalf("Render again: %v", err)
	}
	if first != second {
		t.Errorf("two renderings of one graph differ:\n%s\n---\n%s", first, second)
	}

	gathered := simpleForest()
	gathered.Members = append([]Node{gathered.Members[3]}, gathered.Members[:3]...)
	for i, j := 0, len(gathered.Edges)-1; i < j; i, j = i+1, j-1 {
		gathered.Edges[i], gathered.Edges[j] = gathered.Edges[j], gathered.Edges[i]
	}
	shuffled, err := Render(gathered, cfg)
	if err != nil {
		t.Fatalf("Render shuffled: %v", err)
	}
	if shuffled != first {
		t.Errorf("the order the rows were gathered in moved the source:\n%s\n---\n%s", first, shuffled)
	}

	// Two work-order edges out of one issue are the joint the tie-break holds:
	// they come out of a map, so their order is the sorting's, not the graph's.
	// Rendering one such graph with its edges gathered each way round must give
	// one source, run after run (§forgejo/renderer/determinism).
	forked := simpleForest()
	forked.Members = append(forked.Members, Node{
		Ref:     ref("example/tasks", 185),
		Summary: "fifth tasks work",
		HTMLURL: url("tasks", 185),
	})
	forked.Edges = append(forked.Edges,
		Edge{From: ref("example/outcomes", 63), To: ref("example/tasks", 185)},
		Edge{From: ref("example/tasks", 182), To: ref("example/tasks", 185)},
	)
	forkedSource := ""
	for i := range 10 {
		graph := forked
		if i%2 == 1 {
			for a, b := 0, len(graph.Edges)-1; a < b; a, b = a+1, b-1 {
				graph.Edges[a], graph.Edges[b] = graph.Edges[b], graph.Edges[a]
			}
		}
		got, err := Render(graph, cfg)
		if err != nil {
			t.Fatalf("Render with two edges from one source: %v", err)
		}
		if !strings.Contains(got, "i_tasks_182 ==> i_tasks_183") || !strings.Contains(got, "i_tasks_182 ==> i_tasks_185") {
			t.Fatalf("both work-order edges out of tasks#182 were not drawn:\n%s", got)
		}
		if forkedSource != "" && got != forkedSource {
			t.Fatalf("two work-order edges from one source came out in another order:\n%s\n---\n%s", forkedSource, got)
		}
		forkedSource = got
	}
}

// TestNodeID folds the repository's non-alphanumerics to underscores and keeps
// the number, never the title (§forgejo/renderer/identifiers-and-shapes).
func TestNodeID(t *testing.T) {
	t.Parallel()
	for _, tt := range []struct {
		repo string
		want string
	}{
		{"example/out-comes", "i_out_comes_182"},
		{"example/nothing", "i_nothing_182"},
		{"Ex-Am/No.Things", "i_no_things_182"},
		{"nothing", "i_nothing_182"},
	} {
		graph := Graph{
			Root:    Node{Ref: ref(tt.repo, 182), HTMLURL: "https://example.com/x/issues/182"},
			Strokes: strokes(),
		}
		got, err := Render(graph, wideCeiling())
		if err != nil {
			t.Fatalf("Render(%q): %v", tt.repo, err)
		}
		if !strings.Contains(got, tt.want+`{{"`) {
			t.Errorf("repository %q: want node id %q, got:\n%s", tt.repo, tt.want, got)
		}
	}
}

// TestShapeCarriesRole checks each role's shape, and the 🧑 prefix that
// carries a human task's role where the class list leaves it out — the
// member class here because an open blocker still stands before the person
// (§forgejo/renderer/classes-and-strokes).
func TestShapeCarriesRole(t *testing.T) {
	t.Parallel()
	graph := Graph{
		Root: Node{Ref: ref("example/forest", 1), HTMLURL: "https://example.com/forest/issues/1"},
		Members: []Node{
			{Ref: ref("example/forest", 2), Role: RoleTracker, HTMLURL: "https://example.com/forest/issues/2"},
			{Ref: ref("example/forest", 3), Role: RoleSync, HTMLURL: "https://example.com/forest/issues/3"},
			{Ref: ref("example/forest", 4), Role: RoleHumanTask, HTMLURL: "https://example.com/forest/issues/4"},
			{Ref: ref("example/forest", 5), HTMLURL: "https://example.com/forest/issues/5"},
		},
		Edges: []Edge{
			{From: ref("example/forest", 5), To: ref("example/forest", 4)},
		},
		Strokes: strokes(),
	}
	got, err := Render(graph, wideCeiling())
	if err != nil {
		t.Fatalf("Render: %v", err)
	}
	for _, want := range []string{
		`i_forest_1{{"`,
		`i_forest_2(["`,
		`i_forest_3["`,
		`i_forest_4["🧑 <a `,
		`i_forest_5["<a `,
		"  class i_forest_3,i_forest_4,i_forest_5 member\n",
	} {
		if !strings.Contains(got, want) {
			t.Errorf("want %q in the source, got:\n%s", want, got)
		}
	}
}

// TestNowBlockingHumanTaskTakesTheBorder: an open human task whose
// work-order blockers are all closed is the wait the forest now has, and
// the human_blocking border says it — an open blocker holds the mark back,
// the root's membership edge and a tracker's fan state no work order, and a
// closed human task keeps the closed class (§forgejo/renderer/classes-and-strokes,
// §forgejo/observability/the-warnings-a-forest-carries).
func TestNowBlockingHumanTaskTakesTheBorder(t *testing.T) {
	t.Parallel()
	root := Node{Ref: ref("example/forest", 1), Summary: "ideation", HTMLURL: url("forest", 1)}
	tracker := Node{Ref: ref("example/forest", 2), Role: RoleTracker, Summary: "tracker", HTMLURL: url("forest", 2)}
	human := Node{Ref: ref("example/forest", 4), Role: RoleHumanTask, Summary: "revoke the keys", HTMLURL: url("forest", 4)}
	open := Node{Ref: ref("example/forest", 5), Summary: "still running", HTMLURL: url("forest", 5)}
	done := Node{
		Ref:      ref("example/forest", 6),
		Summary:  "wrapped up",
		HTMLURL:  url("forest", 6),
		Closed:   true,
		ClosedAt: time.Date(2026, 11, 14, 1, 11, 0, 0, time.UTC),
	}
	closedHuman := human
	closedHuman.Closed = true
	closedHuman.ClosedAt = time.Date(2026, 11, 14, 2, 45, 0, 0, time.UTC)

	forest := func(members []Node, work ...Edge) Graph {
		edges := make([]Edge, 0, len(members)+len(work))
		for _, m := range members {
			edges = append(edges, Edge{From: root.Ref, To: m.Ref})
		}
		return Graph{Root: root, Members: members, Edges: append(edges, work...), Strokes: strokes()}
	}

	for _, tt := range []struct {
		name      string
		graph     Graph
		target    string
		wantClass bool
	}{
		{
			name:      "every work-order blocker closed",
			graph:     forest([]Node{human, done}, Edge{From: done.Ref, To: human.Ref}),
			target:    "i_forest_4",
			wantClass: true,
		},
		{
			name:      "a blocker still open",
			graph:     forest([]Node{human, open}, Edge{From: open.Ref, To: human.Ref}),
			target:    "i_forest_4",
			wantClass: false,
		},
		{
			name:      "one blocker closed, one open",
			graph:     forest([]Node{human, open, done}, Edge{From: done.Ref, To: human.Ref}, Edge{From: open.Ref, To: human.Ref}),
			target:    "i_forest_4",
			wantClass: false,
		},
		{
			name: "a blocker the reduction drops still holds the mark back",
			graph: forest([]Node{human, open, done},
				Edge{From: done.Ref, To: human.Ref},
				Edge{From: open.Ref, To: done.Ref},
				Edge{From: open.Ref, To: human.Ref}),
			target:    "i_forest_4",
			wantClass: false,
		},
		{
			name:      "no work-order blocker at all",
			graph:     forest([]Node{human}),
			target:    "i_forest_4",
			wantClass: true,
		},
		{
			name:      "a tracker's fan is no work order",
			graph:     forest([]Node{human, tracker}, Edge{From: tracker.Ref, To: human.Ref}),
			target:    "i_forest_4",
			wantClass: true,
		},
		{
			name:      "closed whatever the border would have said",
			graph:     forest([]Node{closedHuman}),
			target:    "i_forest_4",
			wantClass: false,
		},
		{
			name:      "a work item all around is no human task",
			graph:     forest([]Node{open, done}, Edge{From: done.Ref, To: open.Ref}),
			target:    "i_forest_5",
			wantClass: false,
		},
	} {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			got, err := Render(tt.graph, wideCeiling())
			if err != nil {
				t.Fatalf("Render: %v", err)
			}
			if !strings.Contains(got, "  classDef human_blocking stroke:#f0883e\n") {
				t.Errorf("the border class was never declared:\n%s", got)
			}
			statement := "class " + tt.target + " human_blocking\n"
			if tt.wantClass && !strings.Contains(got, statement) {
				t.Errorf("the now-blocking border did not reach %s:\n%s", tt.target, got)
			}
			if !tt.wantClass && strings.Contains(got, statement) {
				t.Errorf("the border was drawn on %s where the graph states no wait on a person:\n%s", tt.target, got)
			}
		})
	}
}

// TestSummaryIsDrawnWhole keeps every word a caller hands over — a whole title,
// never its first five — inside the label the contract states, collapsed to
// single spaces and still wrapped so no line runs past the budget
// (§forgejo/renderer/labels, maitred#323).
func TestSummaryIsDrawnWhole(t *testing.T) {
	t.Parallel()
	graph := Graph{
		Root: Node{
			Ref:     ref("example/forest", 1),
			Summary: "  one   two three four five   six   seven ",
			HTMLURL: "https://example.com/forest/issues/1",
		},
		Strokes: strokes(),
	}
	got, err := Render(graph, wideCeiling())
	if err != nil {
		t.Fatalf("Render: %v", err)
	}
	want := ">forest#1 ·<br/>one two three four five six<br/>seven</a>"
	if !strings.Contains(got, want) {
		t.Errorf("want %q, got:\n%s", want, got)
	}
}

// TestLabelWrapsPastThirtyCharacters: the break falls after the middle dot
// first, and the summary then wraps at spaces so no line runs past 30.
func TestLabelWrapsPastThirtyCharacters(t *testing.T) {
	t.Parallel()
	graph := Graph{
		Root: Node{
			Ref:     ref("example/forest", 1),
			Summary: "alpha beta gamma delta epsilon-omega",
			HTMLURL: "https://example.com/forest/issues/1",
		},
		Members: []Node{
			{Ref: ref("example/forest", 2), Summary: "short one", HTMLURL: "https://example.com/forest/issues/2"},
		},
		Strokes: strokes(),
	}
	got, err := Render(graph, wideCeiling())
	if err != nil {
		t.Fatalf("Render: %v", err)
	}
	for _, want := range []string{
		`forest#1 ·<br/>alpha beta gamma delta<br/>epsilon-omega`,
		`forest#2 · short one`,
	} {
		if !strings.Contains(got, want) {
			t.Errorf("want %q in the source, got:\n%s", want, got)
		}
	}
}

// TestLabelChipsAreDrawnBesideTheTitle: chips trail the anchor in the order
// the graph carries them, each a span whose text colour is the contrast its
// background needs, and a node the graph states is not yet ripe for
// implementation is led by ⛔ as its prefixes lead it
// (§forgejo/renderer/label-chips).
func TestLabelChipsAreDrawnBesideTheTitle(t *testing.T) {
	t.Parallel()
	graph := Graph{
		Root: Node{Ref: ref("example/forest", 1), Summary: "ideation", HTMLURL: url("forest", 1)},
		Members: []Node{{
			Ref:     ref("example/forest", 2),
			Summary: "chippered work",
			HTMLURL: url("forest", 2),
			NotRipe: true,
			Chips: []Chip{
				{Text: "agentic-auto-merge", Background: "#0e8a16"},
				{Text: "vip", Background: "#e3f226"},
			},
		}},
		Strokes: strokes(),
	}
	got, err := Render(graph, wideCeiling())
	if err != nil {
		t.Fatalf("Render: %v", err)
	}
	for _, want := range []string{
		"⛔ <a href='" + url("forest", 2) + "' target='_blank' style='color:inherit'>forest#2 · chippered work</a> " +
			"<span style='background:#0e8a16;color:#ffffff'>agentic-auto-merge</span> " +
			"<span style='background:#e3f226;color:#000000'>vip</span>\"]",
	} {
		if !strings.Contains(got, want) {
			t.Errorf("want %q in the source, got:\n%s", want, got)
		}
	}
	if strings.Contains(got, url("forest", 1)+"' target='_blank' style='color:inherit'>forest#1 · ideation</a> <") {
		t.Errorf("a node the graph carries no chips for drew one anyway:\n%s", got)
	}
}

// TestChipTextIsEscapedLikeTheSummary: chip text is the graph's free text, so
// it becomes entity references where it would be markup and its line breaks
// fold to spaces (§forgejo/renderer/label-chips).
func TestChipTextIsEscapedLikeTheSummary(t *testing.T) {
	t.Parallel()
	graph := Graph{
		Root: Node{
			Ref:     ref("example/forest", 1),
			HTMLURL: url("forest", 1),
			Chips: []Chip{
				{Text: "<script>alert(1)</script>", Background: "#222222"},
				{Text: "a\nb", Background: "#222222"},
			},
		},
		Strokes: strokes(),
	}
	got, err := Render(graph, wideCeiling())
	if err != nil {
		t.Fatalf("Render: %v", err)
	}
	if !strings.Contains(got, "&lt;script&gt;alert(1)&lt;/script&gt;") {
		t.Errorf("chip text reached the source unescaped:\n%s", got)
	}
	if strings.Contains(got, "<script>") {
		t.Errorf("a chip drew live markup:\n%s", got)
	}
	if !strings.Contains(got, ">a b</span>") {
		t.Errorf("a chip's line break was not folded away:\n%s", got)
	}
}

// TestChipsAreDrawnInTheOrderTheGraphCarriesThem: the source states the chips
// in the order the graph carries them, never an order the renderer made up —
// the order the gatherer walks a row's labels is pinned on its side
// (§forgejo/renderer/determinism).
func TestChipsAreDrawnInTheOrderTheGraphCarriesThem(t *testing.T) {
	t.Parallel()
	graph := Graph{
		Root: Node{
			Ref:     ref("example/forest", 1),
			HTMLURL: url("forest", 1),
			Chips:   []Chip{{Text: "one", Background: "#000000"}, {Text: "two", Background: "#ffffff"}},
		},
		Strokes: strokes(),
	}
	got, err := Render(graph, wideCeiling())
	if err != nil {
		t.Fatalf("Render: %v", err)
	}
	if !strings.Contains(got, "</a> <span style='background:#000000;color:#ffffff'>one</span> <span style='background:#ffffff;color:#000000'>two</span>") {
		t.Errorf("chips were not drawn in the order the graph carried them:\n%s", got)
	}
}

// TestChipInkStandsAtTheContrastBoundary: the spec names 128 as the YIQ
// luminance a background becomes light at, and #808080 is one shade either
// side of that word in each channel (§forgejo/renderer/label-chips).
func TestChipInkStandsAtTheContrastBoundary(t *testing.T) {
	t.Parallel()
	graph := Graph{
		Root: Node{
			Ref:     ref("example/forest", 1),
			HTMLURL: url("forest", 1),
			Chips:   []Chip{{Text: "light", Background: "#808080"}, {Text: "dark", Background: "#7f7f7f"}},
		},
		Strokes: strokes(),
	}
	got, err := Render(graph, wideCeiling())
	if err != nil {
		t.Fatalf("Render: %v", err)
	}
	for _, want := range []string{
		"<span style='background:#808080;color:#000000'>light</span>",
		"<span style='background:#7f7f7f;color:#ffffff'>dark</span>",
	} {
		if !strings.Contains(got, want) {
			t.Errorf("want %q in the source, got:\n%s", want, got)
		}
	}
}

// TestChipTextThatSanitisesToNothingDrawsNoSpan: the drawing skips a chip
// whose text leaves nothing behind, so no padded empty span trails the
// anchor (§forgejo/renderer/label-chips).
func TestChipTextThatSanitisesToNothingDrawsNoSpan(t *testing.T) {
	t.Parallel()
	graph := Graph{
		Root: Node{
			Ref:     ref("example/forest", 1),
			HTMLURL: url("forest", 1),
			Chips:   []Chip{{Text: "   ", Background: "#0e8a16"}, {Text: "kept", Background: "#edcccc"}},
		},
		Strokes: strokes(),
	}
	got, err := Render(graph, wideCeiling())
	if err != nil {
		t.Fatalf("Render: %v", err)
	}
	if strings.Contains(got, "></span>") {
		t.Errorf("an empty chip drew a span:\n%s", got)
	}
	if !strings.Contains(got, "</a> <span style='background:#edcccc;color:#000000'>kept</span>") {
		t.Errorf("the kept chip did not follow the anchor directly:\n%s", got)
	}
}

// TestCollapsedDrawsNoChips: a chip states one issue's labels and a collapsed
// node stands for a repository, so the collapsed view carries no chip and no
// not-ripe mark (§forgejo/renderer/label-chips, §forgejo/renderer/collapsing).
func TestCollapsedDrawsNoChips(t *testing.T) {
	t.Parallel()
	graph := Graph{
		Root: Node{Ref: ref("example/forest", 1), Summary: "ideation", HTMLURL: url("forest", 1)},
		Members: []Node{
			{
				Ref:     ref("example/tasks", 10),
				Summary: "first tasks work",
				HTMLURL: url("tasks", 10),
				NotRipe: true,
				Chips:   []Chip{{Text: "agentic-auto-merge", Background: "#0e8a16"}},
			},
			{
				Ref:     ref("example/tasks", 11),
				Summary: "second tasks work",
				HTMLURL: url("tasks", 11),
				Chips:   []Chip{{Text: "vip", Background: "#edcccc"}},
			},
		},
		Edges:   []Edge{{From: ref("example/forest", 1), To: ref("example/tasks", 10)}},
		Strokes: strokes(),
	}
	got, err := Render(graph, Config{MaxSourceCharacters: 500, Location: aedt()})
	if err != nil {
		t.Fatalf("Render: %v", err)
	}
	if !strings.Contains(got, "collapsed to one node per repository") {
		t.Fatalf("the source was not collapsed, so the test proves nothing:\n%s", got)
	}
	if strings.Contains(got, "<span") || strings.Contains(got, "⛔") {
		t.Errorf("the collapsed view drew a chip or the not-ripe mark:\n%s", got)
	}
}

// TestSyncCarriesItsMembers lists the numbers of the issues that block the
// grouping issue, ascending, whatever order the graph named them in — and
// including a blocker the transitive reduction drops from the drawing: the
// label states the graph's blocker list, the reduction is an edge economy
// (§forgejo/renderer/labels, §forgejo/renderer/edge-classes).
func TestSyncCarriesItsMembers(t *testing.T) {
	t.Parallel()
	graph := Graph{
		Root: Node{Ref: ref("example/forest", 1), Summary: "ideation", HTMLURL: "https://example.com/forest/issues/1"},
		Members: []Node{
			{Ref: ref("example/forest", 9), Role: RoleSync, Summary: "land together", HTMLURL: "https://example.com/forest/issues/9"},
			{Ref: ref("example/forest", 3), Summary: "second", HTMLURL: "https://example.com/forest/issues/3"},
			{Ref: ref("example/forest", 7), Summary: "third", HTMLURL: "https://example.com/forest/issues/7"},
		},
		Edges: []Edge{
			{From: ref("example/forest", 7), To: ref("example/forest", 9)},
			{From: ref("example/forest", 3), To: ref("example/forest", 9)},
		},
		Strokes: strokes(),
	}
	got, err := Render(graph, wideCeiling())
	if err != nil {
		t.Fatalf("Render: %v", err)
	}
	want := "forest#9 ·<br/>land together (#3 #7)"
	if !strings.Contains(got, want) {
		t.Errorf("want %q in the source, got:\n%s", want, got)
	}

	// #3 blocks #9 directly and also reaches it through #7, so the drawing
	// drops the direct edge — but #9's label must still carry #3.
	transitive := Graph{
		Root: Node{Ref: ref("example/forest", 1), Summary: "ideation", HTMLURL: "https://example.com/forest/issues/1"},
		Members: []Node{
			{Ref: ref("example/forest", 9), Role: RoleSync, Summary: "land together", HTMLURL: "https://example.com/forest/issues/9"},
			{Ref: ref("example/forest", 3), Summary: "second", HTMLURL: "https://example.com/forest/issues/3"},
			{Ref: ref("example/forest", 7), Summary: "third", HTMLURL: "https://example.com/forest/issues/7"},
		},
		Edges: []Edge{
			{From: ref("example/forest", 7), To: ref("example/forest", 9)},
			{From: ref("example/forest", 3), To: ref("example/forest", 9)},
			{From: ref("example/forest", 3), To: ref("example/forest", 7)},
		},
		Strokes: strokes(),
	}
	got, err = Render(transitive, wideCeiling())
	if err != nil {
		t.Fatalf("Render transitive: %v", err)
	}
	if !strings.Contains(got, "forest#9 ·<br/>land together (#3 #7)") {
		t.Errorf("a blocker the reduction dropped vanished from the sync label, want it in:\n%s", got)
	}
	if strings.Contains(got, "i_forest_3 ==> i_forest_9") {
		t.Errorf("the transitive edge into the sync issue was drawn:\n%s", got)
	}

	// The carve-out §forgejo/renderer/labels states. Whether a tracker can block
	// a sync issue in a real forest is the forest owner's to answer; if it can,
	// this is the assertion that changes.
	tracked := Graph{
		Root: Node{Ref: ref("example/forest", 1), Summary: "ideation", HTMLURL: "https://example.com/forest/issues/1"},
		Members: []Node{
			{Ref: ref("example/forest", 2), Role: RoleTracker, Summary: "tracker", HTMLURL: "https://example.com/forest/issues/2"},
			{Ref: ref("example/forest", 9), Role: RoleSync, Summary: "land together", HTMLURL: "https://example.com/forest/issues/9"},
		},
		Edges: []Edge{
			{From: ref("example/forest", 1), To: ref("example/forest", 2)},
			{From: ref("example/forest", 1), To: ref("example/forest", 9)},
			{From: ref("example/forest", 2), To: ref("example/forest", 9)},
		},
		Strokes: strokes(),
	}
	got, err = Render(tracked, wideCeiling())
	if err != nil {
		t.Fatalf("Render with a tracker blocking a sync issue: %v", err)
	}
	if strings.Contains(got, "land together (") {
		t.Errorf("a tracker's blocking edge reached the sync label, which the carve-out says it must not:\n%s", got)
	}
}

// TestSetNodeInboundsAreDotted: a sync issue the work order blocks with more
// than one edge is a set, and its drawn inbound edges are dotted; one blocking
// edge makes it a relay, not a set, and its edge stays solid. Only a set's
// inbounds dot: an edge a set sends out stays solid. Set-ness follows the work
// order before the reduction drops an edge, so the set's lone drawn inbound
// edge is dotted too — the same sentence its label says by naming both members (§forgejo/renderer/edge-classes).
func TestSetNodeInboundsAreDotted(t *testing.T) {
	t.Parallel()

	set := Graph{
		Root: Node{Ref: ref("example/forest", 1), Summary: "ideation", HTMLURL: "https://example.com/forest/issues/1"},
		Members: []Node{
			{Ref: ref("example/forest", 9), Role: RoleSync, Summary: "land together", HTMLURL: "https://example.com/forest/issues/9"},
			{Ref: ref("example/forest", 3), Summary: "second", HTMLURL: "https://example.com/forest/issues/3"},
			{Ref: ref("example/forest", 7), Summary: "third", HTMLURL: "https://example.com/forest/issues/7"},
			{Ref: ref("example/forest", 5), Summary: "waits on the set", HTMLURL: "https://example.com/forest/issues/5"},
		},
		Edges: []Edge{
			{From: ref("example/forest", 7), To: ref("example/forest", 9)},
			{From: ref("example/forest", 3), To: ref("example/forest", 9)},
			{From: ref("example/forest", 9), To: ref("example/forest", 5)},
		},
		Strokes: strokes(),
	}
	got, err := Render(set, wideCeiling())
	if err != nil {
		t.Fatalf("Render: %v", err)
	}
	for _, want := range []string{"i_forest_3 -.-> i_forest_9", "i_forest_7 -.-> i_forest_9"} {
		if !strings.Contains(got, want) {
			t.Errorf("want %q in the source, got:\n%s", want, got)
		}
	}
	if strings.Contains(got, " ==> i_forest_9") {
		t.Errorf("a solid edge reached the set node:\n%s", got)
	}
	// The set blocks a further work item, and a gathering sends that edge out:
	// the rule dots a set's inbounds, never what the set blocks.
	if !strings.Contains(got, "i_forest_9 ==> i_forest_5") {
		t.Errorf("the edge a set sends out was not solid:\n%s", got)
	}
	if strings.Contains(got, "i_forest_9 -.-") {
		t.Errorf("an edge leaving the set was dotted:\n%s", got)
	}

	// One member blocks the grouping issue: a relay, not a set, drawn solid.
	relay := set
	relay.Members = set.Members[:2]
	relay.Edges = []Edge{{From: ref("example/forest", 3), To: ref("example/forest", 9)}}
	got, err = Render(relay, wideCeiling())
	if err != nil {
		t.Fatalf("Render relay: %v", err)
	}
	if !strings.Contains(got, "i_forest_3 ==> i_forest_9") {
		t.Errorf("the single edge into a lone-member sync issue was not solid:\n%s", got)
	}
	if strings.Contains(got, "-.-") {
		t.Errorf("a relay's edge was dotted:\n%s", got)
	}

	// Both members block #9 but the reduction drops one edge: what remains
	// drawn is still a set's inbound and stays dotted.
	reduced := set
	reduced.Edges = append(set.Edges, Edge{From: ref("example/forest", 3), To: ref("example/forest", 7)})
	got, err = Render(reduced, wideCeiling())
	if err != nil {
		t.Fatalf("Render reduced: %v", err)
	}
	if !strings.Contains(got, "i_forest_7 -.-> i_forest_9") {
		t.Errorf("the set's lone drawn inbound edge was not dotted:\n%s", got)
	}
	if strings.Contains(got, " ==> i_forest_9") {
		t.Errorf("a solid edge reached the set node after the reduction:\n%s", got)
	}
}

// TestSelfEdgeStatesNothing: an issue blocking itself is drawn nowhere, and the
// reduction never reads that edge as a cycle (§forgejo/renderer/edge-classes).
func TestSelfEdgeStatesNothing(t *testing.T) {
	t.Parallel()
	graph := Graph{
		Root: Node{Ref: ref("example/forest", 1), Summary: "ideation", HTMLURL: "https://example.com/forest/issues/1"},
		Members: []Node{
			{Ref: ref("example/forest", 2), Summary: "second", HTMLURL: "https://example.com/forest/issues/2"},
			{Ref: ref("example/forest", 3), Summary: "third", HTMLURL: "https://example.com/forest/issues/3"},
		},
		Edges: []Edge{
			{From: ref("example/forest", 1), To: ref("example/forest", 2)},
			{From: ref("example/forest", 1), To: ref("example/forest", 3)},
			{From: ref("example/forest", 2), To: ref("example/forest", 2)},
			{From: ref("example/forest", 2), To: ref("example/forest", 3)},
		},
		Strokes: strokes(),
	}
	got, err := Render(graph, wideCeiling())
	if err != nil {
		t.Fatalf("Render with a self edge: %v", err)
	}
	if strings.Contains(got, "i_forest_2 ==> i_forest_2") {
		t.Errorf("an issue's edge to itself was drawn:\n%s", got)
	}
	if !strings.Contains(got, "i_forest_2 ==> i_forest_3") {
		t.Errorf("the self edge displaced the edge that states something:\n%s", got)
	}
}

// TestNoTransitiveEdge drops the direct edge a path already states
// (§forgejo/renderer/edge-classes).
func TestNoTransitiveEdge(t *testing.T) {
	t.Parallel()
	a, b, c := ref("example/forest", 2), ref("example/forest", 3), ref("example/forest", 4)
	graph := Graph{
		Root: Node{Ref: ref("example/forest", 1), HTMLURL: "https://example.com/forest/issues/1"},
		Members: []Node{
			{Ref: a, HTMLURL: "https://example.com/forest/issues/2"},
			{Ref: b, HTMLURL: "https://example.com/forest/issues/3"},
			{Ref: c, HTMLURL: "https://example.com/forest/issues/4"},
		},
		Edges: []Edge{
			{From: ref("example/forest", 1), To: a},
			{From: ref("example/forest", 1), To: b},
			{From: ref("example/forest", 1), To: c},
			{From: a, To: b},
			{From: b, To: c},
			{From: a, To: c},
		},
		Strokes: strokes(),
	}
	got, err := Render(graph, wideCeiling())
	if err != nil {
		t.Fatalf("Render: %v", err)
	}
	if strings.Contains(got, "i_forest_2 ==> i_forest_4") {
		t.Errorf("the transitive edge was drawn:\n%s", got)
	}
	for _, want := range []string{"i_forest_2 ==> i_forest_3", "i_forest_3 ==> i_forest_4"} {
		if !strings.Contains(got, want) {
			t.Errorf("want %q in the source, got:\n%s", want, got)
		}
	}
}

// TestTrackerEdgesAreStatedNotDrawn: no edge at either end of a tracker
// reaches the source, and the fan they would have drawn is a note line
// (§forgejo/renderer/note-lines).
func TestTrackerEdgesAreStatedNotDrawn(t *testing.T) {
	t.Parallel()
	graph := Graph{
		Root: Node{Ref: ref("example/forest", 1), HTMLURL: "https://example.com/forest/issues/1"},
		Members: []Node{
			{Ref: ref("example/forest", 2), Role: RoleTracker, HTMLURL: "https://example.com/forest/issues/2"},
			{Ref: ref("example/forest", 3), HTMLURL: "https://example.com/forest/issues/3"},
		},
		Edges: []Edge{
			{From: ref("example/forest", 1), To: ref("example/forest", 2)},
			{From: ref("example/forest", 1), To: ref("example/forest", 3)},
			{From: ref("example/forest", 3), To: ref("example/forest", 2)},
			{From: ref("example/forest", 2), To: ref("example/forest", 3)},
		},
		Strokes: strokes(),
	}
	got, err := Render(graph, wideCeiling())
	if err != nil {
		t.Fatalf("Render: %v", err)
	}
	for _, drawn := range []string{"i_forest_2 -.-> ", "i_forest_2 ==> ", " ==> i_forest_2"} {
		if strings.Contains(got, drawn) {
			t.Errorf("an edge at the tracker (%q) was drawn:\n%s", drawn, got)
		}
	}
	for _, want := range []string{
		"%% forest forest#1 rendered by maitred",
		"%% tracker forest#2 fans to 1 issue (fan stated, not drawn)",
	} {
		if !strings.Contains(got, want) {
			t.Errorf("want %q in the source, got:\n%s", want, got)
		}
	}
}

// TestRootEdgesAreImpliedNotDrawn: a blocking edge out of the ideation root
// states which issues the forest holds, which the forest's own note line
// already states, so no source line draws it — in either view. A member's edge
// into the root is a work order, not a membership statement, and stays drawn
// (§forgejo/renderer/edge-classes, §forgejo/renderer/note-lines).
func TestRootEdgesAreImpliedNotDrawn(t *testing.T) {
	t.Parallel()

	root := ref("example/forest", 1)
	tracker := ref("example/forest", 2)
	first := ref("example/forest", 3)
	second := ref("example/tasks", 4)
	graph := Graph{
		Root: Node{Ref: root, Summary: "ideation", HTMLURL: url("forest", 1)},
		Members: []Node{
			{Ref: tracker, Role: RoleTracker, Summary: "tracker", HTMLURL: url("forest", 2)},
			{Ref: first, Summary: "first work", HTMLURL: url("forest", 3)},
			{Ref: second, Summary: "other work", HTMLURL: url("tasks", 4)},
		},
		Edges: []Edge{
			{From: root, To: tracker},
			{From: root, To: first},
			{From: root, To: second},
			{From: first, To: tracker},
			{From: first, To: second},
			{From: second, To: root},
			{From: tracker, To: root},
		},
		Strokes: strokes(),
	}

	got, err := Render(graph, wideCeiling())
	if err != nil {
		t.Fatalf("Render: %v", err)
	}
	if strings.Contains(got, "-.-") {
		t.Errorf("a dotted edge out of the root was drawn:\n%s", got)
	}
	for _, line := range strings.Split(got, "\n") {
		if trimmed := strings.TrimSpace(line); strings.HasPrefix(trimmed, "i_forest_1 ") {
			t.Errorf("an edge out of the root was drawn: %q", line)
		}
	}
	for _, want := range []string{
		"%% forest forest#1 rendered by maitred",
		// the drop draws nothing and un-counts nothing: the tracker's edge
		// into the root still counts the root as a row, as it did before
		"%% tracker forest#2 fans to 2 issues (fan stated, not drawn)",
		"i_forest_3 ==> i_tasks_4",
		// a member's edge into the root is a work order and stays drawn
		"i_tasks_4 ==> i_forest_1",
	} {
		if !strings.Contains(got, want) {
			t.Errorf("want %q in the source, got:\n%s", want, got)
		}
	}

	// Collapsed, the root's repository is still declared first and a member's
	// work order between repositories is still drawn
	// (§forgejo/renderer/collapsing).
	collapsed, err := Render(graph, Config{MaxSourceCharacters: len([]rune(got)) - 1, Location: aedt()})
	if err != nil {
		t.Fatalf("Render collapsed: %v", err)
	}
	if strings.Contains(collapsed, "-.-") {
		t.Errorf("the collapsed view drew a dotted edge:\n%s", collapsed)
	}
	if !strings.Contains(collapsed, "i_forest ==> i_tasks") {
		t.Errorf("the collapsed view lost the work order between repositories:\n%s", collapsed)
	}
}

// TestClosedMember: the mark, the strike on the anchor alone, the class swap,
// and the timestamp in the configured timezone
// (§forgejo/renderer/closed-members).
func TestClosedMember(t *testing.T) {
	t.Parallel()
	graph := Graph{
		Root: Node{Ref: ref("example/forest", 1), Summary: "ideation", HTMLURL: "https://example.com/forest/issues/1"},
		Members: []Node{
			{
				Ref:      ref("example/forest", 2),
				Summary:  "wrapped up early",
				HTMLURL:  "https://example.com/forest/issues/2",
				Closed:   true,
				ClosedAt: time.Date(2026, 11, 14, 1, 11, 0, 0, time.UTC),
			},
			{
				Ref:     ref("example/forest", 3),
				Role:    RoleHumanTask,
				Summary: "awaiting a human",
				HTMLURL: "https://example.com/forest/issues/3",
				Closed:  true,
				// The zone is the config's: 2:45 UTC is 13:45 AEDT.
				ClosedAt: time.Date(2026, 11, 14, 2, 45, 0, 0, time.UTC),
			},
		},
		Strokes: strokes(),
	}
	got, err := Render(graph, wideCeiling())
	if err != nil {
		t.Fatalf("Render: %v", err)
	}
	for _, want := range []string{
		`i_forest_2["✅ <a href='https://example.com/forest/issues/2' target='_blank' style='color:inherit;text-decoration:line-through'>forest#2 · wrapped up early</a><br/>closed 2026-11-14 12:11 AEDT"]`,
		`i_forest_3["🧑 ✅ <a href='https://example.com/forest/issues/3' target='_blank' style='color:inherit;text-decoration:line-through'>forest#3 · awaiting a human</a><br/>closed 2026-11-14 13:45 AEDT"]`,
		"  class i_forest_2,i_forest_3 closed\n",
	} {
		if !strings.Contains(got, want) {
			t.Errorf("want %q in the source, got:\n%s", want, got)
		}
	}
	if strings.Count(got, "line-through") != 2 {
		t.Errorf("the strike reached beyond the two anchors:\n%s", got)
	}
}

// TestLabelEscapesFreeText keeps a label's HTML to <br/> and the anchor, the
// repository name included — graph text is escaped wherever it is drawn
// (§forgejo/renderer/labels).
func TestLabelEscapesFreeText(t *testing.T) {
	t.Parallel()
	graph := Graph{
		Root: Node{
			Ref:     ref("example/forest", 1),
			Summary: "fix & run <tests>",
			HTMLURL: "https://example.com/forest/issues/1",
		},
		Members: []Node{
			{Ref: ref("example/fo<re\"st", 2), Summary: "here", HTMLURL: "https://example.com/forest/issues/2"},
		},
		Strokes: strokes(),
	}
	got, err := Render(graph, wideCeiling())
	if err != nil {
		t.Fatalf("Render: %v", err)
	}
	for _, want := range []string{
		"forest#1 ·<br/>fix &amp; run &lt;tests&gt;",
		`>fo&lt;re&quot;st#2 · here</a>`,
	} {
		if !strings.Contains(got, want) {
			t.Errorf("want %q in the source, got:\n%s", want, got)
		}
	}
	if strings.Contains(got, "<tests>") || strings.Contains(got, `fo<re"st`) {
		t.Errorf("graph text reached the source as markup:\n%s", got)
	}
}

// TestControlBytesNeverReachTheSource: the characters no printer should act on
// are dropped from drawn text rather than left raw — a summary carrying an
// escape sequence would otherwise reach whatever prints the source
// (§forgejo/renderer/labels).
func TestControlBytesNeverReachTheSource(t *testing.T) {
	t.Parallel()
	graph := Graph{
		Root: Node{
			Ref:     ref("example/forest", 1),
			Summary: "run \x1b[0m\x00 & <tests>",
			HTMLURL: "https://example.com/forest/issues/1",
		},
		Members: []Node{
			{Ref: ref("example/forest", 2), Summary: "calm", HTMLURL: "https://example.com/forest/issues/2"},
		},
		Strokes: strokes(),
	}
	got, err := Render(graph, wideCeiling())
	if err != nil {
		t.Fatalf("Render: %v", err)
	}
	if strings.ContainsAny(got, "\x00\x1b") {
		t.Errorf("a control byte reached the source raw:\n%q", got)
	}
	if !strings.Contains(got, "run [0m &amp; &lt;tests&gt;") {
		t.Errorf("the words the control bytes stood inside did not survive:\n%s", got)
	}
}

// TestNoSummaryNamesNoSeparator: an issue with no summary is its reference
// alone, never a dangling middle dot.
func TestNoSummaryNamesNoSeparator(t *testing.T) {
	t.Parallel()
	graph := Graph{
		Root:    Node{Ref: ref("example/forest", 1), HTMLURL: "https://example.com/forest/issues/1"},
		Strokes: strokes(),
	}
	got, err := Render(graph, wideCeiling())
	if err != nil {
		t.Fatalf("Render: %v", err)
	}
	if !strings.Contains(got, `>forest#1</a>`) {
		t.Errorf("want a bare reference as the label, got:\n%s", got)
	}
}

// TestCollapseNamesItself: under the ceiling nothing is collapsed, over it one
// node per repository stands, and the note says which
// (§forgejo/renderer/collapsing).
func TestCollapseNamesItself(t *testing.T) {
	t.Parallel()
	graph := Graph{
		Root: Node{Ref: ref("example/forest", 1), Summary: "ideation", HTMLURL: "https://example.com/forest/issues/1"},
		Members: []Node{
			{Ref: ref("example/forest", 2), Summary: "here", HTMLURL: "https://example.com/forest/issues/2"},
			{Ref: ref("example/tasks", 3), Summary: "there", HTMLURL: "https://example.com/tasks/issues/3", Closed: true, ClosedAt: time.Date(2026, 1, 2, 3, 4, 0, 0, time.UTC)},
			{Ref: ref("example/tasks", 4), Summary: "also there", HTMLURL: "https://example.com/tasks/issues/4", Closed: true, ClosedAt: time.Date(2026, 1, 2, 3, 5, 0, 0, time.UTC)},
		},
		Edges: []Edge{
			{From: ref("example/forest", 1), To: ref("example/forest", 2)},
			{From: ref("example/forest", 1), To: ref("example/tasks", 3)},
			{From: ref("example/forest", 1), To: ref("example/tasks", 4)},
			{From: ref("example/tasks", 3), To: ref("example/forest", 2)},
			{From: ref("example/tasks", 4), To: ref("example/forest", 2)},
		},
		Strokes: strokes(),
	}

	full, err := Render(graph, wideCeiling())
	if err != nil {
		t.Fatalf("Render: %v", err)
	}
	if strings.Contains(full, "collapsed") || strings.Contains(full, "tasks (2)") {
		t.Errorf("a source under the ceiling was collapsed:\n%s", full)
	}

	small, err := Render(graph, Config{MaxSourceCharacters: 600, Location: aedt()})
	if err != nil {
		t.Fatalf("Render under the ceiling: %v", err)
	}
	for _, want := range []string{
		`i_forest{{"forest (2)"}}`,
		`i_tasks["✅ tasks (2)"]`,
		"%% collapsed to one node per repository: the source exceeds 600 characters",
		"  i_tasks ==> i_forest\n",
		"  class i_tasks closed\n",
	} {
		if !strings.Contains(small, want) {
			t.Errorf("want %q in the collapsed source, got:\n%s", want, small)
		}
	}
	if strings.Contains(small, "tasks (2)</a>") || strings.Contains(small, "forest (2)</a>") {
		t.Errorf("a collapsed node carried an anchor:\n%s", small)
	}
}

// TestSpellingsOfOneRepositoryCollapseTogether: the two spellings of one
// owner/repo share a collapsed node, the drawing's identity for a repository
// being its name read case-insensitively — the allowance that keeps
// `alice/maitred` and `bob/Maitred`, two repositories whose bare names fold
// together, an error (§forgejo/renderer/collapsing,
// §forgejo/renderer/identifiers-and-shapes).
func TestSpellingsOfOneRepositoryCollapseTogether(t *testing.T) {
	t.Parallel()
	graph := Graph{
		Root: Node{Ref: ref("example/forest", 1), Summary: "ideation", HTMLURL: "https://example.com/forest/issues/1"},
		Members: []Node{
			{Ref: ref("example/Tasks", 2), Summary: "upper spelling", HTMLURL: "https://example.com/Tasks/issues/2"},
			{Ref: ref("example/tasks", 3), Summary: "lower spelling", HTMLURL: "https://example.com/tasks/issues/3"},
		},
		Edges: []Edge{
			{From: ref("example/forest", 1), To: ref("example/Tasks", 2)},
			{From: ref("example/forest", 1), To: ref("example/tasks", 3)},
			{From: ref("example/Tasks", 2), To: ref("example/tasks", 3)},
		},
		Strokes: strokes(),
	}

	full, err := Render(graph, wideCeiling())
	if err != nil {
		t.Fatalf("Render: %v", err)
	}
	if !strings.Contains(full, "i_tasks_2 ==> i_tasks_3") {
		t.Errorf("two issues of one repository drew as one, want the edge between them in:\n%s", full)
	}

	// One node per repository: the two spellings share it, and the edge between
	// their issues is an edge inside one repository, drawn nowhere
	// (§forgejo/renderer/collapsing).
	collapsed, err := Render(graph, Config{MaxSourceCharacters: len([]rune(full)) - 1, Location: aedt()})
	if err != nil {
		t.Fatalf("Render collapsed: %v", err)
	}
	if n := strings.Count(collapsed, "\n  i_tasks["); n != 1 {
		t.Errorf("a repository was declared %d times, want once:\n%s", n, collapsed)
	}
	if !strings.Contains(collapsed, "Tasks (2)") {
		t.Errorf("the collapsed node does not count both issues:\n%s", collapsed)
	}
	if strings.Contains(collapsed, "i_tasks -.-> ") || strings.Contains(collapsed, "i_tasks ==> ") {
		t.Errorf("the collapsed view drew an edge from one repository to itself:\n%s", collapsed)
	}
}

// TestNoZoneIsUTC: with no location configured a close stamp is rendered in UTC
// rather than the machine's zone (§forgejo/renderer/closed-members).
func TestNoZoneIsUTC(t *testing.T) {
	t.Parallel()
	graph := Graph{
		Root: Node{Ref: ref("example/forest", 1), HTMLURL: "https://example.com/forest/issues/1"},
		Members: []Node{{
			Ref:      ref("example/forest", 2),
			HTMLURL:  "https://example.com/forest/issues/2",
			Closed:   true,
			ClosedAt: time.Date(2026, 11, 14, 12, 11, 0, 0, time.UTC),
		}},
		Strokes: strokes(),
	}
	got, err := Render(graph, Config{MaxSourceCharacters: 100000})
	if err != nil {
		t.Fatalf("Render: %v", err)
	}
	if !strings.Contains(got, "closed 2026-11-14 12:11 UTC") {
		t.Errorf("want the stamp in UTC, got:\n%s", got)
	}
}

// manyRepos is a forest of rows in that many repositories, the shortest drawing
// of them one node per repository: a graph whose collapsed form still runs past
// a small ceiling (§forgejo/renderer/collapsing).
func manyRepos(count int) Graph {
	graph := Graph{
		Root:    Node{Ref: ref("example/forest", 1), Summary: "ideation", HTMLURL: "https://example.com/forest/issues/1"},
		Strokes: strokes(),
	}
	for i := range count {
		repo := "example/r" + strconv.Itoa(i+2)
		row := Node{Ref: ref(repo, i+2), Summary: "work", HTMLURL: "https://example.com/" + repo + "/issues/" + strconv.Itoa(i+2)}
		graph.Members = append(graph.Members, row)
		graph.Edges = append(graph.Edges, Edge{From: graph.Root.Ref, To: row.Ref})
	}
	return graph
}

func TestRenderErrors(t *testing.T) {
	t.Parallel()
	cfg := wideCeiling()
	one := Node{Ref: ref("example/forest", 1), HTMLURL: "https://example.com/forest/issues/1"}
	two := Node{Ref: ref("example/forest", 2), HTMLURL: "https://example.com/forest/issues/2"}

	for _, tt := range []struct {
		name  string
		graph Graph
		cfg   Config
		want  string
	}{
		{
			name:  "no root",
			graph: Graph{Members: []Node{two}, Strokes: strokes()},
			cfg:   cfg,
			want:  "no root",
		},
		{
			name:  "the same issue named twice",
			graph: Graph{Root: one, Members: []Node{two, two}, Strokes: strokes()},
			cfg:   cfg,
			want:  "twice",
		},
		{
			name:  "two spellings of one issue",
			graph: Graph{Root: one, Members: []Node{two, {Ref: ref("example/Forest", 2), HTMLURL: two.HTMLURL}}, Strokes: strokes()},
			cfg:   cfg,
			want:  "twice",
		},
		{
			name:  "two repositories folding together",
			graph: Graph{Root: Node{Ref: ref("example/for-est", 1), HTMLURL: two.HTMLURL}, Members: []Node{{Ref: ref("example/for.est", 1), HTMLURL: two.HTMLURL}}, Strokes: strokes()},
			cfg:   cfg,
			want:  "identifier",
		},
		{
			name:  "edge to an issue the graph holds no node for",
			graph: Graph{Root: one, Edges: []Edge{{From: one.Ref, To: ref("example/forest", 99)}}, Strokes: strokes()},
			cfg:   cfg,
			want:  "forest#99",
		},
		{
			name:  "edge from an issue the graph holds no node for",
			graph: Graph{Root: one, Edges: []Edge{{From: ref("example/forest", 99), To: one.Ref}}, Strokes: strokes()},
			cfg:   cfg,
			want:  "forest#99",
		},
		{
			name:  "a node naming no issue by number",
			graph: Graph{Root: Node{Ref: ref("example/forest", 0), HTMLURL: one.HTMLURL}, Strokes: strokes()},
			cfg:   cfg,
			want:  "names no issue",
		},
		{
			name:  "a node naming no repository",
			graph: Graph{Root: Node{Ref: ref("", 1), HTMLURL: one.HTMLURL}, Strokes: strokes()},
			cfg:   cfg,
			want:  "names no issue",
		},
		{
			name:  "a repository name carrying a control character",
			graph: Graph{Root: Node{Ref: ref("example/fo\x1bbst", 1), HTMLURL: one.HTMLURL}, Strokes: strokes()},
			cfg:   cfg,
			want:  "cannot be drawn",
		},
		{
			name: "work order in a cycle",
			graph: Graph{
				Root: one,
				Members: []Node{
					two,
					{Ref: ref("example/forest", 3), HTMLURL: "https://example.com/forest/issues/3"},
				},
				Edges: []Edge{
					{From: two.Ref, To: ref("example/forest", 3)},
					{From: ref("example/forest", 3), To: two.Ref},
				},
				Strokes: strokes(),
			},
			cfg:  cfg,
			want: "cycle",
		},
		{
			name:  "closed with no close time",
			graph: Graph{Root: one, Members: []Node{{Ref: two.Ref, HTMLURL: two.HTMLURL, Closed: true}}, Strokes: strokes()},
			cfg:   cfg,
			want:  "close time",
		},
		{
			name:  "a URL that cannot be quoted",
			graph: Graph{Root: Node{Ref: one.Ref, HTMLURL: "https://example.com/a'b"}, Strokes: strokes()},
			cfg:   cfg,
			want:  "URL",
		},
		{
			name:  "a URL of a scheme the anchor will not link",
			graph: Graph{Root: Node{Ref: one.Ref, HTMLURL: "javascript:alert(document.domain)"}, Strokes: strokes()},
			cfg:   cfg,
			want:  "URL",
		},
		{
			name:  "a data URL",
			graph: Graph{Root: Node{Ref: one.Ref, HTMLURL: "data:text/html;base64,PHNjcmlwdD4="}, Strokes: strokes()},
			cfg:   cfg,
			want:  "URL",
		},
		{
			name:  "a repository name carrying whitespace",
			graph: Graph{Root: Node{Ref: ref("example/fo\nrest", 1), HTMLURL: "https://example.com/forest/issues/1"}, Strokes: strokes()},
			cfg:   cfg,
			want:  "cannot be drawn",
		},
		{
			name:  "too long even collapsed to one node per repository",
			graph: manyRepos(60),
			cfg:   Config{MaxSourceCharacters: 400, Location: aedt()},
			want:  "even collapsed",
		},
		{
			name:  "a chip colour the renderer did not read from the graph",
			graph: Graph{Root: Node{Ref: one.Ref, HTMLURL: one.HTMLURL, Chips: []Chip{{Text: "x", Background: "green"}}}, Strokes: strokes()},
			cfg:   cfg,
			want:  "chip",
		},
		{
			name:  "a chip carrying no colour at all",
			graph: Graph{Root: Node{Ref: one.Ref, HTMLURL: one.HTMLURL, Chips: []Chip{{Text: "x"}}}, Strokes: strokes()},
			cfg:   cfg,
			want:  "chip",
		},
		{
			name: "two repositories the collapsed view cannot tell apart",
			graph: Graph{
				Root: Node{Ref: ref("example/a-b", 1), Summary: "ideation", HTMLURL: "https://example.com/a-b/issues/1"},
				Members: []Node{
					{Ref: ref("other/a_b", 2), Summary: "work", HTMLURL: "https://example.com/a_b/issues/2"},
					{Ref: ref("other/zz", 3), Summary: "work", HTMLURL: "https://example.com/zz/issues/3"},
				},
				Edges: []Edge{
					{From: ref("example/a-b", 1), To: ref("other/a_b", 2)},
					{From: ref("other/a_b", 2), To: ref("other/zz", 3)},
				},
				Strokes: strokes(),
			},
			cfg:  Config{MaxSourceCharacters: 400, Location: aedt()},
			want: "fold to one identifier",
		},
		{
			name: "two repositories sharing a name across owners, the case aside",
			graph: Graph{
				Root: Node{Ref: ref("alice/maitred", 1), Summary: "ideation", HTMLURL: "https://example.com/alice/maitred/issues/1"},
				Members: []Node{
					{Ref: ref("bob/Maitred", 2), Summary: "the same name elsewhere", HTMLURL: "https://example.com/bob/Maitred/issues/2"},
					{Ref: ref("example/zz", 3), Summary: "work", HTMLURL: "https://example.com/example/zz/issues/3"},
				},
				Edges: []Edge{
					{From: ref("alice/maitred", 1), To: ref("bob/Maitred", 2)},
					{From: ref("bob/Maitred", 2), To: ref("example/zz", 3)},
				},
				Strokes: strokes(),
			},
			cfg:  Config{MaxSourceCharacters: 400, Location: aedt()},
			want: "cannot tell apart",
		},
		{
			name:  "an invented colour",
			graph: Graph{Root: one, Strokes: Strokes{Root: "#fff", Tracker: "#1d76db", Member: "#6b7a8c", HumanBlocking: "#f0883e", Closed: "#3fb950"}},
			cfg:   cfg,
			want:  "stroke",
		},
		{
			name:  "no border hex",
			graph: Graph{Root: one, Strokes: Strokes{Root: "#5319e7", Tracker: "#1d76db", Member: "#6b7a8c", Closed: "#3fb950"}},
			cfg:   cfg,
			want:  "stroke",
		},
		{
			name:  "no ceiling",
			graph: simpleForest(),
			cfg:   Config{MaxSourceCharacters: 0, Location: aedt()},
			want:  "ceiling",
		},
	} {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			got, err := Render(tt.graph, tt.cfg)
			if err == nil {
				t.Fatalf("Render succeeded, want %q:\n%s", tt.want, got)
			}
			if !strings.Contains(err.Error(), tt.want) {
				t.Errorf("error %q, want it to name %q", err, tt.want)
			}
		})
	}
}
