# Self-map HUD Implementation Plan

> **For agentic workers:** REQUIRED SUB-SKILL: Use superpowers:subagent-driven-development (recommended) or superpowers:executing-plans to implement this plan task-by-task. Steps use checkbox (`- [ ]`) syntax for tracking.

**Goal:** A full-screen HUD in the Flutter app showing Aether's own architecture — 24 subsystems, their doc-comment prose, and the real call/import edges between them — explorable, drillable, and searchable, from an asset baked at build time.

**Architecture:** A Go command distills the gitignored 3.2MB `graphify-out/graph.json` into a ~30KB committed asset at `frontend/assets/selfmap.json`. Flutter reads that asset directly — no protocol change, no backend involvement at runtime. The window grows to full screen by generalising the existing two-frame morph into a three-mode one, reusing the spring already in `app_shell.dart`.

**Tech Stack:** Go (stdlib only: `encoding/json`, `go/parser`, `go/doc`), Dart/Flutter (`CustomPainter`, no new package), Swift/C++/C for the three window shells.

**Spec:** `docs/superpowers/specs/2026-09-18-self-map-hud-design.md`

## Global Constraints

- **No new dependencies.** Go stdlib only; Flutter gets no new pubspec package. Rendering is `CustomPainter`.
- **No protocol change.** Nothing new crosses the Go↔Dart stdio seam. If a task seems to need one, stop and re-read the spec.
- **The window channel is implemented three times** — `macos/Runner/MainFlutterWindow.swift`, `windows/runner/flutter_window.cpp`, `linux/runner/my_application.cc`. A change to `setMode` must land in all three or the app breaks on the platforms you are not looking at.
- **The asset is a committed, reviewable artifact**, like `model.json` and the `.pb.go` files. The distiller does not run in CI.
- **Narration is never invented.** Node prose comes from the package's own doc comment. A subsystem without one fails the distiller's test rather than shipping blank.
- **Search does not guess.** Exact matching on subsystem name only. No fuzzy matching.
- Go module path is `github.com/azuredrive/aether/backend`.
- Every Go change must pass `gofmt -l .` (empty), `go vet ./...`, `staticcheck ./...` (0 findings). Every Dart change must pass `flutter analyze` (no issues).

---

## File Structure

**Create:**
- `backend/cmd/selfmap/main.go` — CLI entry: read graph, write asset.
- `backend/cmd/selfmap/distill.go` — reduction, doc extraction, layout. All the logic, no I/O.
- `backend/cmd/selfmap/distill_test.go` — tests for the above.
- `backend/cmd/selfmap/testdata/graph.json` — small fixture graph.
- `frontend/assets/selfmap.json` — the generated, committed asset.
- `frontend/lib/self_map_data.dart` — asset model + BFS. No widgets.
- `frontend/lib/self_map.dart` — the HUD widget and painter.
- `frontend/test/self_map_data_test.dart` — BFS and parsing tests.
- `frontend/test/self_map_test.dart` — widget tests.

**Modify:**
- `run.sh` — add a `selfmap)` case.
- `frontend/pubspec.yaml` — declare the asset.
- `frontend/lib/app_shell.dart` — `AppMode.hud`, wire the HUD in.
- `frontend/macos/Runner/MainFlutterWindow.swift` — `bigFrame()`.
- `frontend/windows/runner/flutter_window.cpp` — same.
- `frontend/linux/runner/my_application.cc` — same.
- `frontend/lib/skills.dart` — the card that opens it.

---

### Task 1: Distil the graph into subsystems

**Files:**
- Create: `backend/cmd/selfmap/distill.go`
- Create: `backend/cmd/selfmap/distill_test.go`
- Create: `backend/cmd/selfmap/testdata/graph.json`

**Interfaces:**
- Consumes: nothing.
- Produces: `type Graph`, `type GraphNode`, `type GraphLink`, `type Node`, `type File`, `type Edge`, `type Map`, `func Subsystem(sourceFile string) string`, `func Reduce(g Graph) Map`.

- [ ] **Step 1: Write the fixture**

Create `backend/cmd/selfmap/testdata/graph.json`. This mirrors the real graphify shape: nodes carry `source_file`, links carry `source`/`target` node ids.

```json
{
  "nodes": [
    {"id": "w1", "label": "worker.go", "file_type": "code", "source_file": "backend/worker/worker.go"},
    {"id": "w2", "label": "automation.go", "file_type": "code", "source_file": "backend/worker/automation.go"},
    {"id": "s1", "label": "apps.go", "file_type": "code", "source_file": "backend/sys/apps.go"},
    {"id": "r1", "label": "input.rs", "file_type": "code", "source_file": "rust/aether-sys/src/input.rs"},
    {"id": "d1", "label": "README", "file_type": "document", "source_file": "docs/README.md"},
    {"id": "c1", "label": "agents", "file_type": "document", "source_file": ".claude/agents/README.md"},
    {"id": "m1", "label": "go.mod", "file_type": "code", "source_file": "backend/go.mod"},
    {"id": "t1", "label": "top", "file_type": "document", "source_file": "README.md"}
  ],
  "links": [
    {"source": "w1", "target": "s1", "relation": "calls"},
    {"source": "w2", "target": "s1", "relation": "calls"},
    {"source": "w1", "target": "r1", "relation": "references"},
    {"source": "w1", "target": "w2", "relation": "calls"},
    {"source": "w1", "target": "d1", "relation": "references"},
    {"source": "c1", "target": "t1", "relation": "references"}
  ]
}
```

- [ ] **Step 2: Write the failing test**

Create `backend/cmd/selfmap/distill_test.go`:

```go
package main

import (
	"encoding/json"
	"os"
	"testing"
)

func loadFixture(t *testing.T) Graph {
	t.Helper()
	raw, err := os.ReadFile("testdata/graph.json")
	if err != nil {
		t.Fatalf("reading fixture: %v", err)
	}
	var g Graph
	if err := json.Unmarshal(raw, &g); err != nil {
		t.Fatalf("parsing fixture: %v", err)
	}
	return g
}

func TestSubsystemKeepsOnlyDirectoriesHoldingSource(t *testing.T) {
	// The naive reduction reports backend/go.mod as a package sitting beside
	// backend/worker, and pulls in the directories that describe how the
	// project is developed rather than what it is.
	for _, c := range []struct{ in, want string }{
		{"backend/worker/worker.go", "backend/worker"},
		{"backend/sys/apps.go", "backend/sys"},
		{"rust/aether-sys/src/input.rs", "rust/aether-sys"},
		{"python/aether_train/train.py", "python/aether_train"},
		{"frontend/lib/app_shell.dart", "frontend"},
		{"proto/aether_sys.proto", "proto"},

		{"backend/go.mod", ""},
		{"docs/README.md", ""},
		{".claude/agents/README.md", ""},
		{".github/workflows/ci.yml", ""},
		{"README.md", ""},
		{"", ""},
	} {
		if got := Subsystem(c.in); got != c.want {
			t.Errorf("Subsystem(%q) = %q, want %q", c.in, got, c.want)
		}
	}
}

func TestReduceCollapsesNodesAndSumsEdgeWeights(t *testing.T) {
	m := Reduce(loadFixture(t))

	byID := map[string]Node{}
	for _, n := range m.Nodes {
		byID[n.ID] = n
	}
	if len(m.Nodes) != 3 {
		t.Fatalf("got %d subsystems (%v), want worker, sys and rust", len(m.Nodes), byID)
	}
	if got := byID["backend/worker"].Nodes; got != 2 {
		t.Errorf("worker node count = %d, want 2", got)
	}

	// worker->sys appears twice in the fixture and must arrive as one edge of
	// weight 2: the weight is what makes some lines heavier on screen.
	var found bool
	for _, e := range m.Edges {
		if e.From == "backend/worker" && e.To == "backend/sys" {
			found = true
			if e.Weight != 2 {
				t.Errorf("worker->sys weight = %d, want 2", e.Weight)
			}
		}
		if e.From == e.To {
			t.Errorf("self-edge %v survived the reduction", e)
		}
	}
	if !found {
		t.Errorf("edges = %v, want a worker->sys edge", m.Edges)
	}
}

func TestReduceDropsEdgesToExcludedSubsystems(t *testing.T) {
	// w1 -> d1 crosses into docs/, which is not a subsystem. An edge with an
	// endpoint that is not a node would draw a line to nowhere.
	m := Reduce(loadFixture(t))
	ids := map[string]bool{}
	for _, n := range m.Nodes {
		ids[n.ID] = true
	}
	for _, e := range m.Edges {
		if !ids[e.From] || !ids[e.To] {
			t.Errorf("edge %v has an endpoint that is not a node", e)
		}
	}
}

func TestReduceIsDeterministic(t *testing.T) {
	// Go randomises map iteration. Without an explicit sort the asset would
	// differ on every run and every regeneration would be an unreviewable diff.
	g := loadFixture(t)
	first, _ := json.Marshal(Reduce(g))
	for i := 0; i < 20; i++ {
		again, _ := json.Marshal(Reduce(g))
		if string(again) != string(first) {
			t.Fatal("Reduce is not deterministic across runs")
		}
	}
}
```

- [ ] **Step 3: Run the test and watch it fail**

Run: `cd backend && go test ./cmd/selfmap/ -v`
Expected: FAIL — `undefined: Graph`, `undefined: Subsystem`, `undefined: Reduce`.

- [ ] **Step 4: Write the implementation**

Create `backend/cmd/selfmap/distill.go`:

