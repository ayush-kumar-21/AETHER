# The Go↔Rust seam: a supervised sidecar for OS work

**Date:** 2026-09-07
**Status:** designed

This is the first of four sub-projects that move everything touching the
operating system out of the Go backend and into a Rust sidecar process. It
builds the seam itself — the RPC contract, the process lifecycle, the error
mapping, the two-toolchain build — and proves it end to end by moving one
capability across: application launching, on macOS, Windows and Linux.

Nothing else moves. Screen capture, synthetic input, OCR, the kill switch,
AppleScript, shell execution and the filesystem all stay exactly where they are
until sub-projects 2 through 4.

## Where this sits

The eventual architecture is three languages with one job each:

| Language | Owns |
|---|---|
| Python (`python/`) | Trains the intent classifier. Never ships. |
| Go (`backend/`) | Orchestration: routing, planning, memory, the worker, the protocol. |
| Rust (`rust/`) | Everything that touches the operating system. |

The four sub-projects, in the order they must happen:

1. **The seam** — this document. Transport, supervision, error mapping, build.
2. **Screen and input** — capture, synthetic click and type, the frame ring,
   OCR, the kill-switch tap. The largest and riskiest.
3. **Shell and AppleScript** — `dispatch/shell.go`, `skills/`, `syscmd`.
   Security-critical: the injection guards and the confirmation handshake
   cross a language boundary and must be re-audited on the other side.
4. **Filesystem** — a new capability, not a port: create directories, create
   and write files, under allowlisted roots with confirmation.

The ordering is load-bearing rather than convenient. The seam comes first
because until the transport and supervision are real, every later design is
guesswork against an imagined interface. Screen and input precede shell because
the kill switch lives in sub-project 2, and moving shell execution into a
process that cannot yet be interrupted would be a regression rather than a
migration. The filesystem comes last because it is the only one that is new;
the other three can be validated by diffing against behaviour that already
exists, and it cannot.

## Why a separate process rather than linked Rust

Rust reachable through cgo as a static library would be the smaller change, and
it would cost no IPC. It was rejected for one reason: it buys none of the
isolation that motivates the split in the first place.

The code being moved is the code that segfaults. It is unsafe FFI into
CoreGraphics, Win32 and X11; it holds Accessibility and Screen Recording
permissions; it installs an event tap that the operating system can silently
disable. Linked in, a fault there takes the orchestrator with it — the memory
store, the conversation log and any in-flight plan die together, and the user
sees the application vanish. As a child process, the same fault is an event the
orchestrator observes, reports, and recovers from.

The second reason is sub-project 4. A process boundary is a place an allowlist
can actually be enforced, rather than a convention inside one address space
that any future caller can route around.

The costs are real and are accepted knowingly: a second binary in the release,
a Rust toolchain in the CI matrix on three platforms, IPC latency on every call,
and a supervision problem that did not exist before.

## What moves, and what deliberately does not

`backend/sys/apps.go` is 9.3 KB doing two different jobs, and the seam falls
between them.

**Rust takes the operating system half.** Enumerating installed applications,
launching one, opening a URL, reporting what is frontmost, and waiting for a
named application to come to the front.

**Go keeps the matching half.** `Fold`, `ResolveIn` and `ResolveApp` are string
handling with tests that encode real decisions — `TestCodePrefersTheEditorOverXcode`
pins that "code" resolves to the editor rather than Xcode, and
`TestResolutionIsStableAcrossRuns` pins that the answer does not wander. That is
pure logic that never touches the operating system. Moving it would rewrite
working tests in a new language and gain nothing.

So Rust answers *what is installed* and *launch this*; Go decides *which
application the user meant*.

### The one place logic must exist twice

`FrontmostMatches` folds both names and tests substring containment in both
directions, because the user says "chrome" for "Google Chrome" and a process
occasionally reports a suffix nobody would type. `WaitUntilFrontmost` polls it
at 15 ms — about one display frame — because at that granularity the check is
pure latency between an application being ready and the plan noticing.

Across a socket, polling at 15 ms would be sixty-six round trips a second, so
the wait moves server-side and becomes one call with a deadline. That is the
seam paying for itself. But it means Rust must fold the frontmost application's
name itself, and folding must agree with Go's:

```go
func Fold(name string) string {
    var b strings.Builder
    for _, r := range name {
        if unicode.IsLetter(r) || unicode.IsDigit(r) {
            b.WriteRune(unicode.ToLower(r))
        }
    }
    return b.String()
}
```

