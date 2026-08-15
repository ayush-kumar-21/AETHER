//go:build darwin

package sys

/*
#cgo LDFLAGS: -framework AppKit -framework CoreGraphics -framework ScreenCaptureKit
#include <stdlib.h>
#include "screen_darwin.h"
*/
import "C"

import (
	"bytes"
	"encoding/base64"
	"errors"
	"image"
	"image/png"
	"log"
	"unsafe"

	"github.com/azuredrive/aether/backend/config"
)

// Screenshot is a capture held in memory, with the geometry needed to click it.
//
// Scale is captured pixels per logical point. It is 1.0 on an ordinary display
// and the two spaces are easy to conflate *because* they agree there — but a
// model reading this image answers in pixels while the cursor is moved in
// points. On a 2x display, posting the model's coordinates unchanged puts
// every click at twice the intended offset, which lands off screen far more
// often than it lands on the wrong button.
type Screenshot struct {
	// PNG, base64-encoded, ready to hand to a vision model.
	Base64 string
	Width  int // captured image, pixels
	Height int // captured image, pixels
	Scale  float64

	// Elements is every legible label in this exact frame, in logical points.
	//
	// Part of the capture rather than a separate query on purpose. The old
	// accessibility path asked System Events a question of its own, which meant
	// the image the model looked at and the coordinates it was given came from
	// two different moments — and a menu that opened in between put a click
	// where the button used to be. Read off the same pixels, they cannot
	// disagree.
	Elements []UIElement

	// pixels is the raw RGBA buffer, retained so a ring frame can be encoded
	// on demand rather than at the stream's frame rate. Unexported: nothing
	// outside this package has any business holding a display's pixels.
	pixels []byte

	// thumb is the perceptual reduction used to tell whether the screen moved.
	// Computed once when the frame is taken, because the stall check compares
	// every retained frame against the last state on every step.
	thumb [thumbSize * thumbSize]byte
}

// ToLogical converts a coordinate read off this image into a clickable point.
func (s Screenshot) ToLogical(x, y float64) (int, int) {
	if s.Scale == 0 {
		return int(x), int(y)
	}
	return int(x / s.Scale), int(y / s.Scale)
}

// ErrCaptureRefused is returned when the display cannot be read.
//
// Almost always Screen Recording permission: the call returns nothing rather
// than failing, so without this the vision loop would silently reason about a
// blank screen.
var ErrCaptureRefused = errors.New(
	"could not capture the screen. Aether needs Screen Recording permission — " +
		"System Settings › Privacy & Security › Screen Recording")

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
		// runs once per vision step, where a few hundred ms of Vision-framework
		// work is affordable against a cloud round trip. Running it per polled
		// frame instead saturated a core for the whole task.
		//
		// Detected on the full-resolution buffer and already in logical points,
		// so the elements survive the downscale untouched.
		encoded.Elements = detectTextGo(shot.pixels, shot.Width, shot.Height, shot.Scale)
		return encoded, nil
	}
	return captureOneShot()
}

// elementsFrame returns a frame carrying labels but no encoded image.
//
// The path for a caller that wants to know what is on screen without wanting a
// picture of it. Detection still has to run — the ring holds raw pixels and
// nothing else — but the PNG and the base64 do not.
func elementsFrame() (Screenshot, bool) {
	if shot, ok := newestFrame(); ok && len(shot.pixels) > 0 {
		shot.Elements = detectTextGo(shot.pixels, shot.Width, shot.Height, shot.Scale)
		return shot, true
	}

	shot, err := grabOneShot()
	if err != nil {
		log.Printf("[aether] could not read the screen: %v", err)
		return Screenshot{}, false
	}
	return shot, true
}

// captureOneShot is the original per-call capture, used when no stream is live.
func captureOneShot() (Screenshot, error) {
	raw, err := grabOneShot()
	if err != nil {
		return Screenshot{}, err
	}

	img := &image.RGBA{
		Pix:    raw.pixels,
		Stride: raw.Width * 4,
		Rect:   image.Rect(0, 0, raw.Width, raw.Height),
	}
	shot, err := encodeForModel(img, raw.Width, raw.Height, raw.Scale)
	if err != nil {
		return Screenshot{}, err
	}
	shot.Elements = raw.Elements
	return shot, nil
}

// grabOneShot copies the primary display into Go memory and reads its labels.
//
// Split out from the encode so that a caller wanting only the labels can have
// them without paying for a PNG it will discard.
func grabOneShot() (Screenshot, error) {
	var pxW, pxH, ptW, ptH C.int
	buf := C.aether_capture_screen(&pxW, &pxH, &ptW, &ptH)
	if buf == nil {
		return Screenshot{}, ErrCaptureRefused
	}
	defer C.free(unsafe.Pointer(buf))

	w, h := int(pxW), int(pxH)

	// Measured rather than assumed. Whether pixels and points differ depends
	// on the display and the OS, so reading it back off the capture just taken
	// is the only answer that stays correct when either changes.
	scale := 1.0
	if ptW > 0 {
		scale = float64(w) / float64(int(ptW))
	}

	// Read the labels straight out of the C buffer, before it is freed and
	// before anything is copied or encoded. This is the whole reason the
	// element list lives on the screenshot: one capture answers both "what does
	// this look like" and "where is everything in it".
	elements := detectText(unsafe.Pointer(buf), w, h, scale)

	// One copy out of C memory. GoBytes copies, so the deferred free above is
	// safe and nothing downstream ever aliases a freed buffer.
	pixels := C.GoBytes(unsafe.Pointer(buf), C.int(w*h*4))

	return Screenshot{
		Width:    w,
		Height:   h,
		Scale:    scale,
		Elements: elements,
		pixels:   pixels,
		thumb:    thumbnail(pixels, w, h),
	}, nil
}

// detectTextGo reads the labels off a frame already copied into Go memory.
//
// The streamed path has no C buffer to point at — the frame was copied out of
// the stream's own buffer, which is long freed by the time anyone asks what is
// on it. The slice is not retained by the detector, so passing its first
// element across cgo is safe for the length of the call.
func detectTextGo(pix []byte, w, h int, scale float64) []UIElement {
	if len(pix) == 0 {
		return nil
	}
	return detectText(unsafe.Pointer(&pix[0]), w, h, scale)
}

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
	// Default compression: this runs on every vision step, and the best-effort
	// setting costs several times the time for a few percent of size on an
	// image that is about to be base64'd and sent over a network anyway.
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
// library has no resampler, and this is a dozen lines — a dependency for it
// would be the larger cost.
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
