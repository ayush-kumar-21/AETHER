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
	"sync"

	"github.com/azuredrive/aether/backend/dispatch"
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
	task, failed := w.episode.task, w.episode.failed
	w.episode.mu.Unlock()

	p, stored := w.memory.RecordProcess(task, steps, !failed)
	if !stored {
		return
	}
	log.Printf("[aether] learned process for %q: %d step(s), %d/%d, confidence %.2f",
		task, len(w.episode.actions), p.Successes, p.Successes+p.Failures, p.Confidence())
}
