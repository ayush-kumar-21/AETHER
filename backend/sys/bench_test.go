package sys

import (
	"io"
	"log"
	"strconv"
	"testing"
)

// These paths log a line per call, which is right in a loop that runs once a
// step and ruinous in one that runs a hundred thousand times.
func quiet(b *testing.B) {
	b.Helper()
	log.SetOutput(io.Discard)
	b.Cleanup(func() { log.SetOutput(nil) })
}

// What the loop actually pays per step, on a screen the size the detector
// really produces. Benchmarks rather than a timing test: these are the two
// pieces of pure computation between the capture and the click, and the point
// is to know whether either is worth optimising before optimising it.

func screenful(n int) []UIElement {
	labels := []string{
		"About This Mac", "System Settings...", "App Store", "Recent Items",
		"Force Quit...", "Sleep", "Restart...", "Shut Down...", "Lock Screen",
		"Log Out Ayush Das...", "File", "Edit", "Format", "View", "Window",
		"Help", "New Note", "All on My Mac", "Notes", "Compiler design",
	}
	var raw string
	for i := 0; i < n; i++ {
		raw += box(labels[i%len(labels)]+" "+strconv.Itoa(i/len(labels)),
			10+(i%8)*180, 20+(i/8)*24, 160, 18)
	}
	return parseTextBoxes(raw, 2.0)
}

func BenchmarkParseTextBoxes(b *testing.B) {
	labels := []string{"About This Mac", "System Settings...", "File", "Edit"}
	var raw string
	for i := 0; i < 120; i++ {
		raw += box(labels[i%len(labels)], 10+(i%8)*180, 20+(i/8)*24, 160, 18)
	}
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		_ = parseTextBoxes(raw, 2.0)
	}
}

func BenchmarkFindBestMatchHit(b *testing.B) {
	quiet(b)
	elements := screenful(120)
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		FindBestMatch(elements, "restart", 0.9)
	}
}

func BenchmarkFindBestMatchMiss(b *testing.B) {
	// The common case: nothing on screen names the goal, so every label is
	// scored and none short-circuits on a substring hit.
	quiet(b)
	elements := screenful(120)
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		FindBestMatch(elements, "empty the trash and clear the caches", 0.9)
	}
}

func BenchmarkFormatElements(b *testing.B) {
	elements := screenful(120)
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		_ = FormatElements(elements)
	}
}
