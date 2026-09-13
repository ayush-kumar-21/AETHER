package voice

import (
	"context"
	"sync"
	"testing"

	"google.golang.org/grpc"

	"github.com/azuredrive/aether/backend/protocol"
	"github.com/azuredrive/aether/backend/sys/pb"
)

// fakeVoiceClient is a minimal stand-in for pb.VoiceClient. EnsureVoiceModels
// streams one done:true, AwaitUtterance is not exercised by these tests, and
// Speak returns a fixed byte slice while recording the text it was called
// with.
type fakeVoiceClient struct {
	speakCalls []string
}

func (f *fakeVoiceClient) AwaitUtterance(ctx context.Context, in *pb.AwaitRequest, opts ...grpc.CallOption) (*pb.UtteranceText, error) {
	<-ctx.Done()
	return nil, ctx.Err()
}

func (f *fakeVoiceClient) Speak(ctx context.Context, in *pb.SpeakRequest, opts ...grpc.CallOption) (*pb.SpeechAudio, error) {
	f.speakCalls = append(f.speakCalls, in.GetText())
	return &pb.SpeechAudio{Audio: []byte("wav-bytes"), Format: "wav"}, nil
}

func (f *fakeVoiceClient) EnsureVoiceModels(ctx context.Context, in *pb.Empty, opts ...grpc.CallOption) (grpc.ServerStreamingClient[pb.ModelProgress], error) {
	return &fakeProgressStream{}, nil
}

// fakeProgressStream implements grpc.ServerStreamingClient[pb.ModelProgress]
// just enough to hand back one done:true message.
type fakeProgressStream struct {
	grpc.ClientStream
	sent bool
}

func (s *fakeProgressStream) Recv() (*pb.ModelProgress, error) {
	if s.sent {
		return nil, context.Canceled
	}
	s.sent = true
	return &pb.ModelProgress{Done: true}, nil
}

func TestEnableAsksForConfirmationBeforeDownloading(t *testing.T) {
	asked := ""
	m := NewManager(&fakeVoiceClient{}, func(string) {}, func(summary string) bool {
		asked = summary
		return true
	}, t.TempDir(), func(protocol.Event) {})

	if err := m.Enable(context.Background()); err != nil {
		t.Fatalf("Enable: %v", err)
	}
	if asked == "" {
		t.Error("Enable must ask for confirmation before downloading models")
	}
	m.Disable()
}

func TestEnableDoesNothingWithoutConsent(t *testing.T) {
	client := &fakeVoiceClient{}
	m := NewManager(client, func(string) {}, func(string) bool { return false }, t.TempDir(), func(protocol.Event) {})

	if err := m.Enable(context.Background()); err == nil {
		t.Error("Enable must fail when the user declines the download")
	}
}

func TestRunAwaitLoopEmitsListeningAroundEachCall(t *testing.T) {
	var mu sync.Mutex
	var events []protocol.Event
	started := make(chan struct{})
	var once sync.Once
	client := &fakeVoiceClient{}
	m := NewManager(client, func(string) {}, func(string) bool { return true }, t.TempDir(), func(e protocol.Event) {
		mu.Lock()
		events = append(events, e)
		mu.Unlock()
		once.Do(func() { close(started) })
	})

	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() {
		m.runAwaitLoop(ctx)
		close(done)
	}()
	// Wait for the loop to actually reach the blocking call (signalled by its
	// "listening true" emit) before cancelling — cancelling first races
	// ctx.Err() at the top of the loop and can skip the body entirely.
	<-started
	cancel()
	<-done

	mu.Lock()
	defer mu.Unlock()
	if len(events) != 2 {
		t.Fatalf("got %d events, want 2 (listening true, listening false); events=%+v", len(events), events)
	}
	if events[0].Event != protocol.EventListening || events[0].Value != true {
		t.Errorf("first event = %+v, want listening=true", events[0])
	}
	if events[1].Event != protocol.EventListening || events[1].Value != false {
		t.Errorf("second event = %+v, want listening=false", events[1])
	}
}

func TestWrapEmitSpeaksOnlyWhenTheLastTaskArrivedByVoice(t *testing.T) {
	var forwarded []protocol.Event
	client := &fakeVoiceClient{}
	m := NewManager(client, func(string) {}, func(string) bool { return true }, t.TempDir(), func(protocol.Event) {})
	wrapped := m.WrapEmit(func(e protocol.Event) { forwarded = append(forwarded, e) })

	// A response with no preceding voice-sourced Submit must not speak.
	wrapped(protocol.Response("typed reply"))
	if len(client.speakCalls) != 0 {
		t.Error("a typed task's response must not be spoken")
	}
	if len(forwarded) != 1 || forwarded[0].Audio != "" {
		t.Errorf("got %+v, want the plain response forwarded with no audio", forwarded)
	}

	// A response following a voice-sourced Submit must be spoken and carry audio.
	m.spokenMu.Lock()
	m.spoken = true
	m.spokenMu.Unlock()
	wrapped(protocol.Response("spoken reply"))
	if len(client.speakCalls) != 1 || client.speakCalls[0] != "spoken reply" {
		t.Errorf("expected Speak to be called once with the reply text, got %v", client.speakCalls)
	}
	if len(forwarded) != 2 || forwarded[1].Audio == "" {
		t.Errorf("got %+v, want the second response to carry audio", forwarded)
	}

	// The flag must clear after use: a third, typed response must not speak.
	wrapped(protocol.Response("typed again"))
	if len(client.speakCalls) != 1 {
		t.Error("spoken flag must clear after being consumed once")
	}
}
