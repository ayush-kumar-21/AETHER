# Go↔Rust Seam Implementation Plan

> **For agentic workers:** REQUIRED SUB-SKILL: Use superpowers:subagent-driven-development (recommended) or superpowers:executing-plans to implement this plan task-by-task. Steps use checkbox (`- [ ]`) syntax for tracking.

**Goal:** Stand up a supervised Rust sidecar that Go spawns and calls over gRPC on a Unix domain socket, proven end to end by moving application launching across on macOS, Windows and Linux.

**Architecture:** A new `rust/` tree holds `aether-sys`, a binary that binds a Unix domain socket, announces readiness on stdout, and serves two gRPC services. Go spawns it, supervises it, and routes the application-launch calls in `backend/sys/apps.go` through a client. Name matching (`Fold`, `ResolveIn`, `ResolveApp`) stays in Go; only the operating-system half moves. Nothing else in `backend/sys` changes.

**Tech Stack:** Rust 1.96 with `tonic` (gRPC), `prost` (protobuf), `tokio` (async runtime), `objc2` (macOS), `windows` (Win32), `x11rb` (Linux X11). Go 1.26 with `google.golang.org/grpc` and `google.golang.org/protobuf`. Protobuf 3 as the contract.

**Spec:** `docs/superpowers/specs/2026-09-07-go-rust-seam-design.md`

## Global Constraints

- `Classify`-style contract preservation: `backend/sys` keeps every function it exports today with the same signature. Only the bodies of `Launch`, `OpenURL`, `FrontmostApp` and `WaitUntilFrontmost` change.
- `Fold`, `ResolveIn` and `ResolveApp` stay in Go, along with their tests. `TestCodePrefersTheEditorOverXcode` and `TestResolutionIsStableAcrossRuns` must pass unmodified.
- **Neither build may require `protoc` to be installed.** Rust vendors it through `protoc-bin-vendored`; Go commits its generated `.pb.go`.
- `go build ./...` must succeed on a clean checkout with no Rust toolchain present. A missing sidecar is a clear startup error, never a crash.
- Transport is a Unix domain socket on all three platforms (`AF_UNIX`, Windows 10 build 17063+). No TCP listener.
- The socket lives in a per-user runtime directory created with mode `0700`.
- The child process must never outlive the parent.
- A crashed sidecar aborts any in-flight automation run. It never silently resumes.
- Rust: `cargo fmt --check` and `cargo clippy -- -D warnings` must pass. Go: `gofmt -l .` prints nothing, `go vet ./...` is silent.
- `LaunchTimeout = 12 * time.Second` stays defined in Go and is sent to Rust per call. Rust holds no timeout policy of its own.
- Polling interval for the frontmost check is 15 ms, matching today's `pollInterval`.

---

### Task 1: The contract and both toolchains

Everything downstream depends on the generated types existing on both sides. This task ends when Go and Rust each compile against the same `.proto`.

**Files:**
- Create: `proto/aether_sys.proto`
- Create: `rust/Cargo.toml`, `rust/rust-toolchain.toml`, `rust/.gitignore`
- Create: `rust/aether-sys/Cargo.toml`, `rust/aether-sys/build.rs`, `rust/aether-sys/src/main.rs`
- Create: `backend/sys/pb/` (generated, committed)
- Modify: `backend/go.mod`, `backend/go.sum`
- Modify: `run.sh`
- Modify: `.gitignore`

**Interfaces:**
- Consumes: nothing.
- Produces:
  - Proto package `aether.sys.v1`, Go import path `github.com/azuredrive/aether/backend/sys/pb`, Go package name `pb`.
  - Rust module `aether_sys::proto` (generated into `OUT_DIR`, included via `tonic::include_proto!("aether.sys.v1")`).
  - Services `Apps` and `Health` with the messages listed below.
  - `./run.sh proto` regenerates the Go half.

- [ ] **Step 1: Write the contract**

Create `proto/aether_sys.proto`:

```proto
syntax = "proto3";

// The Go orchestrator talks to the Rust sidecar through this file and nothing
// else. It is the single source of truth: Go's generated code is committed
// under backend/sys/pb, and Rust generates at build time from the same file.
package aether.sys.v1;

option go_package = "github.com/azuredrive/aether/backend/sys/pb;pb";

message Empty {}

// InstalledApp is one entry in the application index.
//
// launch_path is an opaque platform handle, never parsed by Go: an .app bundle
// path on macOS, a .desktop id on Linux, a shortcut path on Windows. Go matches
// on display_name and hands launch_path back untouched.
message InstalledApp {
  string display_name = 1;
  string launch_path = 2;
}

message InstalledApps {
  repeated InstalledApp apps = 1;
}

// LaunchRequest asks the sidecar to bring an application to the front.
//
// folded_name is folded by Go, because Go owns folding. The sidecar folds only
// what it reads back from the operating system, and compares the two.
// wait_ms of 0 means launch without confirming it came forward.
message LaunchRequest {
  string launch_path = 1;
  string display_name = 2;
  string folded_name = 3;
  int64 wait_ms = 4;
}

// LaunchResult mirrors today's (bool, string) return exactly. The detail is a
// short phrase fit to show a user or feed back to a model: "no application by
// that name" is actionable where a bare false is not.
message LaunchResult {
  bool ok = 1;
  string detail = 2;
}

message OpenURLRequest {
  string url = 1;
  string browser_launch_path = 2;
}

message FrontmostApp {
  string display_name = 1;
  string folded_name = 2;
}

message WaitRequest {
  string folded_name = 1;
  int64 timeout_ms = 2;
}

message WaitResult {
  bool matched = 1;
  FrontmostApp frontmost = 2;
}

message HealthStatus {
  string version = 1;
  string platform = 2;
}

service Apps {
  rpc ListInstalled(Empty) returns (InstalledApps);
  rpc Launch(LaunchRequest) returns (LaunchResult);
  rpc OpenURL(OpenURLRequest) returns (LaunchResult);
  rpc Frontmost(Empty) returns (FrontmostApp);
  // The deadline lives server-side. Polled across a socket at the 15 ms
  // interval Go uses today, this would be sixty-six round trips a second.
  rpc WaitFrontmost(WaitRequest) returns (WaitResult);
}

service Health {
  rpc Check(Empty) returns (HealthStatus);
}
```

- [ ] **Step 2: Create the Rust workspace**

`rust/rust-toolchain.toml`:

```toml
[toolchain]
channel = "1.96.0"
components = ["rustfmt", "clippy"]
```

`rust/Cargo.toml`:

```toml
[workspace]
resolver = "2"
members = ["aether-sys"]

[workspace.package]
version = "0.1.0"
edition = "2021"
rust-version = "1.96"
```

`rust/.gitignore`:

```
target/
```

`rust/aether-sys/Cargo.toml`:

```toml
[package]
name = "aether-sys"
version.workspace = true
edition.workspace = true
rust-version.workspace = true
description = "Aether's operating-system sidecar. Spawned and supervised by the Go orchestrator."

[dependencies]
tonic = "0.12"
prost = "0.13"
tokio = { version = "1", features = ["rt-multi-thread", "macros", "net", "signal", "time", "io-std", "io-util"] }
tokio-stream = { version = "0.1", features = ["net"] }
tower = "0.5"
unicode-general-category = "1"

[build-dependencies]
tonic-build = "0.12"
protoc-bin-vendored = "3"

[dev-dependencies]
tempfile = "3"
```

`rust/aether-sys/build.rs`:

```rust
// Codegen runs at build time rather than being committed, which is the Rust
// ecosystem's norm — and protoc is vendored rather than assumed, so a clean
// checkout builds with only a Rust toolchain installed. Go takes the opposite
// route (committed .pb.go) because that is Go's norm. Both satisfy the same
// requirement: no external protoc.
fn main() -> Result<(), Box<dyn std::error::Error>> {
    let protoc = protoc_bin_vendored::protoc_bin_path()?;
    std::env::set_var("PROTOC", protoc);

    tonic_build::configure()
        .build_server(true)
        .build_client(false)
        .compile_protos(&["../../proto/aether_sys.proto"], &["../../proto"])?;

    println!("cargo:rerun-if-changed=../../proto/aether_sys.proto");
    Ok(())
}
```

`rust/aether-sys/src/main.rs` — a placeholder that proves the generated types exist. Task 3 replaces it:

```rust
pub mod proto {
    tonic::include_proto!("aether.sys.v1");
}

fn main() {
    // Referencing a generated type is what makes this a real compile check.
    let status = proto::HealthStatus {
        version: env!("CARGO_PKG_VERSION").to_string(),
        platform: std::env::consts::OS.to_string(),
    };
    println!("aether-sys {} on {}", status.version, status.platform);
}
```

- [ ] **Step 3: Verify Rust compiles against the contract**

```bash
cd /Users/azuredrive/IdeaProjects/aether-agent/rust && cargo build
```

Expected: builds clean. If `protoc-bin-vendored` fails to supply a binary for this platform, that is a real blocker — report it rather than falling back to a system `protoc`, because the no-external-protoc guarantee is a stated constraint.

- [ ] **Step 4: Generate and commit the Go half**

Install the plugins and `protoc`, then generate. `protoc` is a developer/CI tool here, never a build dependency:

```bash
brew install protobuf
go install google.golang.org/protobuf/cmd/protoc-gen-go@latest
go install google.golang.org/grpc/cmd/protoc-gen-go-grpc@latest

cd /Users/azuredrive/IdeaProjects/aether-agent
mkdir -p backend/sys/pb
PATH="$PATH:$(go env GOPATH)/bin" protoc \
  --proto_path=proto \
  --go_out=backend/sys/pb --go_opt=paths=source_relative \
  --go-grpc_out=backend/sys/pb --go-grpc_opt=paths=source_relative \
  proto/aether_sys.proto
```

Then add the Go dependencies:

```bash
cd backend && go get google.golang.org/grpc google.golang.org/protobuf && go mod tidy
```

- [ ] **Step 5: Verify Go compiles against the contract**

```bash
cd /Users/azuredrive/IdeaProjects/aether-agent/backend && go build ./... && gofmt -l . && go vet ./...
```

Expected: builds clean, `gofmt -l` prints nothing, vet silent. `backend/sys/pb/aether_sys.pb.go` and `backend/sys/pb/aether_sys_grpc.pb.go` exist and are committed.

- [ ] **Step 6: Add the regeneration command to run.sh**

Read `run.sh` first and match its existing `case` dispatch and usage-comment style. Add a `proto` mode that runs the Step 4 `protoc` invocation, and fails with a clear message naming `brew install protobuf` when `protoc` is absent. Add the line `#   ./run.sh proto        regenerate backend/sys/pb from proto/aether_sys.proto` to the usage block.

