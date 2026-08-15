package worker

import (
	"fmt"
	"log"
	"strings"
	"time"

	"github.com/azuredrive/aether/backend/config"
	"github.com/azuredrive/aether/backend/dispatch"
	"github.com/azuredrive/aether/backend/protocol"
	"github.com/azuredrive/aether/backend/sys"
)

// The automation path: the deterministic planner, then a screen-driven
// interaction loop for whatever is left.
//
// Hybrid routing strategy:
//   - The bar is hidden first, before anything looks at the desktop. Every
//     observation below is of the user's screen, and until Aether is out of the
//     way the frontmost app *is* Aether.
//   - The regex planner always runs first: zero-cost and deterministic.
//   - If it produces no steps and a model is available, the whole plan is
//     delegated to the model — with the current screen in the prompt, so the
//     plan is written against what is actually open rather than an imagined
//     clean desktop.
//   - A step that does not land ends the blind run and hands the goal to the
//     interaction loop, which can see where the desktop actually ended up.
//     Firing the rest of a plan whose third step failed is how keystrokes land
//     in the wrong window.

func (w *Worker) runAutomation(task string) {
	w.hideBar()

	// One capture stream for the whole run, opened after hideBar so the first
	// frames are of the user's desktop rather than of Aether sitting on top of
	// it.
	//
	// Deferred rather than closed on each terminal path, for the same reason run
	// defers its Finished emission: the guarantee has to hold for the panic path
	// too, and an unreleased stream leaves the macOS recording indicator lit
	// after the task is over — which looks exactly like Aether still watching.
	// The kill switch reaches it through the same defer.
	//
	// A stream that will not open is not fatal: every reader falls back to the
	// one-shot capture it used before this existed.
	if err := w.startRecording(); err != nil {
		log.Printf("[aether] continuous capture unavailable, using one-shot: %v", err)
	}
	defer w.stopRecording()

	plan := w.planner.Parse(task)
	goal := plan.InteractiveGoal

	// Phase 1: the deterministic steps. Free, exact, and always first.
	if len(plan.Steps) > 0 {
		if w.executeSteps(plan.Actions(), "") {
			if goal == "" {
				w.emit(protocol.Response(fmt.Sprintf(
					"Done: Completed %d automation steps.", len(plan.Steps))))
				return
			}
		} else {
			if w.killed() {
				return
			}
			// The remaining steps were written for a desktop that no longer
			// exists. Whatever is left of the task is the next phase's problem.
			if goal == "" {
				goal = task
			}
		}
	} else if goal == "" {
		// Nothing parsed at all, so the whole sentence is the remainder.
		goal = task
	}

	// Phase 2: the model breaks down whatever the regex could not.
	if goal != "" {
		goal = w.planRemainder(goal)
	}

	// Phase 3: the interaction loop, for anything still unresolved.
	if goal != "" {
		log.Printf("[aether] entering interaction loop for goal: %s", goal)
		w.emit(protocol.Status("Interacting: " + goal))
		w.runInteractionLoop(goal)
	}
}

// planRemainder asks the model to turn what the regex planner could not parse
// into concrete steps, and runs them.
//
// This is the phase that makes an unfamiliar sentence work, and it used to be
// reachable only when the regex planner matched *nothing at all*. A task that
// partly parsed — the common case, and every compound sentence — skipped it
// entirely and dropped its remainder on the vision loop, which is the slowest
// and least reliable path in the system and the only one bounded by the vision
// model's tokens-per-minute ceiling.
//
// Running it on the leftover rather than the whole task is what makes it worth
// having: the model is asked only about the part nothing else could do, with
// the desktop described as *text* — the frontmost app, what else is running,
// the labels on screen. A step it can work out from that costs one cheap text
// call instead of a screenshot per step.
//
// Returns what is still left for the vision loop, or "" when the plan finished
// the job outright.
func (w *Worker) planRemainder(goal string) string {
	if !w.reason.Available() {
		return goal
	}

	log.Printf("[aether] asking the model to break down: %s", goal)
	w.emit(protocol.Status("Reading the screen …"))
	screen := w.observeScreen()
	w.emit(protocol.Status("Working out the steps …"))

	steps := w.reason.PlanTask(goal, w.recall(goal), screen, w.shortcutsFor(goal))
	if len(steps) == 0 {
		log.Print("[aether] the model produced no steps — handing the goal to the screen")
		return goal
	}

	actions := make([]dispatch.Action, len(steps))
	for i, s := range steps {
		actions[i] = dispatch.Action(s)
	}
	log.Printf("[aether] the model broke it into %d steps", len(actions))

	ok, stop := w.runPlan(actions, goal, !claimsDone(actions))
	if stop {
		// Declined, or blocked and said so. Handing the same goal on would have
		// the vision loop carry out the thing that was just refused.
		return ""
	}
	if !ok {
		// A step that did not land leaves the desktop somewhere the rest of the
		// plan was not written for. The loop can see where it actually ended
		// up; this cannot.
		return goal
	}

	// The prompt tells the model to stop at the first step whose result it
	// cannot predict, so a plan running out is *not* the same as one finishing.
	// Only an explicit "done" claims the goal is met — without that distinction
	// every short plan would look like a completed task.
	if claimsDone(actions) {
		w.emit(protocol.Response(fmt.Sprintf(
			"Done: Completed %d planned automation steps.", len(actions))))
		return ""
	}
	log.Print("[aether] the plan ran out before the goal — handing the rest to the screen")
	return goal
}

