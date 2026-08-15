#include "flutter_window.h"

#include <dwmapi.h>
#include <flutter/standard_method_codec.h>
#include <flutter_windows.h>

#include <cwchar>
#include <optional>
#include <string>
#include <variant>

#include "flutter/generated_plugin_registrant.h"

namespace {

// The panel's geometry, in logical pixels.
//
// The same four numbers appear in `macos/Runner/MainFlutterWindow.swift` and
// `linux/runner/my_application.cc`. Three copies rather than one, because there
// is no build step that could hand a constant from Dart to Swift, C++ and C —
// they are checked against each other by hand, and by the panel looking wrong
// the moment one drifts.
constexpr double kWindowWidth = 720;    // matches CommandBar.WINDOW_WIDTH
constexpr double kShadowMargin = 38;    // matches kShadowMargin in panel.dart
constexpr double kVerticalAnchor = 0.22;
constexpr double kAppPanelWidth = 880;
constexpr double kAppPanelHeight = 640;

// The height the window holds until Dart has laid the bar out and reported one.
constexpr double kInitialPanelHeight = 92;

// Registry key for the app theme preference. A value of 0 means dark.
constexpr const wchar_t kThemeRegKey[] =
    L"Software\\Microsoft\\Windows\\CurrentVersion\\Themes\\Personalize";
constexpr const wchar_t kThemeRegValue[] = L"AppsUseLightTheme";

// Which `Scheme` Dart should paint with. The macOS shell asks AppKit for the
// effective appearance; Windows keeps it in the registry.
bool IsDarkAppearance() {
  DWORD light_mode = 1;
  DWORD size = sizeof(light_mode);
  LSTATUS result =
      RegGetValue(HKEY_CURRENT_USER, kThemeRegKey, kThemeRegValue,
                  RRF_RT_REG_DWORD, nullptr, &light_mode, &size);
  // A missing key is a Windows old enough to predate app themes: light.
  if (result != ERROR_SUCCESS) {
    return false;
  }
  return light_mode == 0;
}

// Reads one argument out of a method call, or nullptr if it is absent or of
// another type. Dart sends `setPanelHeight` a double and `setMode` a string.
template <typename T>
const T* ArgumentOf(const flutter::MethodCall<flutter::EncodableValue>& call,
                    const char* name) {
  const auto* arguments = std::get_if<flutter::EncodableMap>(call.arguments());
  if (arguments == nullptr) {
    return nullptr;
  }
  auto it = arguments->find(flutter::EncodableValue(name));
  if (it == arguments->end()) {
    return nullptr;
  }
  return std::get_if<T>(&it->second);
}

}  // namespace

FlutterWindow::FlutterWindow(const flutter::DartProject& project)
    : project_(project) {}

FlutterWindow::~FlutterWindow() {}

bool FlutterWindow::OnCreate() {
  if (!Win32Window::OnCreate()) {
    return false;
  }

  RECT frame = GetClientArea();

  // The size here must match the window dimensions to avoid unnecessary surface
  // creation / destruction in the startup path.
  flutter_controller_ = std::make_unique<flutter::FlutterViewController>(
      frame.right - frame.left, frame.bottom - frame.top, project_);
  // Ensure that basic setup of the controller was successful.
  if (!flutter_controller_->engine() || !flutter_controller_->view()) {
    return false;
  }
  RegisterPlugins(flutter_controller_->engine());
  RegisterWindowChannel();
  SetChildContent(flutter_controller_->view()->GetNativeWindow());
  ConfigureChrome();

  flutter_controller_->engine()->SetNextFrameCallback([&]() {
    this->Show();
  });

  // Flutter can complete the first frame before the "show window" callback is
  // registered. The following call ensures a frame is pending to ensure the
  // window is shown. It is a no-op if the first frame hasn't completed yet.
  flutter_controller_->ForceRedraw();

  return true;
}

void FlutterWindow::OnDestroy() {
  // Before the controller: the channel borrows the engine's messenger, and
  // outliving it is a use-after-free on the way out.
  window_channel_ = nullptr;
  if (flutter_controller_) {
    flutter_controller_ = nullptr;
  }

  Win32Window::OnDestroy();
}

