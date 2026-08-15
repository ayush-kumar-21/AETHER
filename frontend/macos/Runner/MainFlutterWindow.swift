import Cocoa
import FlutterMacOS

/// Aether's window, in either of the two shapes it takes.
///
/// * **Floating** — the command bar: borderless, transparent, above every other
///   app, anchored near the top of the screen.
/// * **App** — the skills panel: the same borderless window grown to a fixed
///   size and centred, sitting at the normal window level because it is
///   something you switch *into* rather than summon over your work.
///
/// The window is larger than the visible panel by `shadowMargin` on every side
/// so the Dart-painted drop shadow has somewhere to fall.  Everything inside is
/// painted by Flutter on an opaque surface; there is no vibrancy layer and no
/// backdrop capture, because the panel is no longer translucent.
///
/// Sizing, mode and visibility are driven from Dart over `MethodChannel`: in
/// floating mode the panel's height is a function of the reply currently in it,
/// and only Dart knows how tall that laid out.
class MainFlutterWindow: NSWindow {
  /// Matches `CommandBar.WINDOW_WIDTH` in the frontend it replaces.
  private static let windowWidth: CGFloat = 720
  /// Matches `kShadowMargin` in `panel.dart`: room for the drop shadow.
  private static let shadowMargin: CGFloat = 38
  /// Fraction of the screen height the floating window's top edge sits at.
  private static let verticalAnchor: CGFloat = 0.22
  /// App mode's fixed panel size, shadow margin excluded.
  private static let appPanelSize = CGSize(width: 880, height: 640)

  /// Which shape the window is currently in.  Dart owns this; Swift only
  /// remembers it so a `setPanelHeight` arriving late cannot resize app mode.
  private var isAppMode = false

  /// The last panel height Dart reported.
  ///
  /// Remembered because the morph interpolates *from* the command bar's frame,
  /// and the bar's height is whatever the reply currently in it laid out to —
  /// so the starting rectangle cannot be recomputed without it.
  private var panelHeight: CGFloat = 92

  override func awakeFromNib() {
    let flutterViewController = FlutterViewController()
    contentViewController = flutterViewController

    configureWindowChrome()
    // The Flutter view paints the panel edge to edge, including its shadow, so
    // it must be see-through where the shadow fades out.
    flutterViewController.backgroundColor = .clear
    registerChannel(flutterViewController)

    // A sensible starting size; Dart calls `setPanelHeight` with the real one
    // as soon as it has laid out.
    resize(panelHeight: 92)

    RegisterGeneratedPlugins(registry: flutterViewController)
    super.awakeFromNib()

    // Explicit, not left to the NIB's "Visible At Launch": rewriting the style
    // mask above drops that, and the result is a running app with no window —
    // no error, nothing on screen, and a process that looks healthy.
    makeKeyAndOrderFront(nil)
    NSApp.activate(ignoringOtherApps: true)
    NSLog("Aether: window ready at \(frame)")
  }

  // MARK: - Chrome

  private func configureWindowChrome() {
    // `.borderless` alone: `.fullSizeContentView` only means anything next to
    // `.titled`, and combining them on a NIB-loaded window left it with no
    // window at all.
    styleMask = .borderless
    isOpaque = false
    backgroundColor = .clear
    // AppKit's own shadow traces the window's alpha mask, which around a
    // transparent panel reads as a hard rectangle floating behind the glass.
    // Dart paints the shadow instead.
    hasShadow = false
    level = .floating
    isMovableByWindowBackground = true
    collectionBehavior = [.canJoinAllSpaces, .fullScreenAuxiliary]
  }

  override var canBecomeKey: Bool { true }
  override var canBecomeMain: Bool { true }

  // MARK: - Geometry

  /// The frame the command bar occupies for a panel of `height`.
  ///
  /// The bar grows downward as a reply arrives.  Anchoring the top rather than
  /// the centre is what stops the whole window creeping up the screen every
  /// time a longer answer comes back.
  private func floatingFrame(panelHeight height: CGFloat) -> NSRect {
    guard let screen = screen ?? NSScreen.main else { return frame }
    let total = height + Self.shadowMargin * 2
    let visible = screen.visibleFrame

    let x = visible.origin.x + (visible.width - Self.windowWidth) / 2
    // AppKit's origin is bottom-left; the anchor is measured from the top.
    let topY = visible.origin.y + visible.height - visible.height * Self.verticalAnchor
    return NSRect(x: x, y: topY - total + Self.shadowMargin,
                  width: Self.windowWidth, height: total)
  }

  /// The frame the skills panel occupies: a fixed size, centred.
  private func appFrame() -> NSRect {
    guard let screen = screen ?? NSScreen.main else { return frame }
    let visible = screen.visibleFrame
    let total = CGSize(
      width: Self.appPanelSize.width + Self.shadowMargin * 2,
      height: Self.appPanelSize.height + Self.shadowMargin * 2
    )
    return NSRect(
      x: visible.origin.x + (visible.width - total.width) / 2,
      y: visible.origin.y + (visible.height - total.height) / 2,
      width: total.width,
      height: total.height
    )
  }

