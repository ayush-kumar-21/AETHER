package worker

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/azuredrive/aether/backend/config"
	"github.com/azuredrive/aether/backend/dispatch"
	"github.com/azuredrive/aether/backend/llm"
	"github.com/azuredrive/aether/backend/sys"
)

// The vision loop is the most intricate thing in this backend: it decides what
// happens to a live desktop, one irreversible step at a time. The behaviours
// worth pinning are the ones that stop a wrong run rather than the ones that
// carry a right one forward — the stall budget, the misfire budget, and the
// coordinate conversion that decides where a click actually lands.

// scriptedModel answers each vision call with the next reply in a list, and
// repeats the last one once the script runs out.
type scriptedModel struct {
	mu      sync.Mutex
	replies []string
	calls   int
	prompts []string
}

func (m *scriptedModel) next() string {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.calls < len(m.replies) {
		reply := m.replies[m.calls]
		m.calls++
		return reply
	}
	m.calls++
	if len(m.replies) == 0 {
		return `{"action":"done","text":"nothing scripted"}`
	}
	return m.replies[len(m.replies)-1]
}

func (m *scriptedModel) count() int {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.calls
}

func (m *scriptedModel) seen() []string {
	m.mu.Lock()
	defer m.mu.Unlock()
	return append([]string(nil), m.prompts...)
}

// visionClient serves a scripted model to the interaction loop: the script is
// that loop's decisions, one reply per step.
func visionClient(t *testing.T, model *scriptedModel) *llm.Client {
	return scriptedClient(t, model, false)
}

// plannerClient serves a scripted model to planRemainder instead, where the
// script is a plan rather than a sequence of decisions.
//
// The same endpoint cannot do both: a decision script has to *ignore* the
// planner's question to avoid losing a step to it, and a plan script has to
// answer exactly that question. Which one a test wants is a fact about the
// test, so it says so here rather than being guessed at from the script.
func plannerClient(t *testing.T, model *scriptedModel) *llm.Client {
	return scriptedClient(t, model, true)
}

func scriptedClient(t *testing.T, model *scriptedModel, servesPlanner bool) *llm.Client {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var payload struct {
			Messages []struct {
				Content string   `json:"content"`
				Images  []string `json:"images"`
			} `json:"messages"`
		}
		json.NewDecoder(r.Body).Decode(&payload)

		// The loop makes two calls a step since the split — DescribeScreen,
		// then DecideFromScreen — told apart by the image, which only the
		// describing call carries.
		//
		// The describing call is answered off-script and recorded nowhere. A
		// step, to every test below, is a *decision*: they count steps, and
		// they read the prompts to assert what the deciding model was told.
		// Counting perception as a step would double every budget, and
		// recording its prompt would put a message that deliberately carries
		// no history where a test looks for history.
		if len(payload.Messages) > 0 && len(payload.Messages[0].Images) > 0 {
			json.NewEncoder(w).Encode(map[string]any{
				"done_reason": "stop",
				"message": map[string]any{"role": "assistant", "content": "A window is " +
					"open. Nothing else about the screen is notable."},
			})
			return
		}

		// Breaking the goal into smaller goals (worker.decompose) is a fourth
		// text-only call, made before planRemainder. Answering "no sub-tasks"
		// is what an unreachable model does, and it makes decompose return the
		// goal unchanged — so every test written before recursion existed sees
		// exactly the run it was written against. The tests that mean to
		// exercise the recursion script it explicitly, through decomposer().
		if len(payload.Messages) > 0 &&
			strings.Contains(payload.Messages[0].Content, "smaller sub-tasks") {
			json.NewEncoder(w).Encode(map[string]any{
				"done_reason": "stop",
				"message": map[string]any{"role": "assistant",
					"content": `{"subtasks":[]}`},
			})
			return
		}

		// The reasoning model is asked to break the goal into steps before the
		// interaction loop ever starts (see planRemainder). That call is also
		// text-only, so it has to be told apart from a decision or it eats the
		// first scripted reply and the loop under test starts a step late.
		// Answering with no steps is what an unreachable model used to do here,
		// and it is what sends the goal to the screen — which is the path these
		// tests exist to exercise.
		// The volunteered remark after a task (worker.notice) is a third
		// text-only call, and silence is its overwhelmingly common answer.
		// Scripting it would spend a step's reply on it; leaving it to the
		// script would have tests asserting on remarks they never wrote.
		if len(payload.Messages) > 0 &&
			strings.Contains(payload.Messages[0].Content, "volunteer something") {
			json.NewEncoder(w).Encode(map[string]any{
				"done_reason": "stop",
				"message": map[string]any{"role": "assistant",
					"content": `{"action":"respond","text":"NOTHING","reasoning":"nothing to add"}`},
			})
			return
		}

		if !servesPlanner && len(payload.Messages) > 0 &&
			strings.Contains(payload.Messages[0].Content, "automation planner") {
			json.NewEncoder(w).Encode(map[string]any{
				"done_reason": "stop",
				"message":     map[string]any{"role": "assistant", "content": `{"steps":[]}`},
			})
			return
		}

		if len(payload.Messages) > 0 {
			model.mu.Lock()
			model.prompts = append(model.prompts, payload.Messages[0].Content)
			model.mu.Unlock()
		}

		json.NewEncoder(w).Encode(map[string]any{
			"done_reason": "stop",
			"message":     map[string]any{"role": "assistant", "content": model.next()},
		})
	}))
	t.Cleanup(srv.Close)
	return llm.NewWithEndpoint("test-vision", srv.URL)
}

