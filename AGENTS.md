# AGENTS.md

This repository contains two coupled applications:

- `backend/`: Go 1.26+ backend for planning, automation, memory, protocol, and platform integration.
- `frontend/`: SolidJS interface in a Tauri 2 shell. The Rust shell launches the backend as a child process and relays JSON-lines over stdin/stdout to the web view; it builds for macOS, Windows, Linux, Android and iOS from one source.

`rust/` is a third tree, coupled to `backend/` rather than standalone: `aether-sys`
is a small Rust binary the backend spawns as a supervised child process and
talks to over gRPC to do the OS work that can no longer safely live in-process
(app launching, and now push-to-talk voice — the hotkey listener, microphone
capture, local speech-to-text and text-to-speech, and the one-time speech-model
download, in `hotkey/`, `capture.rs`, `stt.rs`, `tts.rs` and `models.rs`).
`backend/sys/client.go` is the Go side of that seam, and `proto/aether_sys.proto`
is the contract both languages implement against. All of this stays inside
`rust/`, which `aether-rust` already owns in full — no directory is newly
contested.

`python/` is a fourth tree, but not another coupled application: it trains
`backend/classifier/model.json` offline and ships nothing. Aether runs with no
Python installed. See `python/README.md`.

Work from the repo root unless a task is clearly scoped to one side.

## Working rules

- Preserve the backend/frontend contract. The backend's stdout is reserved for the JSON-lines protocol; logging belongs on stderr.
- Prefer minimal, surgical changes. Do not restructure backend/frontend boundaries unless the task requires it.
- Keep platform assumptions explicit. This project is primarily macOS-oriented, especially for automation and windowing behavior.
- When changing protocol messages, review both Go and TypeScript callers in the same pass — `backend/protocol/protocol.go` and `frontend/src/backend.ts` are one contract written twice.
- When changing process-launch behavior, `resolve()` in `frontend/src-tauri/src/backend.rs` is the other half. It is Rust, not TypeScript: the shell owns the process, the web view owns the vocabulary.
- When changing OS integration, inspect `backend/sys/`. The frontend no longer has per-platform native code to keep in step.

## Backend guidance

- Use Go 1.26+ conventions and keep dependencies minimal.
- Avoid introducing stdout prints in backend runtime paths; they break the frontend protocol parser.
- Keep long-running work off the main command-reading path.
- Prefer deterministic automation/planning changes over adding heuristic behavior unless the task specifically targets the hybrid/vision path.

Useful commands:

- `cd backend && go build ./...`
- `cd backend && go test ./...`
- `cd backend && go run ./cmd/aether`

## Frontend guidance

- The panel is solid and opaque. The liquid-glass system — refraction shader, backdrop capture, `NSVisualEffectView` vibrancy — was removed; do not reintroduce it.
- The window is transparent and larger than the panel by `--shadow-margin` on all sides so the CSS drop shadow has somewhere to fall. Anything opaque on `body` or `#root` turns that margin into a visible rectangle.
- `.panel` is `position: relative` on purpose: both shapes are absolutely positioned inside it, and without it they resolve against the window and render a shadow margin up and to the left of the surface they belong on.
- Window geometry lives in `frontend/src/window.ts` — the two frames, both springs, show/hide and the theme. There is one implementation for every platform now, not one per platform. Both springs share a single reshape coalescer; do not give either its own.
- If backend launch or discovery changes, update `resolve()` in `frontend/src-tauri/src/backend.rs`. Note that the shell binary is itself called `aether`, so any candidate path must be checked against the running executable before it is spawned.
- Prefer a signal and a CSS class to a component. This UI is a handful of signals driving a handful of nodes, and Solid compiles them straight to DOM updates; an abstraction between the two is what makes a measured height stale.

Useful commands:

- `cd frontend && npm install`
- `cd frontend && npm run check`
- `cd frontend && npm test`
- `cd frontend && npm run tauri dev`
- `cd frontend && npm run tauri build -- --no-bundle`

## Validation expectations

- For backend-only changes, at minimum run `go build` and relevant tests in `backend/`.
- For frontend TypeScript changes, run `npm run check` and `npm test`.
- For changes to the Rust shell, run `cargo fmt --check`, `cargo clippy --all-targets -- -D warnings` and `cargo test`, all with `--manifest-path src-tauri/Cargo.toml`.
- For changes to the window configuration, the capability set or the icons, also run `npm run tauri build -- --no-bundle`. Those files are read at compile time by `tauri::generate_context!` and nothing else catches a mistake in them.

## Files worth checking before broad changes

- `README.md`
- `backend/protocol/`
- `backend/cmd/aether/`
- `backend/sys/`
- `rust/aether-sys/`
- `proto/aether_sys.proto`
- `frontend/src/backend.ts`
- `frontend/src/window.ts`
- `frontend/src/components/CommandBar.tsx`
- `frontend/src/App.tsx`
- `frontend/src-tauri/src/backend.rs`
- `frontend/src-tauri/tauri.conf.json`

## Subagents

`.claude/agents/` splits this repo into twelve agents by file ownership, so
several can work at once without racing. See `.claude/agents/README.md` for the
ownership map and which combinations are safe in parallel.
