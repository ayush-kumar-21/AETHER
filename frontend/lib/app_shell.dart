/// The two shapes Aether takes, and the switch between them.
///
/// * [AppMode.floating] — the command bar, summoned over whatever you were
///   doing. One task at a time.
/// * [AppMode.app] — the skills panel, a place you go to see what Aether can
///   do. Picking a card drops you back into the bar with the sentence started.
///
/// Both stay mounted. The backend is a child process and the command bar owns a
/// live subscription to it, so tearing the bar down on every mode switch would
/// mean restarting the engine to look at a list of cards.
library;

import 'dart:async';

import 'package:flutter/material.dart';
import 'package:flutter/physics.dart';

import 'backend.dart';
import 'command_bar.dart';
import 'skills.dart';
import 'skills_grid.dart';
import 'theme.dart';
import 'window.dart';

enum AppMode { floating, app }

/// The spring the window rides between the two shapes.
///
/// Underdamped, like the bar's own height spring — the overshoot is the point,
/// and a window that merely eases between two rectangles reads as a dialog
/// being swapped rather than one panel becoming another.
///
/// Softer than `_kHeightSpring` in `command_bar.dart` though, and deliberately:
/// that one moves a reply's worth of height, this one moves the window from
/// 720x168 to 956x716. The same damping ratio over four times the distance is
/// an overshoot of a hundred-odd pixels, which stops reading as weight and
/// starts reading as a glitch. A ratio near 0.7 — `damping / 2*sqrt(stiffness)`
/// — is one soft rebound of a few percent, which is what "calm" buys.
const SpringDescription _kMorphSpring =
    SpringDescription(mass: 1.0, stiffness: 200.0, damping: 20.0);

class AetherShell extends StatefulWidget {
  const AetherShell({super.key, this.backend});

  /// Injected by tests so no child process is spawned.
  final AetherBackend? backend;

  @override
  State<AetherShell> createState() => _AetherShellState();
}

