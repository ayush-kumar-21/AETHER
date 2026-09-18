package worker

// One task's record of what it actually did, and whether it worked.
//
// The worker already knew both of these things and threw them away. Every task
// was planned from nothing — by the deterministic planner if the sentence
// parsed, and otherwise by the vision loop, which is several model calls and a
// screenshot per step. Asking for the same thing twice cost the same twice.
//
// An episode is the raw material procedural memory is made from: the actions
// that ran, in order, and whether an error went out before the task ended. It
// is deliberately *observed* rather than declared — the failure flag comes from
// watching the event stream in `SetEmit` rather than from each path remembering
// to report itself, because the paths that end a task badly are exactly the
// ones least likely to remember.
//
// See `backend/memory/process.go` for what becomes of it.

import (
	"encoding/json"
	"log"
	"strings"
	"sync"

	"github.com/azuredrive/aether/backend/correction"
	"github.com/azuredrive/aether/backend/dispatch"
	"github.com/azuredrive/aether/backend/protocol"
)

type episode struct {
	mu      sync.Mutex
	task    string
	actions []dispatch.Action
	failed  bool
}

// begin starts a fresh record. Called once per task, before anything runs.
func (e *episode) begin(task string) {
	e.mu.Lock()
	defer e.mu.Unlock()
	e.task, e.actions, e.failed = task, nil, false
}

// did notes an action that was actually carried out.
//
// Called after the dispatcher has acted, not before: a plan is a guess and a
// process is a record, and a step that was refused or never reached is not part
// of how the task got done.
func (e *episode) did(action dispatch.Action) {
	e.mu.Lock()
	defer e.mu.Unlock()
	e.actions = append(e.actions, action)
}

// retarget re-points the record at a different request, keeping the actions.
//
// For the correction retry: `run` began the episode with whatever the user
// typed, and what they typed was the complaint. Left alone, the retry's steps
// would be filed under "no, use the Dock instead" as though that were a thing
// anyone would ever ask for again — and the next "no" would demote *that*.
func (e *episode) retarget(task string) {
	e.mu.Lock()
	defer e.mu.Unlock()
	e.task = task
}

// wentWrong marks the task as failed. Idempotent; the first error is enough.
func (e *episode) wentWrong() {
	e.mu.Lock()
	defer e.mu.Unlock()
	e.failed = true
}

// steps renders what ran as the JSON procedural memory stores.
//
// Reasoning is stripped. It is a sentence a model wrote about one moment on one
// screen — useful in the log, actively misleading as part of a recipe replayed
// next week, and it would also make two runs of the same actions look like two
// different processes, which is the one thing the variant fingerprint must not
// do.
func (e *episode) steps() (string, bool) {
	e.mu.Lock()
	defer e.mu.Unlock()
	if len(e.actions) == 0 {
		return "", false
	}
	bare := make([]dispatch.Action, 0, len(e.actions))
	for _, a := range e.actions {
		clean := dispatch.Action{}
		for k, v := range a {
			if k != "reasoning" {
				clean[k] = v
			}
		}
		bare = append(bare, clean)
	}
	raw, err := json.Marshal(bare)
	if err != nil {
		return "", false
	}
	return string(raw), true
}

// learn files the finished episode as a process.
//
// Runs at the end of every task, success or failure — a failure is as much a
// part of learning as a success, and is the only thing that lets a recipe an
// app update broke lose to the one that replaced it.
func (w *Worker) learn() {
	if w.memory == nil {
		return
	}
	steps, ok := w.episode.steps()
	if !ok {
		return
	}
	w.episode.mu.Lock()
	task, failed, ran := w.episode.task, w.episode.failed, len(w.episode.actions)
	w.episode.mu.Unlock()

	p, stored := w.memory.RecordProcess(task, steps, !failed)
	if !stored {
		return
	}
	log.Printf("[aether] learned process for %q: %d step(s), %d/%d, confidence %.2f",
		task, ran, p.Successes, p.Successes+p.Failures, p.Confidence())
	// Remembered so a complaint in the next breath has something to point at.
	w.lastRun.set(p.ID, task)
}

// ---------------------------------------------------------------------------
// Corrections
// ---------------------------------------------------------------------------

// lastRun is the process the most recent task filed, so a complaint about it
// has something to point at.
//
// In memory and per session, deliberately. A correction is a thing said *about
// what just happened*; "no" an hour later, or after a restart, is not about
// anything and must not demote whatever happens to match it best.
type lastRun struct {
	mu   sync.Mutex
	id   int64
	task string
}

func (l *lastRun) set(id int64, task string) {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.id, l.task = id, task
}

func (l *lastRun) get() (int64, string, bool) {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.id, l.task, l.id != 0
}

// handleCorrection acts on "no, not like that", and reports whether it did.
//
// Three things happen, in this order and for different reasons:
//
//  1. The variant that just ran is demoted. It finished, so the outcome said
//     success — the user is the only one who knows it was wrong, and this is
//     the only path by which that judgement reaches the score.
//  2. Any guidance is filed against the *request*, not against the variant, so
//     it survives the variant it was said about falling out of use.
//  3. With guidance, the task is run again. Without it there is nothing new to
//     go on and a retry would do the same thing over — so it is acknowledged
//     and left there.
func (w *Worker) handleCorrection(task string) bool {
	if w.memory == nil {
		return false
	}
	c, ok := correction.Detect(task)
	if !ok {
		return false
	}
	// The guard that makes the grammar safe: with nothing just finished, "no"
	// is only a word, and it goes to conversation like any other.
	id, original, have := w.lastRun.get()
	if !have {
		return false
	}

	demoted := w.memory.Demote(id)
	log.Printf("[aether] correction on %q (demoted=%v, guidance=%q)", original, demoted, c.Guidance)
	// Spent. A second "no" must not demote the same run twice, and the retry
	// below will file its own outcome.
	w.lastRun.set(0, "")

	if c.Guidance == "" {
		w.emit(protocol.Response("Noted — I won't do it that way again."))
		return true
	}

	w.memory.NoteCorrection(original, c.Guidance)
	w.emit(protocol.Status("Noted. Trying that again …"))
	// What runs now is the original request, and that is the key its steps have
	// to be learned under.
	w.episode.retarget(original)
	w.routeSegment(original)
	return true
}

// withCorrections folds what the user has said about this kind of request into
// the goal handed to the planner and the vision loop.
//
// Carried in the goal string rather than through a new parameter on every
// prompt-building call: the model reads the goal, and a note appended to it
// arrives where it is needed without giving the action shape a second place to
// be edited. The *episode* still records the original task, so guidance never
// fragments the key a process is learned under.
// `task` is what the user typed and is the key guidance is filed under; `goal`
// is whatever of it is still to do, and is what the note gets appended to.
// They are the same string whenever the planner parsed nothing, and must not be
// conflated when it parsed something — that mismatch is what made an earlier
// version look up a key nothing was ever written to.
func (w *Worker) withCorrections(task, goal string) string {
	if w.memory == nil {
		return goal
	}
	notes := w.memory.NotesFor(task)
	if len(notes) == 0 {
		return goal
	}
	log.Printf("[aether] applying %d correction(s) to %q", len(notes), task)
	return goal + " (the user has said: " + strings.Join(notes, "; ") + ")"
}