func elements(labels ...string) []sys.UIElement {
	out := make([]sys.UIElement, len(labels))
	for i, label := range labels {
		out[i] = sys.UIElement{
			Index: i + 1, Role: "Text", Name: label,
			X: 10 * (i + 1), Y: 20, Width: 40, Height: 20,
		}
	}
	return out
}

// ---------------------------------------------------------------------------
// The two budgets
// ---------------------------------------------------------------------------

func TestTheLoopGivesUpWhenTheScreenStopsChanging(t *testing.T) {
	// Without this the only way out of a loop clicking a dead control was to
	// exhaust the whole step budget, one cloud round-trip at a time.
	model := &scriptedModel{replies: []string{
		`{"action":"hotkey","text":"cmd+s","reasoning":"save","expect":null,"prev_met":null}`,
	}}
	desktop := &fakeDesktop{
		front:    "Notes",
		elements: elements("Untouched"),
		shot:     sys.Screenshot{Base64: "AAAA", Width: 100, Height: 100, Scale: 1},
	}
	w, rec := newTestWorker(t, Options{Desktop: desktop, Vision: visionClient(t, model)})

	// The suite reports an empty ring, so this is also the no-stream fallback
	// under test: an empty ring vetoes nothing and the label comparison below
	// still has to end the run on its own.
	if len(w.recentFrames()) != 0 {
		t.Fatal("a ring is populated here — this would prove nothing")
	}

	w.Submit("open notes and do something impossible")
	rec.waitForFinished(t)

	responses := rec.texts("response")
	if len(responses) == 0 || !strings.Contains(responses[0], "stuck") {
		t.Fatalf("responses = %v, want a stall report", responses)
	}
	// It must give up on the stall budget, not on the far larger step budget.
	if model.count() > config.VisionStallLimit+2 {
		t.Errorf("made %d model calls before giving up, want about %d",
			model.count(), config.VisionStallLimit)
	}
	// And the SettleRetryDelay double-read is still bought with no stream live:
	// every step that looks stalled reads the screen a second time before
	// believing it, so there are more captures than steps.
	if captures := desktop.captureCount(); captures <= model.count() {
		t.Errorf("%d captures across %d steps — the double-read was skipped",
			captures, model.count())
	}
}

func TestTheLoopGivesUpWhenItsOwnExpectationsKeepFailing(t *testing.T) {
	// A stalled screen can be a slow-loading app, but an unmet expectation
	// means the model's picture of the desktop is wrong. The screen changes
	// every step here, so only the misfire budget can end this run.
	var step int
	var mu sync.Mutex
	model := &scriptedModel{replies: []string{
		`{"action":"hotkey","text":"cmd+s","reasoning":"save","expect":"a save sheet appears","prev_met":false}`,
	}}
	desktop := &fakeDesktop{
		front: "Notes",
		shot:  sys.Screenshot{Base64: "AAAA", Width: 100, Height: 100, Scale: 1},
	}
	// A different element list every step, so the stall detector never fires.
	changing := &changingDesktop{fakeDesktop: desktop, next: func() []sys.UIElement {
		mu.Lock()
		step++
		n := step
		mu.Unlock()
		return elements("Control " + itoa(n))
	}}

	w, rec := newTestWorker(t, Options{Desktop: changing, Vision: visionClient(t, model)})
	w.Submit("open notes and do something impossible")
	rec.waitForFinished(t)

	responses := rec.texts("response")
	if len(responses) == 0 || !strings.Contains(responses[0], "didn't do what I expected") {
		t.Fatalf("responses = %v, want a misfire report", responses)
	}
	if model.count() > config.VisionMisfireLimit+3 {
		t.Errorf("made %d model calls, want the misfire budget to end it sooner", model.count())
	}
}

