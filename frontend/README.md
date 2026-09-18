# Aether — frontend

The floating command bar. Aether's engine is the Go module in
[`../backend/`](../backend); this is its face.

```bash
npm install
npm run tauri dev
```

That is the whole application. The engine is started for you as a child
process — you do not run it separately.

## What this is

A [SolidJS](https://www.solidjs.com) interface inside a
[Tauri 2](https://tauri.app) shell. Tauri gives the interface a native window
and a native process, and renders it in the system's own web view — WKWebView
on macOS and iOS, WebView2 on Windows, WebKitGTK on Linux, the system WebView
on Android. There is no bundled browser: the release binary is a few megabytes
and the rendering engine is the one the OS already ships and patches.

Solid rather than a virtual-DOM framework because this interface is a handful
of signals driving a handful of nodes. Solid compiles those signals to direct
DOM updates with no diffing pass, which matters in exactly one place and
matters a lot there: the command bar's height is measured from the laid-out
DOM on every frame of a spring, and a re-render between the measurement and the
frame would be measuring the wrong thing.

## Layout

| Path | What it does |
|---|---|
| `src/main.tsx` | Entry point. Mounts the app and pulls in the stylesheet. |
| `src/App.tsx` | The two shapes and the morph between them. Owns the mode. |
| `src/components/CommandBar.tsx` | The bar itself: orb, input, hint row, reply block, progress. Owns the state machine. |
| `src/components/SkillsGrid.tsx` | App mode: a card per capability, browse-only. |
| `src/components/Icon.tsx` | The nine glyphs the UI needs, as inline paths. |
| `src/window.ts` | The window: the two frames, the springs, show/hide, theme. |
| `src/backend.ts` | The protocol vocabulary — what a command is and what an event means. |
| `src/reply.ts` | Sets the markdown models leak into replies. The only parser here, and the only tested file. |
| `src/skills.ts` | The capability list, hand-authored against the backend's verbs. |
| `src/remote.ts` | Remote access, from the interface's side. |
| `src/components/AppPanel.tsx` | App mode's chrome: the header and its two tabs. |
| `src/components/RemotePanel.tsx` | Pairing: the switch, the QR, the paired devices. |
| `src/styles.css` | The two colour schemes, the serif stack and the spacing scale. |
| `src-tauri/src/backend.rs` | Finds, launches and pipes the Go engine. |
| `src-tauri/src/remote.rs` | The paired-device link: pairing, the allowlist, and the relay. |
| `src-tauri/src/lib.rs` | The Tauri builder, and the mobile entry point. |
| `src-tauri/tauri.conf.json` | The window: borderless, transparent, floating. |

## The window

Borderless, fully transparent, and larger than the visible panel by a 38px
margin on every side so the CSS drop shadow has somewhere to fall. The panel
itself is an opaque rounded rectangle drawn by the web view.

The Flutter build this replaces implemented the window three times over —
`MainFlutterWindow.swift`, `flutter_window.cpp`, `my_application.cc` — against
one set of method names, because Dart drove all three and could not tell them
apart. Tauri exposes the same geometry to the document, so
[`src/window.ts`](src/window.ts) is the only copy, and it is the same copy on
every target.

Two things move the window every frame: the bar's height spring and the mode
morph. Each reshape is a round trip to the platform that takes several frames
of its own, so they share one coalescer — a call made while another is in
flight *replaces* it rather than queueing behind it. Without that, a settling
spring leaves a tail of reshapes the window is still working through after it
has visually stopped.

Both springs are integrated numerically at 240Hz rather than solved in closed
form: the analytic solution needs a different branch per damping ratio and has
to be re-derived every time the target moves mid-flight, which here is the
common case.

## Talking to the engine

One JSON object per line, over the child process's stdin and stdout. See
[`../backend/protocol`](../backend/protocol/protocol.go) for the full
vocabulary — `submit`, `confirm`, `cancel`, `ping`, `voice_enable` and
`voice_disable` going down; `ready`, `busy`, `progress`, `status_update`,
`response`, `confirm_request`, `hide_window`, `finished`, `error`, `pong` and
`listening` coming back.

The seam is split deliberately. `src-tauri/src/backend.rs` owns the process and
the pipes and knows nothing about what a `submit` is; `src/backend.ts` owns the
vocabulary. Adding a command to the protocol touches the TypeScript only.

`resolve()` in `backend.rs` finds the engine in five steps, first hit wins:

1. `AETHER_BACKEND_CMD` — a full command line, for pointing a build at a binary
   of your choosing without rebuilding.
2. A compiled `aether` beside this executable (what a packaged bundle carries),
   skipping the executable itself — this shell is *also* called `aether`, and
   on a case-insensitive filesystem the naive check finds itself and launches a
   second copy of the UI.
3. On Android, `libaether.so` in the APK's native library directory.
4. The repo's `backend/`, found by walking up from the working directory, run
   with `go run` so a backend edit takes effect without a separate build step.
5. Whatever `aether` is on `PATH`.

**The engine's stdout is the protocol.** Anything else printed there is a line
the frontend cannot parse. Its stderr is Aether's log and is forwarded to ours.

## Desktop and mobile

| Target | Interface | Engine on the device | Paired to a desktop |
|---|---|---|---|
| macOS, Windows, Linux | Yes | Yes — spawned as a child process | Hosts them |
| Android | Yes | In principle — see below | Yes |
| iOS | Yes | No | Yes |

The interface is the same everywhere. A *local* engine is not, and the reason
is the operating system rather than the code — but no mobile target depends on
having one, because both reach a desktop instead.

On **Android**, an app may only execute a file from its native library
directory. A Go binary cross-compiled for `android/arm64` and shipped under
`jniLibs/arm64-v8a/libaether.so` is therefore launchable, and step 3 of the
resolution above looks for exactly that. What it *cannot* do is the automation:
screen capture and synthetic input need an AccessibilityService and a
MediaProjection consent flow, neither of which the engine has. Conversation,
memory and web search would work; driving another app would not.

On **iOS** there is no fork and no exec — an app cannot start another process
at all, and no entitlement grants it, so `resolve()` says so in as many words
rather than leaving `posix_spawn` to report "No such file or directory".

That is a statement about *spawning*, not about Go. A future build can link the
engine in-process instead (`go build -buildmode=c-archive`), which is how
gomobile has always worked and which the split between `backend.rs` and
`backend.ts` leaves room for — the vocabulary does not care where the lines
come from. What no iOS build will ever do is *screen* automation: there is no
API for reading another app's screen or injecting touches, and that is a
prohibition rather than a gap. Swift does not lift it — there is no such API in
any language.

What iOS *does* sanction is in `gen/apple/Sources/aether/Automation.swift`:
running the user's own Shortcuts by name, and opening apps by URL scheme. A
Shortcut the user built can drive other apps, HomeKit and messages, because the
user authorised it. Both are fire-and-forget — iOS backgrounds Aether to run
them — so the only honest confirmation is that the system accepted the request.
Anything that has to observe an outcome belongs on the desktop, over the link.

Rust reaches the Swift through two `@_cdecl` symbols. They live in the *app*
target while Tauri builds this crate as a `cdylib`, so `build.rs` marks them
`-Wl,-U` to resolve at load time — see the comment there, including why
`.cargo/config.toml` could not do it.

Mobile therefore reaches a **desktop** engine rather than carrying its own —
see `src-tauri/src/remote.rs` and
[the design note](../docs/superpowers/specs/2026-09-18-remote-access-design.md).
The link is iroh: QUIC dialled by public key, hole-punched where the network
allows and relayed where it does not, so it works on cellular with no VPN and
no port forwarding. Pairing lives in app mode's **Devices** tab: the desktop shows a QR and the
same payload as text, the phone scans or pastes it, and from then on the
phone's key alone authorises it. The desktop lists every paired device and can
revoke any of them, which cuts the session that device is holding open right
then rather than only the next one. Remote access is off until it is turned on,
every time.

```bash
npm run tauri android dev    # needs ANDROID_HOME and NDK_HOME
npm run tauri ios dev        # needs Xcode and a signed-in Apple ID
```

**iOS runs.** Verified on a simulator: the app launches, the bar renders, and
with no engine on the device it says so and points at the Devices tab. Two
crashes had to be fixed to get there, both ours and both invisible to every
check in the repo — see *Running without a signing identity* below.

### Running without a signing identity

`tauri ios dev` archives, and archiving needs a development team, so it cannot
put the app on a simulator either. A simulator build does not need signing, and
this is the way round it:

```bash
cargo build --lib --target aarch64-apple-ios-sim
cp target/aarch64-apple-ios-sim/debug/libaether_lib.a \
   gen/apple/Externals/arm64/debug/libapp.a
# then, with the 'Build Rust Code' script phase removed from the project:
xcodebuild build -project gen/apple/aether.xcodeproj -scheme aether_iOS \
  -destination "generic/platform=iOS Simulator" -configuration debug \
  CODE_SIGNING_ALLOWED=NO
xcrun simctl install booted <path>/Aether.app
xcrun simctl launch booted com.aether.agent
```

The script phase has to go because it shells out to `tauri ios xcode-script`,
which connects back to an RPC server the parent `tauri ios dev` hosts and fails
standalone. Pre-building `libapp.a` is what replaces it.

A phone has no console, so `run()` installs a panic hook on mobile that writes
to `tmp/aether-panic.log` in the app container — reachable with
`xcrun simctl get_app_container <sim> com.aether.agent data`. That file is the
only reason the two crashes below were findable: `mobile_entry_point` is called
from UIKit's `did_finish_launching`, an `extern "C"` frame a panic cannot unwind
through, so the process aborts with SIGABRT and the message goes nowhere.

**iOS compiles and links**, verified against a real `xcodebuild`. Getting there
needed three upstream patches: iroh 1.2's dependency tree assumes "Apple" means
macOS in three places, and the iOS SDK ships the same SystemConfiguration
headers as macOS with the symbols marked `API_UNAVAILABLE(ios)` — so it builds
and then fails at link. `cargo check` and `clippy` both pass, because neither
links. See [`src-tauri/vendor/README.md`](src-tauri/vendor/README.md).

Installing on a device or a simulator additionally needs a **development team**:
`tauri ios dev` archives, and archiving is a signing operation. Add an Apple ID
in Xcode → Settings → Accounts (a free one works and issues 7-day profiles),
then set the team:

```bash
export IOS_DEVELOPMENT_TEAM=XXXXXXXXXX
```

## Fonts

Aether is set in **Anthropic Serif**, which is not installed on most machines
and is not redistributable, so it is not committed here. The stack in
`styles.css` degrades through the closest system serifs when it is absent —
Tiempos Text → Charter → Iowan Old Style → Palatino → Georgia → Times. Drop the
`.otf` into `public/fonts/` and add an `@font-face` rule if you have a licence
for it.

## Checks

```bash
npm run check                            # tsc --noEmit
npm test                                 # the reply parser
npm run build                            # the web bundle
cargo fmt --manifest-path src-tauri/Cargo.toml --check
cargo clippy --manifest-path src-tauri/Cargo.toml --all-targets -- -D warnings
cargo test --manifest-path src-tauri/Cargo.toml
npm run tauri build -- --no-bundle       # compiles the shell for real
```

CI runs all of these on macOS, Windows and Linux. The last one earns its place:
the window configuration, the capability set, the icons and the bundle
identifier are read at compile time by `tauri::generate_context!`, so a mistake
in any of them is a build error rather than a blank window at runtime.

The reply parser is the only unit-tested module, and deliberately: everything
else here is painting, which a test cannot judge better than an eye can. The
parser is the one place a model's output is read as anything other than text,
so it is the one place worth pinning down.
