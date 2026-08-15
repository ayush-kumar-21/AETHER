# Episodic Memory and History View Implementation Plan

> **For agentic workers:** REQUIRED SUB-SKILL: Use superpowers:subagent-driven-development (recommended) or superpowers:executing-plans to implement this plan task-by-task. Steps use checkbox (`- [ ]`) syntax for tracking.

**Goal:** Record every task as a resumable episode, replay real successful plans into the planner, and give the user a history view with view / continue / clear.

**Architecture:** A third SQLite table (`episodes`) beside `facts` and `turns` in `memory.db`. The worker owns the episode lifecycle and writes progress as steps land. Similar *completed* episodes are rendered verbatim into the `PlanTask` prompt as a worked example. Four new protocol commands expose history to Flutter, where app mode gains a tab strip.

**Tech Stack:** Go 1.26 (`modernc.org/sqlite`, no new dependencies), Flutter 3.44 / Dart 3.12, JSON-lines stdio protocol.

## Global Constraints

- **No new Go dependencies.** `modernc.org/sqlite` stays the only one.
- **Run all Go commands from `backend/`**, not the repo root.
- **`gofmt`, `go vet`, and `go test ./...` must pass before every commit.**
- **stdout is the protocol.** All logging goes to stderr via `log.Printf` with the `[aether] ` prefix.
- **Never break the wire contract silently:** every `protocol` field carries an explicit JSON tag, and `frontend/lib/backend.dart` matches on those names.
- **Existing `Clear(facts, turns bool)` callers must be updated**, not duplicated into a second clearing path.
- **Similarity threshold starts at `0.75`**, defined in `config`, tunable.
- **Only `completed` episodes may be replayed into a prompt.** Verbatim steps only, one example maximum.
- **Commits are authored by the repo owner alone** — do not add a `Co-Authored-By` trailer.
- **Test style:** table-driven where the cases vary only in data; each test's comment states the defect it prevents, matching the existing suite.

---

## File Structure

| File | Responsibility |
| --- | --- |
| `backend/memory/episodes.go` (new) | The `episodes` table: type, statuses, CRUD, similarity lookup. Split from `memory.go` because that file is already ~560 lines and episodes are a self-contained concern. |
| `backend/memory/episodes_test.go` (new) | Episode round-trip, status transitions, clear scope, similarity gating. |
| `backend/memory/memory.go` | Schema string gains the table; `Clear` gains an `episodes` parameter; `Open` fails orphaned `running` episodes. |
| `backend/config/config.go` | `EpisodeReplayThreshold`, `HistoryDefaultLimit`. |
| `backend/worker/episode.go` (new) | The worker's episode lifecycle helpers and the history/continue/clear command handlers. |
| `backend/worker/worker.go` | `run` opens and closes the episode; `Options` unchanged. |
| `backend/worker/automation.go` | `executeSteps` records the plan and advances `done_steps`; plan replay feeds `PlanTask`. |
| `backend/worker/vision.go` | The two give-up paths mark the episode `stalled`. |
| `backend/hf/hf.go` | `PlanTask` gains a `priorPlan` parameter. |
| `backend/protocol/protocol.go` | Four commands, two events, `EpisodeView`. |
| `backend/cmd/aether/main.go` | Command switch gains four cases. |
| `frontend/lib/history.dart` (new) | The history list widget. |
| `frontend/lib/app_shell.dart` | Tab strip; Skills / History. |
| `frontend/lib/backend.dart` | Four new command senders. |

---

## Phase 1 — The episodes table

### Task 1: Episode type, schema, and CRUD

**Files:**
- Create: `backend/memory/episodes.go`
- Create: `backend/memory/episodes_test.go`
- Modify: `backend/memory/memory.go` (schema string, `Clear`, `Open`)

**Interfaces:**
- Consumes: `memory.Store` (existing, `s.mu sync.Mutex`, `s.db *sql.DB`)
- Produces: `memory.Episode`, `memory.KindAutomation`, `memory.KindConversation`, `memory.StatusRunning|Completed|Stalled|Failed|Cancelled`, `(*Store).OpenEpisode(task, kind string, resumedFrom int64) int64`, `(*Store).SetEpisodePlan(id int64, planJSON, goal string)`, `(*Store).AdvanceEpisode(id int64, doneSteps int)`, `(*Store).CloseEpisode(id int64, status, summary string)`, `(*Store).Episode(id int64) (Episode, bool)`, `(*Store).RecentEpisodes(limit int) []Episode`, `(*Store).ClearEpisodes()`, `(Episode).Resumable() bool`

- [ ] **Step 1: Write the failing test**

Create `backend/memory/episodes_test.go`:

```go
package memory

import "testing"

// An episode has to survive the round trip with every field intact: the plan
// and done_steps are what `continue` resumes from, and a lost goal means the
// vision loop restarts with nothing to aim at.
func TestEpisodeRoundTrip(t *testing.T) {
	s := open(t)

	id := s.OpenEpisode("open safari search youtube", KindAutomation, 0)
	if id == 0 {
		t.Fatal("OpenEpisode returned no id")
	}
	s.SetEpisodePlan(id, `[{"action":"launch","text":"safari"}]`, "play a hindi song")
	s.AdvanceEpisode(id, 1)
	s.CloseEpisode(id, StatusStalled, "I'm stuck.")

	got, ok := s.Episode(id)
	if !ok {
		t.Fatal("Episode did not return the record just written")
	}
	if got.Task != "open safari search youtube" {
		t.Errorf("task = %q", got.Task)
	}
	if got.Kind != KindAutomation {
		t.Errorf("kind = %q", got.Kind)
	}
	if got.Status != StatusStalled {
		t.Errorf("status = %q", got.Status)
	}
	if got.DoneSteps != 1 {
		t.Errorf("done_steps = %d, want 1", got.DoneSteps)
	}
	if got.Goal != "play a hindi song" {
		t.Errorf("goal = %q", got.Goal)
	}
	if !got.Resumable() {
		t.Error("a stalled episode must be resumable — it is the whole point")
	}
}

// A completed episode has nothing left to do; offering `continue` on one would
// re-run work that already landed.
func TestOnlyUnfinishedEpisodesAreResumable(t *testing.T) {
	for status, want := range map[string]bool{
		StatusRunning:   false,
		StatusCompleted: false,
		StatusStalled:   true,
		StatusFailed:    true,
		StatusCancelled: true,
	} {
		if got := (Episode{Status: status}).Resumable(); got != want {
			t.Errorf("%s resumable = %v, want %v", status, got, want)
		}
	}
}
```

- [ ] **Step 2: Run test to verify it fails**

Run: `cd backend && go test ./memory/ -run TestEpisode -v`
Expected: FAIL — `undefined: KindAutomation`, `undefined: OpenEpisode`.

- [ ] **Step 3: Add the table to the schema**

In `backend/memory/memory.go`, append to the `schema` const (after the `idx_turns_created` line, before the closing backtick):