```go
// Distils graphify's whole-codebase graph into the small map the HUD renders.
//
// graphify-out/graph.json is 3,048 nodes, 6,014 edges and 3.2MB, and it is
// gitignored — it exists only on a machine where graphify has been run. The
// HUD needs something small, legible and committed, so this reduces the graph
// by subsystem and the result ships as an asset.
package main

import (
	"sort"
	"strings"
)

// The graphify input, in the fields this reads. Everything else in that file
// is ignored on purpose: the less of its shape this depends on, the less a
// graphify upgrade can break.
type Graph struct {
	Nodes []GraphNode `json:"nodes"`
	Links []GraphLink `json:"links"`
}

type GraphNode struct {
	ID         string `json:"id"`
	Label      string `json:"label"`
	FileType   string `json:"file_type"`
	SourceFile string `json:"source_file"`
}

type GraphLink struct {
	Source string `json:"source"`
	Target string `json:"target"`
}

// The asset, as Dart reads it.
type Map struct {
	Nodes []Node `json:"nodes"`
	Edges []Edge `json:"edges"`
}

type Node struct {
	ID       string  `json:"id"`
	Label    string  `json:"label"`
	Language string  `json:"language"`
	Nodes    int     `json:"nodes"`
	Lines    int     `json:"lines"`
	Summary  string  `json:"summary"`
	X        float64 `json:"x"`
	Y        float64 `json:"y"`
	Files    []File  `json:"files"`
}

type File struct {
	Name  string `json:"name"`
	Lines int    `json:"lines"`
}

type Edge struct {
	From   string `json:"from"`
	To     string `json:"to"`
	Weight int    `json:"weight"`
}

// excluded are the directories that describe how the project is developed
// rather than what it is. They are dense in the graph — .claude alone is 91
// nodes — and every one of them on screen is a subsystem the user does not
// have.
var excluded = map[string]bool{
	".claude": true, "docs": true, ".github": true, "graphify-out": true,
	"target": true, "build": true,
}

// Subsystem maps a source path to the unit the map draws, or "" to drop it.
//
// Three rules, in order: excluded directories go; a path with no directory
// component goes (this is what stops backend/go.mod and a root README from
// appearing as packages); and everything else collapses to its package,
// crate, or app.
func Subsystem(sourceFile string) string {
	if sourceFile == "" || !strings.Contains(sourceFile, "/") {
		return ""
	}
	parts := strings.Split(sourceFile, "/")
	if excluded[parts[0]] {
		return ""
	}
	switch parts[0] {
	case "backend":
		// backend/go.mod has a directory component but is not a package.
		if len(parts) < 3 {
			return ""
		}
		return "backend/" + parts[1]
	case "rust":
		return "rust/aether-sys"
	case "python":
		return "python/aether_train"
	case "frontend":
		return "frontend"
	case "proto":
		return "proto"
	}
	return ""
}

// Language is what a subsystem is written in, for the legend and the colour.
func Language(id string) string {
	switch {
	case strings.HasPrefix(id, "backend/"):
		return "Go"
	case strings.HasPrefix(id, "rust/"):
		return "Rust"
	case strings.HasPrefix(id, "python/"):
		return "Python"
	case id == "frontend":
		return "Dart"
	default:
		return "Proto"
	}
}

// Reduce collapses the graph to subsystems and the edges between them.
//
// Sorted throughout: Go randomises map iteration, and an asset that differed
// between runs would make every regeneration an unreviewable diff.
func Reduce(g Graph) Map {
	unit := make(map[string]string, len(g.Nodes)) // node id -> subsystem
	counts := map[string]int{}
	for _, n := range g.Nodes {
		s := Subsystem(n.SourceFile)
		if s == "" {
			continue
		}
		unit[n.ID] = s
		counts[s]++
	}

	weights := map[Edge]int{}
	for _, l := range g.Links {
		from, okFrom := unit[l.Source]
		to, okTo := unit[l.Target]
		if !okFrom || !okTo || from == to {
			continue
		}
		weights[Edge{From: from, To: to}]++
	}

	out := Map{}
	for id, count := range counts {
		out.Nodes = append(out.Nodes, Node{
			ID:       id,
			Label:    strings.TrimPrefix(id, "backend/"),
			Language: Language(id),
			Nodes:    count,
			Files:    []File{},
		})
	}
	sort.Slice(out.Nodes, func(i, j int) bool { return out.Nodes[i].ID < out.Nodes[j].ID })

	for e, w := range weights {
		e.Weight = w
		out.Edges = append(out.Edges, e)
	}
	sort.Slice(out.Edges, func(i, j int) bool {
		if out.Edges[i].From != out.Edges[j].From {
			return out.Edges[i].From < out.Edges[j].From
		}
		return out.Edges[i].To < out.Edges[j].To
	})
	return out
}
```

- [ ] **Step 5: Run the tests and watch them pass**

Run: `cd backend && go test ./cmd/selfmap/ -v`
Expected: PASS — all four tests.

- [ ] **Step 6: Check formatting and vet**

Run: `cd backend && gofmt -l ./cmd/selfmap && go vet ./cmd/selfmap/`
Expected: no output from either.

- [ ] **Step 7: Commit**

```bash
git add backend/cmd/selfmap/
git commit -m "feat(selfmap): reduce the graphify graph to subsystems"
```

---

### Task 2: Read each subsystem's doc comment and file list

**Files:**
- Modify: `backend/cmd/selfmap/distill.go`
- Modify: `backend/cmd/selfmap/distill_test.go`

**Interfaces:**
- Consumes: `Node`, `File`, `Map` from Task 1.
- Produces: `func Describe(root string, m *Map) error` — fills `Summary`, `Lines` and `Files` on every node in `m` by reading the repository at `root`. Returns an error naming every subsystem with no doc comment.

- [ ] **Step 1: Write the failing test**

Append to `backend/cmd/selfmap/distill_test.go`:

```go
func TestFirstParagraphStopsAtTheBlankLine(t *testing.T) {
	// A whole package comment is far too much text for a card. The first
	// paragraph is the part that says what the package is.
	in := "The automation path: the deterministic planner, then a\nscreen-driven loop.\n\nMore detail nobody needs on a card.\n"
	want := "The automation path: the deterministic planner, then a screen-driven loop."
	if got := firstParagraph(in); got != want {
		t.Errorf("firstParagraph() = %q, want %q", got, want)
	}
}

func TestFirstParagraphHandlesNoBlankLine(t *testing.T) {
	if got := firstParagraph("One line only.\n"); got != "One line only." {
		t.Errorf("firstParagraph() = %q", got)
	}
	if got := firstParagraph(""); got != "" {
		t.Errorf("firstParagraph(\"\") = %q, want empty", got)
	}
}

func TestDescribeFillsSummaryAndFilesFromDisk(t *testing.T) {
	// Run against the real repository: this is the thing that would silently
	// ship a blank card, so it is worth testing against real source.
	m := Map{Nodes: []Node{{ID: "backend/worker"}, {ID: "rust/aether-sys"}}}
	if err := Describe("../../..", &m); err != nil {
		t.Fatalf("Describe: %v", err)
	}
	for _, n := range m.Nodes {
		if n.Summary == "" {
			t.Errorf("%s has no summary", n.ID)
		}
		if n.Lines == 0 || len(n.Files) == 0 {
			t.Errorf("%s has no files (lines=%d files=%d)", n.ID, n.Lines, len(n.Files))
		}
	}
}

func TestDescribeReportsASubsystemWithNoDocComment(t *testing.T) {
	// A blank card is a hole in the map. It must fail the build, not ship.
	m := Map{Nodes: []Node{{ID: "backend/does-not-exist"}}}
	if err := Describe("../../..", &m); err == nil {
		t.Error("Describe accepted a subsystem with no doc comment")
	}
}
```

- [ ] **Step 2: Run the test and watch it fail**

Run: `cd backend && go test ./cmd/selfmap/ -run 'Paragraph|Describe' -v`
Expected: FAIL — `undefined: firstParagraph`, `undefined: Describe`.

- [ ] **Step 3: Write the implementation**

Append to `backend/cmd/selfmap/distill.go` (and add `"fmt"`, `"go/ast"`, `"go/doc"`, `"go/parser"`, `"go/token"`, `"os"`, `"path/filepath"`, `"bufio"` to the imports):