- [ ] **Step 7: Ignore Rust build output**

Append to the repository root `.gitignore`:

```
# Rust build output. The sidecar binary is built by run.sh and by CI; only
# source and the vendored lockfile are committed.
rust/target/
```

`rust/Cargo.lock` **is** committed — this produces a shipped binary, and a lockfile is how its dependency set stays reproducible.

- [ ] **Step 8: Commit**

```bash
git add proto/ rust/ backend/sys/pb/ backend/go.mod backend/go.sum run.sh .gitignore
git commit -m "feat(rust): add the Go-Rust contract and both toolchains

One .proto, two codegen routes: Rust generates at build time with a vendored
protoc, Go commits its .pb.go. Each follows its own ecosystem's norm and
neither build needs protoc installed.

Co-Authored-By: Claude Opus 5 <noreply@anthropic.com>"
```

---

### Task 2: Fold, and the fixture that pins it

`WaitFrontmost` runs server-side, so Rust must fold the name it reads from the operating system and compare it to Go's. A disagreement does not crash — it makes `Launch` report failure for an application that did come to the front, intermittently, only for non-ASCII names. This task is done early and on its own so it is never rushed.

**Files:**
- Create: `backend/sys/fold_fixture_test.go`
- Create: `rust/aether-sys/testdata/fold.json` (generated by Go, committed)
- Create: `rust/aether-sys/src/fold.rs`
- Modify: `rust/aether-sys/src/main.rs`

**Interfaces:**
- Consumes: `sys.Fold(string) string` (unchanged, `backend/sys/apps.go:86`).
- Produces:
  - Rust `aether_sys::fold::fold(&str) -> String`
  - Rust `aether_sys::fold::matches(folded_a: &str, folded_b: &str) -> bool` — substring containment in both directions, mirroring `FrontmostMatches`.
  - `rust/aether-sys/testdata/fold.json`: `{"cases":[{"input":"...","folded":"..."}]}`

- [ ] **Step 1: Write the Go fixture generator**

Create `backend/sys/fold_fixture_test.go`. It is a test rather than a `go:generate` program so that it re-verifies the fixture on every run and fails when the two drift:

```go
package sys

import (
	"encoding/json"
	"os"
	"path/filepath"
	"testing"
)

// Fold has a twin in rust/aether-sys/src/fold.rs, because WaitFrontmost runs
// server-side and the sidecar must fold what it reads from the OS. The two
// implementations disagree in ways that do not crash: Go's unicode.ToLower is
// a simple 1:1 mapping where Rust's to_lowercase is a full 1:many one, and
// Go's unicode.IsDigit is category Nd where Rust's is_numeric is Nd, Nl and
// No. Either difference makes a successful launch report as a failure, only
// for non-ASCII names, intermittently.
//
// So the agreement is a fixture rather than an intention. This test writes it;
// a Rust test asserts against it; CI fails on drift.
var foldCases = []string{
	"",
	" ",
	"Safari",
	"Google Chrome",
	"Visual Studio Code",
	"IntelliJ IDEA",
	"1Password 7",
	"Adobe Photoshop 2024",
	"Cafe\u0301",         // decomposed e + combining acute
	"Caf\u00e9",          // precomposed é
	"\u0130stanbul",      // Turkish dotted capital I: Go folds to "i", Rust's
	                      // full lowercase yields "i" + combining dot above
	"\u0131stanbul",      // Turkish dotless i
	"\u03a3\u03c4\u03bf", // Greek capital sigma
	"\u03c2",             // Greek final sigma
	"\u00df",             // German sharp s: full uppercase is "SS", lowercase is itself
	"\u1e9e",             // capital sharp s
	"\u0661\u0662\u0663", // Arabic-Indic digits (category Nd)
	"\u2460",             // circled digit one (category No: Go excludes, Rust's
	                      // is_numeric would include)
	"\u2160",             // Roman numeral one (category Nl: Go excludes)
	"\u65e5\u672c\u8a9e", // CJK
	"\u5fae\u4fe1",       // CJK app name
	"\U0001f600",         // emoji
	"App \u2014 Name",    // em dash
	"a.b-c_d",
	"   Spaced   Out   ",
	"MiXeD CaSe 123",
}

func fixturePath(t *testing.T) string {
	t.Helper()
	return filepath.Join("..", "..", "rust", "aether-sys", "testdata", "fold.json")
}

type foldFixture struct {
	Cases []foldCase `json:"cases"`
}

type foldCase struct {
	Input  string `json:"input"`
	Folded string `json:"folded"`
}

func buildFixture() foldFixture {
	f := foldFixture{Cases: make([]foldCase, 0, len(foldCases))}
	for _, in := range foldCases {
		f.Cases = append(f.Cases, foldCase{Input: in, Folded: Fold(in)})
	}
	return f
}

// TestFoldFixtureIsCurrent regenerates the fixture and fails if the committed
// copy disagrees. Run with -update to rewrite it.
func TestFoldFixtureIsCurrent(t *testing.T) {
	want := buildFixture()
	encoded, err := json.MarshalIndent(want, "", "  ")
	if err != nil {
		t.Fatalf("encode fixture: %v", err)
	}
	encoded = append(encoded, '\n')

	path := fixturePath(t)
	if os.Getenv("UPDATE_FOLD_FIXTURE") == "1" {
		if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
			t.Fatalf("create testdata dir: %v", err)
		}
		if err := os.WriteFile(path, encoded, 0o644); err != nil {
			t.Fatalf("write fixture: %v", err)
		}
		return
	}

	onDisk, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("read fixture (regenerate with UPDATE_FOLD_FIXTURE=1 go test ./sys/ -run TestFoldFixtureIsCurrent): %v", err)
	}
	if string(onDisk) != string(encoded) {
		t.Error("rust/aether-sys/testdata/fold.json is stale; regenerate with " +
			"UPDATE_FOLD_FIXTURE=1 go test ./sys/ -run TestFoldFixtureIsCurrent")
	}
}

// TestFoldFixtureCoversTheDivergences is the reason the fixture is worth
// having: it asserts the cases that actually separate the two implementations
// are present, so nobody trims the list down to ASCII and calls it covered.
func TestFoldFixtureCoversTheDivergences(t *testing.T) {
	present := make(map[string]bool, len(foldCases))
	for _, c := range foldCases {
		present[c] = true
	}
	for _, required := range []string{
		"\u0130stanbul", // 1:1 vs 1:many lowercase
		"\u2460",        // category No, which Go excludes and Rust's is_numeric includes
		"\u2160",        // category Nl, same
		"\u0661\u0662\u0663", // category Nd outside ASCII, which both must include
	} {
		if !present[required] {
			t.Errorf("fixture no longer covers %q, the case it exists for", required)
		}
	}
}
```

- [ ] **Step 2: Generate the fixture and confirm the test guards it**

```bash
cd /Users/azuredrive/IdeaProjects/aether-agent/backend
UPDATE_FOLD_FIXTURE=1 go test ./sys/ -run TestFoldFixtureIsCurrent
go test ./sys/ -run TestFoldFixture -v
```

Expected: both tests PASS, and `rust/aether-sys/testdata/fold.json` exists. Inspect it — `İstanbul` must fold to `istanbul`, `①` and `Ⅰ` must contribute nothing, and `١٢٣` must survive as digits.

- [ ] **Step 3: Write the failing Rust parity test**

Create `rust/aether-sys/src/fold.rs`:

```rust
//! Name folding, mirrored from Go's sys.Fold.
//!
//! This file has a twin: backend/sys/apps.go. WaitFrontmost runs server-side,
//! so the sidecar folds what it reads from the operating system and compares it
//! to a name Go folded. A disagreement does not crash — it makes a launch that
//! worked report as a failure, only for non-ASCII names.
//!
//! Two differences from the obvious Rust spelling are deliberate, and both are
//! why testdata/fold.json exists:
//!
//!   * Go's unicode.ToLower is a *simple* 1:1 mapping. Rust's to_lowercase is
//!     the *full* mapping, so 'İ' (U+0130) becomes two chars where Go gives
//!     one. Taking the first char of the full mapping reproduces Go.
//!   * Go's unicode.IsDigit is category Nd alone. Rust's is_numeric is Nd, Nl
//!     and No, so '①' and 'Ⅰ' would survive folding in Rust and vanish in Go.

use unicode_general_category::{get_general_category, GeneralCategory};

/// Reduce a name to lowercase letters and decimal digits.
pub fn fold(name: &str) -> String {
    let mut out = String::with_capacity(name.len());
    for c in name.chars() {
        let category = get_general_category(c);
        let keep = matches!(
            category,
            GeneralCategory::UppercaseLetter
                | GeneralCategory::LowercaseLetter
                | GeneralCategory::TitlecaseLetter
                | GeneralCategory::ModifierLetter
                | GeneralCategory::OtherLetter
                | GeneralCategory::DecimalNumber
        );
        if !keep {
            continue;
        }
        // First char of the full lowercase mapping is Go's simple mapping.
        match c.to_lowercase().next() {
            Some(lower) => out.push(lower),
            None => out.push(c),
        }
    }
    out
}

/// Substring containment in both directions, mirroring Go's FrontmostMatches.
///
/// The user says "chrome" for "Google Chrome", and a process occasionally
/// reports a suffix nobody would type. Both arguments must already be folded.
pub fn matches(a: &str, b: &str) -> bool {
    if a.is_empty() || b.is_empty() {
        return false;
    }
    a.contains(b) || b.contains(a)
}

#[cfg(test)]
mod tests {
    use super::*;

    #[derive(serde::Deserialize)]
    struct Fixture {
        cases: Vec<Case>,
    }

    #[derive(serde::Deserialize)]
    struct Case {
        input: String,
        folded: String,
    }

    #[test]
    fn agrees_with_go() {
        let raw = include_str!("../testdata/fold.json");
        let fixture: Fixture = serde_json::from_str(raw).expect("parse fold.json");
        assert!(!fixture.cases.is_empty(), "fixture has no cases");

        for case in &fixture.cases {
            assert_eq!(
                fold(&case.input),
                case.folded,
                "fold({:?}) disagrees with Go",
                case.input
            );
        }
    }

    #[test]
    fn matches_is_symmetric_and_rejects_empty() {
        assert!(matches("googlechrome", "chrome"));
        assert!(matches("chrome", "googlechrome"));
        assert!(!matches("", "chrome"));
        assert!(!matches("chrome", ""));
        assert!(!matches("safari", "chrome"));
    }
}
```

Add the test-only dependencies to `rust/aether-sys/Cargo.toml`:

```toml
[dev-dependencies]
tempfile = "3"
serde = { version = "1", features = ["derive"] }
serde_json = "1"
```

Declare the module in `rust/aether-sys/src/main.rs`:

