/// Talks to the Go backend over stdio.
///
/// The counterpart of `backend/cmd/aether`. Aether's engine is Go — the planner,
/// the vision loop, the accessibility dispatcher, the memory store — and this
/// app is its face. They exchange one JSON object per line: commands down the
/// child's stdin, events up its stdout.
///
/// stdio rather than a socket because there is exactly one backend, on this
/// machine, whose lifetime is this app's lifetime. Killing us closes the pipe,
/// which ends it: no port to pick, no handshake to prove the peer is ours, no
/// orphaned process. The child's stderr is its log and is forwarded to ours.
library;

import 'dart:async';
import 'dart:convert';
import 'dart:io';
import 'dart:typed_data';

/// One decoded event from the backend. `event` names it; the rest is payload.
typedef AetherEvent = Map<String, dynamic>;

/// A `response` event may carry a spoken reply as base64 in `audio`
/// (`audio_format` names its encoding, e.g. `wav`). Decoded lazily rather than
/// eagerly on every event, since most events never carry audio.
extension AetherEventAudio on AetherEvent {
  Uint8List? get audioBytes {
    final String? encoded = this['audio'] as String?;
    if (encoded == null || encoded.isEmpty) return null;
    return base64Decode(encoded);
  }
}

class AetherBackend {
  AetherBackend();

  Process? _process;
  final StreamController<AetherEvent> _events =
      StreamController<AetherEvent>.broadcast();

  /// Events from the backend, already decoded. See `backend/protocol` for the
  /// full list.
  Stream<AetherEvent> get events => _events.stream;

  bool get running => _process != null;

  /// Locate and launch the backend.
  ///
  /// Resolution order, first hit wins:
  ///
  /// 1. `AETHER_BACKEND_CMD` — a full command line, for pointing a build at a
  ///    binary of your choosing without rebuilding.
  /// 2. A compiled `aether` binary sitting beside this executable, which is
  ///    what a packaged `.app` carries in its `Resources` directory.
  /// 3. The `backend/` directory of the repo checkout this app was built inside,
  ///    found by walking up from the working directory. This is the
  ///    `flutter run` case, and it uses `go run` so a backend edit takes effect
  ///    without a separate build step.
  ///
  /// A build with none of the three reports the failure as an `error` event
  /// rather than throwing, because the window is already on screen by then and
  /// a message in it beats a silent dead bar.
  Future<void> start() async {
    final (String executable, List<String> args, String? cwd) = _resolveCommand();

    try {
      _process = await Process.start(
        executable,
        args,
        workingDirectory: cwd,
        // The backend inherits our environment, which is how AETHER_OLLAMA_HOST
        // and the AETHER_*_MODEL slots reach it when they are set in the shell
        // rather than in .env. Go writes its protocol lines unbuffered, so
        // nothing else needs setting here.
        includeParentEnvironment: true,
      );
    } on ProcessException catch (e) {
      _events.add(<String, dynamic>{
        'event': 'error',
        'text': 'Could not start the Aether backend: ${e.message}',
      });
      return;
    }

    _process!.stdout
        .transform(utf8.decoder)
        .transform(const LineSplitter())
        .listen(_onLine, onError: _onStreamError);

    // The backend logs to stderr by design — stdout is the protocol — so this
    // is Aether's log, not an error channel. Forwarded so `flutter run` shows
    // the planner and vision traces alongside the UI's own output.
    _process!.stderr
        .transform(utf8.decoder)
        .transform(const LineSplitter())
        .listen((String line) => stderr.writeln('[aether] $line'));

    unawaited(_process!.exitCode.then((int code) {
      _process = null;
      if (!_events.isClosed) {
        _events.add(<String, dynamic>{
          'event': 'error',
          'text': 'The Aether backend stopped unexpectedly (exit $code).',
        });
      }
    }));
  }

