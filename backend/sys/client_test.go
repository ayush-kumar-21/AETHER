package sys

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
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
	name := "fakesidecar"
	if runtime.GOOS == "windows" {
		// Windows resolves an exec by its literal file name — an absolute
		// path with no extension is never found, unlike on Unix where the
		// executable bit is what matters.
		name += ".exe"
	}
	out := filepath.Join(t.TempDir(), name)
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
	// over dial-and-retry. The bound is generous rather than tight: Windows
	// CI runners have measurably higher process-spawn and exit-detection
	// overhead than macOS/Linux (observed at ~2.07s against a StartTimeout
	// of 5s), so this only needs to catch the case that actually matters —
	// waiting out the full timeout instead of noticing the exit at all.
	if elapsed := time.Since(start); elapsed > 4*time.Second {
		t.Errorf("took %v; the child's exit should be noticed well before StartTimeout", elapsed)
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

// TestRestartsResetAfterAHealthyRun covers the counter that used to only
// ever increment: five crashes spread across an otherwise-healthy lifetime
// (not five in a row) must not permanently stop the supervisor from
// restarting. This uses HealthyResetAfter set far below production's 60s so
// the test does not have to wait a minute.
func TestRestartsResetAfterAHealthyRun(t *testing.T) {
	var crashes atomic.Int32
	marker := filepath.Join(t.TempDir(), "crashed-once")
	side, err := StartSidecar(buildFake(t), SidecarOptions{
		Env: []string{
			"FAKE_MODE=crash-once-after-ready",
			"FAKE_CRASH_MARKER=" + marker,
		},
		RestartBackoff:    10 * time.Millisecond,
		HealthyResetAfter: 100 * time.Millisecond,
		MaxRestarts:       2,
		OnCrash:           func(error) { crashes.Add(1) },
	})
	if err != nil {
		t.Fatalf("start: %v", err)
	}
	defer side.Stop()

	deadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) && crashes.Load() == 0 {
		time.Sleep(10 * time.Millisecond)
	}
	if crashes.Load() == 0 {
		t.Fatal("the first crash never happened; nothing to reset")
	}

	// Long enough to clear HealthyResetAfter after the restart lands.
	time.Sleep(500 * time.Millisecond)

	side.mu.Lock()
	restarts := side.restarts
	side.mu.Unlock()
	if restarts != 0 {
		t.Errorf("restarts = %d after a healthy run past HealthyResetAfter; want 0", restarts)
	}
}

// TestCanLaunchNativelyReflectsTheSidecarNotThePlatform covers the fix that
// replaced a hardcoded runtime.GOOS=="darwin" check (dead since `open` is no
// longer called by anything — launching goes through the sidecar on all
// three platforms) with a check of what's actually available: the sidecar.
func TestCanLaunchNativelyReflectsTheSidecarNotThePlatform(t *testing.T) {
	defer UseSidecar(nil)

	UseSidecar(nil)
	if CanLaunchNatively() {
		t.Error("CanLaunchNatively() = true with no sidecar installed")
	}

	side, err := StartSidecar(buildFake(t), SidecarOptions{})
	if err != nil {
		t.Fatalf("start: %v", err)
	}
	defer side.Stop()
	UseSidecar(side)

	if !CanLaunchNatively() {
		t.Error("CanLaunchNatively() = false with a running sidecar; launching is no longer platform-gated")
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

// TestStopRacingACrashRestartLeavesNoOrphan targets the window between
// watch()'s crash detection and spawn()'s commit of the restarted child.
// Landing Stop() there must not let the new child slip through: spawn()
// re-checks stopping under the same lock it commits s.cmd under, so a Stop()
// that got there first kills the restarted process before it is ever
// published. Run under -race, since that window is exactly where watch() and
// Stop() touch s.cmd, s.stopping and s.running concurrently.
func TestStopRacingACrashRestartLeavesNoOrphan(t *testing.T) {
	if _, err := exec.LookPath("pgrep"); err != nil {
		t.Skip("pgrep not available to verify no orphan survives")
	}
	fake := buildFake(t)

	for i := 0; i < 20; i++ {
		side, err := StartSidecar(fake, SidecarOptions{
			Env:            []string{"FAKE_MODE=crash-after-ready"},
			RestartBackoff: 5 * time.Millisecond,
			MaxRestarts:    5,
		})
		if err != nil {
			t.Fatalf("start: %v", err)
		}
		// crash-after-ready fires ~100ms after ready; Stop shortly after that
		// to land inside (or just around) the crash -> restart window.
		time.Sleep(90 * time.Millisecond)
		if err := side.Stop(); err != nil {
			t.Fatalf("stop: %v", err)
		}
		if side.Running() {
			t.Fatalf("iteration %d: Running() true immediately after Stop", i)
		}
	}

	// A leaked restart takes a moment to become observable as a live process;
	// give it one before checking for real rather than trusting Running().
	time.Sleep(300 * time.Millisecond)
	out, _ := exec.Command("pgrep", "-f", fake).Output()
	if pids := strings.TrimSpace(string(out)); pids != "" {
		t.Errorf("orphaned aether-sys process(es) survived Stop:\n%s", pids)
	}
}

// TestAFailedScanIsNotCachedForever covers the startup race: something calls
// InstalledApps() before UseSidecar has ever been called (or before the
// sidecar has finished coming up), scanInstalled comes back empty, and that
// must not poison the index for the rest of the process's life. Once a
// sidecar is available, the very next InstalledApps() call must see it —
// nobody should have to remember to call RefreshApps by hand.
func TestAFailedScanIsNotCachedForever(t *testing.T) {
	defer UseSidecar(nil)

	// No sidecar installed yet: the scan fails, and InstalledApps must reflect
	// that honestly rather than latching an empty result in.
	UseSidecar(nil)
	if got := InstalledApps(); len(got) != 0 {
		t.Fatalf("InstalledApps() with no sidecar = %v, want empty", got)
	}

	// The sidecar comes up (the race resolves) — no RefreshApps call here,
	// only a second InstalledApps().
	side, err := StartSidecar(buildFake(t), SidecarOptions{})
	if err != nil {
		t.Fatalf("start: %v", err)
	}
	defer side.Stop()
	UseSidecar(side)

	got := InstalledApps()
	if len(got) == 0 {
		t.Fatal("InstalledApps() still empty after the sidecar came up; the earlier failure was cached")
	}
	if _, ok := got[Fold("Safari")]; !ok {
		t.Errorf("InstalledApps() = %v, want it to include Safari from the fake", got)
	}
}
