//go:build darwin

package sys

/*
#cgo LDFLAGS: -framework Vision -framework CoreGraphics
#include <stdlib.h>
#include "ocr_darwin.h"
*/
import "C"

import (
	"log"
	"time"
	"unsafe"
)

// detectText finds every legible string in a captured frame and reports where
// it is, in logical points.
//
// rgba points at the capture's own buffer, so this must be called while that
// buffer is still alive — which is why it happens inside [CaptureScreen] rather
// than anywhere further up. Nothing is copied and nothing is captured beyond
// the call.
func detectText(rgba unsafe.Pointer, width, height int, scale float64) []UIElement {
	if rgba == nil {
		return nil
	}

	start := time.Now()
	raw := C.aether_detect_text((*C.uchar)(rgba), C.int(width), C.int(height),
		C.int(maxScreenElements))
	if raw == nil {
		log.Print("[aether] on-screen text detection failed for this frame")
		return nil
	}
	defer C.free(unsafe.Pointer(raw))

	elements := parseTextBoxes(C.GoString(raw), scale)
	log.Printf("[aether] read %d on-screen labels in %s", len(elements),
		time.Since(start).Round(time.Millisecond))
	return elements
}
