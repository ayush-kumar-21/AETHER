package syscmd

import (
	"context"
	"os/exec"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/azuredrive/aether/backend/config"
)

// ---------------------------------------------------------------------------
// Static rules the whole table must follow
//
// These are the load-bearing tests, mirroring package shortcuts'
// TestEverySeededKeyCanActuallyBePressed: a rule stated only in a doc comment
// is a rule the next addition can break silently. Catching it here is the only
// place it is cheap to catch.
// ---------------------------------------------------------------------------

func TestNoCommandCanBlockOnAnInteractivePrompt(t *testing.T) {
	// dispatch/shell.go sets cmd.Stdin = nil, so anything waiting on a password
	// or a [y/n] does not fail fast — it sits until ShellTimeout and reports a
	// timeout that reads like the command itself was broken.
	for _, c := range Seed() {
		if strings.Contains(c.Cmd, "sudo") {
			t.Errorf("%s/%q requires sudo, which will hang: %s", c.Platform, c.Cmd, c.Does)
		}
	}
}

func TestNoUnscopedDestructiveDelete(t *testing.T) {
	// A destructive action is fine — emptying the Trash is destructive and it
	// is here — but it must be a specific, well-known operation, not a
	// wildcard the model fills in. A bad substitution into "rm -rf <path>"
	// is data loss, not a failed step.
	for _, c := range Seed() {
		if strings.Contains(c.Cmd, "rm -rf") || strings.Contains(c.Cmd, "Remove-Item") {
			t.Errorf("%s/%q is an unscoped delete: %s", c.Platform, c.Cmd, c.Does)
		}
	}
}

func TestTheSeedCoversEveryPlatformAndNamesThemAsConfigDoes(t *testing.T) {
	// The platform string is the join key between config.Platform and this
	// table, exactly as in package shortcuts — spelled differently here and
	// there and every lookup on that OS returns nothing, silently.
	for _, platform := range []string{"Darwin", "Windows", "Linux"} {
		if got := ForPlatform(platform); len(got) == 0 {
			t.Errorf("no commands seeded for %q", platform)
		}
	}
	for _, c := range Seed() {
		switch c.Platform {
		case "Darwin", "Windows", "Linux":
		default:
			t.Errorf("%q is not a config.Platform spelling (%s)", c.Platform, c.Cmd)
		}
		if c.Does == "" || c.Category == "" {
			t.Errorf("%s/%s is missing its description or category", c.Platform, c.Cmd)
		}
		if c.Cmd == "" {
			t.Errorf("%s/%q has an empty command", c.Platform, c.Does)
		}
	}
}

func TestNoDuplicateCommandsWithinAPlatform(t *testing.T) {
	// Two rows for one command put both in the prompt for no reason — the
	// shortcuts equivalent of two rows for one chord.
	for _, platform := range []string{"Darwin", "Windows", "Linux"} {
		seen := map[string]string{}
		for _, c := range ForPlatform(platform) {
			if prior, dup := seen[c.Cmd]; dup {
				t.Errorf("%s %q is seeded twice: %q and %q", platform, c.Cmd, prior, c.Does)
			}
			seen[c.Cmd] = c.Does
		}
	}
}

// ---------------------------------------------------------------------------
// Relevance
// ---------------------------------------------------------------------------

func TestAGoalFindsTheCommandThatDoesIt(t *testing.T) {
	mac := ForPlatform("Darwin")
	for goal, wantCmd := range map[string]string{
		"check the battery":           "pmset -g batt",
		"how much disk space is free": "df -h",
		"open privacy settings":       "open x-apple.systempreferences:com.apple.preference.security",
		"empty the trash":             `osascript -e 'tell application "Finder" to empty trash'`,
		"turn on dark mode":           `osascript -e 'tell application "System Events" to tell appearance preferences to set dark mode to true'`,
		"what is my ip address":       "ipconfig getifaddr en0",
	} {
		got := Relevant(mac, goal, 5)
		if len(got) == 0 {
			t.Errorf("%q matched no command", goal)
			continue
		}
		found := false
		for _, c := range got {
			if c.Cmd == wantCmd {
				found = true
				break
			}
		}
		if !found {
			t.Errorf("%q returned %v, want %q among them", goal, cmdsOf(got), wantCmd)
		}
	}
}

func TestAGoalWithNoCommandGetsNoBlock(t *testing.T) {
	// Unlike package shortcuts' equivalent test, "text priya that I am running
	// late" is not a safe negative example here: this table genuinely has a
	// command about clipboard text ("put text onto the clipboard"), so "text"
	// is a real content-word hit rather than a false one. Picked goals below
	// share no word with anything in the seed.
	mac := ForPlatform("Darwin")
	for _, goal := range []string{"what is the capital of france", "tell me a joke"} {
		if got := Relevant(mac, goal, 5); len(got) > 0 {
			t.Errorf("%q pulled in %v", goal, cmdsOf(got))
		}
	}
	if Reference(nil) != "" {
		t.Error("an empty list produced a heading with nothing under it")
	}
}