```go
// firstParagraph is the part of a doc comment that says what a thing is.
//
// Whole package comments in this repository run to paragraphs of rationale —
// worth reading, far too much for a card.
func firstParagraph(doc string) string {
	doc = strings.TrimSpace(doc)
	if doc == "" {
		return ""
	}
	if i := strings.Index(doc, "\n\n"); i >= 0 {
		doc = doc[:i]
	}
	return strings.Join(strings.Fields(doc), " ")
}

// sourceExt is the extension whose files count toward a subsystem, by language.
var sourceExt = map[string]string{
	"Go": ".go", "Rust": ".rs", "Python": ".py", "Dart": ".dart", "Proto": ".proto",
}

// Describe fills in what only the source tree knows: the prose, the file list
// and the line counts.
//
// The prose is the package's own doc comment rather than anything generated.
// graphify does extract "rationale" nodes, and they look like the obvious
// source until you read them — they arrive as "@immutable" and half-sentences
// cut out of docstrings. The doc comments here are deliberate written prose.
func Describe(root string, m *Map) error {
	var missing []string
	for i := range m.Nodes {
		n := &m.Nodes[i]
		dir := filepath.Join(root, n.ID)
		if n.ID == "frontend" {
			dir = filepath.Join(root, "frontend", "lib")
		}
		if n.ID == "rust/aether-sys" {
			dir = filepath.Join(root, "rust", "aether-sys", "src")
		}

		files, lines, err := listSource(dir, sourceExt[n.Language])
		if err != nil {
			missing = append(missing, n.ID+" ("+err.Error()+")")
			continue
		}
		n.Files, n.Lines = files, lines

		summary := packageDoc(dir, n.Language)
		if summary == "" {
			missing = append(missing, n.ID)
			continue
		}
		n.Summary = summary
	}
	if len(missing) > 0 {
		return fmt.Errorf("no doc comment for: %s", strings.Join(missing, ", "))
	}
	return nil
}

// listSource returns the source files directly in dir, sorted, with line counts.
func listSource(dir, ext string) ([]File, int, error) {
	entries, err := os.ReadDir(dir)
	if err != nil {
		return nil, 0, err
	}
	var files []File
	total := 0
	for _, e := range entries {
		if e.IsDir() || filepath.Ext(e.Name()) != ext || strings.HasSuffix(e.Name(), "_test"+ext) {
			continue
		}
		n, err := countLines(filepath.Join(dir, e.Name()))
		if err != nil {
			return nil, 0, err
		}
		files = append(files, File{Name: e.Name(), Lines: n})
		total += n
	}
	if len(files) == 0 {
		return nil, 0, fmt.Errorf("no %s files in %s", ext, dir)
	}
	sort.Slice(files, func(i, j int) bool { return files[i].Lines > files[j].Lines })
	return files, total, nil
}

func countLines(path string) (int, error) {
	f, err := os.Open(path)
	if err != nil {
		return 0, err
	}
	defer f.Close()
	n := 0
	s := bufio.NewScanner(f)
	s.Buffer(make([]byte, 0, 64*1024), 1024*1024)
	for s.Scan() {
		n++
	}
	return n, s.Err()
}

// packageDoc reads the leading comment that documents a package.
//
// Go gets go/doc, which knows exactly what a package comment is. The others
// get a scan for their leading comment marker, which is enough because every
// entry file in this repository opens with one.
func packageDoc(dir, language string) string {
	if language == "Go" {
		fset := token.NewFileSet()
		pkgs, err := parser.ParseDir(fset, dir, func(fi os.FileInfo) bool {
			return !strings.HasSuffix(fi.Name(), "_test.go")
		}, parser.ParseComments)
		if err != nil {
			return ""
		}
		for name, pkg := range pkgs {
			if strings.HasSuffix(name, "_test") {
				continue
			}
			if d := doc.New(pkg, "./", 0).Doc; d != "" {
				return firstParagraph(d)
			}
		}
		return ""
	}

	marker := map[string]string{"Rust": "//!", "Dart": "///", "Python": "\"\"\"", "Proto": "//"}[language]
	entries, err := os.ReadDir(dir)
	if err != nil {
		return ""
	}
	names := make([]string, 0, len(entries))
	for _, e := range entries {
		if !e.IsDir() && filepath.Ext(e.Name()) == sourceExt[language] {
			names = append(names, e.Name())
		}
	}
	sort.Strings(names)
	for _, name := range names {
		if d := leadingComment(filepath.Join(dir, name), marker); d != "" {
			return firstParagraph(d)
		}
	}
	return ""
}

// leadingComment collects the comment block a file opens with.
func leadingComment(path, marker string) string {
	f, err := os.Open(path)
	if err != nil {
		return ""
	}
	defer f.Close()
	var b strings.Builder
	s := bufio.NewScanner(f)
	for s.Scan() {
		line := strings.TrimSpace(s.Text())
		if line == "" && b.Len() == 0 {
			continue // blank lines before the comment starts
		}
		if !strings.HasPrefix(line, marker) {
			break
		}
		b.WriteString(strings.TrimSpace(strings.TrimPrefix(line, marker)))
		b.WriteString("\n")
	}
	return b.String()
}

// silence the unused-import checker for go/ast, which parser needs indirectly.
var _ = ast.Package{}
```

- [ ] **Step 4: Run the tests and watch them pass**

Run: `cd backend && go test ./cmd/selfmap/ -v`
Expected: PASS — all tests including the four from Task 1.

- [ ] **Step 5: Check formatting, vet and staticcheck**

Run: `cd backend && gofmt -l ./cmd/selfmap && go vet ./cmd/selfmap/ && staticcheck ./cmd/selfmap/`
Expected: no output. If staticcheck flags the `ast.Package` line as unnecessary, delete that line and the `go/ast` import.

- [ ] **Step 6: Commit**

```bash
git add backend/cmd/selfmap/
git commit -m "feat(selfmap): read doc comments and file lists from source"
```

---

### Task 3: Lay the map out deterministically

**Files:**
- Modify: `backend/cmd/selfmap/distill.go`
- Modify: `backend/cmd/selfmap/distill_test.go`

**Interfaces:**
- Consumes: `Map`, `Node`, `Edge` from Task 1.
- Produces: `func Layout(m *Map)` — fills `X`/`Y` on every node, in the range 0..1.

- [ ] **Step 1: Write the failing test**

Append to `backend/cmd/selfmap/distill_test.go`:

```go
func TestLayoutIsReproducible(t *testing.T) {
	// The asset is committed and reviewed as a diff. A layout that moved on
	// every regeneration would make that diff unreadable and hide real changes
	// among the noise.
	run := func() []Node {
		m := Reduce(loadFixture(t))
		Layout(&m)
		return m.Nodes
	}
	first := run()
	for i := 0; i < 10; i++ {
		again := run()
		for j := range first {
			if first[j].X != again[j].X || first[j].Y != again[j].Y {
				t.Fatalf("%s moved between runs: (%v,%v) then (%v,%v)",
					first[j].ID, first[j].X, first[j].Y, again[j].X, again[j].Y)
			}
		}
	}
}

func TestLayoutStaysInsideTheUnitSquareAndSeparatesNodes(t *testing.T) {
	m := Reduce(loadFixture(t))
	Layout(&m)
	for _, n := range m.Nodes {
		if n.X < 0 || n.X > 1 || n.Y < 0 || n.Y > 1 {
			t.Errorf("%s at (%v,%v) is outside the unit square", n.ID, n.X, n.Y)
		}
	}
	// Two nodes on the same point are one node as far as the user can tell.
	for i := range m.Nodes {
		for j := i + 1; j < len(m.Nodes); j++ {
			dx := m.Nodes[i].X - m.Nodes[j].X
			dy := m.Nodes[i].Y - m.Nodes[j].Y
			if dx*dx+dy*dy < 0.0004 { // 0.02 apart
				t.Errorf("%s and %s overlap", m.Nodes[i].ID, m.Nodes[j].ID)
			}
		}
	}
}
```

- [ ] **Step 2: Run the test and watch it fail**

Run: `cd backend && go test ./cmd/selfmap/ -run Layout -v`
Expected: FAIL — `undefined: Layout`.

- [ ] **Step 3: Write the implementation**

Append to `backend/cmd/selfmap/distill.go` (add `"math"` to the imports):

```go
// Layout places the nodes, once, at build time.
//
// Deliberately not a runtime force simulation. Physics in the HUD would make
// the map a different picture on every open — impossible to test, impossible
// to describe to somebody, and a waste of the animation budget that the
// entrance wants. This runs a fixed number of Fruchterman-Reingold iterations
// from a fixed starting ring, so the same graph always gives the same picture.
func Layout(m *Map) {
	n := len(m.Nodes)
	if n == 0 {
		return
	}
	if n == 1 {
		m.Nodes[0].X, m.Nodes[0].Y = 0.5, 0.5
		return
	}

	// Start on a circle, ordered by id. Nodes are already sorted, so this is
	// the deterministic seed that replaces the usual random one.
	xs := make([]float64, n)
	ys := make([]float64, n)
	for i := range m.Nodes {
		angle := 2 * math.Pi * float64(i) / float64(n)
		xs[i] = 0.5 + 0.4*math.Cos(angle)
		ys[i] = 0.5 + 0.4*math.Sin(angle)
	}

	index := make(map[string]int, n)
	for i, node := range m.Nodes {
		index[node.ID] = i
	}

	const (
		iterations = 300
		k          = 0.35 // ideal separation
	)
	temp := 0.1
	for it := 0; it < iterations; it++ {
		dxs := make([]float64, n)
		dys := make([]float64, n)

		// Repulsion: every pair pushes apart.
		for i := 0; i < n; i++ {
			for j := i + 1; j < n; j++ {
				dx, dy := xs[i]-xs[j], ys[i]-ys[j]
				d2 := dx*dx + dy*dy
				if d2 < 1e-9 {
					// Coincident: nudge along a fixed axis rather than a random
					// one, or the layout stops being reproducible.
					dx, dy, d2 = 1e-4, 0, 1e-8
				}
				f := k * k / d2
				dxs[i] += dx * f
				dys[i] += dy * f
				dxs[j] -= dx * f
				dys[j] -= dy * f
			}
		}

		// Attraction: an edge pulls, harder when it is heavier.
		for _, e := range m.Edges {
			a, b := index[e.From], index[e.To]
			dx, dy := xs[a]-xs[b], ys[a]-ys[b]
			d := math.Sqrt(dx*dx + dy*dy)
			if d < 1e-6 {
				continue
			}
			f := d / k * math.Log1p(float64(e.Weight))
			dxs[a] -= dx / d * f
			dys[a] -= dy / d * f
			dxs[b] += dx / d * f
			dys[b] += dy / d * f
		}

		for i := 0; i < n; i++ {
			d := math.Sqrt(dxs[i]*dxs[i] + dys[i]*dys[i])
			if d > 1e-9 {
				step := math.Min(d, temp)
				xs[i] += dxs[i] / d * step
				ys[i] += dys[i] / d * step
			}
		}
		temp *= 0.98
	}

	// Normalise into the unit square with a margin, so the HUD can scale to
	// any window without knowing the layout's original extent.
	minX, maxX, minY, maxY := xs[0], xs[0], ys[0], ys[0]
	for i := 1; i < n; i++ {
		minX, maxX = math.Min(minX, xs[i]), math.Max(maxX, xs[i])
		minY, maxY = math.Min(minY, ys[i]), math.Max(maxY, ys[i])
	}
	spanX, spanY := maxX-minX, maxY-minY
	if spanX < 1e-9 {
		spanX = 1
	}
	if spanY < 1e-9 {
		spanY = 1
	}
	const margin = 0.06
	scale := 1 - 2*margin
	for i := range m.Nodes {
		m.Nodes[i].X = round4(margin + (xs[i]-minX)/spanX*scale)
		m.Nodes[i].Y = round4(margin + (ys[i]-minY)/spanY*scale)
	}
}

// round4 keeps the asset diffable: full float64 precision would churn the
// committed file on every regeneration for changes nobody can see.
func round4(v float64) float64 {
	return math.Round(v*10000) / 10000
}
```

