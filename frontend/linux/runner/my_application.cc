#include "my_application.h"

#include <flutter_linux/flutter_linux.h>
#ifdef GDK_WINDOWING_X11
#include <gdk/gdkx.h>
#endif

#include "flutter/generated_plugin_registrant.h"

// Aether's window, in either of the two shapes it takes.
//
// The GTK counterpart of `macos/Runner/MainFlutterWindow.swift`, which is the
// reference implementation — the geometry, the mode switch and the method names
// are all mirrored from it, because Dart drives all three platforms through one
// `aether/window` channel and cannot tell them apart.
//
// * **Floating** — the command bar: undecorated, transparent, kept above other
//   windows, anchored near the top of the screen.
// * **App** — the skills panel: the same undecorated window grown to a fixed
//   size and centred, and no longer kept above, because it is something you
//   switch *into* rather than summon over your work.

namespace {

// The panel's geometry, in logical pixels.
//
// The same four numbers appear in `macos/Runner/MainFlutterWindow.swift` and
// `windows/runner/flutter_window.cpp`. Three copies rather than one, because
// there is no build step that could hand a constant from Dart to Swift, C++ and
// C — they are checked against each other by hand, and by the panel looking
// wrong the moment one drifts.
//
// GTK positions and sizes windows in logical pixels already, so unlike the
// Win32 shell nothing here needs scaling by the display's ratio.
constexpr double kWindowWidth = 720;    // matches CommandBar.WINDOW_WIDTH
constexpr double kShadowMargin = 38;    // matches kShadowMargin in panel.dart
constexpr double kVerticalAnchor = 0.22;
constexpr double kAppPanelWidth = 880;
constexpr double kAppPanelHeight = 640;

// The height the window holds until Dart has laid the bar out and reported one.
constexpr double kInitialPanelHeight = 92;

}  // namespace

struct _MyApplication {
  GtkApplication parent_instance;
  char** dart_entrypoint_arguments;

  // Borrowed; owned by the GtkApplication.
  GtkWindow* window;

  // Dart's handle on the window. Also the way a theme change is pushed back.
  FlMethodChannel* window_channel;

  // Which shape the window is currently in. Dart owns this; this only
  // remembers it so a `setPanelHeight` arriving late cannot resize app mode.
  gboolean app_mode;

  // The last panel height Dart reported. Remembered because the morph
  // interpolates *from* the command bar's frame, and the bar's height is
  // whatever the reply currently in it laid out to.
  double panel_height;
};

G_DEFINE_TYPE(MyApplication, my_application, GTK_TYPE_APPLICATION)

// MARK: - Appearance

// Which `Scheme` Dart should paint with. The macOS shell asks AppKit for the
// effective appearance; GTK splits the same answer over two settings, and a
// desktop can express "dark" through either.
static gboolean is_dark_appearance() {
  GtkSettings* settings = gtk_settings_get_default();
  if (settings == nullptr) {
    return TRUE;
  }
  gboolean prefer_dark = FALSE;
  g_autofree gchar* theme_name = nullptr;
  g_object_get(settings, "gtk-application-prefer-dark-theme", &prefer_dark,
               "gtk-theme-name", &theme_name, nullptr);
  if (prefer_dark) {
    return TRUE;
  }
  // GNOME switches to dark by picking a differently named theme rather than by
  // setting the flag above, so the flag alone reports light on a dark desktop.
  return theme_name != nullptr && g_str_has_suffix(theme_name, "-dark");
}

// MARK: - Geometry

