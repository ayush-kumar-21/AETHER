package worker

import (
	"fmt"
	"log"
	"regexp"
	"strconv"
	"strings"
	"time"

	"github.com/azuredrive/aether/backend/config"
	"github.com/azuredrive/aether/backend/dispatch"
	"github.com/azuredrive/aether/backend/llm"
	"github.com/azuredrive/aether/backend/protocol"
	"github.com/azuredrive/aether/backend/sys"
)

// The interaction loop.
//
// Each step captures the screen exactly once and gets two things out of it: the
// image, and the position of every string the platform's text detector could
// read in it. Both go to the model together with the desktop description —
// frontmost app, what else is running — and what has already been tried. The
// model reads the screen; the detector supplies the coordinates. Splitting the
// job that way is what keeps clicks landing where they were aimed.
//
// This used to ask System Events for the frontmost window's accessibility tree
// through osascript. That cost a subprocess and an Apple Event round trip on
// every step, only ever saw one window of one app, needed a permission of its
// own, and returned nothing at all for anything not natively accessible —
// having taken just as long to do it.
//
// Two cheaper paths come first on each step, so the common case costs nothing:
// an unambiguous label match clicks straight away, and a failed capture
// degrades to the model picking from the element list alone.
//
// The screenshot never leaves this file. It is not logged, not added to the
// history, and its reference is dropped before the next iteration, so only the
// current frame is ever resident.

func (w *Worker) runInteractionLoop(goal string) {
	var history []string
	var lastScreen *screenState
	stalled := 0

	// Two budgets, not one. stalled counts "nothing happened"; misfired counts
	// "the wrong thing happened". Folding them together would apply a limit
	// tuned for dead controls to a case that legitimately needs a recovery step
	// or two.
	pendingExpect := ""
	misfired := 0

	for stepNum := 1; stepNum <= config.MaxVisionSteps; stepNum++ {
		if w.killed() {
			w.emit(protocol.Errorf("Task aborted via kill switch."))
			return
		}

		// Give the UI a moment to react before reading it, but only a moment:
		// the slow case is handled by reading twice, not by making every step
		// wait for it.
		time.Sleep(config.SettleDelay)

		frontApp := w.desktop.FrontmostApp()
		where := frontApp
		if where == "" {
			where = "the screen"
		}
		w.emit(protocol.Status(fmt.Sprintf("Reading %s (%d/%d)…",
			where, stepNum, config.MaxVisionSteps)))

		shot := w.readScreen(stepNum, where)
		screen := newScreenState(frontApp, shot.Elements)

		// The capture stream's ring covers the whole settle window rather than
		// sampling its two ends, so a transition that started and finished
		// inside it is visible here and nowhere else. It is read as a veto and
		// never as a verdict: when it says the screen moved, everything below is
		// skipped; when it says nothing, nothing below changes.
		moved := ringMoved(w.recentFrames())

		// A screen that has not moved is either a dead control or an app that
		// has not caught up yet, and those want opposite responses. Buy one
		// longer look before believing the first reading — a cold window or a
		// spinner is the common false positive, and calling it a stall spends
		// the budget on an app that was about to work.
		if !moved && lastScreen != nil && screen.equal(*lastScreen) && len(history) > 0 {
			time.Sleep(config.SettleRetryDelay)
			frontApp = w.desktop.FrontmostApp()
			shot = w.readScreen(stepNum, where)
			screen = newScreenState(frontApp, shot.Elements)
		}
		elements := shot.Elements

		// Did the last action actually do anything? The prompt already tells
		// the model not to repeat what changed nothing, but it had no way to
		// know what changed nothing — it was being asked to judge the effect of
		// an action from a single frame.
		if !moved && lastScreen != nil && screen.equal(*lastScreen) && len(history) > 0 {
			stalled++
			history[len(history)-1] += "  [the screen did not change]"
			log.Printf("[aether] step %d changed nothing on screen (%d in a row)", stepNum, stalled)
			if stalled >= config.VisionStallLimit {
				w.emit(protocol.Response(fmt.Sprintf(
					"I'm stuck on '%s'. My last %d actions changed nothing on "+
						"screen — the last was: %s. Tell me what to try instead "+
						"and I'll pick it up from here.",
					goal, stalled, history[len(history)-1])))
				return
			}
		} else {
			stalled = 0
		}
		lastScreen = &screen

		// 1. Unambiguous label match — no model call at all. The threshold is
		//    high on purpose: a loose match here is a confident click on the
		//    wrong control, which is worse than asking.
		if len(elements) > 0 {
			if target, ok := sys.FindBestMatch(elements, goal, config.FastMatchThreshold); ok &&
				!alreadyClicked(history, target.Label()) {
				history = append(history, w.clickElement(target, goal, stepNum))
				// This path makes no prediction, so it clears any pending one
				// rather than leaving it for a later step to judge against a
				// screen two actions further on.
				pendingExpect = ""
				continue
			}
		}

		action := w.decideAction(goal, shot, elements, history, stepNum, frontApp)
		if action == nil {
			front := frontApp
			if front == "" {
				front = "unknown"
			}
			w.emit(protocol.Response(fmt.Sprintf(
				"I could not work out how to '%s'. The frontmost app is %s.", goal, front)))
			return
		}

		// The verdict on the *previous* step, read before this step's own
		// outcome is appended. It rides the reply that was going to be made
		// anyway, so verification costs no extra call and no extra latency.
		if pendingExpect != "" {
			if met, stated := action.TriBool("prev_met"); stated && !met {
				misfired++
				history[len(history)-1] += "  [expectation not met: " + pendingExpect + "]"
				log.Printf("[aether] step %d did not do what step %d expected (%d in a row): %s",
					stepNum, stepNum-1, misfired, pendingExpect)
				if misfired >= config.VisionMisfireLimit {
					w.emit(protocol.Response(fmt.Sprintf(
						"I don't think I'm getting anywhere with '%s'. My last %d "+
							"actions didn't do what I expected — most recently I "+
							"expected %s. Tell me what to try instead and I'll pick "+
							"it up from here.", goal, misfired, pendingExpect)))
					return
				}
			} else if stated && met {
				misfired = 0
			}
		}

		outcome, ok := w.perform(action, elements, goal, stepNum)
		if !ok {
			return // terminal action — done, ask, refused or aborted
		}
		history = append(history, outcome)

		// Anything but a non-empty string means "no prediction", which leaves
		// the counter untouched — the degraded paths that synthesise an action
		// carry no expectation, and verification stays additive.
		pendingExpect = action.Str("expect")

		if len(history) > config.VisionHistorySteps {
			history = history[len(history)-config.VisionHistorySteps:]
		}
	}

	last := "nothing"
	if len(history) > 0 {
		last = history[len(history)-1]
	}
	w.emit(protocol.Response(fmt.Sprintf(
		"I ran out of steps (%d) working on '%s'. Last thing I did: %s.",
		config.MaxVisionSteps, goal, last)))
}

