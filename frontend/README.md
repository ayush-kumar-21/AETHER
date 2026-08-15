# Aether — frontend

The floating command bar. Aether's engine is the Go module in
[`../backend/`](../backend); this is its face.

```bash
flutter run -d macos
```

That is the whole application. The backend is started for you as a child
process — you do not run it separately.

## Layout

| Path | What it does |
|---|---|
| `lib/main.dart` | Entry point. Clears every Material surface so the glass is not painted over. |
| `lib/command_bar.dart` | The bar itself: orb, input, hint row, reply block, progress. Owns the state machine. |
| `lib/glass.dart` | The liquid-glass painting — frost, refraction, inner glow, rim, gloss, speculars, grain, shimmer. |
| `lib/theme.dart` | The two colour schemes and the serif stack. |
| `lib/reply.dart` | Sets the markdown models leak into replies. The only parser here, and the only tested file. |
| `lib/backend.dart` | Finds, launches and talks to the Go backend. |
| `macos/Runner/MainFlutterWindow.swift` | The window: borderless, transparent, floating, and the `NSVisualEffectView` that blurs the desktop. |

## How the glass is built

Three layers, outermost first:

1. **The window** — borderless and fully transparent, larger than the visible
   panel by a 38pt margin so the painted drop shadow has somewhere to fall.
2. **An `NSVisualEffectView`** inset by that margin, clipped to a
   continuous-corner squircle. This is what blurs the desktop: live, on the
   GPU, following whatever moves behind it.
3. **The Flutter view**, transparent, painting the material on top.

The PySide6 build this replaced could not do step 2 — Qt offers no backdrop
blur, so it screenshotted the desktop through Quartz once a second and blurred
the still by hand. That whole subsystem has no counterpart here.

One thing genuinely changed in the port. The Qt edge band *magnified the
captured backdrop* inside itself, the way the thick edge of a lens does. Those
pixels live in AppKit now and Flutter cannot sample them, so the band is lit
rather than bent. See `_paintRefraction` in `lib/glass.dart`.

Light and dark follow the system appearance. The Qt build instead measured the
luminance of the wallpaper behind the window, which there is no captured image
to do here.

## Talking to the backend

One JSON object per line, over the child process's stdin and stdout. See
[`../backend/protocol`](../backend/protocol/protocol.go) for the full vocabulary —
`submit`, `confirm`, `cancel` and `ping` going down; `ready`, `busy`,
`progress`, `status_update`, `response`, `confirm_request`, `hide_window`,
`finished`, `error` and `pong` coming back.

`lib/backend.dart` resolves the backend in three steps: a compiled `aether`
beside this executable (what a packaged `.app` carries), then the repo's
`backend/` found by walking up from the working directory and run with `go run`,
then whatever `aether` is on PATH. Set `AETHER_BACKEND_CMD` to point a build at
a binary of your choosing.

**The backend's stdout is the protocol.** Anything else printed there is a line
the frontend cannot parse. Its stderr is Aether's log and is forwarded to ours.

## Tests

```bash
flutter analyze
flutter test
flutter build macos --debug   # the only thing that compiles the Swift
```

`flutter test` never touches `macos/`, so the window shell, the vibrancy and the
method channel are only checked by an actual build. CI runs all three.
