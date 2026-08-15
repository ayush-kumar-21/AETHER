//go:build darwin

// Package sys is the backend's only door to the operating system.
//
// Everything here has a subprocess-based equivalent that works and is orders
// of magnitude slower. That is not a stylistic preference: shelling out to
// `osascript` to ask which application is frontmost cost 143.7 ms a call in
// the Python backend this replaces, against 0.0003 ms for the native call, and
// the launch post-condition polls it in a loop.
package sys

/*
// Every .m file in this package is written as ARC code — objects are assigned
// and never released — but cgo compiles Objective-C without ARC unless it is
// asked to. Under manual retain/release the `__block SCDisplay *display` that
// screen.m fills in from ScreenCaptureKit's completion handler is not retained,
// so it could be autoreleased on SCK's own queue before the capture used it:
// roughly one in ten captures died in initWithDisplay: on a freed object.
// cgo's CFLAGS are per-package, so this one line covers all of them.
#cgo CFLAGS: -fobjc-arc
#cgo LDFLAGS: -framework AppKit
#include <stdlib.h>
#include "darwin_darwin.h"
*/
import "C"

import (
	"strings"
	"unsafe"
)

// goStringFree copies a malloc'd C string into Go and releases it.
func goStringFree(s *C.char) string {
	if s == nil {
		return ""
	}
	defer C.free(unsafe.Pointer(s))
	return C.GoString(s)
}

// FrontmostApp returns the localized name of the frontmost application, or ""
// when there is none.
//
// Empty is a real answer rather than only an error: during a Space switch, or
// while the login window is up, there genuinely is no frontmost application.
// Callers treat empty as "no match" instead of retrying, because a retry would
// spin the whole timeout waiting for a state that will not change on its own.
func FrontmostApp() string {
	return goStringFree(C.aether_frontmost_app())
}

// RunningApps names every application currently running with a visible
// interface.
//
// The screenshot answers "what is in front of me"; this answers "what else is
// already open". They are different questions, and only this one stops a plan
// from relaunching an app that is running one Cmd-Tab away — or from claiming
// an app is open when it was quit an hour ago.
func RunningApps() []string {
	joined := goStringFree(C.aether_running_apps())
	if joined == "" {
		return nil
	}
	return strings.Split(joined, "\n")
}
