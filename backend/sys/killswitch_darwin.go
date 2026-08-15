//go:build darwin

package sys

/*
#include "killswitch_darwin.h"
*/
import "C"

import "sync"

// The global emergency stop.
//
// Ported from the pynput GlobalHotKeys listener in aether/actor.py. It has to
// fire while Aether is hidden and another application has focus, which is why
// it is a system-wide event tap and not a key handler in the frontend.

var (
	killMu sync.Mutex
	killFn func()
)

//export aetherKillSwitchFired
func aetherKillSwitchFired() {
	killMu.Lock()
	fn := killFn
	killMu.Unlock()
	if fn != nil {
		// Called from the tap's own thread. The handler only sets a flag, so
		// there is nothing here that needs the main thread — and doing more
		// than that on this thread is precisely the bug that made the Python
		// listener abort the process on a caps-lock toggle.
		fn()
	}
}

// StartKillSwitch watches for chord and calls onFire when it is pressed.
//
// Returns false when the OS will not deliver key events to this process, so no
// hotkey could ever fire. The caller should say so rather than implying a
// working kill switch — escape in the command bar still cancels a running task.
func StartKillSwitch(chord string, onFire func()) bool {
	flags, key, err := ParseChord(chord)
	if err != nil {
		return false
	}
	code, ok := keyCodes[key]
	if !ok {
		return false
	}

	killMu.Lock()
	killFn = onFire
	killMu.Unlock()

	return C.aether_start_killswitch(C.ushort(code), C.ulonglong(flags)) != 0
}

// StopKillSwitch tears the listener down.
func StopKillSwitch() {
	C.aether_stop_killswitch()
	killMu.Lock()
	killFn = nil
	killMu.Unlock()
}