// Complexity is how much of the user's desktop a plan will change before they
// get a chance to object to it.
//
// Derived, never asked for. Every input below is state the planner already
// produced, so the verdict costs no model call and cannot be wrong in the way a
// model's self-assessment can — a rating has nothing grounding it, while a step
// count is a fact.
type Complexity int

const (
	// Simple: the regex planner consumed the whole task. Deterministic,
	// zero-cost, and nothing was guessed.
	Simple Complexity = iota
	// Moderate: the model planned a short run and believes it finishes the job.
	Moderate
	// Complex: long, unfinished, or headed for the screen. Needs approval.
	Complex
)

func (c Complexity) String() string {
	switch c {
	case Simple:
		return "simple"
	case Moderate:
		return "moderate"
	default:
		return "complex"
	}
}

// rateComplexity judges a model-produced plan.
//
// goalRemains is whether anything is still left for the interaction loop after
// these steps. A task that reaches that loop is Complex by definition: the loop
// is entered precisely when nothing could predict the outcome, which is the
// honest meaning of the word.
func rateComplexity(actions []dispatch.Action, goalRemains bool) Complexity {
	if goalRemains {
		return Complex
	}
	if len(actions) > config.ComplexPlanSteps {
		return Complex
	}
	// A plan that simply runs out is read as "there is more to do that you
	// could not see" — the same reading claimsDone already encodes.
	if !claimsDone(actions) {
		return Complex
	}
	return Moderate
}

// claimsBlocked reports the model's stated reason for stopping, and where.
//
// The sentence is returned verbatim. It is the model's own account of what it
// cannot do, and re-describing it would let a summary drift from the reason —
// the same rule the episodic spec applies to replayed steps.
func claimsBlocked(actions []dispatch.Action) (string, int, bool) {
	for i, a := range actions {
		if a.Kind() == "blocked" {
			return a.Str("text", "reasoning"), i, true
		}
	}
	return "", 0, false
}

// renderPlan turns a plan into the numbered list the user is shown.
//
// Written in Go rather than asked of a model. This is one of the three messages
// that make Aether read as if it knows what it is doing, and a message that
// matters is not left at the mercy of sampling — the same reasoning acknowledge
// already records for memory confirmations.
func renderPlan(actions []dispatch.Action) string {
	var b strings.Builder
	n := 0
	for _, a := range actions {
		kind := a.Kind()
		if kind == "done" || kind == "blocked" {
			continue
		}
		n++
		line := a.Str("reasoning")
		if line == "" {
			line = strings.TrimSpace(kind + " " + a.Str("text", "app", "url"))
		}
		fmt.Fprintf(&b, "  %d. %s\n", n, line)
	}
	return b.String()
}

// runPlan gates a plan on its complexity, then executes it.
//
// Three outcomes, because the caller does three different things with them:
//
//   - ok, not stop — every step landed.
//   - not ok, not stop — a step did not land. The rest of the plan was written
//     for a desktop that no longer exists, so whatever is left is the vision
//     loop's problem; it can see where things actually ended up.
//   - stop — the user declined, or the model said it is blocked. Handing the
//     same goal on to the vision loop would have the slowest path in the system
//     carry out the very thing that was just refused.
func (w *Worker) runPlan(actions []dispatch.Action, goal string, goalRemains bool) (ok, stop bool) {
	verdict := rateComplexity(actions, goalRemains)
	log.Printf("[aether] plan for %q rated %s: %d steps, goal remains=%v",
		goal, verdict, len(actions), goalRemains)

	if verdict != Complex {
		return w.executeSteps(actions, " (planned)"), false
	}

	reason, blockedAt, blocked := claimsBlocked(actions)
	runnable := actions
	if blocked {
		runnable = actions[:blockedAt]
	}

	var summary string
	switch {
	case blocked && len(runnable) == 0:
		// Nothing at all can be done. Say so and stop; there is no partial to
		// offer, and a confirmation prompt with an empty plan under it is worse
		// than a plain sentence.
		w.emit(protocol.Response(reason))
		return false, true

	case blocked:
		summary = fmt.Sprintf("%s\n\nI can still do this much:\n%s\n↵ do that part · esc cancel",
			reason, renderPlan(runnable))

	default:
		tail := ""
		if goalRemains {
			tail = "  …then I'll work the rest out from the screen.\n"
		}
		summary = fmt.Sprintf("This looks like a complex one. Here's my plan:\n%s%s\n↵ to run · esc to cancel",
			renderPlan(runnable), tail)
	}

	approved := w.askConfirmation(summary)
	// Back out of the way before anything is captured or clicked: the prompt
	// revealed the bar, and the next frame would otherwise be a picture of it.
	w.hideBar()

	if !approved {
		w.emit(protocol.Response("Cancelled — I didn't run that plan."))
		return false, true
	}

	ok = w.executeSteps(runnable, " (approved)")
	if ok && blocked {
		// The part that was possible is done, and the reason the rest is not is
		// the model's own sentence, repeated rather than re-described.
		w.emit(protocol.Response("Done with my part. " + reason))
		return true, true
	}
	return ok, false
}

