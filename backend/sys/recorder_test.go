package sys

import (
	"testing"

	"github.com/azuredrive/aether/backend/config"
)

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

// solidFrame builds a frame of one grey level, reduced the way a streamed frame is.
func solidFrame(w, h int, level byte) Screenshot {
	pix := make([]byte, w*h*4)
	for i := range pix {
		pix[i] = level // alpha included; the reduction reads only RGB
	}
	return Screenshot{
		Width:  w,
		Height: h,
		Scale:  1,
		pixels: pix,
		thumb:  thumbnail(pix, w, h),
	}
}

// paintRect fills a rectangle and recomputes the frame's reduction.
func paintRect(s *Screenshot, x, y, w, h int, level byte) {
	for py := y; py < y+h && py < s.Height; py++ {
		for px := x; px < x+w && px < s.Width; px++ {
			i := (py*s.Width + px) * 4
			s.pixels[i], s.pixels[i+1], s.pixels[i+2] = level, level, level
		}
	}
	s.thumb = thumbnail(s.pixels, s.Width, s.Height)
}

func TestThumbnailIgnoresPointNoiseButSeesRealChange(t *testing.T) {
	// The whole reason this is a thumbnail and not a hash. A caret blinking and
	// a clock ticking must NOT read as movement, or the stall budget never fires
	// and a dead control burns all forty vision steps.
	base := solidFrame(200, 200, 0x80)

	caret := solidFrame(200, 200, 0x80)
	paintRect(&caret, 10, 10, 2, 16, 0x00) // a text cursor
	if FrameMoved(base, caret) {
		t.Errorf("a blinking caret read as screen movement (diff %d, threshold %d)",
			thumbDiff(base.thumb, caret.thumb), config.PerceptionChangeThreshold)
	}

	clock := solidFrame(200, 200, 0x80)
	paintRect(&clock, 160, 0, 34, 11, 0x10) // the menu-bar clock ticking over
	if FrameMoved(base, clock) {
		t.Errorf("the menu-bar clock read as screen movement (diff %d, threshold %d)",
			thumbDiff(base.thumb, clock.thumb), config.PerceptionChangeThreshold)
	}

	menu := solidFrame(200, 200, 0x80)
	paintRect(&menu, 0, 0, 120, 160, 0x20) // a menu opening
	if !FrameMoved(base, menu) {
		t.Errorf("a menu opening did not read as screen movement (diff %d, threshold %d)",
			thumbDiff(base.thumb, menu.thumb), config.PerceptionChangeThreshold)
	}
}

func TestThumbnailSurvivesAnEmptyOrShortBuffer(t *testing.T) {
	// The poll loop reduces whatever C hands back. A frame that arrived short
	// must produce a zero reduction, not an out-of-range panic that takes down
	// the goroutine watching for a stall.
	if got := thumbnail(nil, 0, 0); got != ([thumbSize * thumbSize]byte{}) {
		t.Error("an empty buffer produced a non-zero reduction")
	}
	if got := thumbnail(make([]byte, 16), 100, 100); got != ([thumbSize * thumbSize]byte{}) {
		t.Error("a short buffer produced a non-zero reduction")
	}
}
