/// The two shapes Aether takes, and the switch between them.
///
/// * **floating** — the command bar, summoned over whatever you were doing.
///   One task at a time.
/// * **app** — the skills panel, a place you go to see what Aether can do.
///   Picking a card drops you back into the bar with the sentence started.
///
/// Both stay mounted. The engine is a child process and the command bar owns
/// the live subscription to it, so tearing the bar down on every mode switch
/// would mean restarting the engine to look at a list of cards.

import { Show, createSignal, onMount } from "solid-js";
import type { JSX } from "solid-js";

import { CommandBar } from "./components/CommandBar";
import { SkillsGrid } from "./components/SkillsGrid";
import type { Skill } from "./skills";
import {
  MORPH_SPRING,
  Spring,
  joinAllSpaces,
  setMode,
  setMorph,
  watchTheme,
  type Mode,
} from "./window";

export function App(): JSX.Element {
  const [mode, setModeSignal] = createSignal<Mode>("floating");
  /// Where the window is between the two shapes: 0 the command bar, 1 the
  /// skills panel. Kept separately from the spring's own value because the
  /// spring is not reactive and this is what the cross-fade reads.
  const [t, setT] = createSignal(0);
  /// True while the window is between shapes. The command bar must not report
  /// its height during that — see `CommandBarProps.active`.
  const [morphing, setMorphing] = createSignal(false);
  const [prefill, setPrefill] = createSignal({ text: "", seq: 0 });

  const morph = new Spring(
    MORPH_SPRING,
    0,
    (value) => {
      setT(value);
      void setMorph(value);
    },
    () => setMorphing(false),
  );

  onMount(() => {
    joinAllSpaces();
    void watchTheme((dark) => {
      document.documentElement.dataset["theme"] = dark ? "dark" : "light";
    });
  });

  function switchTo(next: Mode): void {
    if (next === mode()) return;
    setModeSignal(next);
    setMorphing(true);
    // The window level changes with the shape and should change at once: the
    // panel dropping below other windows is not something to animate.
    setMode(next);
    // Started from wherever the spring currently *is*, carrying its velocity,
    // so a mode flipped mid-flight turns around from where it got to instead of
    // snapping back to an end it had already left.
    morph.animateTo(next === "app" ? 1 : 0);
  }

  function pick(skill: Skill): void {
    switchTo("floating");
    setPrefill((previous) => ({ text: skill.prefill, seq: previous.seq + 1 }));
  }

  // Clamped for painting only. The window itself gets the raw value and is
  // welcome to overshoot; an opacity of 1.04 is not a thing.
  const paint = () => Math.min(Math.max(t(), 0), 1);

  // The grid is built only while it has something to show, and is mounted the
  // instant the mode flips rather than when the spring first moves, so the
  // switch is never a frame of nothing.
  const gridPresent = () => mode() === "app" || t() > 0;

  // The bar stays mounted always — it owns the engine subscription, and tearing
  // it down to look at a list of cards would restart the engine. Hidden only
  // once app mode has actually settled, because a `display: none` subtree
  // cannot hold focus and the bar is handed focus back the moment a card is
  // picked.
  const barHidden = () => mode() === "app" && !morphing();

  // Which surface takes clicks follows the mode, not the animation. The thing
  // being travelled *to* is live from the moment the switch is pressed —
  // waiting for a spring to pass its halfway point before a card can be clicked
  // is a UI that feels broken for a quarter of a second.
  const goingToApp = () => mode() === "app";

  return (
    <div class="shadow-box">
      <div class="panel">
        <div
          class="layer"
          style={{
            display: barHidden() ? "none" : "flex",
            "flex-direction": "column",
            opacity: 1 - paint(),
            "pointer-events": goingToApp() ? "none" : "auto",
          }}
        >
          <CommandBar
            active={() => mode() === "floating" && !morphing()}
            onOpenApp={() => switchTo("app")}
            prefill={prefill}
          />
        </div>

        <Show when={gridPresent()}>
          <div
            class="layer"
            style={{
              display: "flex",
              "flex-direction": "column",
              opacity: paint(),
              "pointer-events": goingToApp() ? "auto" : "none",
            }}
          >
            <SkillsGrid onPick={pick} onClose={() => switchTo("floating")} />
          </div>
        </Show>
      </div>
    </div>
  );
}