func TestAnUnstatedVerdictIsNotAMisfire(t *testing.T) {
	// Collapsing null into false would count every unpredicted step as a
	// misfire and end an otherwise healthy run three steps in.
	action := dispatch.Action{"prev_met": nil}
	if _, stated := action.TriBool("prev_met"); stated {
		t.Error("a null verdict read as stated")
	}
}

// changingDesktop returns a different element list on each observation.
type changingDesktop struct {
	*fakeDesktop
	next func() []sys.UIElement
}

func (d *changingDesktop) InteractiveElements() []sys.UIElement { return d.next() }

func (d *changingDesktop) CaptureScreen() (sys.Screenshot, error) {
	shot, err := d.fakeDesktop.CaptureScreen()
	shot.Elements = d.next()
	return shot, err
}

// ---------------------------------------------------------------------------
// Noticing that nothing changed
// ---------------------------------------------------------------------------

func TestAClockTickingIsNotTheScreenChanging(t *testing.T) {
	// The labels are read off the pixels now, and pixels do not hold still: a
	// menu-bar clock, a caret, a byte counter. Under exact equality the stall
	// budget would never fire again and a run clicking a dead control would
	// only end by exhausting all forty steps, one cloud round-trip at a time.
	var labels []string
	for i := 0; i < 40; i++ {
		labels = append(labels, "Control "+itoa(i))
	}

	before := newScreenState("Notes", elements(labels...))
	labels[0] = "9:41"
	after := newScreenState("Notes", elements(labels...))

	if !before.equal(after) {
		t.Error("one label out of forty changing read as the screen changing")
	}
}

func TestARealChangeIsStillNoticed(t *testing.T) {
	// The tolerance must not swallow what it exists to detect. A click that
	// opens a menu or swaps a pane moves far more than one label in twenty.
	var labels []string
	for i := 0; i < 20; i++ {
		labels = append(labels, "Control "+itoa(i))
	}
	before := newScreenState("Notes", elements(labels...))

	for i := 0; i < 5; i++ {
		labels[i] = "Menu " + itoa(i)
	}
	if before.equal(newScreenState("Notes", elements(labels...))) {
		t.Error("a quarter of the screen changing read as a stall")
	}

	// A different count is a different screen, whatever survived.
	if before.equal(newScreenState("Notes", elements(labels[:19]...))) {
		t.Error("a label disappearing read as a stall")
	}
	// And so is a different app in front, even with an identical list.
	if before.equal(newScreenState("Safari", elements(labels[:0]...))) {
		t.Error("a different frontmost app read as a stall")
	}
}

// ---------------------------------------------------------------------------
// The frame ring
// ---------------------------------------------------------------------------

func TestTheRingIsAVetoNotADetector(t *testing.T) {
	// Both directions in one place, because having them the wrong way round is
	// the failure that matters. The ring's comparison is a perceptual reduction
	// of the whole display: a menu opening clears it easily, a small popover
	// does not register at all. So movement is conclusive and silence is not,
	// and a silent ring must leave the stall accounting exactly as it found it.
	//
	// sys.FrameMoved reads an unexported thumbnail, so two frames that genuinely
	// differ cannot be built from out here; it is stubbed, and what is under
	// test is the walk over the ring rather than the thumbnail arithmetic.
	restore := frameMoved
	t.Cleanup(func() { frameMoved = restore })
	frameMoved = func(a, b sys.Screenshot) bool { return a.Width != b.Width }

	// A transition that started and finished inside the settle window: the
	// frames either side of it match, and only the ring saw the middle one.
	if !ringMoved([]sys.Screenshot{{Width: 1}, {Width: 2}, {Width: 1}}) {
		t.Error("a change visible only mid-window was read as a stall")
	}
	if ringMoved([]sys.Screenshot{{Width: 1}, {Width: 1}, {Width: 1}}) {
		t.Error("a dead control read as movement")
	}

	// No stream at all, or one that has delivered a single frame: nothing to
	// compare against, so nothing may be claimed either way and the caller
	// keeps its double-read.
	if ringMoved(nil) {
		t.Error("an empty ring claimed movement")
	}
	if ringMoved([]sys.Screenshot{{Width: 1}}) {
		t.Error("a lone frame claimed movement")
	}
}