class _AetherShellState extends State<AetherShell>
    with SingleTickerProviderStateMixin {
  final GlobalKey<CommandBarState> _bar = GlobalKey<CommandBarState>();

  /// Where the window is between the two shapes: 0 the command bar, 1 the
  /// skills panel.
  ///
  /// Unbounded, for the same reason the bar's height spring is: a plain
  /// controller clamps to its bounds, and clamping away the overshoot leaves a
  /// spring behaving like an ease-out. Native reads values past 1 as an
  /// instruction to extrapolate a little beyond the panel and come back, which
  /// is the whole of the bounce.
  late final AnimationController _morph;

  AppMode _mode = AppMode.floating;
  Scheme _scheme = onDark;

  /// True while the window is between shapes. The command bar must not report
  /// its height during that — see [CommandBar.active].
  bool get _morphing => _morph.isAnimating;

  @override
  void initState() {
    super.initState();
    _morph = AnimationController.unbounded(vsync: this)..addListener(_pushMorph);
    unawaited(_syncAppearance());
  }

  @override
  void dispose() {
    _morph.dispose();
    super.dispose();
  }

  /// The command bar owns the channel's method-call handler, so a theme change
  /// pushed from Swift reaches it and not this. Read the appearance once here
  /// instead — app mode is opened by hand, and the odds of the system flipping
  /// to dark mode in the seconds it is on screen do not justify a second
  /// listener fighting the bar's for the same handler slot.
  Future<void> _syncAppearance() async {
    final bool dark =
        await AetherWindow.channel.invokeMethod<bool>('isDarkAppearance') ?? true;
    if (mounted) setState(() => _scheme = dark ? onDark : onLight);
  }

  /// Hand the spring's position to the native shell, which owns both rectangles
  /// and interpolates between them.
  ///
  /// The two frames are computed there rather than here because only the native
  /// side knows the screen's work area — and because the anchoring differs
  /// between the shapes (the bar hangs from a fixed fraction down the screen,
  /// the panel is centred), which is not something a single width and height
  /// could express.
  void _pushMorph() {
    AetherWindow.instance.resize('setMorph', <String, dynamic>{'t': _morph.value});
  }

  void _setMode(AppMode mode) {
    if (mode == _mode) return;
    setState(() => _mode = mode);
    // The window level changes with the shape and should change at once: the
    // panel dropping below other windows is not something to animate.
    unawaited(AetherWindow.channel.invokeMethod<void>(
      'setMode',
      <String, dynamic>{'mode': mode.name},
    ));

    final double target = mode == AppMode.app ? 1.0 : 0.0;
    // Started from wherever the spring currently *is*, carrying its velocity,
    // so a mode flipped mid-flight turns around from where it got to instead of
    // snapping back to an end it had already left.
    _morph
        .animateWith(SpringSimulation(
          _kMorphSpring,
          _morph.value,
          target,
          _morph.velocity,
        ))
        .whenCompleteOrCancel(() => _onMorphSettled(target));
  }

  void _onMorphSettled(double target) {
    // Cancelled rather than finished means another switch took over mid-flight
    // and owns the window now.
    if (!mounted || _morphing) return;
    // The simulation stops *near* its endpoint, not on it. Pinning it means the
    // "is the grid still needed" test below is an exact comparison rather than
    // one guarding an epsilon.
    _morph.value = target;
    setState(() {});
    // The window is whatever size the morph left it and the bar's height spring
    // has nothing to push against, so it has to be asked to measure again —
    // after the morph rather than at the start of it, or the two of them drive
    // the window at once and fight over its height.
    if (_mode == AppMode.floating) _bar.currentState?.resumeSizing();
  }

  void _pick(Skill skill) {
    _setMode(AppMode.floating);
    _bar.currentState?.applyPrefill(skill.prefill);
  }

  @override
  Widget build(BuildContext context) {
    return AnimatedBuilder(
      animation: _morph,
      builder: (BuildContext context, _) {
        // Clamped for painting only. The window itself gets the raw value and
        // is welcome to overshoot; an opacity of 1.04 is not a thing.
        final double t = _morph.value.clamp(0.0, 1.0);

        // The grid is built only while it has something to show. Keeping it out
        // of the tree at rest is what lets the bar be the only thing found in
        // floating mode, and it is mounted the instant the mode flips rather
        // than when the spring first moves, so the switch is never a frame of
        // nothing.
        final bool gridPresent = _mode == AppMode.app || _morph.value > 0;

        // The bar stays mounted always — it owns the backend subscription, and
        // tearing it down to look at a list of cards would restart the engine.
        // Offstage only once app mode has actually settled, because an offstage
        // subtree cannot hold focus and the bar is handed focus back the moment
        // a card is picked.
        final bool barOffstage = _mode == AppMode.app && !_morphing;

        // Which surface takes clicks follows the mode, not the animation. The
        // thing being travelled *to* is live from the moment the switch is
        // pressed — waiting for a spring to pass its halfway point before a
        // card can be clicked is a UI that feels broken for a quarter of a
        // second, and it is the sort of thing only a fast tester notices
        // before a user does.
        final bool goingToApp = _mode == AppMode.app;

        return Stack(
          fit: StackFit.expand,
          children: <Widget>[
            Offstage(
              offstage: barOffstage,
              child: IgnorePointer(
                ignoring: goingToApp,
                child: Opacity(
                  opacity: 1.0 - t,
                  child: CommandBar(
                    key: _bar,
                    backend: widget.backend,
                    active: _mode == AppMode.floating && !_morphing,
                    onOpenApp: () => _setMode(AppMode.app),
                  ),
                ),
              ),
            ),
            if (gridPresent)
              IgnorePointer(
                ignoring: !goingToApp,
                child: Opacity(
                  opacity: t,
                  child: SkillsGrid(
                    scheme: _scheme,
                    onPick: _pick,
                    onClose: () => _setMode(AppMode.floating),
                  ),
                ),
              ),
          ],
        );
      },
    );
  }
}
