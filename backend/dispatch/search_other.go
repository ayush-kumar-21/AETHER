//go:build !darwin

package dispatch

// File search is built on mdfind, Spotlight's command-line query tool, which
// has no equivalent on Windows or Linux wired up here yet — same posture as
// every other dispatch entry point today (see the README's platform table):
// fail clearly at the point of use rather than pretend to support it.
func (d *Dispatcher) searchFiles(Action) string {
	return "Action failed: file search is macOS-only for now."
}
