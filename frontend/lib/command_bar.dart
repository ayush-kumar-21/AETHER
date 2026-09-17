/// The floating command bar.
///
/// A port of `CommandBar` from `aether/ui/command_bar.py`: the same layout
/// (orb · input · hint, then a ruled reply block, then a progress bar), the
/// same state machine, and the same rules about which of them wins.
///
/// The window's chrome — transparency, level, where it sits on screen — belongs
/// to `MainFlutterWindow.swift`. This widget owns what is drawn inside it and
/// tells Swift how tall to be.
library;

import 'dart:async';
import 'dart:math' as math;
import 'dart:ui' as ui;

import 'package:audioplayers/audioplayers.dart';
import 'package:flutter/material.dart';
import 'package:flutter/physics.dart';
import 'package:flutter/services.dart';

import 'backend.dart';
import 'panel.dart';
import 'reply.dart';
import 'theme.dart';
import 'window.dart';

/// Prompt shown whenever the bar is waiting for a fresh instruction.
const String kDefaultPlaceholder = 'Tell Aether what to do …';

/// Typed replies that count as approving a pending confirmation. Anything else
/// — including silence-breaking chatter — declines, because the cost of a false
/// "yes" is an irretrievable sent message.
const Set<String> kAffirmative = <String>{
  '', 'y', 'yes', 'yeah', 'yep', 'ok', 'okay',
  'send', 'send it', 'confirm', 'do it', 'go',
};

/// The spring the window's height rides.
///
/// Underdamped on purpose — a critically damped spring is just a nicer curve,
/// and the overshoot is the entire point. Roughly one visible rebound before it
/// settles; more than that stops reading as water and starts reading as broken.
const SpringDescription _kHeightSpring =
    SpringDescription(mass: 1.0, stiffness: 380.0, damping: 21.0);

class CommandBar extends StatefulWidget {
  const CommandBar({
    super.key,
    this.backend,
    this.active = true,
    this.onOpenApp,
  });

  /// The backend to drive. Defaults to a real one that spawns the Go binary; a test
  /// passes a stand-in so it can post events without a child process.
  final AetherBackend? backend;

  /// Switch to the skills panel. Omitted — and so not offered — when the bar is
  /// used on its own, as the tests do.
  final VoidCallback? onOpenApp;

  /// Whether this bar is the surface the window is currently sized to.
  ///
  /// The shell keeps both modes mounted and lays out the hidden one as well as
  /// the visible one, so without this the bar would keep reporting its own
  /// height while app mode is on screen and drag the window back down to
  /// command-bar size. False for the whole of a mode change too, not only once
  /// it lands: the shell's spring owns the window while it is in flight, and
  /// two springs driving one window fight.
  final bool active;

  @override
  State<CommandBar> createState() => CommandBarState();
}

class CommandBarState extends State<CommandBar> with TickerProviderStateMixin {
  late final AetherBackend _backend = widget.backend ?? AetherBackend();
  final TextEditingController _input = TextEditingController();
  final FocusNode _inputFocus = FocusNode();
  final GlobalKey _panelKey = GlobalKey();

  late final AnimationController _pulse;
  late final AnimationController _bounce;
  final AudioPlayer _voicePlayer = AudioPlayer();

  StreamSubscription<AetherEvent>? _subscription;

  Scheme _scheme = onDark;

  // -- State ------------------------------------------------------------------
  bool _busy = false;
  bool _awaitingConfirm = false;
  /// The worker emits `finished` after `error`, unconditionally. Without this
  /// flag the finish handler resets the orb to its idle pearl a few
  /// milliseconds after the error handler turned it red, so a failed task
  /// looked exactly like a successful one.
  bool _taskFailed = false;
  bool _wasHidden = false;
  String _statusText = '';
  /// Names a [Scheme] field rather than carrying a colour, so the emphasis
  /// survives a scheme swap.
  String? _statusRole;
  int? _progress;
  String _placeholder = kDefaultPlaceholder;
  bool _voiceEnabled = false;
  /// True for the whole "recording-or-waiting" span the `listening` event
  /// covers — see the case in `_onEvent`. Deliberately a separate flag from
  /// `_busy`: they can each be true while the other is false (mid-utterance
  /// nothing else is busy; mid-task nothing is listening), and folding them
  /// into one flag is exactly the bug this indicator exists to fix.
  bool _listening = false;

