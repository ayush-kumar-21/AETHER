/// The one channel the native window shell listens on.
///
/// Implemented three times over — `macos/Runner/MainFlutterWindow.swift`,
/// `windows/runner/flutter_window.cpp` and `linux/runner/my_application.cc` —
/// against the same method names, because Dart drives all three and cannot tell
/// them apart.
///
/// Geometry calls go through [resize] rather than the channel directly. Two
/// things in this app move the window every frame — the command bar's height
/// spring and the shell's mode morph — and each native resize is a synchronous
/// reshape that takes several frames of its own. Sending one per tick queued
/// them faster than the platform could retire them, which is what the engine
/// reports as "Resize timed out" and what the user feels as the whole UI
/// stuttering while they type.
///
/// One coalescer for the channel rather than one per caller, on purpose: two
/// independent ones would still put two calls in flight at once, which is the
/// thing being avoided.
library;

import 'dart:async';

import 'package:flutter/services.dart';

class AetherWindow {
  AetherWindow._();

  /// The shared instance. There is exactly one window.
  static final AetherWindow instance = AetherWindow._();

  /// For one-shot calls — `show`, `hide`, `setMode`, `isDarkAppearance` — and
  /// for installing the handler native pushes `appearanceChanged` through.
  static const MethodChannel channel = MethodChannel('aether/window');

  bool _inFlight = false;
  (String, Map<String, dynamic>)? _queued;

  /// Ask the native shell to move the window, never more than once at a time.
  ///
  /// A call made while one is still in flight replaces whatever was waiting:
  /// these all say "be this size", so the newest is the only one that still
  /// matters by the time the platform is free again. Superseding rather than
  /// queueing is what keeps a settling spring from leaving a tail of resizes
  /// the window still has to work through after it has visually stopped.
  void resize(String method, Map<String, dynamic> arguments) {
    if (_inFlight) {
      _queued = (method, arguments);
      return;
    }
    _inFlight = true;
    unawaited(channel.invokeMethod<void>(method, arguments).whenComplete(() {
      _inFlight = false;
      final (String, Map<String, dynamic>)? next = _queued;
      if (next != null) {
        _queued = null;
        resize(next.$1, next.$2);
      }
    }));
  }
}