LRESULT
FlutterWindow::MessageHandler(HWND hwnd, UINT const message,
                              WPARAM const wparam,
                              LPARAM const lparam) noexcept {
  // Give Flutter, including plugins, an opportunity to handle window messages.
  if (flutter_controller_) {
    std::optional<LRESULT> result =
        flutter_controller_->HandleTopLevelWindowProc(hwnd, message, wparam,
                                                      lparam);
    if (result) {
      return *result;
    }
  }

  switch (message) {
    case WM_FONTCHANGE:
      flutter_controller_->engine()->ReloadSystemFonts();
      break;

    case WM_SETTINGCHANGE:
      // A theme switch arrives as a settings broadcast naming the colour set.
      // Pushed rather than polled, so a mid-session switch repaints the panel
      // immediately — the same contract as the Swift shell's appearance
      // observer.
      if (window_channel_ && lparam != 0 &&
          wcscmp(reinterpret_cast<const wchar_t*>(lparam),
                 L"ImmersiveColorSet") == 0) {
        window_channel_->InvokeMethod(
            "appearanceChanged",
            std::make_unique<flutter::EncodableValue>(flutter::EncodableMap{
                {flutter::EncodableValue("dark"),
                 flutter::EncodableValue(IsDarkAppearance())},
            }));
      }
      break;
  }

  return Win32Window::MessageHandler(hwnd, message, wparam, lparam);
}

// MARK: - Dart channel

void FlutterWindow::RegisterWindowChannel() {
  window_channel_ =
      std::make_unique<flutter::MethodChannel<flutter::EncodableValue>>(
          flutter_controller_->engine()->messenger(), "aether/window",
          &flutter::StandardMethodCodec::GetInstance());

  window_channel_->SetMethodCallHandler(
      [this](const flutter::MethodCall<flutter::EncodableValue>& call,
             std::unique_ptr<flutter::MethodResult<flutter::EncodableValue>>
                 result) {
        const std::string& method = call.method_name();

        if (method == "setPanelHeight") {
          // Ignored in app mode: that panel is a fixed size, and the command
          // bar is still laid out behind it, so its settling height spring
          // would otherwise shrink the window under the card grid. Dart gates
          // this too — belt and braces, because the failure is silent and looks
          // like a layout bug rather than a race.
          const double* height = ArgumentOf<double>(call, "height");
          if (!is_app_mode_ && height != nullptr) {
            Resize(*height);
          }
          result->Success();

        } else if (method == "setMode") {
          const std::string* mode = ArgumentOf<std::string>(call, "mode");
          SetAppMode(mode != nullptr && *mode == "app");
          result->Success();

        } else if (method == "setMorph") {
          const double* t = ArgumentOf<double>(call, "t");
          if (t != nullptr) {
            ApplyMorph(*t);
          }
          result->Success();

        } else if (method == "show") {
          ShowWindow(GetHandle(), SW_SHOW);
          SetForegroundWindow(GetHandle());
          result->Success();

        } else if (method == "hide") {
          // Automation hides the bar so it stays out of its own screenshots.
          // `SW_HIDE` only unmaps the window and the message loop keeps
          // running, so unlike AppKit there is nothing here that could mistake
          // a hidden bar for a closed app — see `macos/Runner/AppDelegate.swift`
          // for the version of this that had to be told.
          ShowWindow(GetHandle(), SW_HIDE);
          result->Success();

        } else if (method == "isDarkAppearance") {
          result->Success(flutter::EncodableValue(IsDarkAppearance()));

        } else {
          result->NotImplemented();
        }
      });
}

// MARK: - Chrome

void FlutterWindow::ConfigureChrome() {
  HWND handle = GetHandle();
  if (handle == nullptr) {
    return;
  }

  // Borderless. The panel's surface, its rounded corners and its drop shadow
  // are all painted by Dart, so every pixel of system chrome is one too many.
  SetWindowLongPtr(handle, GWL_STYLE, WS_POPUP);
  // No taskbar button and no Alt-Tab entry: the bar is summoned over your work
  // rather than switched to, which is also why it starts topmost.
  SetWindowLongPtr(handle, GWL_EXSTYLE, WS_EX_TOOLWINDOW | WS_EX_TOPMOST);
  SetWindowPos(handle, HWND_TOPMOST, 0, 0, 0, 0,
               SWP_NOMOVE | SWP_NOSIZE | SWP_NOACTIVATE | SWP_FRAMECHANGED);

  // Per-pixel alpha. An empty blur region hands the whole client area to the
  // compositor without actually blurring anything, which is the supported way
  // to get a transparent Flutter surface here. Without it the Dart-painted
  // shadow falls on an opaque rectangle instead of on the desktop.
  HRGN region = CreateRectRgn(0, 0, -1, -1);
  DWM_BLURBEHIND blur = {};
  blur.dwFlags = DWM_BB_ENABLE | DWM_BB_BLURREGION;
  blur.fEnable = TRUE;
  blur.hRgnBlur = region;
  DwmEnableBlurBehindWindow(handle, &blur);
  DeleteObject(region);

  // A sensible starting size; Dart calls `setPanelHeight` with the real one as
  // soon as it has laid out.
  Resize(kInitialPanelHeight);
}