  /// Endpoints of the height spring, and where it currently is.
  ///
  /// The window's height is not the laid-out height — it is [_heightFrom]
  /// travelling to [_heightTo] under the spring, which overshoots on the way.
  double _heightFrom = 0;
  double _heightTo = 0;
  double _heightNow = 0;


  bool get _showReply => _statusText.isNotEmpty;
  bool get _inputEnabled => !_busy || _awaitingConfirm;

  @override
  void initState() {
    super.initState();

    _pulse = AnimationController(
      vsync: this,
      duration: const Duration(milliseconds: 1150),
    );

    // Unbounded: a plain controller clamps to its bounds, which would swallow
    // the overshoot and leave the spring behaving like an ease-out.
    _bounce = AnimationController.unbounded(vsync: this, value: 1.0)
      ..addListener(_pushHeight);

    AetherWindow.channel.setMethodCallHandler(_onPlatformCall);
    unawaited(_syncAppearance());

    _subscription = _backend.events.listen(_onEvent);
    unawaited(_backend.start());

    WidgetsBinding.instance.addPostFrameCallback((_) => _reportHeight());
  }

  @override
  void dispose() {
    _subscription?.cancel();
    unawaited(_backend.dispose());
    unawaited(_voicePlayer.dispose());
    _pulse.dispose();
    _bounce.dispose();
    _input.dispose();
    _inputFocus.dispose();
    super.dispose();
  }

  // -- Appearance -------------------------------------------------------------

  Future<void> _syncAppearance() async {
    final bool dark = await AetherWindow.channel.invokeMethod<bool>('isDarkAppearance') ?? true;
    if (mounted) setState(() => _scheme = dark ? onDark : onLight);
  }

  Future<dynamic> _onPlatformCall(MethodCall call) async {
    switch (call.method) {
      case 'appearanceChanged':
        final bool dark = (call.arguments as Map?)?['dark'] as bool? ?? true;
        if (mounted) setState(() => _scheme = dark ? onDark : onLight);
    }
    return null;
  }

  /// The bead's colour is derived rather than assigned, so a failure's red is
  /// not quietly repainted as the idle pearl by an unrelated rebuild.
  Color get _orbColour {
    if (_taskFailed) return _scheme.error;
    if (_busy || _awaitingConfirm) return _scheme.accent;
    final Color base = _scheme.isLight ? _scheme.ink : const Color(0xFFFFFFFF);
    return base.withAlpha(132);
  }

  // -- Window sizing ----------------------------------------------------------

  /// Tell Swift how tall the panel wants to be — eventually.
  ///
  /// The bar grows as a reply arrives. The target is read after layout rather
  /// than computed, because the reply's height is whatever the text wrapped to;
  /// the window then springs to it instead of snapping, which is most of what
  /// makes the panel feel like a body of liquid rather than a dialog.
  void _reportHeight() {
    final RenderBox? box =
        _panelKey.currentContext?.findRenderObject() as RenderBox?;
    if (box == null || !box.hasSize) return;
    final double target = box.size.height;
    // Sub-pixel churn would restart the spring on every frame of the drift.
    if ((target - _heightTo).abs() < 0.5) return;

    _heightFrom = _heightNow;
    _heightTo = target;

    // Nothing to spring from on the very first layout: the window is already
    // near its starting size and a bounce before the bar is even on screen
    // reads as a glitch, not as weight.
    if (_heightFrom == 0) {
      _bounce.value = 1.0;
      _pushHeight();
      return;
    }
    _bounce.animateWith(SpringSimulation(_kHeightSpring, 0.0, 1.0, 0.0));
  }

  /// Hand the spring's current height to Swift.
  ///
  /// Runs on every frame of the spring — about thirty calls for one growth.
  /// The window resize is cheap; the guard is only here so a settled spring
  /// stops talking.
  void _pushHeight() {
    // App mode owns the window's size while it is up. The `IndexedStack` in the
    // shell still lays this bar out behind it, so without this the settling
    // spring would keep talking and shrink the window under the card grid.
    if (!widget.active) return;
    final double height = _heightFrom + (_heightTo - _heightFrom) * _bounce.value;
    if ((height - _heightNow).abs() < 0.3) return;
    _heightNow = height;
    // Through the shared coalescer: the shell's mode morph drives the same
    // window every frame too, and one of them queueing behind the other is the
    // stutter this exists to prevent.
    AetherWindow.instance
        .resize('setPanelHeight', <String, dynamic>{'height': height});
  }

