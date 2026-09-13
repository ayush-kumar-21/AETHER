package main

import (
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"testing"

	"github.com/azuredrive/aether/backend/protocol"
	"github.com/azuredrive/aether/backend/sys"
)

// buildFakeSidecar compiles the fake sidecar used by backend/sys's own tests,
// referenced by module path so it builds regardless of this package's working
// directory.
func buildFakeSidecar(t *testing.T) string {
	t.Helper()
	name := "fakesidecar"
	if runtime.GOOS == "windows" {
		// Windows resolves an exec by its literal file name — an absolute
		// path with no extension is never found, unlike on Unix where the
		// executable bit is what matters.
		name += ".exe"
	}
	out := filepath.Join(t.TempDir(), name)
	cmd := exec.Command("go", "build", "-o", out, "github.com/azuredrive/aether/backend/sys/internal/fakesidecar")
	if combined, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("build fake sidecar: %v\n%s", err, combined)
	}
	return out
}

// TestEmitStopsTheSidecarOnAClosedStdout covers the orphan path: emit() used
// to call os.Exit(0) directly on a write failure, which bypasses every
// deferred function including defer side.Stop() in main() — orphaning a
// process that holds Accessibility permission, on the perfectly ordinary path
// where the frontend just goes away mid-write.
func TestEmitStopsTheSidecarOnAClosedStdout(t *testing.T) {
	sidecarProc, err := sys.StartSidecar(buildFakeSidecar(t), sys.SidecarOptions{})
	if err != nil {
		t.Fatalf("start: %v", err)
	}
	defer sidecarProc.Stop()

	// exitFunc is the seam: emit() must not actually call os.Exit in a test
	// process, but the behaviour under test is what happens *before* the
	// exit, not the exit itself.
	exited := make(chan int, 1)
	oldExit := exitFunc
	exitFunc = func(code int) { exited <- code }
	defer func() { exitFunc = oldExit }()

	oldSide := side
	side = sidecarProc
	defer func() { side = oldSide }()

	r, w, err := os.Pipe()
	if err != nil {
		t.Fatalf("pipe: %v", err)
	}
	r.Close() // the reader is gone, so writing to w fails like a closed frontend pipe

	oldStdout := os.Stdout
	os.Stdout = w
	defer func() { os.Stdout = oldStdout }()

	emit(protocol.Pong())
	w.Close()

	select {
	case code := <-exited:
		if code != 0 {
			t.Errorf("exit code = %d, want 0", code)
		}
	default:
		t.Fatal("emit did not reach the exit path on a write failure")
	}

	if sidecarProc.Running() {
		t.Error("the sidecar must be stopped before emit's exit path runs, not left orphaned")
	}
}