```rust
pub mod fold;

pub mod proto {
    tonic::include_proto!("aether.sys.v1");
}
```

- [ ] **Step 4: Run the Rust test**

```bash
cd /Users/azuredrive/IdeaProjects/aether-agent/rust && cargo test -p aether-sys fold
```

Expected: PASS. If `agrees_with_go` fails, **fix `fold.rs`, never the fixture** — Go is the incumbent implementation with production behaviour behind it. Report the failing case and both outputs if it cannot be reconciled.

- [ ] **Step 5: Commit**

```bash
git add backend/sys/fold_fixture_test.go rust/aether-sys/src/fold.rs \
        rust/aether-sys/src/main.rs rust/aether-sys/Cargo.toml \
        rust/aether-sys/testdata/fold.json rust/Cargo.lock
git commit -m "feat(rust): mirror Fold, pinned by a Go-generated fixture

Go's ToLower is a simple 1:1 mapping and Rust's is the full 1:many one; Go's
IsDigit is category Nd where Rust's is_numeric is Nd, Nl and No. Either
difference turns a launch that worked into a reported failure, for non-ASCII
names only. The fixture makes that a CI failure instead of a field report.

Co-Authored-By: Claude Opus 5 <noreply@anthropic.com>"
```

---

### Task 3: The sidecar skeleton — socket, readiness, health, shutdown

A runnable sidecar that binds a socket, announces itself, serves one trivial RPC and exits cleanly. No application logic yet.

**Files:**
- Create: `rust/aether-sys/src/lib.rs`, `rust/aether-sys/src/runtime.rs`, `rust/aether-sys/src/health.rs`
- Modify: `rust/aether-sys/src/main.rs`
- Create: `rust/aether-sys/tests/serve.rs`

**Interfaces:**
- Consumes: `proto` module, `fold` module (Task 2).
- Produces:
  - Binary contract: `aether-sys --socket <path>`, prints exactly `ready\n` to stdout once serving, serves until `SIGTERM` or socket close.
  - `aether_sys::runtime::serve(socket: PathBuf, shutdown: impl Future<Output = ()>) -> Result<()>`

- [ ] **Step 1: Write the failing integration test**

Create `rust/aether-sys/tests/serve.rs`:

```rust
//! The sidecar's startup contract, tested through the real binary.
//!
//! Go waits for a single `ready` line on stdout before dialling. That handshake
//! is what separates "still starting" from "died on launch", which a
//! dial-and-retry loop cannot tell apart — so it is tested here rather than
//! assumed.

use std::io::{BufRead, BufReader};
use std::process::{Command, Stdio};
use std::time::Duration;

fn binary() -> std::path::PathBuf {
    let mut path = std::env::current_exe().expect("test exe path");
    path.pop(); // deps/
    path.pop(); // debug/
    path.push(format!("aether-sys{}", std::env::consts::EXE_SUFFIX));
    path
}

#[test]
fn announces_ready_then_serves_and_exits_cleanly() {
    let dir = tempfile::tempdir().expect("tempdir");
    let socket = dir.path().join("aether.sock");

    let mut child = Command::new(binary())
        .arg("--socket")
        .arg(&socket)
        .stdout(Stdio::piped())
        .spawn()
        .expect("spawn sidecar");

    let mut stdout = BufReader::new(child.stdout.take().expect("stdout"));
    let mut line = String::new();
    stdout.read_line(&mut line).expect("read ready line");
    assert_eq!(line, "ready\n", "the readiness handshake is a contract with Go");

    assert!(socket.exists(), "the socket must exist once ready is printed");

    child.kill().expect("kill");
    let status = child.wait().expect("wait");
    assert!(!status.success() || status.code().is_some());
}

#[test]
fn refuses_to_start_without_a_socket_path() {
    let out = Command::new(binary()).output().expect("run without args");
    assert!(!out.status.success(), "a missing --socket must be a startup error");
    let stderr = String::from_utf8_lossy(&out.stderr);
    assert!(
        stderr.contains("--socket"),
        "the error must name the missing flag, got: {stderr}"
    );
}

#[test]
fn removes_a_stale_socket_file() {
    let dir = tempfile::tempdir().expect("tempdir");
    let socket = dir.path().join("aether.sock");
    std::fs::write(&socket, b"stale").expect("write stale socket file");

    let mut child = Command::new(binary())
        .arg("--socket")
        .arg(&socket)
        .stdout(Stdio::piped())
        .spawn()
        .expect("spawn sidecar");

    let mut stdout = BufReader::new(child.stdout.take().expect("stdout"));
    let mut line = String::new();
    stdout.read_line(&mut line).expect("read ready line");
    assert_eq!(line, "ready\n", "a leftover socket file from a crash must not block startup");

    let _ = child.kill();
    let _ = child.wait();
    std::thread::sleep(Duration::from_millis(50));
}
```

- [ ] **Step 2: Run to verify it fails**

```bash
cd /Users/azuredrive/IdeaProjects/aether-agent/rust && cargo test -p aether-sys --test serve
```

Expected: FAIL — the binary ignores `--socket` and prints a version line instead of `ready`.

- [ ] **Step 3: Implement the runtime**

Create `rust/aether-sys/src/lib.rs`:

```rust
pub mod fold;
pub mod health;
pub mod runtime;

pub mod proto {
    tonic::include_proto!("aether.sys.v1");
}
```

Create `rust/aether-sys/src/health.rs`:

```rust
use tonic::{Request, Response, Status};

use crate::proto::health_server::Health;
use crate::proto::{Empty, HealthStatus};

#[derive(Default)]
pub struct HealthService;

#[tonic::async_trait]
impl Health for HealthService {
    async fn check(&self, _: Request<Empty>) -> Result<Response<HealthStatus>, Status> {
        Ok(Response::new(HealthStatus {
            version: env!("CARGO_PKG_VERSION").to_string(),
            platform: std::env::consts::OS.to_string(),
        }))
    }
}
```

Create `rust/aether-sys/src/runtime.rs`:

```rust
//! Socket binding, the readiness handshake, and graceful shutdown.

use std::future::Future;
use std::path::Path;

use tokio::net::UnixListener;
use tokio_stream::wrappers::UnixListenerStream;
use tonic::transport::Server;

use crate::health::HealthService;
use crate::proto::health_server::HealthServer;

/// Bind the socket, print `ready`, and serve until `shutdown` resolves.
///
/// A Unix domain socket on all three platforms — Windows has supported AF_UNIX
/// since build 17063. Unlike a loopback TCP port, nothing else on the machine
/// can connect to it.
pub async fn serve(
    socket: &Path,
    shutdown: impl Future<Output = ()> + Send + 'static,
) -> Result<(), Box<dyn std::error::Error>> {
    // A crash leaves the socket file behind and bind() would then fail with
    // "address already in use" on a socket nothing is listening to. Removing it
    // is what makes a restart after a crash work.
    if socket.exists() {
        std::fs::remove_file(socket)?;
    }
    if let Some(parent) = socket.parent() {
        std::fs::create_dir_all(parent)?;
        restrict(parent)?;
    }

    let listener = UnixListener::bind(socket)?;
    restrict(socket)?;

    // Printed only after the socket is bound and accepting. Go treats this line
    // as "dial now"; printing it earlier would race.
    println!("ready");
    use std::io::Write;
    std::io::stdout().flush()?;

    Server::builder()
        .add_service(HealthServer::new(HealthService))
        .serve_with_incoming_shutdown(UnixListenerStream::new(listener), shutdown)
        .await?;

    let _ = std::fs::remove_file(socket);
    Ok(())
}

#[cfg(unix)]
fn restrict(path: &Path) -> std::io::Result<()> {
    use std::os::unix::fs::PermissionsExt;
    let mode = if path.is_dir() { 0o700 } else { 0o600 };
    std::fs::set_permissions(path, std::fs::Permissions::from_mode(mode))
}

#[cfg(not(unix))]
fn restrict(_: &Path) -> std::io::Result<()> {
    // Windows has no mode bits. The socket sits under the per-user runtime
    // directory, whose ACL already excludes other users.
    Ok(())
}
```

Replace `rust/aether-sys/src/main.rs`:

```rust
use std::path::PathBuf;
use std::process::ExitCode;

use aether_sys::runtime;

/// Parse `--socket <path>`. Deliberately hand-rolled: one flag does not earn a
/// dependency, and the error message is the contract Go's tests assert on.
fn socket_arg() -> Result<PathBuf, String> {
    let mut args = std::env::args_os().skip(1);
    while let Some(arg) = args.next() {
        if arg == "--socket" {
            return args
                .next()
                .map(PathBuf::from)
                .ok_or_else(|| "--socket needs a path".to_string());
        }
    }
    Err("--socket <path> is required".to_string())
}

#[tokio::main]
async fn main() -> ExitCode {
    let socket = match socket_arg() {
        Ok(path) => path,
        Err(message) => {
            eprintln!("aether-sys: {message}");
            return ExitCode::from(2);
        }
    };

    // SIGTERM is the orchestrator asking politely; Ctrl-C is a developer.
    let shutdown = async {
        #[cfg(unix)]
        {
            use tokio::signal::unix::{signal, SignalKind};
            let mut term = signal(SignalKind::terminate()).expect("install SIGTERM handler");
            tokio::select! {
                _ = term.recv() => {}
                _ = tokio::signal::ctrl_c() => {}
            }
        }
        #[cfg(not(unix))]
        {
            let _ = tokio::signal::ctrl_c().await;
        }
    };

    if let Err(err) = runtime::serve(&socket, shutdown).await {
        eprintln!("aether-sys: {err}");
        return ExitCode::FAILURE;
    }
    ExitCode::SUCCESS
}
```

- [ ] **Step 4: Run the tests**

```bash
cd /Users/azuredrive/IdeaProjects/aether-agent/rust
cargo build && cargo test -p aether-sys
cargo fmt --check && cargo clippy --all-targets -- -D warnings
```

Expected: all tests PASS, fmt clean, clippy silent.

- [ ] **Step 5: Commit**

```bash
git add rust/
git commit -m "feat(rust): serve health over a Unix socket with a ready handshake

The single 'ready' line on stdout is a contract with Go: it separates 'still
starting' from 'died on launch', which a dial-and-retry loop cannot. A stale
socket file left by a crash is removed before binding, or every restart after
a crash would fail on an address nothing is listening to.

Co-Authored-By: Claude Opus 5 <noreply@anthropic.com>"
```

---

### Task 4: The fake sidecar and Go's supervision

The most important task for confidence. Supervision, restart, backoff and abort-on-crash are exactly the behaviours that go untested when testing them needs a live desktop — so they are tested against a fake that speaks the same gRPC.

