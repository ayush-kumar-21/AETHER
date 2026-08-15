//go:build !darwin

package sys

import "errors"

type Screenshot struct {
	Base64   string
	Width    int
	Height   int
	Scale    float64
	Elements []UIElement

	// pixels and thumb keep both platforms' Screenshot identical so the ring and
	// its change detection compile here too. Nothing on this platform ever fills
	// them.
	pixels []byte
	thumb  [thumbSize * thumbSize]byte
}

func (s Screenshot) ToLogical(x, y float64) (int, int) {
	if s.Scale == 0 {
		return int(x), int(y)
	}
	return int(x / s.Scale), int(y / s.Scale)
}

var ErrCaptureRefused = errors.New("screen capture is macOS-only")

func CaptureScreen() (Screenshot, error) { return Screenshot{}, ErrCaptureRefused }

// There is no capture to read labels off either, so this reports nothing found
// rather than an empty frame a caller might mistake for a blank desktop.
func elementsFrame() (Screenshot, bool) { return Screenshot{}, false }
