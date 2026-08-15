//go:build darwin

package sys

import "testing"

// Nothing here posts a real event: a test that typed into the machine running
// it would be typing into whatever window happened to be in front. What is
// worth pinning is the parsing, which is where a wrong answer sends an
// unpredictable shortcut to a live desktop.

func TestHotkeyParsesChords(t *testing.T) {
	for _, chord := range []string{
		"cmd+t", "cmd+shift+t", "ctrl+c", "alt+tab", "option+left",
		"escape", "enter", "cmd+comma", "SUPER+W", " cmd + n ",
	} {
		if err := Hotkey(chord); err != nil {
			t.Errorf("Hotkey(%q) = %v, want it parsed", chord, err)
		}
	}
}

func TestHotkeyRefusesWhatItCannotPress(t *testing.T) {
	// Guessing here sends an unpredictable shortcut to whatever is in front,
	// so an unknown chord must fail rather than approximate.
	for _, chord := range []string{
		"",         // nothing to press
		"cmd",      // modifier with no key
		"cmd+nope", // unknown key
		"cmd+t+n",  // two non-modifier keys
	} {
		if err := Hotkey(chord); err == nil {
			t.Errorf("Hotkey(%q) = nil, want an error", chord)
		}
	}
}

func TestModifierSpellingsShareAFlag(t *testing.T) {
	// A model writes "option" on macOS and "alt" elsewhere; refusing one of
	// them is a failure with no upside.
	pairs := [][2]string{{"cmd", "command"}, {"alt", "option"}, {"ctrl", "control"}}
	for _, p := range pairs {
		if modifierNames[p[0]] != modifierNames[p[1]] {
			t.Errorf("%q and %q should mean the same modifier", p[0], p[1])
		}
	}
}

func TestOrdinaryLettersAreReachableAsChordKeys(t *testing.T) {
	// The keycode table is only ever consulted by Hotkey. TypeText posts
	// Unicode and never looks at it, so a full alphabet here costs typing
	// nothing — and without it the everyday chords below cannot be pressed at
	// all, which the pynput backend this replaces handled by falling through to
	// a literal character press.
	for _, chord := range []string{
		"cmd+b", "cmd+i", "cmd+u", // bold, italic, underline
		"cmd+m", "cmd+h", // minimise, hide
		"cmd+d", "cmd+shift+d", // duplicate
	} {
		if err := Hotkey(chord); err != nil {
			t.Errorf("Hotkey(%q) = %v, want it pressed", chord, err)
		}
	}
}

func TestAWordIsNeverMistakenForAKey(t *testing.T) {
	// This is the real boundary between the two paths: text goes through
	// TypeText, and anything longer than a known key name is a bug in the plan
	// rather than something to approximate.
	for _, chord := range []string{"hello", "cmd+hello", "type this"} {
		if err := Hotkey(chord); err == nil {
			t.Errorf("Hotkey(%q) = nil, want a word to be refused as a key", chord)
		}
	}
}

func TestEveryAdvertisedKeyCanActuallyBePressed(t *testing.T) {
	// AvailableKeys feeds the prompt. A key the prompt offers but the
	// dispatcher cannot press spends a step on a keystroke that was never going
	// to land, so the two must be generated from the same table.
	for _, name := range AvailableKeys() {
		if _, isModifier := modifierNames[name]; isModifier {
			continue // a modifier alone is not a chord
		}
		if err := Hotkey(name); err != nil {
			t.Errorf("AvailableKeys offers %q but Hotkey refuses it: %v", name, err)
		}
	}
}
