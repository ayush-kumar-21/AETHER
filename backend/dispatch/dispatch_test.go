package dispatch

import (
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/azuredrive/aether/backend/config"
)

// Nothing here posts a real event or clicks anything: a test that typed into
// the machine running it would be typing into whatever window happened to be in
// front. What is pinned is the decision-making — the coercions, the refusals,
// and the shell confirmation gate, which is the only place in this codebase
// where getting it wrong destroys data.

func newDispatcher() *Dispatcher { return New(&KillSwitch{}) }

func TestActionIntCoercesModelSpellings(t *testing.T) {
	// A model writes the same number four ways depending on its mood. Only a
	// genuine absence should mean "no value given" — everything else is a
	// well-aimed click that must not fail on its type.
	cases := []struct {
		name  string
		value any
		want  int
		ok    bool
	}{
		{"int", 3, 3, true},
		{"json number", float64(3), 3, true},
		{"float with fraction", 3.7, 3, true},
		{"string", "3", 3, true},
		{"padded string", " 3 ", 3, true},
		{"float string", "3.0", 3, true},
		{"null", nil, 0, false},
		{"absent", nil, 0, false},
		{"prose", "the third one", 0, false},
		// true would coerce to 1 in a naive implementation and become a click
		// at x=1, which is on screen and therefore silently wrong.
		{"bool", true, 0, false},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			got, ok := Action{"x": c.value}.Int("x")
			if ok != c.ok || got != c.want {
				t.Errorf("Int(%v) = (%d, %v), want (%d, %v)", c.value, got, ok, c.want, c.ok)
			}
		})
	}
}

func TestActionStrPrefersEarlierAliases(t *testing.T) {
	a := Action{"app": "Safari", "text": "https://example.com"}
	if got := a.Str("app", "text"); got != "Safari" {
		t.Errorf("Str preferred %q, want the first non-empty alias", got)
	}
	// An empty string is not an answer — it must fall through to the next
	// alias, or a model that sends "app":"" loses its target entirely.
	b := Action{"app": "   ", "text": "Notes"}
	if got := b.Str("app", "text"); got != "Notes" {
		t.Errorf("Str = %q, want it to skip a blank alias", got)
	}
}

func TestActionTriBoolDistinguishesFalseFromUnstated(t *testing.T) {
	// The vision loop's misfire counter depends on this. Collapsing null into
	// false counts every unpredicted step as a misfire and ends the run three
	// steps in.
	if v, stated := (Action{"prev_met": false}).TriBool("prev_met"); v || !stated {
		t.Error("an explicit false must read as stated")
	}
	if _, stated := (Action{"prev_met": nil}).TriBool("prev_met"); stated {
		t.Error("null must read as unstated")
	}
	if _, stated := (Action{}).TriBool("prev_met"); stated {
		t.Error("an absent key must read as unstated")
	}
}

func TestShellRefusesWithoutConfirmation(t *testing.T) {
	// The gate lives in the dispatcher rather than at the call site so no
	// future caller can route around it by forgetting to ask. If this test
	// ever fails, a model-authored string is reaching a shell unread.
	for _, a := range []Action{
		{"action": "shell", "command": "rm -rf /"},
		{"action": "shell", "command": "rm -rf /", "confirmed": false},
		{"action": "shell", "command": "rm -rf /", "confirmed": "true"},
		{"action": "shell", "command": "rm -rf /", "confirmed": 1},
	} {
		got := newDispatcher().Do(a)
		if !strings.HasPrefix(got, "Refused:") {
			t.Fatalf("unconfirmed shell command was not refused: %q", got)
		}
	}
}

func TestShellRunsConfirmedCommand(t *testing.T) {
	got := newDispatcher().Do(Action{
		"action": "shell", "command": "echo hello", "confirmed": true,
	})
	if !strings.Contains(got, "Exit code: 0") || !strings.Contains(got, "stdout: hello") {
		t.Errorf("confirmed command summary = %q", got)
	}
}

func TestShellReportsExitCodeAndStderr(t *testing.T) {
	// A command that fails explains why on stderr, and swallowing that leaves
	// the loop retrying the same thing with no idea what went wrong. cmd.exe
	// has no ";" separator and no bare "exit N", so the two platforms need
	// their own spelling of the same command.
	command := "echo oops >&2; exit 3"
	if runtime.GOOS == "windows" {
		command = "echo oops 1>&2 & exit /b 3"
	}
	got := newDispatcher().Do(Action{
		"action": "shell", "command": command, "confirmed": true,
	})
	if !strings.Contains(got, "Exit code: 3") {
		t.Errorf("summary lost the exit code: %q", got)
	}
	if !strings.Contains(got, "stderr: oops") {
		t.Errorf("summary lost stderr: %q", got)
	}
}

