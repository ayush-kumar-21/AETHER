/// Regression tests for the command bar's four confirmed defects.
///
/// Everything else in the frontend is painting, which a test cannot judge
/// better than an eye can — but these four were all invisible in the source and
/// all broke the bar for the user, so each one gets the smallest test that
/// fails if it comes back:
///
/// * the input never received focus at launch, so the bar could not be typed
///   into at all;
/// * Escape could not cancel a running task, because disabling the field threw
///   focus out of the subtree the shortcut was registered in;
/// * a reply taller than the current window could never grow the window enough
///   to show itself;
/// * a progress bar appeared without the window being told it had.
library;

import 'dart:async';

import 'package:flutter/material.dart';
import 'package:flutter/services.dart';
import 'package:flutter_test/flutter_test.dart';

import 'package:aether_ui/backend.dart';
import 'package:aether_ui/command_bar.dart';

/// An [AetherBackend] that posts events on demand and starts no child process.
class FakeBackend extends AetherBackend {
  final StreamController<AetherEvent> _controller =
      StreamController<AetherEvent>.broadcast();
  bool cancelled = false;
  final List<String> submitted = <String>[];

  @override
  Stream<AetherEvent> get events => _controller.stream;

  @override
  Future<void> start() async {}

  @override
  void submit(String task) => submitted.add(task);

  @override
  void confirm(bool approved) {}

  @override
  void cancel() => cancelled = true;

  @override
  Future<void> dispose() async {
    if (!_controller.isClosed) await _controller.close();
  }

  void emit(Map<String, dynamic> event) => _controller.add(event);
}

/// Stand in for `MainFlutterWindow.swift`, which is not there under `flutter
/// test`. Every reported height lands in [heights] when one is passed.
///
/// Shared with `app_shell_test.dart`: the shell drives the same channel, and a
/// second copy of this would be a second thing to keep in step with Swift.
void mockWindowChannel({
  List<double>? heights,
  List<double>? morphs,
  bool install = true,
}) {
  TestDefaultBinaryMessengerBinding.instance.defaultBinaryMessenger
      .setMockMethodCallHandler(const MethodChannel('aether/window'),
          install
              ? (MethodCall call) async {
                  switch (call.method) {
                    case 'isDarkAppearance':
                      return true;
                    case 'setPanelHeight':
                      heights?.add((call.arguments
                          as Map<Object?, Object?>)['height']! as double);
                    case 'setMorph':
                      morphs?.add(
                          (call.arguments as Map<Object?, Object?>)['t']! as double);
                  }
                  return null;
                }
              : null);
}

