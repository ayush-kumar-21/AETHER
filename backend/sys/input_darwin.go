//go:build darwin

package sys

/*
#cgo LDFLAGS: -framework ApplicationServices -framework Foundation -framework AppKit
#include <stdlib.h>
#include "input_darwin.h"
#include "killswitch_darwin.h"
*/
import "C"

import (
	"fmt"
	"sort"
	"strings"
	"unsafe"
)

// Synthetic input, posted to the HID event tap.
//
// This replaces pynput, and the reason it is worth replacing is not speed — it
// is that the Python actor typed through a layout-dependent keycode path.
// Posting Unicode directly means the text that arrives is the text that was
// asked for, whatever keyboard layout the user has.

// Modifier flags, matching CGEventFlags.
const (
	flagShift   = 1 << 17
	flagControl = 1 << 18
	flagOption  = 1 << 19
	flagCommand = 1 << 20
)

// modifierNames maps what a model or a plan writes to a flag.
//
// Several spellings share a flag on purpose: a model writes "option" on macOS
// and "alt" everywhere else, and "win"/"cmd"/"super" likewise. Refusing one of
// them is a failure mode with no upside.
var modifierNames = map[string]uint64{
	"cmd": flagCommand, "command": flagCommand, "super": flagCommand,
	"win": flagCommand, "windows": flagCommand, "meta": flagCommand,
	"ctrl": flagControl, "control": flagControl,
	"alt": flagOption, "option": flagOption, "opt": flagOption,
	"shift": flagShift,
}

// keyCodes are the virtual keycodes for the keys this platform can press.
//
// This table *is* the answer to "what may a prompt offer?" — [AvailableKeys] is
// built from it, so a key the dispatcher cannot press is never advertised and a
// key it can press is never omitted. The Python original kept the alias list in
// constants and filtered it against pynput's Key enum at startup to get the
// same property; here the two cannot drift because there is only one table.
//
// Only non-printing keys and the printable ones that appear in chords belong
// here. Ordinary text goes through [TypeText], which is layout-independent;
// mapping every letter to a keycode would reintroduce exactly the layout bug
// this package exists to avoid.
var keyCodes = map[string]uint16{
	"return": 36, "enter": 36,
	"tab": 48, "space": 49,
	"delete": 51, "backspace": 51,
	"escape": 53, "esc": 53,
	"left": 123, "right": 124, "down": 125, "up": 126,
	"home": 115, "end": 119,
	"pageup": 116, "page_up": 116, "pgup": 116,
	"pagedown": 121, "page_down": 121, "pgdn": 121,
	"capslock": 57, "caps_lock": 57,
	// Volume keys have real virtual keycodes; playback does not — see
	// mediaKeys. "mute the music" is an ordinary automation target, and none of
	// this was reachable through a chord before.
	"volumeup": 72, "volume_up": 72,
	"volumedown": 73, "volume_down": 73,
	"mute": 74, "volume_mute": 74,
	"f1": 122, "f2": 120, "f3": 99, "f4": 118, "f5": 96, "f6": 97,
	"f7": 98, "f8": 100, "f9": 101, "f10": 109, "f11": 103, "f12": 111,
	"f13": 105, "f14": 107, "f15": 113, "f16": 106, "f17": 64, "f18": 79,
	"f19": 80, "f20": 90,
	// Printable keys that only ever appear as part of a chord, where the
	// keycode is what the shortcut is actually defined against.
	"a": 0, "b": 11, "c": 8, "d": 2, "e": 14, "f": 3, "g": 5, "h": 4,
	"i": 34, "j": 38, "k": 40, "l": 37, "m": 46, "n": 45, "o": 31, "p": 35,
	"q": 12, "r": 15, "s": 1, "t": 17, "u": 32, "v": 9, "w": 13, "x": 7,
	"y": 16, "z": 6,
	"1": 18, "2": 19, "3": 20, "4": 21, "5": 23,
	"6": 22, "7": 26, "8": 28, "9": 25, "0": 29,
	"comma": 43, "period": 47, "slash": 44, "minus": 27, "equal": 24,
}

