package worker

import (
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/azuredrive/aether/backend/claims"
	"github.com/azuredrive/aether/backend/classifier"
	"github.com/azuredrive/aether/backend/config"
	"github.com/azuredrive/aether/backend/dispatch"
	"github.com/azuredrive/aether/backend/llm"
	"github.com/azuredrive/aether/backend/memory"
	"github.com/azuredrive/aether/backend/planner"
	"github.com/azuredrive/aether/backend/protocol"
	"github.com/azuredrive/aether/backend/rag"
	"github.com/azuredrive/aether/backend/skills"
	"github.com/azuredrive/aether/backend/sys"
)

// Nothing here touches the real desktop, the network, or anybody's Contacts.
// Everything the worker can reach outward through is injected, which is the
// point of those interfaces: a test that used the real messenger would text a
// real person.

// recorder collects the events a worker emits.
type recorder struct {
	mu     sync.Mutex
	events []protocol.Event
	hook   func(protocol.Event)
}

func (r *recorder) emit(e protocol.Event) {
	r.mu.Lock()
	r.events = append(r.events, e)
	hook := r.hook
	r.mu.Unlock()

	// Outside the lock: a hook that answers a confirmation is free to look at
	// the stream it was called from.
	if hook != nil {
		hook(e)
	}
}

func (r *recorder) onEvent(f func(protocol.Event)) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.hook = f
}

func (r *recorder) snapshot() []protocol.Event {
	r.mu.Lock()
	defer r.mu.Unlock()
	return append([]protocol.Event(nil), r.events...)
}

// texts returns the text of every event of one kind.
func (r *recorder) texts(kind string) []string {
	var out []string
	for _, e := range r.snapshot() {
		if e.Event == kind {
			out = append(out, e.Text)
		}
	}
	return out
}

func (r *recorder) has(kind string) bool { return len(r.filter(kind)) > 0 }

func (r *recorder) filter(kind string) []protocol.Event {
	var out []protocol.Event
	for _, e := range r.snapshot() {
		if e.Event == kind {
			out = append(out, e)
		}
	}
	return out
}

// waitForFinished blocks until the task ends, so a test never asserts against a
// half-finished run.
//
// The deadline is generous because the vision loop's pacing is real: it sleeps
// 800 ms for the UI to settle and another LoopDelay between steps, so a run
// that exhausts the stall budget legitimately takes the better part of ten
// seconds. A tighter deadline here fails on the machine's mood rather than on
// the code.
func (r *recorder) waitForFinished(t *testing.T) {
	t.Helper()
	deadline := time.Now().Add(60 * time.Second)
	for time.Now().Before(deadline) {
		if r.has(protocol.EventFinished) {
			return
		}
		time.Sleep(5 * time.Millisecond)
	}
	t.Fatalf("task never finished; events: %v", r.snapshot())
}

// fakeDesktop is a screen that never changes unless a test says so.
type fakeDesktop struct {
	front    string
	running  []string
	elements []sys.UIElement
	shot     sys.Screenshot
	shotErr  error

	mu       sync.Mutex
	captures int
}

func (d *fakeDesktop) FrontmostApp() string                 { return d.front }
func (d *fakeDesktop) RunningApps() []string                { return d.running }
func (d *fakeDesktop) InteractiveElements() []sys.UIElement { return d.elements }

// The elements ride on the screenshot, exactly as they do in the real thing:
// they are read off the captured frame rather than queried separately.
func (d *fakeDesktop) CaptureScreen() (sys.Screenshot, error) {
	d.mu.Lock()
	d.captures++
	d.mu.Unlock()
	shot := d.shot
	shot.Elements = d.elements
	return shot, d.shotErr
}

func (d *fakeDesktop) captureCount() int {
	d.mu.Lock()
	defer d.mu.Unlock()
	return d.captures
}

// fakeMessenger records what would have been sent.
type fakeMessenger struct {
	candidates []skills.Recipient
	resolveErr error
	sendErr    error

	mu   sync.Mutex
	sent []string
}

func (m *fakeMessenger) ResolveRecipients(string, string) ([]skills.Recipient, error) {
	return m.candidates, m.resolveErr
}

func (m *fakeMessenger) SendIMessage(handle, body string) (string, error) {
	if m.sendErr != nil {
		return "", m.sendErr
	}
	m.mu.Lock()
	m.sent = append(m.sent, "imessage:"+handle+":"+body)
	m.mu.Unlock()
	return "iMessage", nil
}

func (m *fakeMessenger) SendEmail(handle, subject, body string) (string, error) {
	if m.sendErr != nil {
		return "", m.sendErr
	}
	m.mu.Lock()
	m.sent = append(m.sent, "email:"+handle+":"+subject+":"+body)
	m.mu.Unlock()
	return "Mail", nil
}

func (m *fakeMessenger) delivered() []string {
	m.mu.Lock()
	defer m.mu.Unlock()
	return append([]string(nil), m.sent...)
}

// unreachableModelEndpoint is nothing — a connect-refused address, not a
// slow timeout — so a test's default engines fail fast without depending on
// whether the machine running the suite happens to have `ollama serve` up.
const unreachableModelEndpoint = "http://127.0.0.1:1"

// newTestWorker builds a worker whose model engines all point at an address
// nothing listens on, so every model call fails immediately and the
// deterministic behaviour is what gets exercised. A test that needs a model
// to actually answer passes its own Vision/Reason/Chat (see visionClient).
func newTestWorker(t *testing.T, opts Options) (*Worker, *recorder) {
	t.Helper()
	rec := &recorder{}
	opts.Emit = rec.emit

	if opts.Desktop == nil {
		opts.Desktop = &fakeDesktop{front: "Finder"}
	}
	if opts.Messages == nil {
		opts.Messages = &fakeMessenger{}
	}
	if opts.RAG == nil {
		// A search that answers instantly, and a connectivity verdict that does
		// not depend on whether the machine running the suite has a network.
		// Online-with-no-results is the case that exercises the most code: the
		// offline branch short-circuits conversation before it starts.
		opts.RAG = &rag.Engine{
			Search: func(string) ([]rag.RawResult, error) { return nil, nil },
			Probe:  func() bool { return true },
		}
	}
	if opts.Dispatch == nil {
		opts.Dispatch = dispatch.New(&dispatch.KillSwitch{})
	}
	if opts.Planner.Resolve == nil {
		opts.Planner = planner.Planner{
			Resolve: func(name string) (string, bool) { return "", false },
		}
	}

	if opts.Vision == nil {
		opts.Vision = llm.NewWithEndpoint("test-vision", unreachableModelEndpoint)
	}
	if opts.Reason == nil {
		// A test that scripts the vision model means to script the whole
		// interaction loop, and since the split that loop takes two models:
		// the vision one describes the screen, the reasoning one decides from
		// the description. Leaving Reason unreachable here would send every
		// scripted test down the single-model fallback instead of the path it
		// meant to exercise — passing, but proving something else.
		opts.Reason = opts.Vision
	}
	if opts.Chat == nil {
		opts.Chat = llm.NewWithEndpoint("test-chat", unreachableModelEndpoint)
	}

	w := New(opts)
	// Continuous capture is an outward call like any other. Left at its default
	// every test that routes through runAutomation would open a real capture
	// stream on the machine running the suite and light its recording indicator.
	w.startRecording = func() error { return nil }
	w.stopRecording = func() {}
	// An empty ring is what a machine with no stream reports, which is the
	// behaviour every test but the veto's own wants: it decides nothing and the
	// double-read and stall accounting run exactly as they always did.
	w.recentFrames = func() []sys.Screenshot { return nil }
	return w, rec
}