// readScreen captures the screen once and reports what is legible in it.
//
// One capture answers both questions the step has: what the model looks at, and
// where everything in it is. A failed capture is logged and returns a zero
// Screenshot rather than ending the run — the loop degrades to the model
// grounding coordinates off nothing, says so, and gives up on its own budget.
func (w *Worker) readScreen(stepNum int, where string) sys.Screenshot {
	shot, err := w.desktop.CaptureScreen()
	if err != nil {
		log.Printf("[aether] screen capture failed: %v", err)
	}
	log.Printf("[aether] step %d: %d labels readable in %s",
		stepNum, len(shot.Elements), where)
	return shot
}

// frameMoved is sys.FrameMoved behind a variable.
//
// The only seam this file needs: the perceptual thumbnail that comparison reads
// is unexported, so no test outside package sys can build two frames that
// genuinely differ, and the "the ring saw movement" branch would never be
// exercised anywhere.
var frameMoved = sys.FrameMoved

// ringMoved reports whether any retained frame differs from the newest one.
//
// A veto on the stall check and never a source of one. The comparison is a
// perceptual reduction of the whole display, and it is deliberately blunt: a
// 200×400pt menu opening reads as a difference of 8 and a 500×300pt dialog as
// 17, but a 120×60pt popover reads 0 — it moves too few pixels at that scale to
// register at all. So this can say "something definitely moved" and can never
// say "nothing moved".
//
// Which way round that runs is the whole design. Letting a silent ring assert a
// stall would make Aether give up on any task whose UI changes are small, which
// is most dialogs and every popover. False means undecided: the caller keeps the
// double-read and the label comparison it had before the stream existed, and the
// ring can only ever add sensitivity to them.
//
// Fewer than two frames is no stream, or a stream that has not delivered twice
// yet. There is nothing to compare and nothing may be claimed.
func ringMoved(ring []sys.Screenshot) bool {
	if len(ring) < 2 {
		return false
	}
	newest := ring[len(ring)-1]
	for _, frame := range ring[:len(ring)-1] {
		if frameMoved(frame, newest) {
			return true
		}
	}
	return false
}

