/// Typesetting for the model's replies.
///
/// A port of `render_reply` from `aether/ui/command_bar.py`, and it exists for
/// the same reason: every conversational prompt ends with "no markdown", and
/// the models mostly comply — but "mostly" is the problem. One turn in ten
/// comes back with a `**bold**` phrase or a `- ` list, and against a plain text
/// widget those render as literal asterisks and hyphens sitting in the middle
/// of an otherwise clean sentence.
///
/// Rendering the markup beats deleting it: the model reached for emphasis for a
/// reason, and a real bold word reads better than a stripped one.
///
/// The Qt build emitted rich text, so it had to `html.escape` first — an
/// unescaped `<script>` in a model reply was markup the label would honour.
/// Spans carry no markup, so there is nothing here to escape and nothing to
/// inject: the text is only ever data.
library;

import 'package:flutter/material.dart';

/// `- item` / `* item` / `+ item` at the head of a line. Anchored to the line
/// start so it cannot collide with the emphasis rules, which is why bullets are
/// converted first.
final RegExp _bullet = RegExp(r'^[ \t]*[-*+][ \t]+', multiLine: true);

/// `## Heading` — the hashes go, the line stays and is set in bold.
final RegExp _heading = RegExp(r'^[ \t]*#{1,6}[ \t]+(.+)$', multiLine: true);

/// `[label](https://…)` — the bare URL is more use on screen than a link the
/// user cannot click out of a floating panel, so both are kept.
final RegExp _link = RegExp(r'\[([^\]\n]+)\]\((https?://[^\s)]+)\)');

/// Three or more newlines. Models pad between paragraphs; the line height
/// already provides the breathing room, so anything past one blank line is just
/// empty panel.
final RegExp _extraBlanks = RegExp(r'\n{3,}');

/// A bullet and an en space. A plain space sets the text too tight against the
/// dot at this size. Written as escapes because the two spaces are
/// indistinguishable in source and the difference is visible on screen.
const String _bulletMark = '• ';

/// Emphasis, longest marker first so `**` is never read as two `*`.
final RegExp _inline = RegExp(
  r'(?<!\w)(\*\*|__)(?=\S)(.+?)(?<=\S)\1(?!\w)' // bold
  r'|(?<!\w)([*_])(?=\S)([^*_]+?)(?<=\S)\3(?!\w)' // italic
  r'|`([^`\n]+)`', // code
  dotAll: true,
);

/// Turn a model reply into spans, setting any markdown it leaked.
TextSpan renderReply(String text, TextStyle base) {
  String body = text.trim().replaceAll(_extraBlanks, '\n\n');
  body = body.replaceAllMapped(_heading, (Match m) => '**${m[1]}**');
  body = body.replaceAll(_bullet, _bulletMark);
  body = body.replaceAllMapped(_link, (Match m) => '${m[1]} (${m[2]})');

  final List<TextSpan> spans = <TextSpan>[];
  int cursor = 0;

  for (final Match m in _inline.allMatches(body)) {
    if (m.start > cursor) {
      spans.add(TextSpan(text: body.substring(cursor, m.start)));
    }
    if (m[2] != null) {
      spans.add(TextSpan(
        text: m[2],
        style: const TextStyle(fontWeight: FontWeight.w600),
      ));
    } else if (m[4] != null) {
      spans.add(TextSpan(
        text: m[4],
        style: const TextStyle(fontStyle: FontStyle.italic),
      ));
    } else if (m[5] != null) {
      // The Qt build set code in italics rather than a mono face, because a
      // second family in a one-line reply reads as a mistake. Kept.
      spans.add(TextSpan(
        text: m[5],
        style: const TextStyle(fontStyle: FontStyle.italic),
      ));
    }
    cursor = m.end;
  }
  if (cursor < body.length) {
    spans.add(TextSpan(text: body.substring(cursor)));
  }

  return TextSpan(style: base, children: spans);
}
