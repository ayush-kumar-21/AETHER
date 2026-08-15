//go:build !darwin

package sys

import (
	"errors"
	"fmt"
	"strings"
)

// The automation is macOS-only today. These exist so the package builds
// elsewhere and fails where it is called rather than where it is compiled.

func HasAccessibility(bool) bool       { return false }
func TypeText(string)                  {}
func Hotkey(string) error              { return errors.New("synthetic input is macOS-only") }
func Click(float64, float64, int, int) {}
func Scroll(int, int)                  {}
func MoveCursor(float64, float64)      {}

// CursorPosition reports false rather than (0, 0): the glide would otherwise
// interpolate from the top-left corner of a screen it cannot read.
func CursorPosition() (x, y float64, ok bool) { return 0, 0, false }

// AvailableKeys is empty here, and that is the right answer rather than a
// placeholder list: the prompt block is generated from it, so a platform that
// cannot press anything advertises nothing.
func AvailableKeys() []string { return nil }

// StartKillSwitch reports false: with no way to observe a global hotkey, there
// is no kill switch to claim. The caller says so rather than implying one.
func StartKillSwitch(string, func()) bool { return false }

func StopKillSwitch() {}

// ParseChord is shared with the darwin build so a chord reads the same way
// wherever it is parsed. Only the pressing is platform-specific.
func ParseChord(chord string) (flags uint64, key string, err error) {
	parts := strings.Split(strings.ToLower(strings.TrimSpace(chord)), "+")
	if len(parts) > 2 && parts[len(parts)-1] == "" && parts[len(parts)-2] == "" {
		parts = append(parts[:len(parts)-2], "+")
	}
	modifiers := map[string]bool{
		"cmd": true, "command": true, "super": true, "win": true,
		"windows": true, "meta": true, "ctrl": true, "control": true,
		"alt": true, "option": true, "opt": true, "shift": true,
	}
	for _, p := range parts {
		p = strings.TrimSpace(p)
		if p == "" || modifiers[p] {
			continue
		}
		if key != "" {
			return 0, "", fmt.Errorf("hotkey %q names two non-modifier keys (%q and %q)",
				chord, key, p)
		}
		key = p
	}
	if key == "" {
		return 0, "", fmt.Errorf("hotkey %q has no key to press", chord)
	}
	return 0, key, nil
}
