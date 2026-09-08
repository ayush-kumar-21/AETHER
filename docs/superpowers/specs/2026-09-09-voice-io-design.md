# Voice I/O: push-to-talk, local models, no new command path

**Date:** 2026-09-09
**Status:** designed

Speech in, speech out, using models pulled once and run locally — never a
remote inference call for audio. Activation is push-to-talk, not a wake word:
hold a global hotkey, speak, release. The single biggest simplification in
this design is that voice never becomes a new way to *do* anything — it
becomes text, and that text takes the exact path a typed command already
takes.

## Where this sits

```mermaid
flowchart LR
    subgraph Flutter["Flutter frontend"]
        UI["command bar / mic indicator"]
        Player["audio playback"]
    end
    subgraph Go["Go orchestrator (backend/)"]
        Worker["worker.Submit() — unchanged"]
        VoiceGo["backend/voice — orchestration only"]
    end
    subgraph Rust["Rust sidecar (aether-sys)"]
        Hotkey["hotkey tap"]
        Capture["mic capture"]
        STT["whisper.cpp — resident"]
        TTS["Piper — resident"]
    end

    UI -- "stdio: submit/confirm" --> Worker
    Hotkey --> Capture --> STT
    STT -- "AwaitUtterance -> text" --> VoiceGo
    VoiceGo --> Worker
    Worker -- "EventResponse" --> VoiceGo
    VoiceGo -- "Speak(text)" --> TTS
    TTS -- "audio bytes" --> VoiceGo
    VoiceGo -- "stdio: audio event, base64" --> Player
```

Three processes, one job each, matching the split the Go↔Rust seam already
established: Rust touches the OS and runs the models; Go orchestrates and
still owns nothing audio-specific beyond relaying; Flutter is the only place
that plays sound or asks the user anything.

## Why voice needs no new command path

```mermaid
sequenceDiagram
    participant User
    participant Sidecar as Rust sidecar
    participant Go as Go worker
    User->>Sidecar: hold hotkey, speak, release
    Sidecar->>Sidecar: local whisper.cpp transcription
    Sidecar-->>Go: AwaitUtterance returns text
    Go->>Go: w.Submit(text)
    Note over Go: identical to a typed "submit" command —<br/>no new task-execution logic anywhere
```

A typed command and a spoken command are indistinguishable the moment text
reaches `Worker.Submit`. Every existing behavior — planning, dispatch,
confirmation, memory — applies unchanged.

## The capture and transcription seam

`AwaitUtterance` mirrors an idiom the seam already proved with `WaitFrontmost`:
block server-side, return once, deadline-bounded. Go runs it in a background
loop for the process's lifetime.

```mermaid
sequenceDiagram
    participant Go
    participant Rust as aether-sys
    loop while voice is enabled
        Go->>Rust: AwaitUtterance(chord, max_duration_ms)
        Note over Rust: blocks until chord is held then released,<br/>or max_duration_ms trips
        Rust->>Rust: capture PCM -> whisper.cpp (resident model)
        Rust-->>Go: UtteranceText{text}
        Go->>Go: w.Submit(text)
    end
```

```proto
service Voice {
  rpc AwaitUtterance   (AwaitRequest) returns (UtteranceText);
  rpc Speak            (SpeakRequest) returns (SpeechAudio);
  rpc EnsureVoiceModels(Empty)        returns (stream ModelProgress);
}

message AwaitRequest   { string chord = 1; int64 max_duration_ms = 2; }
message UtteranceText  { string text = 1; }
message SpeakRequest   { string text = 1; }
message SpeechAudio    { bytes audio = 1; string format = 2; } // WAV
message ModelProgress  { string model = 1; int64 bytes_done = 2; int64 bytes_total = 3; bool done = 4; string error = 5; }
```

`chord` and `max_duration_ms` are policy Go owns and sends per call — the
sidecar holds no timeout or hotkey configuration of its own, matching how
`LaunchTimeout` already works for application launching.

Hotkey detection reuses the same event-tap mechanism the kill switch already
needs on every platform ([killswitch_darwin.go](../../../backend/sys/killswitch_darwin.go)
is real; `input_other.go` stubs it elsewhere) — this is new sidecar territory
either way, so it is built once, for both.

## Local models: pulled once, run resident, never called over the network

| Direction | Engine | Rust binding | Why |
|---|---|---|---|
| STT | whisper.cpp | `whisper-rs` | Direct FFI, no subprocess-per-utterance; loaded once at sidecar startup and reused |
| TTS | Piper | `ort` (ONNX Runtime) | MIT-licensed, small, purpose-built for exactly this |

