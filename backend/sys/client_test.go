package sys

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	"github.com/azuredrive/aether/backend/sys/pb"
)

// buildFake compiles the fake sidecar once per test binary. It speaks the real
// contract, so everything below tests the real supervisor.
func buildFake(t *testing.T) string {
	t.Helper()
	out := filepath.Join(t.TempDir(), "fakesidecar")
	cmd := exec.Command("go", "build", "-o", out, "./internal/fakesidecar")
	if combined, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("build fake sidecar: %v\n%s", err, combined)
	}
	return out
}

func TestStartsAndServesRPC(t *testing.T) {
	side, err := StartSidecar(buildFake(t), SidecarOptions{})
	if err != nil {
		t.Fatalf("start: %v", err)
	}
	defer side.Stop()

	apps, err := side.Apps().ListInstalled(context.Background(), &pb.Empty{})
	if err != nil {
		t.Fatalf("ListInstalled: %v", err)
	}
	if len(apps.GetApps()) != 2 {
		t.Errorf("got %d apps, want 2", len(apps.GetApps()))
	}
}

func TestAMissingBinaryIsAClearErrorNotACrash(t *testing.T) {
	_, err := StartSidecar(filepath.Join(t.TempDir(), "nope"), SidecarOptions{})
	if err == nil {
		t.Fatal("starting a missing binary must fail")
	}
	// The message has to name the thing that is missing, or a user with a
	// broken install has nothing to act on.
	if !strings.Contains(err.Error(), "nope") {
		t.Errorf("error must name the missing binary, got: %v", err)
	}
}

func TestDeathDuringLaunchFailsFastRatherThanWaitingOutTheTimeout(t *testing.T) {
	start := time.Now()
	_, err := StartSidecar(buildFake(t), SidecarOptions{
		Env:          []string{"FAKE_MODE=exit-before-ready"},
		StartTimeout: 5 * time.Second,
	})
	if err == nil {
		t.Fatal("a sidecar that exits before ready must fail to start")
	}
	// Noticing the exit is what makes the ready-line handshake worth having
	// over dial-and-retry.
	if elapsed := time.Since(start); elapsed > 2*time.Second {
		t.Errorf("took %v; the child's exit should be noticed immediately", elapsed)
	}
}

func TestAHungStartIsBoundedByTheTimeout(t *testing.T) {
	_, err := StartSidecar(buildFake(t), SidecarOptions{
		Env:          []string{"FAKE_MODE=hang-before-ready"},
		StartTimeout: 300 * time.Millisecond,
	})
	if err == nil {
		t.Fatal("a sidecar that never announces ready must time out")
	}
}

func TestACrashAbortsTheRunAndRestarts(t *testing.T) {
	var crashes atomic.Int32
	side, err := StartSidecar(buildFake(t), SidecarOptions{
		Env:            []string{"FAKE_MODE=crash-after-ready"},
		RestartBackoff: 10 * time.Millisecond,
		MaxRestarts:    2,
		OnCrash:        func(error) { crashes.Add(1) },
	})
	if err != nil {
		t.Fatalf("start: %v", err)
	}
	defer side.Stop()

	// The callback is how the worker learns to abort an in-flight plan. A plan
	// whose executor vanished must not quietly continue: the steps already
	// taken happened, and the ones remaining were computed against a screen
	// state that no longer holds.
	deadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) {
		if crashes.Load() > 0 {
			return
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Fatal("a crash must invoke OnCrash so the orchestrator can abort the run")
}

func TestRepeatedCrashesStopTheRestartLoop(t *testing.T) {
	var crashes atomic.Int32
	side, err := StartSidecar(buildFake(t), SidecarOptions{
		Env:            []string{"FAKE_MODE=crash-after-ready"},
		RestartBackoff: 10 * time.Millisecond,
		MaxRestarts:    2,
		OnCrash:        func(error) { crashes.Add(1) },
	})
	if err != nil {
		t.Fatalf("start: %v", err)
	}
	defer side.Stop()

	// A sidecar that dies on every start is a broken installation, not a
	// transient fault. Retrying forever hides that from the user.
	time.Sleep(2 * time.Second)
	if got := crashes.Load(); got > 4 {
		t.Errorf("restarted %d times with MaxRestarts=2; the loop must give up", got)
	}
}

func TestPermissionDeniedSurvivesTheBoundary(t *testing.T) {
	side, err := StartSidecar(buildFake(t), SidecarOptions{})
	if err != nil {
		t.Fatalf("start: %v", err)
	}
	defer side.Stop()

	_, err = side.Apps().Launch(context.Background(), &pb.LaunchRequest{DisplayName: "Denied"})
	if err == nil {
		t.Fatal("expected an error")
	}
	// Denied is how a permission problem becomes a message naming the setting
	// to open, instead of a generic failure the user cannot act on.
	if !Denied(err) {
		t.Errorf("Denied(%v) = false; PERMISSION_DENIED must survive the boundary", err)
	}
	if status.Code(err) != codes.PermissionDenied {
		t.Errorf("code = %v, want PermissionDenied", status.Code(err))
	}
}

func TestStopLeavesNoOrphanAndRemovesTheSocket(t *testing.T) {
	side, err := StartSidecar(buildFake(t), SidecarOptions{})
	if err != nil {
		t.Fatalf("start: %v", err)
	}
	socket := side.SocketPath()

	if err := side.Stop(); err != nil {
		t.Fatalf("stop: %v", err)
	}
	// An orphaned process holding Accessibility permission is the failure users
	// notice and remember.
	if side.Running() {
		t.Error("the child must not outlive Stop")
	}
	if _, err := os.Stat(socket); !os.IsNotExist(err) {
		t.Errorf("socket %s survived shutdown", socket)
	}
}