- [ ] **Step 4: Run the tests and watch them pass**

Run: `cd backend && go test ./cmd/selfmap/ -v`
Expected: PASS — all tests.

- [ ] **Step 5: Check formatting, vet and staticcheck**

Run: `cd backend && gofmt -l ./cmd/selfmap && go vet ./cmd/selfmap/ && staticcheck ./cmd/selfmap/`
Expected: no output.

- [ ] **Step 6: Commit**

```bash
git add backend/cmd/selfmap/
git commit -m "feat(selfmap): deterministic force-directed layout"
```

---

### Task 4: The command, the run.sh step, and the generated asset

**Files:**
- Create: `backend/cmd/selfmap/main.go`
- Modify: `run.sh:83` (the `proto)` case — add `selfmap)` beside it)
- Create: `frontend/assets/selfmap.json` (generated)
- Modify: `frontend/pubspec.yaml:62`

**Interfaces:**
- Consumes: `Graph`, `Map`, `Reduce`, `Describe`, `Layout` from Tasks 1–3.
- Produces: the committed asset `frontend/assets/selfmap.json`, matching the `Map` JSON shape.

- [ ] **Step 1: Write the command**

Create `backend/cmd/selfmap/main.go`:

```go
// Builds the HUD's asset from graphify's output.
//
//	./run.sh selfmap
//
// Not run in CI. The asset it writes is committed and reviewed as a diff, the
// same rule backend/classifier/model.json and the generated .pb.go files
// already follow here: regenerating is a deliberate act that produces
// something a human reads.
package main

import (
	"encoding/json"
	"flag"
	"fmt"
	"os"
	"path/filepath"
)

func main() {
	root := flag.String("root", ".", "repository root")
	in := flag.String("in", "graphify-out/graph.json", "graphify graph, relative to root")
	out := flag.String("out", "frontend/assets/selfmap.json", "asset to write, relative to root")
	flag.Parse()

	if err := run(*root, *in, *out); err != nil {
		fmt.Fprintln(os.Stderr, "selfmap:", err)
		os.Exit(1)
	}
}

func run(root, in, out string) error {
	raw, err := os.ReadFile(filepath.Join(root, in))
	if err != nil {
		return fmt.Errorf("reading the graph (run 'graphify update .' first): %w", err)
	}
	var g Graph
	if err := json.Unmarshal(raw, &g); err != nil {
		return fmt.Errorf("parsing the graph: %w", err)
	}

	m := Reduce(g)
	if err := Describe(root, &m); err != nil {
		return err
	}
	Layout(&m)

	// Indented, because this file is reviewed as a diff.
	body, err := json.MarshalIndent(m, "", "  ")
	if err != nil {
		return err
	}
	body = append(body, '\n')

	target := filepath.Join(root, out)
	if err := os.MkdirAll(filepath.Dir(target), 0o755); err != nil {
		return err
	}
	if err := os.WriteFile(target, body, 0o644); err != nil {
		return err
	}
	fmt.Fprintf(os.Stderr, "selfmap: %d subsystems, %d edges -> %s\n",
		len(m.Nodes), len(m.Edges), out)
	return nil
}
```

- [ ] **Step 2: Add the run.sh step**

In `run.sh`, immediately before the `proto)` case at line 83, insert:

```bash
  selfmap)
    cd "$root"
    if [ ! -f graphify-out/graph.json ]; then
      echo "graphify-out/graph.json not found; run 'graphify update .' first" >&2
      exit 1
    fi
    go -C backend run ./cmd/selfmap -root ..
    echo "regenerated frontend/assets/selfmap.json" >&2
    ;;
```

Then add `selfmap` to the usage line at the bottom of the file, so it reads:

```bash
    echo "usage: $0 [flutter|build|proxy [port]|all [port]|train|proto|selfmap|sidecar] [flutter-args...]" >&2
```

- [ ] **Step 3: Generate the asset**

Run: `./run.sh selfmap`
Expected: `selfmap: 24 subsystems, 46 edges -> frontend/assets/selfmap.json`

If it instead prints `no doc comment for: <ids>`, that is the guard working. Add a package doc comment to each named package, then re-run. Do not weaken the check.

- [ ] **Step 4: Declare the asset to Flutter**

In `frontend/pubspec.yaml`, replace the commented-out assets block at line 62 with:

```yaml
  assets:
    - assets/selfmap.json
```

Mind the indentation: two spaces, inside the existing `flutter:` section.

- [ ] **Step 5: Verify Flutter sees it**

Run: `cd frontend && flutter pub get && flutter analyze`
Expected: `No issues found!`

- [ ] **Step 6: Commit**

```bash
git add backend/cmd/selfmap/main.go run.sh frontend/pubspec.yaml frontend/assets/selfmap.json
git commit -m "feat(selfmap): generate and commit the HUD asset"
```

---

### Task 5: The Dart model and the search

**Files:**
- Create: `frontend/lib/self_map_data.dart`
- Create: `frontend/test/self_map_data_test.dart`

**Interfaces:**
- Consumes: the asset shape from Task 4.
- Produces: `class SelfMapFile {String name; int lines;}`, `class SelfMapNode {String id, label, language, summary; int nodes, lines; double x, y; List<SelfMapFile> files;}`, `class SelfMapEdge {String from, to; int weight;}`, `class SelfMap` with `static SelfMap parse(String)`, `static Future<SelfMap> load()`, `SelfMapNode? byId(String)`, `List<SelfMapEdge> edgesOf(String)`, `List<String> pathBetween(String, String)`, `List<String> resolve(String query)`.

- [ ] **Step 1: Write the failing test**

Create `frontend/test/self_map_data_test.dart`:

```dart
import 'package:flutter_test/flutter_test.dart';
import 'package:aether_ui/self_map_data.dart';

const String _fixture = '''
{
  "nodes": [
    {"id":"backend/worker","label":"worker","language":"Go","nodes":240,"lines":2100,
     "summary":"Decides what to do with a message.","x":0.2,"y":0.3,
     "files":[{"name":"worker.go","lines":900},{"name":"automation.go","lines":571}]},
    {"id":"backend/sys","label":"sys","language":"Go","nodes":510,"lines":3000,
     "summary":"Reaches the operating system.","x":0.8,"y":0.7,"files":[]},
    {"id":"rust/aether-sys","label":"aether-sys","language":"Rust","nodes":275,"lines":4554,
     "summary":"The OS sidecar.","x":0.5,"y":0.9,"files":[]},
    {"id":"backend/memory","label":"memory","language":"Go","nodes":40,"lines":500,
     "summary":"Two SQLite stores.","x":0.1,"y":0.9,"files":[]}
  ],
  "edges": [
    {"from":"backend/worker","to":"backend/sys","weight":19},
    {"from":"backend/sys","to":"rust/aether-sys","weight":7}
  ]
}
''';

void main() {
  final SelfMap map = SelfMap.parse(_fixture);

  test('parses nodes, edges and nested files', () {
    expect(map.nodes.length, 4);
    expect(map.edges.length, 2);
    final SelfMapNode worker = map.byId('backend/worker')!;
    expect(worker.label, 'worker');
    expect(worker.language, 'Go');
    expect(worker.files.first.name, 'worker.go');
    expect(worker.files.first.lines, 900);
  });

  test('byId returns null for something that is not there', () {
    expect(map.byId('backend/nope'), isNull);
  });

  test('edgesOf finds edges in both directions', () {
    // The graph is drawn undirected: "what does sys touch" has to include the
    // thing that touches sys, or half the map looks unconnected.
    expect(map.edgesOf('backend/sys').length, 2);
    expect(map.edgesOf('backend/memory'), isEmpty);
  });

  test('pathBetween finds the shortest path', () {
    expect(map.pathBetween('backend/worker', 'rust/aether-sys'),
        <String>['backend/worker', 'backend/sys', 'rust/aether-sys']);
  });

  test('pathBetween returns empty when there is no path', () {
    // Never a guess: an unconnected pair draws no line at all, because a line
    // that is not in the code is the one thing this must not show.
    expect(map.pathBetween('backend/worker', 'backend/memory'), isEmpty);
  });

  test('pathBetween handles a node to itself and unknown ids', () {
    expect(map.pathBetween('backend/sys', 'backend/sys'), <String>['backend/sys']);
    expect(map.pathBetween('backend/sys', 'nope'), isEmpty);
  });

  test('resolve matches on name, not fuzzily', () {
    expect(map.resolve('how does worker reach sys'),
        <String>['backend/worker', 'backend/sys']);
    expect(map.resolve('worker'), <String>['backend/worker']);
    expect(map.resolve('what about the weather'), isEmpty);
    // "sys" must not also match "aether-sys": a near-miss that lights the
    // wrong node is worse than one that lights nothing.
    expect(map.resolve('sys').length, 1);
  });
}
```

- [ ] **Step 2: Run the test and watch it fail**

Run: `cd frontend && flutter test test/self_map_data_test.dart`
Expected: FAIL — `Target of URI doesn't exist: 'package:aether_ui/self_map_data.dart'`.

(If the package name in `pubspec.yaml` is not `aether_ui`, use whatever `name:` says; the existing tests import it the same way.)

- [ ] **Step 3: Write the implementation**

Create `frontend/lib/self_map_data.dart`:

```dart
/// The self-map asset, and the only question the HUD asks of it.
///
/// Read from `assets/selfmap.json`, which `backend/cmd/selfmap` writes from
/// graphify's whole-codebase graph. Nothing here reaches the backend: the map
/// describes the build it shipped in, and needs no running process to do it.
library;

import 'dart:convert';

import 'package:flutter/services.dart' show rootBundle;

class SelfMapFile {
  const SelfMapFile({required this.name, required this.lines});

  factory SelfMapFile.fromJson(Map<String, dynamic> json) => SelfMapFile(
        name: json['name'] as String,
        lines: json['lines'] as int,
      );

  final String name;
  final int lines;
}

class SelfMapNode {
  const SelfMapNode({
    required this.id,
    required this.label,
    required this.language,
    required this.nodes,
    required this.lines,
    required this.summary,
    required this.x,
    required this.y,
    required this.files,
  });

  factory SelfMapNode.fromJson(Map<String, dynamic> json) => SelfMapNode(
        id: json['id'] as String,
        label: json['label'] as String,
        language: json['language'] as String,
        nodes: json['nodes'] as int,
        lines: json['lines'] as int,
        summary: json['summary'] as String,
        x: (json['x'] as num).toDouble(),
        y: (json['y'] as num).toDouble(),
        files: <SelfMapFile>[
          for (final dynamic f in (json['files'] as List<dynamic>? ?? <dynamic>[]))
            SelfMapFile.fromJson(f as Map<String, dynamic>),
        ],
      );

  final String id;
  final String label;
  final String language;
  final int nodes;
  final int lines;
  final String summary;
  final double x;
  final double y;
  final List<SelfMapFile> files;
}

class SelfMapEdge {
  const SelfMapEdge({required this.from, required this.to, required this.weight});

  factory SelfMapEdge.fromJson(Map<String, dynamic> json) => SelfMapEdge(
        from: json['from'] as String,
        to: json['to'] as String,
        weight: json['weight'] as int,
      );

  final String from;
  final String to;
  final int weight;
}

class SelfMap {
  SelfMap({required this.nodes, required this.edges});

  factory SelfMap.parse(String source) {
    final Map<String, dynamic> json =
        jsonDecode(source) as Map<String, dynamic>;
    return SelfMap(
      nodes: <SelfMapNode>[
        for (final dynamic n in json['nodes'] as List<dynamic>)
          SelfMapNode.fromJson(n as Map<String, dynamic>),
      ],
      edges: <SelfMapEdge>[
        for (final dynamic e in json['edges'] as List<dynamic>)
          SelfMapEdge.fromJson(e as Map<String, dynamic>),
      ],
    );
  }

  static Future<SelfMap> load() async =>
      SelfMap.parse(await rootBundle.loadString('assets/selfmap.json'));

  final List<SelfMapNode> nodes;
  final List<SelfMapEdge> edges;

  SelfMapNode? byId(String id) {
    for (final SelfMapNode n in nodes) {
      if (n.id == id) return n;
    }
    return null;
  }

  /// Every edge touching [id], in either direction.
  ///
  /// The map is drawn undirected. "What does sys touch" that ignored the
  /// things touching sys would leave half the map looking unconnected.
  List<SelfMapEdge> edgesOf(String id) => <SelfMapEdge>[
        for (final SelfMapEdge e in edges)
          if (e.from == id || e.to == id) e,
      ];

  /// The shortest path between two subsystems, or empty if there is none.
  ///
  /// Breadth-first over the asset, offline and deterministic. No model is
  /// asked, which is the point: a model could produce a plausible path that
  /// the code does not contain, and this draws the answer as a line.
  List<String> pathBetween(String from, String to) {
    if (byId(from) == null || byId(to) == null) return <String>[];
    if (from == to) return <String>[from];

    final Map<String, String> cameFrom = <String, String>{from: from};
    final List<String> queue = <String>[from];
    while (queue.isNotEmpty) {
      final String current = queue.removeAt(0);
      for (final SelfMapEdge e in edgesOf(current)) {
        final String next = e.from == current ? e.to : e.from;
        if (cameFrom.containsKey(next)) continue;
        cameFrom[next] = current;
        if (next == to) {
          final List<String> path = <String>[to];
          String step = to;
          while (step != from) {
            step = cameFrom[step]!;
            path.insert(0, step);
          }
          return path;
        }
        queue.add(next);
      }
    }
    return <String>[];
  }

  /// The subsystems a typed question names, in the order it names them.
  ///
  /// Exact word matching on the label only. Deliberately not fuzzy: a
  /// near-miss here lights the wrong node or draws a line that is not in the
  /// code, and being silent is the better failure.
  List<String> resolve(String query) {
    final List<String> words = query
        .toLowerCase()
        .split(RegExp(r'[^a-z0-9_-]+'))
        .where((String w) => w.isNotEmpty)
        .toList();
    final List<String> found = <String>[];
    for (final String word in words) {
      for (final SelfMapNode n in nodes) {
        if (n.label.toLowerCase() == word && !found.contains(n.id)) {
          found.add(n.id);
        }
      }
    }
    return found;
  }
}
```

- [ ] **Step 4: Run the tests and watch them pass**

Run: `cd frontend && flutter test test/self_map_data_test.dart`
Expected: PASS — all seven tests.

- [ ] **Step 5: Analyze**

Run: `cd frontend && flutter analyze`
Expected: `No issues found!`

- [ ] **Step 6: Commit**

```bash
git add frontend/lib/self_map_data.dart frontend/test/self_map_data_test.dart
git commit -m "feat(ui): self-map asset model and offline path search"
```

---

### Task 6: A third window mode, across all three shells

**Files:**
- Modify: `frontend/lib/app_shell.dart:25` (the `AppMode` enum) and `_setMode`
- Modify: `frontend/macos/Runner/MainFlutterWindow.swift:107` (`appFrame`) and `:204` (`setMode`)
- Modify: `frontend/windows/runner/flutter_window.cpp:184` (`setMode`)
- Modify: `frontend/linux/runner/my_application.cc:235` (`setMode`)

**Interfaces:**
- Consumes: nothing.
- Produces: `AppMode.hud` — a third value the shell can be put into, reaching full screen through the existing morph.

- [ ] **Step 1: Add the enum value**

In `frontend/lib/app_shell.dart` line 25, change:

```dart
enum AppMode { floating, app }
```

to:

```dart
/// The three shapes the window takes.
///
/// `app` and `hud` are both "large" and both ride the same morph spring to
/// t = 1.0; they differ only in which rectangle the native side calls large.
/// That is why there is one spring here and not two.
enum AppMode { floating, app, hud }
```

- [ ] **Step 2: Make the morph target both large modes**

In `_setMode`, change:

```dart
    final double target = mode == AppMode.app ? 1.0 : 0.0;
```

to:

```dart
    final double target = mode == AppMode.floating ? 0.0 : 1.0;
```

- [ ] **Step 3: Teach the macOS shell the third frame**

In `frontend/macos/Runner/MainFlutterWindow.swift`, rename `appFrame()` to `bigFrame()` and make it choose. Replace the whole function at line 107 with:

```swift
  /// The frame the large modes occupy: the skills panel's fixed size, or the
  /// whole work area for the HUD.
  ///
  /// One function rather than two because `applyMorph` interpolates from the
  /// command bar to *this*. A second large frame with its own animation would
  /// need its own spring, kept in step with the one in `app_shell.dart` by
  /// hand — and the two would drift the first time either was touched.
  private func bigFrame() -> NSRect {
    guard let screen = screen ?? NSScreen.main else { return frame }
    let visible = screen.visibleFrame

    if isHudMode {
      return visible
    }

    let total = CGSize(
      width: Self.appPanelSize.width + Self.shadowMargin * 2,
      height: Self.appPanelSize.height + Self.shadowMargin * 2
    )
    return NSRect(
      x: visible.origin.x + (visible.width - total.width) / 2,
      y: visible.origin.y + (visible.height - total.height) / 2,
      width: total.width,
      height: total.height
    )
  }
```

Add the stored property beside `isAppMode` (near line 31):

```swift
  /// Whether the large frame is the HUD's full screen rather than the panel.
  private var isHudMode = false
```

Then replace every remaining `appFrame()` call in the file with `bigFrame()`. Find them with:

```bash
grep -n "appFrame()" frontend/macos/Runner/MainFlutterWindow.swift
```

- [ ] **Step 4: Handle the mode switch, including the edge case**

Replace `setAppMode` (line 176) with:

```swift
  private func setAppMode(_ mode: String?) {
    let wasHud = isHudMode
    isAppMode = mode == "app" || mode == "hud"
    isHudMode = mode == "hud"
    level = isAppMode ? .normal : .floating

    // Switching between the two large modes changes which rectangle "large"
    // means while the morph is already at 1.0 — so no morph call follows, and
    // nothing would move without this. Going to or from `floating` does get a
    // morph, and must not be snapped here or it would jump the animation.
    if wasHud != isHudMode && isAppMode {
      apply(bigFrame())
    }
  }
```

And update its caller at line 204:

```swift
      case "setMode":
        let mode = (call.arguments as? [String: Any])?["mode"] as? String
        self.setAppMode(mode)
        result(nil)
```

- [ ] **Step 5: Mirror it in the Windows shell**

In `frontend/windows/runner/flutter_window.h`, add beside the existing `is_app_mode_` member:

```cpp
  // Whether the large frame is the HUD's work area rather than the panel.
  bool is_hud_mode_ = false;
```

and change the declaration `void SetAppMode(bool enabled);` to:

```cpp
  void SetMode(const std::string& mode);
```

In `frontend/windows/runner/flutter_window.cpp`, rename `AppRect()` to `BigRect()` and give it the choice — insert at the top of the function body, before the existing panel geometry:

```cpp
  if (is_hud_mode_) {
    return WorkArea();
  }
```

Replace `SetAppMode` (line 350) with:

```cpp
void FlutterWindow::SetMode(const std::string& mode) {
  const bool was_hud = is_hud_mode_;
  const bool large = mode == "app" || mode == "hud";
  is_app_mode_ = large;
  is_hud_mode_ = mode == "hud";

  // The z-order changes with the shape, and changes at once rather than over
  // the morph. Floating mode is summoned over whatever you were doing and has
  // to stay on top of it; the large modes are places you go.
  SetAlwaysOnTop(!large);

  // Switching between the two large modes changes which rectangle "large"
  // means while the morph is already at 1.0, so no setMorph follows and
  // nothing would move without this.
  if (was_hud != is_hud_mode_ && large) {
    const RECT rect = BigRect();
    SetWindowPos(GetHandle(), nullptr, rect.left, rect.top,
                 rect.right - rect.left, rect.bottom - rect.top,
                 SWP_NOZORDER | SWP_NOACTIVATE);
  }
}
```

