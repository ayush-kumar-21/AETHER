// Package voice orchestrates push-to-talk: it asks the sidecar to wait for
// an utterance, submits the transcribed text exactly like a typed command,
// and — only for a task that arrived this way — speaks the reply back.
//
// Nothing here is a new way to run a task. Worker.Submit is the only door.
package voice

import (
	"context"
	"encoding/base64"
	"fmt"
	"log"
	"sync"
	"time"

	"github.com/azuredrive/aether/backend/config"
	"github.com/azuredrive/aether/backend/protocol"
	"github.com/azuredrive/aether/backend/sys/pb"
)

// sidecar is the slice of sys.Sidecar Manager needs: a fresh voice client on
// every call, so a sidecar restart (a new gRPC connection under the hood) is
// picked up automatically instead of Manager being bound forever to a client
// built from a connection that no longer exists.
type sidecar interface {
	Voice() pb.VoiceClient
}

// awaitErrBackoff is how long runAwaitLoop pauses after an AwaitUtterance
// error before retrying. A recurring error (e.g. a stale connection) would
// otherwise spin the loop at full CPU, flooding the log and emitting
// Listening(true)/Listening(false) pairs thousands of times a second. Two
// seconds is long enough to stop that, short enough that voice recovers
// quickly once the underlying problem (e.g. a sidecar restart) clears.
const awaitErrBackoff = 2 * time.Second

type Manager struct {
	side   sidecar
	submit func(string) bool
	ask    func(string) bool
	// emit reaches the frontend directly, unlike WrapEmit's wrapped `next`:
	// runAwaitLoop runs on its own goroutine, outside any request that would
	// hand it a Response to intercept, so it needs its own way to speak.
	emit func(protocol.Event)

	mu      sync.Mutex
	enabled bool
	cancel  context.CancelFunc

	spokenMu sync.Mutex
	spoken   bool // true only while the in-flight task arrived by voice
}

// NewManager wires a Manager to the sidecar and the worker's task/consent
// gates. The model directory lives entirely on the Rust side (Task 3's
// models::model_path) — Go never reads or writes it, so there is nothing for
// this constructor to take beyond what it actually uses.
func NewManager(side sidecar, submit func(string) bool, ask func(string) bool, emit func(protocol.Event)) *Manager {
	return &Manager{side: side, submit: submit, ask: ask, emit: emit}
}

// Enable asks for consent, downloads the models if needed, and starts the
// background AwaitUtterance loop. Declining consent is a normal outcome, not
// an error a caller needs to log loudly — but it is reported as an error so
// the caller does not proceed to start a loop against models that were never
// fetched.
func (m *Manager) Enable(ctx context.Context) error {
	if !m.ask("Download about 230MB of speech models to enable voice?") {
		return fmt.Errorf("voice: download declined")
	}

	// A value captured once, unlike runAwaitLoop's per-attempt lookup: a
	// sidecar restart mid-download is a rare edge case, and this call is a
	// single stream rather than a loop that could ever pick up a later
	// reconnect anyway.
	client := m.side.Voice()

	stream, err := client.EnsureVoiceModels(ctx, &pb.Empty{})
	if err != nil {
		return fmt.Errorf("voice: %w", err)
	}
	for {
		progress, err := stream.Recv()
		if err != nil {
			return fmt.Errorf("voice: %w", err)
		}
		if progress.GetError() != "" {
			return fmt.Errorf("voice: %s", progress.GetError())
		}
		if progress.GetDone() {
			break
		}
		pct := 0
		if total := progress.GetBytesTotal(); total > 0 {
			pct = int(progress.GetBytesDone() * 100 / total)
		}
		m.emit(protocol.Progress(pct))
	}

	runCtx, cancel := context.WithCancel(ctx)
	m.mu.Lock()
	m.enabled = true
	m.cancel = cancel
	m.mu.Unlock()

	go m.runAwaitLoop(runCtx)
	return nil
}

func (m *Manager) Disable() {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.cancel != nil {
		m.cancel()
	}
	m.enabled = false
}

func (m *Manager) runAwaitLoop(ctx context.Context) {
	for ctx.Err() == nil {
		// Listening spans the whole blocking call below, which is both
		// "waiting for the hotkey" and "actively recording" — AwaitUtterance
		// is a single unary RPC with nothing emitted in between, so Go has no
		// way to tell those two states apart. A precise "recording now"
		// signal needs AwaitUtterance turned into a server-streaming RPC (a
		// proto/Rust/Go change deliberately out of scope here); until then
		// this is "recording-or-waiting," not "recording now," and the
		// frontend must not be read as promising more precision than that.
		m.emit(protocol.Listening(true))
		// Looked up fresh on every attempt, not captured once: if the sidecar
		// restarts (it does this automatically on crash), s.conn is replaced
		// and a client captured earlier would be bound to the old, dead
		// connection forever. Voice() itself is cheap — it just wraps the
		// current conn.
		resp, err := m.side.Voice().AwaitUtterance(ctx, &pb.AwaitRequest{
			Chord:         config.VoiceHotkey,
			MaxDurationMs: config.VoiceMaxUtterance.Milliseconds(),
		})
		m.emit(protocol.Listening(false))
		if err != nil {
			if ctx.Err() != nil {
				return
			}
			log.Printf("[aether] voice: AwaitUtterance: %v", err)
			// See awaitErrBackoff's doc comment: without this, a persistent
			// error spins the loop at full speed instead of degrading to
			// occasional retries.
			select {
			case <-ctx.Done():
				return
			case <-time.After(awaitErrBackoff):
			}
			continue
		}
		text := resp.GetText()
		if text == "" {
			continue
		}
		// Only armed when submit actually accepts the task — Submit refuses
		// (and returns false) while another task is still running, and if
		// that happens the flag must not be left set for whatever unrelated
		// task's response comes through next.
		if m.submit(text) {
			m.spokenMu.Lock()
			m.spoken = true
			m.spokenMu.Unlock()
		}
	}
}

// WrapEmit intercepts a response only when the task that produced it arrived
// by voice, synthesizes it, and forwards a copy carrying the audio alongside
// the original text — then clears the flag so a later typed task never
// speaks by accident. Every other event passes through untouched.
func (m *Manager) WrapEmit(next func(protocol.Event)) func(protocol.Event) {
	return func(e protocol.Event) {
		if e.Event != protocol.EventResponse {
			next(e)
			return
		}
		m.spokenMu.Lock()
		wasSpoken := m.spoken
		m.spoken = false
		m.spokenMu.Unlock()

		if !wasSpoken {
			next(e)
			return
		}

		// Bounded: this runs inline on the worker's own event-emission path
		// (w.emit calls straight into this closure), so an unbounded Speak
		// call would hang the response — and the finished event after it —
		// until the whole backend is restarted. TTS of a short reply is
		// normally sub-second; 5s is generous room above that without letting
		// a hung sidecar freeze the command bar for long.
		speakCtx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		audio, err := m.side.Voice().Speak(speakCtx, &pb.SpeakRequest{Text: e.Text})
		cancel()
		if err != nil {
			log.Printf("[aether] voice: Speak: %v", err)
			next(e)
			return
		}
		e.Audio = base64.StdEncoding.EncodeToString(audio.GetAudio())
		e.AudioFormat = audio.GetFormat()
		next(e)
	}
}
