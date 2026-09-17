/// Typesetting for the model's replies.
///
/// It exists because every conversational prompt ends with "no markdown", and
/// the models mostly comply — but "mostly" is the problem. One turn in ten
/// comes back with a `**bold**` phrase or a `- ` list, and against a plain text
/// node those render as literal asterisks and hyphens sitting in the middle of
/// an otherwise clean sentence.
///
/// Rendering the markup beats deleting it: the model reached for emphasis for a
/// reason, and a real bold word reads better than a stripped one.
///
/// A reply is untrusted input — it is whatever a model decided to say, and a
/// model can be talked into saying anything. This returns *segments of text*,
/// never markup, so `<script>alert(1)</script>` in a reply is a sentence about
/// a script tag and there is nothing here to escape or to inject into.

export type Emphasis = "bold" | "italic" | null;

export interface Segment {
  text: string;
  emphasis: Emphasis;
}

/// `- item` / `* item` / `+ item` at the head of a line. Anchored to the line
/// start so it cannot collide with the emphasis rules, which is why bullets are
/// converted first.
const BULLET = /^[ \t]*[-*+][ \t]+/gm;

/// `## Heading` — the hashes go, the line stays and is set in bold.
const HEADING = /^[ \t]*#{1,6}[ \t]+(.+)$/gm;

/// `[label](https://…)` — the bare URL is more use on screen than a link the
/// user cannot click out of a floating panel, so both are kept.
const LINK = /\[([^\]\n]+)\]\((https?:\/\/[^\s)]+)\)/g;

/// Three or more newlines. Models pad between paragraphs; the line height
/// already provides the breathing room, so anything past one blank line is just
/// empty panel.
const EXTRA_BLANKS = /\n{3,}/g;

/// A bullet and an en space. A plain space sets the text too tight against the
/// dot at this size. Written as escapes because the two spaces are
/// indistinguishable in source and the difference is visible on screen.
const BULLET_MARK = "• ";

/// Emphasis, longest marker first so `**` is never read as two `*`.
///
/// The word boundaries are written as a consumed leading character — group 1
/// and group 4, re-emitted as plain text — rather than as `(?<!\w)`. Lookbehind
/// is a recent arrival in JavaScriptCore, and the oldest WKWebView Tauri
/// supports on macOS predates it; a regex that throws at parse time would take
/// the whole reply block down rather than degrade.
///
/// Groups: 1 the character before a bold run, 2 its marker, 3 its text;
/// 4/5/6 the same for italic; 7 the contents of a code span.
const INLINE =
  /(^|[^\w])(\*\*|__)(\S(?:[\s\S]*?\S)?)\2(?!\w)|(^|[^\w])([*_])([^*_\s](?:[^*_]*[^*_\s])?)\5(?!\w)|`([^`\n]+)`/g;

/// Turn a model reply into segments, setting any markdown it leaked.
export function renderReply(text: string): Segment[] {
  let body = text.trim().replace(EXTRA_BLANKS, "\n\n");
  body = body.replace(HEADING, (_m, line: string) => `**${line}**`);
  body = body.replace(BULLET, BULLET_MARK);
  body = body.replace(LINK, (_m, label: string, url: string) => `${label} (${url})`);

  const segments: Segment[] = [];
  const push = (chunk: string, emphasis: Emphasis) => {
    if (chunk) segments.push({ text: chunk, emphasis });
  };

  let cursor = 0;
  INLINE.lastIndex = 0;
  for (let m = INLINE.exec(body); m !== null; m = INLINE.exec(body)) {
    push(body.slice(cursor, m.index), null);
    // The boundary character is part of the match but is not part of the
    // emphasis; it goes back as plain text.
    push(m[1] ?? m[4] ?? "", null);
    if (m[3] !== undefined) push(m[3], "bold");
    else if (m[6] !== undefined) push(m[6], "italic");
    // The Qt build this descends from set code in italics rather than a mono
    // face, because a second family in a one-line reply reads as a mistake.
    else if (m[7] !== undefined) push(m[7], "italic");
    cursor = m.index + m[0].length;
  }
  push(body.slice(cursor), null);

  return segments;
}