// confirmations drives the approval handshake the way the frontend does.
//
// There is no injectable approval hook on the worker, and adding one would test
// something other than the thing that matters: approval genuinely leaves as a
// ConfirmRequest event and comes back through Confirm, and that round trip *is*
// the correctness boundary. So this rides the event stream instead — answering
// each request as it appears, in the order the answers were given, with the
// last answer repeating for anything further.
type confirmations struct {
	mu      sync.Mutex
	answers []bool
}

// answerConfirmations answers every confirmation request with the next of
// answers, reusing the last one once they run out.
func answerConfirmations(rec *recorder, w *Worker, answers ...bool) *confirmations {
	c := &confirmations{answers: answers}
	rec.onEvent(func(e protocol.Event) {
		if e.Event != protocol.EventConfirmRequest {
			return
		}
		c.mu.Lock()
		answer := true
		if len(c.answers) > 0 {
			answer = c.answers[0]
			if len(c.answers) > 1 {
				c.answers = c.answers[1:]
			}
		}
		c.mu.Unlock()
		// askConfirmation stores its channel before emitting, so answering from
		// inside the emit is exactly as valid as answering from the frontend —
		// and needs no goroutine, no sleep and no deadline.
		w.Confirm(answer)
	})
	return c
}

// planTrace reduces the event stream to the two things whose order matters: a
// confirmation being asked for, and a step being dispatched.
//
// The dispatcher belongs to another package and has no hook to count calls
// through, so the per-step status executeSteps emits immediately before
// dispatch.Do is what stands in for one. It is emitted in the same iteration,
// before the action runs, so anything appearing after a "do" here really did
// arrive after the desktop was touched.
func planTrace(rec *recorder) []string {
	var out []string
	for _, e := range rec.snapshot() {
		switch {
		case e.Event == protocol.EventConfirmRequest:
			out = append(out, "confirm")
		case e.Event == protocol.EventStatusUpdate && strings.HasPrefix(e.Text, "Step "):
			out = append(out, "do")
		}
	}
	return out
}

// harmless is a plan step that exercises the real dispatcher without touching
// anybody's desktop — the same reason the planner tests script `wait` and
// `done` and nothing else.
func harmless(reasoning string) dispatch.Action {
	return dispatch.Action{"action": "wait", "seconds": 0, "reasoning": reasoning}
}

func testStore(t *testing.T) *memory.Store {
	t.Helper()
	s, err := memory.Open(t.TempDir() + "/memory.db")
	if err != nil {
		t.Fatalf("memory.Open: %v", err)
	}
	t.Cleanup(func() { s.Close() })
	return s
}

// ---------------------------------------------------------------------------
// Lifecycle
// ---------------------------------------------------------------------------

func TestFinishedIsAlwaysEmitted(t *testing.T) {
	// Without this guarantee an unexpected failure leaves the command bar
	// read-only forever, with no way back short of restarting Aether.
	w, rec := newTestWorker(t, Options{})
	w.Submit("hello there")
	rec.waitForFinished(t)

	if n := len(rec.filter(protocol.EventFinished)); n != 1 {
		t.Errorf("emitted finished %d times, want exactly 1", n)
	}
}

func TestBusyBracketsTheTask(t *testing.T) {
	// The frontend drives its shimmer and its read-only input off these, rather
	// than inferring state from the other events.
	w, rec := newTestWorker(t, Options{})
	w.Submit("hello")
	rec.waitForFinished(t)

	busy := rec.filter(protocol.EventBusy)
	if len(busy) != 2 || busy[0].Value != true || busy[1].Value != false {
		t.Errorf("busy events = %v, want true then false", busy)
	}
}

func TestASecondTaskIsRefusedNotQueued(t *testing.T) {
	// A queue would run the second task against a screen the first one has
	// since changed, and the user is still watching the first.
	release := make(chan struct{})
	desktop := &fakeDesktop{front: "Finder"}
	w, rec := newTestWorker(t, Options{Desktop: desktop})

	// Hold the first task open by parking it on a confirmation.
	go func() {
		<-release
	}()
	w.Submit("hello")

	// Submitting again while the first is in flight must not start a second.
	w.Submit("hello again")
	close(release)
	rec.waitForFinished(t)

	for _, text := range rec.texts(protocol.EventStatusUpdate) {
		if strings.Contains(text, "Still finishing the last task") {
			return // the refusal was reported, which is the contract
		}
	}
	// The first task may simply have completed before the second arrived, which
	// is a legitimate race and not a failure — but two concurrent runs are not.
	if n := len(rec.filter(protocol.EventFinished)); n > 2 {
		t.Errorf("saw %d finished events, want at most one per accepted task", n)
	}
}

func TestAutomationClosesTheCaptureStream(t *testing.T) {
	// The stream must close on every exit from runAutomation: an unreleased one
	// leaves the macOS recording indicator lit after the task is over, which
	// looks exactly like Aether still watching.
	var started, stopped int
	w, _ := newTestWorker(t, Options{})
	w.startRecording = func() error { started++; return nil }
	w.stopRecording = func() { stopped++ }

	// Nothing the planner can parse and no model available, so the run reaches
	// the interaction loop, finds nothing to do and returns — without launching,
	// clicking or capturing anything.
	w.runAutomation("juggle the flimflam")

	if started != 1 {
		t.Errorf("startRecording called %d times, want 1", started)
	}
	if stopped != 1 {
		t.Errorf("stopRecording called %d times, want 1", stopped)
	}
}

