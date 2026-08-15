package worker

import (
	"strings"
	"testing"

	"github.com/azuredrive/aether/backend/protocol"
	"github.com/azuredrive/aether/backend/skills"
)

// ---------------------------------------------------------------------------
// segmentTask — the dangerous direction is over-splitting, so most of these
// pin cases that must stay glued together.
// ---------------------------------------------------------------------------

func TestATaskWithNoConnectiveStaysOneSegment(t *testing.T) {
	for _, task := range []string{
		"what is the capital of Australia",
		"open safari",
		"text mom saying hello",
	} {
		if got := segmentTask(task); len(got) != 1 {
			t.Errorf("%q split into %q, want one segment", task, got)
		}
	}
}

func TestAConnectiveInsideAMessageBodyDoesNotSplit(t *testing.T) {
	// A message body is free text and may legitimately contain "and"/"then".
	// Splitting it would truncate what is delivered to a real person under
	// the user's name — the dangerous direction to be wrong in.
	for _, task := range []string{
		"text mom saying I'll be there after lunch and dinner",
		// "play" is in planner.commandVerbs but not routing.strongVerbs — an
		// accepted, pre-existing drift (see the commandVerbs doc comment).
		// looksLikeNewSegment inherits it via IsAutomationTask, so a bare
		// "play …" tail under-splits rather than over-splits. Wiring the
		// model-assisted classifier into the splitter to close this gap
		// would put a model call on the critical path of every task's
		// routing decision, which is the trade this test declines.
		"text mom saying running late then play some jazz",
	} {
		if got := segmentTask(task); len(got) != 1 {
			t.Errorf("%q split into %q, want the message body left whole", task, got)
		}
	}
}

func TestAQuestionTailDoesNotSplit(t *testing.T) {
	// Pins the one existing worker test whose input contains a top-level
	// connective (TestAFactWithAQuestionAttachedStillReachesTheModel) —
	// confirming segmentation leaves it alone.
	got := segmentTask("my name is Ayush, what's the weather?")
	if len(got) != 1 {
		t.Errorf("split into %q, want one segment", got)
	}
}

func TestAnAutomationTailSplitsOff(t *testing.T) {
	got := segmentTask("open spotify and text mom saying I'm on my way")
	want := []string{"open spotify", "text mom saying I'm on my way"}
	if strings.Join(got, "|") != strings.Join(want, "|") {
		t.Errorf("split into %q, want %q", got, want)
	}
}

func TestAMessageTailSplitsOff(t *testing.T) {
	got := segmentTask("text mom saying I'm running late then open spotify")
	want := []string{"text mom saying I'm running late", "open spotify"}
	if strings.Join(got, "|") != strings.Join(want, "|") {
		t.Errorf("split into %q, want %q", got, want)
	}
}

func TestMultipleSegmentsAllSplit(t *testing.T) {
	got := segmentTask("open safari then open notes then text mom saying done")
	want := []string{"open safari", "open notes", "text mom saying done"}
	if strings.Join(got, "|") != strings.Join(want, "|") {
		t.Errorf("split into %q, want %q", got, want)
	}
}

func TestASegmentNeverStartsWithABareConnective(t *testing.T) {
	// A comma may be followed by its own connective ("open safari, then text
	// mom …"). Consuming only the comma leaves a fragment starting with
	// "then" — direct analog of planner_test.go's
	// TestASplitFragmentNeverStartsWithABareConnective.
	got := segmentTask("open safari, then text mom saying hi")
	want := []string{"open safari", "text mom saying hi"}
	if strings.Join(got, "|") != strings.Join(want, "|") {
		t.Errorf("split into %q, want %q", got, want)
	}
}

// ---------------------------------------------------------------------------
// Segmented routing, end to end. No token is configured (newTestWorker), so
// every model path is unavailable and only the deterministic gates decide.
// ---------------------------------------------------------------------------

func TestACompoundMessageTaskSendsBothAndEmitsOneResponse(t *testing.T) {
	messenger := &fakeMessenger{candidates: []skills.Recipient{
		{DisplayName: "Priya Sharma", Handle: "+15550101", Kind: "phone",
			Score: 1, FromContacts: true},
	}}
	w, rec := newTestWorker(t, Options{Messages: messenger})

	w.Submit("text Priya saying hello and text Dan saying hi")

	waitFor(t, func() bool { return len(rec.filter(protocol.EventConfirmRequest)) >= 1 })
	w.Confirm(true)
	waitFor(t, func() bool { return len(rec.filter(protocol.EventConfirmRequest)) >= 2 })
	w.Confirm(true)
	rec.waitForFinished(t)

	if got := messenger.delivered(); len(got) != 2 {
		t.Fatalf("delivered = %v, want 2 sends", got)
	}

	// The core assertion: two segments, but exactly one Response — firing one
	// per segment would only flicker on the frontend, each overwriting the
	// last before it could be read (aether-protocol.md: "events are
	// one-at-a-time, never accumulated").
	responses := rec.filter(protocol.EventResponse)
	if len(responses) != 1 {
		t.Fatalf("emitted %d response events, want exactly 1 aggregated: %v", len(responses), responses)
	}
	if !strings.Contains(responses[0].Text, "hello") || !strings.Contains(responses[0].Text, "hi") {
		t.Errorf("aggregated response = %q, want both outcomes mentioned", responses[0].Text)
	}
	if rec.has(protocol.EventError) {
		t.Errorf("unexpected error event: %v", rec.filter(protocol.EventError))
	}
}