func TestAMovingRingSkipsBothHalvesOfTheStallCheck(t *testing.T) {
	// The veto is the one part of continuous perception that fails silently and
	// in the wrong direction. A ring that claimed movement when nothing moved
	// would stop the stall budget firing at all, and a run clicking a dead
	// control would end only by exhausting all forty steps, one cloud round-trip
	// at a time — the exact failure VisionStallLimit exists to prevent.
	//
	// So both halves are measured rather than argued: the SettleRetryDelay
	// double-read shows up as a second capture on a step, and the stall
	// accounting shows up as the run being cut short before its script ends.
	restore := frameMoved
	t.Cleanup(func() { frameMoved = restore })
	frameMoved = func(a, b sys.Screenshot) bool { return a.Width != b.Width }

	// Enough inert steps to exhaust the stall budget if it is running at all,
	// then a done to end the run when it is not. Nothing here touches the
	// desktop: a zero-second wait is the vision loop's harmless().
	replies := make([]string, 0, config.VisionStallLimit+2)
	for i := 0; i <= config.VisionStallLimit; i++ {
		replies = append(replies, `{"action":"wait","seconds":0,"reasoning":"waiting"}`)
	}
	replies = append(replies, `{"action":"done","text":"the script finished"}`)

	// A screen with no legible labels never changes, so every step after the
	// first looks stalled to the label comparison and only the ring can say
	// otherwise.
	run := func(ring []sys.Screenshot) (*fakeDesktop, *scriptedModel, *recorder) {
		model := &scriptedModel{replies: replies}
		desktop := &fakeDesktop{front: "Notes",
			shot: sys.Screenshot{Base64: "AAAA", Width: 100, Height: 100, Scale: 1}}
		w, rec := newTestWorker(t, Options{Desktop: desktop, Vision: visionClient(t, model)})
		w.recentFrames = func() []sys.Screenshot { return ring }

		w.Submit("open notes and do something impossible")
		rec.waitForFinished(t)
		return desktop, model, rec
	}

	desktop, model, rec := run([]sys.Screenshot{{Width: 1}, {Width: 2}})
	responses := rec.texts("response")
	if len(responses) == 0 || !strings.Contains(responses[0], "the script finished") {
		t.Fatalf("responses = %v, want the run to reach its done step", responses)
	}
	if captures := desktop.captureCount(); captures != model.count() {
		t.Errorf("%d captures across %d steps — the double-read ran despite the ring "+
			"reporting movement", captures, model.count())
	}

	// The same script, the same unchanging screen, and a ring that saw nothing:
	// every existing check must still run and end the run early.
	desktop, model, rec = run(nil)
	responses = rec.texts("response")
	if len(responses) == 0 || !strings.Contains(responses[0], "stuck") {
		t.Fatalf("responses = %v, want a silent ring to leave the stall check alone", responses)
	}
	if captures := desktop.captureCount(); captures <= model.count() {
		t.Errorf("%d captures across %d steps — a silent ring suppressed the double-read",
			captures, model.count())
	}
}

func TestASilentRingDecidesNothing(t *testing.T) {
	// The frames a test can build are all identical to sys.FrameMoved, which is
	// exactly the shape of a popover the thumbnail cannot see. It must read as
	// undecided rather than as a stall, or the loop gives up on every task whose
	// UI changes are small.
	if ringMoved([]sys.Screenshot{{}, {}, {}}) {
		t.Error("frames the comparison cannot tell apart were reported as movement")
	}
}

// ---------------------------------------------------------------------------
// Terminal actions
// ---------------------------------------------------------------------------

