package voice

import (
	"context"
	"sync"
	"testing"
	"time"

	"google.golang.org/grpc"

	"github.com/azuredrive/aether/backend/protocol"
	"github.com/azuredrive/aether/backend/sys/pb"
)

// fakeVoiceClient is a minimal stand-in for pb.VoiceClient. EnsureVoiceModels
// streams progress then done:true, AwaitUtterance returns queued responses
// (or blocks on ctx if none are queued), and Speak returns a fixed byte slice
// while recording the text it was called with (or blocks/errors, for the
// timeout test).
type fakeVoiceClient struct {
	mu         sync.Mutex
	speakCalls []string

	utterances []utteranceResult // consumed in order by AwaitUtterance

	progressChunks []*pb.ModelProgress // sent before the final done:true

	speakDelay time.Duration // Speak blocks this long before returning
}

type utteranceResult struct {
	text string
	err  error
}

func (f *fakeVoiceClient) AwaitUtterance(ctx context.Context, in *pb.AwaitRequest, opts ...grpc.CallOption) (*pb.UtteranceText, error) {
	f.mu.Lock()
	if len(f.utterances) > 0 {
		next := f.utterances[0]
		f.utterances = f.utterances[1:]
		f.mu.Unlock()
		if next.err != nil {
			return nil, next.err
		}
		return &pb.UtteranceText{Text: next.text}, nil
	}
	f.mu.Unlock()
	<-ctx.Done()
	return nil, ctx.Err()
}

func (f *fakeVoiceClient) Speak(ctx context.Context, in *pb.SpeakRequest, opts ...grpc.CallOption) (*pb.SpeechAudio, error) {
	if f.speakDelay > 0 {
		select {
		case <-time.After(f.speakDelay):
		case <-ctx.Done():
			return nil, ctx.Err()
		}
	}
	f.mu.Lock()
	f.speakCalls = append(f.speakCalls, in.GetText())
	f.mu.Unlock()
	return &pb.SpeechAudio{Audio: []byte("wav-bytes"), Format: "wav"}, nil
}

func (f *fakeVoiceClient) EnsureVoiceModels(ctx context.Context, in *pb.Empty, opts ...grpc.CallOption) (grpc.ServerStreamingClient[pb.ModelProgress], error) {
	msgs := append(append([]*pb.ModelProgress{}, f.progressChunks...), &pb.ModelProgress{Done: true})
	return &fakeProgressStream{msgs: msgs}, nil
}

func (f *fakeVoiceClient) speakCallCount() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return len(f.speakCalls)
}

// fakeSidecar implements the `sidecar` interface Manager depends on: Voice()
// returns whatever client is currently set, so a test can simulate a sidecar
// restart by swapping it out mid-test.
type fakeSidecar struct {
	mu     sync.Mutex
	client pb.VoiceClient
}

func (s *fakeSidecar) Voice() pb.VoiceClient {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.client
}

func (s *fakeSidecar) setClient(c pb.VoiceClient) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.client = c
}

// fakeProgressStream implements grpc.ServerStreamingClient[pb.ModelProgress]
// just enough to hand back queued messages in order.
type fakeProgressStream struct {
	grpc.ClientStream
	msgs []*pb.ModelProgress
	i    int
}

func (s *fakeProgressStream) Recv() (*pb.ModelProgress, error) {
	if s.i >= len(s.msgs) {
		return nil, context.Canceled
	}
	m := s.msgs[s.i]
	s.i++
	return m, nil
}

