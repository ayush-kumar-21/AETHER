/// App mode: the place you go, as opposed to the bar you summon.
///
/// Two views behind one header — what Aether can do, and which devices may ask
/// it. They share the panel rather than getting a third window shape, because
/// the morph between the bar and this panel is already the most delicate
/// animation in the app and a second one would earn nothing.

import { Show, createSignal } from "solid-js";
import type { JSX } from "solid-js";

import type { Skill } from "../skills";
import { Icon } from "./Icon";
import { RemotePanel } from "./RemotePanel";
import { SkillsGrid } from "./SkillsGrid";

type View = "skills" | "remote";

export function AppPanel(props: {
  onPick: (skill: Skill) => void;
  onClose: () => void;
}): JSX.Element {
  const [view, setView] = createSignal<View>("skills");

  return (
    <>
      <div class="skills-header">
        <div class="dot" />
        <span class="name">Aether</span>
        <div class="tabs" role="tablist">
          <button
            type="button"
            role="tab"
            aria-selected={view() === "skills"}
            classList={{ on: view() === "skills" }}
            onClick={() => setView("skills")}
          >
            Skills
          </button>
          <button
            type="button"
            role="tab"
            aria-selected={view() === "remote"}
            classList={{ on: view() === "remote" }}
            onClick={() => setView("remote")}
          >
            Devices
          </button>
        </div>
        <span class="tagline">
          <Show when={view() === "skills"} fallback="Pair a phone to drive this machine.">
            Pick a skill, or just start typing.
          </Show>
        </span>
        <button
          type="button"
          class="icon-button"
          title="Back to the command bar"
          aria-label="Back to the command bar"
          onClick={props.onClose}
        >
          <Icon name="collapse" size={16} />
        </button>
      </div>

      <Show when={view() === "skills"} fallback={<RemotePanel />}>
        <SkillsGrid onPick={props.onPick} />
      </Show>
    </>
  );
}
