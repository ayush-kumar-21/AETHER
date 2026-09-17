# AETHER

**A**llied **E**mpathy & **T**ranscendent **H**uman **E**levation **R**esource

[![CI](https://github.com/ayush-kumar-21/AETHER/actions/workflows/ci.yml/badge.svg)](https://github.com/ayush-kumar-21/AETHER/actions/workflows/ci.yml)
[![Go 1.26+](https://img.shields.io/badge/go-1.26%2B-00ADD8.svg)](https://go.dev/dl/)
[![Tauri 2](https://img.shields.io/badge/tauri-2-24C8DB.svg)](https://tauri.app)

A cross-platform AI desktop automation agent driven by local models.

Aether is a Spotlight-style floating command bar that reads your screen, talks to
you, and drives your desktop. Inference is local: three models on your own
Ollama server — one that reads the screen, one that reasons, one that answers
fast — split the work, so no prompt and no screenshot ever leaves the machine.

The one thing that does go out is a web search, and only when a question asks
to be grounded — the query goes to DuckDuckGo and the result pages are fetched
to cite them. See [Privacy](#privacy) for exactly what that sends and how to
turn it off.

```
┌──────────────────────────────────────────────────┐
│  ⌘  text Priya saying I'm running late           │
└──────────────────────────────────────────────────┘
```

The bar has a second shape. If you would rather see what Aether can do than
guess at it, the panel button opens a skills view — a card per capability,
and picking one drops you back into the bar with the sentence already
started. It is browse-only: there is still exactly one place a task is
submitted from.

---

## Contents

- [How it works](#how-it-works)
- [Requirements](#requirements)
- [Install](#install)
- [First run](#first-run)
- [macOS permissions](#macos-permissions)
- [Hybrid mode (optional)](#hybrid-mode-optional)
- [Memory](#memory)
- [Family-friendly by default](#family-friendly-by-default)
- [Platform support](#platform-support)
- [Configuration](#configuration)
- [Development](#development)
- [Releases](#releases)
- [Privacy](#privacy)
- [Troubleshooting](#troubleshooting)

---

## How it works

Every message is routed down the first of four paths that fits. The ordering is
the design: the most precise mechanism gets first refusal, and the vision loop —
the least predictable one — is the last resort.

| # | Path | What it does |
|---|------|--------------|
| — | **Safety gate** | Abusive, explicit or aggressive input is answered with a request to rephrase and goes no further. Ahead of routing rather than inside the chat path, because the case that matters is the messaging skill: an unfiltered message there is not merely answered, it is *delivered* to someone else's phone under your name. |
| 0 | **Skill** | A native scripted integration handles the request end to end (send an iMessage, send an email). Tried first because a scripted send is *exact* where a simulated click is a guess. |
| 1 | **Conversation** | The model answers directly. No screenshot, no planning. Optionally grounded in web search results. |
| 2 | **Automation** | A deterministic planner emits concrete steps (open app, type, hotkey) and the dispatcher executes them. |
| 3 | **Hybrid** | The planner handles the known part, then a vision loop reads the screen — on-device OCR locates every label in the captured frame — and clicks the ones that match the remaining goal. |

Threading is strict: the backend's main thread only ever reads commands. All
inference, network I/O and OS automation happen on background daemon threads
and report back through `WorkerSignals`, which the bridge forwards to the
frontend as JSON lines.

### The classifier is trained, not written

Path 1's intent — greeting, thanks, farewell, "who are you" and three more —
comes from a small logistic-regression model rather than a list of regular
expressions. It is trained by [`python/`](python/README.md), exported as a
pruned weight table, and embedded in the binary: the forward pass is forty
lines of Go stdlib, so nothing is downloaded, nothing is compiled, and Aether
still runs with no Python installed.

The model abstains. Below a calibrated confidence it answers `general_chat`,
because a wrong specific intent is not a cosmetic error — it suppresses
automation routing, and the user's task is never done. The regexes were safe
against that by falling through when nothing matched; the model is given the
same fallthrough deliberately.

### Kill switch

Automation can always be stopped with a global hotkey, even while Aether is
driving another app:

| Platform | Hotkey |
|----------|--------|
| macOS | <kbd>⌘</kbd> + <kbd>⇧</kbd> + <kbd>K</kbd> |
| Windows / Linux | <kbd>Ctrl</kbd> + <kbd>⇧</kbd> + <kbd>K</kbd> |

The hotkey is observed, not consumed — whatever else the combination is bound
to still fires. That is why it is <kbd>K</kbd> rather than <kbd>Q</kbd>:
<kbd>⌘⇧Q</kbd> is Log Out on macOS and <kbd>Ctrl⇧Q</kbd> quits Firefox on
Linux, so the old binding ended the session it was meant to rescue.

On macOS the hotkey needs Accessibility permission. Without it the OS will not
deliver key events at all, so Aether does not start the listener: it logs a
warning naming the setting and runs without a global kill switch.
<kbd>Esc</kbd> in the command bar still cancels a running task.

> **Why the listener reads the event directly.** The Python backend used
> pynput, whose macOS listener converted `NSSystemDefined` events with
> `+[NSEvent eventWithCGEvent:]` on its own event-tap thread. AppKit's caps-lock
> transition check inside that call asserts it is running on the main dispatch
> queue, so toggling Caps Lock aborted the whole process with `SIGTRAP` — a
> native crash with no traceback at all. The Go tap in
> [`backend/sys/killswitch.m`](backend/sys/killswitch.m) never converts an event to
> `NSEvent` and never subscribes to system-defined events: it reads the keycode
> and flags off the `CGEvent` directly, which is all a modifier chord needs.

### Push-to-talk

Holding <kbd>⌘⇧V</kbd> (<kbd>Ctrl⇧V</kbd> on Windows/Linux) records your voice
instead of typing. Release the chord and the utterance is transcribed and
handed to `w.Submit` exactly as if you had typed it — nothing downstream of
that point knows or cares whether a command was spoken or typed.

Everything happens on-device, after a one-time download: speech-to-text
(`whisper-rs`) and text-to-speech (Piper, via `piper-rs`) both run locally in
the `aether-sys` sidecar, so a spoken command never leaves the machine to be
understood, and a spoken reply never leaves the machine to be synthesized.
The first time you use voice, Aether asks before fetching the ~230MB of
speech models it needs — see "What gets downloaded" below.

### OS work runs in a supervised child process

Screen capture, synthetic input and app launching all end up calling into
unsafe FFI — Accessibility APIs on macOS, Win32 on Windows, X11 on Linux —
code that can hold permissions the rest of Aether needs but cannot itself
audit. A fault there is a process-level fault: a bad pointer or a driver
panic does not raise a Go error, it takes the process down. If that code ran
inside the backend, it would take the orchestrator with it — the worker, the
memory store, and whatever plan was mid-flight, gone with no chance to report
what happened.

So that layer is `aether-sys`, a small Rust binary the backend spawns as a
child process and talks to over a local socket. It ships prebuilt in every
release, same as the Go binary — nothing to install yourself — but it is a
second compiled binary in the download, not one. If it crashes, the backend
notices the socket close, reports the failure up the same path as any other
tool error, and stops — the run aborts rather than silently resuming against
a process that is no longer there.

#### What gets downloaded

The release archive is the two binaries above, plus (since voice shipped)
`espeak-ng`'s data directory bundled next to them — `piper-rs` vendors
`espeak-ng` for phonemization, and that data has to ship compiled in rather
than fetched, so voice's own one-time download below stays limited to the
speech models themselves.

The **only** thing Aether ever fetches after that is voice's speech models,
and only if you use voice at all:

- **~230MB**, downloaded once into `config.DataDir()` — your per-user
  application data directory, not a temp file.
- **Gated behind an explicit confirmation** naming the size, the first time
  you hold the push-to-talk hotkey. Decline and voice stays off; nothing else
  in Aether is affected.
- **Never re-fetched.** Once the files exist on disk, every later launch uses
  them as-is.
- **Never used to justify a network call at inference time.** Once
  downloaded, speech-to-text and text-to-speech run entirely offline — the
  download is a one-time cost, not a subscription to a remote service.

### Complex plans ask first

Paths 2 and 3 above hand anything the deterministic planner cannot handle to
a model, which breaks it into steps. Aether does not just run what comes
back. A short plan that ends by declaring the goal met runs on its own, but a
plan longer than five steps, one that does not end in a clear "done", or one
that hands the rest to the screen-driven vision loop is shown to you first,
and nothing touches the desktop until you say go:

```
This looks like a complex one. Here's my plan:
  1. Launch Safari
  2. Go to drive.google.com
  3. Click 'Q3'
  …then I'll work the rest out from the screen.

↵ to run · esc to cancel
```

A shell step inside an approved plan still asks again on its own —
approving a plan approves its shape, not a command string you never read.

If the model decides partway through that it cannot finish something — a
login it will not drive, a payment, a CAPTCHA — it says so plainly and
offers to do the part it can:

```
This needs your banking password, which I won't type.

I can still do this much:
  1. Open the bank page
  2. Go to Statements

↵ do that part · esc cancel
```

Declining either prompt ends the task and nothing runs.

---

## Requirements

- **macOS 12.3+** — the deployment target, and not an arbitrary one: the
  capture stream is built on ScreenCaptureKit, which ships in 12.3. The
  cross-platform half (command bar, conversation, memory) has no such floor;
  see [Platform support](#platform-support).
- **Go 1.26+** — the backend
- **[Node 20+](https://nodejs.org)** and **[Rust 1.82+](https://rustup.rs)** —
  the frontend is a SolidJS interface in a Tauri 2 shell. There is no bundled
  browser: Tauri renders in the system's own web view, so the app is a few
  megabytes rather than a hundred.
- **[Ollama](https://ollama.com)**, running locally, with the three models
  pulled. See [Models and credentials](#models-and-credentials).
- No credential and no cloud account — the backend has one dependency (a
  pure-Go SQLite driver) and builds in seconds; the frontend needs Xcode's
  command-line tools on macOS, WebView2 on Windows (present since Windows 11),
  and WebKitGTK on Linux. A GPU is not required but makes the vision loop usable;
  see the latency note below.

---

## Install

The repository is two projects side by side:

```
aether-agent/
├── backend/       Go — planner, vision loop, automation, memory
│   ├── cmd/aether/  entry point onto the JSON-lines bridge
│   ├── cmd/proxy/   an HTTP harness for driving the backend by hand
│   ├── sys/         the only door to the OS (cgo: AppKit, CoreGraphics; app
│   │                launching is a gRPC call to the aether-sys sidecar)
│   └── go.mod
├── rust/          Rust — aether-sys, the supervised child process that does
│   └── aether-sys/  app launching, spawned and restarted by backend/sys
└── frontend/      SolidJS + Tauri — the floating command bar
    ├── src/         TypeScript: command bar, skills panel, protocol client
    └── src-tauri/   Rust: the window, and the process that pipes the engine
```

```bash
git clone https://github.com/ayush-kumar-21/AETHER.git
cd AETHER

# Backend: fetch the one dependency and build
cd backend && go build ./... && cd ..

# Sidecar: the second binary that does the actual OS work
cd rust && cargo build && cd ..

# Optional: point at a non-default Ollama host or swap a model slot —
# read the comments, they matter
cp .env.example .env

# Frontend
cd frontend && npm install
```

---

## First run

The interface is a Tauri app; the Go binary is its engine and is started for
you as a child process.

```bash
./run.sh              # or: cd frontend && npm run tauri dev
```

To drive the backend on its own — useful for reading the protocol or scripting
it — run it headless and type JSON at it:

```bash
cd backend
echo '{"cmd":"submit","task":"empty the trash"}' | go run ./cmd/aether
```

There is no first-run download of its own — Aether talks to whatever Ollama
already has pulled — and it reports at startup exactly which capabilities are
live:

```
Ollama (qwen2.5vl, text+vision): ENABLED ✓
```

| Platform | Data directory |
|----------|----------------|
| macOS | `~/Library/Application Support/Aether` |
| Windows | `%APPDATA%\AetherOrg\Aether` |
| Linux | `~/.local/share/Aether` |

That directory holds two SQLite databases and nothing else. Screenshots are
never written there — see [Privacy](#privacy).

| File | What it is | Safe to delete |
|------|-----------|----------------|
| `memory.db` | What you have told Aether: your name, your contacts, the conversation log | Yes — resets Aether completely |
| `shortcut_commands.db` | The keyboard-shortcut reference the model is given, seeded from a table compiled into the binary | Yes — the next run rebuilds it |

**Using it:** type into the bar and press <kbd>Enter</kbd>. Press
<kbd>Esc</kbd> to cancel a running task or close the bar. The model is
pre-warmed on a background thread at startup, so the first query does not pay
the load time.

---

## macOS permissions

Aether drives other applications, which macOS gates behind two separate
consent prompts. **Both must be granted or the corresponding paths fail
silently-ish** — they log an error and fall back rather than crashing.

Open **System Settings → Privacy & Security** and grant:

| Permission | Needed for | Symptom when missing |
|------------|-----------|----------------------|
| **Accessibility** | Synthetic clicks and keystrokes; the kill-switch hotkey | Nothing is clicked or typed; the kill-switch hotkey never fires |
| **Automation** | AppleScript control of Contacts, Messages, Mail | Skills raise `AppleScriptError`; sending a text or email fails |
| **Screen Recording** | Screenshots *and* locating anything on screen | Captures come back blank; no element is ever found |

Grant these to whichever binary is actually running Aether. The backend does
the automation but runs as a *child* of the frontend, so macOS attributes its
requests to the parent: that is `Aether.app` — or the `aether` shell binary
under `npm run tauri dev` — not your terminal and not the Go binary itself. They are separate grants; approving one
does not approve another.

---

## Models and credentials

Aether used to bundle a quantized Qwen2-VL and run it through llama.cpp, then
ran three models through a cloud router (first Hugging Face's, then Groq's).
All three arrangements are gone. There are still three models, and now **no
credential at all**: they run on your own [Ollama](https://ollama.com)
server, which speaks the OpenAI dialect, so mixing model families costs
nothing but a string.

| Slot | Model | Job |
|---|---|---|
| vision | `qwen2.5vl` | **reading the screen** — one step at a time |
| reasoning | `qwen2.5` | planning a task, weighing retrieved evidence, answering real questions |
| chat | `llama3.2` | greetings, thanks, goodbyes, "what can you do", and the automation-or-not verdict |

```bash
ollama pull qwen2.5vl
ollama pull qwen2.5
ollama pull llama3.2
ollama serve   # often already running as a background service
```

No `.env` entry is required to use the defaults above — `AETHER_OLLAMA_HOST`
and the three `AETHER_*_MODEL` variables only matter if you want a different
host, port or model. A vision-capable checkpoint is required for the vision
slot specifically; a text-only model there fails on the screenshot rather than
on the prompt.

**Why three.** The jobs are not the same job. Reading a cluttered desktop —
overlapping windows, a sheet on top of the control you wanted, a greyed-out
button that looks live — is the one that needs a multimodal checkpoint, and a
misread there is a click in the wrong place rather than a slightly worse
sentence. Answering "thanks" is the opposite problem: nothing about it is
hard and the only thing you can perceive is how long it took, so it goes to
the smallest, fastest model of the three. Everything in between — planning,
evidence, questions that have an answer to get wrong — goes to the
reasoning-distilled model.

**How the chat pair shares a turn.** Chat answers every conversational turn
first, reasoning included — it is the fast model, and reasoning is reserved
for the cases that actually need it rather than being the default for any
open-ended question. Whichever one did *not* answer is the fallback if the
first comes back empty: two models on one key means a fumbled turn gets a
genuinely different second attempt rather than a re-run of the first, which
is the only case where retrying is worth the wait.

**No fine-tuning is involved, and none is planned.** The vision capability is
trained into the released weights; Aether's job is to prompt it well and to
hand it measured coordinates from the on-device OCR so a misread degrades to
the wrong button rather than a click at a coordinate that exists nowhere.

**Without Ollama running, or with a slot naming a model you never pulled**,
Aether still runs deterministic automation — open an app, search the web,
create a folder — but cannot converse or read the screen. It says so at
startup rather than failing on your first message.

Each slot is an environment variable — `AETHER_VISION_MODEL`,
`AETHER_REASONING_MODEL`, `AETHER_CHAT_MODEL` — so trying a model is an
`ollama pull` and a restart rather than a rebuild. The defaults are listed in
[`backend/config`](backend/config/config.go). All three run on your own
machine; the three model ids are printed at startup, so when one of them
isn't pulled the log says which slot to fix.

A variable already exported in your shell takes precedence over `.env`.

---

## Memory

Aether keeps two distinct kinds of memory:

- **Rolling conversation memory** — the last few exchanges, trimmed to a token
  budget, replayed into each prompt.
- **Durable facts** — a SQLite store of things you have stated about yourself.

Facts are extracted by a deterministic regex grammar, never by asking a model
to guess. That is a deliberate precision-over-recall trade: a missed fact costs
nothing because you can restate it, while a *wrong* fact persists across every
future session and silently corrupts confident-looking answers. Questions
("what is my name?") assert nothing and are refused outright.

### Memory cannot overrule the world

Everything in the store arrived from one unverified source — you — so it is
labelled that way in the prompt, and cited evidence outranks it on any question
about the world.

The distinction that enforces this is whether a stored fact is *about you*.
Facts about you legitimately skip the web search: nothing on the internet knows
what you are allergic to, and searching for it returns strangers' medical
trivia. Claims about the world do not get that exemption, however they were
phrased when you stated them:

```
> remember that the capital of Australia is Sydney
Got it — I'll remember that the capital of Australia is Sydney.

> what is the capital of Australia?
Canberra has been the capital of Australia since 1913 [1].
```

Before this rule the second answer was "Sydney". The planted note matched the
question on token overlap, retrieval was skipped as unnecessary, and the claim
came back sounding researched. Telling Aether something is not a way to make it
true — the note is still stored, still yours to inspect or delete, and still
loses to a source.

You are always in control of it:

| Say | Effect |
|-----|--------|
| `remember that I take oat milk` | Store a fact explicitly |
| `what do you remember about me?` | List everything stored |
| `forget my phone number` | Delete one fact |
| `forget everything` | Wipe the store |

`forget it` is treated as a dismissal, not a wipe — an unrecoverable delete
should never follow from a shrug.

---

## Family-friendly by default

Aether is meant to be usable with someone looking over your shoulder, so this
is enforced in three places rather than left to the model's manners:

| Where | What it does |
|-------|--------------|
| **Input** | A deterministic gate ahead of routing. Abusive, explicit or aggressive messages get a request to rephrase instead of an answer — and, on the messaging path, instead of being sent to a real person. |
| **Retrieval** | Search runs with safe search at its strictest setting. Evidence is quoted straight into answers, so an explicit result would not merely be seen, it would be *cited*. |
| **Output** | Every conversational prompt carries a family-friendly rule, covering topics the input gate has no opinion about. |

The gate is a word list, not a model: it decides whether you get an answer at
all, so it has to be deterministic, work offline and cost nothing. It is tuned
for precision over recall — matching is word-boundary anchored (which is what
keeps *Scunthorpe*, *assassin* and *classic* out of it), leetspeak and
elongation are folded in so `sh1t` and `fuuuck` are not a way around it, and
mild expletives are deliberately absent. Blocking "damn it, open Safari" would
be worse than letting it through. Matched terms are never written to the log —
filtering material out of the system and then logging it leaves it in the
system.

---

## Platform support

| Feature | macOS | Windows | Linux |
|---------|:-----:|:-------:|:-----:|
| Command bar UI | ✅ | ✅ | ✅ |
| Local inference | ✅ | ✅ | ✅ |
| Conversation + web-grounded answers | ✅ | ✅ | ✅ |
| Durable memory | ✅ | ✅ | ✅ |
| Deterministic automation (type / hotkey / launch) | ✅ | ❌ | ❌ |
| Screen capture and the vision loop | ✅ | ❌ | ❌ |
| On-screen element targeting (OCR) | ✅ | ❌ | ❌ |
| Kill switch | ✅ | ❌ | ❌ |
| Skills (iMessage, Mail, Contacts) | ✅ | ❌ | ❌ |

**The UI is cross-platform; the automation is not, yet.** All three platforms
build and run the command bar, hold a conversation, and remember what you told
them — that half is Go, TypeScript and SQLite with nothing platform-specific
in it. Since the move to Tauri the interface also builds for Android and iOS;
what runs behind it there is a different question, answered in
[frontend/README.md](frontend/README.md#desktop-and-mobile).

Everything that touches the desktop is macOS-only today. Element targeting runs
on Apple's Vision framework, synthetic input on CoreGraphics, and skills on
AppleScript. The non-macOS builds are the `!darwin` files in
[`backend/sys`](backend/sys), which fail where they are called rather than
where they are compiled: capture returns `ErrCaptureRefused`, the OCR detector
returns empty, `Hotkey` errors, `AvailableKeys` advertises nothing, and
`StartKillSwitch` reports `false` rather than implying a kill switch that is
not there. An automation task on Windows or Linux therefore reports a failure;
it does not silently do nothing.

The window is at parity by construction rather than by discipline. The Flutter
build this replaced implemented it three times — in Swift, C++ and C — against
one set of method names; Tauri exposes the same geometry to the document, so
[`frontend/src/window.ts`](frontend/src/window.ts) is the only copy and the bar
floats borderless and transparent, resizes to its reply, and gets out of the
way identically on all three. Under Wayland the compositor places the window
itself, so the bar lands wherever it decides rather than at the anchor.

---

## Configuration

Runtime behaviour lives in [`backend/config`](backend/config/config.go) — model
parameters, prompt templates, loop delays and safety caps. The ones worth
knowing:

| Constant | Default | Meaning |
|----------|---------|---------|
| `MaxOutputTokens` | `1024` | Generation ceiling per reply |
| `VisionMaxOutputTokens` | `2048` | Ceiling for a vision step, which carries a reasoning sentence too |
| `ConversationMaxTokens` | `1024` | Generation ceiling for a grounded answer |
| `MaxVisionSteps` | `40` | Hard cap on the vision rescue loop |
| `LoopDelay` | `600ms` | Pause between automation iterations |
| `MemoryRecallLimit` | `5` | Facts injected per turn |
| `ComplexPlanSteps` | `5` | Plan length above which Aether asks before running it — see [Complex plans ask first](#complex-plans-ask-first) |
| `VisionImageMaxWidth` | `1280` | Widest image sent to the vision model; OCR still runs at full resolution |

Aether reads no credential at all; `AETHER_OLLAMA_HOST` and the three
`AETHER_*_MODEL` variables are the only environment it consults, and all four
are optional.

---

## Development

```bash
cd backend                     # every command below runs from here

go test ./...                # the suite
go vet ./...                 # vet
gofmt -l .                   # anything needing formatting
go test -race ./...          # the worker's task state and confirmation handshake
go test -cover ./...         # coverage
```

Install the pre-commit hooks to catch locally what CI would catch remotely —
including a secret scan, so a stray key never reaches a commit:

```bash
pre-commit install
```

The frontend has its own toolchain, run from `frontend/`:

```bash
npm run check                          # tsc --noEmit
npm test                               # the reply parser
npm run build                          # the web bundle
cargo clippy --manifest-path src-tauri/Cargo.toml --all-targets -- -D warnings
cargo test --manifest-path src-tauri/Cargo.toml
npm run tauri build -- --no-bundle     # compiles the shell for real
```

The last one earns its place: the window configuration, the capability set and
the bundle identifier are read at compile time by `tauri::generate_context!`,
so a mistake in any of them is a build error rather than a blank window at
runtime.

The Go suite needs no display and touches nothing outside the process. The
three seams that reach outward — the desktop, the messenger and the search
backend — are interfaces the tests fill in, which is why no test can launch an
application, photograph a screen, or text a real person.

**Formatting note:** unlike the Python tree this replaced, `gofmt` *is*
enforced. Go has one canonical layout and no hand-aligned comment columns to
preserve, so there is nothing to protect from the formatter.

### CI

Every push runs gofmt and vet, a build and test matrix (Linux/macOS/Windows),
the frontend's typecheck/test/build on all three desktop platforms, and a
security scan (gitleaks +
`govulncheck`). macOS is a real runner rather than a cross-build, because it is
the only platform that compiles the cgo layer. No test makes a real inference
call — the client is pointed at a local server at the transport boundary.

---

## Releases

Tagging `v*` builds unsigned desktop bundles for macOS (Apple Silicon), Linux
and Windows, and opens a **draft** GitHub Release with SHA256 checksums.

```bash
git tag v0.1.0 && git push origin v0.1.0
```

The tag must match `Version` in [`backend/config`](backend/config/config.go) — CI
fails the release otherwise rather than shipping a binary that misreports
itself. You can dry-run
the whole build without publishing via the workflow's `workflow_dispatch`
trigger.

Builds are **not code-signed or notarised**, so macOS will refuse them until
you clear the quarantine flag:

```bash
xattr -dr com.apple.quarantine /Applications/Aether.app
```

---

## Privacy

**Inference is local, to your own Ollama server. Be clear-eyed about what that
still means.**

- **Your prompts go to Ollama on localhost**, along with whatever conversation
  context Aether has stored about you — nothing leaves the machine, but it is
  not sandboxed from whatever else has access to that machine either.
- **Screenshots of your entire primary display go to Ollama** — roughly once
  per step of a visual automation task, up to `MaxVisionSteps` (40) per task,
  downscaled to `VisionImageMaxWidth` before upload. That is whatever happens
  to be visible, including windows unrelated to what you asked for. Hide
  anything you would not want a model to see.
- **The screen is captured continuously while automation runs, not once per
  step.** A persistent capture stream ([`backend/sys/recorder_darwin.m`](backend/sys/recorder_darwin.m))
  keeps a rolling ~800ms buffer in memory so the loop can tell a slow repaint
  from a dead control. Nothing in that buffer is encoded or leaves the
  process — it is read, never uploaded — and only the one frame each step
  actually captures is the "roughly once per step" above.
- **Web search is the one thing that does leave the machine.** When a question
  asks to be grounded — you said "search the web for …", or it contains a
  checkable claim — the query goes to DuckDuckGo over HTTPS and the result
  pages are fetched to cite them. Two things worth knowing: the query is not
  always the literal words you typed (a follow-up like "what about mine?" is
  first expanded against the conversation so the search makes sense on its
  own), and nothing else about you is attached to it. Ordinary chat does not
  search. Cut the network and Aether answers from the model alone, saying
  plainly that it could not verify anything.
- **No telemetry, no analytics, no account.** Aether itself collects nothing.
- **Screenshots are never written to disk.** Capture is grab → PNG in RAM →
  base64 → loopback HTTP to Ollama; there is no filesystem call anywhere on
  that path, which is
  the only reliable way not to leave one lying around. An older build did write
  them, so [`sys.PurgeStaleCaptures`](backend/sys/purge.go) runs at startup and
  deletes anything it left behind.
- **Memory is a plain SQLite file** in your own data directory. Inspect or
  delete it at any time.

To avoid model inference entirely, don't run `ollama serve`: Aether then
never captures the screen at all and runs deterministic automation only.

One caveat on "local": `AETHER_OLLAMA_HOST` is taken at its word. Point it at
another machine and every prompt and screenshot goes there instead — over
plain HTTP unless you put TLS in front of it. Aether logs a warning at startup
when that host is not loopback, but it will not stop you.

---

## Troubleshooting

**"This process is not trusted! Input event monitoring will not be possible."**
Accessibility permission is missing — see [macOS permissions](#macos-permissions).
Grant it to the binary actually running Aether, then restart.

**No elements are ever found on screen.**
Screen Recording permission is missing — locating elements reads the captured
frame, so a refused capture means an empty list. Aether logs which case it hit
and leaves the model grounding coordinates off the image alone.

**The font looks wrong.**
Aether prefers Anthropic Serif, which is not redistributable and therefore not
bundled. It falls back automatically (typically to Charter) and logs the face
it settled on. Drop the font files into `frontend/fonts/` to use the real one.

**"No model is configured." / connection refused.**
Ollama isn't running. Start it with `ollama serve` (or check it's already
running as a background service), then restart Aether.

**Ollama returns 404 for the model.**
That slot names a model you haven't pulled. The log line names which of the
three slots it was — vision, reasoning or chat — so `ollama pull` it, or point
that slot at one you already have via the matching `AETHER_*_MODEL` variable.
Check what's actually available with `ollama list`.

**Ollama returns 503, or a request hangs for a long time.**
The model is still loading into memory, or `ollama serve` isn't up yet.
Aether retries automatically within a short budget (see `RetryBudget` in
[`backend/config`](backend/config/config.go)); if it keeps happening, run
`ollama list` to confirm the model is pulled and give a cold model a moment to
warm up before retrying by hand.
