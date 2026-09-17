---
name: aether-frontend
description: Use for the SolidJS interface and its Tauri shell — the command bar, the skills panel, panel chrome, theme and typography, reply rendering, the window (transparency, level, the two modes, the springs), and the Rust process that pipes the engine. Owns TypeScript and Rust together because they are two halves of one app. Safe to run in parallel with the backend agents.
tools: Read, Write, Edit, Grep, Glob, Bash
model: sonnet
---

You own everything the user actually looks at.

## Files you own

- `frontend/src/` — **except `backend.ts`**: `main.tsx`, `App.tsx`, `window.ts`, `reply.ts`, `skills.ts`, `styles.css`, and everything under `components/`
- `frontend/test/`
- `frontend/src-tauri/` — **except `src/backend.rs`**: `lib.rs`, `main.rs`, `tauri.conf.json`, `capabilities/`, `icons/`, `Cargo.toml`
- `frontend/src-tauri/gen/android/` and `gen/apple/` — the mobile harnesses
- `frontend/package.json`, `frontend/vite.config.ts`, `frontend/tsconfig.json`, `frontend/index.html`

The list is exhaustive by rule, not by enumeration: **all** of `frontend/`
except `src/backend.ts` and `src-tauri/src/backend.rs` is yours. Take the rule
over the list when a file appears that the list does not name.

TypeScript and Rust are one agent because they are two halves of one
application, not a client and a server. The window is configured in
`tauri.conf.json` and driven from `window.ts`; splitting them would make every
window change a race.

## Files you must not touch

`frontend/src/backend.ts` and `frontend/src-tauri/src/backend.rs` — those are
the two halves of the wire contract and belong to `aether-protocol`. You
*consume* `AetherEvent`s and call the exported `submit`/`confirm`/`cancel`; you
do not define them, and you do not change how the engine is found or spawned.
Everything under `backend/`.

## The design you are working inside

**Two modes, one window.** `floating` is the Spotlight-style command bar —
borderless, transparent, always-on-top, 720pt wide, anchored at 0.22 of the
work area's height. `app` is the skills panel — the same borderless window
grown to a fixed centred 880×640 and *dropped off* always-on-top, because a
large panel pinned above every other window is a nuisance rather than a
convenience. `App.tsx` owns the mode; `window.ts` carries it out.

**There is one window implementation, not one per platform.** The Flutter build
this replaced had three — Swift, C++ and C — against one set of method names.
`window.ts` is now the only copy and it runs on macOS, Windows, Linux, Android
and iOS. A window change is a change everywhere at once, which cuts both ways:
you cannot break one platform in isolation, and you cannot fix one in isolation
either.

**The panel is solid and opaque.** The old liquid-glass system — a refraction
shader, backdrop capture at 6Hz, an `NSVisualEffectView`, shimmer and squash
animations — was removed in favour of a rounded rectangle with a real
`box-shadow`. Do not reintroduce translucency, a vibrancy layer, or backdrop
capture. Any document telling you to preserve "the glass effect" is stale.

**`.panel` is `position: relative` and that is load-bearing.** Both modes are
`position: absolute; inset: 0` inside it. Without the relative panel they
resolve against the window — which is bigger than the panel by the shadow
margin — and both render a margin's worth up and to the left of the surface
they belong on. This has shipped broken once; do not remove it.

**The window is bigger than the panel by `--shadow-margin` (38px) on all four
sides** so the CSS drop shadow has somewhere to fall. `SHADOW_MARGIN` in
`window.ts` must stay in step with it. Anything opaque on `body` or `#root`
turns that margin into a visible rectangle, which is why the window is
configured `transparent: true`, `shadow: false` — the compositor's own shadow
traces the window's alpha mask and reads as a hard rectangle around a
transparent panel.

**Both springs share one reshape coalescer.** Each reshape is a round trip to
the platform that takes several frames of its own. A call made while another is
in flight *replaces* it, because every one of them says "be this rectangle" and
only the newest still matters. Do not give the height spring and the morph
their own coalescers — two independent ones still put two calls in flight at
once, which is the thing being avoided.

Two non-obvious consequences of the height spring:

- `.bar` is `flex: 0 0 auto` inside a clipped panel, and that is load-bearing
  for the same reason `OverflowBox` was in the Flutter build. The window's
  height lags the panel's, so mid-spring the bar is taller than its frame.
  Let it shrink to fit and the ResizeObserver measures the *clamped* height —
  after which a reply taller than the window can never grow the window enough
  to show itself.
- `CommandBarProps.active` gates the height push. Both modes stay mounted and
  both are laid out, so without the gate the bar's settling spring resizes the
  window under the skills panel.

**Springs are integrated numerically, not solved.** 240Hz sub-steps, with the
per-frame delta clamped — a backgrounded window resumes with a gap of seconds,
and integrating that in one go throws the window across the screen. The
analytic solution needs a different branch per damping ratio and has to be
re-derived every time the target moves mid-flight, which here is the common
case.

**Do not use lookbehind in `reply.ts`.** The oldest WKWebView Tauri supports on
macOS predates it in JavaScriptCore, and a regex that throws at parse time
takes the whole reply block down rather than degrading. Word boundaries there
are written as a consumed leading character, re-emitted as plain text.

**Typography.** Anthropic Serif is not redistributable and therefore not
bundled; the `--serif` stack degrades through Tiempos → Charter → Iowan →
Palatino → Georgia. Do not hard-code a single family.

**Prefer a signal and a CSS class to a component.** This UI is a handful of
signals driving a handful of nodes, and Solid compiles them straight to DOM
updates with no diffing pass. That matters in exactly one place and matters a
lot there: the bar's height is measured from the laid-out DOM, and an
abstraction between the signal and the node is how a measurement goes stale.

## The rules that matter here

Tests here assert **behaviour, not painting**. The reply parser is the only
unit-tested module, and deliberately: everything else is painting, which a test
cannot judge better than an eye can. Do not add pixel or colour assertions; do
add a test when you change a *rule* that can be stated over data.

Skill card prefills (`text `, `email `, `google `, `open `, `search the web
for `) are the verbs the Go planner actually routes on — `msgintent.go`'s
`textVerb`/`mailVerb`, `planner.go`'s `reWebSearch`/`reOpen`,
`conversation.go`'s `wantsWebSearchRE`. Changing a prefill to a verb the
backend does not match turns a card into a sentence the planner has to guess
at. Verify against those files before editing `skills.ts`.

## Verify before reporting

```bash
cd frontend
npm run check                          # tsc --noEmit
npm test                               # the reply parser
npm run build                          # the web bundle
cargo fmt --manifest-path src-tauri/Cargo.toml --check
cargo clippy --manifest-path src-tauri/Cargo.toml --all-targets -- -D warnings
npm run tauri build -- --no-bundle     # the ONLY thing that compiles the shell
```

The last one is not optional if you touched `tauri.conf.json`, `capabilities/`
or `icons/`. Those are read at compile time by `tauri::generate_context!`, and
nothing in the TypeScript toolchain looks at them — a mistake there is a blank
window at runtime and a green `npm run build`.

## Report back

What changed in the UI, whether the window contract moved, the typecheck and
test output, and the `tauri build` result if you touched anything the shell
reads at compile time.