  /// Resize to fit a command bar of `panelHeight`, keeping the top edge anchored.
  private func resize(panelHeight height: CGFloat) {
    panelHeight = height
    apply(floatingFrame(panelHeight: height))
  }

  /// Place the window `t` of the way from the command bar to the skills panel.
  ///
  /// `t` is deliberately *not* clamped.  The spring in `app_shell.dart` carries
  /// past its target and comes back, and extrapolating the rectangle past the
  /// panel is exactly what turns that overshoot into a visible bounce — clamp
  /// it here and the spring is reduced to an ease-out with extra steps.
  ///
  /// Interpolating the whole rectangle rather than a width and a height is what
  /// lets the two shapes anchor differently: the bar hangs from a fixed
  /// fraction down the screen and the panel is centred, and there is no single
  /// size that expresses travelling between those two rules.
  private func applyMorph(_ t: CGFloat) {
    let from = floatingFrame(panelHeight: panelHeight)
    let to = appFrame()
    apply(NSRect(
      x: from.minX + (to.minX - from.minX) * t,
      y: from.minY + (to.minY - from.minY) * t,
      width: from.width + (to.width - from.width) * t,
      height: from.height + (to.height - from.height) * t
    ))
  }

  /// Move the window, without forcing a redraw.
  ///
  /// `display: false`: the springs call this up to ~30 times over one movement,
  /// and `display: true` forces Cocoa to redraw synchronously on every one of
  /// them — which is also what the Flutter engine's own resize-wait times out
  /// on ("Resize timed out" in the log) when a call lands before the last
  /// redraw finished. `false` lets the frame change land on the next natural
  /// display pass instead of forcing one per call; at spring speed that is
  /// still every frame, just without forcing the engine to fight the window
  /// server for each one.
  private func apply(_ rect: NSRect) {
    setFrame(rect, display: false, animate: false)
  }

  /// Note which shape the window is becoming, and re-level it for that shape.
  ///
  /// The level changes with the shape.  Floating mode is summoned over whatever
  /// you were doing and has to stay on top of it; app mode is a place you go,
  /// and a 880x640 panel pinned above every other window is a nuisance rather
  /// than a convenience.  It changes at once rather than over the morph: a
  /// panel sinking below other windows is not something to animate.
  ///
  /// The geometry is deliberately *not* set here.  Dart drives it frame by
  /// frame through `setMorph` immediately after this call, and snapping to the
  /// destination first would put the window there before the animation that is
  /// supposed to carry it had drawn anything.
  private func setAppMode(_ enabled: Bool) {
    isAppMode = enabled
    level = enabled ? .normal : .floating
  }

  // MARK: - Dart channel

  private func registerChannel(_ controller: FlutterViewController) {
    let channel = FlutterMethodChannel(
      name: "aether/window",
      binaryMessenger: controller.engine.binaryMessenger
    )

    channel.setMethodCallHandler { [weak self] call, result in
      guard let self else { return result(nil) }
      switch call.method {
      case "setPanelHeight":
        // Ignored in app mode: that panel is a fixed size, and the command bar
        // is still laid out behind it, so its settling height spring would
        // otherwise shrink the window under the card grid.  Dart gates this too
        // — belt and braces, because the failure is silent and looks like a
        // layout bug rather than a race.
        if !self.isAppMode,
           let height = (call.arguments as? [String: Any])?["height"] as? Double {
          self.resize(panelHeight: CGFloat(height))
        }
        result(nil)

      case "setMode":
        let mode = (call.arguments as? [String: Any])?["mode"] as? String
        self.setAppMode(mode == "app")
        result(nil)

      case "setMorph":
        if let t = (call.arguments as? [String: Any])?["t"] as? Double {
          self.applyMorph(CGFloat(t))
        }
        result(nil)

      case "show":
        self.setIsVisible(true)
        self.makeKeyAndOrderFront(nil)
        NSApp.activate(ignoringOtherApps: true)
        result(nil)

      case "hide":
        // Automation hides the bar so it stays out of its own screenshots.
        self.orderOut(nil)
        result(nil)

      case "isDarkAppearance":
        let name = self.effectiveAppearance.bestMatch(from: [.aqua, .darkAqua])
        result(name == .darkAqua)

      default:
        result(FlutterMethodNotImplemented)
      }
    }

    // The system appearance decides which `Scheme` Dart paints with, which the
    // Qt build derived from wallpaper luminance instead.  Pushed rather than
    // polled so a mid-session theme switch repaints immediately.
    appearanceObserver = NSApp.observe(\.effectiveAppearance) { _, _ in
      let dark = NSApp.effectiveAppearance.bestMatch(from: [.aqua, .darkAqua]) == .darkAqua
      channel.invokeMethod("appearanceChanged", arguments: ["dark": dark])
    }
  }

  private var appearanceObserver: NSKeyValueObservation?
}