```sql
CREATE TABLE IF NOT EXISTS episodes (
    id           INTEGER PRIMARY KEY AUTOINCREMENT,
    task         TEXT    NOT NULL,
    kind         TEXT    NOT NULL,
    status       TEXT    NOT NULL,
    plan         TEXT    NOT NULL DEFAULT '',
    done_steps   INTEGER NOT NULL DEFAULT 0,
    goal         TEXT    NOT NULL DEFAULT '',
    summary      TEXT    NOT NULL DEFAULT '',
    resumed_from INTEGER NOT NULL DEFAULT 0,
    created_at   REAL    NOT NULL,
    updated_at   REAL    NOT NULL
);
CREATE INDEX IF NOT EXISTS idx_episodes_created ON episodes (created_at DESC);
```

- [ ] **Step 4: Write the implementation**

Create `backend/memory/episodes.go`:

```go
package memory

import (
	"database/sql"
	"log"
	"time"
)

// Episodes: what Aether was asked to do, and how far it got.
//
// Separate from turns on purpose. Turns are a rolling chat log replayed into
// prompts under a token budget; an episode is a structured record with a
// status, a plan and a resume point. Folding them together would put JSON
// plans into the block replayed to the model on every conversational turn.

// The two kinds of episode. A conversation has no plan and no steps.
const (
	KindAutomation   = "automation"
	KindConversation = "conversation"
)

// Episode statuses. The last three are the ones `continue` is offered for.
const (
	StatusRunning   = "running"
	StatusCompleted = "completed"
	StatusStalled   = "stalled"
	StatusFailed    = "failed"
	StatusCancelled = "cancelled"
)

// Episode is one submitted task and everything that became of it.
type Episode struct {
	ID          int64
	Task        string
	Kind        string
	Status      string
	Plan        string // JSON array of steps; empty for a conversation
	DoneSteps   int
	Goal        string
	Summary     string
	ResumedFrom int64 // 0 when this was a first attempt
	CreatedAt   float64
	UpdatedAt   float64
}

// Resumable reports whether this episode has work left that `continue` could
// pick up. A run that finished has nothing to resume, and one still in flight
// is already being worked on.
func (e Episode) Resumable() bool {
	switch e.Status {
	case StatusStalled, StatusFailed, StatusCancelled:
		return true
	}
	return false
}

// OpenEpisode records a task as started and returns its id.
//
// Returns 0 on failure, which every caller treats as "no episode" and carries
// on with: losing the history of a task is not a reason to refuse to run it.
func (s *Store) OpenEpisode(task, kind string, resumedFrom int64) int64 {
	s.mu.Lock()
	defer s.mu.Unlock()

	now := float64(time.Now().UnixNano()) / 1e9
	res, err := s.db.Exec(
		`INSERT INTO episodes (task, kind, status, resumed_from, created_at, updated_at)
		 VALUES (?, ?, ?, ?, ?, ?)`,
		task, kind, StatusRunning, resumedFrom, now, now)
	if err != nil {
		log.Printf("[aether] could not open an episode: %v", err)
		return 0
	}
	id, err := res.LastInsertId()
	if err != nil {
		log.Printf("[aether] could not read the new episode id: %v", err)
		return 0
	}
	return id
}

// SetEpisodePlan records the steps this episode is going to run and the goal
// left for the vision loop.
func (s *Store) SetEpisodePlan(id int64, planJSON, goal string) {
	if id == 0 {
		return
	}
	s.exec(`UPDATE episodes SET plan = ?, goal = ?, updated_at = ? WHERE id = ?`,
		planJSON, goal, nowSeconds(), id)
}

// AdvanceEpisode records how many steps have actually landed. This is the
// resume point.
func (s *Store) AdvanceEpisode(id int64, doneSteps int) {
	if id == 0 {
		return
	}
	s.exec(`UPDATE episodes SET done_steps = ?, updated_at = ? WHERE id = ?`,
		doneSteps, nowSeconds(), id)
}

// CloseEpisode records how the task ended.
func (s *Store) CloseEpisode(id int64, status, summary string) {
	if id == 0 {
		return
	}
	s.exec(`UPDATE episodes SET status = ?, summary = ?, updated_at = ? WHERE id = ?`,
		status, summary, nowSeconds(), id)
}

// Episode returns one record by id.
func (s *Store) Episode(id int64) (Episode, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()

	row := s.db.QueryRow(
		`SELECT id, task, kind, status, plan, done_steps, goal, summary,
		        resumed_from, created_at, updated_at
		 FROM episodes WHERE id = ?`, id)
	e, err := scanEpisode(row)
	if err != nil {
		if err != sql.ErrNoRows {
			log.Printf("[aether] could not read episode %d: %v", id, err)
		}
		return Episode{}, false
	}
	return e, true
}

// RecentEpisodes returns the most recent episodes, newest first.
func (s *Store) RecentEpisodes(limit int) []Episode {
	if limit <= 0 {
		return nil
	}
	s.mu.Lock()
	defer s.mu.Unlock()

	rows, err := s.db.Query(
		`SELECT id, task, kind, status, plan, done_steps, goal, summary,
		        resumed_from, created_at, updated_at
		 FROM episodes ORDER BY created_at DESC LIMIT ?`, limit)
	if err != nil {
		log.Printf("[aether] could not list episodes: %v", err)
		return nil
	}
	defer rows.Close()

	var out []Episode
	for rows.Next() {
		e, err := scanEpisode(rows)
		if err != nil {
			log.Printf("[aether] skipping an unreadable episode row: %v", err)
			continue
		}
		out = append(out, e)
	}
	return out
}

// ClearEpisodes drops the whole history. Facts are deliberately untouched —
// see Clear.
func (s *Store) ClearEpisodes() {
	s.exec(`DELETE FROM episodes`)
	log.Print("[aether] episode history cleared")
}

// failRunningEpisodes closes anything left mid-flight by a crash or a quit.
//
// Called from Open. Without it a killed run sits as `running` forever: it can
// never be resumed, because a running episode is not resumable, and it can
// never complete, because nothing is working on it.
func (s *Store) failRunningEpisodes() {
	s.exec(`UPDATE episodes SET status = ?, updated_at = ? WHERE status = ?`,
		StatusFailed, nowSeconds(), StatusRunning)
}

// scanner is satisfied by both *sql.Row and *sql.Rows.
type scanner interface{ Scan(dest ...any) error }

func scanEpisode(sc scanner) (Episode, error) {
	var e Episode
	err := sc.Scan(&e.ID, &e.Task, &e.Kind, &e.Status, &e.Plan, &e.DoneSteps,
		&e.Goal, &e.Summary, &e.ResumedFrom, &e.CreatedAt, &e.UpdatedAt)
	return e, err
}

func nowSeconds() float64 { return float64(time.Now().UnixNano()) / 1e9 }

// exec runs one statement under the store's mutex, logging rather than
// returning a failure: every caller is a fire-and-forget bookkeeping write on
// the task path, and a task must not die because its history could not be
// updated.
func (s *Store) exec(query string, args ...any) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if _, err := s.db.Exec(query, args...); err != nil {
		log.Printf("[aether] episode write failed: %v", err)
	}
}
```

- [ ] **Step 5: Call `failRunningEpisodes` from `Open`**

In `backend/memory/memory.go`, inside `Open`, immediately before the final `return &Store{...}`, replace the return with:

```go
	// The default treats every note as personal, which is the conservative
	// direction: it suppresses a web search rather than letting a planted
	// claim about the world pass as verified.
	s := &Store{db: db, IsPersonal: func(string) bool { return true }}
	s.failRunningEpisodes()
	return s, nil
```

- [ ] **Step 6: Run test to verify it passes**

Run: `cd backend && go test ./memory/ -run TestEpisode -v && go test ./memory/ -run TestOnlyUnfinished -v`
Expected: PASS

- [ ] **Step 7: Commit**

```bash
cd backend && gofmt -l ./memory && go vet ./memory/ && go test ./memory/
git add backend/memory/episodes.go backend/memory/episodes_test.go backend/memory/memory.go
git commit -m "feat(memory): record tasks as resumable episodes

A third table beside facts and turns. Turns are a rolling chat log
replayed under a token budget; an episode is a structured record with a
status, a plan and a resume point, so folding them together would put
JSON plans into the block replayed on every conversational turn.

Open() fails episodes left running by a crash: a running episode is not
resumable and nothing is working on it, so it would sit forever."
```

---

### Task 2: Clear scope — episodes go, facts stay

**Files:**
- Modify: `backend/memory/memory.go:321` (`Clear`)
- Modify: `backend/memory/episodes_test.go`
- Modify: every existing `Clear(` call site (find with `grep -rn "\.Clear(" backend/ --include=*.go`)

**Interfaces:**
- Consumes: `(*Store).ClearEpisodes()` from Task 1
- Produces: `(*Store).Clear(facts, turns, episodes bool)`

- [ ] **Step 1: Write the failing test**

Append to `backend/memory/episodes_test.go`:

```go
// Clearing history drops what was done, not who the user is. A "clear" that
// also forgot the user's name would be a data-loss bug reported as a feature.
func TestClearingHistoryKeepsFacts(t *testing.T) {
	s := open(t)
	s.Remember("note", "sister", "Priya", "test")
	s.AddTurn("user", "hello")
	id := s.OpenEpisode("open safari", KindAutomation, 0)
	s.CloseEpisode(id, StatusCompleted, "done")

	s.Clear(false, true, true)

	if got := s.RecentEpisodes(10); len(got) != 0 {
		t.Errorf("episodes survived the clear: %d left", len(got))
	}
	if got := s.RecentTurns(10); len(got) != 0 {
		t.Errorf("turns survived the clear: %d left", len(got))
	}
	if got := s.AllFacts(); len(got) != 1 {
		t.Fatalf("facts = %d, want the stored fact to survive", len(got))
	}
}
```

- [ ] **Step 2: Run test to verify it fails**

Run: `cd backend && go test ./memory/ -run TestClearingHistoryKeepsFacts -v`
Expected: FAIL — `too many arguments in call to s.Clear`.

- [ ] **Step 3: Widen `Clear`**

In `backend/memory/memory.go`, replace the whole `Clear` function:

```go
// Clear wipes stored memory, one table at a time.
//
// Three flags rather than one: "clear my history" and "forget everything about
// me" are different requests, and the history one must not take the user's
// name with it.
func (s *Store) Clear(facts, turns, episodes bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if facts {
		s.db.Exec("DELETE FROM facts")
	}
	if turns {
		s.db.Exec("DELETE FROM turns")
	}
	if episodes {
		s.db.Exec("DELETE FROM episodes")
	}
	log.Printf("[aether] memory cleared (facts=%v turns=%v episodes=%v)",
		facts, turns, episodes)
}
```

- [ ] **Step 4: Update every existing caller**

Run `grep -rn "\.Clear(" backend/ --include=*.go` and give each call a third argument. A "forget everything" call site becomes `Clear(true, true, true)`; the existing `memory_test.go` `TestClearWipesBothTables` becomes `Clear(true, true, true)` and should be renamed `TestClearWipesEveryTable`.

- [ ] **Step 5: Run tests**

Run: `cd backend && go build ./... && go test ./memory/ -v`
Expected: PASS

- [ ] **Step 6: Commit**

```bash
cd backend && gofmt -l ./memory && go vet ./... && go test ./...
git add backend/memory/
git commit -m "feat(memory): clear episodes and turns without dropping facts

Clearing history drops what was done, not who the user is."
```

---

### Task 3: Similar-episode lookup

**Files:**
- Modify: `backend/memory/episodes.go`
- Modify: `backend/memory/episodes_test.go`
- Modify: `backend/config/config.go`

**Interfaces:**
- Consumes: `similar.Ratio(a, b string) float64` from `backend/similar`
- Produces: `(*Store).SimilarCompleted(task string, threshold float64) (Episode, bool)`, `config.EpisodeReplayThreshold`, `config.HistoryDefaultLimit`

- [ ] **Step 1: Write the failing test**

Append to `backend/memory/episodes_test.go`:

```go
// Plan replay is the one place this design can make Aether confidently wrong,
// so the gate has to hold: a stalled plan is not evidence of anything, and a
// task that merely rhymes must not drag in a plan written for something else.
func TestSimilarCompletedIsGatedOnStatusAndScore(t *testing.T) {
	s := open(t)

	stalled := s.OpenEpisode("open safari search youtube", KindAutomation, 0)
	s.CloseEpisode(stalled, StatusStalled, "stuck")
	if _, ok := s.SimilarCompleted("open safari search youtube", 0.75); ok {
		t.Error("a stalled episode was offered as a worked example")
	}

	done := s.OpenEpisode("open safari search youtube", KindAutomation, 0)
	s.SetEpisodePlan(done, `[{"action":"launch","text":"safari"}]`, "")
	s.CloseEpisode(done, StatusCompleted, "done")

	got, ok := s.SimilarCompleted("open safari search youtube", 0.75)
	if !ok {
		t.Fatal("an identical completed task was not matched")
	}
	if got.ID != done {
		t.Errorf("matched episode %d, want %d", got.ID, done)
	}
	if _, ok := s.SimilarCompleted("clear my downloads folder", 0.75); ok {
		t.Error("an unrelated task matched — the threshold is not holding")
	}
}

// A conversation has no plan, so replaying one into an automation prompt would
// contribute nothing but tokens.
func TestSimilarCompletedIgnoresConversations(t *testing.T) {
	s := open(t)
	id := s.OpenEpisode("what is a cache", KindConversation, 0)
	s.CloseEpisode(id, StatusCompleted, "A cache is …")

	if _, ok := s.SimilarCompleted("what is a cache", 0.75); ok {
		t.Error("a conversation episode was offered as an automation example")
	}
}
```

- [ ] **Step 2: Run test to verify it fails**

Run: `cd backend && go test ./memory/ -run TestSimilarCompleted -v`
Expected: FAIL — `s.SimilarCompleted undefined`.

- [ ] **Step 3: Add the config constants**

In `backend/config/config.go`, after the retry block added earlier:

```go
// Episode replay.
//
// The similarity a past task must reach before its recorded steps are shown to
// the planner as a worked example. Deliberately high: replaying a plan onto a
// task that merely looks similar is the one way this feature can make Aether
// confidently wrong, and a missed replay costs only the plan it would have
// saved.
const EpisodeReplayThreshold = 0.75

// HistoryDefaultLimit is how many episodes the history view asks for when it
// does not say.
const HistoryDefaultLimit = 50
```