// MARK: - Geometry

double FlutterWindow::ScaleFactor() {
  HWND handle = GetHandle();
  if (handle == nullptr) {
    return 1.0;
  }
  HMONITOR monitor = MonitorFromWindow(handle, MONITOR_DEFAULTTONEAREST);
  return FlutterDesktopGetDpiForMonitor(monitor) / 96.0;
}

RECT FlutterWindow::WorkArea() {
  MONITORINFO info = {};
  info.cbSize = sizeof(info);
  HMONITOR monitor = MonitorFromWindow(GetHandle(), MONITOR_DEFAULTTONEAREST);
  if (monitor != nullptr && GetMonitorInfo(monitor, &info)) {
    return info.rcWork;
  }
  // No monitor info is not a reason to leave the window where it was; the
  // primary screen's full bounds put the bar somewhere visible.
  RECT full = {0, 0, GetSystemMetrics(SM_CXSCREEN),
               GetSystemMetrics(SM_CYSCREEN)};
  return full;
}

RECT FlutterWindow::FloatingRect(double panel_height) {
  const double scale = ScaleFactor();
  const RECT work = WorkArea();

  const int width = static_cast<int>(kWindowWidth * scale);
  const int height =
      static_cast<int>((panel_height + kShadowMargin * 2) * scale);

  const int x = work.left + ((work.right - work.left) - width) / 2;
  // The panel's top edge is anchored a fixed fraction down the screen, and the
  // window starts one shadow margin above that. Win32's origin is top-left, so
  // this reads straight down; the AppKit version has to flip it.
  const int y =
      work.top +
      static_cast<int>((work.bottom - work.top) * kVerticalAnchor -
                       kShadowMargin * scale);

  RECT rect = {x, y, x + width, y + height};
  return rect;
}

RECT FlutterWindow::AppRect() {
  const double scale = ScaleFactor();
  const RECT work = WorkArea();
  const int width =
      static_cast<int>((kAppPanelWidth + kShadowMargin * 2) * scale);
  const int height =
      static_cast<int>((kAppPanelHeight + kShadowMargin * 2) * scale);

  const int x = work.left + ((work.right - work.left) - width) / 2;
  const int y = work.top + ((work.bottom - work.top) - height) / 2;
  RECT rect = {x, y, x + width, y + height};
  return rect;
}

void FlutterWindow::Resize(double panel_height) {
  panel_height_ = panel_height;
  Apply(FloatingRect(panel_height));
}

// `t` is deliberately not clamped. The spring in `app_shell.dart` carries past
// its target and comes back, and extrapolating the rectangle past the panel is
// exactly what turns that overshoot into a visible bounce.
//
// Interpolating the whole rectangle rather than a width and a height is what
// lets the two shapes anchor differently: the bar hangs from a fixed fraction
// down the screen and the panel is centred, and no single size expresses
// travelling between those two rules.
void FlutterWindow::ApplyMorph(double t) {
  const RECT from = FloatingRect(panel_height_);
  const RECT to = AppRect();

  auto lerp = [t](LONG a, LONG b) {
    return static_cast<LONG>(a + (b - a) * t);
  };
  RECT rect = {lerp(from.left, to.left), lerp(from.top, to.top),
               lerp(from.right, to.right), lerp(from.bottom, to.bottom)};
  Apply(rect);
}

void FlutterWindow::Apply(const RECT& rect) {
  SetWindowPos(GetHandle(), nullptr, rect.left, rect.top,
               rect.right - rect.left, rect.bottom - rect.top,
               SWP_NOZORDER | SWP_NOACTIVATE);
}

// Note which shape the window is becoming, and re-level it for that shape.
//
// The geometry is deliberately not set here: Dart drives it frame by frame
// through `setMorph` immediately after this call, and snapping to the
// destination first would put the window there before the animation meant to
// carry it had drawn anything.
void FlutterWindow::SetAppMode(bool enabled) {
  is_app_mode_ = enabled;
  // The z-order changes with the shape, and changes at once rather than over
  // the morph. Floating mode is summoned over whatever you were doing and has
  // to stay on top of it; app mode is a place you go, and an 880x640 panel
  // pinned above every other window is a nuisance rather than a convenience.
  SetAlwaysOnTop(!enabled);
}

void FlutterWindow::SetAlwaysOnTop(bool on_top) {
  SetWindowPos(GetHandle(), on_top ? HWND_TOPMOST : HWND_NOTOPMOST, 0, 0, 0, 0,
               SWP_NOMOVE | SWP_NOSIZE | SWP_NOACTIVATE);
}