Same engine and model on macOS, Windows and Linux — a deliberate choice over
letting macOS and Windows use their free built-in speech APIs, trading a
download on all three platforms for identical behavior everywhere. Model
files live under `config.DataDir()`, the same directory memory and the
shortcut database already use, and are fetched exactly once.

**This is a real, first-time download — not something to pull silently.**
whisper `base.en` (~142 MB) plus one Piper voice (~60–100 MB) is a few hundred
MB. Two pieces already in the protocol carry this without inventing anything
new:

```mermaid
sequenceDiagram
    participant User
    participant Flutter
    participant Go
    participant Rust as aether-sys

    User->>Flutter: enable voice (first time)
    Flutter->>Go: (existing) toggle
    Go->>Flutter: EventConfirmRequest("download ~230MB of speech models?")
    User->>Flutter: approve
    Flutter->>Go: CmdConfirm{approved:true}
    Go->>Rust: EnsureVoiceModels() [streams]
    loop until done
        Rust-->>Go: ModelProgress{bytes_done, bytes_total}
        Go-->>Flutter: EventProgress
    end
    Rust-->>Go: ModelProgress{done:true}
    Note over Go,Rust: voice now available; AwaitUtterance loop starts
```

`EnsureVoiceModels` is the seam's **first streaming RPC** — every RPC built so
far (`Launch`, `WaitFrontmost`, `Health.Check`) is unary. A multi-hundred-MB
download over time is the first thing that actually needs incremental
progress rather than a single blocking return, so this is new territory for
the seam, not a silent extension of the existing pattern. `ModelProgress`
carries `error` explicitly — a failed download degrades to "voice
unavailable, typed input still works," the same graceful-degradation posture
`StartSidecar` itself, the memory store, and the shortcut database already
use.

## Getting synthesized audio to Flutter

```mermaid
flowchart LR
    Worker["worker emits EventResponse(text)"] --> VoiceGo
    VoiceGo["backend/voice"] -- "Speak(text)" --> TTS["Piper, sidecar"]
    TTS -- "WAV bytes" --> VoiceGo
    VoiceGo -- "base64 in a new Event field, over the existing stdio channel" --> Flutter
    Flutter -- "standard audio package" --> Speaker(("🔊"))
```

The protocol is deliberately small JSON lines over stdio, and this codebase
already keeps binary data (screenshots) out of that channel entirely, never
touching disk. A reply's audio is a few hundred KB — base64 in a new
`Event.Audio` field costs ~33% bloat on a local pipe with no real bandwidth
pressure, and needs no file lifecycle. A temp-file handoff was rejected: it
would be the first thing in this codebase to write generated audio to disk,
breaking the "nothing touches disk" posture screenshots already established,
to save a cost (pipe bandwidth) that does not matter locally.

## What must not change

- `Worker.Submit`, the planner, dispatch, memory, confirmation — none of it
  knows voice exists. Text is text.
- The protocol gains fields (`Event.Audio`, `Event.AudioFormat`) and two
  commands (`voice_enable`, `voice_disable` — bare booleans, no payload), not
  new event *kinds* beyond what `ConfirmRequest`/`Progress` already cover for
  the download flow.
- Typed input keeps working exactly as today, unconditionally. Voice is
  additive: opt-in per session, and a reply is only spoken when the task that
  produced it arrived by voice — a typed command does not suddenly talk back.

## Explicitly out of scope

Wake-word activation (push-to-talk only, this design). Mixed local/remote
engines (rejected in favor of one downloaded model everywhere). Any change to
how tasks are planned or dispatched — voice is an input/output modality, not
a capability. Model choice tuning (exact whisper/Piper model size) is a
config default, not an architectural decision, and is expected to be revisited
without a design change.

## Decisions taken

- **Push-to-talk over wake word**, because it needs no continuous audio
  processing when idle, no keyword-spotting model, and no false-positive
  tuning — it reuses the kill switch's proven event-tap mechanism outright.
- **Voice capture and both models live in the Rust sidecar**, as the first
  slice of the OS-work migration's next sub-project, rather than new cgo in Go
  or waiting for the rest of that sub-project to land first.
- **One downloaded model on all three platforms**, over letting macOS and
  Windows use their free built-in speech frameworks the way OCR already does
  with Vision — consistency of behavior was chosen over minimizing what gets
  downloaded.
- **`AwaitUtterance` returns text, not audio** — STT happens locally right
  after capture, so there is no reason to ship raw audio back to Go at all.
- **TTS audio crosses the existing stdio protocol as base64**, not a temp
  file, to avoid being the first thing in this codebase that writes generated
  audio to disk.
