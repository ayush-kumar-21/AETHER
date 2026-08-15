//go:build darwin

package sys

/*
#cgo LDFLAGS: -framework AppKit -framework CoreGraphics -framework CoreMedia -framework CoreVideo -framework ScreenCaptureKit
#include <stdlib.h>
#include "recorder_darwin.h"
*/
import "C"

import (
	"log"
	"sync"
	"time"
	"unsafe"

	"github.com/azuredrive/aether/backend/config"
)

// The capture stream's Go side.
//
// The stream itself lives in recorder.m and is polled from here rather than
// pushing into Go: a cgo callback from ScreenCaptureKit's own dispatch queue
// would need a registered handle and would run Go code on a thread the runtime
// did not create. Polling at the same rate the stream delivers costs one memcpy
// and keeps every line of Go on a goroutine the scheduler owns.

var (
	recMu   sync.Mutex
	recRing *frameRing
	recStop chan struct{}
)

// StartRecording opens a capture stream for the duration of one task.
func StartRecording() error {
	recMu.Lock()
	defer recMu.Unlock()

	if recRing != nil {
		return nil // already running
	}
	if rc := C.aether_recorder_start(C.int(config.PerceptionFPS)); rc != 0 {
		return ErrCaptureRefused
	}

	recRing = newFrameRing(config.PerceptionRingFrames)
	recStop = make(chan struct{})
	go pollFrames(recRing, recStop)

	log.Printf("[aether] capture stream open at %d fps, %d-frame ring",
		config.PerceptionFPS, config.PerceptionRingFrames)
	return nil
}

// StopRecording closes the stream and drops every retained frame.
//
// Idempotent: it is reached from a defer that may run after the kill switch has
// already ended the task.
func StopRecording() {
	recMu.Lock()
	defer recMu.Unlock()

	if recRing == nil {
		return
	}
	close(recStop)
	C.aether_recorder_stop()
	recRing.drop()
	recRing, recStop = nil, nil
	log.Print("[aether] capture stream closed, frames dropped")
}

// RecentFrames returns the retained frames, newest last.
func RecentFrames() []Screenshot {
	recMu.Lock()
	ring := recRing
	recMu.Unlock()

	if ring == nil {
		return nil
	}
	return ring.frames()
}

// recordingLive reports whether a stream is currently open.
func recordingLive() bool {
	recMu.Lock()
	defer recMu.Unlock()
	return recRing != nil
}

// newestFrame returns the most recent streamed frame.
func newestFrame() (Screenshot, bool) {
	recMu.Lock()
	ring := recRing
	recMu.Unlock()

	if ring == nil {
		return Screenshot{}, false
	}
	return ring.newest()
}

// pollFrames copies the stream's newest frame into the ring.
func pollFrames(ring *frameRing, stop <-chan struct{}) {
	tick := time.NewTicker(time.Second / time.Duration(config.PerceptionFPS))
	defer tick.Stop()

	for {
		select {
		case <-stop:
			return
		case <-tick.C:
			if shot, ok := grabStreamFrame(); ok {
				ring.push(shot)
			}
		}
	}
}

// grabStreamFrame pulls the newest frame out of C and reduces it for comparison.
//
// One memcpy and a 32×32 box average — microseconds. Nothing here encodes and
// nothing here runs OCR: this is called every tick, and the ring's only reader
// is the stall check, which needs to know whether the screen moved, not what it
// says. Detecting text here cost 113–295ms against a 200ms tick, which
// saturated a core for the whole task — exactly what PerceptionFPS was chosen to
// avoid. Elements are detected on demand, once per step, by whoever reads them.
func grabStreamFrame() (Screenshot, bool) {
	var pxW, pxH, ptW, ptH C.int
	buf := C.aether_recorder_latest(&pxW, &pxH, &ptW, &ptH)
	if buf == nil {
		return Screenshot{}, false
	}
	defer C.free(unsafe.Pointer(buf))

	w, h := int(pxW), int(pxH)
	scale := 1.0
	if ptW > 0 {
		scale = float64(w) / float64(int(ptW))
	}

	pixels := C.GoBytes(unsafe.Pointer(buf), C.int(w*h*4))

	return Screenshot{
		Width:  w,
		Height: h,
		Scale:  scale,
		pixels: pixels,
		thumb:  thumbnail(pixels, w, h),
	}, true
}