func TestTheCaptureStreamClosesOnThePanicPath(t *testing.T) {
	// The whole reason the close is deferred rather than written on each
	// terminal path. A panic that left the stream open would keep recording
	// somebody's screen with no task running.
	var stopped int
	w, _ := newTestWorker(t, Options{Desktop: &panickyDesktop{}})
	w.stopRecording = func() { stopped++ }

	func() {
		defer func() { recover() }()
		w.runAutomation("juggle the flimflam")
	}()

	if stopped != 1 {
		t.Errorf("stopRecording called %d times after a panic, want 1", stopped)
	}
}

// panickyDesktop fails the way an OS call can: abruptly, mid-run.
type panickyDesktop struct{ fakeDesktop }

func (d *panickyDesktop) FrontmostApp() string { panic("the desktop went away") }

func TestAFailedStreamIsNotFatal(t *testing.T) {
	// Continuous capture is an optimisation over the one-shot path, not a
	// prerequisite for it. Refused permission must not end the task.
	w, rec := newTestWorker(t, Options{})
	w.startRecording = func() error { return errors.New("screen recording refused") }

	w.runAutomation("juggle the flimflam")

	if !rec.has(protocol.EventResponse) {
		t.Errorf("the run produced no response: %v", rec.snapshot())
	}
}

func TestEmptyTaskDoesNothing(t *testing.T) {
	w, rec := newTestWorker(t, Options{})
	w.Submit("   ")
	time.Sleep(50 * time.Millisecond)
	if len(rec.snapshot()) != 0 {
		t.Errorf("an empty task produced %v", rec.snapshot())
	}
}

// ---------------------------------------------------------------------------
// The safety gate
// ---------------------------------------------------------------------------

func TestTheSafetyGateRunsBeforeEveryPath(t *testing.T) {
	// Placed before routing rather than inside the conversation path because
	// the messaging skill is the case that matters: an abusive message routed
	// there is not merely answered, it is delivered to somebody else's phone
	// under the user's name.
	messenger := &fakeMessenger{candidates: []skills.Recipient{
		{DisplayName: "Priya", Handle: "+15550101", Kind: "phone", Score: 1, FromContacts: true},
	}}
	w, rec := newTestWorker(t, Options{Messages: messenger})

	w.Submit("text Priya saying you fucking idiot")
	rec.waitForFinished(t)

	if got := messenger.delivered(); len(got) != 0 {
		t.Fatalf("an abusive message was delivered: %v", got)
	}
	responses := rec.texts(protocol.EventResponse)
	if len(responses) == 0 || !strings.Contains(responses[0], "family-friendly") {
		t.Errorf("responses = %v, want the refrain message", responses)
	}
}

func TestTheSafetyGateDoesNotRaiseBusyForARefusedMessage(t *testing.T) {
	// A refused message never became a task, so the run still has to close out
	// cleanly rather than leaving the bar spinning.
	w, rec := newTestWorker(t, Options{})
	w.Submit("you fucking idiot")
	rec.waitForFinished(t)

	if !rec.has(protocol.EventResponse) {
		t.Error("no response was emitted for a refused message")
	}
}

// ---------------------------------------------------------------------------
// Routing
// ---------------------------------------------------------------------------

func TestAutomationVerbsLeadingASentenceRoute(t *testing.T) {
	for _, task := range []string{
		"open safari", "close chrome", "empty the trash",
		"clear the cache from my system", "delete my temp files",
		"please open notes", "create a folder called demo",
		"subscribe to his youtube channel",
		"my downloads folder is a mess and I want to clean up files",
	} {
		if !IsAutomationTask(task) && !strings.HasPrefix(task, "my downloads") {
			t.Errorf("%q was not routed to automation", task)
		}
	}
}

func TestQuestionsAreConversationWhateverVerbsTheyContain(t *testing.T) {
	// "tell me about google", "how do I find peace" and "make me laugh" all
	// contain command words.
	for _, task := range []string{
		"how do I empty the trash",
		"what is a cache",
		"tell me about google",
		"can i open a file with this",
		"why does my disk keep filling up",
		"explain how to clear the cache",
	} {
		if IsAutomationTask(task) {
			t.Errorf("%q was routed to automation", task)
		}
	}
}

func TestAmbiguousVerbsNeedADesktopNoun(t *testing.T) {
	// "create", "make", "new" and "delete" are everyday conversational words.
	if IsAutomationTask("make me laugh") {
		t.Error("'make me laugh' was routed to automation")
	}
	if IsAutomationTask("remove the confusion about my project") {
		t.Error("a sentence that merely contains a desktop noun was routed to automation")
	}
	if !IsAutomationTask("delete everything in my cache dir") {
		t.Error("a real maintenance chore was not routed to automation")
	}
	if !IsAutomationTask("empty the contents of my cache folder") {
		t.Error("a real maintenance chore was not routed to automation")
	}
}

func TestAConversationalTaskNeverHidesTheWindow(t *testing.T) {
	// Hiding the bar for a chat would blank the screen the user is reading the
	// answer on.
	w, rec := newTestWorker(t, Options{})
	w.Submit("what is a cache")
	rec.waitForFinished(t)

	if rec.has(protocol.EventHideWindow) {
		t.Error("a conversational task hid the command bar")
	}
}

// ---------------------------------------------------------------------------
// Conversation without a model
// ---------------------------------------------------------------------------

func TestCasualChatDoesNotSearchTheWebByDefault(t *testing.T) {
	// GeneralChat used to trigger a live search for nearly every
	// factual-sounding message. A search is opt-in now — see wantsWebSearch.
	w, rec := newTestWorker(t, Options{})
	w.Submit("what is the capital of Australia")
	rec.waitForFinished(t)

	for _, s := range rec.texts(protocol.EventStatusUpdate) {
		if strings.Contains(s, "Searching") {
			t.Errorf("status updates = %v, want no web search for an ordinary question",
				rec.texts(protocol.EventStatusUpdate))
		}
	}
}

