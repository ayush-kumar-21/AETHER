/// App mode: everything Aether can do, laid out as cards.
///
/// Browse-only by design. A card does not run anything — it hands the opening
/// words of a task to the command bar and gets out of the way, so there is
/// exactly one place a task can be submitted from and one state machine
/// tracking it.
///
/// The panel chrome around this — the header, the tabs, the close button —
/// belongs to `AppPanel`, which this shares with the devices view.

import { For } from "solid-js";
import type { JSX } from "solid-js";

import { skills, type Skill } from "../skills";
import { Icon } from "./Icon";

export function SkillsGrid(props: { onPick: (skill: Skill) => void }): JSX.Element {
  return (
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
  );
}
