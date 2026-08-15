// Package syscmd is the system-command reference the model is given for the
// "shell" action.
//
// The vision prompt already tells the model to prefer "shell" for system
// maintenance — caches, trash, disk space, package managers — over clicking
// through settings panes. What it did not have was the actual syntax: the
// right x-apple.systempreferences pane ID, the right ms-settings: URI, the
// right PowerShell cmdlet. A model asked for that from memory is confidently
// wrong in exactly the way package shortcuts exists to prevent for key
// chords, and wrong here is worse — the dispatcher runs whatever string it is
// given.
//
// So this is the same fix as package shortcuts, for a different action: a
// vendored table of commands verified against vendor documentation, matched to
// the goal by the same relevance scoring, and rendered into the prompt only
// when something in it applies.
//
// # Why this stays out of the deterministic and model planners
//
// "shell" requires a confirmation the user has actually seen and approved —
// see dispatch/shell.go — and today only the interaction loop's runShell
// carries that confirmation flow. executeSteps, which runs both the
// deterministic planner's and the model planner's steps, calls dispatch.Do
// directly with no pause for approval; a "shell" step arriving there would be
// refused outright. So this table is threaded only into the vision loop's
// prompt (see worker.commandsFor), where a suggestion the model acts on always
// reaches the user first.
package syscmd

import (
	"strings"

	"github.com/azuredrive/aether/backend/relevance"
)

// Command is one system command and what running it does.
type Command struct {
	// Platform is "Darwin", "Windows" or "Linux", matching config.Platform.
	Platform string
	// Cmd is the exact command line, in the syntax the platform's shell
	// actually executes it in — /bin/sh on Darwin and Linux, cmd.exe on
	// Windows, see dispatch/shell_unix.go and shell_windows.go. A placeholder
	// the model must fill in is written <like-this>.
	Cmd string
	// Does is the phrase the model reads, and the text a goal is matched
	// against. Written as an action ("check battery percentage") rather than a
	// name, because the goal is phrased that way too.
	Does string
	// Category groups the command — "power", "network", "disk".
	Category string
}

// Seed returns the shipped table, for callers that want it without going
// through ForPlatform.
func Seed() []Command { return append([]Command(nil), seed...) }

// ForPlatform returns every shipped command for one platform.
func ForPlatform(platform string) []Command {
	var out []Command
	for _, c := range seed {
		if c.Platform == platform {
			out = append(out, c)
		}
	}
	return out
}

// Relevant returns the commands on this platform that bear on goal, best
// first, capped at limit. See package relevance for how "bear on" is scored.
func Relevant(candidates []Command, goal string, limit int) []Command {
	return relevance.Rank(candidates,
		func(c Command) string { return c.Does },
		func(c Command) string { return c.Category },
		goal, limit)
}

// Reference renders commands as the prompt block the model reads.
//
// Returns "" for an empty list rather than an empty heading: a section with
// nothing under it reads as a capability that failed to load.
func Reference(matches []Command) string {
	if len(matches) == 0 {
		return ""
	}
	var b strings.Builder
	b.WriteString("SYSTEM COMMANDS THAT APPLY TO THIS TASK\n")
	b.WriteString("Verified syntax for this OS. Use \"shell\" with one of these " +
		"rather than clicking through settings panes — replace any <placeholder> " +
		"with the real value. The user sees the exact command and must approve " +
		"it before it runs, same as any other shell step.\n")
	for _, c := range matches {
		b.WriteString("• " + c.Cmd + " → " + c.Does + "\n")
	}
	return strings.TrimRight(b.String(), "\n")
}
