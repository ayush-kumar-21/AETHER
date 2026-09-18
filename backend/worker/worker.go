// Package worker runs one task at a time and is the backend's spine.
//
// Ported from aether/worker.py. Everything else here is a function: the planner
// parses, the classifier sorts, safety gates, sys acts. This is the only part
// that holds state, and the state it holds is the answer to three questions the
// frontend can ask at any moment — is something running, may it be interrupted,
// and what is it waiting for.
//
// # The four paths, checked in this order
//
//  0. Skill        — a native, scripted integration handles the whole request
//     (sending a text or an email). Tried first because a
//     scripted send is exact where simulated clicks are a guess.
//  1. Conversation — the local model generates a reply (no screenshot, no
//     planning).
//  2. Automation   — the planner generates deterministic steps and the
//     dispatcher executes them.
//  3. Hybrid       — the planner handles the known part, then a screen-driven
//     interaction loop takes over for the remaining goal.
//
// The ordering is a policy, not an accident. Safety runs *before* routing, so
// it covers chat, automation and the messaging skill at once; a filter that ran
// per-path would eventually miss one, and the one it missed would be the one
// that delivers text to a real person's phone.
package worker

import (
	"log"
	"strings"
	"sync"
	"time"

	"github.com/azuredrive/aether/backend/config"
	"github.com/azuredrive/aether/backend/dispatch"
	"github.com/azuredrive/aether/backend/facts"
	"github.com/azuredrive/aether/backend/llm"
	"github.com/azuredrive/aether/backend/memory"
	"github.com/azuredrive/aether/backend/planner"
	"github.com/azuredrive/aether/backend/protocol"
	"github.com/azuredrive/aether/backend/rag"
	"github.com/azuredrive/aether/backend/safety"
	"github.com/azuredrive/aether/backend/shortcuts"
	"github.com/azuredrive/aether/backend/skills"
	"github.com/azuredrive/aether/backend/sys"
	"github.com/azuredrive/aether/backend/syscmd"
)

// Emit sends one event to the frontend. Called from the worker goroutine, so
// every consumer must be safe to call from it — writing a line to a pipe is.
type Emit func(protocol.Event)

// Desktop is the machine as the worker sees it.
//
// An interface so the worker's own tests never launch anything, click anything,
// or photograph the screen of the machine running them. There is one real
// implementation, and it is three lines long.
type Desktop interface {
	FrontmostApp() string
	RunningApps() []string
	InteractiveElements() []sys.UIElement
	CaptureScreen() (sys.Screenshot, error)
}

// Messenger sends something that leaves the machine.
//
// Behind an interface for a stronger reason than testability: a test that
// accidentally used the real one would text a real person.
type Messenger interface {
	ResolveRecipients(name, prefer string) ([]skills.Recipient, error)
	SendIMessage(handle, body string) (string, error)
	SendEmail(handle, subject, body string) (string, error)
}

// realDesktop is the one implementation that actually touches the machine.
type realDesktop struct{}

func (realDesktop) FrontmostApp() string                   { return sys.FrontmostApp() }
func (realDesktop) RunningApps() []string                  { return sys.RunningApps() }
func (realDesktop) InteractiveElements() []sys.UIElement   { return sys.InteractiveElements() }
func (realDesktop) CaptureScreen() (sys.Screenshot, error) { return sys.CaptureScreen() }

// realMessenger is the one implementation that actually sends.
type realMessenger struct{}

func (realMessenger) ResolveRecipients(name, prefer string) ([]skills.Recipient, error) {
	return skills.ResolveRecipients(name, prefer)
}
func (realMessenger) SendIMessage(handle, body string) (string, error) {
	return skills.SendIMessage(handle, body)
}
func (realMessenger) SendEmail(handle, subject, body string) (string, error) {
	return skills.SendEmail(handle, subject, body)
}

