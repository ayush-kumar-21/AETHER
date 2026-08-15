/// The solid panel every Aether surface is drawn on.
///
/// This replaces `glass.dart`, which painted a translucent lens by hand: a
/// blurred backdrop shipped in from Swift, a refraction shader, rim light,
/// gloss, speculars and grain, all in a `CustomPainter`. None of that survives
/// a flat opaque design, and none of it needs to — a rounded rectangle with a
/// drop shadow is a `BoxDecoration`, and Flutter rasterises that better than
/// six hundred lines of hand-rolled painting did.
///
/// The window is still larger than the panel by [kShadowMargin] on every side,
/// because the shadow is painted here rather than by AppKit — see
/// `configureWindowChrome` in `MainFlutterWindow.swift` for why.
library;

import 'package:flutter/material.dart';

import 'theme.dart';

/// Breathing room reserved around the panel for its drop shadow. Swift adds the
/// same margin to the window frame, so this must stay in step with
/// `MainFlutterWindow.shadowMargin`.
const double kShadowMargin = 38.0;

class Panel extends StatelessWidget {
  const Panel({
    super.key,
    required this.scheme,
    required this.child,
    this.radius = kRadiusPanel,
  });

  final Scheme scheme;
  final Widget child;
  final double radius;

  @override
  Widget build(BuildContext context) {
    final BorderRadius corners = BorderRadius.circular(radius);
    return Padding(
      padding: const EdgeInsets.all(kShadowMargin),
      child: DecoratedBox(
        decoration: BoxDecoration(
          color: scheme.surface,
          borderRadius: corners,
          border: Border.all(color: scheme.cardBorder),
          boxShadow: <BoxShadow>[
            // Two stacked, as the glass did: a tight one that reads as the
            // panel's own edge, and a wide soft one that lifts it off the
            // desktop. A single blur can do one or the other, not both.
            BoxShadow(
              color: Colors.black.withAlpha(scheme.isLight ? 28 : 64),
              blurRadius: 10,
              offset: const Offset(0, 2),
            ),
            BoxShadow(
              color: Colors.black.withAlpha(scheme.isLight ? 34 : 92),
              blurRadius: 44,
              offset: const Offset(0, 10),
            ),
          ],
        ),
        // Clipped so anything laid out taller than the window — a reply the
        // height spring has not caught up with yet — is cut at the rim instead
        // of painting over the shadow margin.
        child: ClipRRect(borderRadius: corners, child: child),
      ),
    );
  }
}