// The work area of the monitor the window is on, excluding panels and docks.
static void monitor_workarea(MyApplication* self, GdkRectangle* area) {
  // A sane default, in case there is no display to ask at all.
  area->x = 0;
  area->y = 0;
  area->width = 1920;
  area->height = 1080;

  GdkDisplay* display = gtk_widget_get_display(GTK_WIDGET(self->window));
  if (display == nullptr) {
    return;
  }
  GdkWindow* gdk_window = gtk_widget_get_window(GTK_WIDGET(self->window));
  GdkMonitor* monitor =
      gdk_window != nullptr
          ? gdk_display_get_monitor_at_window(display, gdk_window)
          : gdk_display_get_primary_monitor(display);
  // Wayland has no notion of a primary monitor, so that call returns null there
  // whenever the window is not yet realised.
  if (monitor == nullptr) {
    monitor = gdk_display_get_monitor(display, 0);
  }
  if (monitor != nullptr) {
    gdk_monitor_get_workarea(monitor, area);
  }
}

// Resize to fit a command bar of |panel_height|, keeping the top edge anchored.
//
// The bar grows downward as a reply arrives. Anchoring the top rather than the
// centre is what stops the whole window creeping up the screen every time a
// longer answer comes back.
//
// ponytail: `gtk_window_move` is a no-op under Wayland, which does not let a
// client place its own window — there the compositor decides where the bar
// lands and only the sizing below takes effect. The upgrade path is the
// wlr-layer-shell protocol, which is a dependency and a second code path; not
// worth it until someone is actually running this on Wayland.
static void floating_rect(MyApplication* self, double panel_height,
                          GdkRectangle* rect) {
  GdkRectangle work;
  monitor_workarea(self, &work);

  rect->width = static_cast<int>(kWindowWidth);
  rect->height = static_cast<int>(panel_height + kShadowMargin * 2);
  rect->x = work.x + (work.width - rect->width) / 2;
  // The panel's top edge is anchored a fixed fraction down the screen, and the
  // window starts one shadow margin above it. GDK's origin is top-left, so this
  // reads straight down; the AppKit version has to flip it.
  rect->y =
      work.y + static_cast<int>(work.height * kVerticalAnchor - kShadowMargin);
}

// The frame the skills panel occupies: a fixed size, centred.
static void app_rect(MyApplication* self, GdkRectangle* rect) {
  GdkRectangle work;
  monitor_workarea(self, &work);

  rect->width = static_cast<int>(kAppPanelWidth + kShadowMargin * 2);
  rect->height = static_cast<int>(kAppPanelHeight + kShadowMargin * 2);
  rect->x = work.x + (work.width - rect->width) / 2;
  rect->y = work.y + (work.height - rect->height) / 2;
}

static void apply_rect(MyApplication* self, const GdkRectangle* rect) {
  gtk_window_resize(self->window, rect->width, rect->height);
  gtk_window_move(self->window, rect->x, rect->y);
}

static void resize_panel(MyApplication* self, double panel_height) {
  self->panel_height = panel_height;
  GdkRectangle rect;
  floating_rect(self, panel_height, &rect);
  apply_rect(self, &rect);
}

// Place the window |t| of the way from the command bar to the skills panel.
//
// |t| is deliberately not clamped. The spring in `app_shell.dart` carries past
// its target and comes back, and extrapolating the rectangle past the panel is
// exactly what turns that overshoot into a visible bounce.
//
// Interpolating the whole rectangle rather than a width and a height is what
// lets the two shapes anchor differently: the bar hangs from a fixed fraction
// down the screen and the panel is centred, and no single size expresses
// travelling between those two rules.
static void apply_morph(MyApplication* self, double t) {
  GdkRectangle from;
  GdkRectangle to;
  floating_rect(self, self->panel_height, &from);
  app_rect(self, &to);

  GdkRectangle rect;
  rect.x = from.x + static_cast<int>((to.x - from.x) * t);
  rect.y = from.y + static_cast<int>((to.y - from.y) * t);
  rect.width = from.width + static_cast<int>((to.width - from.width) * t);
  rect.height = from.height + static_cast<int>((to.height - from.height) * t);
  apply_rect(self, &rect);
}