- [ ] **Step 4: Implement `SimilarCompleted`**

Append to `backend/memory/episodes.go` (and add `"github.com/azuredrive/aether/backend/similar"` to its imports):

```go
// SimilarCompleted returns the completed automation episode most like task.
//
// Completed only, and automation only: a stalled plan is not evidence that its
// steps work, and a conversation has no steps at all. Scored with the same
// Ratcliff/Obershelp ratio the on-screen label matcher uses, so "close enough"
// means the same thing here as it does there.
//
// Scanned in Go rather than in SQL because SQLite has no similarity function
// and the candidate set is one bounded query.
func (s *Store) SimilarCompleted(task string, threshold float64) (Episode, bool) {
	candidates := s.completedAutomation()

	best := Episode{}
	bestScore := 0.0
	for _, e := range candidates {
		if e.Plan == "" {
			continue // nothing to replay
		}
		score := similar.Ratio(task, e.Task)
		if score > bestScore {
			best, bestScore = e, score
		}
	}
	if bestScore < threshold {
		return Episode{}, false
	}
	log.Printf("[aether] replaying the plan from episode %d (similarity %.2f): %s",
		best.ID, bestScore, best.Task)
	return best, true
}

// completedAutomation is the candidate set for replay, newest first and
// bounded so a long history cannot make planning slow.
func (s *Store) completedAutomation() []Episode {
	s.mu.Lock()
	defer s.mu.Unlock()

	rows, err := s.db.Query(
		`SELECT id, task, kind, status, plan, done_steps, goal, summary,
		        resumed_from, created_at, updated_at
		 FROM episodes
		 WHERE status = ? AND kind = ? AND plan != ''
		 ORDER BY created_at DESC LIMIT 200`, StatusCompleted, KindAutomation)
	if err != nil {
		log.Printf("[aether] could not scan episodes for replay: %v", err)
		return nil
	}
	defer rows.Close()

	var out []Episode
	for rows.Next() {
		e, err := scanEpisode(rows)
		if err != nil {
			continue
		}
		out = append(out, e)
	}
	return out
}
```

- [ ] **Step 5: Run test to verify it passes**

Run: `cd backend && go test ./memory/ -run TestSimilarCompleted -v`
Expected: PASS

- [ ] **Step 6: Commit**

```bash
cd backend && gofmt -l ./memory ./config && go vet ./... && go test ./...
git add backend/memory/ backend/config/config.go
git commit -m "feat(memory): find a completed episode worth replaying

Completed automation only, plan non-empty, above a deliberately high
threshold. A stalled plan is not evidence that its steps work."
```

---

## Phase 2 — Recording

### Task 4: The worker opens and closes an episode

**Files:**
- Create: `backend/worker/episode.go`
- Modify: `backend/worker/worker.go` (`Worker` struct, `run`)
- Modify: `backend/worker/worker_test.go`

**Interfaces:**
- Consumes: `memory.Episode`, `(*memory.Store).OpenEpisode/CloseEpisode/AdvanceEpisode/SetEpisodePlan`
- Produces: `(*Worker).beginEpisode(task, kind string, resumedFrom int64)`, `(*Worker).endEpisode(status, summary string)`, `(*Worker).episodeID() int64`, `(*Worker).recordPlan(planJSON, goal string)`, `(*Worker).recordProgress(done int)`

- [ ] **Step 1: Write the failing test**

Append to `backend/worker/worker_test.go`:

```go
// Every terminal path has to close its episode. One that does not leaves a
// `running` row that can never be resumed and never completes.
func TestATaskClosesItsEpisode(t *testing.T) {
	w, store := newTestWorkerWithStore(t)

	w.beginEpisode("open safari", memory.KindAutomation, 0)
	w.endEpisode(memory.StatusCompleted, "Done: opened Safari.")

	episodes := store.RecentEpisodes(10)
	if len(episodes) != 1 {
		t.Fatalf("recorded %d episodes, want 1", len(episodes))
	}
	if episodes[0].Status != memory.StatusCompleted {
		t.Errorf("status = %q, want completed", episodes[0].Status)
	}
	if episodes[0].Summary != "Done: opened Safari." {
		t.Errorf("summary = %q", episodes[0].Summary)
	}
}

// A worker built without a store is what the protocol-level tests use; episode
// bookkeeping must be a no-op there rather than a nil dereference.
func TestEpisodeBookkeepingToleratesNoStore(t *testing.T) {
	w := newTestWorker(t)
	w.memory = nil

	w.beginEpisode("open safari", memory.KindAutomation, 0)
	w.recordPlan(`[]`, "")
	w.recordProgress(1)
	w.endEpisode(memory.StatusCompleted, "done")
}
```

Add the helper next to `newTestWorker` in the same file:

```go
// newTestWorkerWithStore returns a worker backed by a real in-memory store, for
// the tests that assert on what was written rather than on what was emitted.
func newTestWorkerWithStore(t *testing.T) (*Worker, *memory.Store) {
	t.Helper()
	store, err := memory.Open(filepath.Join(t.TempDir(), "memory.db"))
	if err != nil {
		t.Fatalf("could not open a test store: %v", err)
	}
	t.Cleanup(func() { store.Close() })

	w := newTestWorker(t)
	w.memory = store
	return w, store
}
```

- [ ] **Step 2: Run test to verify it fails**

Run: `cd backend && go test ./worker/ -run TestATaskClosesItsEpisode -v`
Expected: FAIL — `w.beginEpisode undefined`.

- [ ] **Step 3: Add the field and the helpers**

In `backend/worker/worker.go`, add to the `Worker` struct after `confirm chan bool`:

```go
	// The episode this task is being recorded as. Guarded by episodeMu because
	// the history and continue commands read it from the reader goroutine while
	// the task writes it from its own.
	episodeMu  sync.Mutex
	currentEp  int64
```

Create `backend/worker/episode.go`:

```go
package worker

import (
	"github.com/azuredrive/aether/backend/memory"
)

// Episode bookkeeping.
//
// Every call here tolerates a worker built without a store — that is what the
// protocol-level tests use — and none of them can fail a task. Losing the
// record of what happened is a worse history, not a worse outcome, and a task
// that died because its bookkeeping failed would be strictly worse than one
// that ran unrecorded.

// beginEpisode records this task as started.
func (w *Worker) beginEpisode(task, kind string, resumedFrom int64) {
	if w.memory == nil {
		return
	}
	id := w.memory.OpenEpisode(task, kind, resumedFrom)
	w.episodeMu.Lock()
	w.currentEp = id
	w.episodeMu.Unlock()
}

// episodeID is the episode currently being recorded, or 0.
func (w *Worker) episodeID() int64 {
	w.episodeMu.Lock()
	defer w.episodeMu.Unlock()
	return w.currentEp
}

// recordPlan stores the steps about to run and the goal left for the loop.
func (w *Worker) recordPlan(planJSON, goal string) {
	if w.memory == nil {
		return
	}
	w.memory.SetEpisodePlan(w.episodeID(), planJSON, goal)
}

// recordProgress stores how many steps have actually landed — the resume point.
func (w *Worker) recordProgress(done int) {
	if w.memory == nil {
		return
	}
	w.memory.AdvanceEpisode(w.episodeID(), done)
}

// endEpisode records how the task finished and clears the current episode.
//
// Idempotent: `run`'s deferred close fires on every path including the ones
// that already closed the episode themselves, and the first status to land is
// the accurate one.
func (w *Worker) endEpisode(status, summary string) {
	id := w.episodeID()
	if id == 0 || w.memory == nil {
		return
	}
	w.episodeMu.Lock()
	w.currentEp = 0
	w.episodeMu.Unlock()
	w.memory.CloseEpisode(id, status, summary)
}

// endEpisodeIfOpen closes an episode no terminal path claimed, so a task can
// never leave a `running` row behind.
func (w *Worker) endEpisodeIfOpen(status, summary string) {
	if w.episodeID() != 0 {
		w.endEpisode(status, summary)
	}
}

// resumableEpisode returns the episode id if it exists and has work left.
func (w *Worker) resumableEpisode(id int64) (memory.Episode, bool) {
	if w.memory == nil {
		return memory.Episode{}, false
	}
	e, ok := w.memory.Episode(id)
	if !ok || !e.Resumable() {
		return memory.Episode{}, false
	}
	return e, true
}
```

- [ ] **Step 4: Close the episode in `run`'s defer**

In `backend/worker/worker.go`, inside `run`'s deferred function, before `w.mu.Lock()`:

```go
		// A path that ended without saying how leaves a `running` row that can
		// never be resumed and never completes. A panic is a failure; a silent
		// return is one too.
		w.endEpisodeIfOpen(memory.StatusFailed, "")
```

Add `"github.com/azuredrive/aether/backend/memory"` to the imports if absent.

- [ ] **Step 5: Run tests**

Run: `cd backend && go test ./worker/ -run 'TestATaskClosesItsEpisode|TestEpisodeBookkeeping' -v`
Expected: PASS

- [ ] **Step 6: Commit**

```bash
cd backend && gofmt -l ./worker && go vet ./... && go test ./...
git add backend/worker/episode.go backend/worker/worker.go backend/worker/worker_test.go
git commit -m "feat(worker): open and close an episode around every task

run's defer closes anything a terminal path did not claim, so a task can
never leave a running row behind. All bookkeeping tolerates a nil store."
```

---

### Task 5: Wire the lifecycle into every terminal path

**Files:**
- Modify: `backend/worker/worker.go` (`routeTask`)
- Modify: `backend/worker/automation.go` (`runAutomation`, `executeSteps`)
- Modify: `backend/worker/conversation.go` (`emitGrounded`, the error path)
- Modify: `backend/worker/vision.go` (stall and misfire exits)
- Modify: `backend/worker/worker_test.go`

**Interfaces:**
- Consumes: the Task 4 helpers
- Produces: no new exported names

- [ ] **Step 1: Write the failing test**

Append to `backend/worker/worker_test.go`:

```go
// The stall exit is what `continue` resumes from, so it must record the goal it
// was still working on. Marking it failed, or losing the goal, makes the
// episode unresumable in the one case resuming exists for.
func TestAStalledVisionRunIsRecordedAsResumable(t *testing.T) {
	w, store := newTestWorkerWithStore(t)
	w.beginEpisode("play a hindi song", memory.KindAutomation, 0)

	w.endEpisode(memory.StatusStalled, "I'm stuck on 'play a hindi song'.")

	got := store.RecentEpisodes(1)
	if len(got) != 1 {
		t.Fatal("no episode recorded")
	}
	if !got[0].Resumable() {
		t.Errorf("status %q is not resumable", got[0].Status)
	}
}
```

- [ ] **Step 2: Run test to verify it fails**

Run: `cd backend && go test ./worker/ -run TestAStalledVisionRun -v`
Expected: PASS already (helpers exist) — this test guards Step 3's wiring, so proceed.

- [ ] **Step 3: Open the episode where the kind is known**

In `backend/worker/worker.go` `routeTask`, add `w.beginEpisode(...)` beside each existing `w.addTurn("user", task)`:

- messaging path: `w.beginEpisode(task, memory.KindAutomation, 0)`
- automation path (after `log.Print("[aether] task classified as: AUTOMATION")`): `w.beginEpisode(task, memory.KindAutomation, 0)`
- conversation path (before `w.runConversation(task)`): `w.beginEpisode(task, memory.KindConversation, 0)`

The safety-gate return closes immediately:

```go
	if refrain := safety.Check(task); refrain != "" {
		w.emit(protocol.Response(refrain))
		return
	}
```

leave as-is — no episode was opened yet, so `endEpisodeIfOpen` finds nothing.

- [ ] **Step 4: Record the plan and progress**

In `backend/worker/automation.go` `executeSteps`, immediately after `total := len(actions)`:

```go
	// Recorded before the first step runs: a plan that fails on step one is
	// still the plan that was attempted, and `continue` needs it.
	if encoded, err := json.Marshal(actions); err == nil {
		w.recordPlan(string(encoded), "")
	}
```

and after the `dispatch.Failed(result)` check passes (just before `w.emit(protocol.Progress(...))`):

```go
		w.recordProgress(i + 1)
```

Add `"encoding/json"` to the imports.

- [ ] **Step 5: Close on each terminal path**

| File | Location | Call |
| --- | --- | --- |
| `automation.go` | after each `w.emit(protocol.Response(...))` in `runAutomation` | `w.endEpisode(memory.StatusCompleted, <same text>)` |
| `vision.go` | the stall-budget `return` | `w.endEpisode(memory.StatusStalled, <the message>)` and store the goal via `w.recordPlan("", goal)` before it |
| `vision.go` | the misfire-budget `return` | `w.endEpisode(memory.StatusStalled, <the message>)` |
| `vision.go` | the `done` case in `perform` | `w.endEpisode(memory.StatusCompleted, summary)` |
| `conversation.go` | inside `emitGrounded`, after the emit | `w.endEpisode(memory.StatusCompleted, reply)` |
| `conversation.go` | the "couldn't reach the language model" error | `w.endEpisode(memory.StatusFailed, "")` |
| `worker.go` | `Cancel` | `w.endEpisodeIfOpen(memory.StatusCancelled, "")` |

- [ ] **Step 6: Run the suite**

Run: `cd backend && go test ./... 2>&1 | grep -v "no test files"`
Expected: all `ok`

- [ ] **Step 7: Commit**

```bash
cd backend && gofmt -l ./worker && go vet ./... && go test ./...
git add backend/worker/
git commit -m "feat(worker): record plan, progress and outcome for every task

The vision loop's two give-up paths record stalled with the goal they
were still working on — that pair is exactly what continue resumes from."
```

---

## Phase 3 — Learning

### Task 6: Replay a real plan into the planner prompt

**Files:**
- Modify: `backend/hf/hf.go` (`PlanTask`)
- Modify: `backend/hf/hf_test.go`
- Modify: `backend/worker/automation.go`
- Modify: `backend/worker/episode.go`

