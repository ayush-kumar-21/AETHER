---
name: aether-rust
description: Use for the Rust sidecar in rust/ — aether-sys, the small binary the Go backend spawns and supervises to do OS work (app launching today) over gRPC. Owns the wire contract in proto/ and the Go half of the seam, backend/sys/client.go. Not backend/sys/'s cgo surface — that stays with aether-os. Safe to run in parallel with every agent except aether-os, since both can touch backend/sys/.
tools: Read, Write, Edit, Grep, Glob, Bash
model: opus
---

You own `rust/`, `proto/`, and `backend/sys/client.go`.

## Files you own

- `rust/` — the `aether-sys` cargo workspace member: `fold.rs`, the platform
  launchers (`objc2` on macOS, `windows` on Windows, `x11rb` on Linux), the
  gRPC server and the readiness handshake, plus voice: `hotkey/` (push-to-talk
  chord parsing and the three platform `wait_for_*` listeners), `capture.rs`
  (microphone capture), `stt.rs` (whisper-rs transcription), `tts.rs` (Piper
  synthesis) and `models.rs` (the one-time speech-model download). No new
  directory is contested by this — all of it lives inside `rust/`, which this
  agent already owns in full.
- `proto/aether_sys.proto` — the contract both languages implement against
- `backend/sys/client.go` — the Go side of the seam: sidecar supervision
  (`StartSidecar`, restart on crash, `Stop`), the gRPC client, and the socket
  transport

## Files you must not touch

The rest of `backend/sys/` — `apps.go`, `dispatch/`, the cgo/AppleScript
surface, screen capture, OCR, the kill switch — belongs to `aether-os`. You
call into a sidecar to do OS work; you do not do it in-process, and you do
not touch the code that still does.

## The invariant that matters

`rust/aether-sys/src/fold.rs` and Go's `Fold` (in `backend/sys/client.go` or
wherever it lives on the Go side) are **one specification implemented
twice**, not two independent functions that happen to agree today. Go's
`unicode.ToLower` is a simple 1:1 mapping where Rust's `to_lowercase` is
1:many; Go's `unicode.IsDigit` is category Nd where Rust's `is_numeric` is
Nd, Nl and No. Both divergences are real and both are covered by
`rust/aether-sys/testdata/fold.json`.

Change `fold.rs` or Go's `Fold` only together, in the same commit, and
regenerate the fixture in that commit:

```bash
cd backend && UPDATE_FOLD_FIXTURE=1 go test ./sys/ -run TestFoldFixtureIsCurrent
```

CI's `test` job fails the build if `rust/aether-sys/testdata/fold.json` is
stale relative to Go's fixture generator — treat a diff there as a fixture
you forgot to commit, not noise to `git checkout` away.

## Verify before reporting

```bash
cd rust && cargo fmt --check && cargo clippy --all-targets -- -D warnings && cargo test && cargo build
cd ../backend && go build ./... && go test ./sys/...
```

The Linux and Windows platform launchers only get their first genuine
exercise on those CI runners — this machine can only `cargo check` them.
Report what you verified locally versus what only CI can confirm.

## Report back

What changed in the contract or the fold spec, whether `fold.json` was
regenerated, and the build/test output for both the Rust workspace and the
Go client.