// Note which shape the window is becoming, and re-stack it for that shape.
//
// The geometry is deliberately not set here: Dart drives it frame by frame
// through `setMorph` immediately after this call, and snapping to the
// destination first would put the window there before the animation meant to
// carry it had drawn anything.
static void set_app_mode(MyApplication* self, gboolean enabled) {
  self->app_mode = enabled;
  // The stacking changes with the shape, and changes at once rather than over
  // the morph. Floating mode is summoned over whatever you were doing and has
  // to stay on top of it; app mode is a place you go, and an 880x640 panel
  // pinned above every other window is a nuisance rather than a convenience.
  gtk_window_set_keep_above(self->window, !enabled);
}

// MARK: - Dart channel

static void window_method_call_cb(FlMethodChannel* channel,
                                  FlMethodCall* method_call,
                                  gpointer user_data) {
  MyApplication* self = MY_APPLICATION(user_data);
  const gchar* method = fl_method_call_get_name(method_call);
  FlValue* args = fl_method_call_get_args(method_call);
  if (args != nullptr && fl_value_get_type(args) != FL_VALUE_TYPE_MAP) {
    args = nullptr;
  }

  g_autoptr(FlMethodResponse) response = nullptr;

  if (g_strcmp0(method, "setPanelHeight") == 0) {
    // Ignored in app mode: that panel is a fixed size, and the command bar is
    // still laid out behind it, so its settling height spring would otherwise
    // shrink the window under the card grid. Dart gates this too — belt and
    // braces, because the failure is silent and looks like a layout bug rather
    // than a race.
    FlValue* height =
        args != nullptr ? fl_value_lookup_string(args, "height") : nullptr;
    if (!self->app_mode && height != nullptr &&
        fl_value_get_type(height) == FL_VALUE_TYPE_FLOAT) {
      resize_panel(self, fl_value_get_float(height));
    }
    response = FL_METHOD_RESPONSE(fl_method_success_response_new(nullptr));

  } else if (g_strcmp0(method, "setMode") == 0) {
    FlValue* mode =
        args != nullptr ? fl_value_lookup_string(args, "mode") : nullptr;
    const gchar* name =
        mode != nullptr && fl_value_get_type(mode) == FL_VALUE_TYPE_STRING
            ? fl_value_get_string(mode)
            : "floating";
    set_app_mode(self, g_strcmp0(name, "app") == 0);
    response = FL_METHOD_RESPONSE(fl_method_success_response_new(nullptr));

  } else if (g_strcmp0(method, "setMorph") == 0) {
    FlValue* t = args != nullptr ? fl_value_lookup_string(args, "t") : nullptr;
    if (t != nullptr && fl_value_get_type(t) == FL_VALUE_TYPE_FLOAT) {
      apply_morph(self, fl_value_get_float(t));
    }
    response = FL_METHOD_RESPONSE(fl_method_success_response_new(nullptr));

  } else if (g_strcmp0(method, "show") == 0) {
    gtk_widget_show(GTK_WIDGET(self->window));
    gtk_window_present(self->window);
    response = FL_METHOD_RESPONSE(fl_method_success_response_new(nullptr));

  } else if (g_strcmp0(method, "hide") == 0) {
    // Automation hides the bar so it stays out of its own screenshots.
    // `gtk_widget_hide` only unmaps the window — it stays registered with the
    // GtkApplication, which is what keeps the process alive while it is off
    // screen. See `macos/Runner/AppDelegate.swift` for the platform where that
    // had to be said out loud.
    gtk_widget_hide(GTK_WIDGET(self->window));
    response = FL_METHOD_RESPONSE(fl_method_success_response_new(nullptr));

  } else if (g_strcmp0(method, "isDarkAppearance") == 0) {
    g_autoptr(FlValue) dark = fl_value_new_bool(is_dark_appearance());
    response = FL_METHOD_RESPONSE(fl_method_success_response_new(dark));

  } else {
    response = FL_METHOD_RESPONSE(fl_method_not_implemented_response_new());
  }

  g_autoptr(GError) error = nullptr;
  if (!fl_method_call_respond(method_call, response, &error)) {
    g_warning("Failed to respond to aether/window call: %s", error->message);
  }
}