Rust's `char::is_alphanumeric` and `char::to_lowercase` are close to Go's
`unicode.IsLetter || unicode.IsDigit` and `unicode.ToLower`, and not identical —
they disagree on characters with multi-character lowercase mappings, and on
what counts as a digit outside ASCII. A disagreement here does not crash. It
makes a launch report failure for an application that in fact came to the front,
intermittently, only for names with non-ASCII characters.

This is the same shape of hazard as the classifier's featuriser, and it gets the
same treatment: **a fixture pins the agreement.** Go emits
`rust/aether-sys/testdata/fold.json` — a list of names and their folded forms,
covering the cases that actually differ (accented Latin, Turkish dotted and
dotless i, Greek final sigma, CJK, emoji, digits outside ASCII, the empty
string) — and a Rust test asserts its implementation reproduces every one. CI
fails on drift. The fixture is generated by Go because Go's implementation is
the incumbent and the one with production behaviour behind it.

## The contract

`proto/aether_sys.proto` is the single source of truth, with generated code
committed on both sides so neither build depends on `protoc` being installed.

```proto
service Apps {
  rpc ListInstalled (Empty)          returns (InstalledApps);
  rpc Launch        (LaunchRequest)  returns (LaunchResult);
  rpc OpenURL       (OpenURLRequest) returns (LaunchResult);
  rpc Frontmost     (Empty)          returns (FrontmostApp);
  rpc WaitFrontmost (WaitRequest)    returns (WaitResult);
}

service Health {
  rpc Check (Empty) returns (HealthStatus);
}
```

`LaunchResult` carries `ok` and a `detail` string, preserving today's contract
exactly. The detail is a short phrase fit to put in front of a user or feed back
to a model — "no application by that name" is actionable where a bare `false` is
not, and "was launched but did not come to the front" is the distinction that
stops the next step typing into the wrong window.

`WaitRequest` carries the already-folded name and a deadline. Go folds, because
Go owns folding; Rust folds only what it reads from the operating system.

## Process lifecycle

**Transport is a Unix domain socket on all three platforms.** Windows has
supported `AF_UNIX` since build 17063, so this is one code path rather than a
named-pipe special case, and unlike a loopback TCP port it is not something any
other process on the machine can connect to. The socket lives in a per-user
runtime directory created at `0700`, and its path is passed to the child in
argv.

**Startup** is a stdout handshake. Go spawns the child; Rust binds the socket
and writes a single `ready` line to stdout; Go reads that line with a timeout
and then dials. This mirrors the existing Go↔Dart bridge rather than inventing a
second idiom for the same problem, and it distinguishes "still starting" from
"died during launch" — which a dial-and-retry loop cannot.

**Crash handling is the part that matters.** When the child exits unexpectedly,
Go restarts it with backoff and **aborts any in-flight automation run rather
than resuming it.** A plan whose executor vanished mid-sequence must not quietly
continue: the steps already taken happened, the ones remaining were computed
against a screen state that no longer holds. The user is told the run was
interrupted. This is the crash isolation the process boundary was chosen for,
and it is only real if the orchestrator reacts rather than papers over.

Repeated crashes stop the restart loop. A sidecar that dies on every start is a
broken installation, not a transient fault, and retrying it forever hides that.

**Shutdown** closes the socket, sends `SIGTERM`, waits, then `SIGKILL`. The
child must never outlive the parent. An orphaned process holding Accessibility
permission is exactly the thing that makes an automation agent untrustworthy,
and it is the failure users notice and remember.

## Error mapping

`sys.Denied(err)` is load-bearing today: it is how a permission problem becomes
a message naming the setting to open, rather than a generic failure the user
cannot act on. That distinction has to survive the boundary. Sub-project 1 needs
no permissions, but the mapping is established here so sub-project 2 inherits it
rather than inventing it under pressure.

| Condition | Status | Go side |
|---|---|---|
| The OS refused on permissions | `PERMISSION_DENIED`, setting named in details | `Denied(err)` reports true |
| No such application | `NOT_FOUND` | An ordinary miss, not an error state |
| Not implemented on this platform | `UNIMPLEMENTED` | The message today's `_other.go` stubs give |
| The deadline passed | `DEADLINE_EXCEEDED` | A timeout, distinct from a failure |
| The sidecar is not running | `UNAVAILABLE` | Surfaced as an interrupted run |