  /// Re-assert this bar's height after the shell switches back to it.
  ///
  /// The window is whatever size app mode left it, and [_heightTo] is still the
  /// bar's own last target — so the spring has nothing to do and would never
  /// speak up on its own.
  void resumeSizing() {
    _heightNow = 0;
    _heightTo = 0;
    WidgetsBinding.instance.addPostFrameCallback((_) => _reportHeight());
  }

  // -- Backend events ---------------------------------------------------------

  void _onEvent(AetherEvent event) {
    if (!mounted) return;
    final String name = event['event'] as String? ?? '';
    final String text = event['text'] as String? ?? '';

    switch (name) {
      case 'busy':
        _setBusy(event['value'] as bool? ?? false);

      case 'listening':
        // Go's AwaitUtterance is one blocking unary call with nothing
        // emitted mid-flight, so this actually spans "waiting for the
        // hotkey" AND "actively recording" as a single state — see
        // backend/voice/manager.go's runAwaitLoop. It is not a precise
        // "recording now" signal; that needs AwaitUtterance turned into a
        // streaming RPC, which is a separate, larger change.
        setState(() => _listening = event['value'] as bool? ?? false);

      case 'progress':
        // The bar is conditional, so the first non-null progress adds ~21pt to
        // the panel and the last one takes it away again. Without a re-report
        // the window keeps the height it had and the bar is cut off at the rim.
        setState(() => _progress = event['value'] as int?);
        WidgetsBinding.instance.addPostFrameCallback((_) => _reportHeight());

      case 'status_update':
        _setStatus(text, null);

      case 'response':
        _setStatus(text, null);
        final Uint8List? audio = event.audioBytes;
        if (audio != null) {
          unawaited(_voicePlayer.play(BytesSource(audio)));
        }

      case 'hide_window':
        // Automation hides the bar so it stays out of its own screenshots.
        _wasHidden = true;
        unawaited(AetherWindow.channel.invokeMethod<void>('hide'));

      case 'confirm_request':
        _onConfirmRequest(text);

      case 'finished':
        _onFinished();

      case 'error':
        _onError(text);

      case 'ready':
        if (event['models_ready'] != true) {
          _setStatus(
            'No local model reachable — check that `ollama serve` is running '
            'and that `ollama list` shows the models in .env, tag included. '
            'Automation that needs no model still works.',
            'ink_dim',
          );
        }
    }
  }

  void _setBusy(bool busy) {
    setState(() {
      _busy = busy;
      if (busy) {
        _taskFailed = false;
        _pulse.repeat(reverse: true);
      } else {
        _pulse.stop();
        _pulse.value = 1;
      }
    });
  }

  void _setStatus(String text, String? role) {
    setState(() {
      _statusText = text;
      _statusRole = role;
    });
    WidgetsBinding.instance.addPostFrameCallback((_) => _reportHeight());
  }

  void _clearStatus() {
    setState(() {
      _statusText = '';
      _statusRole = null;
    });
    WidgetsBinding.instance.addPostFrameCallback((_) => _reportHeight());
  }

  /// Hand the field back to the user to approve an outgoing action.
  void _onConfirmRequest(String summary) {
    setState(() {
      _awaitingConfirm = true;
      _pulse.stop();
      _pulse.value = 1;
      _input.clear();
      _placeholder = '↵ confirm · esc cancel';
    });
    _setStatus(summary, 'ink');

    // A confirmation raised mid-automation arrives with the bar hidden, so the
    // prompt would never appear and the worker would block on an answer the
    // user could not give.
    _wasHidden = false;
    unawaited(AetherWindow.channel.invokeMethod<void>('show'));
    _inputFocus.requestFocus();
  }

  void _onFinished() {
    if (_wasHidden) {
      _wasHidden = false;
      unawaited(AetherWindow.channel.invokeMethod<void>('show'));
    }
    setState(() {
      _busy = false;
      _awaitingConfirm = false;
      _progress = null;
      _placeholder = kDefaultPlaceholder;
      _input.clear();
      _pulse.stop();
      _pulse.value = 1;
    });
    _inputFocus.requestFocus();
    WidgetsBinding.instance.addPostFrameCallback((_) => _reportHeight());
  }

