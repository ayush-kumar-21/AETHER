package sys

import (
	"os"
	"path/filepath"
	"testing"
)

func TestPurgeRemovesOnlyCaptures(t *testing.T) {
	// The data directory legitimately holds a SQLite database and nothing
	// visual. Deleting the wrong file here destroys the user's memory.
	dir := t.TempDir()
	for _, name := range []string{
		"screen.png", "grab.JPEG", "clip.mov", // captures
		"memory.db", "memory.db-wal", "notes.txt", // must survive
	} {
		if err := os.WriteFile(filepath.Join(dir, name), []byte("x"), 0o600); err != nil {
			t.Fatal(err)
		}
	}

	if got := PurgeStaleCaptures(dir); got != 3 {
		t.Errorf("removed %d files, want 3", got)
	}
	for _, name := range []string{"memory.db", "memory.db-wal", "notes.txt"} {
		if _, err := os.Stat(filepath.Join(dir, name)); err != nil {
			t.Errorf("%s was deleted: %v", name, err)
		}
	}
	for _, name := range []string{"screen.png", "grab.JPEG", "clip.mov"} {
		if _, err := os.Stat(filepath.Join(dir, name)); err == nil {
			t.Errorf("%s survived the purge", name)
		}
	}
}

func TestPurgeLeavesDirectoriesAlone(t *testing.T) {
	dir := t.TempDir()
	if err := os.Mkdir(filepath.Join(dir, "images.png"), 0o755); err != nil {
		t.Fatal(err)
	}
	if got := PurgeStaleCaptures(dir); got != 0 {
		t.Errorf("removed %d entries, want none", got)
	}
}

func TestPurgeOnAMissingDirectoryIsNotFatal(t *testing.T) {
	// Refusing to start over a data directory that cannot be scanned would be
	// a worse product than starting without the cleanup.
	if got := PurgeStaleCaptures(filepath.Join(t.TempDir(), "nope")); got != 0 {
		t.Errorf("removed %d from a missing directory", got)
	}
}