  (String, List<String>, String?) _resolveCommand() {
    final String? override = Platform.environment['AETHER_BACKEND_CMD'];
    if (override != null && override.trim().isNotEmpty) {
      final List<String> parts = override.trim().split(RegExp(r'\s+'));
      return (parts.first, parts.sublist(1), null);
    }

    // A packaged build carries the compiled backend next to the executable, so
    // it needs no Go toolchain and no repo on the machine it runs on.
    final String? bundled = _findBundledBinary();
    if (bundled != null) {
      return (bundled, const <String>[], null);
    }

    final String? backendDir = _findBackendDir();
    if (backendDir != null) {
      // `go run` rather than a prebuilt binary: under `flutter run` the backend
      // is being edited too, and a stale binary is a confusing way to discover
      // that. The working directory is what lets Go resolve the module.
      return ('go', <String>['run', './cmd/aether'], backendDir);
    }

    // Last resort: hope an `aether` is on PATH. This fails loudly through the
    // ProcessException path above, which is the point.
    return ('aether', const <String>[], null);
  }

  /// Look for a compiled backend shipped alongside this executable.
  ///
  /// On macOS a Flutter `.app` puts the runner in `Contents/MacOS/` and its
  /// resources in `Contents/Resources/`, so both are checked rather than
  /// assuming a layout that differs per platform.
  String? _findBundledBinary() {
    final String exeName = Platform.isWindows ? 'aether.exe' : 'aether';
    final Directory exeDir = File(Platform.resolvedExecutable).parent;
    for (final String candidate in <String>[
      '${exeDir.path}/$exeName',
      '${exeDir.path}/../Resources/$exeName',
    ]) {
      final File file = File(candidate);
      if (file.existsSync()) return file.absolute.path;
    }
    return null;
  }

  /// Walk up from the working directory looking for the repo's `backend/`.
  ///
  /// Under `flutter run` the working directory is `frontend/`, so this climbs
  /// one level and finds its sibling.
  String? _findBackendDir() {
    Directory dir = Directory.current;
    for (int i = 0; i < 6; i++) {
      for (final String candidate in <String>['${dir.path}/backend', dir.path]) {
        if (File('$candidate/go.mod').existsSync() &&
            Directory('$candidate/cmd/aether').existsSync()) {
          return candidate;
        }
      }
      final Directory parent = dir.parent;
      if (parent.path == dir.path) break;
      dir = parent;
    }
    return null;
  }

  void _onLine(String line) {
    if (line.trim().isEmpty) return;
    try {
      final Object? decoded = jsonDecode(line);
      if (decoded is Map<String, dynamic>) _events.add(decoded);
    } on FormatException {
      // A non-JSON line on stdout means something in the backend printed where
      // it should not have. Surface it rather than silently dropping it.
      stderr.writeln('[aether] unparseable stdout line: $line');
    }
  }

  void _onStreamError(Object error) {
    stderr.writeln('[aether] backend stdout error: $error');
  }

  void _send(Map<String, dynamic> command) {
    final Process? process = _process;
    if (process == null) return;
    process.stdin.writeln(jsonEncode(command));
  }

  void submit(String task) => _send(<String, dynamic>{'cmd': 'submit', 'task': task});

  void confirm(bool approved) =>
      _send(<String, dynamic>{'cmd': 'confirm', 'approved': approved});

  void cancel() => _send(<String, dynamic>{'cmd': 'cancel'});

  void enableVoice() => _send(<String, dynamic>{'cmd': 'voice_enable'});

  void disableVoice() => _send(<String, dynamic>{'cmd': 'voice_disable'});

  Future<void> dispose() async {
    final Process? process = _process;
    _process = null;
    // Closing stdin is the backend's shutdown signal: its reader loop sees EOF,
    // cancels any running task and exits. Killing it outright would skip that.
    if (process != null) {
      try {
        await process.stdin.close();
      } on Object {
        // Already gone.
      }
      // Do not wait forever on a wedged automation loop.
      unawaited(
        process.exitCode.timeout(
          const Duration(seconds: 3),
          onTimeout: () {
            process.kill(ProcessSignal.sigkill);
            return -1;
          },
        ),
      );
    }
    await _events.close();
  }
}
