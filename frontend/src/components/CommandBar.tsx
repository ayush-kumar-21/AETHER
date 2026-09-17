/// The floating command bar.
///
/// The same layout as the Flutter build it replaces — orb · input · hint, then
/// a ruled reply block, then a progress bar — the same state machine, and the
/// same rules about which of them wins.
///
/// The window's chrome belongs to `window.ts`. This owns what is drawn inside
/// it and, through the height spring, tells the window how tall to be.

import { For, Show, createEffect, createSignal, onCleanup, onMount } from "solid-js";
import type { JSX } from "solid-js";

import * as backend from "../backend";
import type { AetherEvent } from "../backend";
import { renderReply } from "../reply";
import { HEIGHT_SPRING, Spring, hide, quit, setPanelHeight, show } from "../window";
import { Icon } from "./Icon";

/// Prompt shown whenever the bar is waiting for a fresh instruction.
const DEFAULT_PLACEHOLDER = "Tell Aether what to do …";

/// Typed replies that count as approving a pending confirmation. Anything else
/// — including silence-breaking chatter — declines, because the cost of a false
/// "yes" is an irretrievable sent message.
const AFFIRMATIVE = new Set([
  "",
  "y",
  "yes",
  "yeah",
  "yep",
  "ok",
  "okay",
  "send",
  "send it",
  "confirm",
  "do it",
  "go",
]);

/// Names a colour role rather than a colour, so the emphasis survives a scheme
/// swap — the scheme can change underneath the text, and a stored colour
/// belongs to the scheme it came from.
type Role = "ink" | "ink_dim" | "error" | "success" | "accent" | null;

export interface CommandBarProps {
  /// Whether this bar is the surface the window is currently sized to.
  ///
  /// Both shapes stay mounted and both are laid out, so without this the bar
  /// would keep reporting its own height while the skills panel is on screen
  /// and drag the window back down to command-bar size. False for the whole of
  /// a mode change too, not only once it lands: the shell's spring owns the
  /// window while it is in flight, and two springs driving one window fight.
  active: () => boolean;

  /// Switch to the skills panel. Omitted — and so not offered — when the bar is
  /// used on its own.
  onOpenApp?: () => void;

  /// The opening words of a task, handed over when a skill card is picked. The
  /// counter is what makes picking the same card twice a second event rather
  /// than a no-op.
  prefill: () => { text: string; seq: number };
}

