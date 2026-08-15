// Package shortcuts is the keyboard-shortcut reference the model is given.
//
// The vision prompt used to say "you already know them" and offer four
// launcher combinations. Model recall of shortcuts is not good enough for that:
// it is confidently wrong across platforms — ctrl+c on macOS, cmd+l on Linux —
// and confidently wrong is the worst failure mode here, because a wrong chord
// is not a no-op. It goes to whatever has focus and does something else.
//
// So the shortcuts are looked up rather than remembered. The table ships with
// the binary (see seed.go), is stored in a SQLite database named
// shortcut_commands, and is queried per task so the prompt carries the handful
// that bear on the goal instead of two hundred that do not.
//
// # Why a shortcut at all
//
// A chord is the most reliable action this agent has. Clicking depends on
// reading the screen correctly and on the control still being where it was one
// frame ago; cmd+s does not. Every shortcut used in place of a click is a step
// that cannot miss.
package shortcuts

import (
	"strings"

	"github.com/azuredrive/aether/backend/relevance"
)

// Shortcut is one key combination and what pressing it does.
type Shortcut struct {
	// Platform is "macOS", "Windows" or "Linux", matching config.Platform.
	Platform string
	// Keys is written exactly as the dispatcher parses it: lowercase names
	// joined by "+", modifiers first.
	Keys string
	// Does is the phrase the model reads, and the text a goal is matched
	// against. Written as an action ("save the current document") rather than a
	// name ("Save"), because the goal is phrased that way too.
	Does string
	// Category groups the combination — "clipboard", "window", "screenshot".
	Category string
}

// Seed returns the shipped table, for callers that want it without a database.
func Seed() []Shortcut { return append([]Shortcut(nil), seed...) }

// ForPlatform returns every shipped shortcut for one platform.
func ForPlatform(platform string) []Shortcut {
	var out []Shortcut
	for _, s := range seed {
		if s.Platform == platform {
			out = append(out, s)
		}
	}
	return out
}

// Relevant returns the shortcuts on this platform that bear on goal, best
// first, capped at limit.
//
// Deliberately narrow. Handing the model every shortcut for the platform would
// cost tokens on every step and, worse, dilute the ones that matter — a list of
// two hundred combinations reads as a menu to browse rather than as the two
// that do the job. An empty result is a real answer: most goals need no
// shortcut at all, and the prompt then says nothing about them.
//
// The scoring itself lives in package relevance, shared with package syscmd —
// both are a goal against a table of (does, category) pairs, and it is the
// same problem twice.
func Relevant(candidates []Shortcut, goal string, limit int) []Shortcut {
	return relevance.Rank(candidates,
		func(s Shortcut) string { return s.Does },
		func(s Shortcut) string { return s.Category },
		goal, limit)
}

// Reference renders shortcuts as the prompt block the model reads.
//
// Returns "" for an empty list rather than an empty heading: a section with
// nothing under it reads as a capability that failed to load.
func Reference(matches []Shortcut) string {
	if len(matches) == 0 {
		return ""
	}
	var b strings.Builder
	b.WriteString("SHORTCUTS THAT APPLY TO THIS TASK\n")
	b.WriteString("Verified for this OS. Prefer one of these over clicking " +
		"through menus — a chord cannot miss, a click can.\n")
	for _, s := range matches {
		b.WriteString("• " + s.Keys + " → " + s.Does + "\n")
	}
	return strings.TrimRight(b.String(), "\n")
}