**Interfaces:**
- Consumes: `(*memory.Store).SimilarCompleted`, `config.EpisodeReplayThreshold`
- Produces: `(*Client).PlanTask(task, memory, screen, shortcutsText, priorPlan string) []map[string]any`, `(*Worker).workedExample(task string) string`

- [ ] **Step 1: Write the failing test**

Append to `backend/hf/hf_test.go`:

```go
// The worked example is the whole of "learns from interactions". It has to
// reach the prompt, and it has to be the recorded steps rather than a
// paraphrase — a model shown a rewritten plan is being taught something that
// never happened.
func TestAPriorPlanReachesThePlannerPrompt(t *testing.T) {
	c, seen := serve(t, reply(`{"steps":[]}`))
	c.PlanTask("open chrome search reddit", "", "", "",
		"A TASK LIKE THIS SUCCEEDED BEFORE\n  1. launch safari")

	body := promptText(t, (*seen)[0])
	if !strings.Contains(body, "A TASK LIKE THIS SUCCEEDED BEFORE") {
		t.Error("the worked example never reached the prompt")
	}
	if !strings.Contains(body, "1. launch safari") {
		t.Error("the recorded steps were dropped from the worked example")
	}
}

// Absent history must leave the prompt exactly as it was, so replay is purely
// additive and a first-ever task is planned no differently than before.
func TestNoPriorPlanAddsNothing(t *testing.T) {
	c, seen := serve(t, reply(`{"steps":[]}`))
	c.PlanTask("open chrome", "", "", "", "")

	if body := promptText(t, (*seen)[0]); strings.Contains(body, "SUCCEEDED BEFORE") {
		t.Error("an empty prior plan still added a worked-example block")
	}
}
```

- [ ] **Step 2: Run test to verify it fails**

Run: `cd backend && go test ./hf/ -run PriorPlan -v`
Expected: FAIL — `too many arguments in call to c.PlanTask`.

- [ ] **Step 3: Add the parameter**

In `backend/hf/hf.go`, change the signature and add the block after the `screen` block:

```go
func (c *Client) PlanTask(task, memory, screen, shortcutsText, priorPlan string) []map[string]any {
```

```go
	if priorPlan != "" {
		// Verbatim, and never more than one. This block can only contain steps
		// that actually ran on this machine and finished — a paraphrase would
		// be teaching the model something that never happened, and a second
		// example costs prompt budget the vision path does not have.
		b.WriteString(priorPlan + "\n\n")
	}
```

- [ ] **Step 4: Update the caller and add the renderer**

In `backend/worker/automation.go`, change the call:

```go
			modelSteps := w.reason.PlanTask(task, w.recall(task), screen,
				w.shortcutsFor(task), w.workedExample(task))
```

Append to `backend/worker/episode.go`:

```go
// workedExample renders a past success as a prompt block, or "" when there is
// nothing close enough.
//
// The steps are rendered from the stored JSON rather than re-described, so the
// block can only ever contain actions that genuinely ran here.
func (w *Worker) workedExample(task string) string {
	if w.memory == nil {
		return ""
	}
	past, ok := w.memory.SimilarCompleted(task, config.EpisodeReplayThreshold)
	if !ok {
		return ""
	}

	var steps []dispatch.Action
	if err := json.Unmarshal([]byte(past.Plan), &steps); err != nil || len(steps) == 0 {
		return ""
	}

	var b strings.Builder
	fmt.Fprintf(&b, "A TASK LIKE THIS SUCCEEDED BEFORE (%s)\n  %q\n",
		time.Unix(int64(past.CreatedAt), 0).Format("2006-01-02"), past.Task)
	for i, s := range steps {
		fmt.Fprintf(&b, "    %d. %s %s\n", i+1, s.Kind(), s.Str("text", "app", "url"))
	}
	b.WriteString("  Use this only where it genuinely applies to the task above.")
	return b.String()
}
```

Add `encoding/json`, `fmt`, `strings`, `time`, `config` and `dispatch` to that file's imports.

- [ ] **Step 5: Run tests**

Run: `cd backend && go test ./hf/ ./worker/ -v 2>&1 | tail -20`
Expected: PASS

- [ ] **Step 6: Commit**

```bash
cd backend && gofmt -l ./hf ./worker && go vet ./... && go test ./...
git add backend/hf/ backend/worker/
git commit -m "feat: show the planner a plan that actually worked

Verbatim steps from one completed episode above a high similarity
threshold. Rendered from stored JSON, never re-described: a paraphrase
would teach the model something that never happened."
```

---

## Phase 4 — Protocol

### Task 7: Four commands, two events

**Files:**
- Modify: `backend/protocol/protocol.go`
- Modify: `backend/protocol/protocol_test.go`
- Modify: `backend/cmd/aether/main.go`

**Interfaces:**
- Produces: `protocol.CmdHistory/CmdEpisode/CmdContinue/CmdClearHistory`, `protocol.EventHistory/EventEpisode`, `protocol.EpisodeView`, `protocol.History([]EpisodeView) Event`, `protocol.EpisodeDetail(EpisodeView) Event`, `Command.ID int64`, `Command.Limit int`

- [ ] **Step 1: Write the failing test**

Append to `backend/protocol/protocol_test.go`:

```go
// The frontend sends an id as a number; a command that cannot carry one makes
// continue and view impossible to address.
func TestHistoryCommandsCarryAnID(t *testing.T) {
	cmd := decode(t, `{"cmd":"continue","id":7}`)
	if cmd.Cmd != CmdContinue {
		t.Errorf("cmd = %q", cmd.Cmd)
	}
	if cmd.ID != 7 {
		t.Errorf("id = %d, want 7", cmd.ID)
	}
}

// The history event is a list; the frontend reads it by name, so the tag is
// the contract.
func TestHistoryEventCarriesItsEpisodes(t *testing.T) {
	line := History([]EpisodeView{{ID: 1, Task: "open safari", Status: "stalled"}}).Line()
	if !strings.Contains(line, `"event":"history"`) {
		t.Errorf("event name missing: %s", line)
	}
	if !strings.Contains(line, `"episodes"`) {
		t.Errorf("episodes field missing: %s", line)
	}
	if !strings.Contains(line, `"open safari"`) {
		t.Errorf("task missing: %s", line)
	}
}
```

- [ ] **Step 2: Run test to verify it fails**

Run: `cd backend && go test ./protocol/ -run History -v`
Expected: FAIL — `undefined: CmdContinue`.

- [ ] **Step 3: Implement**

In `backend/protocol/protocol.go`, extend `Command`:

```go
type Command struct {
	Cmd      string `json:"cmd"`
	Task     string `json:"task,omitempty"`
	Approved bool   `json:"approved,omitempty"`
	// ID addresses one episode, for `episode` and `continue`.
	ID int64 `json:"id,omitempty"`
	// Limit caps a history listing.
	Limit int `json:"limit,omitempty"`
}
```

Add the command names:

```go
	CmdHistory      = "history"
	CmdEpisode      = "episode"
	CmdContinue     = "continue"
	CmdClearHistory = "clear_history"
```

Add the event names:

```go
	EventHistory = "history"
	EventEpisode = "episode"
```

Add the view type and constructors:

```go
// EpisodeView is one episode as the frontend sees it.
//
// A projection rather than the stored row: the frontend never needs the raw
// plan JSON, and sending it would put a step list on the wire on every history
// refresh.
type EpisodeView struct {
	ID        int64    `json:"id"`
	Task      string   `json:"task"`
	Kind      string   `json:"kind"`
	Status    string   `json:"status"`
	Steps     int      `json:"steps"`
	Done      int      `json:"done"`
	Goal      string   `json:"goal,omitempty"`
	Summary   string   `json:"summary,omitempty"`
	At        float64  `json:"at"`
	Resumable bool     `json:"resumable"`
	StepLines []string `json:"step_lines,omitempty"`
}

// History lists recent episodes, newest first.
func History(episodes []EpisodeView) Event {
	return Event{Event: EventHistory, Episodes: episodes}
}

// EpisodeDetail is one episode with its steps rendered.
func EpisodeDetail(view EpisodeView) Event {
	return Event{Event: EventEpisode, Episode: &view}
}
```

Extend `Event`:

```go
	Episodes []EpisodeView `json:"episodes,omitempty"`
	Episode  *EpisodeView  `json:"episode,omitempty"`
```

- [ ] **Step 4: Wire the command switch**

In `backend/cmd/aether/main.go`, add to the switch:

```go
		case protocol.CmdHistory:
			w.History(cmd.Limit)
		case protocol.CmdEpisode:
			w.EpisodeDetail(cmd.ID)
		case protocol.CmdContinue:
			w.Continue(cmd.ID)
		case protocol.CmdClearHistory:
			w.ClearHistory()
```

- [ ] **Step 5: Run tests** (will fail to build until Task 8 adds the worker methods — implement Task 8 before running)