// Worker owns the running task.
type Worker struct {
	emit Emit

	// The three engines. All talk to the same local Ollama server and speak
	// the same dialect; only the model id differs.
	vision *llm.Client
	reason *llm.Client
	chat   *llm.Client

	memory    *memory.Store
	shortcuts *shortcuts.Store
	planner   planner.Planner
	rag       *rag.Engine
	dispatch  *dispatch.Dispatcher
	desktop   Desktop
	messages  Messenger

	// Capture-stream control, as fields so a test can observe the lifecycle
	// without a display — and so no test opens a real stream on the machine
	// running the suite. Every other outward call in this package is already
	// behind a seam for the same reason.
	startRecording func() error
	stopRecording  func()
	recentFrames   func() []sys.Screenshot

	mu      sync.Mutex
	running bool

	// What this task actually did, and whether it worked. Filed as procedural
	// memory when the task ends — see episode.go.
	episode episode
	// The process that task filed, so "no, not like that" can point at it.
	lastRun lastRun

	// The confirmation handshake. The worker blocks on the channel; the
	// frontend's answer releases it.
	confirmMu sync.Mutex
	confirm   chan bool
}

// Options configures a worker. Every field has a working default, and the ones
// worth overriding are the two that touch the outside world.
type Options struct {
	Emit      Emit
	Memory    *memory.Store
	Shortcuts *shortcuts.Store
	Desktop   Desktop
	Messages  Messenger
	RAG       *rag.Engine
	Dispatch  *dispatch.Dispatcher
	Planner   planner.Planner

	// Vision, Reason and Chat override the model slots. Left nil they are built
	// from the configured slots.
	Vision, Reason, Chat *llm.Client
}

// New builds a worker.
//
// The engines are always constructed, even if the local Ollama server turns
// out not to be running — a failed call degrades gracefully on its own (see
// package llm), so nothing here needs to know in advance. Construction does
// no I/O, so three of them cost nothing over one.
func New(opts Options) *Worker {
	w := &Worker{
		emit:      opts.Emit,
		vision:    opts.Vision,
		reason:    opts.Reason,
		chat:      opts.Chat,
		memory:    opts.Memory,
		shortcuts: opts.Shortcuts,
		planner:   opts.Planner,
		rag:       opts.RAG,
		dispatch:  opts.Dispatch,
		desktop:   opts.Desktop,
		messages:  opts.Messages,

		startRecording: sys.StartRecording,
		stopRecording:  sys.StopRecording,
		recentFrames:   sys.RecentFrames,
	}
	if w.vision == nil {
		w.vision = llm.New(config.VisionModel())
	}
	if w.reason == nil {
		w.reason = llm.New(config.ReasoningModel())
	}
	if w.chat == nil {
		w.chat = llm.New(config.ChatModel())
	}
	if w.rag == nil {
		// Shared for its connectivity cache. A per-task engine cached nothing,
		// and every single turn paid the probe before it could start answering.
		w.rag = rag.NewEngine()
	}
	// The depth path, wired here rather than inside package rag: retrieval must
	// not depend on the model client, and a worker whose model is unreachable
	// gets passage ranking instead of nothing.
	if w.rag.Summarise == nil {
		w.rag.Summarise = w.summarisePage
	}
	if w.dispatch == nil {
		w.dispatch = dispatch.New(&dispatch.KillSwitch{})
	}
	if w.desktop == nil {
		w.desktop = realDesktop{}
	}
	if w.messages == nil {
		w.messages = realMessenger{}
	}
	if w.memory != nil {
		// The grammar layer decides whether a free-text note is about the user.
		// Wired here rather than imported by the store, which would make the
		// dependency circular.
		w.memory.IsPersonal = facts.IsPersonal
	}
	return w
}

// Busy reports whether a task is in flight.
func (w *Worker) Busy() bool {
	w.mu.Lock()
	defer w.mu.Unlock()
	return w.running
}