func TestDoneEndsTheRunWithItsSummary(t *testing.T) {
	model := &scriptedModel{replies: []string{
		`{"action":"done","text":"The window is closed.","reasoning":"finished"}`,
	}}
	desktop := &fakeDesktop{front: "Notes", elements: elements("Close"),
		shot: sys.Screenshot{Base64: "AAAA", Width: 100, Height: 100, Scale: 1}}
	w, rec := newTestWorker(t, Options{Desktop: desktop, Vision: visionClient(t, model)})

	w.Submit("open notes and finish up")
	rec.waitForFinished(t)

	responses := rec.texts("response")
	if len(responses) == 0 || !strings.Contains(responses[0], "The window is closed.") {
		t.Errorf("responses = %v, want the done summary", responses)
	}
	if model.count() != 1 {
		t.Errorf("made %d calls, want the run to stop at done", model.count())
	}
}

func TestAskStopsAndPutsTheQuestionToTheUser(t *testing.T) {
	// Better than guessing at a destructive action.
	model := &scriptedModel{replies: []string{
		`{"action":"ask","text":"Which of the two documents did you mean?"}`,
	}}
	desktop := &fakeDesktop{front: "Notes", elements: elements("Doc A", "Doc B"),
		shot: sys.Screenshot{Base64: "AAAA", Width: 100, Height: 100, Scale: 1}}
	w, rec := newTestWorker(t, Options{Desktop: desktop, Vision: visionClient(t, model)})

	w.Submit("open notes and delete the document")
	rec.waitForFinished(t)

	responses := rec.texts("response")
	if len(responses) == 0 || !strings.Contains(responses[0], "Which of the two") {
		t.Errorf("responses = %v, want the question", responses)
	}
}

func TestAShellStepIsNotRunWithoutApproval(t *testing.T) {
	// The gate is in the dispatcher, but the loop is what puts the command in
	// front of the user in the first place.
	model := &scriptedModel{replies: []string{
		`{"action":"shell","command":"rm -rf ~/Library/Caches/*","reasoning":"clear the cache"}`,
	}}
	desktop := &fakeDesktop{front: "Finder", elements: elements("Nothing"),
		shot: sys.Screenshot{Base64: "AAAA", Width: 100, Height: 100, Scale: 1}}
	w, rec := newTestWorker(t, Options{Desktop: desktop, Vision: visionClient(t, model)})

	w.Submit("clear my caches please")

	waitFor(t, func() bool { return rec.has("confirm_request") })
	summaries := rec.texts("confirm_request")
	w.Confirm(false)
	rec.waitForFinished(t)

	if len(summaries) == 0 || !strings.Contains(summaries[0], "rm -rf") {
		t.Fatalf("confirmations = %v, want the exact command shown", summaries)
	}
	responses := rec.texts("response")
	if len(responses) == 0 || !strings.Contains(responses[0], "did not run") {
		t.Errorf("responses = %v, want the refusal reported", responses)
	}
}

// ---------------------------------------------------------------------------
// Coordinates
// ---------------------------------------------------------------------------

func TestNormalisedCoordinatesBecomeLogicalPoints(t *testing.T) {
	// Two conversions in one: grid units to captured pixels, then pixels to the
	// points the cursor moves in. On a 2x display, skipping the second put
	// every fallback click at double its intended offset — usually off screen,
	// which reads as "the model hallucinated coordinates".
	retina := sys.Screenshot{Width: 2880, Height: 1800, Scale: 2.0}
	action := dispatch.Action{"x": 500, "y": 500}
	toLogicalCoords(action, retina)

	x, _ := action.Int("x")
	y, _ := action.Int("y")
	if x != 720 || y != 450 {
		t.Errorf("centre of the screen mapped to (%d, %d), want (720, 450)", x, y)
	}
}

func TestOrdinaryDisplaysMapGridUnitsStraightToPoints(t *testing.T) {
	ordinary := sys.Screenshot{Width: 1440, Height: 900, Scale: 1.0}
	action := dispatch.Action{"x": 1000, "y": 0}
	toLogicalCoords(action, ordinary)

	x, _ := action.Int("x")
	y, _ := action.Int("y")
	if x != 1440 || y != 0 {
		t.Errorf("top-right mapped to (%d, %d), want (1440, 0)", x, y)
	}
}

func TestAnActionWithoutCoordinatesIsLeftAlone(t *testing.T) {
	// An element index resolves through the detected labels, and those
	// coordinates are already logical — scaling them again would move the click.
	action := dispatch.Action{"index": 3}
	toLogicalCoords(action, sys.Screenshot{Width: 2880, Height: 1800, Scale: 2.0})
	if _, present := action["x"]; present {
		t.Errorf("an indexed action gained coordinates: %v", action)
	}
}

