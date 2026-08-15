//go:build !darwin

package sys

// Continuous capture is macOS-only, exactly as one-shot capture is. The vision
// loop degrades to its existing double-read stall check on these platforms
// rather than losing the check entirely.

func StartRecording() error           { return ErrCaptureRefused }
func StopRecording()                  {}
func RecentFrames() []Screenshot      { return nil }
func recordingLive() bool             { return false }
func newestFrame() (Screenshot, bool) { return Screenshot{}, false }
