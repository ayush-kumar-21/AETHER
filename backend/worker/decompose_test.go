package worker

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"

	"github.com/azuredrive/aether/backend/config"
	"github.com/azuredrive/aether/backend/llm"
)

// decomposer serves one scripted answer per Decompose call and nothing else.
//
// Separate from scriptedModel because the two scripts are different things: a
// decision script is one reply per vision step, and this is one split per
// goal, keyed by the goal so the recursion can be driven to a known shape
// regardless of the order the tree is walked in.
type decomposer struct {
	mu     sync.Mutex
	splits map[string][]string
	calls  int
}

func (d *decomposer) client(t *testing.T) *llm.Client {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var payload struct {
			Messages []struct {
				Content string `json:"content"`
			} `json:"messages"`
		}
		json.NewDecoder(r.Body).Decode(&payload)
		prompt := ""
		if len(payload.Messages) > 0 {
			prompt = payload.Messages[0].Content
		}

		if !strings.Contains(prompt, "smaller sub-tasks") {
			// Anything that is not a split ends the run: these tests are about
			// the tree, not about what happens at the leaves.
			json.NewEncoder(w).Encode(map[string]any{
				"done_reason": "stop",
				"message":     map[string]any{"role": "assistant", "content": `{"steps":[]}`},
			})
			return
		}

		d.mu.Lock()
		d.calls++
		var parts []string
		for goal, split := range d.splits {
			if strings.Contains(prompt, "Task: "+goal) {
				parts = split
				break
			}
		}
		d.mu.Unlock()

		body, _ := json.Marshal(map[string]any{"subtasks": parts})
		json.NewEncoder(w).Encode(map[string]any{
			"done_reason": "stop",
			"message":     map[string]any{"role": "assistant", "content": string(body)},
		})
	}))
	t.Cleanup(srv.Close)
	return llm.NewWithEndpoint("test-model", srv.URL)
}

func (d *decomposer) count() int {
	d.mu.Lock()
	defer d.mu.Unlock()
	return d.calls
}

func newDecomposeWorker(t *testing.T, d *decomposer) *Worker {
	t.Helper()
	w, _ := newTestWorker(t, Options{Reason: d.client(t)})
	return w
}

func TestDecomposeSplitsAGoalUntilEveryLeafIsOneAction(t *testing.T) {
	// The whole point of the recursion: an outcome becomes tasks, and a task
	// that is still several actions wide becomes actions.
	d := &decomposer{splits: map[string][]string{
		"get my expenses done": {
			"collect the receipts from downloads",
			"add them up in a spreadsheet",
		},
		"collect the receipts from downloads": {
			"open downloads",
			"copy the receipts somewhere",
		},
	}}
	w := newDecomposeWorker(t, d)

	leaves := w.decompose("get my expenses done", 0)

	want := []string{"open downloads", "copy the receipts somewhere",
		"add them up in a spreadsheet"}
	if len(leaves) != len(want) {
		t.Fatalf("leaves = %v, want %v", leaves, want)
	}
	for i := range want {
		if leaves[i] != want[i] {
			t.Errorf("leaf %d = %q, want %q", i, leaves[i], want[i])
		}
	}
}

func TestDecomposeLeavesAnAtomicGoalAlone(t *testing.T) {
	// A step that is already one action must cost no model call at all: this
	// is the common case, and paying a round trip to be told nothing is the
	// thing that would make recursion too expensive to keep.
	d := &decomposer{splits: map[string][]string{
		"click the send button": {"find the button", "click it"},
	}}
	w := newDecomposeWorker(t, d)

	leaves := w.decompose("click the send button", 0)

	if len(leaves) != 1 || leaves[0] != "click the send button" {
		t.Errorf("leaves = %v, want the goal unchanged", leaves)
	}
	if d.count() != 0 {
		t.Errorf("made %d split calls on an atomic goal, want none", d.count())
	}
}

func TestDecomposeStopsAtTheDepthCap(t *testing.T) {
	// A model that splits every goal forever must still terminate, on a live
	// desktop, without the user intervening.
	d := &decomposer{}
	d.splits = map[string][]string{}
	w := newDecomposeWorker(t, d)

	// Nothing is ever atomic here, so the depth cap is the only thing that can
	// stop the recursion — which is exactly what this test is for.
	restore := isAtomic
	t.Cleanup(func() { isAtomic = restore })
	isAtomic = func(string) bool { return false }

	// Every goal splits into two goals that themselves split: unbounded
	// without the cap.
	srv := httptest.NewServer(http.HandlerFunc(func(rw http.ResponseWriter, r *http.Request) {
		var payload struct {
			Messages []struct {
				Content string `json:"content"`
			} `json:"messages"`
		}
		json.NewDecoder(r.Body).Decode(&payload)
		d.mu.Lock()
		d.calls++
		d.mu.Unlock()

		// Children derived from the goal, so every split is real progress and
		// no child ever equals its parent. Returning a fixed pair instead
		// would trip the progress guard on the first child and this would
		// pass for the wrong reason.
		goal := payload.Messages[0].Content
		goal = goal[strings.LastIndex(goal, "Task: ")+len("Task: "):]
		body, _ := json.Marshal(map[string]any{
			"subtasks": []string{goal + " a", goal + " b"},
		})
		json.NewEncoder(rw).Encode(map[string]any{
			"done_reason": "stop",
			"message":     map[string]any{"role": "assistant", "content": string(body)},
		})
	}))
	t.Cleanup(srv.Close)
	w.reason = llm.NewWithEndpoint("test-model", srv.URL)

	leaves := w.decompose("sort out everything on this machine", 0)

	// Two branches per node, capped at MaxDecomposeDepth levels.
	want := 1 << config.MaxDecomposeDepth
	if len(leaves) != want {
		t.Errorf("got %d leaves, want %d — the depth cap did not hold", len(leaves), want)
	}
}

func TestDecomposeStopsWhenTheModelRefusesToSplit(t *testing.T) {
	// Fewer than two pieces is not a decomposition, it is a rewording, and
	// asking again would ask the identical question.
	for name, parts := range map[string][]string{
		"nothing":     {},
		"one piece":   {"tidy the whole machine up"},
		"itself back": {"tidy the whole machine up", "tidy the whole machine up"},
	} {
		t.Run(name, func(t *testing.T) {
			d := &decomposer{splits: map[string][]string{"tidy the whole machine up": parts}}
			w := newDecomposeWorker(t, d)

			leaves := w.decompose("tidy the whole machine up", 0)

			if len(leaves) != 1 || leaves[0] != "tidy the whole machine up" {
				t.Errorf("leaves = %v, want the goal unchanged", leaves)
			}
		})
	}
}

func TestDecomposeIgnoresAnEmptyGoal(t *testing.T) {
	d := &decomposer{}
	w := newDecomposeWorker(t, d)
	for _, goal := range []string{"", "   ", "\t\n"} {
		if leaves := w.decompose(goal, 0); leaves != nil {
			t.Errorf("decompose(%q) = %v, want nothing to run", goal, leaves)
		}
	}
}