// The system appearance decides which `Scheme` Dart paints with. Pushed rather
// than polled so a mid-session theme switch repaints immediately.
static void appearance_changed_cb(GtkSettings* settings, GParamSpec* pspec,
                                  gpointer user_data) {
  MyApplication* self = MY_APPLICATION(user_data);
  if (self->window_channel == nullptr) {
    return;
  }
  g_autoptr(FlValue) args = fl_value_new_map();
  fl_value_set_string_take(args, "dark", fl_value_new_bool(is_dark_appearance()));
  fl_method_channel_invoke_method(self->window_channel, "appearanceChanged",
                                  args, nullptr, nullptr, nullptr);
}

// MARK: - Chrome

static void configure_window_chrome(MyApplication* self) {
  GtkWidget* widget = GTK_WIDGET(self->window);

  // Undecorated. The panel's surface, its rounded corners and its drop shadow
  // are all painted by Dart, so every pixel of window manager chrome is one too
  // many — which is also why the template's header bar is gone entirely.
  gtk_window_set_decorated(self->window, FALSE);
  // Deliberately left resizable: `gtk_window_resize` is ignored on a window
  // marked non-resizable, and the bar's height is a function of the reply
  // currently in it. An undecorated window has no resize grip to offer the user
  // anyway, so nothing is lost by leaving the flag alone.
  gtk_window_set_keep_above(self->window, TRUE);
  gtk_window_set_skip_taskbar_hint(self->window, TRUE);
  gtk_window_set_skip_pager_hint(self->window, TRUE);
  // UTILITY rather than DOCK or POPUP_MENU: those two are the hints that tell a
  // window manager not to give the window keyboard focus, and the whole point
  // of the bar is that you type into it.
  gtk_window_set_type_hint(self->window, GDK_WINDOW_TYPE_HINT_UTILITY);

  // Per-pixel alpha, so the Dart-painted shadow falls on the desktop instead of
  // on an opaque rectangle. There is no RGBA visual without a compositing
  // window manager; the panel still works there, it just gets a black margin,
  // which beats refusing to start.
  GdkScreen* screen = gtk_widget_get_screen(widget);
  GdkVisual* visual = gdk_screen_get_rgba_visual(screen);
  if (visual != nullptr) {
    gtk_widget_set_visual(widget, visual);
  }
  gtk_widget_set_app_paintable(widget, TRUE);
}

// MARK: - Lifecycle

// Called when first Flutter frame received.
static void first_frame_cb(MyApplication* self, FlView* view) {
  gtk_widget_show(gtk_widget_get_toplevel(GTK_WIDGET(view)));
}