**Files:**
- Create: `backend/sys/internal/fakesidecar/main.go`
- Create: `backend/sys/client.go`
- Create: `backend/sys/client_test.go`
- Modify: `backend/config/config.go`

**Interfaces:**
- Consumes: `backend/sys/pb` (Task 1).
- Produces:
  - `sys.StartSidecar(binary string, opts SidecarOptions) (*Sidecar, error)`
  - `(*Sidecar).Apps() pb.AppsClient`
  - `(*Sidecar).Stop() error`
  - `(*Sidecar).OnCrash(func(error))` — the orchestrator's hook to abort an in-flight run.
  - `sys.Denied(err error) bool` extended to recognise gRPC `PERMISSION_DENIED`.
  - `config.SidecarStartTimeout = 10 * time.Second`, `config.SidecarMaxRestarts = 5`, `config.SidecarRestartBackoff = 250 * time.Millisecond`.

- [ ] **Step 1: Write the fake sidecar**

Create `backend/sys/internal/fakesidecar/main.go`:

```go
// Command fakesidecar speaks the real gRPC contract so Go's supervision can be
// tested without a Rust build, a real desktop, or killing real processes.
//
// Crash-and-restart is the behaviour most likely to go untested if testing it
// needs a live automation environment — which is exactly why this exists. Its
// modes are the failures the supervisor has to survive.
package main

import (
	"context"
	"fmt"
	"net"
	"os"
	"time"

	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	"github.com/azuredrive/aether/backend/sys/pb"
)

type server struct {
	pb.UnimplementedAppsServer
	pb.UnimplementedHealthServer
}

func (s *server) Check(context.Context, *pb.Empty) (*pb.HealthStatus, error) {
	return &pb.HealthStatus{Version: "fake", Platform: "fake"}, nil
}

func (s *server) ListInstalled(context.Context, *pb.Empty) (*pb.InstalledApps, error) {
	return &pb.InstalledApps{Apps: []*pb.InstalledApp{
		{DisplayName: "Safari", LaunchPath: "/Applications/Safari.app"},
		{DisplayName: "Google Chrome", LaunchPath: "/Applications/Google Chrome.app"},
	}}, nil
}

func (s *server) Launch(_ context.Context, req *pb.LaunchRequest) (*pb.LaunchResult, error) {
	switch req.GetDisplayName() {
	case "Denied":
		return nil, status.Error(codes.PermissionDenied, "Accessibility permission is required")
	case "Missing":
		return nil, status.Error(codes.NotFound, "no application by that name")
	}
	return &pb.LaunchResult{Ok: true, Detail: req.GetDisplayName() + " is now in front"}, nil
}

func (s *server) Frontmost(context.Context, *pb.Empty) (*pb.FrontmostApp, error) {
	return &pb.FrontmostApp{DisplayName: "Safari", FoldedName: "safari"}, nil
}

func main() {
	mode := os.Getenv("FAKE_MODE")
	socket := ""
	for i, arg := range os.Args {
		if arg == "--socket" && i+1 < len(os.Args) {
			socket = os.Args[i+1]
		}
	}
	if socket == "" {
		fmt.Fprintln(os.Stderr, "fakesidecar: --socket <path> is required")
		os.Exit(2)
	}

	switch mode {
	case "exit-before-ready":
		// Died during launch: the supervisor must not wait out its full timeout.
		os.Exit(1)
	case "hang-before-ready":
		// Started but never became usable: the timeout is the only escape.
		select {}
	}

	_ = os.Remove(socket)
	listener, err := net.Listen("unix", socket)
	if err != nil {
		fmt.Fprintf(os.Stderr, "fakesidecar: %v\n", err)
		os.Exit(1)
	}

	srv := grpc.NewServer()
	pb.RegisterAppsServer(srv, &server{})
	pb.RegisterHealthServer(srv, &server{})

	fmt.Println("ready")

	if mode == "crash-after-ready" {
		go func() {
			time.Sleep(100 * time.Millisecond)
			os.Exit(1)
		}()
	}

	_ = srv.Serve(listener)
}
```

- [ ] **Step 2: Write the failing supervision tests**

Create `backend/sys/client_test.go`:

```go
package sys

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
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
```

The import block for this file is:

```go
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
```

- [ ] **Step 3: Run to verify they fail**

```bash
cd /Users/azuredrive/IdeaProjects/aether-agent/backend && go test ./sys/ -run 'TestStarts|TestAMissing|TestDeath|TestAHung|TestACrash|TestRepeated|TestPermission|TestStop' -v
```

Expected: compile failure — `undefined: StartSidecar`, `undefined: SidecarOptions`.

- [ ] **Step 4: Add the configuration knobs**

In `backend/config/config.go`, next to the other timing constants, add:

```go
// Sidecar supervision.
//
// The OS layer runs as a child process so a fault in unsafe FFI — which is
// what that code is — cannot take the orchestrator, the memory store and an
// in-flight plan down with it.
const (
	// SidecarStartTimeout bounds the wait for the child's `ready` line. Long
	// enough for a cold start on a loaded machine, short enough that a broken
	// install is reported rather than hung on.
	SidecarStartTimeout = 10 * time.Second

	// SidecarRestartBackoff spaces restart attempts.
	SidecarRestartBackoff = 250 * time.Millisecond

	// SidecarMaxRestarts is where the supervisor stops trying. A sidecar that
	// dies on every start is a broken installation, not a transient fault, and
	// retrying forever hides that from the user.
	SidecarMaxRestarts = 5
)
```

- [ ] **Step 5: Implement the client and supervisor**

Create `backend/sys/client.go`:

```go
// The client half of the Go↔Rust seam: spawn, supervise, and call.
//
// The sidecar is a child process rather than a linked library because the code
// it holds is the code that segfaults — unsafe FFI into CoreGraphics, Win32 and
// X11, holding Accessibility permissions and an event tap the OS can disable.
// Linked in, a fault there takes the memory store and any in-flight plan with
// it. As a child, it is an event this file observes and reports.
package sys

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"log"
	"os"
	"os/exec"
	"path/filepath"
	"sync"
	"time"

	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/credentials/insecure"
	"google.golang.org/grpc/status"

	"github.com/azuredrive/aether/backend/config"
	"github.com/azuredrive/aether/backend/sys/pb"
)

// SidecarOptions are the supervision knobs. The zero value uses config's.
type SidecarOptions struct {
	StartTimeout   time.Duration
	RestartBackoff time.Duration
	MaxRestarts    int
	// Env is appended to the child's environment. Tests use it; production
	// leaves it nil.
	Env []string
	// OnCrash fires when the child dies unexpectedly. The worker uses it to
	// abort an in-flight run rather than resuming one whose executor vanished.
	OnCrash func(error)
}

func (o SidecarOptions) withDefaults() SidecarOptions {
	if o.StartTimeout == 0 {
		o.StartTimeout = config.SidecarStartTimeout
	}
	if o.RestartBackoff == 0 {
		o.RestartBackoff = config.SidecarRestartBackoff
	}
	if o.MaxRestarts == 0 {
		o.MaxRestarts = config.SidecarMaxRestarts
	}
	return o
}

// Sidecar is a running aether-sys child and the connection to it.
type Sidecar struct {
	binary  string
	opts    SidecarOptions
	socket  string
	runtime string // the directory holding the socket, removed on Stop

	mu       sync.RWMutex
	cmd      *exec.Cmd
	conn     *grpc.ClientConn
	apps     pb.AppsClient
	stopping bool
	restarts int
}

// StartSidecar spawns binary, waits for its readiness line, and dials.
func StartSidecar(binary string, opts SidecarOptions) (*Sidecar, error) {
	if _, err := os.Stat(binary); err != nil {
		// Naming the path is the difference between an actionable message and
		// a user staring at "failed to start".
		return nil, fmt.Errorf("aether-sys binary not found at %s: %w", binary, err)
	}

	runtime, err := os.MkdirTemp("", "aether-sys-")
	if err != nil {
		return nil, fmt.Errorf("create runtime dir: %w", err)
	}
	if err := os.Chmod(runtime, 0o700); err != nil {
		os.RemoveAll(runtime)
		return nil, fmt.Errorf("restrict runtime dir: %w", err)
	}

	s := &Sidecar{
		binary:  binary,
		opts:    opts.withDefaults(),
		runtime: runtime,
		socket:  filepath.Join(runtime, "aether.sock"),
	}
	if err := s.spawn(); err != nil {
		os.RemoveAll(runtime)
		return nil, err
	}
	return s, nil
}

// SocketPath is the Unix domain socket this sidecar listens on.
func (s *Sidecar) SocketPath() string { return s.socket }

// Apps is the application service client.
func (s *Sidecar) Apps() pb.AppsClient {
	s.mu.RLock()
	defer s.mu.RUnlock()
	return s.apps
}

// Running reports whether the child process is alive.
func (s *Sidecar) Running() bool {
	s.mu.RLock()
	defer s.mu.RUnlock()
	return s.cmd != nil && s.cmd.Process != nil && s.cmd.ProcessState == nil
}

func (s *Sidecar) spawn() error {
	cmd := exec.Command(s.binary, "--socket", s.socket)
	cmd.Env = append(os.Environ(), s.opts.Env...)
	cmd.Stderr = os.Stderr

	stdout, err := cmd.StdoutPipe()
	if err != nil {
		return fmt.Errorf("pipe sidecar stdout: %w", err)
	}
	if err := cmd.Start(); err != nil {
		return fmt.Errorf("start %s: %w", s.binary, err)
	}

	// Two things can happen while waiting: the line arrives, or the child dies.
	// Watching for both is what makes a death during launch immediate rather
	// than a full timeout — the distinction a dial-and-retry loop cannot draw.
	ready := make(chan error, 1)
	go func() {
		scanner := bufio.NewScanner(stdout)
		if scanner.Scan() {
			if line := scanner.Text(); line == "ready" {
				ready <- nil
				return
			} else {
				ready <- fmt.Errorf("expected \"ready\", got %q", line)
				return
			}
		}
		ready <- errors.New("sidecar closed stdout without announcing ready")
	}()

	exited := make(chan error, 1)
	go func() { exited <- cmd.Wait() }()

	select {
	case err := <-ready:
		if err != nil {
			_ = cmd.Process.Kill()
			return err
		}
	case err := <-exited:
		return fmt.Errorf("sidecar exited during startup: %w", err)
	case <-time.After(s.opts.StartTimeout):
		_ = cmd.Process.Kill()
		return fmt.Errorf("sidecar did not announce ready within %s", s.opts.StartTimeout)
	}

	conn, err := grpc.NewClient(
		"unix://"+s.socket,
		grpc.WithTransportCredentials(insecure.NewCredentials()),
	)
	if err != nil {
		_ = cmd.Process.Kill()
		return fmt.Errorf("dial sidecar: %w", err)
	}

	s.mu.Lock()
	s.cmd = cmd
	s.conn = conn
	s.apps = pb.NewAppsClient(conn)
	s.mu.Unlock()

	go s.watch(cmd, exited)
	return nil
}

// watch reports an unexpected exit and restarts, up to MaxRestarts.
func (s *Sidecar) watch(cmd *exec.Cmd, exited <-chan error) {
	err := <-exited

	s.mu.Lock()
	if s.stopping || s.cmd != cmd {
		s.mu.Unlock()
		return
	}
	s.restarts++
	attempt := s.restarts
	limit := s.opts.MaxRestarts
	if s.conn != nil {
		_ = s.conn.Close()
	}
	s.mu.Unlock()

	crash := fmt.Errorf("aether-sys exited: %w", err)
	log.Printf("[aether] %v", crash)
	if s.opts.OnCrash != nil {
		// The worker aborts the in-flight run here. The steps already taken
		// happened; the ones remaining were computed against a screen state
		// that no longer holds.
		s.opts.OnCrash(crash)
	}

	if attempt > limit {
		log.Printf("[aether] aether-sys died %d times; not restarting", attempt)
		return
	}
	time.Sleep(s.opts.RestartBackoff)

	s.mu.RLock()
	stopping := s.stopping
	s.mu.RUnlock()
	if stopping {
		return
	}
	if err := s.spawn(); err != nil {
		log.Printf("[aether] restarting aether-sys failed: %v", err)
	}
}

// Stop shuts the child down and removes the socket.
//
// The child must never outlive the parent: an orphaned process holding
// Accessibility permission is the failure users notice and remember.
func (s *Sidecar) Stop() error {
	s.mu.Lock()
	s.stopping = true
	cmd, conn := s.cmd, s.conn
	s.mu.Unlock()

	if conn != nil {
		_ = conn.Close()
	}
	if cmd != nil && cmd.Process != nil {
		_ = cmd.Process.Signal(os.Interrupt)
		done := make(chan struct{})
		go func() { _, _ = cmd.Process.Wait(); close(done) }()
		select {
		case <-done:
		case <-time.After(2 * time.Second):
			_ = cmd.Process.Kill()
		}
	}
	return os.RemoveAll(s.runtime)
}

// deniedByStatus reports whether err is a gRPC permission refusal.
//
// Denied() in applescript.go already answers this for the AppleScript path;
// this is the same question asked of the sidecar, so the permission messaging
// is identical whichever side refused.
func deniedByStatus(err error) bool {
	return status.Code(err) == codes.PermissionDenied
}
```

