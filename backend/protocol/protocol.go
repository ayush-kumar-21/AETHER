// Package protocol is the line protocol the Flutter frontend speaks.
//
// Ported from aether/bridge.py. One JSON object per line: commands up stdin,
// events down stdout. The shapes here are a *contract* with
// frontend/lib/backend.dart, which matches on "event" and reads "text",
// "value", "models" and "models_ready" by name. Renaming a field breaks a running
// app with no compile error anywhere, which is why every one is pinned with an
// explicit tag rather than left to a marshalling convention.
//
// stderr is the log and is deliberately not part of this: the frontend forwards
// it to its own, so anything written to stdout that is not a protocol line
// corrupts the stream.
//
// Why stdio rather than a socket: there is exactly one frontend, on the same
// machine, whose lifetime is the backend's lifetime. A port would need a number
// nothing else has taken, a handshake to prove the peer is ours, and its own
// teardown — all to reach a process the OS already hands us a pipe to. Killing
// the parent closes the pipe, which ends us; no orphan, no stale socket file.
package protocol

import (
	"encoding/json"
	"fmt"
)

// Command is an instruction from the frontend.
type Command struct {
	Cmd      string `json:"cmd"`
	Task     string `json:"task,omitempty"`
	Approved bool   `json:"approved,omitempty"`
}

// The commands backend.dart sends.
const (
	CmdSubmit       = "submit"
	CmdConfirm      = "confirm"
	CmdCancel       = "cancel"
	CmdPing         = "ping"
	CmdVoiceEnable  = "voice_enable"
	CmdVoiceDisable = "voice_disable"
)

// Event names, matching the switch in backend.dart's event handler.
const (
	EventReady          = "ready"
	EventBusy           = "busy"
	EventProgress       = "progress"
	EventStatusUpdate   = "status_update"
	EventResponse       = "response"
	EventConfirmRequest = "confirm_request"
	EventHideWindow     = "hide_window"
	EventFinished       = "finished"
	EventError          = "error"
	EventPong           = "pong"
	EventListening      = "listening"
)

// Event is one message to the frontend.
//
// A single struct with omitempty rather than a type per event: the frontend
// reads a flat object and ignores fields it does not need, and one struct keeps
// the wire shape in a single place where it can be compared with the Dart side
// by eye.
type Event struct {
	Event string `json:"event"`
	Text  string `json:"text,omitempty"`
	// Value carries both the bool of "busy" and the int of "progress", so it
	// cannot be typed more narrowly without splitting the struct.
	Value       any               `json:"value,omitempty"`
	ModelsReady *bool             `json:"models_ready,omitempty"`
	Models      map[string]string `json:"models,omitempty"`
	// Audio carries a spoken reply's synthesized speech, base64-encoded WAV.
	// Kept out of the binary-vs-text question the rest of this protocol
	// already settled for screenshots: nothing here ever touches disk, and a
	// reply clip is small enough that base64's ~33% overhead over a local
	// pipe does not matter.
	Audio       string `json:"audio,omitempty"`
	AudioFormat string `json:"audio_format,omitempty"`
}

// Line renders the event as one protocol line, newline included.
//
// Marshalling cannot fail for these field types, and a caller that had to
// handle an impossible error at every send would be worse off; a failure
// returns the empty string and the caller drops the line rather than writing
// one half-formed onto the protocol channel.
func (e Event) Line() string {
	b, err := json.Marshal(e)
	if err != nil {
		return ""
	}
	return string(b) + "\n"
}

// Ready is sent once at startup.
//
// modelsReady false makes the frontend explain that deterministic automation
// still works but conversation does not, which is a very different message
// from a backend that failed to start. It is false when Ollama could not be
// reached at all or when a configured slot names a model that was never
// pulled — see modelsReady in cmd/aether.
func Ready(models map[string]string, modelsReady bool) Event {
	return Event{Event: EventReady, Models: models, ModelsReady: &modelsReady}
}

// Busy drives the orb and the shimmer.
//
// It has no worker signal behind it — it is emitted around a task's lifetime so
// the frontend can drive its own state without having to infer it from the
// other events.
func Busy(v bool) Event { return Event{Event: EventBusy, Value: v} }

// Listening drives the voice indicator around one call to AwaitUtterance.
//
// It has no worker signal behind it, same as Busy — emitted around a call's
// lifetime so the frontend does not have to infer it from other events.
func Listening(v bool) Event { return Event{Event: EventListening, Value: v} }

// Progress is 0-100. The frontend shows a bar only while this is present.
func Progress(pct int) Event { return Event{Event: EventProgress, Value: pct} }

// Status is a line of narration while the task runs.
func Status(text string) Event { return Event{Event: EventStatusUpdate, Text: text} }

// Response is the answer to the user.
func Response(text string) Event { return Event{Event: EventResponse, Text: text} }

// HideWindow asks the frontend to get out of the way before automation begins.
//
// Every observation the worker makes after this is of the user's screen, and
// until Aether is off it the frontmost app *is* Aether.
func HideWindow() Event { return Event{Event: EventHideWindow} }

// ConfirmRequest shows an action that leaves the machine and waits for an
// answer. The worker blocks until the frontend replies with CmdConfirm.
func ConfirmRequest(summary string) Event {
	return Event{Event: EventConfirmRequest, Text: summary}
}

// Errorf reports a failure. The frontend latches this, so a later Finished does
// not quietly repaint the failure as a success.
func Errorf(format string, args ...any) Event {
	return Event{Event: EventError, Text: fmt.Sprintf(format, args...)}
}

// Finished ends the task. Always sent, including after an error, and always
// after it — the frontend relies on that order.
func Finished() Event { return Event{Event: EventFinished} }

// Pong answers a ping, so a caller can tell a live backend from a wedged one.
func Pong() Event { return Event{Event: EventPong} }
