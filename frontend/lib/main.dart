/// Aether — cross-platform AI automation agent.
///
/// The Flutter frontend's entry point. The window's chrome — transparency,
/// level, which of the two shapes it is in — lives in the native shell of each
/// platform, driven from Dart over the `aether/window` method channel:
/// `macos/Runner/MainFlutterWindow.swift` (the reference implementation),
/// `windows/runner/flutter_window.cpp` and `linux/runner/my_application.cc`.
/// Everything drawn inside the window starts here. The engine is Go and runs as
/// a child process; see `backend.dart` and `backend/cmd/aether`.
library;

import 'package:flutter/material.dart';

import 'app_shell.dart';

void main() {
  runApp(const AetherApp());
}

class AetherApp extends StatelessWidget {
  const AetherApp({super.key});

  @override
  Widget build(BuildContext context) {
    return MaterialApp(
      title: 'Aether',
      debugShowCheckedModeBanner: false,
      // The window is larger than the panel by its shadow margin, and the panel
      // paints its own surface — so every Material surface underneath has to be
      // cleared, or the shadow falls on an opaque rectangle instead of the
      // desktop.
      theme: ThemeData(
        brightness: Brightness.dark,
        scaffoldBackgroundColor: Colors.transparent,
        canvasColor: Colors.transparent,
        useMaterial3: true,
      ),
      home: const Scaffold(
        backgroundColor: Colors.transparent,
        body: AetherShell(),
      ),
    );
  }
}