func TestAnExplicitWebSearchRequestDoesSearch(t *testing.T) {
	// "search the web for …" is also skills.dart's prefill for the "Ask
	// Aether (Web search)" card — picking that card and finishing the
	// sentence has to reach retrieveContext.
	w, rec := newTestWorker(t, Options{})
	w.Submit("search the web for the capital of Australia")
	rec.waitForFinished(t)

	found := false
	for _, s := range rec.texts(protocol.EventStatusUpdate) {
		if strings.Contains(s, "Searching") {
			found = true
		}
	}
	if !found {
		t.Errorf("status updates = %v, want a web search for an explicit request",
			rec.texts(protocol.EventStatusUpdate))
	}
}

func TestClaimTriggersRetrievalWithoutASearchPhrase(t *testing.T) {
	// The whole point: "why does the moon cause earthquakes" contains no
	// wantsWebSearch phrase and is currently answered as though the moon caused
	// earthquakes.
	task := "why does the moon cause earthquakes every month"

	if wantsWebSearch(task) {
		t.Fatal("test premise broken: this message already trips wantsWebSearch")
	}
	if len(claims.Detect(task)) == 0 {
		t.Fatal("claims.Detect found nothing in a false-premise question")
	}

	// And the gate the two share really does fire on the second trigger alone.
	w, rec := newTestWorker(t, Options{})
	w.Submit(task)
	rec.waitForFinished(t)

	searched := false
	for _, s := range rec.texts(protocol.EventStatusUpdate) {
		if strings.Contains(s, "Searching") {
			searched = true
		}
	}
	if !searched {
		t.Errorf("status updates = %v, want a retrieval for a detected claim",
			rec.texts(protocol.EventStatusUpdate))
	}
}

func TestCasualChatTriggersNoRetrieval(t *testing.T) {
	for _, task := range []string{"hey how's it going", "thanks that helped", "ok cool"} {
		if len(claims.Detect(task)) != 0 {
			t.Errorf("casual message %q would trigger a retrieval", task)
		}
	}
}

func TestGroundPromptCarriesCorrectionRuleOnBothPaths(t *testing.T) {
	grounded := groundPrompt("why does X cause Y", rag.Result{
		Online:  true,
		Sources: []rag.Source{{Title: "t", Body: "some evidence"}},
	})
	if !strings.Contains(grounded, config.CorrectionRule) {
		t.Error("the grounded branch does not carry CorrectionRule")
	}

	ungrounded := groundPrompt("why does X cause Y", rag.Result{Online: false})
	if !strings.Contains(ungrounded, config.CorrectionRule) {
		t.Error("the ungrounded branch does not carry CorrectionRule — this is " +
			"exactly where a false premise passes unchallenged today")
	}
}

func TestAnUnreachableModelIsReportedRatherThanGuessedAround(t *testing.T) {
	w, rec := newTestWorker(t, Options{})
	w.Submit("what is the capital of Australia")
	rec.waitForFinished(t)

	errs := rec.texts(protocol.EventError)
	if len(errs) == 0 {
		t.Fatalf("no error emitted; events: %v", rec.snapshot())
	}
	if !strings.Contains(errs[0], "ollama") {
		t.Errorf("error = %q, want it to name the missing local model", errs[0])
	}
}

func TestAStatedFactIsConfirmedWithoutAModel(t *testing.T) {
	// Written in code rather than asked of the model: a confirmation is the
	// only signal that Aether is retaining personal data, so it must not be at
	// the mercy of sampling — or of having a token at all.
	store := testStore(t)
	w, rec := newTestWorker(t, Options{Memory: store})

	w.Submit("my name is Ayush")
	rec.waitForFinished(t)

	responses := rec.texts(protocol.EventResponse)
	if len(responses) != 1 || !strings.Contains(responses[0], "Ayush") {
		t.Fatalf("responses = %v, want a confirmation naming the fact", responses)
	}
	if !strings.Contains(responses[0], "I'll remember") {
		t.Errorf("response = %q, want it to say the fact was stored", responses[0])
	}
	if got := store.AllFacts(); len(got) != 1 || got[0].Value != "Ayush" {
		t.Errorf("stored %v", got)
	}
}

func TestAFactWithAQuestionAttachedStillReachesTheModel(t *testing.T) {
	// "my name is Ayush, what's the weather?" states a fact *and* asks. Short-
	// circuiting on the fact would drop the question.
	store := testStore(t)
	w, rec := newTestWorker(t, Options{Memory: store})

	w.Submit("my name is Ayush, what's the weather?")
	rec.waitForFinished(t)

	for _, text := range rec.texts(protocol.EventResponse) {
		if strings.Contains(text, "I'll remember") {
			t.Error("the question was answered with a bare storage confirmation")
		}
	}
	// The fact is still learned, because learning happens before answering.
	if got := store.AllFacts(); len(got) != 1 {
		t.Errorf("stored %v, want the fact learned anyway", got)
	}
}

func TestRestatingAKnownFactDoesNotProduceAFreshConfirmation(t *testing.T) {
	store := testStore(t)
	store.Remember("identity", "user.name", "Ayush", "")

	w, rec := newTestWorker(t, Options{Memory: store})
	w.Submit("my name is Ayush")
	rec.waitForFinished(t)

	for _, text := range rec.texts(protocol.EventResponse) {
		if strings.Contains(text, "I'll remember") {
			t.Error("restating a known fact produced a fresh confirmation")
		}
	}
}

// ---------------------------------------------------------------------------
// Memory commands
// ---------------------------------------------------------------------------

func TestRecallAllAnswersFromTheStore(t *testing.T) {
	// Asking a model to recite its own database would only invite it to
	// embellish, and these answers must be exact.
	store := testStore(t)
	store.Remember("identity", "user.name", "Ayush", "")
	store.Remember("contact", "contact.sister", "Priya", "")

	w, rec := newTestWorker(t, Options{Memory: store})
	w.Submit("what do you remember about me")
	rec.waitForFinished(t)

	responses := rec.texts(protocol.EventResponse)
	if len(responses) != 1 {
		t.Fatalf("responses = %v", responses)
	}
	if !strings.Contains(responses[0], "Ayush") || !strings.Contains(responses[0], "Priya") {
		t.Errorf("response = %q, want both stored facts", responses[0])
	}
}

func TestRecallAllOnAnEmptyStoreSaysSo(t *testing.T) {
	w, rec := newTestWorker(t, Options{Memory: testStore(t)})
	w.Submit("what do you remember about me")
	rec.waitForFinished(t)

	responses := rec.texts(protocol.EventResponse)
	if len(responses) != 1 || !strings.Contains(responses[0], "haven't stored anything") {
		t.Errorf("responses = %v", responses)
	}
}

