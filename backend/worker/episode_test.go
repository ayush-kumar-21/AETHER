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

// "No, not like that" about the task that just ran: the way it was done is
// demoted even though it finished cleanly, and what the user said instead is
// kept.
func TestACorrectionDemotesWhatJustRanAndKeepsTheGuidance(t *testing.T) {
	store := testStore(t)
	w, rec := learningWorker(t, store)

	w.Submit("open Notes")
	rec.waitForFinished(t)
	before, ok := store.RecallProcess("open Notes")
	if !ok || before.Failures != 0 {
		t.Fatalf("expected one clean run first, got %+v", before)
	}

	w2, rec2 := learningWorker(t, store)
	w2.lastRun.set(before.ID, "open Notes")
	w2.Submit("no, use the Dock instead")
	rec2.waitForFinished(t)

	after, _ := store.RecallProcess("open Notes")
	if after.Failures == 0 {
		t.Fatalf("the correction should have demoted it, got %d/%d",
			after.Successes, after.Failures)
	}
	notes := store.NotesFor("open Notes")
	if len(notes) != 1 || !strings.Contains(notes[0], "Dock") {
		t.Fatalf("the guidance should have been kept, got %v", notes)
	}
}

// A bare "no" is a complete correction: it demotes, and says so, without
// retrying — there is nothing new to go on and a retry would repeat itself.
func TestABareNoDemotesAndSaysSoWithoutRetrying(t *testing.T) {
	store := testStore(t)
	store.RecordProcess("open Notes", `[{"action":"wait","seconds":0.01}]`, true)
	p, _ := store.RecallProcess("open Notes")

	w, rec := learningWorker(t, store)
	w.lastRun.set(p.ID, "open Notes")
	w.Submit("no, that's wrong")
	rec.waitForFinished(t)

	after, _ := store.RecallProcess("open Notes")
	if after.Failures != 1 {
		t.Fatalf("it should be demoted once, got %d/%d", after.Successes, after.Failures)
	}
	if notes := store.NotesFor("open Notes"); len(notes) != 0 {
		t.Fatalf("a bare complaint teaches no guidance, got %v", notes)
	}
	replies := rec.texts(protocol.EventResponse)
	if len(replies) == 0 || !strings.Contains(replies[0], "won't do it that way") {
		t.Fatalf("expected an acknowledgement, got %q", replies)
	}
}

// The guard that makes the grammar safe to put ahead of everything: with
// nothing just finished, "no" is only a word and routes like any other message.
func TestACorrectionWithNothingToCorrectIsJustAMessage(t *testing.T) {
	store := testStore(t)
	store.RecordProcess("open Notes", `[{"action":"wait","seconds":0.01}]`, true)

	w, rec := learningWorker(t, store)
	// lastRun deliberately unset — a fresh session.
	w.Submit("no, that's wrong")
	rec.waitForFinished(t)

	after, _ := store.RecallProcess("open Notes")
	if after.Failures != 0 {
		t.Fatalf("nothing should have been demoted, got %d/%d",
			after.Successes, after.Failures)
	}
}
