package sys

import (
	"log"
	"os"
	"path/filepath"
	"strings"
)

// Cleaning up screen captures an older build left on disk.
//
// Ported from purge_stale_captures in aether/observer.py. The current capture
// path cannot produce these — CaptureScreen holds the image in RAM and never
// touches the filesystem, which is a privacy guarantee rather than an
// implementation detail. But an earlier build wrote captures into the
// application data directory and left them there indefinitely, so an upgrading
// user can still have images of their desktop sitting on disk unreferenced.
//
// The only thing to do with one is remove it.

// captureSuffixes are swept by PurgeStaleCaptures.
//
// The data directory legitimately holds a SQLite database and nothing visual,
// so any image or video sitting there is a leftover capture by definition.
var captureSuffixes = map[string]bool{
	".png": true, ".jpg": true, ".jpeg": true, ".bmp": true, ".gif": true,
	".tiff": true, ".webp": true, ".mp4": true, ".mov": true,
}

// PurgeStaleCaptures deletes any screen capture left in dir, returning how many
// were removed.
//
// Best-effort throughout: a capture that cannot be deleted is worth saying out
// loud, but it is not worth refusing to start the application over.
func PurgeStaleCaptures(dir string) int {
	entries, err := os.ReadDir(dir)
	if err != nil {
		log.Printf("[aether] could not scan the data directory for stale captures: %v", err)
		return 0
	}

	removed := 0
	for _, entry := range entries {
		if entry.IsDir() {
			continue
		}
		if !captureSuffixes[strings.ToLower(filepath.Ext(entry.Name()))] {
			continue
		}
		if err := os.Remove(filepath.Join(dir, entry.Name())); err != nil {
			log.Printf("[aether] could not delete stale capture %s: %v", entry.Name(), err)
			continue
		}
		removed++
		log.Printf("[aether] deleted stale screen capture: %s", entry.Name())
	}

	if removed > 0 {
		log.Printf("[aether] purged %d stale screen capture(s) from the data directory", removed)
	}
	return removed
}
