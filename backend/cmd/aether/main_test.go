package main

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// TestSidecarBinaryPathHonoursTheEnvOverride covers the AETHER_SYS_BIN
// override the spec asks for: a development build that lives somewhere other
// than the default next-to-binary or target/debug locations must still be
// found.
func TestSidecarBinaryPathHonoursTheEnvOverride(t *testing.T) {
	const want = "/somewhere/else/aether-sys"
	t.Setenv("AETHER_SYS_BIN", want)
	if got := sidecarBinaryPath(); got != want {
		t.Errorf("sidecarBinaryPath() = %q, want %q (AETHER_SYS_BIN must win)", got, want)
	}
}

// TestSidecarBinaryPathFallsBackToDebugBuild covers the README/run.sh/fallback
// consistency fix: run.sh and a literal `cargo build` both produce
// target/debug, and the fallback here must agree with that rather than
// looking in target/release where nothing was built.
func TestSidecarBinaryPathFallsBackToDebugBuild(t *testing.T) {
	os.Unsetenv("AETHER_SYS_BIN")
	got := sidecarBinaryPath()
	if !strings.Contains(got, "target") || !strings.Contains(got, "debug") {
		t.Errorf("sidecarBinaryPath() fallback = %q, want it to point at target/debug", got)
	}
}

// TestEspeakNgDataDirAbsentByDefault covers the dev/`go run` case: no
// espeak-ng-data directory sits next to the test binary, so this must return
// "" rather than a guessed path that would override espeak-rs's own working
// fallback chain with a broken one.
func TestEspeakNgDataDirAbsentByDefault(t *testing.T) {
	if got := espeakNgDataDir(); got != "" {
		t.Errorf("espeakNgDataDir() = %q, want \"\" when nothing is bundled", got)
	}
}

// TestEspeakNgDataDirFoundNextToBinary covers the packaged case release.yml
// produces: a real directory named espeak-ng-data sitting next to the binary.
func TestEspeakNgDataDirFoundNextToBinary(t *testing.T) {
	exe, err := os.Executable()
	if err != nil {
		t.Skipf("os.Executable(): %v", err)
	}
	dir := filepath.Join(filepath.Dir(exe), "espeak-ng-data")
	if err := os.Mkdir(dir, 0o755); err != nil {
		t.Skipf("cannot write next to the test binary: %v", err)
	}
	defer os.RemoveAll(dir)

	if got := espeakNgDataDir(); got != dir {
		t.Errorf("espeakNgDataDir() = %q, want %q", got, dir)
	}
}