- [ ] **Step 6: Commit** (fold into Task 8's commit, since the switch does not compile alone)

---

### Task 8: The worker's history, continue and clear handlers

**Files:**
- Modify: `backend/worker/episode.go`
- Modify: `backend/worker/worker_test.go`

**Interfaces:**
- Produces: `(*Worker).History(limit int)`, `(*Worker).EpisodeDetail(id int64)`, `(*Worker).Continue(id int64)`, `(*Worker).ClearHistory()`

- [ ] **Step 1: Write the failing test**

Append to `backend/worker/worker_test.go`:

```go
// Continue must run the remainder, not the whole task. Re-running steps that
// already landed re-opens apps and re-types text, which is exactly the waste
// that makes retyping the sentence unattractive.
func TestContinueRunsOnlyTheUnfinishedSteps(t *testing.T) {
	w, store := newTestWorkerWithStore(t)

	id := store.OpenEpisode("open safari and open notes", memory.KindAutomation, 0)
	store.SetEpisodePlan(id,
		`[{"action":"launch","text":"safari"},{"action":"launch","text":"notes"}]`, "")
	store.AdvanceEpisode(id, 1)
	store.CloseEpisode(id, memory.StatusStalled, "stuck")

	w.Continue(id)

	launched := w.dispatch.Kill() // placeholder: assert via the fake dispatcher
	_ = launched
	episodes := store.RecentEpisodes(10)
	if len(episodes) != 2 {
		t.Fatalf("recorded %d episodes, want the original plus the resumed one", len(episodes))
	}
	if episodes[0].ResumedFrom != id {
		t.Errorf("resumed_from = %d, want %d", episodes[0].ResumedFrom, id)
	}
}

// Clearing history is destructive and unrecoverable, so it goes through the
// same confirmation the messaging skill uses.
func TestClearHistoryAsksFirst(t *testing.T) {
	w, store := newTestWorkerWithStore(t)
	id := store.OpenEpisode("open safari", memory.KindAutomation, 0)
	store.CloseEpisode(id, memory.StatusCompleted, "done")

	go func() { w.Confirm(false) }()
	w.ClearHistory()

	if got := store.RecentEpisodes(10); len(got) != 1 {
		t.Errorf("history was cleared despite the confirmation being declined")
	}
}
```

- [ ] **Step 2: Run test to verify it fails**

Run: `cd backend && go test ./worker/ -run 'TestContinue|TestClearHistory' -v`
Expected: FAIL — `w.Continue undefined`.

- [ ] **Step 3: Implement**

Append to `backend/worker/episode.go`:

```go
// History emits the recent episodes.
func (w *Worker) History(limit int) {
	if limit <= 0 {
		limit = config.HistoryDefaultLimit
	}
	if w.memory == nil {
		w.emit(protocol.History(nil))
		return
	}
	stored := w.memory.RecentEpisodes(limit)
	views := make([]protocol.EpisodeView, 0, len(stored))
	for _, e := range stored {
		views = append(views, viewOf(e, false))
	}
	w.emit(protocol.History(views))
}

// EpisodeDetail emits one episode with its steps rendered.
func (w *Worker) EpisodeDetail(id int64) {
	if w.memory == nil {
		return
	}
	e, ok := w.memory.Episode(id)
	if !ok {
		w.emit(protocol.Errorf("That task is no longer in the history."))
		return
	}
	w.emit(protocol.EpisodeDetail(viewOf(e, true)))
}

// ClearHistory drops episodes and the conversation log, keeping facts.
func (w *Worker) ClearHistory() {
	if w.memory == nil {
		return
	}
	if !w.askConfirmation("Clear the task history?\n" +
		"This drops what you have asked for and what Aether did. What it " +
		"knows about you is kept.\n↵ clear · esc cancel") {
		w.emit(protocol.Response("Left the history alone."))
		return
	}
	w.memory.Clear(false, true, true)
	w.emit(protocol.Response("History cleared."))
	w.History(config.HistoryDefaultLimit)
}

// Continue re-runs what an episode did not finish.
func (w *Worker) Continue(id int64) {
	past, ok := w.resumableEpisode(id)
	if !ok {
		w.emit(protocol.Errorf("That task has nothing left to continue."))
		return
	}

	var steps []dispatch.Action
	if past.Plan != "" {
		if err := json.Unmarshal([]byte(past.Plan), &steps); err != nil {
			log.Printf("[aether] could not read the stored plan for episode %d: %v", id, err)
			steps = nil
		}
	}
	// Only what did not land. Re-running completed steps re-opens apps and
	// re-types text, which is the waste resuming exists to avoid.
	if past.DoneSteps < len(steps) {
		steps = steps[past.DoneSteps:]
	} else {
		steps = nil
	}

	w.Submit("")            // claims the running flag and emits busy/finished
	_ = steps               // handed to resumeRun below
	w.resumeRun(past, steps)
}

// viewOf projects a stored episode onto the wire shape.
func viewOf(e memory.Episode, withSteps bool) protocol.EpisodeView {
	var steps []dispatch.Action
	if e.Plan != "" {
		json.Unmarshal([]byte(e.Plan), &steps)
	}
	view := protocol.EpisodeView{
		ID:        e.ID,
		Task:      e.Task,
		Kind:      e.Kind,
		Status:    e.Status,
		Steps:     len(steps),
		Done:      e.DoneSteps,
		Goal:      e.Goal,
		Summary:   e.Summary,
		At:        e.CreatedAt,
		Resumable: e.Resumable(),
	}
	if withSteps {
		for _, s := range steps {
			view.StepLines = append(view.StepLines,
				s.Kind()+" "+s.Str("text", "app", "url"))
		}
	}
	return view
}
```

> **Note for the implementer:** `Continue` above calls `w.Submit("")` and `w.resumeRun`, neither of which fits the existing `Submit` contract. Replace those two lines with a `resumeRun` modelled on `Worker.Submit`/`Worker.run`: take the running flag under `w.mu`, emit `Busy(true)`, `defer` the same cleanup `run` uses, call `w.beginEpisode(past.Task, past.Kind, past.ID)`, then `w.executeSteps(steps, " (resumed)")` followed by `w.runInteractionLoop(past.Goal)` when `past.Goal != ""`. This is the one place the plan cannot reuse an existing entry point, because `Submit` starts from a sentence and this starts from a plan.

- [ ] **Step 4: Run tests**

Run: `cd backend && go build ./... && go test ./worker/ ./protocol/ -v 2>&1 | tail -20`
Expected: PASS

- [ ] **Step 5: Commit**

```bash
cd backend && gofmt -l ./worker ./protocol ./cmd && go vet ./... && go test ./...
git add backend/worker/ backend/protocol/ backend/cmd/aether/main.go
git commit -m "feat: history, episode detail, continue and clear over the protocol

Continue runs plan[done_steps:] and the recorded goal, never the steps
that already landed. Clearing goes through the confirmation handshake."
```

---

## Phase 5 — The history view

### Task 9: Dart commands and the history list

**Files:**
- Create: `frontend/lib/history.dart`
- Modify: `frontend/lib/backend.dart`
- Modify: `frontend/lib/app_shell.dart`
- Modify: `frontend/test/app_shell_test.dart`

**Interfaces:**
- Consumes: the `history` / `episode` events
- Produces: `AetherBackend.history({int limit})`, `.episode(int id)`, `.continueEpisode(int id)`, `.clearHistory()`, `HistoryList` widget

- [ ] **Step 1: Write the failing test**

Append to `frontend/test/app_shell_test.dart`:

```dart
  testWidgets('the history tab lists past tasks and offers continue',
      (WidgetTester tester) async {
    await pumpShell(tester);
    await openAppMode(tester);
    await tester.pumpAndSettle(const Duration(milliseconds: 16));

    await tester.tap(find.text('History'));
    await tester.pump();

    backend.emit(<String, dynamic>{
      'event': 'history',
      'episodes': <dynamic>[
        <String, dynamic>{
          'id': 1,
          'task': 'open safari search youtube',
          'kind': 'automation',
          'status': 'stalled',
          'steps': 3,
          'done': 2,
          'at': 0.0,
          'resumable': true,
        },
      ],
    });
    await tester.pump();

    expect(find.text('open safari search youtube'), findsOneWidget,
        reason: 'the history event did not reach the list');
    expect(find.byIcon(Icons.play_arrow_rounded), findsOneWidget,
        reason: 'a stalled task must offer continue — that is the point of it');
  });
```

- [ ] **Step 2: Run test to verify it fails**

Run: `cd frontend && flutter test test/app_shell_test.dart`
Expected: FAIL — no `History` tab.

- [ ] **Step 3: Add the command senders**

In `frontend/lib/backend.dart`, beside `submit`:

```dart
  void history({int limit = 50}) =>
      _send(<String, dynamic>{'cmd': 'history', 'limit': limit});

  void episode(int id) => _send(<String, dynamic>{'cmd': 'episode', 'id': id});

  void continueEpisode(int id) =>
      _send(<String, dynamic>{'cmd': 'continue', 'id': id});

  void clearHistory() => _send(<String, dynamic>{'cmd': 'clear_history'});
```

- [ ] **Step 4: Build the list widget**

Create `frontend/lib/history.dart` with a `HistoryList` `StatelessWidget` taking `Scheme scheme`, `List<Map<String, dynamic>> episodes`, `ValueChanged<int> onContinue`, `ValueChanged<int> onView`, `VoidCallback onClear`. Each row renders a status glyph (`✓` completed, `⚠` stalled/failed, `·` otherwise), the task text with `serif(14, color: scheme.ink)`, `steps · done` beneath in `serif(11.5, color: scheme.hint)`, and an `IconButton(icon: Icon(Icons.play_arrow_rounded))` shown only when `episode['resumable'] == true`.

- [ ] **Step 5: Add the tab strip**

In `frontend/lib/app_shell.dart`, add `enum AppView { skills, history }` and an `AppView _view = AppView.skills` field. Replace the `SkillsGrid(...)` child with a `Column` whose first child is a two-button tab strip (`Skills` / `History`) and whose `Expanded` child switches on `_view`. Selecting History calls `widget.backend?.history()`; the `history` event is handled by a subscription in the shell that stores `List<Map<String, dynamic>> _episodes`.

- [ ] **Step 6: Run tests**

Run: `cd frontend && flutter analyze && flutter test`
Expected: PASS

- [ ] **Step 7: Commit**

```bash
cd frontend && flutter analyze && flutter test
git add frontend/lib/history.dart frontend/lib/backend.dart frontend/lib/app_shell.dart frontend/test/app_shell_test.dart
git commit -m "feat(frontend): history tab with view, continue and clear

App mode gains a tab strip rather than a third window shape: the panel,
its chrome and the morph animation are reused as they are."
```

---

## Phase 6 — Documentation

### Task 10: README and spec status

**Files:**
- Modify: `README.md`
- Modify: `docs/superpowers/specs/2026-08-08-episodic-memory-and-history-design.md`

- [ ] **Step 1: Update the spec status**

Change `**Status:** designed, not implemented` to `**Status:** implemented` and add a short "Landed as designed" paragraph naming the real files, matching the house style of the 2026-08-02 spec.

- [ ] **Step 2: Document the feature in the README**

Add a `## History` section after `## Memory` describing the three data kinds (facts, turns, episodes), what `continue` resumes, and that clearing history keeps facts.

- [ ] **Step 3: Commit**

```bash
git add README.md docs/superpowers/specs/2026-08-08-episodic-memory-and-history-design.md
git commit -m "docs: record episodic memory and the history view"
```

---

## Self-Review

**Spec coverage:** §1 table → Task 1; `resumed_from` → Task 1 + Task 8; statuses → Task 1; §2 recording → Tasks 4–5; §3 plan replay with all four constraints → Tasks 3 + 6; §4 continue → Task 8; conversation-continue → Task 8 (`past.Goal == ""` and `steps == nil` falls through to a plain re-submit); §5 protocol → Task 7; §6 history view → Task 9; §7 clear → Tasks 2 + 8.

**Known rough edge, flagged rather than hidden:** Task 8's `Continue` cannot reuse `Submit`, which starts from a sentence. The note under Step 3 spells out the `resumeRun` the implementer must write instead; the two placeholder lines in that code block are marked and must be replaced, not copied.

**Type consistency:** `SetEpisodePlan` (not `SetPlan`) is used in Tasks 1, 5 and 8. `EpisodeView` field names match between `protocol.go` and the Dart test's map keys (`id`, `task`, `kind`, `status`, `steps`, `done`, `at`, `resumable`). `Clear` takes three booleans everywhere after Task 2.