func TestEnableAsksForConfirmationBeforeDownloading(t *testing.T) {
	asked := ""
	side := &fakeSidecar{client: &fakeVoiceClient{}}
	m := NewManager(side, func(string) bool { return true }, func(summary string) bool {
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
	side := &fakeSidecar{client: &fakeVoiceClient{}}
	m := NewManager(side, func(string) bool { return true }, func(string) bool { return false }, t.TempDir(), func(protocol.Event) {})

	if err := m.Enable(context.Background()); err == nil {
		t.Error("Enable must fail when the user declines the download")
	}
}

// TestEnableForwardsDownloadProgress proves bug #2 is fixed: each non-final
// chunk from the EnsureVoiceModels stream must reach the frontend as a
// Progress event, not be silently read and discarded.
func TestEnableForwardsDownloadProgress(t *testing.T) {
	client := &fakeVoiceClient{
		progressChunks: []*pb.ModelProgress{
			{BytesDone: 50, BytesTotal: 200},
			{BytesDone: 200, BytesTotal: 200},
		},
	}
	side := &fakeSidecar{client: client}
	var mu sync.Mutex
	var progressEvents []protocol.Event
	m := NewManager(side, func(string) bool { return true }, func(string) bool { return true }, t.TempDir(), func(e protocol.Event) {
		if e.Event == protocol.EventProgress {
			mu.Lock()
			progressEvents = append(progressEvents, e)
			mu.Unlock()
		}
	})

	if err := m.Enable(context.Background()); err != nil {
		t.Fatalf("Enable: %v", err)
	}
	defer m.Disable()

	mu.Lock()
	defer mu.Unlock()
	if len(progressEvents) != 2 {
		t.Fatalf("got %d progress events, want 2; events=%+v", len(progressEvents), progressEvents)
	}
	if progressEvents[0].Value != 25 {
		t.Errorf("first progress = %+v, want 25%%", progressEvents[0])
	}
	if progressEvents[1].Value != 100 {
		t.Errorf("second progress = %+v, want 100%%", progressEvents[1])
	}
}

func TestRunAwaitLoopEmitsListeningAroundEachCall(t *testing.T) {
	var mu sync.Mutex
	var events []protocol.Event
	started := make(chan struct{})
	var once sync.Once
	side := &fakeSidecar{client: &fakeVoiceClient{}}
	m := NewManager(side, func(string) bool { return true }, func(string) bool { return true }, t.TempDir(), func(e protocol.Event) {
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

// TestRunAwaitLoopOnlyArmsSpokenWhenSubmitAccepts proves bug #1 is fixed: a
// voice utterance that transcribes fine but arrives while a task is already
// running (Submit refuses it, returning false) must not leave `spoken` set —
// otherwise the typed task's eventual response would be spoken aloud.
func TestRunAwaitLoopOnlyArmsSpokenWhenSubmitAccepts(t *testing.T) {
	client := &fakeVoiceClient{
		utterances: []utteranceResult{{text: "hello"}},
	}
	side := &fakeSidecar{client: client}
	m := NewManager(side, func(string) bool { return false /* busy */ }, func(string) bool { return true }, t.TempDir(), func(protocol.Event) {})

	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() {
		m.runAwaitLoop(ctx)
		close(done)
	}()

	// Give the loop time to consume the queued utterance and call submit.
	deadline := time.After(2 * time.Second)
	for {
		m.spokenMu.Lock()
		spoken := m.spoken
		m.spokenMu.Unlock()
		if spoken {
			t.Fatal("spoken must not be set when Submit refuses the task")
		}
		select {
		case <-deadline:
			cancel()
			<-done
			return
		case <-time.After(10 * time.Millisecond):
		}
	}
}

// TestRunAwaitLoopArmsSpokenWhenSubmitAccepts is the accepted-task
// counterpart: when Submit does start the task, spoken must be set.
func TestRunAwaitLoopArmsSpokenWhenSubmitAccepts(t *testing.T) {
	client := &fakeVoiceClient{
		utterances: []utteranceResult{{text: "hello"}},
	}
	side := &fakeSidecar{client: client}
	m := NewManager(side, func(string) bool { return true }, func(string) bool { return true }, t.TempDir(), func(protocol.Event) {})

	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() {
		m.runAwaitLoop(ctx)
		close(done)
	}()
	defer func() {
		cancel()
		<-done
	}()

	deadline := time.After(2 * time.Second)
	for {
		m.spokenMu.Lock()
		spoken := m.spoken
		m.spokenMu.Unlock()
		if spoken {
			return
		}
		select {
		case <-deadline:
			t.Fatal("spoken was never set after Submit accepted the task")
		case <-time.After(10 * time.Millisecond):
		}
	}
}

// TestRunAwaitLoopBacksOffOnError proves bug #3's backoff: a persistent
// AwaitUtterance error must not spin the loop — the second call must not
// happen till at least awaitErrBackoff has passed.
func TestRunAwaitLoopBacksOffOnError(t *testing.T) {
	if testing.Short() {
		t.Skip("waits out awaitErrBackoff")
	}
	client := &fakeVoiceClient{
		utterances: []utteranceResult{{err: context.DeadlineExceeded}},
	}
	side := &fakeSidecar{client: client}

	var mu sync.Mutex
	var listeningTrueTimes []time.Time
	m := NewManager(side, func(string) bool { return true }, func(string) bool { return true }, t.TempDir(), func(e protocol.Event) {
		if e.Event == protocol.EventListening && e.Value == true {
			mu.Lock()
			listeningTrueTimes = append(listeningTrueTimes, time.Now())
			mu.Unlock()
		}
	})

	ctx, cancel := context.WithTimeout(context.Background(), awaitErrBackoff+500*time.Millisecond)
	defer cancel()
	m.runAwaitLoop(ctx)

	mu.Lock()
	defer mu.Unlock()
	if len(listeningTrueTimes) < 2 {
		t.Fatalf("loop did not retry after the error; got %d attempts", len(listeningTrueTimes))
	}
	gap := listeningTrueTimes[1].Sub(listeningTrueTimes[0])
	if gap < awaitErrBackoff {
		t.Errorf("retried after only %v, want at least the %v backoff", gap, awaitErrBackoff)
	}
}

// TestRunAwaitLoopPicksUpReconnectedSidecarClient proves bug #3's other half:
// Manager must call side.Voice() fresh each attempt, so swapping the sidecar's
// client (as happens after a real reconnect) is picked up without restarting
// the Manager.
func TestRunAwaitLoopPicksUpReconnectedSidecarClient(t *testing.T) {
	staleClient := &fakeVoiceClient{
		utterances: []utteranceResult{{err: context.Canceled}, {err: context.Canceled}},
	}
	freshClient := &fakeVoiceClient{
		utterances: []utteranceResult{{text: "after reconnect"}},
	}
	side := &fakeSidecar{client: staleClient}

	var submitted []string
	var mu sync.Mutex
	m := NewManager(side, func(text string) bool {
		mu.Lock()
		submitted = append(submitted, text)
		mu.Unlock()
		return true
	}, func(string) bool { return true }, t.TempDir(), func(protocol.Event) {})

	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() {
		m.runAwaitLoop(ctx)
		close(done)
	}()

	// Swap in the "reconnected" client shortly after starting.
	time.Sleep(50 * time.Millisecond)
	side.setClient(freshClient)

	deadline := time.After(awaitErrBackoff*3 + 2*time.Second)
	for {
		mu.Lock()
		got := len(submitted) > 0
		mu.Unlock()
		if got {
			break
		}
		select {
		case <-deadline:
			cancel()
			<-done
			t.Fatal("loop never picked up the reconnected client's utterance")
		case <-time.After(20 * time.Millisecond):
		}
	}
	cancel()
	<-done

	mu.Lock()
	defer mu.Unlock()
	if len(submitted) != 1 || submitted[0] != "after reconnect" {
		t.Errorf("got %v, want exactly [\"after reconnect\"]", submitted)
	}
}

func TestWrapEmitSpeaksOnlyWhenTheLastTaskArrivedByVoice(t *testing.T) {
	var forwarded []protocol.Event
	client := &fakeVoiceClient{}
	side := &fakeSidecar{client: client}
	m := NewManager(side, func(string) bool { return true }, func(string) bool { return true }, t.TempDir(), func(protocol.Event) {})
	wrapped := m.WrapEmit(func(e protocol.Event) { forwarded = append(forwarded, e) })

	// A response with no preceding voice-sourced Submit must not speak.
	wrapped(protocol.Response("typed reply"))
	if client.speakCallCount() != 0 {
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
	if client.speakCallCount() != 1 || client.speakCalls[0] != "spoken reply" {
		t.Errorf("expected Speak to be called once with the reply text, got %v", client.speakCalls)
	}
	if len(forwarded) != 2 || forwarded[1].Audio == "" {
		t.Errorf("got %+v, want the second response to carry audio", forwarded)
	}

	// The flag must clear after use: a third, typed response must not speak.
	wrapped(protocol.Response("typed again"))
	if client.speakCallCount() != 1 {
		t.Error("spoken flag must clear after being consumed once")
	}
}

// TestWrapEmitForwardsOnSpeakTimeout proves bug #4 is fixed: a Speak call
// that hangs past its deadline must not block the response from reaching the
// frontend — it must be forwarded without audio, same as the existing error
// path.
func TestWrapEmitForwardsOnSpeakTimeout(t *testing.T) {
	client := &fakeVoiceClient{speakDelay: 10 * time.Second}
	side := &fakeSidecar{client: client}
	m := NewManager(side, func(string) bool { return true }, func(string) bool { return true }, t.TempDir(), func(protocol.Event) {})
	var forwarded []protocol.Event
	wrapped := m.WrapEmit(func(e protocol.Event) { forwarded = append(forwarded, e) })

	m.spokenMu.Lock()
	m.spoken = true
	m.spokenMu.Unlock()

	start := time.Now()
	wrapped(protocol.Response("slow reply"))
	elapsed := time.Since(start)

	if elapsed >= 10*time.Second {
		t.Fatalf("WrapEmit waited for the full Speak delay (%v); it must time out well before that", elapsed)
	}
	if len(forwarded) != 1 || forwarded[0].Audio != "" {
		t.Errorf("got %+v, want the response forwarded without audio after the Speak timeout", forwarded)
	}
}
