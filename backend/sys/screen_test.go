//go:build darwin

package sys

import (
	"image"
	"testing"

	"github.com/azuredrive/aether/backend/config"
)

func TestPixelsAreConvertedToPointsBeforeClicking(t *testing.T) {
	// The bug this exists to prevent: a model reads the image in pixels and
	// answers in pixels; the click is posted in points. On a 2x display,
	// dispatching unchanged puts every click at twice the intended offset.
	retina := Screenshot{Width: 2880, Height: 1800, Scale: 2.0}
	if x, y := retina.ToLogical(1440, 900); x != 720 || y != 450 {
		t.Errorf("ToLogical(1440,900) = (%d,%d), want (720,450)", x, y)
	}
	ordinary := Screenshot{Width: 1440, Height: 900, Scale: 1.0}
	if x, y := ordinary.ToLogical(720, 450); x != 720 || y != 450 {
		t.Errorf("scale 1 should be the identity, got (%d,%d)", x, y)
	}
	// A zero scale would divide by zero; an unmeasured capture must degrade to
	// the identity rather than panic mid-task.
	if x, y := (Screenshot{}).ToLogical(10, 20); x != 10 || y != 20 {
		t.Errorf("zero scale = (%d,%d), want the identity", x, y)
	}
}

func TestCaptureProducesAUsableImageOrSaysWhy(t *testing.T) {
	shot, err := CaptureScreen()
	if err != nil {
		// Screen Recording refused is a legitimate outcome on a fresh machine;
		// what matters is that it is reported rather than returning a blank
		// image the vision loop would reason about as if it were the desktop.
		if err != ErrCaptureRefused {
			t.Fatalf("unexpected error: %v", err)
		}
		t.Skip("screen recording not granted to the test binary")
	}
	if shot.Width == 0 || shot.Height == 0 || shot.Base64 == "" {
		t.Fatalf("capture succeeded but is empty: %dx%d, %d b64 chars",
			shot.Width, shot.Height, len(shot.Base64))
	}
	// Scale is encoded pixels per logical point, not captured pixels per point,
	// so it is legitimately below 1 once a wide display has been scaled down for
	// the model. What must hold is that the image's far corner still maps to the
	// display's far corner.
	if shot.Width > config.VisionImageMaxWidth {
		t.Errorf("encoded width %d exceeds the cap %d", shot.Width, config.VisionImageMaxWidth)
	}
	if x, y := shot.ToLogical(float64(shot.Width), float64(shot.Height)); x <= 0 || y <= 0 {
		t.Errorf("far corner maps to (%d, %d); scale %.3f cannot be right", x, y, shot.Scale)
	}
	// PNG magic, base64-encoded, starts "iVBORw0KGgo".
	if len(shot.Base64) < 16 || shot.Base64[:11] != "iVBORw0KGgo" {
		t.Errorf("payload is not a PNG: %.16s", shot.Base64)
	}
}

// The coordinate contract is the thing worth pinning here. toLogicalCoords maps
// the model's normalised grid through Width/Height and then divides by Scale,
// so downscaling the encoded image without moving Scale with it puts every
// model-derived click at a fraction of its intended offset.

func TestEncodeForModelKeepsCornerMapping(t *testing.T) {
	cases := []struct {
		name         string
		pxW, pxH     int
		backingScale float64
		wantLogicalW int
	}{
		{"1x display", 1440, 900, 1.0, 1440},
		{"2x retina", 2880, 1800, 2.0, 1440},
		{"2x, already narrow", 2000, 1200, 2.0, 1000},
		{"under the cap, untouched", 1000, 800, 1.0, 1000},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			img := image.NewRGBA(image.Rect(0, 0, tc.pxW, tc.pxH))
			shot, err := encodeForModel(img, tc.pxW, tc.pxH, tc.backingScale)
			if err != nil {
				t.Fatalf("encodeForModel: %v", err)
			}

			if shot.Width > config.VisionImageMaxWidth {
				t.Errorf("encoded width %d exceeds the cap %d",
					shot.Width, config.VisionImageMaxWidth)
			}

			// The far corner of the encoded image must land on the far corner
			// of the logical display, whatever the scaling did.
			gotX, gotY := shot.ToLogical(float64(shot.Width), float64(shot.Height))
			if gotX != tc.wantLogicalW {
				t.Errorf("far corner maps to x=%d, want %d (encoded %dx%d, scale %.3f)",
					gotX, tc.wantLogicalW, shot.Width, shot.Height, shot.Scale)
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

func TestDownscaleAveragesRatherThanDropsRows(t *testing.T) {
	// Nearest-neighbour would return one of the two source rows verbatim. On a
	// text-heavy screen that is exactly the detail the model is being asked to
	// read, so the box average is the behaviour, not an implementation detail.
	src := image.NewRGBA(image.Rect(0, 0, 2, 2))
	for _, p := range []struct {
		x, y int
		v    uint8
	}{{0, 0, 0}, {1, 0, 0}, {0, 1, 200}, {1, 1, 200}} {
		i := src.PixOffset(p.x, p.y)
		src.Pix[i], src.Pix[i+1], src.Pix[i+2], src.Pix[i+3] = p.v, p.v, p.v, 0xFF
	}

	got := downscale(src, 1, 1).Pix[0]
	if got != 100 {
		t.Errorf("2x2 halved to %d, want 100 — a dropped row, not an average", got)
	}
}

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
	// The other half of the bargain. Ring frames no longer carry labels — the
	// poll loop stopped running OCR — so whoever reads one has to detect them.
	// Returning an empty list here would leave the planner blind rather than
	// slow, which is the worse of the two failures.
	if len(shot.Elements) == 0 {
		t.Error("a frame came back with no labels at all; the reader is not detecting them")
	}
}