// ---------------------------------------------------------------------------
// Stall detection and the fast path
// ---------------------------------------------------------------------------

func TestScreenStateNoticesADifferentElementList(t *testing.T) {
	a := newScreenState("Notes", elements("Save", "Cancel"))
	b := newScreenState("Notes", elements("Save", "Cancel"))
	if !a.equal(b) {
		t.Error("identical screens compared unequal")
	}

	c := newScreenState("Notes", elements("Save", "Discard"))
	if a.equal(c) {
		t.Error("a changed element list compared equal")
	}

	d := newScreenState("Safari", elements("Save", "Cancel"))
	if a.equal(d) {
		t.Error("a changed frontmost app compared equal")
	}
}

func TestScreenStateCannotBeFooledByASeparatorInALabel(t *testing.T) {
	// Two different lists must never collapse into the same string, or a
	// changed screen reads as a stalled one and the run gives up early.
	a := newScreenState("App", elements("a", "b"))
	b := newScreenState("App", elements("a b"))
	if a.equal(b) {
		t.Error("two different element lists compared equal")
	}
}

func TestTheFastPathDoesNotClickTheSameLabelTwice(t *testing.T) {
	// An exact label match that changed nothing will match just as exactly next
	// time round, which is a loop only the step budget ends.
	history := []string{"click 'Save' (exact label match) → Clicked at (30, 30)."}
	if !alreadyClicked(history, "Save") {
		t.Error("a label already clicked was not recognised")
	}
	if alreadyClicked(history, "Cancel") {
		t.Error("an unrelated label read as already clicked")
	}
}

// ---------------------------------------------------------------------------
// The prompt
// ---------------------------------------------------------------------------

func TestTheModelIsShownWhatItAlreadyTried(t *testing.T) {
	// This is what stops it reopening the same menu forever: it can see what it
	// tried and what each attempt did.
	model := &scriptedModel{replies: []string{
		`{"action":"hotkey","text":"cmd+s","reasoning":"first attempt","expect":"a sheet"}`,
		`{"action":"done","text":"finished","prev_met":true}`,
	}}
	desktop := &fakeDesktop{front: "Notes", elements: elements("Save"),
		shot: sys.Screenshot{Base64: "AAAA", Width: 100, Height: 100, Scale: 1}}
	w, rec := newTestWorker(t, Options{Desktop: desktop, Vision: visionClient(t, model)})

	w.Submit("open notes and save the file")
	rec.waitForFinished(t)

	prompts := model.seen()
	if len(prompts) < 2 {
		t.Fatalf("only %d prompts were sent", len(prompts))
	}
	if !strings.Contains(prompts[1], "ALREADY TRIED") {
		t.Error("the second prompt carried no history")
	}
	if !strings.Contains(prompts[1], "first attempt") {
		t.Error("the history did not carry what the last step did")
	}
	if !strings.Contains(prompts[1], "expected: a sheet") {
		t.Error("the history did not carry the last step's prediction")
	}
}

func TestTheDesktopDescriptionSeparatesRunningFromClosed(t *testing.T) {
	// A distinction a screenshot cannot make on its own, and the one that
	// decides whether a step launches an app or just switches to it.
	desktop := &fakeDesktop{front: "Notes", running: []string{"Notes", "Safari", "Mail"}}
	w, _ := newTestWorker(t, Options{Desktop: desktop})

	got := w.describeDesktop(nil, "Notes")
	if !strings.Contains(got, "Frontmost app: Notes") {
		t.Errorf("description = %q", got)
	}
	if !strings.Contains(got, "Safari, Mail") {
		t.Errorf("description = %q, want the other running apps", got)
	}
	if strings.Contains(got, "Notes, Safari") {
		t.Error("the frontmost app was listed again as merely running")
	}
	if !strings.Contains(got, "Anything not named above is closed.") {
		t.Error("the description did not say what absence means")
	}
}

// waitFor polls until cond holds or the test times out.
func waitFor(t *testing.T, cond func() bool) {
	t.Helper()
	for i := 0; i < 2000; i++ {
		if cond() {
			return
		}
		sleepShort()
	}
	t.Fatal("condition never held")
}

func sleepShort() { time.Sleep(5 * time.Millisecond) }
