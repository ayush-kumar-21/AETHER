package sys

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"testing"

	"github.com/azuredrive/aether/backend/sys/pb"
)

// sidecarBinary locates a built aether-sys, or reports that it is absent.
//
// Skipping rather than failing is deliberate: `go test ./...` must pass on a
// clean checkout with no Rust toolchain, which is a stated constraint.
func sidecarBinary(t *testing.T) string {
	t.Helper()
	name := "aether-sys"
	if runtime.GOOS == "windows" {
		name += ".exe"
	}
	path := filepath.Join("..", "..", "rust", "target", "debug", name)
	if _, err := os.Stat(path); err != nil {
		t.Skipf("aether-sys not built; run `cargo build` in rust/ (%v)", err)
	}
	abs, err := filepath.Abs(path)
	if err != nil {
		t.Fatalf("resolve binary path: %v", err)
	}
	return abs
}

func TestTheRealSidecarListsInstalledApps(t *testing.T) {
	side, err := StartSidecar(sidecarBinary(t), SidecarOptions{})
	if err != nil {
		t.Fatalf("start: %v", err)
	}
	defer side.Stop()

	apps, err := side.Apps().ListInstalled(context.Background(), &pb.Empty{})
	if err != nil {
		t.Fatalf("ListInstalled: %v", err)
	}
	// Every desktop has at least one application. Zero means the index is
	// broken, which is exactly the bug this test exists to catch.
	if len(apps.GetApps()) == 0 {
		t.Error("the index found no applications at all")
	}
	for _, app := range apps.GetApps() {
		if app.GetDisplayName() == "" || app.GetLaunchPath() == "" {
			t.Errorf("incomplete entry: %+v", app)
		}
	}
}

func TestTheRealSidecarAgreesWithGoOnFolding(t *testing.T) {
	side, err := StartSidecar(sidecarBinary(t), SidecarOptions{})
	if err != nil {
		t.Fatalf("start: %v", err)
	}
	defer side.Stop()

	front, err := side.Apps().Frontmost(context.Background(), &pb.Empty{})
	if err != nil {
		t.Skipf("frontmost unavailable on this platform: %v", err)
	}
	// The fixture pins fold() against a list; this pins it against a real name
	// read from the real operating system, which is where a divergence would
	// actually bite.
	if got, want := front.GetFoldedName(), Fold(front.GetDisplayName()); got != want {
		t.Errorf("sidecar folded %q to %q, Go folds it to %q",
			front.GetDisplayName(), got, want)
	}
}

var _ = exec.Command // kept for parity with the build tags above