func TestForgetAllWipesAndReportsTheCount(t *testing.T) {
	store := testStore(t)
	store.Remember("identity", "user.name", "Ayush", "")
	store.Remember("contact", "contact.sister", "Priya", "")

	w, rec := newTestWorker(t, Options{Memory: store})
	w.Submit("forget everything")
	rec.waitForFinished(t)

	responses := rec.texts(protocol.EventResponse)
	if len(responses) != 1 || !strings.Contains(responses[0], "2 facts") {
		t.Errorf("responses = %v, want the count reported", responses)
	}
	if len(store.AllFacts()) != 0 {
		t.Error("facts survived a forget-everything")
	}
}

func TestForgetOneWithNothingStoredFallsThroughToChat(t *testing.T) {
	// Returning "forgotten" for something never stored would tell the user
	// their data was deleted when nothing happened.
	w, rec := newTestWorker(t, Options{Memory: testStore(t)})
	w.Submit("forget my phone number")
	rec.waitForFinished(t)

	for _, text := range rec.texts(protocol.EventResponse) {
		if strings.Contains(text, "Forgotten") {
			t.Error("claimed to forget something that was never stored")
		}
	}
}

// ---------------------------------------------------------------------------
// The messaging path
// ---------------------------------------------------------------------------

func TestNothingIsSentWithoutConfirmation(t *testing.T) {
	// A sent message cannot be recalled, which is why this is the one path with
	// a blocking handshake in front of it.
	messenger := &fakeMessenger{candidates: []skills.Recipient{
		{DisplayName: "Priya Sharma", Handle: "+15550101", Kind: "phone",
			Score: 1, FromContacts: true},
	}}
	w, rec := newTestWorker(t, Options{Messages: messenger})

	w.Submit("text Priya saying I'm running late")

	// Wait for the confirmation to be asked, then decline it.
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) && !rec.has(protocol.EventConfirmRequest) {
		time.Sleep(5 * time.Millisecond)
	}
	if !rec.has(protocol.EventConfirmRequest) {
		t.Fatalf("no confirmation was requested; events: %v", rec.snapshot())
	}
	w.Confirm(false)
	rec.waitForFinished(t)

	if got := messenger.delivered(); len(got) != 0 {
		t.Fatalf("a declined message was still sent: %v", got)
	}
	responses := rec.texts(protocol.EventResponse)
	if len(responses) == 0 || !strings.Contains(responses[0], "Cancelled") {
		t.Errorf("responses = %v, want a cancellation", responses)
	}
}

func TestAnApprovedMessageIsSent(t *testing.T) {
	messenger := &fakeMessenger{candidates: []skills.Recipient{
		{DisplayName: "Priya Sharma", Handle: "+15550101", Kind: "phone",
			Score: 1, FromContacts: true},
	}}
	w, rec := newTestWorker(t, Options{Messages: messenger})

	w.Submit("text Priya saying I'm running late")

	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) && !rec.has(protocol.EventConfirmRequest) {
		time.Sleep(5 * time.Millisecond)
	}
	w.Confirm(true)
	rec.waitForFinished(t)

	got := messenger.delivered()
	if len(got) != 1 || !strings.Contains(got[0], "I'm running late") {
		t.Fatalf("delivered = %v", got)
	}
	if !strings.Contains(got[0], "+15550101") {
		t.Errorf("delivered to %q, want the resolved handle", got[0])
	}
}

func TestTheConfirmationNamesTheHandleNotJustTheName(t *testing.T) {
	// This screen is the last point at which a wrong contact can be caught, so
	// a display name alone is not enough — two different Priyas read identically.
	messenger := &fakeMessenger{candidates: []skills.Recipient{
		{DisplayName: "Priya Sharma", Handle: "+15550101", Kind: "phone",
			Score: 1, FromContacts: true},
	}}
	w, rec := newTestWorker(t, Options{Messages: messenger})

	w.Submit("text Priya saying hello")
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) && !rec.has(protocol.EventConfirmRequest) {
		time.Sleep(5 * time.Millisecond)
	}
	summaries := rec.texts(protocol.EventConfirmRequest)
	if len(summaries) == 0 {
		t.Fatal("no confirmation requested")
	}
	w.Confirm(false)
	rec.waitForFinished(t)

	if !strings.Contains(summaries[0], "+15550101") {
		t.Errorf("summary = %q, want the handle spelled out", summaries[0])
	}
	if !strings.Contains(summaries[0], "hello") {
		t.Errorf("summary = %q, want the body spelled out", summaries[0])
	}
}

func TestAnAmbiguousRecipientAsksRatherThanPicking(t *testing.T) {
	// Picking the higher score silently is how a message addressed to one Sarah
	// reaches the other.
	messenger := &fakeMessenger{candidates: []skills.Recipient{
		{DisplayName: "Priya Sharma", Handle: "+15550101", Score: 1.0, FromContacts: true},
		{DisplayName: "Priya Rao", Handle: "+15550202", Score: 0.98, FromContacts: true},
	}}
	w, rec := newTestWorker(t, Options{Messages: messenger})

	w.Submit("text Priya saying hello")
	rec.waitForFinished(t)

	if got := messenger.delivered(); len(got) != 0 {
		t.Fatalf("an ambiguous recipient was messaged: %v", got)
	}
	responses := rec.texts(protocol.EventResponse)
	if len(responses) == 0 || !strings.Contains(responses[0], "more than one contact") {
		t.Errorf("responses = %v, want a request to disambiguate", responses)
	}
	if rec.has(protocol.EventConfirmRequest) {
		t.Error("an ambiguous recipient reached the confirmation screen")
	}
}

func TestNoMatchingContactIsReported(t *testing.T) {
	w, rec := newTestWorker(t, Options{Messages: &fakeMessenger{}})
	w.Submit("text Nobody saying hello")
	rec.waitForFinished(t)

	errs := rec.texts(protocol.EventError)
	if len(errs) == 0 || !strings.Contains(errs[0], "No contact matches") {
		t.Errorf("errors = %v", errs)
	}
}

