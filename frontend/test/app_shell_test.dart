/// The two behaviours the mode switch introduces.
///
/// Everything else about app mode is painting, which a test cannot judge better
/// than an eye can. These two are rules rather than looks:
///
/// * picking a card must hand its opening words to the bar and put the user
///   back in front of it — a card that switches modes but forgets the prefill
///   looks identical to one that works;
/// * the switch must be refused mid-task, because leaving the bar hides the
///   only place a running task reports progress.
library;

import 'package:flutter/material.dart';
import 'package:flutter_test/flutter_test.dart';

import 'package:aether_ui/app_shell.dart';
import 'package:aether_ui/skills.dart';
import 'package:aether_ui/skills_grid.dart';

import 'command_bar_test.dart' show FakeBackend, mockWindowChannel;

void main() {
  late FakeBackend backend;
  late List<double> morphs;

  setUp(() {
    backend = FakeBackend();
    morphs = <double>[];
    mockWindowChannel(morphs: morphs);
  });

  tearDown(() async {
    mockWindowChannel(install: false);
    await backend.dispose();
  });

  Future<void> pumpShell(WidgetTester tester) async {
    tester.view.physicalSize = const Size(880 * 3, 640 * 3);
    tester.view.devicePixelRatio = 3.0;
    addTearDown(tester.view.reset);

    await tester.pumpWidget(MaterialApp(
      debugShowCheckedModeBanner: false,
      theme: ThemeData(brightness: Brightness.dark, useMaterial3: true),
      home: Scaffold(
        backgroundColor: Colors.transparent,
        body: AetherShell(backend: backend),
      ),
    ));
    await tester.pump();
    await tester.pump(const Duration(milliseconds: 32));
  }

  /// Open app mode through the bar's own button, as a user would.
  Future<void> openAppMode(WidgetTester tester) async {
    await tester.tap(find.byIcon(Icons.grid_view_rounded));
    await tester.pump();
  }

  testWidgets('picking a skill prefills the bar and comes back to it',
      (WidgetTester tester) async {
    await pumpShell(tester);
    await openAppMode(tester);
    expect(find.byType(SkillsGrid), findsOneWidget);

    final Skill messaging =
        kSkills.firstWhere((Skill s) => s.prefill == 'text ');
    await tester.tap(find.text(messaging.title));
    // Twice: focus is requested post-frame, once the bar is back on stage.
    await tester.pump();
    await tester.pump();

    final EditableTextState field = tester.state(find.byType(EditableText));
    expect(field.widget.controller.text, messaging.prefill,
        reason: 'the card switched modes but dropped the sentence it started');
    expect(field.widget.focusNode.hasFocus, isTrue,
        reason: 'the user has to click the bar before they can finish typing');
  });

  testWidgets('the window is sprung between the two shapes, not snapped',
      (WidgetTester tester) async {
    await pumpShell(tester);
    morphs.clear();

    await openAppMode(tester);
    // Long enough for the spring to settle; it is about 400ms of travel.
    await tester.pumpAndSettle(const Duration(milliseconds: 16));

    expect(morphs.length, greaterThan(5),
        reason: 'the window jumped between shapes instead of travelling '
            'between them — a single value is a snap, not an animation');
    expect(morphs.first, lessThan(0.5),
        reason: 'the morph did not start from the command bar');
    expect(morphs.last, closeTo(1.0, 0.001),
        reason: 'the morph has to finish exactly on the panel, or the window '
            'is left a few pixels short of the shape it is meant to hold');
    expect(morphs.any((double t) => t > 1.0), isTrue,
        reason: 'nothing overshot, so the spring is damped into an ease-out — '
            'the overshoot is the bounce');
  });

  testWidgets('switching back mid-flight turns around from where it got to',
      (WidgetTester tester) async {
    await pumpShell(tester);
    await openAppMode(tester);
    await tester.pump(const Duration(milliseconds: 80));

    morphs.clear();
    await tester.tap(find.byIcon(Icons.close_fullscreen));
    await tester.pump();
    await tester.pump(const Duration(milliseconds: 16));

    expect(morphs.first, lessThan(1.0),
        reason: 'the reversal restarted from the panel rather than from where '
            'the window actually was, which is a visible jump');

    await tester.pumpAndSettle(const Duration(milliseconds: 16));
    expect(morphs.last, closeTo(0.0, 0.001),
        reason: 'the window did not come to rest on the command bar');
    expect(find.byType(SkillsGrid), findsNothing,
        reason: 'the panel stayed in the tree after the morph finished');
  });

  testWidgets('the skills panel cannot be opened mid-task',
      (WidgetTester tester) async {
    await pumpShell(tester);

    backend.emit(<String, dynamic>{'event': 'busy', 'value': true});
    await tester.pump();
    await tester.pump(const Duration(milliseconds: 16));

    await openAppMode(tester);
    expect(find.byType(SkillsGrid), findsNothing,
        reason: 'leaving the bar hides the only progress a running task reports');

    backend.emit(<String, dynamic>{'event': 'finished'});
    await tester.pump();
    await tester.pump(const Duration(milliseconds: 16));

    await openAppMode(tester);
    expect(find.byType(SkillsGrid), findsOneWidget,
        reason: 'the button never came back once the task ended');
  });
}