// mediaKeys are the NX system-defined keys, which are not virtual keycodes and
// cannot be posted through a keyboard event.
var mediaKeys = map[string]int{
	"playpause": 16, "play_pause": 16,
	"nexttrack": 17, "next_track": 17,
	"prevtrack": 18, "previous_track": 18,
	"eject": 14,
}

// AvailableKeys lists every named key this platform can actually press.
//
// Fed straight into the prompt. Offering a model a key the dispatcher cannot
// press spends a step on a keystroke that was never going to land, and omitting
// one it can press is a shortcut the model never tries.
func AvailableKeys() []string {
	names := make([]string, 0, len(keyCodes)+len(mediaKeys)+len(modifierNames))
	for name := range keyCodes {
		names = append(names, name)
	}
	for name := range mediaKeys {
		names = append(names, name)
	}
	for name := range modifierNames {
		names = append(names, name)
	}
	sort.Strings(names)
	return names
}

// HasAccessibility reports whether this process may post events.
//
// Without the permission every call in this file is silently discarded — no
// error, no exception, the automation simply does nothing. Callers check this
// so they can say what to grant rather than reporting a mystery.
func HasAccessibility(prompt bool) bool {
	p := C.int(0)
	if prompt {
		p = 1
	}
	return C.aether_has_accessibility(p) != 0
}

// TypeText types s as Unicode, independent of keyboard layout.
func TypeText(s string) {
	if s == "" {
		return
	}
	c := C.CString(s)
	defer C.free(unsafe.Pointer(c))
	C.aether_type_text(c)
}

// Hotkey presses a chord written as "cmd+shift+t".
//
// Returns an error rather than pressing something approximate: a chord the
// dispatcher does not understand is a bug in the plan, and guessing at it sends
// an unpredictable shortcut to whatever is in front.
func Hotkey(chord string) error {
	flags, key, err := ParseChord(chord)
	if err != nil {
		return err
	}

	// A media key ignores modifiers — there is nowhere in a system-defined
	// event to put them — so it is checked before the keycode path rather than
	// after, where "cmd+playpause" would fail as an unknown key.
	if nx, ok := mediaKeys[key]; ok {
		C.aether_media_key(C.int(nx))
		return nil
	}

	code, ok := keyCodes[key]
	if !ok {
		return fmt.Errorf("hotkey %q: unknown key %q", chord, key)
	}
	C.aether_key_chord(C.ushort(code), C.ulonglong(flags))
	return nil
}

// ParseChord splits "cmd+shift+t" into its modifier flags and its one key.
//
// Exported because the kill-switch listener needs the same reading of the same
// string: a chord the listener watches for and a chord the dispatcher presses
// must be parsed identically, or the emergency stop ends up bound to something
// other than what the configuration says.
func ParseChord(chord string) (flags uint64, key string, err error) {
	raw := strings.ToLower(strings.TrimSpace(chord))
	// A literal "+" is a legal key: "cmd++" splits to ["cmd", "", ""], and that
	// trailing *pair* of empties is what a plus looks like after the split. A
	// single trailing empty is just a stray separator ("cmd+"), and folding the
	// two cases together dropped the modifier and pressed a lone "+" instead.
	parts := strings.Split(raw, "+")
	if len(parts) > 2 && parts[len(parts)-1] == "" && parts[len(parts)-2] == "" {
		parts = append(parts[:len(parts)-2], "+")
	}

	for _, p := range parts {
		p = strings.TrimSpace(p)
		if p == "" {
			continue
		}
		if f, ok := modifierNames[p]; ok {
			flags |= f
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
	return flags, key, nil
}

// Click at a screen point. button 0 is left, 1 is right.
func Click(x, y float64, button, count int) {
	C.aether_click(C.double(x), C.double(y), C.int(button), C.int(count))
}

// Scroll by a pixel delta.
func Scroll(dx, dy int) {
	C.aether_scroll(C.int(dx), C.int(dy))
}

// MoveCursor moves the pointer without pressing anything.
func MoveCursor(x, y float64) {
	C.aether_move_cursor(C.double(x), C.double(y))
}

// CursorPosition reports where the pointer is, in the same top-left origin
// space Click and MoveCursor use.
func CursorPosition() (x, y float64, ok bool) {
	var cx, cy C.double
	C.aether_cursor_position(&cx, &cy)
	return float64(cx), float64(cy), true
}
