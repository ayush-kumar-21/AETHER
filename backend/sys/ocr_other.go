//go:build !darwin

package sys

import "unsafe"

// There is no capture to read off elsewhere, so there is nothing to detect.
func detectText(unsafe.Pointer, int, int, float64) []UIElement { return nil }