void main() {
  late FakeBackend backend;
  late List<double> heights;

  setUp(() {
    backend = FakeBackend();
    heights = <double>[];
    mockWindowChannel(heights: heights);
  });

  tearDown(() async {
    mockWindowChannel(install: false);
    await backend.dispose();
  });

  /// Pump the bar in a window of [height] logical pixels.
  Future<void> pumpBar(WidgetTester tester, {double height = 168}) async {
    tester.view.physicalSize = Size(720 * 3, height * 3);
    tester.view.devicePixelRatio = 3.0;
    addTearDown(tester.view.reset);

    await tester.pumpWidget(MaterialApp(
      debugShowCheckedModeBanner: false,
      theme: ThemeData(brightness: Brightness.dark, useMaterial3: true),
      home: Scaffold(
        backgroundColor: Colors.transparent,
        body: CommandBar(backend: backend),
      ),
    ));
    await tester.pump();
    await tester.pump(const Duration(milliseconds: 32));
  }

  /// Run the height spring for a few frames.
  ///
  /// A reported height costs three: the backend event is delivered on a
  /// microtask, `_reportHeight` runs post-frame and only starts the spring, and
  /// the first tick lands the frame after that.
  Future<void> settleHeight(WidgetTester tester) async {
    for (int i = 0; i < 6; i++) {
      await tester.pump(const Duration(milliseconds: 16));
    }
  }

  testWidgets('the input holds focus as soon as the bar is up', (WidgetTester tester) async {
    await pumpBar(tester);

    final EditableTextState field = tester.state(find.byType(EditableText));
    expect(field.widget.focusNode.hasFocus, isTrue,
        reason: 'an ancestor Focus(autofocus:) steals the scope slot and the '
            'bar comes up unable to accept a keystroke');

    await tester.enterText(find.byType(TextField), 'open safari');
    await tester.pump();
    expect(find.text('open safari'), findsOneWidget);
  });

  testWidgets('Escape cancels while a task is running', (WidgetTester tester) async {
    await pumpBar(tester);

    backend.emit(<String, dynamic>{'event': 'busy', 'value': true});
    await tester.pump();
    await tester.pump(const Duration(milliseconds: 16));

    await tester.sendKeyEvent(LogicalKeyboardKey.escape);
    await tester.pump();

    expect(backend.cancelled, isTrue,
        reason: 'disabling the field drops focus out of the Shortcuts subtree, '
            'so the Escape binding never fires');
  });

  testWidgets('typing is refused while busy but the field keeps focus',
      (WidgetTester tester) async {
    await pumpBar(tester);
    backend.emit(<String, dynamic>{'event': 'busy', 'value': true});
    await tester.pump();
    await tester.pump(const Duration(milliseconds: 16));

    final EditableTextState field = tester.state(find.byType(EditableText));
    expect(field.widget.focusNode.hasFocus, isTrue);
    expect(field.widget.readOnly, isTrue);
  });

  testWidgets('a reply taller than the window still grows the window',
      (WidgetTester tester) async {
    // A window far too short for the reply about to arrive. The old `Align`
    // clamped the panel to it and reported the clamped height back, so the
    // window could never learn it had to grow.
    await pumpBar(tester, height: 150);
    heights.clear();

    backend.emit(<String, dynamic>{
      'event': 'response',
      'text': List<String>.filled(40, 'a reasonably long sentence of reply').join(' '),
    });
    await settleHeight(tester);

    expect(find.textContaining('reasonably'), findsOneWidget);
    expect(heights, isNotEmpty, reason: 'no height was reported at all');
    expect(heights.last, greaterThan(150),
        reason: 'the reported height is still clamped to the window it has to '
            'outgrow');
  });

  testWidgets('listening and busy are visually distinct, not conflated',
      (WidgetTester tester) async {
    // Regression: AwaitUtterance's blocking call emits nothing on the wire
    // while it is in flight, so the only signal Flutter ever gets for
    // "recording" is the dedicated `listening` event — reusing `busy` for it
    // produced no visible feedback at all while actually recording. This
    // guards against silently folding the two back into one flag/colour.
    await pumpBar(tester);

    Color? micColor() => tester
        .widget<IconButton>(find.ancestor(
          of: find.byIcon(Icons.mic_off_rounded).evaluate().isNotEmpty
              ? find.byIcon(Icons.mic_off_rounded)
              : find.byIcon(Icons.mic_rounded),
          matching: find.byType(IconButton),
        ))
        .color;

    final Color idle = micColor()!;

    backend.emit(<String, dynamic>{'event': 'listening', 'value': true});
    await tester.pump();
    final Color listening = micColor()!;
    expect(listening, isNot(equals(idle)),
        reason: 'listening=true must change the indicator from its idle state');

    backend.emit(<String, dynamic>{'event': 'listening', 'value': false});
    backend.emit(<String, dynamic>{'event': 'busy', 'value': true});
    await tester.pump();
    final Color busy = micColor()!;
    expect(busy, isNot(equals(listening)),
        reason: 'busy (processing a task) must not look identical to '
            'listening (recording an utterance) — that is the bug this '
            'indicator exists to fix');
  });

  testWidgets('a progress bar tells the window it appeared',
      (WidgetTester tester) async {
    await pumpBar(tester);
    await tester.pump(const Duration(milliseconds: 16));
    heights.clear();

    backend.emit(<String, dynamic>{'event': 'progress', 'value': 40});
    await settleHeight(tester);

    expect(find.byType(LinearProgressIndicator), findsOneWidget);
    expect(heights, isNotEmpty,
        reason: 'the bar added ~21pt of panel and the window was never told');
  });
}
