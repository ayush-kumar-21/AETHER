/// Typography, colour schemes and the spacing scale.
///
/// Two responsibilities:
///
/// * **Fonts** — Aether is set in *Anthropic Serif*. The face is not installed
///   on most machines, so [serifFamily] degrades through the closest system
///   serifs (Charter → Iowan → Palatino → Georgia) when it is absent.
/// * **Schemes** — one [Scheme] per system appearance. The panel is a solid
///   surface now, so every colour is opaque or near it and text contrast is a
///   property of the scheme rather than of whatever wallpaper happens to be
///   behind the window.
///
/// The Qt build chose between the schemes by measuring the luminance of a
/// screenshot of the desktop behind the window. This one follows the system
/// appearance, which macOS already knows.
library;

import 'package:flutter/material.dart';

/// Preferred families, best first. Flutter walks [serifFallback] when the
/// first is missing, exactly as Qt walked its own list.
const String serifFamily = 'Anthropic Serif';

const List<String> serifFallback = <String>[
  'Tiempos Text',
  'Charter',
  'Iowan Old Style',
  'Palatino',
  'Georgia',
  'Times New Roman',
  'serif',
];

// -- Spacing and radii --------------------------------------------------------
//
// Plain top-level constants rather than a token class: there are six of them
// and they are read, not composed.

const double kSpaceXs = 4.0;
const double kSpaceSm = 8.0;
const double kSpaceMd = 16.0;
const double kSpaceLg = 24.0;

/// Corner radius of the window-filling panel and of a card inside it.
const double kRadiusPanel = 14.0;
const double kRadiusCard = 10.0;

/// A serif [TextStyle] with the Anthropic-first fallback chain.
///
/// [letterSpacing] here is in logical pixels, not the percentage Qt took — the
/// call sites convert, so `theme.serif(19, letter_spacing=0.6)` in the Python
/// build is `serif(19, letterSpacing: 19 * 0.006)` here.
TextStyle serif(
  double size, {
  FontWeight weight = FontWeight.normal,
  bool italic = false,
  double letterSpacing = 0.0,
  Color? color,
  double? height,
}) {
  return TextStyle(
    fontFamily: serifFamily,
    fontFamilyFallback: serifFallback,
    fontSize: size,
    fontWeight: weight,
    fontStyle: italic ? FontStyle.italic : FontStyle.normal,
    letterSpacing: letterSpacing,
    color: color,
    height: height,
  );
}

/// A complete colour set for one system appearance.
@immutable
class Scheme {
  const Scheme({
    required this.name,
    required this.ink,
    required this.inkDim,
    required this.placeholder,
    required this.hint,
    required this.surface,
    required this.cardFill,
    required this.cardHover,
    required this.cardBorder,
    required this.divider,
    required this.accent,
    required this.highlight,
    required this.success,
    required this.error,
  });

  final String name;

  // Text
  final Color ink; // primary text
  final Color inkDim; // status / secondary text
  final Color placeholder; // input placeholder
  final Color hint; // keyboard-hint row

  // Surfaces
  final Color surface; // the panel itself
  final Color cardFill; // a card sitting on the panel
  final Color cardHover; // that card under the pointer
  final Color cardBorder; // card and panel outline
  final Color divider; // the rule above a reply, the progress track

  // State
  final Color accent; // violet — busy / progress
  final Color highlight; // pink — selection and header emphasis
  final Color success;
  final Color error;

  /// True when this scheme is meant for *light* mode.
  bool get isLight => name == 'on-light';

  /// Look a colour up by the name the backend-facing code uses for it.
  ///
  /// The reply's emphasis is stored as a role name rather than a colour for
  /// the same reason it was in the Qt build: the scheme can swap underneath
  /// the text, and a stored colour belongs to the scheme it came from.
  Color? byRole(String? role) => switch (role) {
        'ink' => ink,
        'ink_dim' => inkDim,
        'error' => error,
        'success' => success,
        'accent' => accent,
        _ => null,
      };
}

/// Dark text on a near-white panel, warmed a touch toward the highlight.
const Scheme onLight = Scheme(
  name: 'on-light',
  ink: Color(0xFF14161C),
  inkDim: Color(0xFF5A5F6B),
  placeholder: Color(0xFF8A8F9A),
  hint: Color(0xFF9AA0AB),
  surface: Color(0xFFFCF8FA),
  cardFill: Color(0xFFFFFFFF),
  cardHover: Color(0xFFF4EEF2),
  cardBorder: Color(0xFFE4DEE3),
  divider: Color(0xFFEAE4E9),
  accent: Color(0xFF5844D6),
  highlight: Color(0xFFD9457E),
  success: Color(0xFF148452),
  error: Color(0xFFB82C32),
);

/// Warm off-white text on the neutral graphite JetBrains-style panel.
const Scheme onDark = Scheme(
  name: 'on-dark',
  ink: Color(0xFFFAF9F6),
  inkDim: Color(0xFFB4B7BE),
  placeholder: Color(0xFF80858F),
  hint: Color(0xFF6E737D),
  surface: Color(0xFF1E1F22),
  cardFill: Color(0xFF2B2D30),
  cardHover: Color(0xFF35383C),
  cardBorder: Color(0xFF393B40),
  divider: Color(0xFF323438),
  accent: Color(0xFFA29BFE),
  highlight: Color(0xFFFF7EB6),
  success: Color(0xFF40E296),
  error: Color(0xFFFF7878),
);

/// Return [color] with its alpha scaled by [factor].
Color fade(Color color, double factor) =>
    color.withAlpha((color.a * 255 * factor).round().clamp(0, 255));