// claimsDone reports whether a plan ended by declaring the goal reached.
func claimsDone(actions []dispatch.Action) bool {
	for _, a := range actions {
		if a.Kind() == "done" {
			return true
		}
	}
	return false
}

// hideBar gets Aether off the screen and lets the desktop settle behind it.
func (w *Worker) hideBar() {
	w.emit(protocol.HideWindow())
	time.Sleep(400 * time.Millisecond)
}

// observeScreen describes the desktop as it is right now, for the planner.
//
// Text only. The frame is captured and read here but never sent anywhere: the
// vision call belongs to the interaction loop, and this is the cheap look that
// stops a plan being written blind.
func (w *Worker) observeScreen() string {
	return w.describeDesktop(w.desktop.InteractiveElements(), "")
}

// describeDesktop names the frontmost app, everything else running, and the
// text visible on screen.
//
// The running-app list is what separates "closed" from "open but behind
// something" — a distinction a screenshot cannot make on its own, and the one
// that decides whether a step should launch an app or just switch to it.
//
// frontApp is passed in by the interaction loop, which already looked it up
// this step.
func (w *Worker) describeDesktop(elements []sys.UIElement, frontApp string) string {
	front := frontApp
	if front == "" {
		front = w.desktop.FrontmostApp()
	}
	if front == "" {
		front = "unknown"
	}

	var running []string
	for _, name := range w.desktop.RunningApps() {
		if name != front {
			running = append(running, name)
		}
	}

	log.Printf("[aether] desktop observation: front=%s, %d other apps running, %d elements",
		front, len(running), len(elements))

	lines := []string{"Frontmost app: " + front}
	if len(running) > 0 {
		lines = append(lines, "Also running (open, not in front): "+strings.Join(running, ", "))
	}
	lines = append(lines,
		"Anything not named above is closed.",
		sys.FormatElements(elements))
	return strings.Join(lines, "\n")
}

// executeSteps runs actions in order, reporting false if one failed or the run
// was aborted.
//
// Shared by the deterministic planner and the model planner: both arrive as the
// same type, and running them through two near-identical loops meant every fix
// to one silently skipped the other.
//
// The caller hides the bar; this only runs the steps.
func (w *Worker) executeSteps(actions []dispatch.Action, label string) bool {
	total := len(actions)
	for i, action := range actions {
		if w.killed() {
			w.emit(protocol.Errorf("Task aborted via kill switch."))
			return false
		}

		kind := action.Kind()
		reasoning := action.Str("reasoning")
		w.emit(protocol.Status(fmt.Sprintf("Step %d/%d%s: %s", i+1, total, label, reasoning)))
		log.Printf("[aether] step %d/%d%s: [%s] %s", i+1, total, label, kind, reasoning)

		var result string
		if kind == "shell" {
			// A shell step raises its own confirmation, even inside a plan the
			// user already approved. That approval was of the plan's *shape*;
			// it was not of a command string they never read. The dispatcher
			// refuses an unconfirmed command outright, so a step routed
			// straight through Do could only ever fail — this is the same path
			// perform takes on the vision loop, and the only place "confirmed"
			// is ever set.
			record, ok := w.runShell(action, reasoning)
			if !ok {
				// Declined, or cancelled at the prompt. Either way the rest of
				// the plan was written for a machine this one did not change.
				return false
			}
			result = record
		} else {
			result = w.dispatch.Do(action)
			log.Printf("[aether]   → %s", result)
		}

		// A blind plan has no way to notice it went wrong, so this is the only
		// place a failed step can stop the rest from firing into whatever
		// window the failure left in front.
		if dispatch.Failed(result) {
			log.Printf("[aether] step %d/%d%s did not land: %s", i+1, total, label, result)
			return false
		}

		if total > 1 {
			w.emit(protocol.Progress((i + 1) * 100 / total))
		}
		if kind != "wait" {
			time.Sleep(config.LoopDelay)
		}
	}
	return true
}
