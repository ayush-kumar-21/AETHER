/// The handful of glyphs the UI needs, as stroked paths.
///
/// Inline rather than an icon package: nine icons is a hundred bytes of path
/// data against a dependency, a font file and a build step, and the two the bar
/// shows most — the microphone in each of its states — have to be legible at
/// 15px, which is a thing worth drawing rather than importing.

import type { JSX } from "solid-js";

export const glyphs = {
  message: [
    "M21 11.5a8.4 8.4 0 0 1-.9 3.8 8.5 8.5 0 0 1-7.6 4.7 8.4 8.4 0 0 1-3.8-.9L3 21l1.9-5.7a8.4 8.4 0 0 1-.9-3.8 8.5 8.5 0 0 1 4.7-7.6 8.4 8.4 0 0 1 3.8-.9h.5a8.5 8.5 0 0 1 8 8z",
  ],
  mail: ["M4 5h16a1 1 0 0 1 1 1v12a1 1 0 0 1-1 1H4a1 1 0 0 1-1-1V6a1 1 0 0 1 1-1z", "m3 7 9 6 9-6"],
  globe: [
    "M12 21a9 9 0 1 0 0-18 9 9 0 0 0 0 18z",
    "M3 12h18",
    "M12 3a14 14 0 0 1 0 18 14 14 0 0 1 0-18z",
  ],
  bolt: ["M13 2 4 14h7l-1 8 10-12h-7z"],
  sources: ["m9 11 3 3 9-9", "M21 13v6a2 2 0 0 1-2 2H5a2 2 0 0 1-2-2V5a2 2 0 0 1 2-2h11"],
  chat: ["M21 15a2 2 0 0 1-2 2H7l-4 4V5a2 2 0 0 1 2-2h14a2 2 0 0 1 2 2z"],
  grid: ["M3 3h7v7H3z", "M14 3h7v7h-7z", "M14 14h7v7h-7z", "M3 14h7v7H3z"],
  micOn: [
    "M12 2a3 3 0 0 0-3 3v7a3 3 0 0 0 6 0V5a3 3 0 0 0-3-3z",
    "M19 11v1a7 7 0 0 1-14 0v-1",
    "M12 19v3",
  ],
  micOff: [
    "M3 3l18 18",
    "M9 9v3a3 3 0 0 0 5.1 2.1M15 9.3V5a3 3 0 0 0-5.9-.7",
    "M19 11v1a7 7 0 0 1-10.9 5.8M5 11v1",
    "M12 19v3",
  ],
  collapse: ["M4 14h6v6", "M20 10h-6V4", "M14 10l6-6", "M4 20l6-6"],
} as const;

export type GlyphName = keyof typeof glyphs;

export function Icon(props: { name: GlyphName; size?: number }): JSX.Element {
  return (
    <svg
      width={props.size ?? 16}
      height={props.size ?? 16}
      viewBox="0 0 24 24"
      fill="none"
      stroke="currentColor"
      stroke-width="1.8"
      stroke-linecap="round"
      stroke-linejoin="round"
      aria-hidden="true"
    >
      {glyphs[props.name].map((d) => (
        <path d={d} />
      ))}
    </svg>
  );
}