// Dispatcher exposes the dispatcher, so the entry point can register the
// kill-switch hotkey against the same one the worker runs steps through.
func (w *Worker) Dispatcher() *dispatch.Dispatcher { return w.dispatch }

// Submit runs task, unless one is already running. It reports whether the
// task was actually started — false means it was refused because one was
// already in flight, which callers that need to react to refusal (voice, so
// it doesn't misattribute a later reply to the refused utterance) must check.
func (w *Worker) Submit(task string) bool {
	task = strings.TrimSpace(task)
	if task == "" {
		return false
	}

	w.mu.Lock()
	if w.running {
		w.mu.Unlock()
		// Refused rather than queued. A queue would run the second task against
		// a screen the first one has since changed, and the user is still
		// watching the first — they can ask again when it lands.
		w.emit(protocol.Status("Still finishing the last task — one moment."))
		return false
	}
	w.running = true
	w.mu.Unlock()

	w.emit(protocol.Busy(true))
	go w.run(task)
	return true
}

// Cancel interrupts the running task, if there is one.
//
// This sets the same flag the emergency hotkey does, which is what makes cancel
// real: the dispatcher checks it inside a click's glide and inside a shell
// command's wait, so the task stops rather than merely being reported as
// stopped while its next step types into whatever is in front.
func (w *Worker) Cancel() {
	w.dispatch.Kill().Set()
	// A worker parked on a confirmation would otherwise never notice.
	w.answerConfirmation(false)
}

// Confirm delivers the user's answer to a pending confirmation request.
func (w *Worker) Confirm(approved bool) {
	log.Printf("[aether] confirmation answered: %v", approved)
	w.answerConfirmation(approved)
}

func (w *Worker) answerConfirmation(approved bool) {
	w.confirmMu.Lock()
	ch := w.confirm
	w.confirmMu.Unlock()
	if ch == nil {
		return
	}
	// Non-blocking: a second answer for a confirmation already resolved is an
	// ordinary race between the user pressing enter and the task being
	// cancelled, not an error.
	select {
	case ch <- approved:
	default:
	}
}

// askConfirmation shows summary and blocks until the user answers.
//
// Returns false if the task was killed while waiting, so a cancelled run can
// never be read as consent.
func (w *Worker) askConfirmation(summary string) bool {
	ch := make(chan bool, 1)
	w.confirmMu.Lock()
	w.confirm = ch
	w.confirmMu.Unlock()
	defer func() {
		w.confirmMu.Lock()
		w.confirm = nil
		w.confirmMu.Unlock()
	}()

	w.emit(protocol.ConfirmRequest(summary))

	for {
		select {
		case approved := <-ch:
			return approved && !w.killed()
		case <-time.After(200 * time.Millisecond):
			if w.killed() {
				log.Print("[aether] kill switch fired while awaiting confirmation")
				return false
			}
		}
	}
}

func (w *Worker) killed() bool { return w.dispatch.Kill().Fired() }

// AskConfirmation blocks until the frontend answers a pending confirmation,
// or the current one is cancelled. Exported so voice reuses the single
// existing confirm channel — there is one pending confirmation in this
// system at a time, by construction, and voice's model-download consent
// must go through the same gate as everything else that asks, not a second
// one.
func (w *Worker) AskConfirmation(summary string) bool {
	return w.askConfirmation(summary)
}

// SetEmit replaces the event sink. Called exactly once, during main's
// single-threaded startup, strictly before serve() begins reading commands
// and spawning task goroutines — that ordering is what makes a plain field
// assignment safe here without a mutex: every later reader of w.emit
// observes this write through the happens-before edge of that goroutine
// spawn, not through synchronization on the field itself. Never call this
// after the worker is live.
func (w *Worker) SetEmit(fn Emit) {
	// Wrapped so the episode learns of a failure by *watching*, rather than by
	// every path that can end a task badly remembering to report itself. The
	// panic handler in run is one of those paths, and it is precisely the one
	// that would be forgotten.
	w.emit = func(e protocol.Event) {
		if e.Event == protocol.EventError {
			w.episode.wentWrong()
		}
		fn(e)
	}
}