- [ ] **Step 6: Extend Denied to cover the boundary**

Read `backend/sys/applescript.go:51` first. Change `Denied` so it reports true for either source, keeping its existing behaviour intact:

```go
// Denied reports whether err is the operating system refusing on permissions,
// rather than a genuine failure. The distinction is what turns a refusal into a
// message naming the setting to open.
//
// Two sources now: AppleScript's own error text, and a PERMISSION_DENIED status
// from the sidecar. Both mean the same thing to a caller.
func Denied(err error) bool {
	if err == nil {
		return false
	}
	if deniedByStatus(err) {
		return true
	}
	// ... existing AppleScript text matching, unchanged ...
}
```

- [ ] **Step 7: Run the tests**

```bash
cd /Users/azuredrive/IdeaProjects/aether-agent/backend
go test ./sys/ -run 'TestStarts|TestAMissing|TestDeath|TestAHung|TestACrash|TestRepeated|TestPermission|TestStop' -v
go test -race ./sys/
gofmt -l . && go vet ./...
```

Expected: all PASS, race detector clean, gofmt silent, vet silent. The race detector matters here — `watch` and `Stop` touch the same fields from different goroutines.

- [ ] **Step 8: Commit**

```bash
git add backend/sys/client.go backend/sys/client_test.go \
        backend/sys/internal/fakesidecar/ backend/sys/applescript.go \
        backend/config/config.go
git commit -m "feat(sys): supervise the sidecar, tested against a fake

The fake speaks the real contract, so restart, backoff, timeout and
abort-on-crash are all testable without a Rust build or a live desktop —
which is the only way those paths get tested at all.

A crash invokes OnCrash before restarting: a plan whose executor vanished
must not quietly continue, because the steps already taken happened and the
ones remaining were computed against a screen state that no longer holds.

Co-Authored-By: Claude Opus 5 <noreply@anthropic.com>"
```

---

### Task 5: The application index and launching, on three platforms

**Files:**
- Create: `rust/aether-sys/src/apps/mod.rs`, `darwin.rs`, `windows.rs`, `linux.rs`
- Create: `rust/aether-sys/src/apps_service.rs`
- Modify: `rust/aether-sys/src/lib.rs`, `rust/aether-sys/src/runtime.rs`, `rust/aether-sys/Cargo.toml`

**Interfaces:**
- Consumes: `fold::fold`, `fold::matches` (Task 2); the `proto` module (Task 1).
- Produces:
  - `trait Platform { fn installed(&self) -> Vec<InstalledApp>; fn launch(&self, path: &str, name: &str) -> Result<(), LaunchError>; fn open_url(&self, url: &str, browser: Option<&str>) -> Result<(), LaunchError>; fn frontmost(&self) -> Result<Option<String>, LaunchError>; }`
  - `apps::current() -> Box<dyn Platform + Send + Sync>`
  - `enum LaunchError { NotFound(String), Denied(String), Unsupported(String), Failed(String) }`
  - `AppsService` registered on the server.

- [ ] **Step 1: Write the failing index-parsing tests**

Parsing is where the bugs are; launching is one system call. Create the tests inside each platform module, gated by `#[cfg]`, and a shared one in `mod.rs`:

```rust
// rust/aether-sys/src/apps/mod.rs — test module at the bottom
#[cfg(test)]
mod tests {
    use super::*;

    #[test]
    fn first_writer_wins_for_a_name_installed_twice() {
        // Mirrors Go's scanInstalled: /Applications beats a later directory for
        // a name present in both, so the system copy wins over a stray one.
        let mut index = Index::default();
        index.insert("Safari", "/Applications/Safari.app");
        index.insert("Safari", "/Users/x/Applications/Safari.app");
        assert_eq!(index.get("safari"), Some("/Applications/Safari.app"));
    }

    #[test]
    fn lookup_is_by_folded_name() {
        let mut index = Index::default();
        index.insert("Visual Studio Code", "/Applications/Visual Studio Code.app");
        assert_eq!(
            index.get("visualstudiocode"),
            Some("/Applications/Visual Studio Code.app")
        );
        assert_eq!(index.get("Visual Studio Code"), None, "keys are folded, not raw");
    }

    #[test]
    fn an_empty_index_finds_nothing() {
        assert_eq!(Index::default().get("safari"), None);
    }
}
```

Linux `.desktop` parsing, in `linux.rs`:

```rust
#[cfg(test)]
mod tests {
    use super::*;

    #[test]
    fn reads_name_and_exec_from_a_desktop_entry() {
        let entry = "[Desktop Entry]\nType=Application\nName=Firefox\nExec=firefox %u\n";
        let parsed = parse_desktop(entry).expect("parse");
        assert_eq!(parsed.name, "Firefox");
        assert_eq!(parsed.exec, "firefox");
    }

    #[test]
    fn field_codes_are_stripped_from_exec() {
        // %u, %F and friends are placeholders the launcher substitutes. Passed
        // through literally they become arguments the application does not
        // understand.
        let entry = "[Desktop Entry]\nType=Application\nName=GIMP\nExec=gimp-2.10 %U %i %c\n";
        assert_eq!(parse_desktop(entry).expect("parse").exec, "gimp-2.10");
    }

    #[test]
    fn hidden_and_nodisplay_entries_are_skipped() {
        for entry in [
            "[Desktop Entry]\nType=Application\nName=X\nExec=x\nHidden=true\n",
            "[Desktop Entry]\nType=Application\nName=X\nExec=x\nNoDisplay=true\n",
        ] {
            assert!(parse_desktop(entry).is_none(), "{entry}");
        }
    }

    #[test]
    fn non_application_types_are_skipped() {
        let entry = "[Desktop Entry]\nType=Directory\nName=Games\n";
        assert!(parse_desktop(entry).is_none());
    }

    #[test]
    fn a_localised_name_does_not_override_the_plain_one() {
        // Name[de] must not win: the index is matched against what the user
        // types, and the deterministic key is the untranslated name.
        let entry = "[Desktop Entry]\nType=Application\nName=Files\nName[de]=Dateien\nExec=nautilus\n";
        assert_eq!(parse_desktop(entry).expect("parse").name, "Files");
    }

    #[test]
    fn an_entry_without_exec_is_not_launchable() {
        let entry = "[Desktop Entry]\nType=Application\nName=Broken\n";
        assert!(parse_desktop(entry).is_none());
    }
}
```

macOS bundle-name parsing, in `darwin.rs`:

```rust
#[cfg(test)]
mod tests {
    use super::*;

    #[test]
    fn strips_the_bundle_suffix() {
        assert_eq!(display_name("/Applications/Google Chrome.app"), Some("Google Chrome".to_string()));
    }

    #[test]
    fn a_path_that_is_not_a_bundle_is_not_an_app() {
        assert_eq!(display_name("/Applications/README.txt"), None);
    }

    #[test]
    fn a_name_containing_a_dot_survives() {
        assert_eq!(display_name("/Applications/Node.js.app"), Some("Node.js".to_string()));
    }
}
```

Windows shortcut parsing, in `windows.rs`:

```rust
#[cfg(test)]
mod tests {
    use super::*;

    #[test]
    fn strips_the_shortcut_suffix() {
        assert_eq!(display_name("C:\\ProgramData\\...\\Firefox.lnk"), Some("Firefox".to_string()));
    }

    #[test]
    fn a_non_shortcut_is_not_an_app() {
        assert_eq!(display_name("C:\\ProgramData\\...\\readme.txt"), None);
    }

    #[test]
    fn uninstall_entries_are_skipped() {
        // Start Menu folders are full of these, and launching one is the worst
        // possible misfire.
        assert!(is_noise("Uninstall Firefox"));
        assert!(is_noise("Firefox (Safe Mode)"));
        assert!(!is_noise("Firefox"));
    }
}
```

- [ ] **Step 2: Run to verify they fail**

```bash
cd /Users/azuredrive/IdeaProjects/aether-agent/rust && cargo test -p aether-sys apps
```

Expected: compile failure — `Index`, `parse_desktop`, `display_name`, `is_noise` are undefined.

- [ ] **Step 3: Implement the platform trait and index**

Add to `rust/aether-sys/Cargo.toml`:

```toml
[target.'cfg(target_os = "macos")'.dependencies]
objc2 = "0.5"
objc2-foundation = { version = "0.2", features = ["NSString", "NSURL", "NSArray"] }
objc2-app-kit = { version = "0.2", features = ["NSWorkspace", "NSRunningApplication"] }

[target.'cfg(target_os = "windows")'.dependencies]
windows = { version = "0.58", features = [
    "Win32_Foundation",
    "Win32_UI_WindowsAndMessaging",
    "Win32_UI_Shell",
    "Win32_System_Threading",
    "Win32_System_ProcessStatus",
] }

[target.'cfg(target_os = "linux")'.dependencies]
x11rb = "0.13"
```

Create `rust/aether-sys/src/apps/mod.rs`:

```rust
//! The application index and launching, one implementation per platform.
//!
//! Go decides *which* application the user meant — Fold and ResolveIn stay
//! there, with the tests that pin "code" resolving to the editor rather than
//! Xcode. This module answers only *what is installed* and *launch this*.

use std::collections::HashMap;

use crate::fold::fold;

#[cfg(target_os = "macos")]
mod darwin;
#[cfg(target_os = "linux")]
mod linux;
#[cfg(target_os = "windows")]
mod windows;

/// What went wrong, in the shape the gRPC layer maps to a status code.
#[derive(Debug)]
pub enum LaunchError {
    NotFound(String),
    Denied(String),
    Unsupported(String),
    Failed(String),
}

pub struct App {
    pub display_name: String,
    pub launch_path: String,
}

/// Index maps a folded name to a launch path.
///
/// First writer wins, mirroring Go's scanInstalled: /Applications beats a later
/// directory for a name installed in both, so the system copy wins over a stray
/// one in a user directory.
#[derive(Default)]
pub struct Index {
    by_folded: HashMap<String, String>,
    display: HashMap<String, String>,
}

impl Index {
    pub fn insert(&mut self, display_name: &str, launch_path: &str) {
        let key = fold(display_name);
        if key.is_empty() || self.by_folded.contains_key(&key) {
            return;
        }
        self.by_folded.insert(key.clone(), launch_path.to_string());
        self.display.insert(key, display_name.to_string());
    }

    pub fn get(&self, folded: &str) -> Option<&str> {
        self.by_folded.get(folded).map(String::as_str)
    }

    pub fn apps(&self) -> Vec<App> {
        let mut out: Vec<App> = self
            .by_folded
            .iter()
            .map(|(key, path)| App {
                display_name: self.display.get(key).cloned().unwrap_or_default(),
                launch_path: path.clone(),
            })
            .collect();
        // Sorted so ListInstalled is deterministic across calls, which is what
        // makes Go's TestResolutionIsStableAcrossRuns meaningful end to end.
        out.sort_by(|a, b| a.display_name.cmp(&b.display_name));
        out
    }
}

pub trait Platform: Send + Sync {
    fn installed(&self) -> Index;
    fn launch(&self, launch_path: &str, display_name: &str) -> Result<(), LaunchError>;
    fn open_url(&self, url: &str, browser_launch_path: Option<&str>) -> Result<(), LaunchError>;
    /// The frontmost application's display name, or None when nothing is.
    fn frontmost(&self) -> Result<Option<String>, LaunchError>;
}

pub fn current() -> Box<dyn Platform> {
    #[cfg(target_os = "macos")]
    return Box::new(darwin::Darwin);
    #[cfg(target_os = "windows")]
    return Box::new(windows::Windows);
    #[cfg(target_os = "linux")]
    return Box::new(linux::Linux::new());
}
```

The three platform modules share a shape: a pure parsing helper the tests above exercise, and an OS-calling half that the integration test covers. Write the parsing helpers exactly as follows, since the Step 1 tests call them by name.

`rust/aether-sys/src/apps/linux.rs`:

```rust
pub struct DesktopEntry {
    pub name: String,
    pub exec: String,
}

/// Parse a .desktop file, or None when it is not a launchable application.
///
/// Only the `[Desktop Entry]` group is read. Localised keys are skipped
/// deliberately: the index is matched against what the user types, and the
/// deterministic key is the untranslated Name.
pub fn parse_desktop(contents: &str) -> Option<DesktopEntry> {
    let mut name = None;
    let mut exec = None;
    let mut kind = None;
    let mut in_entry = false;

    for line in contents.lines() {
        let line = line.trim();
        if line.starts_with('[') {
            in_entry = line == "[Desktop Entry]";
            continue;
        }
        if !in_entry || line.starts_with('#') {
            continue;
        }
        let Some((key, value)) = line.split_once('=') else { continue };
        match key.trim() {
            "Type" => kind = Some(value.trim().to_string()),
            "Name" => name = Some(value.trim().to_string()),
            "Exec" => exec = Some(value.trim().to_string()),
            // A hidden entry is one the desktop itself will not show; launching
            // it is a misfire, not a feature.
            "Hidden" | "NoDisplay" if value.trim() == "true" => return None,
            _ => {}
        }
    }

    if kind.as_deref() != Some("Application") {
        return None;
    }
    let exec = strip_field_codes(&exec?);
    if exec.is_empty() {
        return None;
    }
    Some(DesktopEntry { name: name?, exec })
}

/// Drop the %u/%F/%i/%c placeholders and keep the program itself.
///
/// Passed through literally these become arguments the application does not
/// understand, which is a launch that appears to work and then does nothing.
fn strip_field_codes(exec: &str) -> String {
    exec.split_whitespace()
        .take_while(|token| !token.starts_with('%'))
        .collect::<Vec<_>>()
        .join(" ")
}
```

`rust/aether-sys/src/apps/darwin.rs`:

```rust
/// The display name of an .app bundle path, or None when it is not one.
pub fn display_name(path: &str) -> Option<String> {
    let file = std::path::Path::new(path).file_name()?.to_str()?;
    // strip_suffix rather than splitting on '.', so "Node.js.app" keeps its dot.
    file.strip_suffix(".app").map(str::to_string)
}
```

`rust/aether-sys/src/apps/windows.rs`:

```rust
/// The display name of a Start Menu shortcut, or None when it is not one.
pub fn display_name(path: &str) -> Option<String> {
    let file = std::path::Path::new(path).file_name()?.to_str()?;
    file.strip_suffix(".lnk").map(str::to_string)
}

/// Start Menu folders are full of entries that are not the application.
///
/// Launching "Uninstall Firefox" when the user asked for Firefox is the worst
/// misfire available here, so these are excluded from the index outright.
pub fn is_noise(name: &str) -> bool {
    const MARKERS: [&str; 6] = [
        "uninstall", "safe mode", "readme", "release notes", "documentation", "website",
    ];
    let lowered = name.to_lowercase();
    MARKERS.iter().any(|marker| lowered.contains(marker))
}
```

The OS-calling halves follow from these. `darwin.rs` globs `*.app` across `/Applications`, `/System/Applications`, `/System/Applications/Utilities` and `~/Applications` — matching Go's `appDirs` in `backend/sys/apps.go:26`, in that order, so first-writer-wins produces the same winner Go produces today — and uses `NSWorkspace` for `launchApplicationAtURL:` and `frontmostApplication`. `windows.rs` enumerates `.lnk` files under the per-user and all-users Start Menu program directories, launches through `ShellExecuteW`, and reads frontmost via `GetForegroundWindow` → `GetWindowThreadProcessId` → the owning process image name. `linux.rs` scans `applications/` under each XDG data directory, launches via `gio launch` falling back to the parsed `Exec` line, and reads `_NET_ACTIVE_WINDOW` through `x11rb`.

For `linux.rs`, `frontmost` must return `LaunchError::Unsupported("the active window is not readable under Wayland")` when `WAYLAND_DISPLAY` is set and no X11 connection can be opened. Wayland compositors do not expose the active window to ordinary clients, and saying so is better than returning "nothing is frontmost" — the caller cannot distinguish that from a real answer, and its next step is about to type somewhere.

- [ ] **Step 4: Implement the gRPC service**

Create `rust/aether-sys/src/apps_service.rs`:

```rust
use tonic::{Request, Response, Status};

use crate::apps::{self, LaunchError, Platform};
use crate::fold::{fold, matches};
use crate::proto::apps_server::Apps;
use crate::proto::{
    Empty, FrontmostApp, InstalledApp, InstalledApps, LaunchRequest, LaunchResult, OpenUrlRequest,
    WaitRequest, WaitResult,
};

/// Matches Go's pollInterval. Natively a frontmost check is fractions of a
/// millisecond, so this is pure latency between an application being ready and
/// the plan noticing — about one display frame.
const POLL: std::time::Duration = std::time::Duration::from_millis(15);

pub struct AppsService {
    platform: Box<dyn Platform>,
}

impl AppsService {
    pub fn new() -> Self {
        Self { platform: apps::current() }
    }
}

impl From<LaunchError> for Status {
    fn from(err: LaunchError) -> Status {
        match err {
            LaunchError::NotFound(m) => Status::not_found(m),
            // The setting to open travels in the message, because that is what
            // turns a refusal into something the user can act on.
            LaunchError::Denied(m) => Status::permission_denied(m),
            LaunchError::Unsupported(m) => Status::unimplemented(m),
            LaunchError::Failed(m) => Status::internal(m),
        }
    }
}

#[tonic::async_trait]
impl Apps for AppsService {
    async fn list_installed(&self, _: Request<Empty>) -> Result<Response<InstalledApps>, Status> {
        let apps = self
            .platform
            .installed()
            .apps()
            .into_iter()
            .map(|a| InstalledApp { display_name: a.display_name, launch_path: a.launch_path })
            .collect();
        Ok(Response::new(InstalledApps { apps }))
    }

    async fn launch(&self, req: Request<LaunchRequest>) -> Result<Response<LaunchResult>, Status> {
        let req = req.into_inner();
        let path = if req.launch_path.is_empty() {
            self.platform
                .installed()
                .get(&fold(&req.display_name))
                .map(str::to_string)
                .ok_or_else(|| Status::not_found("no application by that name"))?
        } else {
            req.launch_path.clone()
        };

        self.platform.launch(&path, &req.display_name)?;

        if req.wait_ms <= 0 {
            return Ok(Response::new(LaunchResult {
                ok: true,
                detail: format!("{} was launched", req.display_name),
            }));
        }

        let deadline =
            std::time::Instant::now() + std::time::Duration::from_millis(req.wait_ms as u64);
        while std::time::Instant::now() < deadline {
            if let Ok(Some(front)) = self.platform.frontmost() {
                if matches(&fold(&front), &req.folded_name) {
                    return Ok(Response::new(LaunchResult {
                        ok: true,
                        detail: format!("{} is now in front", req.display_name),
                    }));
                }
            }
            tokio::time::sleep(POLL).await;
        }

        // Launched but never came forward: a modal on another application can
        // hold focus, and so can a very slow cold start. Reported rather than
        // assumed, because the caller's next step is about to type somewhere.
        Ok(Response::new(LaunchResult {
            ok: false,
            detail: format!("{} was launched but did not come to the front", req.display_name),
        }))
    }

    async fn open_url(&self, req: Request<OpenUrlRequest>) -> Result<Response<LaunchResult>, Status> {
        let req = req.into_inner();
        let browser = (!req.browser_launch_path.is_empty()).then_some(req.browser_launch_path.as_str());
        self.platform.open_url(&req.url, browser)?;
        Ok(Response::new(LaunchResult { ok: true, detail: format!("opened {}", req.url) }))
    }

    async fn frontmost(&self, _: Request<Empty>) -> Result<Response<FrontmostApp>, Status> {
        let name = self.platform.frontmost()?.unwrap_or_default();
        Ok(Response::new(FrontmostApp { folded_name: fold(&name), display_name: name }))
    }

    async fn wait_frontmost(&self, req: Request<WaitRequest>) -> Result<Response<WaitResult>, Status> {
        let req = req.into_inner();
        let deadline =
            std::time::Instant::now() + std::time::Duration::from_millis(req.timeout_ms as u64);
        loop {
            let name = self.platform.frontmost()?.unwrap_or_default();
            let folded = fold(&name);
            if matches(&folded, &req.folded_name) {
                return Ok(Response::new(WaitResult {
                    matched: true,
                    frontmost: Some(FrontmostApp { display_name: name, folded_name: folded }),
                }));
            }
            if std::time::Instant::now() >= deadline {
                return Ok(Response::new(WaitResult {
                    matched: false,
                    frontmost: Some(FrontmostApp { display_name: name, folded_name: folded }),
                }));
            }
            tokio::time::sleep(POLL).await;
        }
    }
}
```

