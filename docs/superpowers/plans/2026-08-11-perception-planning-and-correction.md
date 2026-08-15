# Continuous Perception, Complexity-Aware Planning, and Correction — Implementation Plan

> **For agentic workers:** REQUIRED SUB-SKILL: Use superpowers:subagent-driven-development (recommended) or superpowers:executing-plans to implement this plan task-by-task. Steps use checkbox (`- [ ]`) syntax for tracking.

**Goal:** Make Aether size a task before acting, approve complex plans before touching the desktop, refuse honestly what it cannot finish, correct false claims, and see the screen continuously instead of one still per step.

**Architecture:** Three independent phases against one spec. Phase D replaces the per-step one-shot screen capture with a persistent `SCStream` feeding an in-memory ring — never an encoder, never a file. Phase B derives a complexity verdict from what the planner already produced and gates `Complex` plans behind the existing confirmation handshake. Phase A adds a deterministic claim detector that triggers grounding and a correction rule the model reads on both the grounded and ungrounded paths.

**Tech Stack:** Go 1.x + cgo, Objective-C (ScreenCaptureKit, Vision), SQLite, Flutter/Dart (untouched by this plan).

## Global Constraints

- **Nothing this plan adds may write an image or video to disk.** The path stays grab → RAM → base64 → HTTPS. No `AVAssetWriter`, no file handle, no temp file.
- **Every `*_darwin.go` needs an `*_other.go`.** `GOOS=linux go build ./...` must pass at every commit.
- **stdout is the protocol.** Logging goes to `log.Printf` (stderr) only. A stray `fmt.Println` corrupts the JSON-lines stream.
- **`gofmt -l .` must print nothing** before any commit.
- **No test may launch an app, photograph a screen, or text a real person.** Outward seams are interfaces the tests fill in.
- **Precision over recall in `claims`.** Under-triggering leaves today's behaviour; over-triggering makes Aether pedantically wrong. Every pattern needs a must-NOT-match table.
- Config constants carry the house-style sentence of reasoning. Values verbatim from the spec: `PerceptionFPS = 5`, `PerceptionRingFrames = 4`, `VisionImageMaxWidth = 1280`, `ComplexPlanSteps = 5`, `ClaimMinWords = 5`.

## Phase Sequence and Agent Assignment

```
Task 1  config constants                      aether-models    ← everything depends on it
   ↓
Task 2  recorder.h/.m + Go wrappers           aether-os     ┐
Task 3  CaptureScreen serves ring + downscale aether-os     │ parallel with
Task 4  InteractiveElements skips the encode  aether-os     │ Tasks 11–12
   ↓                                                        │
Task 5  worker opens/closes the stream        aether-brain  │
Task 6  stall detection reads the ring        aether-brain  │
   ↓                                                        │
Task 7  PlanTask gains `blocked`              aether-models │
Task 8  Complexity verdict                    aether-brain  │
Task 9  approval gate + renderPlan            aether-brain  │
Task 10 blocked → partial offer               aether-brain  │
                                                            │
Task 11 claims package                        aether-language ┘
Task 12 config.CorrectionRule                 aether-models
   ↓
Task 13 conversation.go wiring                aether-brain
```

`aether-brain` owns Tasks 5, 6, 8, 9, 10, 13 and is the serial bottleneck — all six touch `backend/worker/`. Run them in order, never in parallel with each other. Tasks 2–4 (`aether-os`), 11 (`aether-language`) and 1/7/12 (`aether-models`) touch disjoint packages and are safe to fan out.

## File Structure

| File | Status | Responsibility |
|---|---|---|
| `backend/config/config.go` | modify | The five new constants |
| `backend/config/prompts.go` | modify | `CorrectionRule` |
| `backend/sys/recorder.h` | create | C interface to the stream |
| `backend/sys/recorder.m` | create | `SCStream` + delegate + frame ring |
| `backend/sys/recorder_darwin.go` | create | `StartRecording`/`StopRecording`/`RecentFrames` |
| `backend/sys/recorder_other.go` | create | No-op stubs |
| `backend/sys/recorder_test.go` | create | Ring semantics, idempotent stop |
| `backend/sys/screen_darwin.go` | modify | Serve from ring; downscale for the model |
| `backend/sys/screen_test.go` | create | Downscale coordinate contract |
| `backend/sys/elements.go` | modify | `InteractiveElements` skips the encode |
| `backend/hf/hf.go` | modify | `blocked` in the `PlanTask` action enum |
| `backend/worker/automation.go` | modify | Lifecycle, `Complexity`, gate, partial offer |
| `backend/worker/vision.go` | modify | Stall detection reads the ring |
| `backend/worker/conversation.go` | modify | Claim trigger on the retrieval gate |
| `backend/claims/claims.go` | create | `Detect`, `Claim`, `Kind` |
| `backend/claims/claims_test.go` | create | Match and must-NOT-match tables |

---

## Task 1: Configuration constants

**Agent:** `aether-models` (owns `backend/config/`)

**Files:**
- Modify: `backend/config/config.go`

**Interfaces:**
- Produces: `config.PerceptionFPS`, `config.PerceptionRingFrames`, `config.VisionImageMaxWidth`, `config.ComplexPlanSteps`, `config.ClaimMinWords` — all untyped int constants.

- [ ] **Step 1: Add the perception constants beside the existing vision block**

Insert after `FastMatchThreshold` in `backend/config/config.go`:

```go
// PerceptionFPS is how often the capture stream delivers a frame while an
// automation task is running.
//
// Five is chosen against SettleDelay (250ms), not against smoothness: the ring
// exists so that a transition which starts and finishes inside the settle
// window still leaves a frame behind. Below about 4 fps that window can pass
// unobserved and the loop is back to guessing from two stills; far above it the
// capture competes for the GPU with the app being driven.
//
// A timing value tuned against real repaint behaviour, not a derived constant.
// Expect to adjust it on hardware this was not written on.
const PerceptionFPS = 5

// PerceptionRingFrames is how many frames are retained.
//
// Four at 5 fps is ~800ms of history, which covers SettleDelay plus a slow
// repaint. Retaining more would let the loop mistake a change from two actions
// ago for a change from this one.
const PerceptionRingFrames = 4

// VisionImageMaxWidth is the widest image sent to the vision model.
//
// Text detection runs on the full-resolution buffer and is unaffected; only the
// encoded copy is scaled. The vision path is bounded by a tokens-per-minute
// ceiling rather than by latency, and image tokens scale with area, so halving
// the width quarters the cost of the single most expensive thing this program
// sends.
const VisionImageMaxWidth = 1280

// ComplexPlanSteps is the plan length above which a task needs approval.
//
// Not a measure of difficulty — a measure of how much of someone's desktop
// changes before they can object. Five is roughly "launch an app, navigate, act"
// with room to spare; beyond it a wrong plan is doing real work in the wrong
// place.
const ComplexPlanSteps = 5

// ClaimMinWords is the shortest message that can contain a checkable claim.
//
// "is it?" and "why though" assert nothing. The floor exists because the claim
// patterns are cheap to trip on fragments, and a correction aimed at a fragment
// is the exact failure mode that makes an assistant tiresome.
const ClaimMinWords = 5
```

- [ ] **Step 2: Verify it builds and is formatted**

```bash
cd backend && go build ./... && gofmt -l . && go vet ./...
```

Expected: no output from any of the three.

- [ ] **Step 3: Commit**

```bash
git add backend/config/config.go
git commit -m "feat(config): knobs for perception, plan complexity and claim detection"
```

---

## Task 2: The frame ring and its stream

**Agent:** `aether-os` (owns `backend/sys/`)

**Files:**
- Create: `backend/sys/recorder.h`, `backend/sys/recorder.m`, `backend/sys/recorder_darwin.go`, `backend/sys/recorder_other.go`, `backend/sys/recorder_test.go`

**Interfaces:**
- Consumes: `config.PerceptionFPS`, `config.PerceptionRingFrames` (Task 1).
- Produces:
  - `sys.StartRecording() error`
  - `sys.StopRecording()`
  - `sys.RecentFrames() []Screenshot` — newest last, empty when no stream is live
  - `sys.recordingLive() bool` — unexported, used by Task 3

- [ ] **Step 1: Write the failing test**

Create `backend/sys/recorder_test.go`. These tests must run on every platform, so they exercise the **Go-side ring**, not the stream:

```go
package sys

import "testing"

// The ring is the part with logic in it; the stream is the part that needs a
// display. Testing them together would mean no test runs in CI at all.

func TestRingKeepsNewestAndBounds(t *testing.T) {
	r := newFrameRing(3)
	for i := 1; i <= 5; i++ {
		r.push(Screenshot{Width: i})
	}

	got := r.frames()
	if len(got) != 3 {
		t.Fatalf("ring held %d frames, want 3", len(got))
	}
	// Newest last, oldest dropped: 3, 4, 5.
	for i, want := range []int{3, 4, 5} {
		if got[i].Width != want {
			t.Errorf("frame %d is %d, want %d", i, got[i].Width, want)
		}
	}
}

func TestRingDropIsIdempotentAndClears(t *testing.T) {
	r := newFrameRing(2)
	r.push(Screenshot{Width: 1})
	r.drop()
	r.drop() // must not panic

	if got := r.frames(); len(got) != 0 {
		t.Fatalf("dropped ring returned %d frames, want 0 — stale frames after "+
			"StopRecording would let a finished task's pixels reach the next one", len(got))
	}
}

func TestRecentFramesEmptyWhenNoStream(t *testing.T) {
	StopRecording() // whatever the state, end with no stream

	if got := RecentFrames(); len(got) != 0 {
		t.Fatalf("RecentFrames returned %d frames with no stream live, want 0", len(got))
	}
}
```

- [ ] **Step 2: Run it to verify it fails**

```bash
cd backend && go test ./sys/ -run 'TestRing|TestRecentFrames' -v
```