Update the channel branch at line 184:

```cpp
        } else if (method == "setMode") {
          const std::string* mode = ArgumentOf<std::string>(call, "mode");
          SetMode(mode != nullptr ? *mode : std::string("floating"));
          result->Success();
```

Then replace every remaining `AppRect()` call with `BigRect()`:

```bash
grep -n "AppRect" frontend/windows/runner/flutter_window.cpp frontend/windows/runner/flutter_window.h
```

- [ ] **Step 6: Mirror it in the Linux shell**

In `frontend/linux/runner/my_application.cc`, add to the `MyApplication` struct beside `gboolean app_mode;` (line 58):

```c
  gboolean hud_mode;
```

Rename `app_rect` to `big_rect` and give it the choice:

```c
// The frame the large modes occupy: the skills panel's fixed size, or the
// whole work area for the HUD.
static void big_rect(MyApplication* self, GdkRectangle* rect) {
  GdkRectangle work;
  monitor_workarea(self, &work);

  if (self->hud_mode) {
    *rect = work;
    return;
  }

  rect->width = static_cast<int>(kAppPanelWidth + kShadowMargin * 2);
  rect->height = static_cast<int>(kAppPanelHeight + kShadowMargin * 2);
  rect->x = work.x + (work.width - rect->width) / 2;
  rect->y = work.y + (work.height - rect->height) / 2;
}
```

Replace `set_app_mode` (line 198) with:

```c
static void set_mode(MyApplication* self, const gchar* name) {
  const gboolean was_hud = self->hud_mode;
  const gboolean large =
      g_strcmp0(name, "app") == 0 || g_strcmp0(name, "hud") == 0;
  self->app_mode = large;
  self->hud_mode = g_strcmp0(name, "hud") == 0;
  gtk_window_set_keep_above(self->window, !large);

  // Switching between the two large modes changes which rectangle "large"
  // means while the morph is already at 1.0, so no setMorph follows and
  // nothing would move without this.
  if (was_hud != self->hud_mode && large) {
    GdkRectangle rect;
    big_rect(self, &rect);
    apply_rect(self, &rect);
  }
}
```

Keep whatever the original `set_app_mode` did for the keep-above call if it differs from `gtk_window_set_keep_above` — read it first and preserve that line exactly.

Update the channel branch at line 242:

```c
    set_mode(self, name);
```

Then replace every remaining `app_rect(` call with `big_rect(`:

```bash
grep -n "app_rect" frontend/linux/runner/my_application.cc
```

- [ ] **Step 7: Verify it builds and nothing regressed**

Run: `cd frontend && flutter analyze && flutter test && flutter build macos --debug`
Expected: `No issues found!`, all tests pass, `✓ Built build/macos/Build/Products/Debug/aether_ui.app`.

- [ ] **Step 8: Commit**

```bash
git add frontend/lib/app_shell.dart frontend/macos frontend/windows frontend/linux
git commit -m "feat(ui): a third window mode for the HUD, on the existing morph"
```

---

### Task 7: Render the map

**Files:**
- Create: `frontend/lib/self_map.dart`
- Create: `frontend/test/self_map_test.dart`

**Interfaces:**
- Consumes: `SelfMap`, `SelfMapNode`, `SelfMapEdge` from Task 5; `Scheme` from `theme.dart`.
- Produces: `class SelfMapView extends StatefulWidget` with `const SelfMapView({required SelfMap map, required Scheme scheme, required VoidCallback onClose, Key? key})`.

- [ ] **Step 1: Write the failing test**

Create `frontend/test/self_map_test.dart`:

```dart
import 'package:flutter/material.dart';
import 'package:flutter_test/flutter_test.dart';
import 'package:aether_ui/self_map.dart';
import 'package:aether_ui/self_map_data.dart';
import 'package:aether_ui/theme.dart';

const String _fixture = '''
{
  "nodes": [
    {"id":"backend/worker","label":"worker","language":"Go","nodes":240,"lines":2100,
     "summary":"Decides what to do with a message.","x":0.2,"y":0.3,
     "files":[{"name":"worker.go","lines":900},{"name":"automation.go","lines":571}]},
    {"id":"backend/sys","label":"sys","language":"Go","nodes":510,"lines":3000,
     "summary":"Reaches the operating system.","x":0.8,"y":0.7,"files":[]}
  ],
  "edges": [{"from":"backend/worker","to":"backend/sys","weight":19}]
}
''';

Widget _host(SelfMap map, {VoidCallback? onClose}) => MaterialApp(
      home: Scaffold(
        body: SelfMapView(
          map: map,
          scheme: onDark,
          onClose: onClose ?? () {},
        ),
      ),
    );

void main() {
  final SelfMap map = SelfMap.parse(_fixture);

  testWidgets('every subsystem is labelled on screen', (WidgetTester tester) async {
    await tester.pumpWidget(_host(map));
    await tester.pumpAndSettle();
    expect(find.text('worker'), findsOneWidget);
    expect(find.text('sys'), findsOneWidget);
  });

  testWidgets('tapping a node shows its own prose, not a summary of it',
      (WidgetTester tester) async {
    await tester.pumpWidget(_host(map));
    await tester.pumpAndSettle();
    await tester.tap(find.text('worker'));
    await tester.pumpAndSettle();
    expect(find.text('Decides what to do with a message.'), findsOneWidget);
    expect(find.textContaining('Go'), findsWidgets);
  });

  testWidgets('escape closes', (WidgetTester tester) async {
    bool closed = false;
    await tester.pumpWidget(_host(map, onClose: () => closed = true));
    await tester.pumpAndSettle();
    await tester.sendKeyEvent(LogicalKeyboardKey.escape);
    await tester.pumpAndSettle();
    expect(closed, isTrue);
  });
}
```

Add `import 'package:flutter/services.dart';` at the top for `LogicalKeyboardKey`.

`onDark` is a top-level constant in `theme.dart` (there is also `onLight`); the import above brings it in.

- [ ] **Step 2: Run the test and watch it fail**

Run: `cd frontend && flutter test test/self_map_test.dart`
Expected: FAIL — `Target of URI doesn't exist: 'package:aether_ui/self_map.dart'`.

- [ ] **Step 3: Write the widget and painter**

Create `frontend/lib/self_map.dart`:

```dart
/// Aether's own architecture, drawn from the asset it shipped with.
///
/// The prose on every card is the package's own doc comment and the lines are
/// real call and import counts, so this cannot describe a subsystem in words
/// nobody wrote or draw a connection the code does not have.
library;

import 'package:flutter/material.dart';
import 'package:flutter/services.dart';

import 'self_map_data.dart';
import 'theme.dart';

class SelfMapView extends StatefulWidget {
  const SelfMapView({
    required this.map,
    required this.scheme,
    required this.onClose,
    super.key,
  });

  final SelfMap map;
  final Scheme scheme;
  final VoidCallback onClose;

  @override
  State<SelfMapView> createState() => _SelfMapViewState();
}

class _SelfMapViewState extends State<SelfMapView>
    with SingleTickerProviderStateMixin {
  late final AnimationController _entrance;
  String? _selected;

  @override
  void initState() {
    super.initState();
    // The entrance is the only animation here. The layout itself is fixed at
    // build time, so there is nothing to settle and nothing to wait for.
    _entrance = AnimationController(
      vsync: this,
      duration: const Duration(milliseconds: 700),
    )..forward();
  }

  @override
  void dispose() {
    _entrance.dispose();
    super.dispose();
  }

  void _onKey(KeyEvent event) {
    if (event is KeyDownEvent &&
        event.logicalKey == LogicalKeyboardKey.escape) {
      widget.onClose();
    }
  }

  @override
  Widget build(BuildContext context) {
    final SelfMapNode? selected =
        _selected == null ? null : widget.map.byId(_selected!);

    return KeyboardListener(
      focusNode: FocusNode()..requestFocus(),
      autofocus: true,
      onKeyEvent: _onKey,
      child: ColoredBox(
        color: widget.scheme.surface,
        child: Stack(
          children: <Widget>[
            Positioned.fill(
              child: AnimatedBuilder(
                animation: _entrance,
                builder: (BuildContext context, Widget? child) => CustomPaint(
                  painter: _SelfMapPainter(
                    map: widget.map,
                    scheme: widget.scheme,
                    progress: Curves.easeOutCubic.transform(_entrance.value),
                    selected: _selected,
                  ),
                ),
              ),
            ),
            Positioned.fill(child: _labels()),
            if (selected != null)
              Positioned(
                left: 32,
                bottom: 32,
                width: 420,
                child: _Card(node: selected, scheme: widget.scheme),
              ),
          ],
        ),
      ),
    );
  }

  /// Labels are real widgets rather than painted text: they have to be
  /// tappable and findable by a test, and a painted string is neither.
  Widget _labels() => LayoutBuilder(
        builder: (BuildContext context, BoxConstraints constraints) => Stack(
          children: <Widget>[
            for (final SelfMapNode n in widget.map.nodes)
              Positioned(
                left: n.x * constraints.maxWidth - 60,
                top: n.y * constraints.maxHeight - 10,
                width: 120,
                child: GestureDetector(
                  onTap: () => setState(
                      () => _selected = _selected == n.id ? null : n.id),
                  behavior: HitTestBehavior.opaque,
                  child: Text(
                    n.label,
                    textAlign: TextAlign.center,
                    style: TextStyle(
                      color: _selected == n.id
                          ? widget.scheme.highlight
                          : widget.scheme.ink,
                      fontSize: 13,
                      fontWeight: FontWeight.w500,
                    ),
                  ),
                ),
              ),
          ],
        ),
      );
}

class _Card extends StatelessWidget {
  const _Card({required this.node, required this.scheme});

  final SelfMapNode node;
  final Scheme scheme;

  @override
  Widget build(BuildContext context) => DecoratedBox(
        decoration: BoxDecoration(
          color: scheme.cardFill,
          border: Border.all(color: scheme.cardBorder),
          borderRadius: BorderRadius.circular(10),
        ),
        child: Padding(
          padding: const EdgeInsets.all(18),
          child: Column(
            crossAxisAlignment: CrossAxisAlignment.start,
            mainAxisSize: MainAxisSize.min,
            children: <Widget>[
              Text(node.id,
                  style: TextStyle(
                      color: scheme.highlight,
                      fontSize: 14,
                      fontWeight: FontWeight.w600)),
              const SizedBox(height: 4),
              Text('${node.language} · ${node.lines} lines',
                  style: TextStyle(color: scheme.inkDim, fontSize: 11)),
              const SizedBox(height: 10),
              Text(node.summary,
                  style: TextStyle(
                      color: scheme.ink, fontSize: 13, height: 1.45)),
            ],
          ),
        ),
      );
}

class _SelfMapPainter extends CustomPainter {
  _SelfMapPainter({
    required this.map,
    required this.scheme,
    required this.progress,
    required this.selected,
  });

  final SelfMap map;
  final Scheme scheme;
  final double progress;
  final String? selected;

  Offset _at(SelfMapNode n, Size size) =>
      Offset(n.x * size.width, n.y * size.height);

  @override
  void paint(Canvas canvas, Size size) {
    final Map<String, SelfMapNode> byId = <String, SelfMapNode>{
      for (final SelfMapNode n in map.nodes) n.id: n,
    };

    // Edges first, and they arrive first: the structure reads as connections
    // that then grow nodes, rather than dots that later sprout lines.
    final double edgeProgress = (progress / 0.6).clamp(0.0, 1.0);
    for (final SelfMapEdge e in map.edges) {
      final SelfMapNode? a = byId[e.from];
      final SelfMapNode? b = byId[e.to];
      if (a == null || b == null) continue;
      final bool touched = selected == e.from || selected == e.to;
      final Paint paint = Paint()
        ..color = (touched ? scheme.highlight : scheme.divider)
            .withValues(alpha: touched ? 0.9 : 0.35 * edgeProgress)
        ..strokeWidth = 0.6 + (e.weight / 12).clamp(0.0, 2.4)
        ..style = PaintingStyle.stroke;
      final Offset from = _at(a, size);
      canvas.drawLine(
          from, Offset.lerp(from, _at(b, size), edgeProgress)!, paint);
    }

    final double nodeProgress =
        ((progress - 0.35) / 0.65).clamp(0.0, 1.0);
    for (final SelfMapNode n in map.nodes) {
      // Area scales with size, so a 500-node subsystem is not 12 times the
      // width of a 40-node one.
      final double radius =
          (3.5 + 1.15 * (n.nodes.toDouble()).clamp(0, 900) / 40) * nodeProgress;
      canvas.drawCircle(
        _at(n, size),
        radius,
        Paint()
          ..color = n.id == selected ? scheme.highlight : scheme.accent
          ..style = PaintingStyle.fill,
      );
    }
  }

  @override
  bool shouldRepaint(_SelfMapPainter old) =>
      old.progress != progress || old.selected != selected;
}
```

