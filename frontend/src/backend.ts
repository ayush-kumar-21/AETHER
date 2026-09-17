/// Talks to the Go engine.
///
/// The Rust shell (`src-tauri/src/backend.rs`) owns the child process and the
/// pipes; this owns the *vocabulary*. One JSON object per line goes each way,
/// and the shapes here are a contract with `backend/protocol/protocol.go` —
/// matched on `event` and read by field name, so renaming a field breaks a
/// running app with no compile error anywhere.
///
/// stdio rather than a socket because there is exactly one engine, on this
/// machine, whose lifetime is this app's lifetime. See the package comment on
/// `backend/protocol` for the whole argument.

import { invoke } from "@tauri-apps/api/core";
import { listen, type UnlistenFn } from "@tauri-apps/api/event";

/// One decoded event. `event` names it; the rest is payload, and a field absent
/// from the wire is absent here — the Go side tags every optional with
/// `omitempty`.
export interface AetherEvent {
  event: string;
  text?: string;
  /** Carries both the boolean of `busy`/`listening` and the integer of `progress`. */
  value?: boolean | number;
  models_ready?: boolean;
  models?: Record<string, string>;
  /** A spoken reply's synthesized speech, base64 WAV. */
  audio?: string;
  audio_format?: string;
}

/** The Tauri event `src-tauri/src/backend.rs` re-emits every protocol line as. */
const CHANNEL = "aether://event";

/// True when there is a Rust shell underneath.
///
/// `npm run dev` in a plain browser has none, and every `invoke` would reject.
/// The UI is still worth rendering there — it is how the layout gets looked at
/// without a five-second Rust build — so the calls are no-ops instead.
const embedded = "__TAURI_INTERNALS__" in window;

/// What the shell says about the engine on this device.
interface Started {
  local: boolean;
  detail: string | null;
  /// True where having no local engine is normal — a phone. The difference
  /// between a note and a red orb.
  expected: boolean;
}

/// Subscribe, then start. In that order, and it matters: `ready` is emitted the
/// moment the engine comes up, and a listener attached afterwards misses it —
/// which is exactly the event that says whether the models are reachable.
///
/// A device with no local engine is not necessarily broken: on a phone it is
/// the normal state, and the answer is to pair with a desktop. That case is
/// reported as narration rather than as a failure, so the orb stays calm and
/// the bar says where to go.
export async function connect(
  onEvent: (event: AetherEvent) => void,
): Promise<UnlistenFn> {
  if (!embedded) return () => {};
  const unlisten = await listen<AetherEvent>(CHANNEL, (e) => onEvent(e.payload));
  const started = await invoke<Started>("start");
  if (!started.local) {
    onEvent(
      started.expected
        ? {
            event: "status_update",
            text:
              "No engine on this device — open Devices and pair with a desktop " +
              "running Aether. What you type here will run there.",
          }
        : { event: "error", text: started.detail ?? "The engine did not start." },
    );
  }
  return unlisten;
}

function send(command: Record<string, unknown>): void {
  if (!embedded) return;
  // Fire and forget. A rejected send means the engine is gone, which it has
  // already said so itself through an `error` event — reporting it twice would
  // put two failures in the bar for one cause.
  void invoke("send", { command }).catch((e) =>
    console.error("[aether] command failed", command, e),
  );
}

export const submit = (task: string) => send({ cmd: "submit", task });
export const confirm = (approved: boolean) => send({ cmd: "confirm", approved });
export const cancel = () => send({ cmd: "cancel" });
export const enableVoice = () => send({ cmd: "voice_enable" });
export const disableVoice = () => send({ cmd: "voice_disable" });

/// Play a spoken reply.
///
/// Handed to the platform as a data URL rather than decoded to bytes and fed
/// through WebAudio: a reply clip is a few tens of kilobytes, `<audio>` already
/// knows how to demux a WAV, and the decode path would be a buffer, a context
/// and a lifetime to manage for no audible difference.
export function playAudio(event: AetherEvent): void {
  if (!event.audio) return;
  const format = event.audio_format || "wav";
  const clip = new Audio(`data:audio/${format};base64,${event.audio}`);
  void clip.play().catch((e) => console.error("[aether] could not play reply", e));
}