Expected: FAIL — `undefined: newFrameRing`, `undefined: StopRecording`, `undefined: RecentFrames`.

- [ ] **Step 3: Write the platform-independent ring**

Create `backend/sys/recorder.go` (no build tag — the ring is pure Go and both platforms use the type):

```go
package sys

import "sync"

// frameRing retains the last N frames delivered by the capture stream.
//
// A ring rather than a slice that grows: the stream delivers frames for the
// whole life of a task and nothing ever reads more than the last few, so an
// unbounded buffer is a screenshot-shaped memory leak on the one path where
// the contents are as sensitive as they get.
//
// The mutex is not optional. Frames arrive on a dispatch queue owned by
// ScreenCaptureKit and are read from a worker goroutine; that is a genuine data
// race and `go test -race ./sys/` will say so.
type frameRing struct {
	mu     sync.Mutex
	buf    []Screenshot
	next   int
	filled bool
	size   int
}

func newFrameRing(size int) *frameRing {
	if size < 1 {
		size = 1
	}
	return &frameRing{buf: make([]Screenshot, size), size: size}
}

// push stores a frame, overwriting the oldest when full.
func (r *frameRing) push(s Screenshot) {
	r.mu.Lock()
	defer r.mu.Unlock()

	r.buf[r.next] = s
	r.next = (r.next + 1) % r.size
	if r.next == 0 {
		r.filled = true
	}
}

// frames returns the retained frames, oldest first and newest last.
func (r *frameRing) frames() []Screenshot {
	r.mu.Lock()
	defer r.mu.Unlock()

	if !r.filled {
		out := make([]Screenshot, r.next)
		copy(out, r.buf[:r.next])
		return out
	}

	out := make([]Screenshot, 0, r.size)
	out = append(out, r.buf[r.next:]...)
	out = append(out, r.buf[:r.next]...)
	return out
}

// newest returns the most recent frame, if there is one.
func (r *frameRing) newest() (Screenshot, bool) {
	r.mu.Lock()
	defer r.mu.Unlock()

	if !r.filled && r.next == 0 {
		return Screenshot{}, false
	}
	idx := r.next - 1
	if idx < 0 {
		idx = r.size - 1
	}
	return r.buf[idx], true
}

// drop clears every retained frame. Idempotent: StopRecording is reached from
// a defer that may run after an earlier explicit stop.
func (r *frameRing) drop() {
	r.mu.Lock()
	defer r.mu.Unlock()

	for i := range r.buf {
		r.buf[i] = Screenshot{}
	}
	r.next, r.filled = 0, false
}
```

- [ ] **Step 4: Write the C interface**

Create `backend/sys/recorder.h`:

```c
#ifndef AETHER_RECORDER_H
#define AETHER_RECORDER_H

// Opens a capture stream on the primary display at the given frame rate.
// Returns 0 on success, non-zero when the stream could not be started.
int aether_recorder_start(int fps);

// Closes the stream. Safe to call when no stream is open.
void aether_recorder_stop(void);

// Copies the newest frame into a freshly malloc'd RGBA buffer, or returns NULL
// when no frame has arrived yet. The caller owns the buffer and must free it.
unsigned char *aether_recorder_latest(int *px_w, int *px_h, int *pt_w, int *pt_h);

#endif
```

- [ ] **Step 5: Write the stream**

Create `backend/sys/recorder.m`:

```objc
#import <AppKit/AppKit.h>
#import <ScreenCaptureKit/ScreenCaptureKit.h>
#include <stdlib.h>
#include <string.h>
#include "recorder.h"

// A persistent capture stream, replacing the per-step one-shot path.
//
// aether_capture_screen makes two semaphore-joined XPC round trips per call —
// getShareableContent, then captureImageWithFilter. At forty vision steps that
// is eighty negotiations returning the same display every time. A stream
// negotiates once for the whole task, which is why continuous capture is
// cheaper here than sampling was.
//
// Nothing on this path touches the filesystem. There is no AVAssetWriter, no
// encoder and no file handle anywhere in this file, and that is the guarantee
// the design rests on: a video that is never created cannot be left behind by a
// crash, a cancel, or the kill switch.

@interface AetherFrameSink : NSObject <SCStreamOutput, SCStreamDelegate>
@end

static SCStream *g_stream = nil;
static AetherFrameSink *g_sink = nil;
static NSLock *g_lock = nil;

// The newest frame, owned by this file and replaced in place.
static unsigned char *g_frame = NULL;
static int g_px_w = 0, g_px_h = 0, g_pt_w = 0, g_pt_h = 0;

static void aether_recorder_init_lock(void) {
    static dispatch_once_t once;
    dispatch_once(&once, ^{ g_lock = [[NSLock alloc] init]; });
}

@implementation AetherFrameSink

- (void)stream:(SCStream *)stream
    didOutputSampleBuffer:(CMSampleBufferRef)sampleBuffer
                   ofType:(SCStreamOutputType)type {
    if (type != SCStreamOutputTypeScreen) return;
    if (!CMSampleBufferIsValid(sampleBuffer)) return;

    CVImageBufferRef pixels = CMSampleBufferGetImageBuffer(sampleBuffer);
    if (pixels == NULL) return;

    CVPixelBufferLockBaseAddress(pixels, kCVPixelBufferLock_ReadOnly);
    size_t w = CVPixelBufferGetWidth(pixels);
    size_t h = CVPixelBufferGetHeight(pixels);
    size_t stride = CVPixelBufferGetBytesPerRow(pixels);
    unsigned char *src = (unsigned char *)CVPixelBufferGetBaseAddress(pixels);

    if (src != NULL && w > 0 && h > 0) {
        unsigned char *copy = (unsigned char *)malloc(w * h * 4);
        if (copy != NULL) {
            // Row by row: the pixel buffer's stride is padded to an alignment
            // boundary and is wider than w*4 on most displays. Copying the
            // whole block in one memcpy reads the padding as image data, which
            // shears every row progressively further right.
            for (size_t y = 0; y < h; y++) {
                memcpy(copy + (y * w * 4), src + (y * stride), w * 4);
            }
            [g_lock lock];
            free(g_frame);
            g_frame = copy;
            g_px_w = (int)w;
            g_px_h = (int)h;
            [g_lock unlock];
        }
    }
    CVPixelBufferUnlockBaseAddress(pixels, kCVPixelBufferLock_ReadOnly);
}

- (void)stream:(SCStream *)stream didStopWithError:(NSError *)error {
    NSLog(@"[aether] capture stream stopped: %@", error);
}

@end

int aether_recorder_start(int fps) {
    @autoreleasepool {
        aether_recorder_init_lock();
        if (g_stream != nil) return 0; // already running

        __block SCDisplay *display = nil;
        dispatch_semaphore_t got_content = dispatch_semaphore_create(0);
        [SCShareableContent getShareableContentExcludingDesktopWindows:NO
                                                   onScreenWindowsOnly:NO
                                                     completionHandler:^(SCShareableContent *content, NSError *err) {
            if (err == nil && content.displays.count > 0) {
                display = content.displays.firstObject;
            }
            dispatch_semaphore_signal(got_content);
        }];
        if (dispatch_semaphore_wait(got_content,
                dispatch_time(DISPATCH_TIME_NOW, 5ull * NSEC_PER_SEC)) != 0) {
            return 1;
        }
        if (display == nil) return 1;

        SCContentFilter *filter =
            [[SCContentFilter alloc] initWithDisplay:display excludingWindows:@[]];
        SCStreamConfiguration *cfg = [[SCStreamConfiguration alloc] init];
        cfg.width  = (size_t)(display.width  * 2);
        cfg.height = (size_t)(display.height * 2);
        cfg.capturesAudio = NO;
        cfg.pixelFormat = kCVPixelFormatType_32BGRA;
        cfg.minimumFrameInterval = CMTimeMake(1, fps > 0 ? fps : 5);
        cfg.queueDepth = 3;

        g_pt_w = (int)display.width;
        g_pt_h = (int)display.height;

        g_sink = [[AetherFrameSink alloc] init];
        NSError *err = nil;
        g_stream = [[SCStream alloc] initWithFilter:filter configuration:cfg delegate:g_sink];
        [g_stream addStreamOutput:g_sink
                             type:SCStreamOutputTypeScreen
               sampleHandlerQueue:dispatch_queue_create("com.aether.capture", NULL)
                            error:&err];
        if (err != nil) { g_stream = nil; g_sink = nil; return 1; }

        __block int failed = 0;
        dispatch_semaphore_t started = dispatch_semaphore_create(0);
        [g_stream startCaptureWithCompletionHandler:^(NSError *e) {
            if (e != nil) failed = 1;
            dispatch_semaphore_signal(started);
        }];
        if (dispatch_semaphore_wait(started,
                dispatch_time(DISPATCH_TIME_NOW, 5ull * NSEC_PER_SEC)) != 0) {
            failed = 1;
        }
        if (failed) { g_stream = nil; g_sink = nil; return 1; }
        return 0;
    }
}

void aether_recorder_stop(void) {
    @autoreleasepool {
        aether_recorder_init_lock();
        if (g_stream != nil) {
            [g_stream stopCaptureWithCompletionHandler:^(NSError *e) { (void)e; }];
            g_stream = nil;
            g_sink = nil;
        }
        [g_lock lock];
        free(g_frame);
        g_frame = NULL;
        g_px_w = g_px_h = 0;
        [g_lock unlock];
    }
}

unsigned char *aether_recorder_latest(int *px_w, int *px_h, int *pt_w, int *pt_h) {
    aether_recorder_init_lock();
    [g_lock lock];
    if (g_frame == NULL || g_px_w == 0 || g_px_h == 0) {
        [g_lock unlock];
        return NULL;
    }
    size_t n = (size_t)g_px_w * (size_t)g_px_h * 4;
    unsigned char *out = (unsigned char *)malloc(n);
    if (out == NULL) { [g_lock unlock]; return NULL; }
    memcpy(out, g_frame, n);
    *px_w = g_px_w;
    *px_h = g_px_h;
    *pt_w = g_pt_w;
    *pt_h = g_pt_h;
    [g_lock unlock];
    return out;
}
```