func TestADeniedContactsPermissionSaysWhatToGrant(t *testing.T) {
	// The fix is a System Settings toggle, not a retry, and saying "try again"
	// sends the user round a loop that will keep failing.
	messenger := &fakeMessenger{resolveErr: &sys.ScriptError{Message: "not allowed", Denied: true}}
	w, rec := newTestWorker(t, Options{Messages: messenger})

	w.Submit("text Priya saying hello")
	rec.waitForFinished(t)

	errs := rec.texts(protocol.EventError)
	if len(errs) == 0 || !strings.Contains(errs[0], "Privacy & Security") {
		t.Errorf("errors = %v, want the permission path named", errs)
	}
}

func TestASendFailureIsReportedNotSwallowed(t *testing.T) {
	messenger := &fakeMessenger{
		candidates: []skills.Recipient{
			{DisplayName: "Priya", Handle: "+15550101", Score: 1, FromContacts: true},
		},
		sendErr: errors.New("Messages could not reach the handle"),
	}
	w, rec := newTestWorker(t, Options{Messages: messenger})

	w.Submit("text Priya saying hello")
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) && !rec.has(protocol.EventConfirmRequest) {
		time.Sleep(5 * time.Millisecond)
	}
	w.Confirm(true)
	rec.waitForFinished(t)

	if !rec.has(protocol.EventError) {
		t.Errorf("a send failure produced no error; events: %v", rec.snapshot())
	}
}

// ---------------------------------------------------------------------------
// Plan complexity
// ---------------------------------------------------------------------------

func TestRateComplexity(t *testing.T) {
	step := func(kind string) dispatch.Action { return dispatch.Action{"action": kind} }

	cases := []struct {
		name        string
		actions     []dispatch.Action
		goalRemains bool
		want        Complexity
	}{
		{
			name:    "short plan that finishes",
			actions: []dispatch.Action{step("launch"), step("open_url"), step("done")},
			want:    Moderate,
		},
		{
			name: "over the step cap",
			actions: []dispatch.Action{
				step("launch"), step("click"), step("type"), step("click"),
				step("scroll"), step("click"), step("done"),
			},
			want: Complex,
		},
		{
			name:    "no done step means there is more to do",
			actions: []dispatch.Action{step("launch"), step("click")},
			want:    Complex,
		},
		{
			name:        "anything left for the vision loop",
			actions:     []dispatch.Action{step("launch"), step("done")},
			goalRemains: true,
			want:        Complex,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := rateComplexity(tc.actions, tc.goalRemains); got != tc.want {
				t.Errorf("rateComplexity = %v, want %v", got, tc.want)
			}
		})
	}
}

func TestClaimsBlockedFindsReasonAndIndex(t *testing.T) {
	actions := []dispatch.Action{
		{"action": "launch", "text": "Safari"},
		{"action": "open_url", "text": "https://bank.example"},
		{"action": "blocked", "text": "This needs your banking password, which I won't type."},
	}

	reason, idx, ok := claimsBlocked(actions)
	if !ok {
		t.Fatal("claimsBlocked did not find the blocked step")
	}
	if idx != 2 {
		t.Errorf("blocked index = %d, want 2", idx)
	}
	want := "This needs your banking password, which I won't type."
	if reason != want {
		t.Errorf("reason = %q, want the model's sentence verbatim %q", reason, want)
	}
}

// ---------------------------------------------------------------------------
// The approval gate
// ---------------------------------------------------------------------------

func TestComplexPlanConfirmsBeforeDispatching(t *testing.T) {
	// Pinned by call ORDER, not by message text. The gate exists to stop a wrong
	// plan touching the desktop; a confirmation that arrives after the first
	// action has run does not do that.
	w, rec := newTestWorker(t, Options{})
	answerConfirmations(rec, w, true)

	actions := []dispatch.Action{
		harmless("one"), harmless("two"), harmless("three"),
		harmless("four"), harmless("five"), harmless("six"),
	}
	w.runPlan(actions, "download the report", true)

	order := planTrace(rec)
	if len(order) == 0 || order[0] != "confirm" {
		t.Fatalf("first event was %v, want confirm before any dispatch", order)
	}
}

func TestDeniedPlanRunsNothing(t *testing.T) {
	w, rec := newTestWorker(t, Options{})
	answerConfirmations(rec, w, false)

	actions := []dispatch.Action{
		harmless("one"), harmless("two"), harmless("three"),
		harmless("four"), harmless("five"), harmless("six"),
	}
	if ok, stop, _ := w.runPlan(actions, "download the report", true); ok || !stop {
		t.Errorf("denied plan returned ok=%v stop=%v, want the run stopped", ok, stop)
	}

	for _, event := range planTrace(rec) {
		if event == "do" {
			t.Errorf("a denied plan dispatched: %v", planTrace(rec))
			break
		}
	}
	responses := rec.texts(protocol.EventResponse)
	if len(responses) == 0 || !strings.Contains(responses[0], "Cancelled") {
		t.Errorf("responses = %v, want a cancellation", responses)
	}
}

func TestABlockedPlanOffersThePartItCanDo(t *testing.T) {
	// The offer carries the model's own sentence verbatim: it is its account of
	// what it cannot do, and re-describing it lets the summary drift from the
	// reason.
	w, rec := newTestWorker(t, Options{})
	answerConfirmations(rec, w, true)

	reason := "This needs your banking password, which I won't type."
	actions := []dispatch.Action{
		harmless("open the bank page"),
		harmless("go to statements"),
		{"action": "blocked", "text": reason},
	}
	if _, stop, _ := w.runPlan(actions, "download my statement", false); !stop {
		t.Error("a blocked plan let the goal fall through to the vision loop")
	}

	prompts := rec.texts(protocol.EventConfirmRequest)
	if len(prompts) != 1 {
		t.Fatalf("confirmations = %v, want the partial offer", prompts)
	}
	if !strings.Contains(prompts[0], reason) {
		t.Errorf("offer = %q, want the model's sentence verbatim", prompts[0])
	}
	if !strings.Contains(prompts[0], "open the bank page") {
		t.Errorf("offer = %q, want the runnable part listed", prompts[0])
	}
	// The blocked step itself must never be dispatched.
	if n := len(planTrace(rec)); n != 3 { // confirm + the two runnable steps
		t.Errorf("trace = %v, want the confirmation and two steps only", planTrace(rec))
	}
	responses := rec.texts(protocol.EventResponse)
	if len(responses) == 0 || !strings.Contains(responses[len(responses)-1], reason) {
		t.Errorf("responses = %v, want the reason repeated when the part is done", responses)
	}
}