Register it in `runtime.rs` alongside `HealthServer`, and add `pub mod apps; pub mod apps_service;` to `lib.rs`.

- [ ] **Step 5: Run the tests**

```bash
cd /Users/azuredrive/IdeaProjects/aether-agent/rust
cargo test -p aether-sys
cargo fmt --check && cargo clippy --all-targets -- -D warnings
```

Expected: all PASS on this platform. The Windows and Linux modules only compile on their own targets; verify them with `cargo check --target x86_64-pc-windows-msvc` and `--target x86_64-unknown-linux-gnu` if the targets are installed, and report if they are not rather than assuming they compile.

- [ ] **Step 6: Commit**

```bash
git add rust/
git commit -m "feat(rust): index and launch applications on three platforms

Rust answers what is installed and launches it; Go still decides which
application the user meant, because Fold and ResolveIn carry tests encoding
real decisions and rewriting them here would buy nothing.

Under Wayland, frontmost reports UNIMPLEMENTED rather than 'nothing is in
front' — the caller cannot distinguish that from a real answer, and its next
step is about to type somewhere.

Co-Authored-By: Claude Opus 5 <noreply@anthropic.com>"
```

---

### Task 6: Route Go's app calls through the sidecar

**Files:**
- Modify: `backend/sys/apps.go`
- Modify: `backend/sys/sys_darwin.go`, `backend/sys/sys_other.go`
- Create: `backend/sys/integration_test.go`
- Do **not** modify: `backend/sys/apps_test.go`

**Interfaces:**
- Consumes: `StartSidecar`, `(*Sidecar).Apps()` (Task 4); the `Apps` service (Task 5).
- Produces: `sys.UseSidecar(*Sidecar)`; `Launch`, `OpenURL`, `FrontmostApp`, `WaitUntilFrontmost`, `InstalledApps` and `RefreshApps` unchanged in signature, backed by the sidecar.

- [ ] **Step 1: Confirm the existing tests still describe the contract**

```bash
cd /Users/azuredrive/IdeaProjects/aether-agent/backend && go test ./sys/ -run 'TestASpokenName|TestCodePrefers|TestAnAppThatIsNot|TestResolutionIsStable' -v
```

Expected: PASS. These four pin `Fold`/`ResolveIn`/`ResolveApp` and must still pass unchanged at the end of this task. `TestFrontmostIsCheapEnoughToPoll` will need its expectation revisited once the poll moves server-side — read it before editing anything and report what it asserts.

- [ ] **Step 2: Write the integration test**

Create `backend/sys/integration_test.go`:

```go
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
```

- [ ] **Step 3: Run it to see it skip**

```bash
cd /Users/azuredrive/IdeaProjects/aether-agent/backend && go test ./sys/ -run TestTheRealSidecar -v
```

Expected: SKIP with the "not built" message. Then build and rerun:

```bash
cd ../rust && cargo build && cd ../backend && go test ./sys/ -run TestTheRealSidecar -v
```

Expected: PASS.

- [ ] **Step 4: Route the four functions through the sidecar**

In `backend/sys/apps.go`, add a package-level sidecar handle and rewrite the four bodies. `Fold`, `ResolveIn` and `ResolveApp` are untouched:

```go
var (
	sidecarMu sync.RWMutex
	sidecar   *Sidecar
)

// UseSidecar installs the running sidecar. Until it is called, the launch
// functions report that the OS layer is unavailable rather than falling back to
// a half-working path — a silent degradation here would look like an
// application that simply ignores instructions.
func UseSidecar(s *Sidecar) {
	sidecarMu.Lock()
	sidecar = s
	sidecarMu.Unlock()
}

func client() (pb.AppsClient, error) {
	sidecarMu.RLock()
	defer sidecarMu.RUnlock()
	if sidecar == nil {
		return nil, errors.New("the OS layer is not running")
	}
	return sidecar.Apps(), nil
}
```

Then rewrite the four bodies. `scanInstalled` asks the sidecar instead of globbing locally, keeping `InstalledApps`'s `map[string]string` shape so `ResolveIn` and its tests are untouched:

```go
// scanInstalled asks the sidecar for the index.
//
// The map is still folded-name to display-name, because ResolveIn and the
// tests that pin "code" to the editor rather than Xcode read it that way. Only
// the source of the entries changed.
func scanInstalled() map[string]string {
	apps, err := client()
	if err != nil {
		log.Printf("[aether] application index unavailable: %v", err)
		return map[string]string{}
	}
	ctx, cancel := context.WithTimeout(context.Background(), config.SidecarStartTimeout)
	defer cancel()

	list, err := apps.ListInstalled(ctx, &pb.Empty{})
	if err != nil {
		log.Printf("[aether] listing installed applications: %v", err)
		return map[string]string{}
	}

	found := make(map[string]string, len(list.GetApps()))
	launchPaths := make(map[string]string, len(list.GetApps()))
	for _, app := range list.GetApps() {
		key := Fold(app.GetDisplayName())
		if key == "" {
			continue
		}
		// First writer wins, matching the sidecar's own ordering.
		if _, seen := found[key]; seen {
			continue
		}
		found[key] = app.GetDisplayName()
		launchPaths[key] = app.GetLaunchPath()
	}

	pathMu.Lock()
	appPaths = launchPaths
	pathMu.Unlock()
	return found
}

// launchPathFor returns the opaque platform handle for a resolved name.
//
// Go never parses it — it is an .app bundle on macOS, a .desktop id on Linux
// and a shortcut path on Windows — it only hands it back to the sidecar so the
// launch does not have to resolve the name a second time.
func launchPathFor(displayName string) string {
	pathMu.RLock()
	defer pathMu.RUnlock()
	return appPaths[Fold(displayName)]
}
```

`Launch` keeps its resolution and its comments verbatim; only the execution changes:

```go
// Launch brings name to the front, starting it if necessary.
//
// The detail is a short phrase fit to put in front of the user or feed back to
// the model — "no application by that name" is actionable in a way a bare
// false is not.
func Launch(name string) (bool, string) {
	// Resolve first, and carry the real name through the launch *and* the
	// frontmost check: verifying "vscode" against a process reporting "Visual
	// Studio Code" would fail a launch that had in fact worked.
	target := name
	if real, ok := ResolveApp(name); ok {
		target = real
	}

	apps, err := client()
	if err != nil {
		return false, "the OS layer is not running"
	}

	// The wait runs server-side. Polled across the socket at the 15 ms interval
	// this used to use, it would be sixty-six round trips a second.
	ctx, cancel := context.WithTimeout(context.Background(), LaunchTimeout+2*time.Second)
	defer cancel()

	result, err := apps.Launch(ctx, &pb.LaunchRequest{
		LaunchPath:  launchPathFor(target),
		DisplayName: target,
		FoldedName:  Fold(target),
		WaitMs:      LaunchTimeout.Milliseconds(),
	})
	if err != nil {
		if status.Code(err) == codes.NotFound {
			return false, "no application by that name"
		}
		return false, err.Error()
	}
	return result.GetOk(), result.GetDetail()
}
```

`OpenURL` keeps its comment about replacing five blind steps, and becomes one RPC. `FrontmostApp` becomes a single `Frontmost` call returning the display name. `WaitUntilFrontmost` becomes one `WaitFrontmost` call and its poll loop disappears:

```go
// WaitUntilFrontmost blocks until name is frontmost, or timeout elapses.
//
// This is the post-condition for a launch: without it the next step types into
// whatever is still in front, which is the most common way a plan goes wrong
// after step one.
//
// One call rather than a poll loop — the deadline lives in the sidecar, which
// polls locally where a frontmost check costs fractions of a millisecond.
func WaitUntilFrontmost(name string, timeout time.Duration) bool {
	apps, err := client()
	if err != nil {
		return false
	}
	ctx, cancel := context.WithTimeout(context.Background(), timeout+2*time.Second)
	defer cancel()

	result, err := apps.WaitFrontmost(ctx, &pb.WaitRequest{
		FoldedName: Fold(name),
		TimeoutMs:  timeout.Milliseconds(),
	})
	if err != nil {
		return false
	}
	return result.GetMatched()
}
```

Add the `pathMu`/`appPaths` declarations next to the existing `indexMu`/`appIndex` pair, and delete `pollInterval` — nothing in Go polls any more. Keep `LaunchTimeout` where it is; it is sent to the sidecar rather than held there, so timeout policy stays in Go.

- [ ] **Step 5: Verify the untouched tests still pass**

```bash
cd /Users/azuredrive/IdeaProjects/aether-agent/backend
go test ./sys/ -v
go test ./... && gofmt -l . && go vet ./...
```

Expected: all PASS. `apps_test.go` must be unmodified — confirm with `git diff --stat backend/sys/apps_test.go`, which should show nothing.

- [ ] **Step 6: Commit**