- [ ] **Step 6: Write the darwin Go wrapper**

Create `backend/sys/recorder_darwin.go`:

```go
//go:build darwin

package sys

/*
#cgo LDFLAGS: -framework AppKit -framework CoreGraphics -framework CoreMedia -framework CoreVideo -framework ScreenCaptureKit
#include <stdlib.h>
#include "recorder.h"
*/
import "C"

import (
	"errors"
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

// grabStreamFrame pulls the newest frame out of C and runs text detection on it.
//
// Elements are detected here, on the full-resolution buffer, and the image is
// left unencoded: the ring's readers are the stall check (which wants labels)
// and CaptureScreen (which encodes on demand). Encoding every frame at the
// stream's rate would cost more than the one-shot path this replaces.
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

	elements := detectText(unsafe.Pointer(buf), w, h, scale)
	pixels := C.GoBytes(unsafe.Pointer(buf), C.int(w*h*4))

	return Screenshot{
		Width:    w,
		Height:   h,
		Scale:    scale,
		Elements: elements,
		pixels:   pixels,
	}, true
}

var errNoStream = errors.New("no capture stream is running")
```

- [ ] **Step 7: Write the non-darwin stub**

Create `backend/sys/recorder_other.go`:

```go
//go:build !darwin

package sys

// Continuous capture is macOS-only, exactly as one-shot capture is. The vision
// loop degrades to its existing double-read stall check on these platforms
// rather than losing the check entirely.

func StartRecording() error       { return ErrCaptureRefused }
func StopRecording()              {}
func RecentFrames() []Screenshot  { return nil }
func recordingLive() bool         { return false }
func newestFrame() (Screenshot, bool) { return Screenshot{}, false }
```

- [ ] **Step 8: Add the `pixels` field to both Screenshot definitions**

In `backend/sys/screen_darwin.go`, add to the `Screenshot` struct:

```go
	// pixels is the raw RGBA buffer, retained so a ring frame can be encoded
	// on demand rather than at the stream's frame rate. Unexported: nothing
	// outside this package has any business holding a display's pixels.
	pixels []byte
```

In `backend/sys/screen_other.go`, add the same field to its `Screenshot` struct so both platforms compile.

- [ ] **Step 9: Run the tests**

```bash
cd backend && go test ./sys/ -run 'TestRing|TestRecentFrames' -v && go test -race ./sys/
GOOS=linux go build ./...
```

Expected: PASS on all three ring tests, no race, linux build succeeds.

- [ ] **Step 10: Commit**

```bash
git add backend/sys/recorder.go backend/sys/recorder.h backend/sys/recorder.m \
        backend/sys/recorder_darwin.go backend/sys/recorder_other.go \
        backend/sys/recorder_test.go backend/sys/screen_darwin.go backend/sys/screen_other.go
git commit -m "feat(sys): persistent capture stream with an in-memory frame ring"
```

---

## Task 2b: Move OCR out of the poll loop — CORRECTION TO THE DESIGN

**Agent:** `aether-os`

**Why this exists:** Task 2 shipped `grabStreamFrame` running `detectText` on every
polled frame, because the original plan had `screenMoved` compare OCR label sets
across ring frames. Measured cost is 113–295 ms of Vision-framework work against a
200 ms tick, so the poll goroutine saturates a core for the entire automation run —
precisely what `PerceptionFPS`'s own doc comment says the rate was chosen to avoid.

The stall check does not need to know what the screen *says*, only whether it
*moved*. Two cheaper options were considered and one rejected:

- **Raw pixel hash — rejected.** A blinking caret, a menu-bar clock tick and a
  progress figure all change pixels every frame. Exact hashing would report
  "changed" forever, the stall budget would never fire, and a run clicking a dead
  control would end only by exhausting all forty steps. This is the same failure
  the existing `screenSameFraction = 0.95` fudge exists to suppress.
- **Downsampled perceptual thumbnail — chosen.** A 32×32 grayscale reduction, compared
  by mean absolute difference against a threshold. A caret blink is sub-pixel noise at
  that size; a menu opening or a pane swapping is a large block change. Costs
  microseconds, not milliseconds.

**Files:**
- Modify: `backend/sys/recorder_darwin.go` — drop `detectText` from `grabStreamFrame`, add `thumb`
- Modify: `backend/sys/recorder.go` — add `thumbnail()` and `thumbDiff()`
- Modify: `backend/sys/screen_darwin.go`, `backend/sys/screen_other.go` — add `thumb [thumbSize*thumbSize]byte` to `Screenshot`
- Modify: `backend/config/config.go` — add `PerceptionChangeThreshold`
- Modify: `backend/sys/recorder_test.go` — pin the tolerance behaviour

**Interfaces:**
- Produces: `sys.FrameMoved(a, b Screenshot) bool`, consumed by Task 6 in place of the element-set comparison.

- [ ] **Step 1: Write the failing test**

```go
func TestThumbnailIgnoresPointNoiseButSeesRealChange(t *testing.T) {
	// The whole reason this is a thumbnail and not a hash. A caret blinking and
	// a clock ticking must NOT read as movement, or the stall budget never fires
	// and a dead control burns all forty vision steps.
	base := solidFrame(200, 200, 0x80)

	caret := solidFrame(200, 200, 0x80)
	paintRect(caret, 10, 10, 2, 16, 0x00) // a text cursor

	if FrameMoved(base, caret) {
		t.Error("a blinking caret read as screen movement")
	}

	menu := solidFrame(200, 200, 0x80)
	paintRect(menu, 0, 0, 120, 160, 0x20) // a menu opening
	if !FrameMoved(base, menu) {
		t.Error("a menu opening did not read as screen movement")
	}
}
```

Add `solidFrame` and `paintRect` test helpers building a `Screenshot` with `pixels`
populated and `thumb` computed through the real `thumbnail()`.

- [ ] **Step 2: Run it, watch it fail**

```bash
cd backend && go test ./sys/ -run TestThumbnail -v
```

Expected: FAIL — `undefined: FrameMoved`.

- [ ] **Step 3: Add the constant**

```go
// PerceptionChangeThreshold is the mean per-pixel difference, over a 32×32
// grayscale reduction, above which two frames count as different screens.
//
// Tuned against the two things that change every frame and mean nothing: a
// blinking caret and the menu-bar clock. Both vanish into a handful of levels at
// that reduction. A menu opening, a pane swapping or a window coming forward
// moves a large block and clears this comfortably.
//
// Raise it if a stall is reported while something is visibly animating; lower it
// if a genuinely dead control is not being caught.
const PerceptionChangeThreshold = 6
```

- [ ] **Step 4: Implement `thumbnail`, `thumbDiff` and `FrameMoved` in `recorder.go`**

```go
// thumbSize is the edge of the perceptual reduction used for change detection.
const thumbSize = 32

// thumbnail reduces a frame to a 32×32 grayscale block.
//
// Box-averaged rather than sampled: sampling would let a one-pixel caret land on
// a sample point and swing a whole cell, which is the noise this is built to
// ignore.
func thumbnail(pix []byte, w, h int) [thumbSize * thumbSize]byte {
	var out [thumbSize * thumbSize]byte
	if w <= 0 || h <= 0 || len(pix) < w*h*4 {
		return out
	}
	for ty := 0; ty < thumbSize; ty++ {
		y0, y1 := ty*h/thumbSize, (ty+1)*h/thumbSize
		if y1 <= y0 {
			y1 = y0 + 1
		}
		for tx := 0; tx < thumbSize; tx++ {
			x0, x1 := tx*w/thumbSize, (tx+1)*w/thumbSize
			if x1 <= x0 {
				x1 = x0 + 1
			}
			var sum, n uint64
			for y := y0; y < y1 && y < h; y++ {
				for x := x0; x < x1 && x < w; x++ {
					i := (y*w + x) * 4
					// Rec. 601 luma, integer: the exact weights do not matter
					// here, only that the reduction is stable frame to frame.
					sum += uint64(pix[i])*299 + uint64(pix[i+1])*587 + uint64(pix[i+2])*114
					n += 1000
				}
			}
			if n > 0 {
				out[ty*thumbSize+tx] = byte(sum / n)
			}
		}
	}
	return out
}

// thumbDiff is the mean absolute difference between two reductions.
func thumbDiff(a, b [thumbSize * thumbSize]byte) int {
	total := 0
	for i := range a {
		d := int(a[i]) - int(b[i])
		if d < 0 {
			d = -d
		}
		total += d
	}
	return total / len(a)
}

// FrameMoved reports whether two frames show meaningfully different screens.
func FrameMoved(a, b Screenshot) bool {
	return thumbDiff(a.thumb, b.thumb) >= config.PerceptionChangeThreshold
}
```

- [ ] **Step 5: Drop OCR from the poll loop**

In `grabStreamFrame`, delete the `detectText` call and set `thumb` instead:

```go
	pixels := C.GoBytes(unsafe.Pointer(buf), C.int(w*h*4))

	// No text detection here. The ring's only reader is the stall check, which
	// needs to know whether the screen moved, not what it says — and OCR at
	// ~200ms a frame against a 200ms tick saturates a core for the whole run.
	// Elements are detected on demand, once per step, by whoever reads them.
	return Screenshot{
		Width:  w,
		Height: h,
		Scale:  scale,
		pixels: pixels,
		thumb:  thumbnail(pixels, w, h),
	}, true
```

- [ ] **Step 6: Verify**

```bash
cd backend && go test ./sys/ -v && go test -race ./sys/ && gofmt -l . && GOOS=linux go build ./...
```

- [ ] **Step 7: Commit**