// screenSameFraction is how much of the label set has to survive a step for
// the screen to count as unchanged.
//
// This used to be exact string equality, which was right when the labels came
// from an accessibility tree: that reported a window's declared controls, and
// they only changed when something actually happened. Read off the pixels they
// do not hold still — the menu-bar clock ticks, a caret blinks a line into and
// out of legibility, a progress figure counts up — so exact equality would
// report "the screen changed" on every step forever, the stall budget would
// never fire again, and a run clicking a dead control would only end by
// exhausting all forty steps one full vision inference at a time.
//
// High enough that a real click — which opens a menu, swaps a pane, or moves
// focus — always lands well below it.
const screenSameFraction = 0.95

// screenState is what the loop compares to notice that nothing changed.
type screenState struct {
	front  string
	labels map[string]int
	total  int
}

func newScreenState(front string, elements []sys.UIElement) screenState {
	// A multiset, not a set: two buttons reading "Delete" are two facts about
	// the screen, and collapsing them hides one of them disappearing.
	labels := make(map[string]int, len(elements))
	for _, e := range elements {
		labels[e.Label()]++
	}
	return screenState{front: front, labels: labels, total: len(elements)}
}

// equal reports whether the screen is close enough to unchanged to count as a
// stall.
func (s screenState) equal(other screenState) bool {
	if s.front != other.front || s.total != other.total {
		return false
	}
	if s.total == 0 {
		return true
	}

	shared := 0
	for label, n := range s.labels {
		if m := other.labels[label]; m < n {
			shared += m
		} else {
			shared += n
		}
	}
	return float64(shared)/float64(s.total) >= screenSameFraction
}

// alreadyClicked reports whether the fast path already tried this label.
//
// An exact label match that changed nothing will match just as exactly next
// time round, which is a loop that only the step budget ends.
func alreadyClicked(history []string, label string) bool {
	needle := "'" + label + "'"
	for _, entry := range history {
		if strings.Contains(entry, needle) {
			return true
		}
	}
	return false
}

// decideAction chooses the next action, preferring the screen-driven path.
//
// Three paths, each covering a failure the one above it cannot:
//
//  1. Two models. The vision model describes the screen; the reasoning model
//     decides from that description. Each does the half it is actually good
//     at — see llm.DescribeScreen for the failures that motivated splitting
//     them.
//  2. One model. The vision model both sees and decides. Used when the
//     reasoning model produced nothing from a perfectly good description,
//     which is a different fault from the vision model producing nothing.
//  3. No image at all: the capture failed, and the label list is all that is
//     left. Worse, because a list of strings cannot say which window is on
//     top, but still working.
func (w *Worker) decideAction(goal string, shot sys.Screenshot, elements []sys.UIElement,
	history []string, stepNum int, frontApp string) dispatch.Action {

	elementsText := w.describeDesktop(elements, frontApp)

	// An empty Base64 is a failed capture: the caller logged the reason and
	// carried on, and there is no image to reason about.
	if w.vision.Available() && shot.Base64 != "" {
		w.emit(protocol.Status(fmt.Sprintf("Reading the screen (%d/%d)…",
			stepNum, config.MaxVisionSteps)))

		shortcuts, commands := w.shortcutsFor(goal), w.commandsFor(goal)
		past, memory := strings.Join(history, "\n"), w.recall(goal)

		if screen := w.vision.DescribeScreen(goal, shot, elementsText); screen != "" {
			w.emit(protocol.Status(fmt.Sprintf("Working out the next step (%d/%d)…",
				stepNum, config.MaxVisionSteps)))
			if raw := w.reason.DecideFromScreen(goal, screen, elementsText,
				shortcuts, commands, past, memory); raw != nil {
				action := dispatch.Action(raw)
				// Coordinates came from the description, which was read off
				// *this* capture, so they convert against it while it is still
				// in scope — the caller sees logical points and nothing
				// downstream has to know that HiDPI displays exist.
				toLogicalCoords(action, shot)
				return action
			}
			log.Print("[aether] the screen was described but no action came back — " +
				"asking the vision model to decide directly")
		}

		raw := w.vision.DecideNextAction(goal, shot, elementsText,
			shortcuts, commands, past, memory)
		if raw != nil {
			action := dispatch.Action(raw)
			toLogicalCoords(action, shot)
			return action
		}
		log.Print("[aether] vision step returned nothing — falling back locally")
	}

	if len(elements) == 0 {
		return nil
	}

	// Text-only from here: the capture failed or the vision call came back
	// empty, and all that is left is the element list, so the reasoning model
	// takes over from the multimodal one.
	target, ok := w.pickElement(elements, goal)
	if !ok && w.reason.Available() {
		if idx, found := w.reason.UnstickInteraction(goal, elementsText); found {
			target, ok = sys.ElementAt(elements, idx)
		}
	}
	if !ok {
		return nil
	}
	return dispatch.Action{
		"action":    "click",
		"index":     target.Index,
		"reasoning": fmt.Sprintf("Clicking '%s' to achieve: %s", target.Label(), goal),
	}
}

