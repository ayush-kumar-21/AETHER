package sys

import (
	"sync"

	"github.com/azuredrive/aether/backend/config"
)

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

// thumbSize is the edge of the perceptual reduction used for change detection.
const thumbSize = 32

// thumbSamples caps how many pixels each cell averages, per edge.
//
// Reading every pixel measured 13ms on a 3456×2234 display — most of the poll
// tick's whole budget, for a 30MB scan that answers a yes/no question. Striding
// makes the cost 32×32×8×8 samples whatever the display's resolution is.
//
// Still an average over the cell, not a point sample: a point sample would let a
// one-pixel caret land on the sample and swing a whole cell, which is the noise
// this is built to ignore. At 64 samples a cell, that same caret pixel moves the
// cell by about two levels and vanishes in the mean.
const thumbSamples = 8

// thumbnail reduces a frame to a 32×32 grayscale block.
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
		stepY := (y1 - y0) / thumbSamples
		if stepY < 1 {
			stepY = 1
		}

		for tx := 0; tx < thumbSize; tx++ {
			x0, x1 := tx*w/thumbSize, (tx+1)*w/thumbSize
			if x1 <= x0 {
				x1 = x0 + 1
			}
			stepX := (x1 - x0) / thumbSamples
			if stepX < 1 {
				stepX = 1
			}

			var sum, n uint64
			for y := y0; y < y1 && y < h; y += stepY {
				for x := x0; x < x1 && x < w; x += stepX {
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
//
// Deliberately tolerant. An exact comparison would call every frame different
// forever — a caret blinks, the clock ticks, a progress figure counts — so the
// stall budget would never fire and a run clicking a dead control would end only
// by exhausting all forty vision steps.
func FrameMoved(a, b Screenshot) bool {
	return thumbDiff(a.thumb, b.thumb) >= config.PerceptionChangeThreshold
}
