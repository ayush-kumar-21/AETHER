package worker

import (
	"encoding/json"
	"fmt"
	"log"
	"strings"
	"time"

	"github.com/azuredrive/aether/backend/classifier"
	"github.com/azuredrive/aether/backend/config"
	"github.com/azuredrive/aether/backend/dispatch"
	"github.com/azuredrive/aether/backend/llm"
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

	// Phase 0: a way that worked before.
	//
	// Keyed on the whole request, because that is the key the whole episode is
	// recorded under — `learn` files `episode.task`, which is what the user
	// actually typed. Looking it up under the planner's *remainder* instead
	// read a key nothing is ever written to, and only appeared to work when the
	// remainder happened to resemble the whole sentence.
	//
	// Ahead of the planner rather than after it, for the same reason: the
	// stored sequence already contains whatever the planner contributed the
	// last time this ran, so parsing first and then replaying would do that
	// part twice. A replay that fails falls straight through to the planner
	// below, which is the path this is trying to save rather than replace.
	if w.replayLearned(task) {
		return
	}

	plan := w.planner.Parse(task)
	goal := plan.InteractiveGoal

	// Phase 1: the deterministic steps. Free, exact, and always first.
	if len(plan.Steps) > 0 {
		ok, extra := w.executeSteps(plan.Actions(), "")
		if ok {
			if goal == "" {
				w.emit(protocol.Response(w.withNotice(task,
					completionMessage(len(plan.Steps), "", extra), extra)))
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

	// Whatever the user has said about how this should be done, folded into the
	// goal for the phases that ask a model. Looked up under `task` and appended
	// to `goal` — the notes are filed against what the user typed, and the goal
	// is only the part still to do.
	goal = w.withCorrections(task, goal)

	// Phase 2: break what is left into pieces that are each one action, then
	// plan and run each piece.
	//
	// A goal the trained model already calls atomic comes back as itself, so
	// the common case is the single planRemainder call this used to be.
	for _, leaf := range w.decompose(goal, 0) {
		if w.killed() {
			return
		}

		rest := w.planRemainder(leaf)

		// Phase 3: the interaction loop, for anything still unresolved.
		if rest != "" {
			log.Printf("[aether] entering interaction loop for goal: %s", rest)
			w.emit(protocol.Status("Interacting: " + rest))
			w.runInteractionLoop(rest)
		}
	}
}

// How well a remembered process has to have worked before it is replayed
// instead of re-derived.
//
// 0.6 with at least two runs behind it means two clean successes, or three
// successes against one failure. Below that Aether still *knows* the process —
// it is on disk and RecallProcess will still offer it — it just will not act on
// it unprompted. The asymmetry is on purpose: being slow is an annoyance and
// doing the wrong thing to someone's desktop is not.
const (
	processTrust   = 0.6
	processMinRuns = 2
)

// knowsHowTo reports whether there is a proven way of carrying out this
// request — the routing half of the same question replayLearned asks.
func (w *Worker) knowsHowTo(task string) bool {
	if w.memory == nil {
		return false
	}
	p, found := w.memory.RecallProcess(task)
	return found && p.Attempts() >= processMinRuns && p.Confidence() >= processTrust
}

// replayLearned carries out a task the way it worked last time, if there is a
// way it worked last time.
//
// Returns false when there is nothing trustworthy to replay, or when the replay
// failed — in which case the caller falls through to planning it from scratch,
// and the failure has already been recorded against the variant that failed. A
// recipe an app update broke therefore costs one wasted attempt, once, and then
// stops being chosen.
func (w *Worker) replayLearned(goal string) bool {
	if w.memory == nil {
		return false
	}
	p, found := w.memory.RecallProcess(goal)
	if !found || p.Attempts() < processMinRuns || p.Confidence() < processTrust {
		return false
	}
	var actions []dispatch.Action
	if err := json.Unmarshal([]byte(p.Steps), &actions); err != nil || len(actions) == 0 {
		return false
	}

	log.Printf("[aether] replaying learned process for %q (%d/%d runs, confidence %.2f)",
		p.Task, p.Successes, p.Attempts(), p.Confidence())
	w.emit(protocol.Status("Doing this the way that worked last time …"))

	ok, extra := w.executeSteps(actions, " (remembered)")
	if !ok {
		// Not an error the user needs to see: the ordinary path is about to run
		// and will do the task properly. The failure is already on the episode,
		// so the variant loses confidence either way.
		log.Printf("[aether] the remembered way did not work; planning it afresh")
		return false
	}
	w.emit(protocol.Response(w.withNotice(goal,
		completionMessage(len(actions), "", extra), extra)))
	return true
}

// isAtomic is the trained atomicity test, held as a variable for the same
// reason frameMoved is: a test that wants to drive the recursion's *shape*
// should not also be asserting what the model currently thinks of a
// particular sentence. The two failures are unrelated and reading one as the
// other wastes the next person's afternoon.
var isAtomic = classifier.IsAtomic

// decompose breaks a goal into leaves that are each one action.
//
// The planner decomposes in one flat pass — splitSubtasks, then parseSingle —
// and hands whatever it could not parse to the vision loop whole. A goal that
// is still three actions wide therefore arrives at the screen as one, and the
// loop starts clicking at an outcome rather than performing a step. This is
// the second pass, and the recursion the planner never had.
//
// Every exit returns the goal unchanged as a single leaf, so a task that
// cannot or need not be split behaves exactly as it did before this existed —
// no extra model call, no change in what runs. Only a goal the trained model
// calls composite pays for a split.
//
// Termination has three independent guards, because this is a loop that spends
// a model call per turn on a machine the user is sitting in front of:
//
//   - depth, capped at config.MaxDecomposeDepth;
//   - atomicity, from the trained model — a leaf that is one action is done;
//   - progress, checked here — a split that returns the parent, or returns
//     fewer than two pieces, has learned nothing and asking again would ask
//     the identical question.
func (w *Worker) decompose(goal string, depth int) []string {
	goal = strings.TrimSpace(goal)
	if goal == "" {
		return nil
	}
	if depth >= config.MaxDecomposeDepth || isAtomic(goal) {
		return []string{goal}
	}

	parts := w.reason.Decompose(goal)
	if len(parts) < 2 {
		return []string{goal}
	}
	log.Printf("[aether] broke %q into %d sub-goals (depth %d)", goal, len(parts), depth)

	var leaves []string
	for _, part := range parts {
		if w.killed() {
			return leaves
		}
		leaves = append(leaves, w.decompose(part, depth+1)...)
	}
	return leaves
}

// planRemainder asks the model to turn what the regex planner could not parse
// into concrete steps, and runs them.
//
// This is the phase that makes an unfamiliar sentence work, and it used to be
// reachable only when the regex planner matched *nothing at all*. A task that
// partly parsed — the common case, and every compound sentence — skipped it
// entirely and dropped its remainder on the vision loop, which is the slowest
// and least reliable path in the system — a full multimodal inference per
// step, against a screenshot, up to MaxVisionSteps times.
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

	ok, stop, extra := w.runPlan(actions, goal, !claimsDone(actions))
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

	if planAnswered(actions, extra) {
		w.emit(protocol.Response(w.withNotice(goal,
			completionMessage(len(actions), " planned", extra), extra)))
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
func (w *Worker) runPlan(actions []dispatch.Action, goal string, goalRemains bool) (ok, stop bool, extra []string) {
	verdict := rateComplexity(actions, goalRemains)
	log.Printf("[aether] plan for %q rated %s: %d steps, goal remains=%v",
		goal, verdict, len(actions), goalRemains)

	if verdict != Complex {
		ok, extra := w.executeSteps(actions, " (planned)")
		return ok, false, extra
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
		return false, true, nil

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
		return false, true, nil
	}

	ok, extra = w.executeSteps(runnable, " (approved)")
	if ok && blocked {
		// The part that was possible is done, and the reason the rest is not is
		// the model's own sentence, repeated rather than re-described.
		msg := "Done with my part. " + reason
		if len(extra) > 0 {
			msg = strings.Join(extra, "\n\n") + "\n\n" + msg
		}
		w.emit(protocol.Response(msg))
		return true, true, extra
	}
	return ok, false, extra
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

// planAnswered reports whether a successfully executed plan resolved the
// goal, even without an explicit "done" step.
//
// claimsDone is the model's own signal; extra is a second, independent one —
// search_files or shell already produced the actual answer, and there is
// nothing left on screen for the vision loop to act on. Handing the goal on
// regardless is how "search for images on my desktop" (a correct, honest "no
// images here") turned into a minute of clicking random elements of whatever
// happened to be frontmost, hunting for a screen match to a goal that had
// already been answered. The model dropping the closing "done" step is a
// prompt-following gap worth narrowing on its own, but the fallback this
// guards must be right regardless of whether that gap ever fully closes.
func planAnswered(actions []dispatch.Action, extra []string) bool {
	return claimsDone(actions) || len(extra) > 0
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
//
// extra collects the result of every step whose value to the user is *in*
// that result rather than in a changed screen — search_files and shell are
// the two so far. Without this a plan of exactly "search_files, done" ran a
// real query and then reported only "Done: Completed 2 automation steps.",
// discarding the one thing the task actually asked for; shell had the same
// gap for anything read-oriented ("check disk space") rather than
// change-oriented ("empty the trash").
func (w *Worker) executeSteps(actions []dispatch.Action, label string) (ok bool, extra []string) {
	total := len(actions)
	for i, action := range actions {
		if w.killed() {
			w.emit(protocol.Errorf("Task aborted via kill switch."))
			return false, extra
		}

		kind := action.Kind()
		reasoning := action.Str("reasoning")
		w.emit(protocol.Status(fmt.Sprintf("Step %d/%d%s: %s", i+1, total, label, reasoning)))
		log.Printf("[aether] step %d/%d%s: [%s] %s", i+1, total, label, kind, reasoning)
		// Recorded before the call rather than after it: a step that hangs or
		// panics still happened to the desktop, and a process that omits it
		// would be replayed against a machine in a state it never saw.
		w.episode.did(action)

		var result string
		if kind == "shell" {
			// A shell step raises its own confirmation, even inside a plan the
			// user already approved. That approval was of the plan's *shape*;
			// it was not of a command string they never read. The dispatcher
			// refuses an unconfirmed command outright, so a step routed
			// straight through Do could only ever fail — this is the same path
			// perform takes on the vision loop, and the only place "confirmed"
			// is ever set.
			record, confirmed := w.runShell(action, reasoning)
			if !confirmed {
				// Declined, or cancelled at the prompt. Either way the rest of
				// the plan was written for a machine this one did not change.
				return false, extra
			}
			result = record
			extra = append(extra, result)
		} else {
			result = w.dispatch.Do(action)
			log.Printf("[aether]   → %s", result)
			if kind == "search_files" {
				extra = append(extra, result)
			}
		}

		// A blind plan has no way to notice it went wrong, so this is the only
		// place a failed step can stop the rest from firing into whatever
		// window the failure left in front.
		if dispatch.Failed(result) {
			log.Printf("[aether] step %d/%d%s did not land: %s", i+1, total, label, result)
			return false, extra
		}

		if total > 1 {
			w.emit(protocol.Progress((i + 1) * 100 / total))
		}
		if kind != "wait" {
			time.Sleep(config.LoopDelay)
		}
	}
	return true, extra
}

// withNotice appends something Aether noticed but was not asked for, when
// there is anything worth appending — which there usually is not.
//
// Appended to the reply the task was going to send anyway, rather than
// emitted as a second message. That is the whole reason this is safe to turn
// on: it cannot interrupt. Aether stays silent until spoken to, and the only
// thing that changes is that the answer occasionally carries one more
// sentence. A separate unprompted event would need a notification surface, a
// threshold, and a way to mute it — a different feature, and a bigger one.
//
// Guarded three ways, because the model's judgement alone is not enough:
// the reasoning model is asked (not the 3B one, which cannot hold a bar this
// fine), the answer must survive an exact-match check for the refusal token,
// and anything longer than a sentence is dropped as the essay it was asked
// not to write.
func (w *Worker) withNotice(task, outcome string, observed []string) string {
	// No material, no remark, and no model call to decide that. A task that
	// opened an app and typed into it produced nothing Aether *observed* —
	// it only did what it was told — so there is nothing to notice and
	// nowhere for a genuine remark to come from. Asking anyway would spend a
	// reasoning call after every task in the product to be told "NOTHING",
	// which is most of a second-and-a-half of silence bought at full price.
	//
	// observed is executeSteps' extra: the output of the steps whose value is
	// in what they returned rather than in what they changed — a search's
	// results, a shell command's output. That is exactly the material a
	// remark could be about.
	if len(observed) == 0 {
		return outcome
	}
	notice := w.notice(task, outcome)
	if notice == "" {
		return outcome
	}
	log.Printf("[aether] volunteered: %s", notice)
	return outcome + "\n\n" + notice
}

// notice returns the volunteered sentence, or "" for silence.
func (w *Worker) notice(task, outcome string) string {
	if !w.reason.Available() {
		return ""
	}

	// Deliberately without the memory recall block that every other model
	// call here carries.
	//
	// It was included so a remark could catch a conflict with something the
	// user had said earlier, and it silenced the feature outright. Measured
	// against an identical search result: 4 runs out of 4 volunteered the
	// duplicate files with no recall attached, 3 out of 3 answered NOTHING
	// with it — before *and* after moving it ahead of the outcome, so it is
	// the presence of those facts rather than their position. Given a block
	// headed "what you know about this user", the model reads the question as
	// "does any of this bear on what you know about them", and a folder of
	// images bears on nothing it was told about their sister.
	//
	// The conflict-with-memory case was the weakest of the three this feature
	// is for, and it is the only one that needed recall. Trading it for the
	// other two working is the right way round.
	action := w.reason.Infer([]llm.Message{
		llm.TextMessage("system", config.PromptNotice),
		llm.TextMessage("user", "The user asked: "+task+"\n\nWhat happened:\n"+outcome),
	}, true, config.NoticeMaxTokens)

	// Deliberately not replyText: that falls back to the model's "reasoning"
	// when "text" is empty, which is right for a conversational answer — a
	// model that returned only its reasoning still said something useful — and
	// wrong here. An empty text *is* this call's answer, and the reasoning
	// field holds the justification for staying quiet ("nothing worth adding"),
	// which would then be volunteered as though it were the observation.
	text, _ := action["text"].(string)
	notice := strings.TrimSpace(text)
	if notice == "" || llm.IsFailureReply(notice) {
		return ""
	}
	// The refusal token, however it arrives — on its own, punctuated, or
	// wrapped in the sentence the model could not resist adding around it.
	if strings.Contains(strings.ToUpper(notice), config.NothingToAdd) {
		return ""
	}
	// One sentence was the instruction. A reply that ran past it is one that
	// stopped following the brief, and the brief is the only thing keeping
	// this from commenting on everything.
	if len([]rune(notice)) > config.NoticeMaxChars {
		log.Printf("[aether] dropped an over-long notice (%d chars): %s",
			len([]rune(notice)), notice)
		return ""
	}
	return notice
}

// completionMessage is what a plan reports back once every step landed.
//
// extra is shown *instead of* the generic step count when present: a user
// who asked to find their PDFs wants the list of PDFs, not confirmation that
// "2 automation steps" occurred. The generic message is the right one only
// when nothing a step produced was worth surfacing on its own.
func completionMessage(steps int, label string, extra []string) string {
	if len(extra) > 0 {
		return strings.Join(extra, "\n\n")
	}
	return fmt.Sprintf("Done: Completed %d%s automation steps.", steps, label)
}