## Platform implementations

All three are implemented. macOS is the only one with real automation today —
`screen_other.go`, `input_other.go`, `ocr_other.go` and `recorder_other.go` are
stubs — but application launching is simple enough on Windows and Linux to
implement properly now, which is much of why it was chosen as the proof.

- **macOS:** `NSWorkspace` through `objc2` for frontmost and launch; the
  application index globs `*.app` across the LaunchServices directories, as
  today.
- **Windows:** the index reads Start Menu shortcuts from the per-user and
  all-users program directories; launching goes through `ShellExecuteW`;
  frontmost comes from `GetForegroundWindow` and the owning process image name.
- **Linux:** the index parses `.desktop` entries across the XDG data
  directories; launching goes through `gio launch` where available and the
  `Exec` line otherwise; frontmost comes from `_NET_ACTIVE_WINDOW` under X11.

Wayland is where honesty is required. Compositors refuse synthetic input and
screen capture to ordinary clients by design, and there is no portable way to
read the active window. Under Wayland, `Frontmost` and `WaitFrontmost` return
`UNIMPLEMENTED` with a message saying so; `Launch` and `OpenURL` work normally,
because launching is not a privileged operation. This degrades `Launch` to
"started it, cannot confirm it came forward" — which is reported truthfully
rather than assumed, because the caller's next step is about to type somewhere.
Sub-project 2 will face the same wall for capture and input, where the portal
handshake is the only route and the user can decline it.

## Build and distribution

`model.json` established that a build artefact can ship committed. A compiled
binary cannot, so this is where the repository's "nothing is downloaded and
nothing is compiled" promise genuinely changes: a second binary now ships beside
the first. That belongs in the README rather than being left for someone to
discover.

CI builds `aether-sys` on all three platforms and the release workflow packages
it next to the Go binary. `run.sh` builds it for development. Go locates it
beside its own executable, with an environment variable override for
development. A missing sidecar is a clear startup error naming what is missing —
not a crash, and not a silent degradation to a backend that cannot do anything.

## Testing

**Rust** unit-tests the application-index parsing on each platform. Parsing
`.desktop` files, Start Menu shortcuts and `.app` bundles is where the bugs
actually are; launching is a single system call. The fold-parity test runs here
too, against the Go-generated fixture.

**Go** gets a **fake sidecar**: a small test binary that speaks the same gRPC
service. This is the important one. Supervision, restart, backoff, the
abort-on-crash behaviour and the not-installed error path are all testable
against it without a real Rust build, a real desktop, or killing real processes.
Crash-and-restart is exactly the behaviour that will go untested if testing it
requires a live automation environment.

**One integration test** spawns the real binary and round-trips `ListInstalled`.
It skips when the binary is not built, so `go test ./...` still passes on a
clean checkout with no Rust toolchain present.

## Explicitly out of scope

Screen capture, synthetic input, OCR, the kill switch, AppleScript execution,
shell execution and all filesystem operations. `backend/sys` keeps every other
function exactly as it is; only the application-launch calls route through the
new client. The frontend, the protocol to Dart, the classifier and the Python
training tree are untouched.

## Decisions taken

- **A supervised child process over a linked library**, accepting IPC cost and
  supervision complexity to gain crash isolation for the code most likely to
  crash, and a real enforcement point for sub-project 4.
- **gRPC over a Unix domain socket on all three platforms**, accepting
  `grpc-go` and `protobuf` into a Go module with two direct dependencies, and
  `tonic` and `prost` on the Rust side, in exchange for a typed contract that
  can be versioned as sub-projects 2 through 4 extend it.
- **Application launching as the proof**, because it exercises all three
  platforms and the full lifecycle while needing no `objc2`, no permissions and
  no event tap. If the seam is wrong, it is wrong here, cheaply.
- **The wait moves server-side**, turning sixty-six round trips a second into
  one call with a deadline — and accepting that folding must then exist in both
  languages, pinned by a fixture.
- **Go keeps `Fold` and `ResolveIn`**, because they are string matching with
  tests encoding real decisions, and rewriting them in Rust would cost those
  tests and buy nothing.
- **A crashed sidecar aborts the run rather than resuming it**, because the
  remaining steps of a plan were computed against a screen state that no longer
  holds.