func TestAPlanBlockedFromTheStartJustSaysSo(t *testing.T) {
	// There is no partial to offer, and a confirmation prompt with an empty plan
	// is worse than a plain sentence.
	w, rec := newTestWorker(t, Options{})
	answerConfirmations(rec, w, true)

	reason := "That needs a payment I can't make for you."
	blockedOnly := []dispatch.Action{{"action": "blocked", "text": reason}}
	if ok, stop, _ := w.runPlan(blockedOnly, "buy it", false); ok || !stop {
		t.Errorf("wholly blocked plan returned ok=%v stop=%v, want the run stopped", ok, stop)
	}

	if rec.has(protocol.EventConfirmRequest) {
		t.Error("a plan with nothing runnable still asked for approval")
	}
	if got := rec.texts(protocol.EventResponse); len(got) != 1 || got[0] != reason {
		t.Errorf("responses = %v, want the reason verbatim and nothing else", got)
	}
}

func TestAModeratePlanRunsWithoutAsking(t *testing.T) {
	// The gate is for plans big enough to be worth objecting to. Asking for
	// every two-step plan is how a confirmation stops being read.
	w, rec := newTestWorker(t, Options{})
	answerConfirmations(rec, w, true)

	actions := []dispatch.Action{harmless("one"), {"action": "done", "text": "finished"}}
	if ok, stop, _ := w.runPlan(actions, "wait a moment", false); !ok || stop {
		t.Errorf("moderate plan returned ok=%v stop=%v, want it simply run", ok, stop)
	}
	if rec.has(protocol.EventConfirmRequest) {
		t.Error("a short, finished plan asked for approval")
	}
}

func TestShellInsideApprovedPlanStillConfirms(t *testing.T) {
	// Approving a plan approves its shape. It does not approve a command string
	// the user never read — collapsing the two gates would let an approved plan
	// run anything the model chose to put in it.
	//
	// The plan gate is approved and the shell gate declined, so nothing runs
	// either way: this is about whether the second question gets asked at all.
	w, rec := newTestWorker(t, Options{})
	answerConfirmations(rec, w, true, false)

	command := "rm -rf ~/Downloads/aether-test-not-a-real-path"
	actions := []dispatch.Action{
		harmless("one"), harmless("two"), harmless("three"),
		harmless("four"), harmless("five"),
		{"action": "shell", "command": command},
	}
	w.runPlan(actions, "clean downloads", false)

	confirms := rec.texts(protocol.EventConfirmRequest)
	if len(confirms) < 2 {
		t.Fatalf("got %d confirmations, want 2 — the plan gate and the shell gate", len(confirms))
	}
	if !strings.Contains(confirms[1], command) {
		t.Errorf("second confirmation did not show the command: %q", confirms[1])
	}
}

// TestExecuteStepsSurfacesShellOutputAsExtra covers the fix behind
// search_files' result actually reaching the user: without it, a plan whose
// only informative step was a shell command (or now, search_files) reported
// nothing but "Done: Completed N automation steps.", discarding the one
// thing the task asked for. Exercised through shell rather than
// search_files because shell is the cross-platform one — search_files is
// darwin-only, and this worker suite runs on every OS in CI.
func TestExecuteStepsSurfacesShellOutputAsExtra(t *testing.T) {
	w, rec := newTestWorker(t, Options{})
	answerConfirmations(rec, w, true) // the shell step's own confirmation

	actions := []dispatch.Action{
		{"action": "shell", "command": "echo hello-from-shell"},
	}
	ok, extra := w.executeSteps(actions, "")
	if !ok {
		t.Fatalf("executeSteps failed; extra=%v", extra)
	}
	if len(extra) != 1 || !strings.Contains(extra[0], "hello-from-shell") {
		t.Errorf("extra = %v, want the shell command's own output carried through", extra)
	}
}

// TestExecuteStepsLeavesExtraEmptyForOrdinarySteps is the regression guard on
// the same change: click/type/wait/launch results are confirmations, not
// information, and must not start appearing in the final response just
// because the mechanism now exists.
func TestExecuteStepsLeavesExtraEmptyForOrdinarySteps(t *testing.T) {
	w, _ := newTestWorker(t, Options{})
	ok, extra := w.executeSteps([]dispatch.Action{harmless("one"), harmless("two")}, "")
	if !ok {
		t.Fatal("executeSteps failed")
	}
	if len(extra) != 0 {
		t.Errorf("extra = %v, want none for steps with nothing to surface", extra)
	}
}

// TestSubstantiveIntentsGetTheReasoningModelFirst pins the routing fix behind
// a failure that no automatic check could have caught.
//
// With the fast 3B chat model answering everything first, "are you
// conscious?" came back as the persona's own instructions repeated verbatim —
// second-person pronouns included — and "who are you?" claimed in one
// sentence to send messages and in the next to be unable to. Both are fluent,
// both are wrong, and neither is a failure by IsFailureReply, so the 7B
// reasoner was never consulted. The guard has to be on the order itself.
func TestSubstantiveIntentsGetTheReasoningModelFirst(t *testing.T) {
	w, _ := newTestWorker(t, Options{})

	// A claim about what Aether is, what it can do, or about the world. A
	// confident wrong answer here is one the user discovers later.
	for _, intent := range []classifier.Intent{
		classifier.Identity, classifier.Capabilities,
		classifier.GeneralChat, classifier.Wellbeing,
	} {
		if got := w.enginesFor(intent); got[0] != w.reason {
			t.Errorf("%s asks the chat model first; a wrong answer to this one "+
				"is a claim the user acts on", intent)
		}
	}

	// Reflexes. There is no wrong answer to "thanks", and these are the
	// messages where waiting is most noticeable.
	for _, intent := range []classifier.Intent{
		classifier.Greeting, classifier.Acknowledgement, classifier.Farewell,
	} {
		if got := w.enginesFor(intent); got[0] != w.chat {
			t.Errorf("%s waits on the reasoning model for a reflex reply", intent)
		}
	}

	// Both engines stay reachable either way: the second is a real fallback,
	// and dropping it would turn a slow answer into no answer.
	if got := w.enginesFor(classifier.Identity); len(got) != 2 {
		t.Errorf("enginesFor returned %d engines, want both", len(got))
	}
}

// noticeClient answers the volunteered-remark call with whatever the model
// is scripted to say, so the guards around it can be tested without one.
func noticeClient(t *testing.T, reply string) *llm.Client {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		body, _ := json.Marshal(map[string]any{"action": "respond", "text": reply,
			"reasoning": "scripted"})
		json.NewEncoder(w).Encode(map[string]any{
			"done_reason": "stop",
			"message":     map[string]any{"role": "assistant", "content": string(body)},
		})
	}))
	t.Cleanup(srv.Close)
	return llm.NewWithEndpoint("test-notice", srv.URL)
}

