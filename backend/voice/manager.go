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

	"github.com/azuredrive/aether/backend/config"
	"github.com/azuredrive/aether/backend/protocol"
	"github.com/azuredrive/aether/backend/sys/pb"
)

type Manager struct {
	client  pb.VoiceClient
	submit  func(string)
	ask     func(string) bool
	dataDir string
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

func NewManager(client pb.VoiceClient, submit func(string), ask func(string) bool, dataDir string, emit func(protocol.Event)) *Manager {
	return &Manager{client: client, submit: submit, ask: ask, dataDir: dataDir, emit: emit}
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

	stream, err := m.client.EnsureVoiceModels(ctx, &pb.Empty{})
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
		resp, err := m.client.AwaitUtterance(ctx, &pb.AwaitRequest{
			Chord:         config.VoiceHotkey,
			MaxDurationMs: config.VoiceMaxUtterance.Milliseconds(),
		})
		m.emit(protocol.Listening(false))
		if err != nil {
			if ctx.Err() != nil {
				return
			}
			log.Printf("[aether] voice: AwaitUtterance: %v", err)
			continue
		}
		text := resp.GetText()
		if text == "" {
			continue
		}
		m.spokenMu.Lock()
		m.spoken = true
		m.spokenMu.Unlock()
		m.submit(text)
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

		audio, err := m.client.Speak(context.Background(), &pb.SpeakRequest{Text: e.Text})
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