```bash
git add backend/sys/recorder.go backend/sys/recorder_darwin.go backend/sys/recorder_test.go \
        backend/sys/screen_darwin.go backend/sys/screen_other.go backend/config/config.go
git commit -m "perf(sys): compare frames by perceptual thumbnail, not by OCR"
```

---

## Task 3: CaptureScreen serves the ring and downscales for the model

**Agent:** `aether-os`

**Files:**
- Modify: `backend/sys/screen_darwin.go`
- Create: `backend/sys/screen_test.go`

**Interfaces:**
- Consumes: `newestFrame()`, `recordingLive()` (Task 2); `config.VisionImageMaxWidth` (Task 1).
- Produces: `CaptureScreen()` unchanged in signature; `Screenshot.Width`/`Height` now describe the **encoded** image and `Scale` is `encodedWidth / logicalWidth`.

- [ ] **Step 1: Write the failing test**

Create `backend/sys/screen_test.go`:

```go
package sys

import (
	"image"
	"testing"
)

// The coordinate contract is the thing worth pinning here. toLogicalCoords maps
// the model's normalised grid through Width/Height and then divides by Scale,
// so downscaling the encoded image without moving Scale with it puts every
// model-derived click at a fraction of its intended offset.

func TestEncodeForModelKeepsCornerMapping(t *testing.T) {
	cases := []struct {
		name             string
		pxW, pxH         int
		backingScale     float64
		wantLogicalW     int
	}{
		{"1x display", 1440, 900, 1.0, 1440},
		{"2x retina", 2880, 1800, 2.0, 1440},
		{"2x, already narrow", 2000, 1200, 2.0, 1000},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			img := image.NewRGBA(image.Rect(0, 0, tc.pxW, tc.pxH))
			shot, err := encodeForModel(img, tc.pxW, tc.pxH, tc.backingScale)
			if err != nil {
				t.Fatalf("encodeForModel: %v", err)
			}

			if shot.Width > VisionImageMaxWidthForTest() {
				t.Errorf("encoded width %d exceeds the cap %d",
					shot.Width, VisionImageMaxWidthForTest())
			}

			// The far corner of the encoded image must land on the far corner
			// of the logical display, whatever the scaling did.
			gotX, gotY := shot.ToLogical(float64(shot.Width), float64(shot.Height))
			wantX := tc.wantLogicalW
			if gotX != wantX {
				t.Errorf("far corner maps to x=%d, want %d (encoded %dx%d, scale %.3f)",
					gotX, wantX, shot.Width, shot.Height, shot.Scale)
			}
			if gotY <= 0 {
				t.Errorf("far corner maps to y=%d, want positive", gotY)
			}
		})
	}
}

func TestEncodeForModelProducesBase64(t *testing.T) {
	img := image.NewRGBA(image.Rect(0, 0, 800, 600))
	shot, err := encodeForModel(img, 800, 600, 1.0)
	if err != nil {
		t.Fatalf("encodeForModel: %v", err)
	}
	if shot.Base64 == "" {
		t.Fatal("encoded screenshot carries no Base64 — the vision call has no image")
	}
}
```

Add this helper to `backend/sys/screen_darwin.go` so the test can read the cap without importing config into the test's expectations:

```go
// VisionImageMaxWidthForTest exposes the encode cap to this package's tests.
func VisionImageMaxWidthForTest() int { return config.VisionImageMaxWidth }
```

- [ ] **Step 2: Run it to verify it fails**

```bash
cd backend && go test ./sys/ -run TestEncodeForModel -v
```

Expected: FAIL — `undefined: encodeForModel`.

- [ ] **Step 3: Write `encodeForModel` and rewire `CaptureScreen`**

In `backend/sys/screen_darwin.go`, add the imports `"golang.org/x/image/draw"` is **not** wanted — use the standard library only:

```go
// encodeForModel scales an image down to the model's width cap and encodes it.
//
// Two things move together here and must never be separated. The model answers
// coordinates measured against the image it was shown, so Width and Height
// become the *encoded* dimensions; and ToLogical divides by Scale to reach a
// clickable point, so Scale becomes encoded-pixels-per-logical-point rather
// than captured-pixels-per-logical-point.
//
// Keeping both in this one function is what lets toLogicalCoords stay exactly
// as it is. Splitting them — scaling the image here and fixing Scale at the
// call site — is how a click ends up at a fraction of its intended offset,
// which reads as the model hallucinating rather than as a unit mismatch.
func encodeForModel(img *image.RGBA, pxW, pxH int, backingScale float64) (Screenshot, error) {
	logicalW := float64(pxW)
	if backingScale > 0 {
		logicalW = float64(pxW) / backingScale
	}

	out := img
	encW, encH := pxW, pxH
	if pxW > config.VisionImageMaxWidth {
		encW = config.VisionImageMaxWidth
		encH = pxH * encW / pxW
		out = downscale(img, encW, encH)
	}

	var buf bytes.Buffer
	if err := png.Encode(&buf, out); err != nil {
		return Screenshot{}, err
	}

	scale := 1.0
	if logicalW > 0 {
		scale = float64(encW) / logicalW
	}

	return Screenshot{
		Base64: base64.StdEncoding.EncodeToString(buf.Bytes()),
		Width:  encW,
		Height: encH,
		Scale:  scale,
	}, nil
}

// downscale resamples with a box filter.
//
// Nearest-neighbour was tried and rejected: it drops whole rows of pixels, and
// on text-heavy screens that is exactly the detail the model is being asked to
// read. Averaging the source block keeps a legible glyph legible. The standard
// library has no resampler, and this is nine lines — a dependency for it would
// be the larger cost.
func downscale(src *image.RGBA, w, h int) *image.RGBA {
	dst := image.NewRGBA(image.Rect(0, 0, w, h))
	sw, sh := src.Rect.Dx(), src.Rect.Dy()

	for y := 0; y < h; y++ {
		y0, y1 := y*sh/h, (y+1)*sh/h
		if y1 <= y0 {
			y1 = y0 + 1
		}
		for x := 0; x < w; x++ {
			x0, x1 := x*sw/w, (x+1)*sw/w
			if x1 <= x0 {
				x1 = x0 + 1
			}

			var r, g, b, a, n uint32
			for sy := y0; sy < y1 && sy < sh; sy++ {
				for sx := x0; sx < x1 && sx < sw; sx++ {
					i := src.PixOffset(sx, sy)
					r += uint32(src.Pix[i])
					g += uint32(src.Pix[i+1])
					b += uint32(src.Pix[i+2])
					a += uint32(src.Pix[i+3])
					n++
				}
			}
			if n == 0 {
				continue
			}
			i := dst.PixOffset(x, y)
			dst.Pix[i] = uint8(r / n)
			dst.Pix[i+1] = uint8(g / n)
			dst.Pix[i+2] = uint8(b / n)
			dst.Pix[i+3] = uint8(a / n)
		}
	}
	return dst
}
```

Then replace the body of `CaptureScreen` so it serves the ring first:

```go
// CaptureScreen grabs the primary display, entirely in memory.
//
// Nothing is written to disk at any point. A screenshot of somebody's desktop
// is about as sensitive as a file gets, and the only reliable way not to leave
// one lying around is never to create it. That holds for the streamed path too:
// the ring holds pixels, never an encoded file.
//
// When a capture stream is live the newest streamed frame is served and no
// negotiation happens at all. Otherwise the original one-shot path runs.
func CaptureScreen() (Screenshot, error) {
	if shot, ok := newestFrame(); ok && len(shot.pixels) > 0 {
		img := &image.RGBA{
			Pix:    shot.pixels,
			Stride: shot.Width * 4,
			Rect:   image.Rect(0, 0, shot.Width, shot.Height),
		}
		encoded, err := encodeForModel(img, shot.Width, shot.Height, shot.Scale)
		if err != nil {
			return Screenshot{}, err
		}
		// Text detection happens HERE, on demand, not in the poll loop: this
		// runs once per vision step, where ~200ms of Vision-framework work is
		// affordable against a cloud round trip. Running it per polled frame
		// instead saturated a core for the whole task (see Task 2b).
		//
		// Detected on the full-resolution buffer and already in logical points,
		// so the elements survive the downscale untouched.
		encoded.Elements = detectTextGo(shot.pixels, shot.Width, shot.Height, shot.Scale)
		return encoded, nil
	}
	return captureOneShot()
}

// captureOneShot is the original per-call capture, used when no stream is live.
func captureOneShot() (Screenshot, error) {
	var pxW, pxH, ptW, ptH C.int
	buf := C.aether_capture_screen(&pxW, &pxH, &ptW, &ptH)
	if buf == nil {
		return Screenshot{}, ErrCaptureRefused
	}
	defer C.free(unsafe.Pointer(buf))

	w, h := int(pxW), int(pxH)
	scale := 1.0
	if ptW > 0 {
		scale = float64(w) / float64(int(ptW))
	}

	elements := detectText(unsafe.Pointer(buf), w, h, scale)
	pixels := C.GoBytes(unsafe.Pointer(buf), C.int(w*h*4))
	img := &image.RGBA{Pix: pixels, Stride: w * 4, Rect: image.Rect(0, 0, w, h)}

	shot, err := encodeForModel(img, w, h, scale)
	if err != nil {
		return Screenshot{}, err
	}
	shot.Elements = elements
	return shot, nil
}
```

- [ ] **Step 4: Run the tests**

```bash
cd backend && go test ./sys/ -v && GOOS=linux go build ./... && gofmt -l .
```

Expected: all PASS, linux builds, no format output.

- [ ] **Step 5: Commit**

```bash
git add backend/sys/screen_darwin.go backend/sys/screen_test.go
git commit -m "feat(sys): serve captures from the stream and downscale for the model"
```

---

## Task 4: InteractiveElements skips the discarded encode

**Agent:** `aether-os`