// run is the task's whole lifetime.
//
// Every path is wrapped: finished has to be emitted exactly once, no matter how
// the task ends. Without that guarantee an unexpected failure leaves the
// command bar read-only forever, with no way back short of restarting Aether.
func (w *Worker) run(task string) {
	defer func() {
		if r := recover(); r != nil {
			log.Printf("[aether] task failed unexpectedly: %v", r)
			w.emit(protocol.Errorf("Something went wrong: %v", r))
		}
		// After the recover above, so a task that ended in a panic is filed as
		// the failure it was; before Finished, which is the last thing out.
		w.learn()
		w.mu.Lock()
		w.running = false
		w.mu.Unlock()
		w.emit(protocol.Busy(false))
		w.emit(protocol.Finished())
	}()

	log.Printf("[aether] starting task: %s", task)
	w.episode.begin(task)
	w.dispatch.Kill().Clear()
	w.emit(protocol.Status("Thinking …"))

	w.routeTask(task)
}

// routeTask picks the path (or paths) this task belongs on and runs it.
func (w *Worker) routeTask(task string) {
	// Path -1: the family-friendly gate, ahead of every other path.
	//
	// Placed before routing rather than inside the conversation path because
	// the messaging skill is the case that actually matters: an abusive message
	// routed there is not merely answered, it is delivered to somebody else's
	// phone under the user's name. Runs once, over the original text, before
	// segmentation below — segmentation only ever narrows a substring of text
	// this has already scanned.
	if refrain := safety.Check(task); refrain != "" {
		w.emit(protocol.Response(refrain))
		return
	}

	// A task can genuinely ask for more than one thing — "text mom saying I'm
	// on my way and open spotify" is a message and an automation step, not
	// one or the other. segmentTask only splits where a later clause is an
	// unambiguous instruction of its own (see segment.go); the overwhelming
	// common case comes back as a single segment, and routeSegment on it
	// directly is byte-for-byte what this function used to do.
	segments := segmentTask(task)
	if len(segments) <= 1 {
		w.routeSegment(task)
		return
	}

	log.Printf("[aether] task split into %d segments: %q", len(segments), segments)
	w.routeSegments(segments)
}

// addTurn logs a conversational message, tolerating a worker built without a
// store — which is what the protocol-level tests use.
func (w *Worker) addTurn(role, content string) {
	if w.memory != nil {
		w.memory.AddTurn(role, content)
	}
}

func (w *Worker) recall(query string) string {
	if w.memory == nil {
		return ""
	}
	return w.memory.RenderRecall(query, config.MemoryRecallLimit)
}

// shortcutsFor renders the key combinations that bear on goal, for the prompt.
//
// Falls back to the table compiled into the binary when there is no database —
// it failed to open, or a test did not supply one. The shortcuts are the same
// either way, so a storage problem must not silently cost the model the one
// reference it cannot reliably recall.
func (w *Worker) shortcutsFor(goal string) string {
	candidates := shortcuts.ForPlatform(config.Platform)
	if w.shortcuts != nil {
		if stored := w.shortcuts.ForPlatform(config.Platform); len(stored) > 0 {
			candidates = stored
		}
	}
	return shortcuts.Reference(shortcuts.Relevant(candidates, goal, config.ShortcutsPerPrompt))
}

// commandsFor renders the system commands that bear on goal, for the prompt.
//
// No database backs this one, unlike shortcutsFor — see the ponytail note in
// syscmd's package comment — so it is always the table compiled into the
// binary.
func (w *Worker) commandsFor(goal string) string {
	candidates := syscmd.ForPlatform(config.Platform)
	return syscmd.Reference(syscmd.Relevant(candidates, goal, config.SysCommandsPerPrompt))
}
