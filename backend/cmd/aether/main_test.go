package main

import (
	"log"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
)

// TestOnlyANonLoopbackModelHostWarns covers the one setting that can quietly
// falsify the product's headline privacy claim. Getting this backwards in
// either direction is bad: a false warning on the default localhost teaches
// users to ignore it, and a missed one means prompts and full-display
// screenshots leave the machine with nothing said.
func TestOnlyANonLoopbackModelHostWarns(t *testing.T) {
	var logged strings.Builder
	previous := log.Writer()
	log.SetOutput(&logged)
	t.Cleanup(func() { log.SetOutput(previous) })

	quiet := []string{
		"http://localhost:11434/v1",
		"http://127.0.0.1:11434/v1",
		"http://[::1]:11434/v1",
	}
	for _, host := range quiet {
		logged.Reset()
		warnIfModelHostIsRemote(host)
		if logged.Len() != 0 {
			t.Errorf("%s warned, but it is this machine: %s", host, logged.String())
		}
	}

	loud := []string{
		"http://192.168.1.50:11434/v1",
		"https://ollama.example.com/v1",
	}
	for _, host := range loud {
		logged.Reset()
		warnIfModelHostIsRemote(host)
		if !strings.Contains(logged.String(), "not this machine") {
			t.Errorf("%s did not warn; prompts and screenshots would leave "+
				"the machine silently", host)
		}
	}

	// Only the unencrypted case earns the clear-text sentence.
	logged.Reset()
	warnIfModelHostIsRemote("https://ollama.example.com/v1")
	if strings.Contains(logged.String(), "clear text") {
		t.Error("an https host was described as clear text")
	}
}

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

// TestSidecarBinaryPathFallbackMatchesRepoLayout covers a regression that the
// substring check above missed for a long time: the fallback had one extra
// ".." and pointed a level above the repo entirely. Both run.sh and the
// frontend (backend.dart's _findBackendDir) launch the backend with its
// working directory set to backend/ — rust/ is backend's sibling, one level
// up, not two — so the fallback must resolve exactly there.
func TestSidecarBinaryPathFallbackMatchesRepoLayout(t *testing.T) {
	os.Unsetenv("AETHER_SYS_BIN")
	name := "aether-sys"
	if runtime.GOOS == "windows" {
		name += ".exe"
	}
	if want := filepath.Join("..", "rust", "target", "debug", name); sidecarBinaryPath() != want {
		t.Errorf("sidecarBinaryPath() fallback = %q, want %q relative to backend/ "+
			"(the working directory run.sh and the frontend actually use)",
			sidecarBinaryPath(), want)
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
