package protocol

import (
	"encoding/json"
	"strings"
	"testing"
)

// These field names are a contract with frontend/lib/backend.dart, which
// matches on them by string. Renaming one breaks a running app with no compile
// error anywhere, which is the entire reason this file exists.

func decode(t *testing.T, e Event) map[string]any {
	t.Helper()
	line := e.Line()
	if !strings.HasSuffix(line, "\n") {
		t.Fatalf("event line has no trailing newline: %q", line)
	}
	if strings.Count(line, "\n") != 1 {
		t.Fatalf("event spans more than one line: %q", line)
	}
	var got map[string]any
	if err := json.Unmarshal([]byte(line), &got); err != nil {
		t.Fatalf("event is not valid JSON: %v (%q)", err, line)
	}
	return got
}

func TestEveryEventCarriesItsName(t *testing.T) {
	cases := map[string]Event{
		EventReady:          Ready(map[string]string{"vision": "m"}, true),
		EventBusy:           Busy(true),
		EventProgress:       Progress(50),
		EventStatusUpdate:   Status("Thinking …"),
		EventResponse:       Response("hello"),
		EventConfirmRequest: ConfirmRequest("Send this?"),
		EventHideWindow:     HideWindow(),
		EventFinished:       Finished(),
		EventError:          Errorf("boom"),
		EventPong:           Pong(),
	}
	for want, event := range cases {
		if got := decode(t, event)["event"]; got != want {
			t.Errorf("event name = %v, want %q", got, want)
		}
	}
}

func TestReadyCarriesTheModelsAndTheTokenFlag(t *testing.T) {
	// models_ready false makes the frontend explain that deterministic automation
	// still works but conversation does not — a very different message from a
	// backend that failed to start.
	got := decode(t, Ready(map[string]string{
		"vision": "v", "reasoning": "r", "chat": "c",
	}, false))

	if got["models_ready"] != false {
		t.Errorf("models_ready = %v, want false", got["models_ready"])
	}
	models, ok := got["models"].(map[string]any)
	if !ok || models["vision"] != "v" || models["chat"] != "c" {
		t.Errorf("models = %v", got["models"])
	}
}

func TestModelsReadySurvivesBeingFalse(t *testing.T) {
	// A plain bool with omitempty would vanish when false, and the frontend
	// cannot tell an absent flag from a true one.
	line := Ready(nil, false).Line()
	if !strings.Contains(line, `"models_ready":false`) {
		t.Errorf("line = %q, want models_ready present and false", line)
	}
}

func TestBusyAndProgressShareTheValueField(t *testing.T) {
	// The frontend reads "value" for both, which is why one struct carries them.
	if got := decode(t, Busy(false))["value"]; got != false {
		t.Errorf("busy value = %v, want false", got)
	}
	if got := decode(t, Progress(42))["value"]; got != float64(42) {
		t.Errorf("progress value = %v, want 42", got)
	}
}

func TestPayloadlessEventsCarryNothingElse(t *testing.T) {
	// omitempty keeps the line small, and an empty "text" on a finished event
	// would be a field the frontend has to learn to ignore.
	for _, event := range []Event{Finished(), HideWindow(), Pong()} {
		got := decode(t, event)
		if len(got) != 1 {
			t.Errorf("%v carried extra fields: %v", event.Event, got)
		}
	}
}

func TestErrorfFormats(t *testing.T) {
	got := decode(t, Errorf("could not open %s — %s", "Safari", "no such app"))
	if got["text"] != "could not open Safari — no such app" {
		t.Errorf("text = %v", got["text"])
	}
}

func TestTextIsEscapedNotTruncated(t *testing.T) {
	// A response containing a newline or a quote must still be one parseable
	// line, or the frontend drops the whole message.
	awkward := "line one\nline \"two\"\ttabbed \\ backslash"
	got := decode(t, Response(awkward))
	if got["text"] != awkward {
		t.Errorf("text round-tripped as %q, want %q", got["text"], awkward)
	}
}

func TestCommandsDecodeFromWhatTheFrontendSends(t *testing.T) {
	cases := []struct {
		line string
		want Command
	}{
		{`{"cmd":"submit","task":"empty the trash"}`, Command{Cmd: CmdSubmit, Task: "empty the trash"}},
		{`{"cmd":"confirm","approved":true}`, Command{Cmd: CmdConfirm, Approved: true}},
		{`{"cmd":"confirm","approved":false}`, Command{Cmd: CmdConfirm}},
		{`{"cmd":"cancel"}`, Command{Cmd: CmdCancel}},
		{`{"cmd":"ping"}`, Command{Cmd: CmdPing}},
	}
	for _, c := range cases {
		var got Command
		if err := json.Unmarshal([]byte(c.line), &got); err != nil {
			t.Fatalf("%s: %v", c.line, err)
		}
		if got != c.want {
			t.Errorf("%s decoded to %+v, want %+v", c.line, got, c.want)
		}
	}
}

func TestAnUnknownFieldDoesNotBreakACommand(t *testing.T) {
	// A newer frontend against an older backend must not take the process down.
	var got Command
	if err := json.Unmarshal([]byte(`{"cmd":"submit","task":"x","future":1}`), &got); err != nil {
		t.Fatalf("an unknown field was rejected: %v", err)
	}
	if got.Task != "x" {
		t.Errorf("task = %q", got.Task)
	}
}
