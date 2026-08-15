package dispatch

import (
	"fmt"
	"log"
	"os/exec"
	"strings"
	"time"

	"github.com/azuredrive/aether/backend/config"
)

// Shell execution.
//
// This is the one action that does not go through the desktop, and the only one
// that can destroy data outright. Two things make it safe enough to exist, and
// both have to hold:
//
//  1. The command is shown to the user verbatim and does not run until they
//     approve it. That approval is carried on the action as "confirmed", and
//     the guard lives in *this* function rather than at the call site so no
//     future caller can route around it by forgetting to ask.
//  2. It is bounded — by a timeout, and by the kill switch.
//
// Running a model-authored string through a shell is exactly as dangerous as it
// looks. What makes it acceptable is (1): nothing reaches a shell that the user
// has not read first. Do not add a caller that sets "confirmed" without a real
// confirmation behind it.

func (d *Dispatcher) shell(a Action) string {
	if !a.Bool("confirmed") {
		// Loud, because reaching here means a caller tried to run a command
		// without asking — a bug worth finding, not a condition to handle.
		log.Printf("[aether] refused an unconfirmed shell command: %q",
			a.Str("command", "text"))
		return "Refused: shell commands require explicit user confirmation."
	}

	command := a.Str("command", "text")
	if command == "" {
		return "Failed to run command: no command was given."
	}

	log.Printf("[aether] running confirmed shell command: %s", command)

	cmd := shellCommand(command)
	// Its own process group, so everything the command spawned dies with it.
	// Without this, killing a timed-out `npm install` leaves its children
	// running and holding the pipes open.
	setProcessGroup(cmd)
	// A prompt would hang forever with the command bar hidden, and the kill
	// switch is polled rather than able to interrupt a blocking read.
	cmd.Stdin = nil

	var outBuf, errBuf strings.Builder
	cmd.Stdout = &outBuf
	cmd.Stderr = &errBuf

	if err := cmd.Start(); err != nil {
		return fmt.Sprintf("Command failed to start: %v", err)
	}

	done := make(chan error, 1)
	go func() { done <- cmd.Wait() }()

	deadline := time.After(config.ShellTimeout)
	poll := time.NewTicker(200 * time.Millisecond)
	defer poll.Stop()

	for {
		select {
		case err := <-done:
			code := 0
			if err != nil {
				if exitErr, ok := err.(*exec.ExitError); ok {
					code = exitErr.ExitCode()
				} else {
					return fmt.Sprintf("Command failed: %v", err)
				}
			}
			return summarise(command, code, outBuf.String(), errBuf.String())

		case <-poll.C:
			if d.kill.Fired() {
				terminate(cmd, done)
				return "Command aborted: kill switch active."
			}

		case <-deadline:
			terminate(cmd, done)
			return fmt.Sprintf("Command stopped after %gs without finishing: %s",
				config.ShellTimeout.Seconds(), command)
		}
	}
}

// terminate kills the command and everything it spawned, then reaps it.
func terminate(cmd *exec.Cmd, done <-chan error) {
	if cmd.Process == nil {
		return
	}
	killProcessGroup(cmd)
	select {
	case <-done:
	case <-time.After(2 * time.Second):
		log.Print("[aether] killed shell command did not reap within 2s")
	}
}

// summarise phrases the result so a model's next step can react to it.
//
// Both streams are reported. A command that fails usually explains why on
// stderr, and swallowing that leaves the loop retrying the same thing with no
// idea what went wrong.
func summarise(command string, code int, stdout, stderr string) string {
	parts := []string{
		"Ran: " + command,
		fmt.Sprintf("Exit code: %d", code),
	}
	for _, stream := range []struct{ label, text string }{
		{"stdout", stdout}, {"stderr", stderr},
	} {
		text := strings.TrimSpace(stream.text)
		if text == "" {
			continue
		}
		// Runes, not bytes: truncating mid-character would put invalid UTF-8
		// into a status line and, from there, into the next prompt.
		if runes := []rune(text); len(runes) > config.ShellOutputChars {
			text = string(runes[:config.ShellOutputChars]) + " … (truncated)"
		}
		parts = append(parts, stream.label+": "+text)
	}
	return strings.Join(parts, "\n")
}
