/// The reply renderer is the only parser in the frontend, so it is the only
/// thing here worth a test: everything else is painting, which a test cannot
/// judge better than an eye can.
///
/// What matters is that leaked markdown is *set* rather than shown literally,
/// and that nothing in a model reply can be read as anything but text.
library;

import 'package:flutter/material.dart';
import 'package:flutter_test/flutter_test.dart';

import 'package:aether_ui/reply.dart';

/// The visible text of a span tree, with no styling.
String flatten(TextSpan span) {
  final StringBuffer buffer = StringBuffer();
  span.visitChildren((InlineSpan s) {
    if (s is TextSpan && s.text != null) buffer.write(s.text);
    return true;
  });
  return buffer.toString();
}

/// Every span carrying a non-default weight or slant, paired with its text.
List<(String, TextStyle)> emphasised(TextSpan span) {
  final List<(String, TextStyle)> out = <(String, TextStyle)>[];
  span.visitChildren((InlineSpan s) {
    if (s is TextSpan && s.text != null && s.style != null) {
      final TextStyle style = s.style!;
      if (style.fontWeight != null || style.fontStyle == FontStyle.italic) {
        out.add((s.text!, style));
      }
    }
    return true;
  });
  return out;
}

void main() {
  const TextStyle base = TextStyle(fontSize: 13.5);

  test('plain prose survives untouched', () {
    final TextSpan span = renderReply('The trash is empty.', base);
    expect(flatten(span), 'The trash is empty.');
    expect(emphasised(span), isEmpty);
  });

  test('bold markers are set, not shown', () {
    final TextSpan span = renderReply('I emptied the **trash** for you.', base);
    expect(flatten(span), 'I emptied the trash for you.');
    expect(emphasised(span).single.$1, 'trash');
    expect(emphasised(span).single.$2.fontWeight, FontWeight.w600);
  });

  test('italic and code both slant, and lose their markers', () {
    expect(flatten(renderReply('a *word* here', base)), 'a word here');
    expect(flatten(renderReply('run `ls -la` first', base)), 'run ls -la first');
    expect(
      emphasised(renderReply('run `ls -la` first', base)).single.$2.fontStyle,
      FontStyle.italic,
    );
  });

  test('a double marker is never read as two single ones', () {
    // `**x**` must come out bold, not as an italic `*x*` wrapped in stray
    // asterisks — which is what a naive single-star rule does to it.
    final TextSpan span = renderReply('**x**', base);
    expect(flatten(span), 'x');
    expect(emphasised(span).single.$2.fontWeight, FontWeight.w600);
  });

  test('bullets become real marks and headings become bold', () {
    expect(
      flatten(renderReply('- one\n- two', base)),
      '\u2022\u2002one\n\u2022\u2002two',
    );
    final TextSpan heading = renderReply('## Done', base);
    expect(flatten(heading), 'Done');
    expect(emphasised(heading).single.$2.fontWeight, FontWeight.w600);
  });

  test('a link keeps both its label and its address', () {
    // The URL is more use on screen than a link nobody can click out of a
    // floating panel, so both are kept.
    expect(
      flatten(renderReply('see [the docs](https://example.com)', base)),
      'see the docs (https://example.com)',
    );
  });

  test('padding between paragraphs is collapsed to one blank line', () {
    expect(flatten(renderReply('a\n\n\n\n\nb', base)), 'a\n\nb');
  });

  test('markup in a model reply stays text', () {
    // Spans carry no markup, so there is nothing to inject — but the reply is
    // untrusted input and this is the assertion that says so out loud.
    const String hostile = '<script>alert(1)</script>';
    expect(flatten(renderReply(hostile, base)), hostile);
  });
}