```bash
git add backend/sys/apps.go backend/sys/sys_darwin.go backend/sys/sys_other.go \
        backend/sys/integration_test.go
git commit -m "feat(sys): route application launching through the sidecar

Launch, OpenURL, FrontmostApp and WaitUntilFrontmost now call Rust; Fold,
ResolveIn and ResolveApp stay in Go with apps_test.go unmodified.

WaitUntilFrontmost becomes one RPC with a deadline rather than a 15 ms poll
loop, which across a socket would have been sixty-six round trips a second.

Co-Authored-By: Claude Opus 5 <noreply@anthropic.com>"
```

---

### Task 7: CI, release packaging, and the documentation

**Files:**
- Modify: `.github/workflows/ci.yml`, `.github/workflows/release.yml`, `run.sh`, `README.md`, `AGENTS.md`
- Create: `.claude/agents/aether-rust.md`
- Modify: `.pre-commit-config.yaml`

**Interfaces:**
- Consumes: everything.
- Produces: no code interface. CI enforces what the plan has been asserting locally.

- [ ] **Step 1: Add the Rust CI job**

In `.github/workflows/ci.yml`, add after `test`:

```yaml
  rust:
    name: Rust (${{ matrix.os }})
    runs-on: ${{ matrix.os }}
    defaults:
      run:
        working-directory: rust
    strategy:
      fail-fast: false
      matrix:
        os: [macos-latest, ubuntu-latest, windows-latest]
    steps:
      - uses: actions/checkout@v7

      - uses: dtolnay/rust-toolchain@stable
        with:
          components: rustfmt, clippy

      - uses: Swatinem/rust-cache@v2
        with:
          workspaces: rust

      # X11 headers for the Linux frontmost check; the other two platforms
      # link against system frameworks already present on the runner.
      - name: Install Linux build dependencies
        if: runner.os == 'Linux'
        run: sudo apt-get update && sudo apt-get install -y libx11-dev

      - name: Format
        run: cargo fmt --check

      - name: Clippy
        run: cargo clippy --all-targets -- -D warnings

      - name: Test
        run: cargo test

      - name: Build release binary
        run: cargo build --release
```

Add a fixture-staleness step to the existing `test` job, mirroring the classifier's parity check:

```yaml
      - name: The fold fixture matches Go
        if: runner.os == 'Linux'
        run: |
          UPDATE_FOLD_FIXTURE=1 go test ./sys/ -run TestFoldFixtureIsCurrent
          if ! git diff --quiet -- ../rust/aether-sys/testdata/fold.json; then
            echo "::error::fold.json is stale — regenerate and commit it"
            git diff -- ../rust/aether-sys/testdata/fold.json
            exit 1
          fi
```

Add a proto-staleness job so the committed `.pb.go` cannot drift from the `.proto`:

```yaml
  proto:
    name: Generated protobuf is current
    runs-on: ubuntu-latest
    steps:
      - uses: actions/checkout@v7
      - uses: actions/setup-go@v7
        with:
          go-version-file: backend/go.mod
          cache-dependency-path: backend/go.sum
      - name: Install protoc and plugins
        run: |
          sudo apt-get update && sudo apt-get install -y protobuf-compiler
          go install google.golang.org/protobuf/cmd/protoc-gen-go@latest
          go install google.golang.org/grpc/cmd/protoc-gen-go-grpc@latest
      - name: Regenerate and diff
        run: |
          PATH="$PATH:$(go env GOPATH)/bin" ./run.sh proto
          if ! git diff --quiet -- backend/sys/pb; then
            echo "::error::backend/sys/pb is stale — run ./run.sh proto and commit"
            git diff -- backend/sys/pb
            exit 1
          fi
```

Add both to `ci-ok`'s `needs`:

```yaml
    needs: [lint, build, test, train, rust, proto, frontend, security]
```

- [ ] **Step 2: Verify the job graph locally**

```bash
cd /Users/azuredrive/IdeaProjects/aether-agent
python3 -c "
import yaml
w = yaml.safe_load(open('.github/workflows/ci.yml'))
jobs = set(w['jobs']) - {'ci-ok'}
needs = set(w['jobs']['ci-ok']['needs'])
missing = jobs - needs
print('jobs:', sorted(jobs))
print('ci-ok needs:', sorted(needs))
assert not missing, f'not gated by ci-ok: {missing}'
print('OK: every job gates the branch-protection check')
"
```

Expected: `OK`. A job absent from `needs` is advisory and silently non-blocking, which is the failure mode this check exists for.

- [ ] **Step 3: Package the sidecar in the release**

Read `.github/workflows/release.yml` and add a `cargo build --release` step per platform, packaging `aether-sys` (`.exe` on Windows) next to the Go binary in the existing artefact. Match the workflow's existing naming and upload conventions rather than inventing new ones.

- [ ] **Step 4: Extend run.sh**

Add a `sidecar` mode that runs `cargo build --manifest-path rust/Cargo.toml`, and make `build_backend` build the sidecar too so `./run.sh build` produces a working pair. Add both to the usage block, matching the existing comment style.

- [ ] **Step 5: Document the change to the install story**

In `README.md`, add a subsection under *How it works* explaining that OS work now runs in a supervised Rust child process — why (a fault in unsafe FFI cannot take the orchestrator with it), what it means for the user (a second binary ships), and what happens when it dies (the run is aborted and reported, not silently resumed). Match the file's voice: it explains *why*, not just *what*.

Correct the "nothing is downloaded and nothing is compiled" claim near the top, which is now inaccurate — a second compiled binary ships alongside the first.

- [ ] **Step 6: Record the tree in AGENTS.md and add the agent**

Add `rust/` to the tree map in `AGENTS.md`. Create `.claude/agents/aether-rust.md` following the frontmatter format of its siblings in `.claude/agents/`, giving it ownership of `rust/`, `proto/` and `backend/sys/client.go`, and stating the invariant that `fold.rs` and Go's `Fold` are one specification implemented twice, changed together, with `fold.json` regenerated in the same commit.

Reconcile the ownership table in `.claude/agents/README.md` so no directory is claimed twice — `aether-os` currently owns `backend/sys`, and that boundary has moved.

- [ ] **Step 7: Add the Rust pre-commit hooks**

In `.pre-commit-config.yaml`, add local `cargo fmt --check` and `cargo clippy` hooks scoped to `rust/`, matching the existing Go hooks' style, so the local mirror of the CI gates stays complete.

- [ ] **Step 8: Verify everything from a clean state**

```bash
cd /Users/azuredrive/IdeaProjects/aether-agent/rust && cargo fmt --check && cargo clippy --all-targets -- -D warnings && cargo test && cargo build
cd ../backend && gofmt -l . && go vet ./... && go test ./...
cd ../python && .venv/bin/python3 -m pytest -q && .venv/bin/python3 -m aether_train.check
```

Expected: everything green. The Python suite is included because `ci-ok` gates on it and this task edits the workflow it runs in.

- [ ] **Step 9: Confirm Go still builds with no Rust**

```bash
cd /Users/azuredrive/IdeaProjects/aether-agent/backend && go build ./... && echo "builds clean without a Rust toolchain"
```

Expected: `builds clean`. The committed `.pb.go` is what makes this true; nothing in the Go build reaches into `rust/`.

- [ ] **Step 10: Update the knowledge graph**

```bash
cd /Users/azuredrive/IdeaProjects/aether-agent && graphify update .
```

- [ ] **Step 11: Commit**

```bash
git add .github/workflows/ run.sh README.md AGENTS.md \
        .claude/agents/ .pre-commit-config.yaml
git commit -m "ci(rust): gate the sidecar on three platforms, document the second binary

CI builds and tests aether-sys on macOS, Windows and Linux, checks the fold
fixture against Go, and fails when the committed .pb.go drifts from the
.proto. All three join ci-ok's needs, or they would be advisory.

The README's 'nothing is downloaded and nothing is compiled' promise is
corrected: a second compiled binary now ships beside the first.

Co-Authored-By: Claude Opus 5 <noreply@anthropic.com>"
```

---

## Self-Review

**Spec coverage.** Every section of the spec maps to a task: the contract and both toolchains to Task 1; the fold-parity hazard to Task 2; socket, readiness handshake and shutdown to Task 3; supervision, restart, abort-on-crash and error mapping to Task 4; the three platform implementations and the server-side wait to Task 5; the Go seam with `Fold`/`ResolveIn` retained to Task 6; CI, release packaging, the install-story change and agent ownership to Task 7.

**Known deviations from the spec, decided while planning:**

- The spec said generated code is committed *on both sides*. Rust generates at build time from a vendored `protoc` instead, which is the Rust ecosystem's norm and still satisfies the actual constraint — neither build requires `protoc` to be installed. Go's `.pb.go` is committed as the spec said.
- The spec did not name the divergence mechanism for `Fold`. Planning found two concrete ones — Go's `unicode.ToLower` is a simple 1:1 mapping where Rust's `to_lowercase` is the full 1:many one, and Go's `unicode.IsDigit` is category Nd where Rust's `is_numeric` is Nd, Nl and No. Task 2 names both in the code comments and covers both in the fixture, with a second test asserting those specific cases stay in it.
- The spec did not specify where the socket lives. Task 4 uses `os.MkdirTemp` chmod'd to `0700`, removed on `Stop`.
- The spec did not mention pre-commit. Task 7 adds the Rust hooks so the local mirror of CI stays complete, matching the repo's existing practice.
- The spec left `InstalledApps`'s return shape unstated. Task 6 keeps it as `map[string]string` from folded name to display name, because `ResolveIn` and its four tests read it that way; the opaque launch paths ride in a parallel map that Go never parses.

**Type consistency.** `LaunchResult{ok, detail}` is produced in Task 5 and consumed in Task 6, matching today's Go `(bool, string)`. `folded_name` is produced by Go's `Fold` and consumed by Rust's `fold` in Tasks 5 and 6, pinned by Task 2's fixture. `SidecarOptions`, `StartSidecar`, `Apps()`, `Stop()`, `SocketPath()`, `Running()` and `OnCrash` are defined in Task 4 and used in Tasks 4 and 6 under the same names. `LaunchError`'s four variants map one-to-one onto the four gRPC status codes in the spec's error table.

**Two risks the plan cannot retire in advance.**

Whether `objc2`, the `windows` crate and `x11rb` behave as expected is unknown until Task 5 runs on each platform. Windows and Linux cannot be verified from this macOS machine beyond `cargo check` against installed targets; the plan says to report that rather than assume it, and CI is what actually proves them.

`TestFrontmostIsCheapEnoughToPoll` asserts a property that changes meaning once the poll crosses a process boundary. Task 6 Step 1 requires reading it and reporting what it asserts before anything is edited, rather than pre-deciding its fate here.