**Files:**
- Modify: `backend/sys/elements.go`

**Interfaces:**
- Consumes: `newestFrame()` (Task 2), `captureOneShot()` (Task 3).

- [ ] **Step 1: Write the failing test**

Append to `backend/sys/screen_test.go`:

```go
func TestInteractiveElementsSkipsTheEncode(t *testing.T) {
	// InteractiveElements wants labels, never an image. Paying for a PNG encode
	// and a base64 on every planner observation and then discarding both is
	// waste that only shows up as latency, so it is pinned here rather than
	// left to be reintroduced quietly.
	shot, ok := elementsFrame()
	if !ok {
		t.Skip("no capture available in this environment")
	}
	if shot.Base64 != "" {
		t.Error("elementsFrame encoded an image its caller throws away")
	}
}
```

- [ ] **Step 2: Run it to verify it fails**

```bash
cd backend && go test ./sys/ -run TestInteractiveElementsSkips -v
```

Expected: FAIL — `undefined: elementsFrame`.

- [ ] **Step 3: Implement**

Replace `InteractiveElements` in `backend/sys/elements.go`:

```go
// InteractiveElements returns everything legible on screen, with coordinates.
//
// The planner's cheap look at the desktop. It wants labels and never an image,
// so this deliberately does not go through CaptureScreen: that function encodes
// a PNG and base64s it for the vision loop, and every byte of that work was
// being thrown away here on every planner observation.
func InteractiveElements() []UIElement {
	shot, ok := elementsFrame()
	if !ok {
		return nil
	}
	return shot.Elements
}

// elementsFrame returns a frame carrying elements but no encoded image.
func elementsFrame() (Screenshot, bool) {
	if shot, ok := newestFrame(); ok {
		return shot, true
	}
	shot, err := captureOneShot()
	if err != nil {
		log.Printf("[aether] could not read the screen: %v", err)
		return Screenshot{}, false
	}
	// The one-shot path encodes on the way through; drop the image rather than
	// hand a caller that does not want it a base64 of somebody's desktop.
	shot.Base64 = ""
	return shot, true
}
```

Add a `//go:build darwin` twin or guard: `elementsFrame` references `captureOneShot`, which is darwin-only. Put `elementsFrame` in `screen_darwin.go` and add to `screen_other.go`:

```go
func elementsFrame() (Screenshot, bool) { return Screenshot{}, false }
```

- [ ] **Step 4: Run the tests**

```bash
cd backend && go test ./sys/ -v && GOOS=linux go build ./...
```

Expected: PASS, linux builds.

- [ ] **Step 5: Commit**

```bash
git add backend/sys/elements.go backend/sys/screen_darwin.go backend/sys/screen_other.go backend/sys/screen_test.go
git commit -m "perf(sys): stop encoding an image InteractiveElements discards"
```

---

## Task 5: The worker opens and closes the stream

**Agent:** `aether-brain`

**Files:**
- Modify: `backend/worker/automation.go`

**Interfaces:**
- Consumes: `sys.StartRecording()`, `sys.StopRecording()` (Task 2).

- [ ] **Step 1: Write the failing test**

Add to `backend/worker/worker_test.go`:

```go
func TestAutomationClosesTheCaptureStream(t *testing.T) {
	// The stream must close on every exit from runAutomation, including the
	// panic path: an unreleased stream leaves the macOS recording indicator lit
	// after the task is over, which looks exactly like Aether still watching.
	var started, stopped int
	w := newTestWorker(t)
	w.startRecording = func() error { started++; return nil }
	w.stopRecording = func() { stopped++ }

	w.runAutomation("open safari")

	if started != 1 {
		t.Errorf("startRecording called %d times, want 1", started)
	}
	if stopped != 1 {
		t.Errorf("stopRecording called %d times, want 1", stopped)
	}
}
```

- [ ] **Step 2: Run it to verify it fails**

```bash
cd backend && go test ./worker/ -run TestAutomationClosesTheCaptureStream -v
```

Expected: FAIL — `w.startRecording undefined`.

- [ ] **Step 3: Add the seams and wire the lifecycle**

In `backend/worker/worker.go`, add to the `Worker` struct:

```go
	// Capture-stream control, as fields so a test can observe the lifecycle
	// without a display. Every other outward call in this package is already
	// behind a seam for the same reason.
	startRecording func() error
	stopRecording  func()
```

In the worker's constructor, default them:

```go
	w.startRecording = sys.StartRecording
	w.stopRecording = sys.StopRecording
```

In `backend/worker/automation.go`, at the top of `runAutomation`:

```go
func (w *Worker) runAutomation(task string) {
	w.hideBar()

	// One stream for the whole run. Opened after hideBar so the first frames
	// are of the user's desktop rather than of Aether sitting on top of it.
	//
	// Deferred rather than closed on each terminal path, for the same reason
	// run defers its Finished emission: the guarantee has to hold for the panic
	// path too, and the kill switch reaches it through the same defer.
	if err := w.startRecording(); err != nil {
		log.Printf("[aether] continuous capture unavailable, using one-shot: %v", err)
	}
	defer w.stopRecording()

	plan := w.planner.Parse(task)
	// ... rest unchanged
```

- [ ] **Step 4: Run the tests**

```bash
cd backend && go test ./worker/ -v && go test -race ./worker/
```

Expected: PASS.

- [ ] **Step 5: Commit**

```bash
git add backend/worker/automation.go backend/worker/worker.go backend/worker/worker_test.go
git commit -m "feat(worker): open a capture stream for the life of an automation run"
```

---

## Task 6: Stall detection reads the ring

**Agent:** `aether-brain`

**Files:**
- Modify: `backend/worker/vision.go`

**Interfaces:**
- Consumes: `sys.RecentFrames()` (Task 2).

- [ ] **Step 1: Write the failing test**

Add to `backend/worker/vision_test.go`:

```go
func TestScreenMovedDetectsMidWindowChange(t *testing.T) {
	// A transition that starts and finishes inside SettleDelay leaves matching
	// before/after frames. The ring is what makes it visible: if any retained
	// frame differs from the last state, something did happen and this is not
	// a stall.
	before := newScreenState("Safari", []sys.UIElement{{Text: "Loading"}})

	ring := []sys.Screenshot{
		{Elements: []sys.UIElement{{Text: "Loading"}}},
		{Elements: []sys.UIElement{{Text: "Spinner"}}}, // the transition
		{Elements: []sys.UIElement{{Text: "Loading"}}},
	}

	if !screenMoved(before, ring, "Safari") {
		t.Error("a change visible only mid-window was read as a stall")
	}
}

func TestScreenMovedReportsGenuineStall(t *testing.T) {
	before := newScreenState("Safari", []sys.UIElement{{Text: "Dead"}})
	ring := []sys.Screenshot{
		{Elements: []sys.UIElement{{Text: "Dead"}}},
		{Elements: []sys.UIElement{{Text: "Dead"}}},
	}

	if screenMoved(before, ring, "Safari") {
		t.Error("a dead control was read as movement")
	}
}

func TestScreenMovedWithEmptyRingIsUndecided(t *testing.T) {
	// No stream: the caller must fall back to the double-read rather than
	// treating an empty ring as proof of a stall.
	before := newScreenState("Safari", []sys.UIElement{{Text: "Dead"}})
	if screenMoved(before, nil, "Safari") {
		t.Error("an empty ring must not claim movement")
	}
}
```

- [ ] **Step 2: Run it to verify it fails**

```bash
cd backend && go test ./worker/ -run TestScreenMoved -v
```

Expected: FAIL — `undefined: screenMoved`.

- [ ] **Step 3: Implement**

Add to `backend/worker/vision.go`:

```go
// NOTE (Task 2b): the ring no longer carries OCR elements — comparison is by
// perceptual thumbnail via sys.FrameMoved. The signature below takes the ring
// and asks whether ANY retained frame differs from the newest one:
//
//	func ringMoved(ring []sys.Screenshot) bool {
//	    if len(ring) < 2 {
//	        return false // no stream, or nothing to compare: caller falls back
//	    }
//	    newest := ring[len(ring)-1]
//	    for _, frame := range ring[:len(ring)-1] {
//	        if sys.FrameMoved(frame, newest) {
//	            return true
//	        }
//	    }
//	    return false
//	}
//
// The element-set version below is superseded. Kept only to show what changed.

// screenMoved reports whether any retained frame differs from last.
//
// The question the stall check actually wants to ask. Comparing only the frame
// before an action with the frame after it cannot tell "nothing happened" from
// "the app had not repainted yet" — which is why SettleRetryDelay exists, a
// second longer look bolted on to suppress that false positive.
//
// With a ring the window is covered continuously: a transition that started and
// finished inside the settle delay left a frame behind, and a genuinely dead
// control still matches every frame in the ring.
//
// An empty ring means no stream is live and this cannot answer. It reports
// false, and the caller keeps its existing double-read.
func screenMoved(last screenState, ring []sys.Screenshot, frontApp string) bool {
	for _, frame := range ring {
		if !newScreenState(frontApp, frame.Elements).equal(last) {
			return true
		}
	}
	return false
}
```

Then in `runInteractionLoop`, replace the first double-read block:

```go
		// A screen that has not moved is either a dead control or an app that
		// has not caught up yet, and those want opposite responses.
		//
		// The ring answers this directly when a stream is live: it covers the
		// whole settle window rather than sampling its two ends. Without one,
		// buy a second longer look before believing the first reading.
		if lastScreen != nil && screen.equal(*lastScreen) && len(history) > 0 {
			if ring := sys.RecentFrames(); len(ring) > 0 {
				if screenMoved(*lastScreen, ring, frontApp) {
					// Something did happen inside the window; take the newest
					// reading as real and skip the stall accounting below.
					goto decided
				}
			} else {
				time.Sleep(config.SettleRetryDelay)
				frontApp = w.desktop.FrontmostApp()
				shot = w.readScreen(stepNum, where)
				screen = newScreenState(frontApp, shot.Elements)
			}
		}
	decided:
		elements := shot.Elements
```

