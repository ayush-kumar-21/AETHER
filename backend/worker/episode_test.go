package worker

import (
	"strings"
	"testing"

	"github.com/azuredrive/aether/backend/memory"
	"github.com/azuredrive/aether/backend/planner"
	"github.com/azuredrive/aether/backend/protocol"
)

// A worker whose planner resolves one app, so "open Notes" parses into a real
// deterministic step and the task has something to learn from.
func learningWorker(t *testing.T, store *memory.Store) (*Worker, *recorder) {
	t.Helper()
	return newTestWorker(t, Options{
		Memory: store,
		Planner: planner.Planner{
			Resolve: func(name string) (string, bool) {
				if strings.EqualFold(name, "Notes") {
					return "Notes", true
				}
				return "", false
			},
		},
	})
}

// The whole point, end to end: doing a thing teaches Aether the thing.
func TestFinishingATaskLearnsTheProcess(t *testing.T) {
	store := testStore(t)
	w, rec := learningWorker(t, store)

	w.Submit("open Notes")
	rec.waitForFinished(t)

	p, ok := store.RecallProcess("open Notes")
	if !ok {
		t.Fatal("finishing a task should have taught Aether how it was done")
	}
	if p.Successes != 1 || p.Failures != 0 {
		t.Fatalf("got %d/%d, want one clean success", p.Successes, p.Failures)
	}
	if !strings.Contains(p.Steps, "Notes") {
		t.Fatalf("the learned steps should name the app: %s", p.Steps)
	}
	// Reasoning is a sentence about one moment on one screen. Replaying it
	// would be noise, and keeping it would make identical runs look like
	// different processes.
	if strings.Contains(p.Steps, "reasoning") {
		t.Fatalf("reasoning should not be part of a process: %s", p.Steps)
	}
}

// What was learned is then *used*, on the path where it matters.
//
// Replay sits after the deterministic planner and before the vision loop, on
// purpose: the planner is free and exact for the sentences it genuinely
// understands, and the loop is several model calls and a screenshot per step.
// A request the planner cannot parse used to cost the loop every single time;
// it now costs it once.
func TestALearnedProcessIsReplayedInsteadOfTheVisionLoop(t *testing.T) {
	store := testStore(t)

	// A request no grammar in the planner recognises, and a way of doing it
	// that has worked twice. Seeded rather than run, so the test is about the
	// replay path rather than about what some other path happens to produce.
	const goal = "click the weekly tidy button in Finder"
	const steps = `[{"action":"wait","seconds":0.01}]`
	for i := 0; i < processMinRuns; i++ {
		store.RecordProcess(goal, steps, true)
	}
	p, _ := store.RecallProcess(goal)
	if p.Confidence() < processTrust {
		t.Fatalf("two clean runs should clear the trust bar, got %.2f", p.Confidence())
	}

	w, rec := learningWorker(t, store)
	w.Submit(goal)
	rec.waitForFinished(t)

	var sawReplay bool
	for _, s := range rec.texts(protocol.EventStatusUpdate) {
		if strings.Contains(s, "worked last time") {
			sawReplay = true
		}
	}
	if !sawReplay {
		t.Fatalf("expected the remembered process to be replayed; statuses were %q",
			rec.texts(protocol.EventStatusUpdate))
	}

	// And the replay itself is recorded, so a way that stops working loses
	// confidence by being used rather than by anyone noticing.
	after, _ := store.RecallProcess(goal)
	if after.Attempts() <= p.Attempts() {
		t.Fatalf("the replay should have been recorded too: %d then %d attempts",
			p.Attempts(), after.Attempts())
	}
}
