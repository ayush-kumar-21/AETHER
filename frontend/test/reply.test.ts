/// The reply renderer is the only parser in the frontend, so it is the only
/// thing here worth a test: everything else is painting, which a test cannot
/// judge better than an eye can.
///
/// What matters is that leaked markdown is *set* rather than shown literally,
/// and that nothing in a model reply can be read as anything but text.

import { describe, expect, test } from "vitest";

import { renderReply, type Segment } from "../src/reply";

/// The visible text, with no styling.
const flatten = (segments: Segment[]) => segments.map((s) => s.text).join("");

/// Every segment carrying emphasis.
const emphasised = (segments: Segment[]) => segments.filter((s) => s.emphasis);

describe("renderReply", () => {
  test("plain prose survives untouched", () => {
    const out = renderReply("The trash is empty.");
    expect(flatten(out)).toBe("The trash is empty.");
    expect(emphasised(out)).toEqual([]);
  });

  test("bold markers are set, not shown", () => {
    const out = renderReply("I emptied the **trash** for you.");
    expect(flatten(out)).toBe("I emptied the trash for you.");
    expect(emphasised(out)).toEqual([{ text: "trash", emphasis: "bold" }]);
  });

  test("italic and code both slant, and lose their markers", () => {
    expect(flatten(renderReply("a *word* here"))).toBe("a word here");
    expect(flatten(renderReply("run `ls -la` first"))).toBe("run ls -la first");
    expect(emphasised(renderReply("run `ls -la` first"))).toEqual([
      { text: "ls -la", emphasis: "italic" },
    ]);
  });

  test("a double marker is never read as two single ones", () => {
    // `**x**` must come out bold, not as an italic `*x*` wrapped in stray
    // asterisks — which is what a naive single-star rule does to it.
    const out = renderReply("**x**");
    expect(flatten(out)).toBe("x");
    expect(emphasised(out)).toEqual([{ text: "x", emphasis: "bold" }]);
  });

  test("bullets become real marks and headings become bold", () => {
    expect(flatten(renderReply("- one\n- two"))).toBe(
      "• one\n• two",
    );
    const heading = renderReply("## Done");
    expect(flatten(heading)).toBe("Done");
    expect(emphasised(heading)).toEqual([{ text: "Done", emphasis: "bold" }]);
  });

  test("a link keeps both its label and its address", () => {
    // The URL is more use on screen than a link nobody can click out of a
    // floating panel, so both are kept.
    expect(flatten(renderReply("see [the docs](https://example.com)"))).toBe(
      "see the docs (https://example.com)",
    );
  });

  test("padding between paragraphs is collapsed to one blank line", () => {
    expect(flatten(renderReply("a\n\n\n\n\nb"))).toBe("a\n\nb");
  });

  test("markup in a model reply stays text", () => {
    // Segments carry no markup, so there is nothing to inject — but the reply
    // is untrusted input and this is the assertion that says so out loud.
    const hostile = "<script>alert(1)</script>";
    expect(flatten(renderReply(hostile))).toBe(hostile);
    expect(emphasised(renderReply(hostile))).toEqual([]);
  });

  test("two emphasised runs in one sentence both survive", () => {
    // The boundary character before an emphasis is consumed by the match and
    // put back as plain text; this is the case where getting that wrong eats
    // the space between the two runs.
    const out = renderReply("**one** and *two*");
    expect(flatten(out)).toBe("one and two");
    expect(emphasised(out)).toEqual([
      { text: "one", emphasis: "bold" },
      { text: "two", emphasis: "italic" },
    ]);
  });
});