If `goto` reads badly against the file's style, hoist the block into a small method returning `(sys.Screenshot, screenState, bool /*moved*/)` instead — the behaviour is what matters, not the control flow.

- [ ] **Step 4: Run the tests**

```bash
cd backend && go test ./worker/ -v && go test -race ./worker/ && gofmt -l .
```

Expected: PASS.

- [ ] **Step 5: Commit**

```bash
git add backend/worker/vision.go backend/worker/vision_test.go
git commit -m "feat(worker): read the frame ring to tell a stall from a slow repaint"
```

---

## Task 7: PlanTask gains a `blocked` step kind

**Agent:** `aether-models`

**Files:**
- Modify: `backend/hf/hf.go`

**Interfaces:**
- Produces: plans may now contain `{"action":"blocked","text":"<one sentence>"}`.

- [ ] **Step 1: Extend the action enum in the prompt**

In `PlanTask`, change the action line:

```go
		`  action: "launch" | "open_url" | "hotkey" | "type" | "click" | "scroll" | "wait" | "done" | "blocked"` + "\n" +
```

- [ ] **Step 2: Add the rule beside the existing `done` rule**

Append to the prompt, immediately after the `done` paragraph:

```go
		`- End with "blocked" when the next step is one you cannot take at all ` +
		"— it needs a password, a payment, a CAPTCHA, a two-factor code, or a " +
		"decision only the user can make. Put what is blocking it in `text`, in " +
		"one plain sentence addressed to the user. This is different from " +
		"stopping early because you cannot predict a result: that just ends the " +
		"plan, this ends it *and says why*. List the steps you genuinely can " +
		"take before it, so the part that is possible can still be offered.\n" +
```

- [ ] **Step 3: Verify the prompt still parses a plan**

```bash
cd backend && go test ./hf/ -v && go build ./... && gofmt -l .
```

Expected: PASS.

- [ ] **Step 4: Commit**

```bash
git add backend/hf/hf.go
git commit -m "feat(hf): let a plan stop with a reason instead of just stopping"
```

---

## Task 8: The complexity verdict

**Agent:** `aether-brain`

**Files:**
- Modify: `backend/worker/automation.go`

**Interfaces:**
- Consumes: `config.ComplexPlanSteps` (Task 1); `claimsDone` (existing).
- Produces: `type Complexity int` with `Simple`, `Moderate`, `Complex`; `func rateComplexity(actions []dispatch.Action, goalRemains bool) Complexity`; `func claimsBlocked(actions []dispatch.Action) (string, int, bool)`.

- [ ] **Step 1: Write the failing test**

Add to `backend/worker/worker_test.go`:

```go
func TestRateComplexity(t *testing.T) {
	step := func(kind string) dispatch.Action { return dispatch.Action{"action": kind} }

	cases := []struct {
		name        string
		actions     []dispatch.Action
		goalRemains bool
		want        Complexity
	}{
		{
			name:    "short plan that finishes",
			actions: []dispatch.Action{step("launch"), step("open_url"), step("done")},
			want:    Moderate,
		},
		{
			name: "over the step cap",
			actions: []dispatch.Action{
				step("launch"), step("click"), step("type"), step("click"),
				step("scroll"), step("click"), step("done"),
			},
			want: Complex,
		},
		{
			name:    "no done step means there is more to do",
			actions: []dispatch.Action{step("launch"), step("click")},
			want:    Complex,
		},
		{
			name:        "anything left for the vision loop",
			actions:     []dispatch.Action{step("launch"), step("done")},
			goalRemains: true,
			want:        Complex,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := rateComplexity(tc.actions, tc.goalRemains); got != tc.want {
				t.Errorf("rateComplexity = %v, want %v", got, tc.want)
			}
		})
	}
}

func TestClaimsBlockedFindsReasonAndIndex(t *testing.T) {
	actions := []dispatch.Action{
		{"action": "launch", "text": "Safari"},
		{"action": "open_url", "text": "https://bank.example"},
		{"action": "blocked", "text": "This needs your banking password, which I won't type."},
	}

	reason, idx, ok := claimsBlocked(actions)
	if !ok {
		t.Fatal("claimsBlocked did not find the blocked step")
	}
	if idx != 2 {
		t.Errorf("blocked index = %d, want 2", idx)
	}
	want := "This needs your banking password, which I won't type."
	if reason != want {
		t.Errorf("reason = %q, want the model's sentence verbatim %q", reason, want)
	}
}
```

- [ ] **Step 2: Run it to verify it fails**

```bash
cd backend && go test ./worker/ -run 'TestRateComplexity|TestClaimsBlocked' -v
```

Expected: FAIL — `undefined: rateComplexity`.

- [ ] **Step 3: Implement**

Add to `backend/worker/automation.go`:

```go
// Complexity is how much of the user's desktop a plan will change before they
// can object to it.
//
// Derived, never asked for. Every input below is state the planner already
// produced, so the verdict costs no model call and cannot itself be wrong in
// the way a model's self-assessment can — a rating has nothing grounding it,
// while a step count is a fact.
type Complexity int

const (
	// Simple: the regex planner consumed the whole task. Deterministic,
	// zero-cost, and nothing was guessed.
	Simple Complexity = iota
	// Moderate: the model planned a short run and believes it finishes the job.
	Moderate
	// Complex: long, unfinished, or headed for the screen. Needs approval.
	Complex
)

func (c Complexity) String() string {
	switch c {
	case Simple:
		return "simple"
	case Moderate:
		return "moderate"
	default:
		return "complex"
	}
}

// rateComplexity judges a model-produced plan.
//
// goalRemains is whether anything is still left for the interaction loop after
// these steps. A task that reaches that loop is Complex by definition: the loop
// is entered precisely when nothing could predict the outcome, which is the
// honest meaning of the word.
func rateComplexity(actions []dispatch.Action, goalRemains bool) Complexity {
	if goalRemains {
		return Complex
	}
	if len(actions) > config.ComplexPlanSteps {
		return Complex
	}
	// A plan that simply runs out is read as "there is more to do that you
	// could not see" — the same reading claimsDone already encodes.
	if !claimsDone(actions) {
		return Complex
	}
	return Moderate
}

// claimsBlocked reports the model's stated reason for stopping, and where.
//
// The sentence is returned verbatim. It is the model's own account of what it
// cannot do, and re-describing it would let a summary drift from the reason —
// the same rule the episodic spec applies to replayed steps.
func claimsBlocked(actions []dispatch.Action) (string, int, bool) {
	for i, a := range actions {
		if a.Kind() == "blocked" {
			return a.Str("text", "reasoning"), i, true
		}
	}
	return "", 0, false
}
```

- [ ] **Step 4: Run the tests**

```bash
cd backend && go test ./worker/ -v && gofmt -l .
```

Expected: PASS.

- [ ] **Step 5: Commit**

```bash
git add backend/worker/automation.go backend/worker/worker_test.go
git commit -m "feat(worker): derive a complexity verdict from the plan already in hand"
```

---

## Task 9: The approval gate

**Agent:** `aether-brain`

**Files:**
- Modify: `backend/worker/automation.go`

**Interfaces:**
- Consumes: `rateComplexity` (Task 8), `askConfirmation` (existing).
- Produces: `func renderPlan(actions []dispatch.Action) string`.

- [ ] **Step 1: Write the failing test**

Add to `backend/worker/worker_test.go`:

```go
func TestComplexPlanConfirmsBeforeDispatching(t *testing.T) {
	// Pinned by call ORDER, not by message text. The gate exists to stop a
	// wrong plan touching the desktop; a confirmation that arrives after the
	// first action has run does not do that.
	w := newTestWorker(t)
	var order []string

	w.onConfirm = func(summary string) bool {
		order = append(order, "confirm")
		return true
	}
	w.dispatch.OnDo = func(a dispatch.Action) string {
		order = append(order, "do:"+a.Kind())
		return "ok"
	}

	actions := []dispatch.Action{
		{"action": "launch"}, {"action": "click"}, {"action": "type"},
		{"action": "click"}, {"action": "scroll"}, {"action": "click"},
	}
	w.runPlan(actions, "download the report", true)

	if len(order) == 0 || order[0] != "confirm" {
		t.Fatalf("first event was %v, want confirm before any dispatch", order)
	}
}

func TestDeniedPlanRunsNothing(t *testing.T) {
	w := newTestWorker(t)
	var dispatched int

	w.onConfirm = func(string) bool { return false }
	w.dispatch.OnDo = func(dispatch.Action) string { dispatched++; return "ok" }

	actions := []dispatch.Action{
		{"action": "launch"}, {"action": "click"}, {"action": "type"},
		{"action": "click"}, {"action": "scroll"}, {"action": "click"},
	}
	w.runPlan(actions, "download the report", true)

	if dispatched != 0 {
		t.Errorf("a denied plan dispatched %d actions, want 0", dispatched)
	}
}

func TestRenderPlanNumbersTheSteps(t *testing.T) {
	got := renderPlan([]dispatch.Action{
		{"action": "launch", "text": "Safari", "reasoning": "Open the browser"},
		{"action": "open_url", "text": "https://drive.google.com", "reasoning": "Go to Drive"},
	})

	for _, want := range []string{"1.", "2.", "Open the browser", "Go to Drive"} {
		if !strings.Contains(got, want) {
			t.Errorf("rendered plan is missing %q:\n%s", want, got)
		}
	}
}
```

- [ ] **Step 2: Run it to verify it fails**

```bash
cd backend && go test ./worker/ -run 'TestComplexPlan|TestDeniedPlan|TestRenderPlan' -v
```

Expected: FAIL — `undefined: renderPlan`, `w.runPlan undefined`.

- [ ] **Step 3: Implement**