  void _onError(String message) {
    if (_wasHidden) {
      _wasHidden = false;
      unawaited(AetherWindow.channel.invokeMethod<void>('show'));
    }
    setState(() {
      _taskFailed = true;
      _busy = false;
      _awaitingConfirm = false;
      _progress = null;
      _placeholder = kDefaultPlaceholder;
      _pulse.stop();
      _pulse.value = 1;
    });
    _setStatus('⚠  $message', 'error');
  }

  // -- Input ------------------------------------------------------------------

  void _onSubmit() {
    // While a confirmation is pending the field is a yes/no prompt, not a task
    // box — Enter answers the question rather than starting a task.
    if (_awaitingConfirm) {
      _resolveConfirmation(_input.text.trim());
      return;
    }
    if (_busy) {
      _setStatus('Still finishing the last task — one moment.', 'ink_dim');
      return;
    }

    final String task = _input.text.trim();
    if (task.isEmpty) return;

    setState(() {
      _taskFailed = false;
      _progress = null;
      _input.clear();
    });
    _backend.submit(task);
  }

  void _resolveConfirmation(String answer) {
    final bool approved = kAffirmative.contains(answer.toLowerCase());
    setState(() {
      _awaitingConfirm = false;
      _input.clear();
      _placeholder = kDefaultPlaceholder;
    });
    if (approved) {
      // Neutral wording: this handshake also gates shell commands, and
      // "Sending …" under a confirmed `rm` is actively misleading.
      _setStatus('Working …', null);
      _setBusy(true);
    }
    _backend.confirm(approved);
  }

  /// Retire the previous answer once the user starts a new question.
  void _onInputChanged(String text) {
    // A pending confirmation must keep showing what is about to be sent;
    // clearing it as the user types "yes" would hide the very thing they are
    // agreeing to.
    if (_awaitingConfirm) return;
    if (_showReply && text.isNotEmpty && !_busy) _clearStatus();
  }

  /// First press cancels a running task; a second one closes Aether.
  void _onEscape() {
    // Declining a confirmation is a normal outcome, not a cancellation — the
    // worker still needs to report back and tidy up.
    if (_awaitingConfirm) {
      _resolveConfirmation('no');
      return;
    }
    if (_busy) {
      _backend.cancel();
      setState(() {
        _busy = false;
        _taskFailed = true; // keeps the bead from flicking back to idle
        _pulse.stop();
        _pulse.value = 1;
      });
      _setStatus('Cancelled.', 'ink_dim');
      return;
    }
    unawaited(_backend.dispose().then((_) => exitApp()));
  }

  void exitApp() => SystemNavigator.pop();

  /// Toggle the backend's background push-to-talk listening loop. Purely an
  /// on/off switch — it never itself submits a task, that still only happens
  /// through the text field (or, once the hotkey fires, the backend's own
  /// `submit`).
  void _toggleVoice() {
    setState(() => _voiceEnabled = !_voiceEnabled);
    if (_voiceEnabled) {
      _backend.enableVoice();
    } else {
      _backend.disableVoice();
    }
  }

  /// Seed the field with the opening words of a task and hand it to the user.
  ///
  /// Called by the shell when a skill card is picked. The caret is parked at
  /// the end so the next keystroke continues the sentence rather than
  /// overwriting it.
  void applyPrefill(String text) {
    setState(() {
      _input.text = text;
      _input.selection = TextSelection.collapsed(offset: text.length);
      _taskFailed = false;
    });
    // A frame late, and it has to be. The shell switches mode and prefills in
    // one go, so this bar is still the `IndexedStack`'s offstage child right
    // now — and an offstage subtree cannot hold focus, so a request made here
    // is accepted and then silently dropped. The user was left looking at a
    // seeded field that swallowed their next keystroke.
    WidgetsBinding.instance.addPostFrameCallback((_) {
      if (mounted) _inputFocus.requestFocus();
    });
  }

  // -- Build ------------------------------------------------------------------