// toLogicalCoords rewrites an action's x/y from the normalised grid into
// clickable points.
//
// Two conversions in one, because both sit between the model's answer and the
// cursor:
//
//   - the model answers on a VisionCoordGrid grid over the image, so the grid
//     units become captured pixels;
//   - the cursor moves in logical points. Pixels and points agree on an
//     ordinary display and differ by exactly the backing-scale factor on a
//     Retina one, so dispatching unconverted put every fallback click at double
//     its intended offset on the primary target platform — usually off the
//     screen entirely, which reads as "the model hallucinated coordinates"
//     rather than as a unit mismatch.
//
// Done here, at the one point where screenshot-derived coordinates enter the
// system, rather than in the dispatcher: coordinates that came from the
// detected label list are already logical and must not be scaled again.
func toLogicalCoords(action dispatch.Action, shot sys.Screenshot) {
	x, okX := action.Int("x")
	y, okY := action.Int("y")
	if !okX || !okY {
		return
	}
	px := float64(x) / config.VisionCoordGrid * float64(shot.Width)
	py := float64(y) / config.VisionCoordGrid * float64(shot.Height)
	lx, ly := shot.ToLogical(px, py)
	action["x"], action["y"] = lx, ly
	log.Printf("[aether] rescaled (%d, %d)/%d → (%d, %d) pt on %dx%d px at %.2f×",
		x, y, config.VisionCoordGrid, lx, ly, shot.Width, shot.Height, shot.Scale)
}

// perform carries out one chosen action.
//
// Returns a one-line record for the history. The second return is false when
// the task is over — finished, blocked on a question, or aborted.
func (w *Worker) perform(action dispatch.Action, elements []sys.UIElement,
	goal string, stepNum int) (string, bool) {

	kind := action.Kind()
	reasoning := action.Str("reasoning")

	// Everything the loop actually does goes into the episode, except the
	// bookkeeping verbs. "done" and "wait" describe the loop's own state rather
	// than a change to the desktop, and replaying them next time would teach
	// Aether to pause and then announce success without having done anything.
	if kind != "done" && kind != "wait" {
		w.episode.did(action)
	}

	switch kind {
	case "done":
		summary := action.Str("text")
		if summary == "" {
			summary = reasoning
		}
		if summary == "" {
			summary = goal
		}
		w.emit(protocol.Response("Done: " + summary))
		return "", false

	case "ask":
		question := action.Str("text")
		if question == "" {
			question = fmt.Sprintf("I need more detail before I can '%s'.", goal)
		}
		w.emit(protocol.Response(question))
		return "", false

	case "shell":
		return w.runShell(action, goal)
	}

	// Everything else is a desktop action. An index resolves through the
	// detected labels; raw coordinates only when there was nothing to resolve
	// against.
	step := action.Clone()
	var where string
	if kind == "launch" || kind == "open_url" {
		// These name their target outright, so there is no element to resolve
		// and no coordinate to fall back to.
		where = action.Str("app", "url", "text")
		if where == "" {
			where = "(nothing named)"
		}
	} else if kind == "search_files" {
		// Neither an element index nor a screen coordinate means anything for
		// a filesystem query — nothing about it is on screen at all.
		where = action.Str("kind")
		if text := action.Str("text"); text != "" {
			if where != "" {
				where += " \"" + text + "\""
			} else {
				where = text
			}
		}
		if where == "" {
			where = "files"
		}
	} else {
		idx, hasIdx := action.Int("index")
		if target, found := sys.ElementAt(elements, idx); hasIdx && found {
			step["x"], step["y"] = target.CenterX(), target.CenterY()
			where = "'" + target.Label() + "'"
		} else {
			x, _ := step.Int("x")
			y, _ := step.Int("y")
			where = fmt.Sprintf("(%d, %d)", x, y)
		}
	}

	w.emit(protocol.Status(fmt.Sprintf("%s %s (%d/%d)",
		title(strings.ReplaceAll(kind, "_", " ")), where, stepNum, config.MaxVisionSteps)))

	result := w.dispatch.Do(step)
	log.Printf("[aether]   → %s", result)

	if reasoning == "" {
		reasoning = "no reason given"
	}
	record := fmt.Sprintf("%s %s — %s → %s", kind, where, reasoning, result)
	// The expectation rides the history line into the next prompt, which is
	// where the model reads back what it predicted in order to judge it.
	if expect := action.Str("expect"); expect != "" {
		record += "  [expected: " + expect + "]"
	}
	return record, true
}