func TestRelevanceIsCappedAndStable(t *testing.T) {
	mac := ForPlatform("Darwin")
	first := Relevant(mac, "check disk space and battery and memory", 2)
	if len(first) > 2 {
		t.Fatalf("returned %d commands, want at most 2", len(first))
	}
	second := Relevant(mac, "check disk space and battery and memory", 2)
	if strings.Join(cmdsOf(first), ",") != strings.Join(cmdsOf(second), ",") {
		t.Errorf("unstable ordering: %v then %v", cmdsOf(first), cmdsOf(second))
	}
}

func TestReferenceNamesTheCommandAndWhatItDoes(t *testing.T) {
	block := Reference([]Command{{"Darwin", "df -h", "show disk space", "disk"}})
	if !strings.Contains(block, "df -h") || !strings.Contains(block, "show disk space") {
		t.Errorf("block = %q", block)
	}
	if !strings.Contains(block, "must approve") {
		t.Error("the reference block dropped the reminder that this still needs confirmation")
	}
}

func cmdsOf(matches []Command) []string {
	out := make([]string, len(matches))
	for i, c := range matches {
		out[i] = c.Cmd
	}
	return out
}

// ---------------------------------------------------------------------------
// Live verification
//
// Correctness of syntax and safety to execute unattended in CI are different
// questions — the shipped table includes things like emptying the Trash that
// are correct but must never run inside a test. This list is deliberately
// small and deliberately picked to hold on a bare CI runner: read-only,
// no GUI session, no clipboard, no network dependency beyond loopback.
// ---------------------------------------------------------------------------

func TestSafeCommandsActuallyRun(t *testing.T) {
	var checks []string
	switch runtime.GOOS {
	case "darwin":
		checks = []string{
			"sw_vers",
			"df -h",
			"diskutil list",
			"sysctl -n hw.memsize",
			"top -l 1 -n 5 -o cpu",
		}
	case "windows":
		checks = []string{
			`powershell -Command "Get-Volume"`,
			`powershell -Command "Get-NetIPAddress -AddressFamily IPv4 | Select-Object IPAddress"`,
			`powershell -Command "Get-Process | Sort-Object CPU -Descending | Select-Object -First 5"`,
			"ping 127.0.0.1",
		}
	case "linux":
		checks = []string{
			"uname -a",
			"df -h",
			"free -h",
			"lsblk",
		}
	default:
		t.Skipf("no live-verification list for GOOS %q", runtime.GOOS)
	}

	for _, cmdline := range checks {
		cmdline := cmdline
		t.Run(cmdline, func(t *testing.T) {
			ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
			defer cancel()

			var cmd *exec.Cmd
			if runtime.GOOS == "windows" {
				cmd = exec.CommandContext(ctx, "cmd", "/C", cmdline)
			} else {
				cmd = exec.CommandContext(ctx, "/bin/sh", "-c", cmdline)
			}
			out, err := cmd.CombinedOutput()

			if ctx.Err() == context.DeadlineExceeded {
				t.Fatalf("hung past 10s — output so far: %s", out)
			}
			if _, isExitErr := err.(*exec.ExitError); err != nil && !isExitErr {
				// Not an ordinary nonzero exit from the command itself — the
				// shell (or cmd.exe) could not even be started.
				t.Fatalf("could not run the shell: %v", err)
			}
			// Not asserting a zero exit: hardware this genuinely lacks (no
			// battery on a desktop, no en0 on a headless runner) can make a
			// correct command exit nonzero. What must never happen is the shell
			// itself rejecting the command outright.
			lower := strings.ToLower(string(out))
			if strings.Contains(lower, "command not found") ||
				strings.Contains(lower, "is not recognized as an internal or external command") ||
				strings.Contains(lower, "syntax error") {
				t.Errorf("shell rejected the command: %s", out)
			}
		})
	}
}

// A sanity check that this suite is exercising the platform it claims to.
func TestLiveVerificationRunsOnThePlatformItClaims(t *testing.T) {
	want := map[string]string{"darwin": "Darwin", "windows": "Windows", "linux": "Linux"}[runtime.GOOS]
	if want == "" {
		t.Skip("unmapped GOOS")
	}
	if config.Platform != want {
		t.Fatalf("config.Platform = %q while runtime.GOOS = %q — the join key has drifted",
			config.Platform, runtime.GOOS)
	}
}
