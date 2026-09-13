# AGENTS.md

This repository contains two coupled applications:

- `backend/`: Go 1.26+ backend for planning, automation, memory, protocol, and platform integration.
- `frontend/`: Flutter macOS desktop UI that launches the backend as a child process and speaks JSON-lines over stdin/stdout.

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
- When changing protocol messages or process-launch behavior, review both Go and Dart callers in the same pass.
- When changing OS integration, inspect `backend/sys/` and the macOS runner code under `frontend/macos/`.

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
- Every Material surface must stay transparent even so. The window is larger than the panel by `kShadowMargin` on all sides so the Dart-painted shadow has somewhere to fall, and an opaque `Scaffold` or `canvasColor` turns that margin into a visible rectangle.
- Treat `frontend/macos/Runner/MainFlutterWindow.swift` as part of the product, not just a wrapper. Windowing and the two window modes live there, driven from Dart over the `aether/window` method channel.
- If backend launch or discovery changes, update `frontend/lib/backend.dart` carefully.

Useful commands:

- `cd frontend && flutter pub get`
- `cd frontend && flutter analyze`
- `cd frontend && flutter test`
- `cd frontend && flutter build macos --debug`

## Validation expectations

- For backend-only changes, at minimum run `go build` and relevant tests in `backend/`.
- For frontend Dart changes, run `flutter analyze` and `flutter test`.
- For macOS windowing or native integration changes, also run `flutter build macos --debug` because `flutter test` does not compile the Swift runner.

## Files worth checking before broad changes

- `README.md`
- `backend/protocol/`
- `backend/cmd/aether/`
- `backend/sys/`
- `rust/aether-sys/`
- `proto/aether_sys.proto`
- `frontend/lib/backend.dart`
- `frontend/lib/command_bar.dart`
- `frontend/lib/app_shell.dart`
- `frontend/macos/Runner/MainFlutterWindow.swift`

## Subagents

`.claude/agents/` splits this repo into twelve agents by file ownership, so
several can work at once without racing. See `.claude/agents/README.md` for the
ownership map and which combinations are safe in parallel.
