package sys

import (
	"errors"
	"fmt"
	"log"
	"os/exec"
	"runtime"
	"strings"
	"time"
)

// Shared osascript plumbing for the native skill layer.
//
// Ported from aether/skills/applescript.py. The skills built on this drive
// first-party macOS apps (Contacts, Messages, Mail) through their scripting
// dictionaries instead of through simulated clicks. That trade matters: a
// coordinate the vision loop guesses can land on the wrong conversation and
// send a private message to a stranger, whereas `send … to buddy …` either
// addresses the right handle or fails loudly.

// deniedMarkers are how osascript reports a refused Automation or Contacts
// prompt. The fix is a System Settings toggle, not a retry, so callers need to
// tell a denial apart from an ordinary scripting error.
var deniedMarkers = []string{
	"-1743",  // errAEEventNotPermitted
	"-10004", // privilege violation
	"not allowed",
	"not authorized",
	"not authorised",
	"user denied",
	"doesn't have permission",
}

// ScriptError is returned when osascript is unavailable, times out, or exits
// non-zero.
//
// Denied distinguishes a missing macOS permission — which the user has to grant
// by hand — from a script that simply failed. Callers phrase a very different
// message for each, and collapsing them would tell somebody to retry a thing
// that will keep failing until they open System Settings.
type ScriptError struct {
	Message string
	Denied  bool
}

func (e *ScriptError) Error() string { return e.Message }

// Denied reports whether err is the operating system refusing on permissions,
// rather than a genuine failure. The distinction is what turns a refusal into
// a message naming the setting to open.
//
// Two sources now: AppleScript's own error text, and a PERMISSION_DENIED
// status from the sidecar. Both mean the same thing to a caller.
func Denied(err error) bool {
	if err == nil {
		return false
	}
	if deniedByStatus(err) {
		return true
	}
	var se *ScriptError
	return errors.As(err, &se) && se.Denied
}

// AsLiteral quotes a Go string as an AppleScript string literal.
//
// Message bodies and contact names arrive verbatim from the user, so a stray
// quote or backslash must not be able to close the literal and turn the
// remainder of the text into executable script. AppleScript literals also
// cannot span lines, so real newlines are spliced back in through the linefeed
// constant.
func AsLiteral(value string) string {
	normalised := strings.ReplaceAll(value, "\r\n", "\n")
	normalised = strings.ReplaceAll(normalised, "\r", "\n")
	escaped := strings.ReplaceAll(normalised, `\`, `\\`)
	escaped = strings.ReplaceAll(escaped, `"`, `\"`)

	lines := strings.Split(escaped, "\n")
	if len(lines) == 1 {
		return `"` + escaped + `"`
	}
	quoted := make([]string, len(lines))
	for i, line := range lines {
		quoted[i] = `"` + line + `"`
	}
	return strings.Join(quoted, " & linefeed & ")
}

// RunAppleScript executes script with osascript and returns its stdout,
// trimmed.
func RunAppleScript(script string, timeout time.Duration) (string, error) {
	if runtime.GOOS != "darwin" {
		return "", &ScriptError{Message: fmt.Sprintf(
			"This skill drives macOS apps via AppleScript; the current platform is %s.",
			runtime.GOOS)}
	}

	out, errOut, err := runOsascript(script, timeout)
	if err == nil {
		return strings.TrimSpace(out), nil
	}

	if errors.Is(err, errTimedOut) {
		return "", &ScriptError{Message: fmt.Sprintf(
			"AppleScript timed out after %.0fs. The target app may be showing a "+
				"dialog that is waiting for you.", timeout.Seconds())}
	}

	stderr := strings.TrimSpace(errOut)
	lowered := strings.ToLower(stderr)
	denied := false
	for _, marker := range deniedMarkers {
		if strings.Contains(lowered, marker) {
			denied = true
			break
		}
	}
	log.Printf("[aether] osascript failed (denied=%v): %s", denied, stderr)
	if stderr == "" {
		stderr = "osascript failed without reporting a reason."
	}
	return "", &ScriptError{Message: stderr, Denied: denied}
}

var errTimedOut = errors.New("osascript timed out")

// runOsascript runs one script and reports stdout, stderr and why it failed.
//
// The timeout is enforced by killing the process rather than by abandoning the
// read: an osascript blocked on a permission dialog holds its pipes open
// forever, and a goroutine left reading them would leak once per attempt.
func runOsascript(script string, timeout time.Duration) (stdout, stderr string, err error) {
	cmd := exec.Command("osascript", "-e", script)
	var outBuf, errBuf strings.Builder
	cmd.Stdout = &outBuf
	cmd.Stderr = &errBuf

	if err := cmd.Start(); err != nil {
		return "", err.Error(), err
	}

	done := make(chan error, 1)
	go func() { done <- cmd.Wait() }()

	select {
	case werr := <-done:
		return outBuf.String(), errBuf.String(), werr
	case <-time.After(timeout):
		_ = cmd.Process.Kill()
		<-done
		return outBuf.String(), errBuf.String(), errTimedOut
	}
}
