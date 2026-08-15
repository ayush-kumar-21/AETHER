#ifndef RUNNER_FLUTTER_WINDOW_H_
#define RUNNER_FLUTTER_WINDOW_H_

#include <flutter/dart_project.h>
#include <flutter/encodable_value.h>
#include <flutter/flutter_view_controller.h>
#include <flutter/method_channel.h>

#include <memory>

#include "win32_window.h"

// Aether's window, in either of the two shapes it takes.
//
// The Win32 counterpart of `macos/Runner/MainFlutterWindow.swift`, which is the
// reference implementation — the geometry, the mode switch and the method names
// are all mirrored from it, because Dart drives all three platforms through one
// `aether/window` channel and cannot tell them apart.
//
// * **Floating** — the command bar: borderless, transparent, topmost, anchored
//   near the top of the screen.
// * **App** — the skills panel: the same borderless window grown to a fixed
//   size and centred, no longer topmost because it is something you switch
//   *into* rather than summon over your work.
class FlutterWindow : public Win32Window {
 public:
  // Creates a new FlutterWindow hosting a Flutter view running |project|.
  explicit FlutterWindow(const flutter::DartProject& project);
  virtual ~FlutterWindow();

 protected:
  // Win32Window:
  bool OnCreate() override;
  void OnDestroy() override;
  LRESULT MessageHandler(HWND window, UINT const message, WPARAM const wparam,
                         LPARAM const lparam) noexcept override;

 private:
  // Wires up `aether/window`, the channel Dart drives the window through.
  void RegisterWindowChannel();

  // Strips the system chrome and hands the client area to the compositor.
  void ConfigureChrome();

  // Resize to fit a command bar of |panel_height| logical pixels, keeping the
  // top edge anchored.
  void Resize(double panel_height);

  // The frame the command bar occupies for a panel of |panel_height|, and the
  // one the skills panel occupies. Physical pixels, as Win32 wants them.
  RECT FloatingRect(double panel_height);
  RECT AppRect();

  // Place the window |t| of the way from the command bar to the skills panel.
  void ApplyMorph(double t);

  // Move the window.
  void Apply(const RECT& rect);

  // Note which shape the window is becoming, and re-level it for that shape.
  void SetAppMode(bool enabled);

  void SetAlwaysOnTop(bool on_top);

  // Logical-to-physical pixel ratio for the monitor the window is on. Win32
  // works in physical pixels; every number Dart and the Swift shell exchange is
  // logical, so everything crossing that line is scaled by this.
  double ScaleFactor();

  // The monitor's work area, in physical pixels, excluding the taskbar.
  RECT WorkArea();

  // The project to run.
  flutter::DartProject project_;

  // The Flutter instance hosted by this window.
  std::unique_ptr<flutter::FlutterViewController> flutter_controller_;

  // Dart's handle on the window. Also the way a theme change is pushed back.
  std::unique_ptr<flutter::MethodChannel<flutter::EncodableValue>>
      window_channel_;

  // Which shape the window is currently in. Dart owns this; this only
  // remembers it so a `setPanelHeight` arriving late cannot resize app mode.
  bool is_app_mode_ = false;

  // The last panel height Dart reported, in logical pixels. Remembered because
  // the morph interpolates *from* the command bar's frame, and the bar's height
  // is whatever the reply currently in it laid out to.
  double panel_height_ = 92;
};

#endif  // RUNNER_FLUTTER_WINDOW_H_