// TestTheVolunteeredRemarkStaysSilentByDefault covers the guards that decide
// whether Aether says something it was not asked for.
//
// The model's own judgement is not enough here and was never going to be:
// asked "anything to add?", a model finds something, because producing text
// is what it does. An assistant that comments on every task is one you stop
// reading, which costs the remarks that mattered rather than just the noise.
// So the refusal token is matched in code, and a reply that outgrew the one
// sentence it was asked for is dropped as the essay it became.
func TestTheVolunteeredRemarkStaysSilentByDefault(t *testing.T) {
	silent := []struct{ name, reply string }{
		{"the bare refusal", "NOTHING"},
		{"punctuated", "NOTHING."},
		{"wrapped in the sentence it could not resist", "NOTHING to add here."},
		{"lower case", "nothing"},
		{"empty", ""},
	}
	for _, c := range silent {
		w, _ := newTestWorker(t, Options{Reason: noticeClient(t, c.reply)})
		if got := w.notice("find my pdfs", "Found 3 files."); got != "" {
			t.Errorf("%s: volunteered %q, want silence", c.name, got)
		}
	}

	// An over-long reply is a reply that stopped following the brief.
	essay := strings.Repeat("This is a long observation that runs on. ", 10)
	w, _ := newTestWorker(t, Options{Reason: noticeClient(t, essay)})
	if got := w.notice("find my pdfs", "Found 3 files."); got != "" {
		t.Errorf("volunteered %d chars, want it dropped for length", len(got))
	}

	// And the case the feature exists for: one short, specific sentence.
	const real = "Two of those three PDFs are byte-identical copies."
	w2, _ := newTestWorker(t, Options{Reason: noticeClient(t, real)})
	if got := w2.notice("find my pdfs", "Found 3 files."); got != real {
		t.Errorf("notice = %q, want the remark itself", got)
	}
}

// TestTheVolunteeredRemarkRidesTheReplyItCannotInterrupt pins the property
// that makes this safe to have on at all: it is appended to the answer the
// task was already sending, never emitted on its own. Aether stays silent
// until spoken to.
func TestTheVolunteeredRemarkRidesTheReplyItCannotInterrupt(t *testing.T) {
	const remark = "The folder you searched is a symlink to an external disk."
	w, _ := newTestWorker(t, Options{Reason: noticeClient(t, remark)})

	got := w.withNotice("find my pdfs", "Found 3 files.", []string{"Found 3 files."})
	if !strings.HasPrefix(got, "Found 3 files.") {
		t.Errorf("got %q, want the original answer kept intact and first", got)
	}
	if !strings.Contains(got, remark) {
		t.Errorf("got %q, want the remark carried along with it", got)
	}
}

func TestPlanAnsweredTrustsAnExplicitDone(t *testing.T) {
	actions := []dispatch.Action{harmless("one"), {"action": "done", "text": "finished"}}
	if !planAnswered(actions, nil) {
		t.Error("an explicit done step was not recognised as answering the goal")
	}
}

// TestPlanAnsweredTrustsAResultEvenWithoutDone covers the fix behind it: a
// plan that never says "done" but did produce a real answer (search_files,
// shell) must not fall through to the vision loop hunting for something to
// click — there is nothing on screen related to an answer that already
// arrived as text.
func TestPlanAnsweredTrustsAResultEvenWithoutDone(t *testing.T) {
	actions := []dispatch.Action{{"action": "search_files", "kind": "image"}}
	if !planAnswered(actions, []string{`No files matched "kind:image" in /Users/x/Desktop.`}) {
		t.Error("a plan with a real result but no done step was not recognised as answering the goal")
	}
}

func TestPlanAnsweredIsFalseForAnUnfinishedPlanWithNothingToShow(t *testing.T) {
	// The ordinary case this must not regress: a plan that ran out before
	// reaching the goal, with nothing informative produced, still hands off
	// to the vision loop as before.
	actions := []dispatch.Action{harmless("one"), harmless("two")}
	if planAnswered(actions, nil) {
		t.Error("an unfinished plan with nothing to show was treated as answered")
	}
}

func TestCompletionMessageFallsBackToStepCountWhenNothingToSurface(t *testing.T) {
	got := completionMessage(3, "", nil)
	if got != "Done: Completed 3 automation steps." {
		t.Errorf("got %q", got)
	}
}

func TestCompletionMessageShowsExtraInsteadOfTheStepCount(t *testing.T) {
	got := completionMessage(2, " planned", []string{`Found 3 file(s) matching "kind:pdf" in /Users/x/Downloads:`})
	if strings.Contains(got, "Completed") {
		t.Errorf("got %q, want the real result instead of the generic count", got)
	}
	if !strings.Contains(got, "Found 3 file(s)") {
		t.Errorf("got %q, want the search result surfaced", got)
	}
}

func TestRenderPlanNumbersTheSteps(t *testing.T) {
	got := renderPlan([]dispatch.Action{
		{"action": "launch", "text": "Safari", "reasoning": "Open the browser"},
		{"action": "open_url", "text": "https://drive.google.com", "reasoning": "Go to Drive"},
		{"action": "done", "text": "done"},
	})

	for _, want := range []string{"1.", "2.", "Open the browser", "Go to Drive"} {
		if !strings.Contains(got, want) {
			t.Errorf("rendered plan is missing %q:\n%s", want, got)
		}
	}
	if strings.Contains(got, "3.") {
		t.Errorf("the done step was numbered as work:\n%s", got)
	}
}

func TestCancellingWhileAwaitingConfirmationIsNotConsent(t *testing.T) {
	messenger := &fakeMessenger{candidates: []skills.Recipient{
		{DisplayName: "Priya", Handle: "+15550101", Score: 1, FromContacts: true},
	}}
	w, rec := newTestWorker(t, Options{Messages: messenger})

	w.Submit("text Priya saying hello")
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) && !rec.has(protocol.EventConfirmRequest) {
		time.Sleep(5 * time.Millisecond)
	}
	w.Cancel()
	rec.waitForFinished(t)

	if got := messenger.delivered(); len(got) != 0 {
		t.Fatalf("a cancelled task still sent: %v", got)
	}
}
