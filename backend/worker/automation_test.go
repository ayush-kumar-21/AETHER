package worker

import (
	"strings"
	"testing"

	"github.com/azuredrive/aether/backend/planner"
)

// The deterministic planner only knows the verbs written into it. Everything
// else used to fall straight through to the vision loop — the slowest path in
// the system and the only one bounded by the vision model's tokens-per-minute
// ceiling — even when a cheap text call could have worked the steps out.
//
// These tests pin the middle phase: the model gets a chance to break the
// remainder down before the screen is ever photographed.

// Scripted steps are `wait` and `done` on purpose: both are harmless, so the
// suite exercises the real dispatcher without touching the desktop.
func TestTheModelIsAskedToBreakDownWhatTheRegexCouldNot(t *testing.T) {
	model := &scriptedModel{replies: []string{
		`{"steps":[{"action":"wait","seconds":0,"reasoning":"settle"},
		            {"action":"done","text":"played it"}]}`,
	}}
	w, _ := newTestWorker(t, Options{})
	w.reason = plannerClient(t, model)

	if left := w.planRemainder("play a hindi song"); left != "" {
		t.Errorf("remainder = %q, want empty — the plan claimed done", left)
	}

	prompts := model.seen()
	if len(prompts) != 1 {
		t.Fatalf("model called %d times, want once", len(prompts))
	}
	if !strings.Contains(prompts[0], "play a hindi song") {
		t.Error("the leftover goal never reached the planner prompt")
	}
}

// The prompt tells the model to stop at the first step whose result it cannot
// predict, so a plan running out is not the same as one finishing. Without an
// explicit "done" the rest is still the screen's problem.
func TestAPlanThatRunsOutStillHandsTheGoalOn(t *testing.T) {
	model := &scriptedModel{replies: []string{
		`{"steps":[{"action":"wait","seconds":0,"reasoning":"settle"}]}`,
	}}
	w, rec := newTestWorker(t, Options{})
	w.reason = plannerClient(t, model)
	// A plan with no "done" says there is more to do than it could see, which
	// is Complex by definition and now goes through the approval gate. Approve
	// it — what this test pins is where the leftover goes, not the gate.
	answerConfirmations(rec, w, true)

	if left := w.planRemainder("play a hindi song"); left != "play a hindi song" {
		t.Errorf("remainder = %q, want the goal handed on", left)
	}
}

// A model that cannot break the goal down must leave it exactly as it was, so
// this phase is purely additive and never swallows work.
func TestNoStepsLeavesTheGoalUntouched(t *testing.T) {
	model := &scriptedModel{replies: []string{`{"steps":[]}`}}
	w, _ := newTestWorker(t, Options{})
	w.reason = plannerClient(t, model)

	if left := w.planRemainder("play a hindi song"); left != "play a hindi song" {
		t.Errorf("remainder = %q, want the goal untouched", left)
	}
}

// With no model configured the phase has to be a no-op rather than an error:
// deterministic automation still works without a token.
func TestWithoutAModelTheGoalPassesStraightThrough(t *testing.T) {
	w, _ := newTestWorker(t, Options{})
	if left := w.planRemainder("play a hindi song"); left != "play a hindi song" {
		t.Errorf("remainder = %q, want the goal passed through", left)
	}
}

// The whole point: a sentence the regex partly understands must still get its
// leftover half decomposed, not dumped on the screen.
func TestAPartlyParsedTaskStillLeavesAGoalToPlan(t *testing.T) {
	p := planner.Planner{Resolve: func(string) (string, bool) { return "", false }}
	got := p.Parse("open safari search youtube and play a hindi song")

	if len(got.Steps) == 0 {
		t.Fatal("the regex planner parsed nothing — this test no longer covers the case")
	}
	if got.InteractiveGoal == "" {
		t.Fatal("nothing was left over — this test no longer covers the case")
	}
	if !strings.Contains(got.InteractiveGoal, "play a hindi song") {
		t.Errorf("leftover goal = %q", got.InteractiveGoal)
	}
}