  @override
  Widget build(BuildContext context) {
    return Shortcuts(
      shortcuts: <ShortcutActivator, Intent>{
        LogicalKeySet(LogicalKeyboardKey.escape): const _EscapeIntent(),
      },
      child: Actions(
        actions: <Type, Action<Intent>>{
          _EscapeIntent: CallbackAction<_EscapeIntent>(
            onInvoke: (_) {
              _onEscape();
              return null;
            },
          ),
        },
        // Deliberately *not* autofocused. An ancestor `Focus` that autofocuses
        // wins the scope's single autofocus slot outright — the TextField below
        // asks for focus a frame later, finds the scope already has a focused
        // child, and is skipped. The bar came up unable to accept a keystroke.
        // The field's own `autofocus` is the one that should fire.
        child: Focus(
          // `OverflowBox` because the window's height lags the panel's: it
          // springs there over ~130ms, and until it arrives the incoming
          // constraint is shorter than the reply. `Align` clamped the Column
          // to it, which overflowed the flex *and* — worse — made
          // `_reportHeight` measure the clamped height, so a reply taller
          // than the current window could never grow the window enough to
          // show itself. Laying out unbounded and clipping to the panel fixes
          // both: the true height is reported, and the spring reveals it.
          child: Panel(
            scheme: _scheme,
            child: OverflowBox(
              alignment: Alignment.topCenter,
              minHeight: 0,
              maxHeight: double.infinity,
              child: _panel(),
            ),
          ),
        ),
      ),
    );
  }

  Widget _panel() {
    // `MaterialApp`'s theme is pinned to dark so no Material surface paints an
    // opaque rectangle behind the glass — but that also hands the text
    // selection M3's dark palette, which in light mode is a pale violet wash on
    // a pale panel. The scheme already knows what colour it wants.
    return TextSelectionTheme(
      data: TextSelectionThemeData(
        cursorColor: _scheme.ink,
        selectionColor: fade(_scheme.accent, _scheme.isLight ? 0.24 : 0.32),
        selectionHandleColor: _scheme.accent,
      ),
      child: _panelBody(),
    );
  }

  Widget _panelBody() {
    return Container(
      key: _panelKey,
      padding: const EdgeInsets.fromLTRB(26, 21, 26, 21),
      child: Column(
        mainAxisSize: MainAxisSize.min,
        crossAxisAlignment: CrossAxisAlignment.stretch,
        children: <Widget>[
          _promptRow(),
          if (_showReply) _replyBlock(),
          if (_progress != null) _progressBar(),
        ],
      ),
    );
  }

  Widget _promptRow() {
    return Row(
      crossAxisAlignment: CrossAxisAlignment.center,
      children: <Widget>[
        AnimatedBuilder(
          animation: _pulse,
          builder: (BuildContext context, _) => CustomPaint(
            size: const Size(11, 11),
            painter: _OrbPainter(
              colour: _orbColour,
              // The pulse eases between 0.35 and 1.0, as the Qt animation did.
              pulse: 0.35 + 0.65 * _easeInOutSine(_pulse.value),
            ),
          ),
        ),
        const SizedBox(width: 14),
        Expanded(
          child: TextField(
            controller: _input,
            focusNode: _inputFocus,
            autofocus: true,
            // `enabled: false` would detach the focus node, and focus would
            // land back on the enclosing route's scope — outside the `Shortcuts`
            // above, so Escape stopped reaching it and a running task could not
            // be cancelled. Read-only refuses the keystrokes without ever
            // letting go of focus.
            readOnly: !_inputEnabled,
            showCursor: _inputEnabled,
            cursorColor: _scheme.ink,
            cursorWidth: 1.5,
            style: serif(
              19,
              letterSpacing: 19 * 0.006,
              color: _inputEnabled ? _scheme.ink : _scheme.inkDim,
            ),
            decoration: InputDecoration(
              isDense: true,
              border: InputBorder.none,
              enabledBorder: InputBorder.none,
              focusedBorder: InputBorder.none,
              disabledBorder: InputBorder.none,
              contentPadding: EdgeInsets.zero,
              hintText: _placeholder,
              hintStyle: serif(
                19,
                letterSpacing: 19 * 0.006,
                color: _scheme.placeholder,
              ),
            ),
            onChanged: _onInputChanged,
            onSubmitted: (_) => _onSubmit(),
          ),
        ),
        const SizedBox(width: 14),
        Text(
          '↵  run     esc  close',
          style: serif(10, letterSpacing: 10 * 0.06, color: _scheme.hint),
        ),
        const SizedBox(width: kSpaceSm),
        IconButton(
          onPressed: _toggleVoice,
          icon: Icon(_voiceEnabled ? Icons.mic_rounded : Icons.mic_off_rounded, size: 15),
          // `_listening` (recording-or-waiting for the hotkey) gets its own
          // colour — the highlight pink — distinct from `_busy`'s accent
          // violet on the orb, so a user holding the hotkey mid-sentence
          // does not read the bar as "processing a task" when it is not.
          color: _listening
              ? _scheme.highlight
              : (_voiceEnabled ? _scheme.accent : _scheme.hint),
          tooltip: _voiceEnabled ? 'Voice on — click to disable' : 'Voice off — click to enable',
          splashRadius: 15,
          constraints: const BoxConstraints.tightFor(width: 26, height: 26),
          padding: EdgeInsets.zero,
        ),
        if (widget.onOpenApp != null) ...<Widget>[
          const SizedBox(width: kSpaceSm),
          IconButton(
            // Disabled mid-task: leaving the bar would hide the only place the
            // task reports progress, and a pending confirmation would be left
            // unanswerable with the worker blocked on it.
            onPressed: _inputEnabled && !_awaitingConfirm ? widget.onOpenApp : null,
            icon: const Icon(Icons.grid_view_rounded, size: 15),
            color: _scheme.hint,
            disabledColor: fade(_scheme.hint, 0.4),
            tooltip: 'Show what Aether can do',
            splashRadius: 15,
            constraints: const BoxConstraints.tightFor(width: 26, height: 26),
            padding: EdgeInsets.zero,
          ),
        ],
      ],
    );
  }