export function CommandBar(props: CommandBarProps): JSX.Element {
  let barEl!: HTMLDivElement;
  let inputEl!: HTMLInputElement;

  const [busy, setBusy] = createSignal(false);
  const [awaitingConfirm, setAwaitingConfirm] = createSignal(false);
  /// The worker emits `finished` after `error`, unconditionally. Without this
  /// flag the finish handler resets the orb to its idle pearl a few
  /// milliseconds after the error handler turned it red, so a failed task
  /// looked exactly like a successful one.
  const [taskFailed, setTaskFailed] = createSignal(false);
  const [statusText, setStatusText] = createSignal("");
  const [statusRole, setStatusRole] = createSignal<Role>(null);
  const [progress, setProgress] = createSignal<number | null>(null);
  const [placeholder, setPlaceholder] = createSignal(DEFAULT_PLACEHOLDER);
  const [voiceEnabled, setVoiceEnabled] = createSignal(false);
  /// True for the whole "recording-or-waiting" span the `listening` event
  /// covers. Deliberately a separate flag from `busy`: they can each be true
  /// while the other is false (mid-utterance nothing else is busy; mid-task
  /// nothing is listening), and folding them into one is exactly the bug this
  /// indicator exists to fix.
  const [listening, setListening] = createSignal(false);

  let wasHidden = false;

  const inputEnabled = () => !busy() || awaitingConfirm();

  // -- Window sizing ----------------------------------------------------------

  /// The window's height is not the laid-out height — it is the spring's
  /// current position, travelling to it and overshooting on the way.
  const height = new Spring(HEIGHT_SPRING, 0, (h) => {
    if (props.active()) void setPanelHeight(h);
  });

  /// Re-assert this bar's height when the shell switches back to it.
  ///
  /// The window is whatever size the skills panel left it and the bar's content
  /// has not changed, so the observer below has nothing to say and the spring
  /// would never speak up on its own.
  createEffect(() => {
    if (props.active() && height.value > 0) void setPanelHeight(height.value);
  });

  onMount(() => {
    // The target is read from the laid-out element rather than computed,
    // because the reply's height is whatever the text wrapped to. A
    // ResizeObserver rather than a measurement after every state change: the
    // bar grows for a reply, for a progress bar and for a window that got
    // narrower, and only one of those three is something this component knows
    // it did.
    const observer = new ResizeObserver(() => {
      const target = barEl.offsetHeight;
      if (target <= 0 || Math.abs(target - height.value) < 0.5) return;
      // Nothing to spring from on the very first layout: the window is already
      // near its starting size, and a bounce before the bar is even on screen
      // reads as a glitch rather than as weight.
      if (height.value === 0) height.jump(target);
      else height.animateTo(target);
    });
    observer.observe(barEl);
    onCleanup(() => {
      observer.disconnect();
      height.stop();
    });
  });

  // -- Backend ----------------------------------------------------------------

  onMount(() => {
    const connected = backend.connect(onEvent);
    onCleanup(() => void connected.then((unlisten) => unlisten()));
    inputEl.focus();
  });

  function setStatus(text: string, role: Role): void {
    setStatusText(text);
    setStatusRole(role);
  }

  function onEvent(event: AetherEvent): void {
    switch (event.event) {
      case "busy":
        setBusy(event.value === true);
        if (event.value === true) setTaskFailed(false);
        break;

      case "listening":
        // Go's AwaitUtterance is one blocking unary call with nothing emitted
        // mid-flight, so this actually spans "waiting for the hotkey" AND
        // "actively recording" as a single state — see
        // `backend/voice/manager.go`'s runAwaitLoop. It is not a precise
        // "recording now" signal; that needs AwaitUtterance turned into a
        // streaming RPC, which is a separate, larger change.
        setListening(event.value === true);
        break;

      case "progress":
        setProgress(typeof event.value === "number" ? event.value : null);
        break;

      case "status_update":
        setStatus(event.text ?? "", null);
        break;

      case "response":
        setStatus(event.text ?? "", null);
        backend.playAudio(event);
        break;

      case "hide_window":
        // Automation hides the bar so it stays out of its own screenshots.
        wasHidden = true;
        hide();
        break;

      case "confirm_request":
        onConfirmRequest(event.text ?? "");
        break;

      case "finished":
        onFinished();
        break;

      case "error":
        onError(event.text ?? "");
        break;

      case "ready":
        if (event.models_ready !== true) {
          setStatus(
            "No local model reachable — check that `ollama serve` is running " +
              "and that `ollama list` shows the models in .env, tag included. " +
              "Automation that needs no model still works.",
            "ink_dim",
          );
        }
        break;
    }
  }

  /// Hand the field back to the user to approve an outgoing action.
  function onConfirmRequest(summary: string): void {
    setAwaitingConfirm(true);
    inputEl.value = "";
    setPlaceholder("↵ confirm · esc cancel");
    setStatus(summary, "ink");

    // A confirmation raised mid-automation arrives with the bar hidden, so the
    // prompt would never appear and the worker would block on an answer the
    // user could not give.
    wasHidden = false;
    show();
    inputEl.focus();
  }

  function onFinished(): void {
    if (wasHidden) {
      wasHidden = false;
      show();
    }
    setBusy(false);
    setAwaitingConfirm(false);
    setProgress(null);
    setPlaceholder(DEFAULT_PLACEHOLDER);
    inputEl.value = "";
    inputEl.focus();
  }

  function onError(message: string): void {
    if (wasHidden) {
      wasHidden = false;
      show();
    }
    setTaskFailed(true);
    setBusy(false);
    setAwaitingConfirm(false);
    setProgress(null);
    setPlaceholder(DEFAULT_PLACEHOLDER);
    setStatus(`⚠  ${message}`, "error");
  }

  // -- Input ------------------------------------------------------------------

  function onSubmit(): void {
    // While a confirmation is pending the field is a yes/no prompt, not a task
    // box — Enter answers the question rather than starting a task.
    if (awaitingConfirm()) {
      resolveConfirmation(inputEl.value.trim());
      return;
    }
    if (busy()) {
      setStatus("Still finishing the last task — one moment.", "ink_dim");
      return;
    }
    const task = inputEl.value.trim();
    if (!task) return;

    setTaskFailed(false);
    setProgress(null);
    inputEl.value = "";
    backend.submit(task);
  }

  function resolveConfirmation(answer: string): void {
    const approved = AFFIRMATIVE.has(answer.toLowerCase());
    setAwaitingConfirm(false);
    inputEl.value = "";
    setPlaceholder(DEFAULT_PLACEHOLDER);
    if (approved) {
      // Neutral wording: this handshake also gates shell commands, and
      // "Sending …" under a confirmed `rm` is actively misleading.
      setStatus("Working …", null);
      setBusy(true);
      setTaskFailed(false);
    }
    backend.confirm(approved);
  }

  /// Retire the previous answer once the user starts a new question.
  function onInput(): void {
    // A pending confirmation must keep showing what is about to be sent;
    // clearing it as the user types "yes" would hide the very thing they are
    // agreeing to.
    if (awaitingConfirm()) return;
    if (statusText() && inputEl.value && !busy()) setStatus("", null);
  }

  /// First press cancels a running task; a second one closes Aether.
  function onEscape(): void {
    // Declining a confirmation is a normal outcome, not a cancellation — the
    // worker still needs to report back and tidy up.
    if (awaitingConfirm()) {
      resolveConfirmation("no");
      return;
    }
    if (busy()) {
      backend.cancel();
      setBusy(false);
      setTaskFailed(true); // keeps the bead from flicking back to idle
      setStatus("Cancelled.", "ink_dim");
      return;
    }
    quit();
  }

  function onKeyDown(e: KeyboardEvent): void {
    if (e.key === "Escape") {
      e.preventDefault();
      onEscape();
    } else if (e.key === "Enter") {
      e.preventDefault();
      onSubmit();
    }
  }

  onMount(() => {
    // On the window rather than the input: a confirmation prompt can arrive
    // while focus is elsewhere, and Escape has to still cancel.
    window.addEventListener("keydown", onKeyDown);
    onCleanup(() => window.removeEventListener("keydown", onKeyDown));
  });

  /// Seed the field with the opening words of a task and hand it to the user.
  ///
  /// The caret is parked at the end so the next keystroke continues the
  /// sentence rather than overwriting it.
  createEffect(() => {
    const { text, seq } = props.prefill();
    if (seq === 0) return;
    inputEl.value = text;
    inputEl.setSelectionRange(text.length, text.length);
    setTaskFailed(false);
    inputEl.focus();
  });

  /// Toggle the engine's background push-to-talk loop. Purely an on/off switch
  /// — it never itself submits a task; that still only happens through the text
  /// field, or through the engine's own `submit` once the hotkey fires.
  function toggleVoice(): void {
    const next = !voiceEnabled();
    setVoiceEnabled(next);
    if (next) backend.enableVoice();
    else backend.disableVoice();
  }

  /// The bead's colour is derived rather than assigned, so a failure's red is
  /// not quietly repainted as the idle pearl by an unrelated update.
  const orbColour = () => {
    if (taskFailed()) return "var(--error)";
    if (busy() || awaitingConfirm()) return "var(--accent)";
    return "var(--orb-idle)";
  };

  return (
    <div class="bar" ref={barEl}>
      <div class="prompt-row">
        <div
          class="orb"
          classList={{ pulsing: busy() }}
          style={{ "--orb": orbColour() }}
        />
        <input
          ref={inputEl}
          type="text"
          autocomplete="off"
          autocapitalize="off"
          autocorrect="off"
          spellcheck={false}
          placeholder={placeholder()}
          // Read-only rather than disabled: a disabled field hands focus back
          // to the document, and the field is where the confirmation prompt is
          // answered. Refuses the keystrokes without ever letting go of focus.
          readOnly={!inputEnabled()}
          onInput={onInput}
        />
        <span class="hint">↵&nbsp;&nbsp;run&nbsp;&nbsp;&nbsp;&nbsp;&nbsp;esc&nbsp;&nbsp;close</span>
        <button
          type="button"
          class="icon-button"
          // `listening` (recording-or-waiting for the hotkey) gets its own
          // colour — the highlight pink — distinct from `busy`'s accent violet
          // on the orb, so a user holding the hotkey mid-sentence does not read
          // the bar as "processing a task" when it is not.
          classList={{ on: voiceEnabled() && !listening(), listening: listening() }}
          title={voiceEnabled() ? "Voice on — click to disable" : "Voice off — click to enable"}
          aria-label={voiceEnabled() ? "Disable voice" : "Enable voice"}
          aria-pressed={voiceEnabled()}
          onClick={toggleVoice}
        >
          <Icon name={voiceEnabled() ? "micOn" : "micOff"} size={15} />
        </button>
        <Show when={props.onOpenApp}>
          <button
            type="button"
            class="icon-button"
            // Disabled mid-task: leaving the bar would hide the only place the
            // task reports progress, and a pending confirmation would be left
            // unanswerable with the worker blocked on it.
            disabled={!inputEnabled() || awaitingConfirm()}
            title="Show what Aether can do"
            aria-label="Show what Aether can do"
            onClick={() => props.onOpenApp?.()}
          >
            <Icon name="grid" size={15} />
          </button>
        </Show>
      </div>

      <Show when={statusText()}>
        <div class="reply" classList={{ [statusRole() ?? "ink_dim"]: true }}>
          <For each={renderReply(statusText())}>
            {(segment) =>
              segment.emphasis === "bold" ? (
                <b>{segment.text}</b>
              ) : segment.emphasis === "italic" ? (
                <i>{segment.text}</i>
              ) : (
                segment.text
              )
            }
          </For>
        </div>
      </Show>

      <Show when={progress() !== null}>
        <div
          class="progress"
          role="progressbar"
          aria-valuenow={progress() ?? 0}
          aria-valuemin={0}
          aria-valuemax={100}
        >
          <div style={{ width: `${progress() ?? 0}%` }} />
        </div>
      </Show>
    </div>
  );
}