// runShell shows the command, waits for approval, then runs it.
//
// The command bar is hidden during automation, so it has to come back to ask —
// the confirmation request reveals it — and go away again afterwards, or the
// next screenshot is a picture of Aether sitting on top of the work.
func (w *Worker) runShell(action dispatch.Action, goal string) (string, bool) {
	command := action.Str("command", "text")
	if command == "" {
		return "shell — no command was given, nothing run.", true
	}

	lines := []string{"Run this command?", "  " + command}
	if reasoning := action.Str("reasoning"); reasoning != "" {
		lines = append(lines, "Why:  "+reasoning)
	}
	lines = append(lines, "↵ to run · esc to cancel")
	approved := w.askConfirmation(strings.Join(lines, "\n"))

	// Back out of the way before anything else is captured or clicked.
	w.hideBar()

	if !approved {
		w.emit(protocol.Response("Cancelled — I did not run: " + command))
		return "", false
	}

	w.emit(protocol.Status("Running: " + command))
	// "confirmed" is the dispatcher's gate, and this is the only place it is
	// ever set — directly on the result of the prompt above.
	step := action.Clone()
	step["action"], step["command"], step["confirmed"] = "shell", command, true

	result := w.dispatch.Do(step)
	log.Printf("[aether]   → %s", result)
	return fmt.Sprintf("shell '%s' toward %s → %s", command, goal, result), true
}

// clickElement clicks target directly — the no-model fast path.
func (w *Worker) clickElement(target sys.UIElement, goal string, stepNum int) string {
	w.emit(protocol.Status(fmt.Sprintf("Clicking %q (%d/%d)",
		target.Label(), stepNum, config.MaxVisionSteps)))

	result := w.dispatch.Do(dispatch.Action{
		"action":    "click",
		"x":         target.CenterX(),
		"y":         target.CenterY(),
		"text":      target.Label(),
		"reasoning": fmt.Sprintf("Clicking '%s' to achieve: %s", target.Label(), goal),
	})
	log.Printf("[aether]   → %s", result)
	return fmt.Sprintf("click '%s' (exact label match) → %s", target.Label(), result)
}

var digits = regexp.MustCompile(`\d+`)

// pickElement asks the text model to choose from a numbered list.
func (w *Worker) pickElement(elements []sys.UIElement, goal string) (sys.UIElement, bool) {
	if !w.reason.Available() {
		log.Print("[aether] no reasoning engine — cannot pick an element by text")
		return sys.UIElement{}, false
	}

	prompt := fmt.Sprintf(
		"You are interacting with a desktop application.\nGoal: %s\n\n%s\n\n"+
			"Which element number should I click to achieve the goal? "+
			"Reply with ONLY a JSON object:\n"+
			`{"action":"click","text":"<element number>","reasoning":"why"}`,
		goal, sys.FormatElements(elements))

	action := w.reason.Infer([]llm.Message{
		llm.TextMessage("system", "You help pick UI elements to click. Output only JSON."),
		llm.TextMessage("user", prompt),
	}, true, config.MaxOutputTokens)

	// Rendered as a string first: a model that answers with a bare number
	// produces a JSON number here, and the digit scan only works on text.
	text := fmt.Sprint(action["text"])
	if found := digits.FindString(text); found != "" {
		if idx, err := strconv.Atoi(found); err == nil {
			if target, ok := sys.ElementAt(elements, idx); ok {
				log.Printf("[aether] model picked element [%d] '%s'", target.Index, target.Label())
				return target, true
			}
		}
	}

	log.Printf("[aether] the model could not pick a valid element. Response: %v", action)
	return sys.UIElement{}, false
}

// title upper-cases the first letter of each word, matching the status wording
// the frontend expects. strings.Title is deprecated and locale-aware in ways
// this does not want.
func title(s string) string {
	words := strings.Split(s, " ")
	for i, word := range words {
		if word != "" {
			words[i] = strings.ToUpper(word[:1]) + word[1:]
		}
	}
	return strings.Join(words, " ")
}
