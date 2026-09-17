/// App mode: everything Aether can do, laid out as cards.
///
/// Browse-only by design. A card does not run anything — it hands the opening
/// words of a task to the command bar and gets out of the way, so there is
/// exactly one place a task can be submitted from and one state machine
/// tracking it.

import { For } from "solid-js";
import type { JSX } from "solid-js";

import { skills, type Skill } from "../skills";
import { Icon } from "./Icon";

export function SkillsGrid(props: {
  onPick: (skill: Skill) => void;
  onClose: () => void;
}): JSX.Element {
  return (
    <>
      <div class="skills-header">
        <div class="dot" />
        <span class="name">Aether</span>
        <span class="tagline">Pick a skill, or just start typing.</span>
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

      <div class="skills-grid">
        <For each={skills}>
          {(skill) => (
            <button type="button" class="card" onClick={() => props.onPick(skill)}>
              <span class="glyph">
                <Icon name={skill.icon} size={20} />
              </span>
              <span class="card-body">
                <span class="title">{skill.title}</span>
                <span class="description">{skill.description}</span>
                <span class="use">Use&nbsp;&nbsp;→</span>
              </span>
            </button>
          )}
        </For>
      </div>
    </>
  );
}