func TestAnAutomationSegmentAndAMessageSegmentBothRun(t *testing.T) {
	messenger := &fakeMessenger{candidates: []skills.Recipient{
		{DisplayName: "Priya Sharma", Handle: "+15550101", Kind: "phone",
			Score: 1, FromContacts: true},
	}}
	w, rec := newTestWorker(t, Options{Messages: messenger})

	// "empty the trash" matches no sub-command grammar in the planner, has no
	// model to fall back to (no token), and lands on a desktop with no
	// elements — so it resolves quickly via the vision loop's own
	// nothing-to-act-on branch rather than hanging on the stall budget.
	w.Submit("empty the trash and text Priya saying done")

	waitFor(t, func() bool { return rec.has(protocol.EventConfirmRequest) })
	w.Confirm(true)
	rec.waitForFinished(t)

	if got := messenger.delivered(); len(got) != 1 || !strings.Contains(got[0], "done") {
		t.Fatalf("delivered = %v", got)
	}

	responses := rec.filter(protocol.EventResponse)
	if len(responses) != 1 {
		t.Fatalf("emitted %d response events, want exactly 1 aggregated: %v", len(responses), responses)
	}
	if !strings.Contains(responses[0].Text, "empty the trash") {
		t.Errorf("aggregated response = %q, want the automation segment's outcome mentioned", responses[0].Text)
	}
	if !strings.Contains(responses[0].Text, "Priya") {
		t.Errorf("aggregated response = %q, want the message segment's outcome mentioned", responses[0].Text)
	}
	if rec.has(protocol.EventError) {
		t.Errorf("unexpected error event: %v", rec.filter(protocol.EventError))
	}
}

func TestAKillBetweenSegmentsStillReportsWhatFinished(t *testing.T) {
	messenger := &fakeMessenger{candidates: []skills.Recipient{
		{DisplayName: "Priya Sharma", Handle: "+15550101", Kind: "phone",
			Score: 1, FromContacts: true},
	}}
	w, rec := newTestWorker(t, Options{Messages: messenger})

	w.Submit("text Priya saying hello and text Priya saying hi")

	waitFor(t, func() bool { return rec.has(protocol.EventConfirmRequest) })
	w.Confirm(true)
	// Kill as soon as the first send lands, instead of answering (or
	// waiting for) the second segment's confirmation.
	waitFor(t, func() bool { return len(messenger.delivered()) >= 1 })
	w.Cancel()
	rec.waitForFinished(t)

	if got := messenger.delivered(); len(got) != 1 {
		t.Fatalf("delivered = %v, want exactly 1 send — the second must not go through", got)
	}

	// Silently dropping the first segment's outcome because the second was
	// killed would hide real progress from the user — routeSegments emits
	// whatever it already captured rather than nothing.
	terminal := append(rec.filter(protocol.EventResponse), rec.filter(protocol.EventError)...)
	if len(terminal) != 1 {
		t.Fatalf("emitted %d terminal events, want exactly 1 reporting what finished before the kill: %v",
			len(terminal), terminal)
	}
	if !strings.Contains(terminal[0].Text, "hello") {
		t.Errorf("terminal event = %q, want the completed first send mentioned", terminal[0].Text)
	}
}

func TestADeclinedConfirmationDoesNotStopTheNextSegment(t *testing.T) {
	// Declining is the user's choice, not a system failure — unlike a kill,
	// it must not prevent an unrelated later segment from running.
	messenger := &fakeMessenger{candidates: []skills.Recipient{
		{DisplayName: "Priya Sharma", Handle: "+15550101", Kind: "phone",
			Score: 1, FromContacts: true},
	}}
	w, rec := newTestWorker(t, Options{Messages: messenger})

	w.Submit("text Priya saying hello and text Priya saying hi")

	waitFor(t, func() bool { return len(rec.filter(protocol.EventConfirmRequest)) >= 1 })
	w.Confirm(false)
	waitFor(t, func() bool { return len(rec.filter(protocol.EventConfirmRequest)) >= 2 })
	w.Confirm(true)
	rec.waitForFinished(t)

	got := messenger.delivered()
	if len(got) != 1 || !strings.Contains(got[0], "hi") {
		t.Fatalf("delivered = %v, want only the second (approved) send", got)
	}
}