- [ ] **Step 4: Run the tests and watch them pass**

Run: `cd frontend && flutter test test/self_map_test.dart`
Expected: PASS — all three tests.

If `withValues` is not available, this Flutter is older than 3.27: use `.withOpacity(...)` instead.

- [ ] **Step 5: Analyze**

Run: `cd frontend && flutter analyze`
Expected: `No issues found!`

- [ ] **Step 6: Commit**

```bash
git add frontend/lib/self_map.dart frontend/test/self_map_test.dart
git commit -m "feat(ui): render the self-map and narrate a tapped subsystem"
```

---

### Task 8: Drill into a subsystem's files

**Files:**
- Modify: `frontend/lib/self_map.dart`
- Modify: `frontend/test/self_map_test.dart`

**Interfaces:**
- Consumes: `SelfMapNode.files` from Task 5, `_Card` from Task 7.
- Produces: no new public names; `_Card` gains an `onDrill` callback and the view gains a `_drilled` field.

- [ ] **Step 1: Write the failing test**

Append to `frontend/test/self_map_test.dart`, inside `main()`:

```dart
  testWidgets('drilling in lists the files, and the breadcrumb comes back',
      (WidgetTester tester) async {
    await tester.pumpWidget(_host(map));
    await tester.pumpAndSettle();

    await tester.tap(find.text('worker'));
    await tester.pumpAndSettle();
    await tester.tap(find.text('2 files'));
    await tester.pumpAndSettle();

    expect(find.text('worker.go'), findsOneWidget);
    expect(find.text('automation.go'), findsOneWidget);

    await tester.tap(find.text('← back'));
    await tester.pumpAndSettle();
    expect(find.text('worker.go'), findsNothing);
    expect(find.text('worker'), findsOneWidget);
  });

  testWidgets('a subsystem with no file list cannot be drilled into',
      (WidgetTester tester) async {
    await tester.pumpWidget(_host(map));
    await tester.pumpAndSettle();
    await tester.tap(find.text('sys'));
    await tester.pumpAndSettle();
    expect(find.textContaining('files'), findsNothing);
  });
```

- [ ] **Step 2: Run the test and watch it fail**

Run: `cd frontend && flutter test test/self_map_test.dart`
Expected: FAIL — `Nothing found for 2 files`.

- [ ] **Step 3: Add drill state to the view**

In `_SelfMapViewState`, add beside `_selected`:

```dart
  bool _drilled = false;
```

In `build`, pass the callback and render the file list. Replace the `if (selected != null)` block with:

```dart
            if (selected != null)
              Positioned(
                left: 32,
                bottom: 32,
                width: 420,
                child: _drilled
                    ? _Files(
                        node: selected,
                        scheme: widget.scheme,
                        onBack: () => setState(() => _drilled = false),
                      )
                    : _Card(
                        node: selected,
                        scheme: widget.scheme,
                        onDrill: selected.files.isEmpty
                            ? null
                            : () => setState(() => _drilled = true),
                      ),
              ),
```

Make selecting a different node reset the drill, in the label's `onTap`:

```dart
                  onTap: () => setState(() {
                    _drilled = false;
                    _selected = _selected == n.id ? null : n.id;
                  }),
```

- [ ] **Step 4: Add the drill affordance and the file list**

Change `_Card`'s constructor and add the affordance:

```dart
class _Card extends StatelessWidget {
  const _Card({required this.node, required this.scheme, this.onDrill});

  final SelfMapNode node;
  final Scheme scheme;

  /// Null when there is nothing to drill into, so the affordance is absent
  /// rather than present and inert.
  final VoidCallback? onDrill;
```

and append to the `Column`'s children, after the summary `Text`:

```dart
              if (onDrill != null) ...<Widget>[
                const SizedBox(height: 12),
                GestureDetector(
                  onTap: onDrill,
                  behavior: HitTestBehavior.opaque,
                  child: Text('${node.files.length} files',
                      style: TextStyle(
                          color: scheme.accent,
                          fontSize: 12,
                          fontWeight: FontWeight.w600)),
                ),
              ],
```

Then add the file list widget at the end of the file:

```dart
class _Files extends StatelessWidget {
  const _Files({required this.node, required this.scheme, required this.onBack});

  final SelfMapNode node;
  final Scheme scheme;
  final VoidCallback onBack;

  @override
  Widget build(BuildContext context) => DecoratedBox(
        decoration: BoxDecoration(
          color: scheme.cardFill,
          border: Border.all(color: scheme.cardBorder),
          borderRadius: BorderRadius.circular(10),
        ),
        child: Padding(
          padding: const EdgeInsets.all(18),
          child: Column(
            crossAxisAlignment: CrossAxisAlignment.start,
            mainAxisSize: MainAxisSize.min,
            children: <Widget>[
              GestureDetector(
                onTap: onBack,
                behavior: HitTestBehavior.opaque,
                child: Text('← back',
                    style: TextStyle(color: scheme.accent, fontSize: 12)),
              ),
              const SizedBox(height: 10),
              Text(node.id,
                  style: TextStyle(
                      color: scheme.highlight,
                      fontSize: 14,
                      fontWeight: FontWeight.w600)),
              const SizedBox(height: 10),
              for (final SelfMapFile f in node.files)
                Padding(
                  padding: const EdgeInsets.only(bottom: 4),
                  child: Row(
                    mainAxisAlignment: MainAxisAlignment.spaceBetween,
                    children: <Widget>[
                      Text(f.name,
                          style: TextStyle(color: scheme.ink, fontSize: 12)),
                      Text('${f.lines}',
                          style:
                              TextStyle(color: scheme.inkDim, fontSize: 11)),
                    ],
                  ),
                ),
            ],
          ),
        ),
      );
}
```

- [ ] **Step 5: Run the tests and watch them pass**

Run: `cd frontend && flutter test test/self_map_test.dart`
Expected: PASS — all five tests.

- [ ] **Step 6: Analyze and commit**

```bash
cd frontend && flutter analyze
git add frontend/lib/self_map.dart frontend/test/self_map_test.dart
git commit -m "feat(ui): drill from a subsystem into its files"
```

---

### Task 9: Ask it a question and light the path

**Files:**
- Modify: `frontend/lib/self_map.dart`
- Modify: `frontend/test/self_map_test.dart`

**Interfaces:**
- Consumes: `SelfMap.resolve` and `SelfMap.pathBetween` from Task 5.
- Produces: no new public names; the painter gains a `path` field.

- [ ] **Step 1: Write the failing test**

Append to `frontend/test/self_map_test.dart`, inside `main()`:

```dart
  testWidgets('asking about two subsystems reports the path it found',
      (WidgetTester tester) async {
    await tester.pumpWidget(_host(map));
    await tester.pumpAndSettle();

    await tester.enterText(find.byType(TextField), 'how does worker reach sys');
    await tester.testTextInput.receiveAction(TextInputAction.done);
    await tester.pumpAndSettle();

    expect(find.text('worker → sys'), findsOneWidget);
  });

  testWidgets('asking about nothing it knows says so rather than guessing',
      (WidgetTester tester) async {
    await tester.pumpWidget(_host(map));
    await tester.pumpAndSettle();

    await tester.enterText(find.byType(TextField), 'what about the weather');
    await tester.testTextInput.receiveAction(TextInputAction.done);
    await tester.pumpAndSettle();

    expect(find.text('nothing here by that name'), findsOneWidget);
  });
```

- [ ] **Step 2: Run the test and watch it fail**

Run: `cd frontend && flutter test test/self_map_test.dart`
Expected: FAIL — no `TextField` in the tree.

- [ ] **Step 3: Add the search box and the answer line**

In `_SelfMapViewState`, add fields:

```dart
  final TextEditingController _query = TextEditingController();
  List<String> _path = <String>[];
  String _answer = '';
```

Dispose it:

```dart
  @override
  void dispose() {
    _query.dispose();
    _entrance.dispose();
    super.dispose();
  }
```

Add the handler. All three outcomes are spelled out, because a search box that does something surprising on a near-miss is worse than one that does nothing:

```dart
  void _ask(String question) {
    final List<String> named = widget.map.resolve(question);
    setState(() {
      _drilled = false;
      if (named.isEmpty) {
        _path = <String>[];
        _selected = null;
        _answer = 'nothing here by that name';
        return;
      }
      if (named.length == 1) {
        _path = <String>[];
        _selected = named.first;
        _answer = widget.map.byId(named.first)!.label;
        return;
      }
      final List<String> found =
          widget.map.pathBetween(named[0], named[1]);
      _path = found;
      _selected = null;
      _answer = found.isEmpty
          ? 'no path between them'
          : found
              .map((String id) => widget.map.byId(id)!.label)
              .join(' → ');
    });
  }
```

Add the box and the answer to the `Stack`'s children, after `Positioned.fill(child: _labels())`:

```dart
            Positioned(
              top: 24,
              right: 32,
              width: 360,
              child: Column(
                crossAxisAlignment: CrossAxisAlignment.end,
                children: <Widget>[
                  TextField(
                    controller: _query,
                    onSubmitted: _ask,
                    style: TextStyle(color: widget.scheme.ink, fontSize: 13),
                    decoration: InputDecoration(
                      hintText: 'how does worker reach sys',
                      hintStyle: TextStyle(
                          color: widget.scheme.placeholder, fontSize: 13),
                      isDense: true,
                      enabledBorder: UnderlineInputBorder(
                        borderSide: BorderSide(color: widget.scheme.divider),
                      ),
                      focusedBorder: UnderlineInputBorder(
                        borderSide: BorderSide(color: widget.scheme.accent),
                      ),
                    ),
                  ),
                  if (_answer.isNotEmpty) ...<Widget>[
                    const SizedBox(height: 8),
                    Text(_answer,
                        style: TextStyle(
                            color: widget.scheme.inkDim, fontSize: 12)),
                  ],
                ],
              ),
            ),
```

Pass the path to the painter: add `path: _path,` to the `_SelfMapPainter(...)` call.

- [ ] **Step 4: Light the path in the painter**

Add the field and constructor parameter:

```dart
  final List<String> path;
```

```dart
    required this.path,
```

In `paint`, before the edge loop:

```dart
    final Set<String> onPath = <String>{
      for (int i = 0; i + 1 < path.length; i++) '${path[i]}|${path[i + 1]}',
      for (int i = 0; i + 1 < path.length; i++) '${path[i + 1]}|${path[i]}',
    };
```

and change the `touched` line to:

```dart
      final bool touched = selected == e.from ||
          selected == e.to ||
          onPath.contains('${e.from}|${e.to}');
```

Update `shouldRepaint`:

```dart
  @override
  bool shouldRepaint(_SelfMapPainter old) =>
      old.progress != progress ||
      old.selected != selected ||
      old.path.length != path.length ||
      old.path.join() != path.join();
```

- [ ] **Step 5: Run the tests and watch them pass**

Run: `cd frontend && flutter test test/self_map_test.dart`
Expected: PASS — all seven tests.

- [ ] **Step 6: Analyze and commit**

```bash
cd frontend && flutter analyze
git add frontend/lib/self_map.dart frontend/test/self_map_test.dart
git commit -m "feat(ui): ask the map a question, light the real path"
```

---

### Task 10: Open it from the skills grid

**Files:**
- Modify: `frontend/lib/skills.dart`
- Modify: `frontend/lib/app_shell.dart`
- Modify: `frontend/test/app_shell_test.dart`

**Interfaces:**
- Consumes: `SelfMapView` (Task 7), `SelfMap.load()` (Task 5), `AppMode.hud` (Task 6).
- Produces: the finished feature.

- [ ] **Step 1: Write the failing test**

Append to `frontend/test/app_shell_test.dart`, inside `main()`. Open the skills
panel the same way the existing tests in that file already do — read
`the skills panel cannot be opened mid-task` and copy its gesture rather than
assuming an icon:

```dart
  testWidgets('the architecture card opens the HUD and escape closes it',
      (WidgetTester tester) async {
    await tester.pumpWidget(const AetherApp());
    await tester.pumpAndSettle();

    // <copy the panel-opening gesture from the existing test here>
    await tester.tap(find.text('Architecture'));
    await tester.pumpAndSettle();

    expect(find.byType(SelfMapView), findsOneWidget);

    await tester.sendKeyEvent(LogicalKeyboardKey.escape);
    await tester.pumpAndSettle();
    expect(find.byType(SelfMapView), findsNothing);
  });
```

- [ ] **Step 2: Run the test and watch it fail**

Run: `cd frontend && flutter test test/app_shell_test.dart`
Expected: FAIL — `Nothing found for 'Architecture'`.

- [ ] **Step 3: Give Skill a way to mean "open a view"**

Every card today is a sentence fragment dropped into the bar. This one is not,
and an empty `prefill` would submit an empty task rather than do nothing — so
the difference is a field rather than a special case on the empty string.

In `frontend/lib/skills.dart`, add to the `Skill` constructor and class:

```dart
  const Skill({
    required this.icon,
    required this.title,
    required this.description,
    required this.prefill,
    this.opensSelfMap = false,
  });
```

```dart
  /// Opens the architecture map instead of prefilling the bar.
  ///
  /// The one card that is not a verb the backend routes on. Without this the
  /// shell would have to recognise it by title, and a renamed card would
  /// silently start submitting an empty task.
  final bool opensSelfMap;
```

- [ ] **Step 4: Add the card**

Append to the `kSkills` list in `frontend/lib/skills.dart`:

```dart
  Skill(
    icon: Icons.hub_outlined,
    title: 'Architecture',
    description: 'What Aether is made of, and what reaches what.',
    prefill: '',
    opensSelfMap: true,
  ),
```

- [ ] **Step 5: Wire it into the shell**

In `frontend/lib/app_shell.dart`, add the import and a field beside `_scheme`:

```dart
import 'self_map.dart';
import 'self_map_data.dart';
```

```dart
  SelfMap? _selfMap;
```

Replace `_pick` (line 150) with:

```dart
  void _pick(Skill skill) {
    if (skill.opensSelfMap) {
      unawaited(_openSelfMap());
      return;
    }
    _setMode(AppMode.floating);
    _bar.currentState?.applyPrefill(skill.prefill);
  }

  /// Loaded on demand and kept.
  ///
  /// Reading a 30KB asset once is not worth a splash screen, and reading it on
  /// every open is not worth the frame it costs.
  Future<void> _openSelfMap() async {
    _selfMap ??= await SelfMap.load();
    if (!mounted) return;
    _setMode(AppMode.hud);
  }
```

In `build`, where the skills panel is rendered with `scheme: _scheme` and
`onPick: _pick` (around line 209), wrap that child so the HUD takes its place
in `hud` mode:

```dart
                  _mode == AppMode.hud && _selfMap != null
                      ? SelfMapView(
                          map: _selfMap!,
                          scheme: _scheme,
                          onClose: () => _setMode(AppMode.floating),
                        )
                      : SkillsGrid(
                          scheme: _scheme,
                          onPick: _pick,
                        ),
```

Keep whatever other arguments `SkillsGrid` already receives — read the existing
call and preserve it exactly, changing only that it is now one branch of a
conditional.

- [ ] **Step 6: Run the whole Flutter suite**

Run: `cd frontend && flutter test && flutter analyze`
Expected: all tests pass — the new one plus the 20 that already existed — and `No issues found!`.

- [ ] **Step 7: Build and look at it**

Run: `cd frontend && flutter build macos --debug`
Expected: `✓ Built build/macos/Build/Products/Debug/aether_ui.app`

Then run `./run.sh all` from the repository root, open the skills panel, and pick Architecture. Check by eye: the map fills the screen, labels do not overlap, a tap shows real prose, and Escape returns to the bar.

- [ ] **Step 8: Commit**

```bash
git add frontend/lib/skills.dart frontend/lib/app_shell.dart frontend/test/app_shell_test.dart
git commit -m "feat(ui): open the architecture HUD from the skills panel"
```

---

## Final verification

- [ ] **Run every gate, as CI does**

```bash
cd backend && gofmt -l . && go vet ./... && staticcheck ./... && go test ./... && go test -race ./...
cd ../rust && cargo fmt --check && cargo clippy --all-targets -- -D warnings && cargo test
cd ../python && python -m pytest -q && python -m aether_train.check
cd ../frontend && flutter analyze && flutter test && flutter build macos --debug
```

Expected: every one clean. Nothing in this plan touches Rust or Python, so those two are regression checks.

- [ ] **Confirm the constraints held**

```bash
git diff --stat main -- backend/protocol/   # expected: empty, no protocol change
grep -c "dependencies:" frontend/pubspec.yaml  # unchanged count
```
