package main

import (
	"os"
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