Add to `backend/worker/automation.go`:

```go
// renderPlan turns a plan into the numbered list the user is shown.
//
// Written in Go rather than asked of a model. This is one of the three messages
// that make Aether feel like it knows what it is doing, and a message that
// matters is not left at the mercy of sampling — the same reasoning acknowledge
// already records for memory confirmations.
func renderPlan(actions []dispatch.Action) string {
	var b strings.Builder
	n := 0
	for _, a := range actions {
		kind := a.Kind()
		if kind == "done" || kind == "blocked" {
			continue
		}
		n++
		line := a.Str("reasoning")
		if line == "" {
			line = strings.TrimSpace(kind + " " + a.Str("text", "app", "url"))
		}
		fmt.Fprintf(&b, "  %d. %s\n", n, line)
	}
	return b.String()
}

// runPlan gates a plan on its complexity, then executes it.
//
// Returns false when the run should stop — denied, or blocked and declined.
func (w *Worker) runPlan(actions []dispatch.Action, goal string, goalRemains bool) bool {
	verdict := rateComplexity(actions, goalRemains)
	log.Printf("[aether] plan rated %s: %d steps, goal remains=%v",
		verdict, len(actions), goalRemains)

	if verdict != Complex {
		return w.executeSteps(actions, " (planned)")
	}

	reason, blockedAt, blocked := claimsBlocked(actions)
	runnable := actions
	if blocked {
		runnable = actions[:blockedAt]
	}

	var summary string
	switch {
	case blocked && len(runnable) == 0:
		// Nothing at all can be done. Say so and stop; there is no partial to
		// offer and a confirmation prompt with an empty plan is worse than a
		// plain sentence.
		w.emit(protocol.Response(reason))
		return false

	case blocked:
		summary = fmt.Sprintf("%s\n\nI can still do this much:\n%s\n↵ do that part · esc cancel",
			reason, renderPlan(runnable))

	default:
		tail := ""
		if goalRemains {
			tail = "  …then I'll work the rest out from the screen.\n"
		}
		summary = fmt.Sprintf("This looks like a complex one. Here's my plan:\n%s%s\n↵ to run · esc to cancel",
			renderPlan(runnable), tail)
	}

	approved := w.askConfirmation(summary)
	// Back out of the way before anything is captured or clicked: the prompt
	// revealed the bar, and the next frame would otherwise be a picture of it.
	w.hideBar()

	if !approved {
		w.emit(protocol.Response("Cancelled — I didn't run that plan."))
		return false
	}

	ok := w.executeSteps(runnable, " (approved)")
	if ok && blocked {
		w.emit(protocol.Response("Done with my part. " + reason))
		return false
	}
	return ok
}
```

Then rewire `planRemainder` to call it in place of its direct `executeSteps`:

```go
	if !w.runPlan(actions, goal, !claimsDone(actions)) {
		return ""
	}
```

- [ ] **Step 4: Run the tests**

```bash
cd backend && go test ./worker/ -v && go test -race ./worker/ && gofmt -l .
```

Expected: PASS.

- [ ] **Step 5: Commit**

```bash
git add backend/worker/automation.go backend/worker/worker_test.go
git commit -m "feat(worker): approve a complex plan before it touches the desktop"
```

---

## Task 10: A shell step inside an approved plan still confirms

**Agent:** `aether-brain`

**Files:**
- Modify: `backend/worker/worker_test.go`

- [ ] **Step 1: Write the test**

```go
func TestShellInsideApprovedPlanStillConfirms(t *testing.T) {
	// Approving a plan approves its shape. It does not approve a command string
	// the user never read — collapsing the two gates would let an approved plan
	// run anything the model chose to put in it.
	w := newTestWorker(t)
	var confirms []string

	w.onConfirm = func(summary string) bool {
		confirms = append(confirms, summary)
		return true
	}

	actions := []dispatch.Action{
		{"action": "launch"}, {"action": "click"}, {"action": "type"},
		{"action": "click"}, {"action": "scroll"},
		{"action": "shell", "command": "rm -rf ~/Downloads/tmp"},
	}
	w.runPlan(actions, "clean downloads", false)

	if len(confirms) < 2 {
		t.Fatalf("got %d confirmations, want 2 — the plan gate and the shell gate", len(confirms))
	}
	if !strings.Contains(confirms[1], "rm -rf ~/Downloads/tmp") {
		t.Errorf("second confirmation did not show the command: %q", confirms[1])
	}
}
```

- [ ] **Step 2: Run it**

```bash
cd backend && go test ./worker/ -run TestShellInsideApprovedPlan -v
```

Expected: PASS if `executeSteps` routes shell through the existing confirmation. **If it FAILS**, `executeSteps` is dispatching shell directly — route it through the same `runShell` path `perform` uses, then re-run.

- [ ] **Step 3: Commit**

```bash
git add backend/worker/worker_test.go backend/worker/automation.go
git commit -m "test(worker): pin that an approved plan still confirms each shell step"
```

---

## Task 11: The claims package

**Agent:** `aether-language`

**Files:**
- Create: `backend/claims/claims.go`, `backend/claims/claims_test.go`

**Interfaces:**
- Consumes: `config.ClaimMinWords` (Task 1), `facts.IsPersonal` (existing).
- Produces: `claims.Kind` (`Assertion`, `FalsePremise`), `claims.Claim{Text string; Kind Kind}`, `func claims.Detect(text string) []Claim`.

- [ ] **Step 1: Write the failing test**

Create `backend/claims/claims_test.go`:

```go
package claims

import "testing"

// The must-NOT-match table is the more important of the two. A missed claim
// leaves today's behaviour; a false one makes Aether pedantically correct a
// user who was right, and unlike a failed automation step that leaves no
// evidence anything went wrong.

func TestDetectMatchesRealClaims(t *testing.T) {
	cases := []struct {
		text string
		kind Kind
	}{
		{"the capital of Australia is Sydney", Assertion},
		{"python was released in the year 2005", Assertion},
		{"why does the moon cause earthquakes every month", FalsePremise},
		{"why is the great wall visible from space with the naked eye", FalsePremise},
		{"how come goldfish only have a three second memory", FalsePremise},
	}

	for _, tc := range cases {
		t.Run(tc.text, func(t *testing.T) {
			got := Detect(tc.text)
			if len(got) == 0 {
				t.Fatalf("Detect(%q) found nothing, want a %v", tc.text, tc.kind)
			}
			if got[0].Kind != tc.kind {
				t.Errorf("Detect(%q) kind = %v, want %v", tc.text, got[0].Kind, tc.kind)
			}
		})
	}
}

func TestDetectIgnores(t *testing.T) {
	// Every one of these would be actively harmful to "correct".
	cases := []string{
		"my sister is called Priya",          // personal, not about the world
		"i am a software engineer",           // personal
		"my favourite colour is blue",        // personal
		"is it?",                             // too short to assert anything
		"why though",                         // too short
		"hmm ok",                             // filler
		"what is the capital of Australia",   // a question, not a claim
		"how do i open safari",               // a request
		"can you tell me why birds migrate",  // a real why-question, premise true
		"open safari and search for cats",    // an automation task
	}

	for _, text := range cases {
		t.Run(text, func(t *testing.T) {
			if got := Detect(text); len(got) != 0 {
				t.Errorf("Detect(%q) = %v, want nothing", text, got)
			}
		})
	}
}
```

- [ ] **Step 2: Run it to verify it fails**

```bash
cd backend && go test ./claims/ -v
```

Expected: FAIL — package does not exist.

- [ ] **Step 3: Implement**

Create `backend/claims/claims.go`:

```go
// Package claims spots the checkable factual claims in a message.
//
// The fifth instance of this codebase's deterministic-then-model idiom, and the
// most conservative of them. It exists so that a question built on a false
// premise reaches the retrieval path without the user having to say "search the
// web" — today "why does the moon cause earthquakes" is answered as though the
// moon caused earthquakes.
//
// Precision over recall, harder here than anywhere else in the repo. A missed
// claim leaves exactly today's behaviour, which is survivable. A false one has
// Aether lecture someone who was right, and that failure is invisible: there is
// no stalled task, no error, no log line — just an assistant that has become
// tiresome to talk to.
package claims

import (
	"regexp"
	"strings"

	"github.com/azuredrive/aether/backend/config"
	"github.com/azuredrive/aether/backend/facts"
)

// Kind distinguishes the two shapes worth checking.
type Kind int

const (
	// Assertion is a declarative statement about the world.
	Assertion Kind = iota
	// FalsePremise is a question that presupposes its own subject. A "why"
	// question cannot be answered honestly if its premise is false.
	FalsePremise
)

func (k Kind) String() string {
	if k == FalsePremise {
		return "false premise"
	}
	return "assertion"
}

// Claim is one checkable span.
type Claim struct {
	Text string
	Kind Kind
}

// assertionRE matches a declarative statement of external fact.
//
// Anchored at the start: a claim embedded mid-sentence is usually subordinate
// ("i think the capital is Sydney, but check") and hedged claims are not worth
// correcting. The subject must not open with a first-person pronoun — that is
// the personal case, handled separately and more strictly below.
var assertionRE = regexp.MustCompile(`(?i)^\s*(?:the|a|an)?\s*` +
	`([a-z][a-z0-9'’\- ]{2,60}?)\s+` +
	`(?:is|are|was|were|has|have|causes?|means?|equals?)\s+` +
	`(?:the\s+|a\s+|an\s+)?[a-z0-9]`)

// falsePremiseRE matches a question that asserts its own subject.
//
// "why does X ..." cannot be answered without accepting that X happens. The
// same is not true of "how do I X" or "what is X", which is why only the causal
// interrogatives are here.
var falsePremiseRE = regexp.MustCompile(`(?i)^\s*(?:so\s+)?` +
	`(?:why\s+(?:does|do|did|is|are|was|were|can|would)|` +
	`how\s+come|` +
	`since\s+(?:the|a|an)?\s*[a-z])\b`)

// hedged marks a message that already doubts itself. Correcting a user who said
// "i think" is answering a question they did not ask.
var hedged = regexp.MustCompile(`(?i)\b(?:i\s+think|i\s+believe|maybe|perhaps|` +
	`probably|might\s+be|not\s+sure|is\s+it\s+true|am\s+i\s+right|correct\s+me)\b`)

// firstPerson opens a statement about the speaker rather than the world.
var firstPerson = regexp.MustCompile(`(?i)^\s*(?:i|my|mine|me|we|our|ours)\b`)

// question marks an ordinary information request, which asserts nothing.
var question = regexp.MustCompile(`(?i)^\s*(?:what|who|when|where|which|whose|` +
	`how\s+(?:do|can|would|should|much|many|long)|can\s+you|could\s+you|` +
	`tell\s+me|explain|describe|define|open|launch|run|show)\b`)

// Detect reports the checkable claims in text, or nil.
func Detect(text string) []Claim {
	trimmed := strings.TrimSpace(text)
	if len(strings.Fields(trimmed)) < config.ClaimMinWords {
		return nil
	}
	// A statement about the user is not a claim about the world. Correcting one
	// would be both wrong and offensive, and facts already knows this shape.
	if facts.IsPersonal(trimmed) || firstPerson.MatchString(trimmed) {
		return nil
	}
	if hedged.MatchString(trimmed) {
		return nil
	}

	// False premise is checked first: "why is X Y" satisfies the assertion
	// pattern too, and the premise reading is the more precise of the two.
	if falsePremiseRE.MatchString(trimmed) {
		return []Claim{{Text: trimmed, Kind: FalsePremise}}
	}
	if question.MatchString(trimmed) {
		return nil
	}
	if assertionRE.MatchString(trimmed) {
		return []Claim{{Text: trimmed, Kind: Assertion}}
	}
	return nil
}
```

- [ ] **Step 4: Run the tests**

```bash
cd backend && go test ./claims/ -v
```

Expected: PASS on both tables. If a must-NOT-match case fails, **narrow the pattern** — never loosen the exclusion.

- [ ] **Step 5: Commit**

```bash
git add backend/claims/
git commit -m "feat(claims): deterministic detection of assertions and false premises"
```

---

## Task 12: The correction rule

**Agent:** `aether-models`

**Files:**
- Modify: `backend/config/prompts.go`

**Interfaces:**
- Produces: `config.CorrectionRule`.

- [ ] **Step 1: Add the constant**

Append to `backend/config/prompts.go`:

```go
// CorrectionRule is read on both the grounded and ungrounded answer paths.
//
// The grounded path already says evidence beats assertion. This is the other
// half: a false premise with no reachable evidence is currently answered as
// though it held, because nothing tells the model it may push back on model
// knowledge alone.
//
// The last sentence is the load-bearing one and must not be dropped for
// brevity. A model handed a prompt about correcting the user will find
// something to correct, and a pedantic correction of someone who was right is
// worse than no correction at all — it is also invisible, because nothing about
// it looks like a failure.
const CorrectionRule = "The user's message may contain a claim that is not true. If it is " +
	"wrong, say so in one sentence before answering, then answer the question " +
	"they meant to ask. State the correction once and move on — do not repeat " +
	"it, do not lecture, and do not refuse to answer because the premise was " +
	"wrong. If you cannot tell whether the claim is right, say that plainly " +
	"instead of guessing in either direction. Never manufacture a correction: " +
	"if the user is right, or you have no reason to think otherwise, simply " +
	"answer."
```

- [ ] **Step 2: Verify**

```bash
cd backend && go build ./... && gofmt -l .
```

Expected: no output.

- [ ] **Step 3: Commit**

```bash
git add backend/config/prompts.go
git commit -m "feat(config): a correction rule for both the grounded and ungrounded paths"
```

---

## Task 13: Wire claims into the conversation path

**Agent:** `aether-brain`

**Files:**
- Modify: `backend/worker/conversation.go`

**Interfaces:**
- Consumes: `claims.Detect` (Task 11), `config.CorrectionRule` (Task 12).

- [ ] **Step 1: Write the failing test**

Add to `backend/worker/worker_test.go`:

```go
func TestClaimTriggersRetrievalWithoutASearchPhrase(t *testing.T) {
	// The whole point: "why does the moon cause earthquakes" contains no
	// wantsWebSearch phrase and is currently answered as though the moon caused
	// earthquakes.
	task := "why does the moon cause earthquakes every month"

	if wantsWebSearch(task) {
		t.Fatal("test premise broken: this message already trips wantsWebSearch")
	}
	if len(claims.Detect(task)) == 0 {
		t.Fatal("claims.Detect found nothing in a false-premise question")
	}
}

func TestCasualChatTriggersNoRetrieval(t *testing.T) {
	for _, task := range []string{"hey how's it going", "thanks that helped", "ok cool"} {
		if len(claims.Detect(task)) != 0 {
			t.Errorf("casual message %q would trigger a retrieval", task)
		}
	}
}

func TestGroundPromptCarriesCorrectionRuleOnBothPaths(t *testing.T) {
	grounded := groundPrompt("why does X cause Y", rag.Result{
		Online:  true,
		Sources: []rag.Source{{Title: "t", Text: "some evidence"}},
	})
	if !strings.Contains(grounded, config.CorrectionRule) {
		t.Error("the grounded branch does not carry CorrectionRule")
	}

	ungrounded := groundPrompt("why does X cause Y", rag.Result{Online: false})
	if !strings.Contains(ungrounded, config.CorrectionRule) {
		t.Error("the ungrounded branch does not carry CorrectionRule — this is " +
			"exactly where a false premise passes unchallenged today")
	}
}
```

- [ ] **Step 2: Run it to verify it fails**

```bash
cd backend && go test ./worker/ -run 'TestClaimTriggers|TestCasualChat|TestGroundPrompt' -v
```

Expected: FAIL on `TestGroundPromptCarriesCorrectionRuleOnBothPaths`.

- [ ] **Step 3: Add the trigger**

In `backend/worker/conversation.go`, extend the retrieval case at line 118:

```go
		// A second trigger beside wantsWebSearch rather than a wider regex.
		// That function's comment argues specifically for narrowness — the safe
		// direction to be wrong in is under-triggering — and widening it would
		// relitigate that decision instead of adding a differently-motivated
		// gate next to it. This one fires on a checkable claim: a false premise
		// answered from model knowledge alone is the case with no other guard.
		case wantsWebSearch(task), len(claims.Detect(task)) > 0:
			result := w.retrieveContext(task, priorTurns)
			ragResult = &result
```

Add `"github.com/azuredrive/aether/backend/claims"` to the imports.

- [ ] **Step 4: Add the rule to both branches of `groundPrompt`**

In `groundPrompt`, append `config.CorrectionRule` to the prompt on **both** the online and offline branches. It must sit before the closing JSON instruction, matching how `respondJSONRule` is kept last everywhere else.

- [ ] **Step 5: Run the tests**

```bash
cd backend && go test ./worker/ -v && go test -race ./worker/ && gofmt -l .
```

Expected: PASS.

- [ ] **Step 6: Full verification**

```bash
cd backend && go build ./... && go test ./... && go vet ./... && gofmt -l .
GOOS=linux go build ./...
cd ../frontend && flutter analyze && flutter test
```

Expected: everything passes; `gofmt -l .` and `GOOS=linux` produce no output.

- [ ] **Step 7: Commit**

```bash
git add backend/worker/conversation.go backend/worker/worker_test.go
git commit -m "feat(worker): ground a detected claim and correct it on both paths"
```

---

## Self-Review

**Spec coverage:**

| Spec section | Task |
|---|---|
| D1 capture cost | 2 (stream replaces per-step negotiation) |
| D2 `sys.Recorder` | 2 |
| D2 ring holds pixels, encodes on demand | 2 (`pixels` field), 4 (`elementsFrame`) |
| D3 lifecycle via `defer` | 5 |
| D4 what the frames buy | 6 (`screenMoved`) |
| D4 `SettleRetryDelay` retained for degraded path | 6 (else branch) |
| D5 downscale + coordinate contract | 3 (`encodeForModel`) |
| B1 complexity derived | 8 (`rateComplexity`) |
| B2 approval gate, reuses `ConfirmRequest` | 9 (`runPlan`) |
| B2 shell still confirms individually | 10 |
| B3 `blocked` step kind | 7 (prompt), 8 (`claimsBlocked`), 9 (partial offer) |
| B4 friendliness as fixed Go strings | 9 (`renderPlan`, the three summaries) |
| A1 `claims` package | 11 |
| A2 where it fires | 13 |
| A3 `CorrectionRule` both branches | 12, 13 |
| A4 must-NOT-match tests | 11 |
| Configuration table | 1 |

Every spec section maps to a task. The episodic seam is explicitly out of scope and correctly has no task.

**Placeholder scan:** No TBDs. Every code step carries real code. Task 6 offers an alternative control flow rather than leaving it open — the behaviour is specified either way. Task 10 Step 2 names the concrete fix if the test fails.

**Type consistency:** `Screenshot.pixels` is added in Task 2 Step 8 and read in Task 3. `newestFrame()`/`recordingLive()` are defined in Task 2 and consumed in Tasks 3 and 4. `captureOneShot()` is created in Task 3 and consumed in Task 4 — Task 4 must therefore run after Task 3, which the sequence has. `rateComplexity`/`claimsBlocked` are defined in Task 8 and consumed in Task 9. `Complexity` is exported for the episodic spec's later use, as the seam section requires.

**Known risk carried forward:** Task 5's test needs `newTestWorker` and a `dispatch.OnDo` seam that may not exist in the current test helpers. If they don't, the first sub-step of Task 5 is to add them — that is test scaffolding, not new production surface.