  Widget _replyBlock() {
    return Padding(
      padding: const EdgeInsets.only(top: 17),
      child: Column(
        crossAxisAlignment: CrossAxisAlignment.stretch,
        mainAxisSize: MainAxisSize.min,
        children: <Widget>[
          Container(height: 1, color: _scheme.divider),
          const SizedBox(height: 15),
          SelectableText.rich(
            renderReply(
              _statusText,
              serif(
                13.5,
                color: _scheme.byRole(_statusRole) ?? _scheme.inkDim,
                height: 1.58,
              ),
            ),
          ),
        ],
      ),
    );
  }

  Widget _progressBar() {
    return Padding(
      padding: const EdgeInsets.only(top: 15, bottom: 2),
      child: ClipRRect(
        borderRadius: BorderRadius.circular(2),
        child: LinearProgressIndicator(
          value: (_progress ?? 0) / 100.0,
          minHeight: 4,
          backgroundColor: _scheme.divider,
          valueColor: AlwaysStoppedAnimation<Color>(_scheme.accent),
        ),
      ),
    );
  }
}

/// The easing Qt's `InOutSine` curve applied to the orb's breath.
double _easeInOutSine(double t) => 0.5 - 0.5 * math.cos(t * 2 * math.pi);

/// The orb: a small glowing bead that reports what Aether is doing.
///
/// Idle it is a quiet pearl; while a task runs it breathes; on failure it
/// settles into red.
class _OrbPainter extends CustomPainter {
  const _OrbPainter({required this.colour, required this.pulse});

  final Color colour;
  final double pulse;

  @override
  void paint(Canvas canvas, Size size) {
    final Offset centre = size.center(Offset.zero);
    final double radius = size.width / 2.0;
    final Color core = colour.withAlpha(((colour.a * 255) * pulse).round());

    canvas.drawCircle(
      centre,
      radius,
      Paint()
        ..shader = ui.Gradient.radial(centre, radius, <Color>[
          core,
          core.withAlpha(((core.a * 255) * 0.55).round()),
          core.withAlpha(0),
        ], <double>[0.0, 0.55, 1.0]),
    );

    // A tight, solid centre keeps the bead from looking like a smudge.
    canvas.drawCircle(centre, radius * 0.42, Paint()..color = core);
  }

  @override
  bool shouldRepaint(_OrbPainter old) =>
      old.colour != colour || old.pulse != pulse;
}

class _EscapeIntent extends Intent {
  const _EscapeIntent();
}