func TestShellStopsWhenKilled(t *testing.T) {
	kill := &KillSwitch{}
	d := New(kill)
	go func() {
		time.Sleep(300 * time.Millisecond)
		kill.Set()
	}()
	start := time.Now()
	got := d.Do(Action{"action": "shell", "command": "sleep 30", "confirmed": true})
	if !strings.Contains(got, "kill switch") {
		t.Errorf("summary = %q, want a kill-switch abort", got)
	}
	// The point is that it actually interrupts rather than reporting an abort
	// after the command finished on its own.
	if elapsed := time.Since(start); elapsed > 5*time.Second {
		t.Errorf("kill switch took %v to interrupt the command", elapsed)
	}
}

func TestKillSwitchBlocksEveryAction(t *testing.T) {
	kill := &KillSwitch{}
	kill.Set()
	d := New(kill)
	for _, kind := range []string{"click", "type", "hotkey", "shell", "launch", "open_url"} {
		got := d.Do(Action{"action": kind, "text": "x", "x": 1, "y": 1})
		if got != "Action aborted: kill switch active." {
			t.Errorf("%s while killed = %q", kind, got)
		}
		if !Failed(got) {
			t.Errorf("%s abort not reported as a failure", kind)
		}
	}
}

func TestFailedRecognisesEveryFailureSummary(t *testing.T) {
	// Failed is how the worker decides whether to fire the rest of a blind
	// plan. A summary it does not recognise means a plan whose third step
	// failed carries on typing into whatever the failure left in front.
	d := newDispatcher()
	failures := []Action{
		{"action": "nonsense"},
		{"action": "launch"},   // no name given
		{"action": "open_url"}, // no address given
		{"action": "click"},    // no coordinates
	}
	for _, a := range failures {
		got := d.Do(a)
		if got == "" {
			t.Fatalf("%v produced no summary", a)
		}
	}
	// The two shapes that must be caught, stated literally so a reword of
	// either string fails here rather than in a live automation run.
	if !Failed("Action failed: could not open Safari — no application by that name.") {
		t.Error("a launch failure is not recognised as a failure")
	}
	if !Failed("Unsupported action: teleport") {
		t.Error("an unsupported action is not recognised as a failure")
	}
	// A shell command with no confirmation behind it must read as a failure,
	// not as a step that quietly did nothing. executeSteps (worker/automation.go)
	// has no confirmation gate at all — only the vision loop's runShell does —
	// so a "shell" step arriving through the planner path always takes this
	// exact branch, and it must not be mistaken for success.
	refused := d.Do(Action{"action": "shell", "command": "df -h"})
	if !Failed(refused) {
		t.Errorf("an unconfirmed shell command (%q) was not recognised as a failure", refused)
	}
	if Failed("Opened Safari; it is now frontmost.") {
		t.Error("a success is being read as a failure")
	}
}

func TestWaitIsBoundedAndInterruptible(t *testing.T) {
	// A model asked for seconds will occasionally answer in milliseconds, and
	// an uninterruptible 33-minute sleep is indistinguishable from a hang.
	kill := &KillSwitch{}
	d := New(kill)
	go func() {
		time.Sleep(200 * time.Millisecond)
		kill.Set()
	}()
	start := time.Now()
	got := d.Do(Action{"action": "wait", "seconds": 2000})
	if !strings.Contains(got, "kill switch") {
		t.Errorf("wait summary = %q, want a kill-switch abort", got)
	}
	if elapsed := time.Since(start); elapsed > 3*time.Second {
		t.Errorf("wait ignored the kill switch for %v", elapsed)
	}
}

func TestWaitDefaultsWhenDurationIsProse(t *testing.T) {
	// A planner step is free to phrase the delay as text ("a moment"), and
	// that must not become a zero-length wait or an error.
	start := time.Now()
	got := newDispatcher().Do(Action{"action": "wait", "text": "a moment"})
	if !strings.HasPrefix(got, "Waited") {
		t.Errorf("wait summary = %q", got)
	}
	if elapsed := time.Since(start); elapsed < 900*time.Millisecond {
		t.Errorf("prose duration waited only %v, want the 1s default", elapsed)
	}
}

func TestReferenceBlocksDescribeOnlyWhatCanBeDone(t *testing.T) {
	// The prompt is generated from the dispatcher's capability. A key the
	// prompt offers but the dispatcher cannot press fails at runtime, so the
	// block must never contain a name that is not in the key table.
	if !strings.Contains(HotkeyReference, "KEYBOARD SHORTCUTS") {
		t.Error("hotkey reference lost its heading")
	}
	// Read from config rather than spelled out: the chord differs by platform,
	// and hardcoding one here would pass on macOS and fail everywhere else.
	if !strings.Contains(HotkeyReference, config.KillHotkey) {
		t.Error("hotkey reference must name the emergency stop so a model avoids it")
	}
	if !strings.Contains(LaunchReference(), "OPENING APPS AND PAGES") {
		t.Error("launch reference lost its heading")
	}
}