// Implements GApplication::activate.
static void my_application_activate(GApplication* application) {
  MyApplication* self = MY_APPLICATION(application);
  GtkWindow* window =
      GTK_WINDOW(gtk_application_window_new(GTK_APPLICATION(application)));
  self->window = window;

  gtk_window_set_title(window, "Aether");
  configure_window_chrome(self);

  g_autoptr(FlDartProject) project = fl_dart_project_new();
  fl_dart_project_set_dart_entrypoint_arguments(
      project, self->dart_entrypoint_arguments);

  FlView* view = fl_view_new(project);
  GdkRGBA background_color;
  // Transparent, not the template's black: the Flutter view paints the panel
  // edge to edge including its shadow, so it must be see-through where the
  // shadow fades out.
  gdk_rgba_parse(&background_color, "#00000000");
  fl_view_set_background_color(view, &background_color);
  gtk_widget_show(GTK_WIDGET(view));
  gtk_container_add(GTK_CONTAINER(window), GTK_WIDGET(view));

  g_autoptr(FlStandardMethodCodec) codec = fl_standard_method_codec_new();
  self->window_channel = fl_method_channel_new(
      fl_engine_get_binary_messenger(fl_view_get_engine(view)), "aether/window",
      FL_METHOD_CODEC(codec));
  fl_method_channel_set_method_call_handler(self->window_channel,
                                            window_method_call_cb, self,
                                            nullptr);

  GtkSettings* settings = gtk_settings_get_default();
  if (settings != nullptr) {
    g_signal_connect(settings, "notify::gtk-theme-name",
                     G_CALLBACK(appearance_changed_cb), self);
    g_signal_connect(settings, "notify::gtk-application-prefer-dark-theme",
                     G_CALLBACK(appearance_changed_cb), self);
  }

  // A sensible starting size; Dart calls `setPanelHeight` with the real one as
  // soon as it has laid out.
  resize_panel(self, kInitialPanelHeight);

  // Show the window when Flutter renders.
  // Requires the view to be realized so we can start rendering.
  g_signal_connect_swapped(view, "first-frame", G_CALLBACK(first_frame_cb),
                           self);
  gtk_widget_realize(GTK_WIDGET(view));

  fl_register_plugins(FL_PLUGIN_REGISTRY(view));

  gtk_widget_grab_focus(GTK_WIDGET(view));
}

// Implements GApplication::local_command_line.
static gboolean my_application_local_command_line(GApplication* application,
                                                  gchar*** arguments,
                                                  int* exit_status) {
  MyApplication* self = MY_APPLICATION(application);
  // Strip out the first argument as it is the binary name.
  self->dart_entrypoint_arguments = g_strdupv(*arguments + 1);

  g_autoptr(GError) error = nullptr;
  if (!g_application_register(application, nullptr, &error)) {
    g_warning("Failed to register: %s", error->message);
    *exit_status = 1;
    return TRUE;
  }

  g_application_activate(application);
  *exit_status = 0;

  return TRUE;
}

// Implements GApplication::startup.
static void my_application_startup(GApplication* application) {
  // MyApplication* self = MY_APPLICATION(object);

  // Perform any actions required at application startup.

  G_APPLICATION_CLASS(my_application_parent_class)->startup(application);
}

// Implements GApplication::shutdown.
static void my_application_shutdown(GApplication* application) {
  // MyApplication* self = MY_APPLICATION(object);

  // Perform any actions required at application shutdown.

  G_APPLICATION_CLASS(my_application_parent_class)->shutdown(application);
}

// Implements GObject::dispose.
static void my_application_dispose(GObject* object) {
  MyApplication* self = MY_APPLICATION(object);
  g_clear_pointer(&self->dart_entrypoint_arguments, g_strfreev);
  g_clear_object(&self->window_channel);
  G_OBJECT_CLASS(my_application_parent_class)->dispose(object);
}

static void my_application_class_init(MyApplicationClass* klass) {
  G_APPLICATION_CLASS(klass)->activate = my_application_activate;
  G_APPLICATION_CLASS(klass)->local_command_line =
      my_application_local_command_line;
  G_APPLICATION_CLASS(klass)->startup = my_application_startup;
  G_APPLICATION_CLASS(klass)->shutdown = my_application_shutdown;
  G_OBJECT_CLASS(klass)->dispose = my_application_dispose;
}

static void my_application_init(MyApplication* self) {}

MyApplication* my_application_new() {
  // Set the program name to the application ID, which helps various systems
  // like GTK and desktop environments map this running application to its
  // corresponding .desktop file. This ensures better integration by allowing
  // the application to be recognized beyond its binary name.
  g_set_prgname(APPLICATION_ID);

  return MY_APPLICATION(g_object_new(my_application_get_type(),
                                     "application-id", APPLICATION_ID, "flags",
                                     G_APPLICATION_NON_UNIQUE, nullptr));
}
