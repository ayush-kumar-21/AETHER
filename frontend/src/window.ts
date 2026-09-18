/// The window: the two shapes Aether takes, and the springs that move it.
///
/// The Flutter build put this in the native shell of each platform —
/// `MainFlutterWindow.swift`, `flutter_window.cpp`, `my_application.cc` — three
/// implementations of one behaviour, kept in step by hand. Tauri exposes the
/// same geometry from the document, so there is one copy of it now.
///
/// Two things here move the window every frame: the command bar's height
/// spring and the shell's mode morph. Each reshape is a round trip to the
/// platform that takes several frames of its own, so they share a single
/// coalescer — see [reshape]. Two independent ones would still put two calls in
/// flight at once, which is the thing being avoided.

import {
  LogicalPosition,
  LogicalSize,
  currentMonitor,
  getCurrentWindow,
  type Theme,
} from "@tauri-apps/api/window";

/// Matches `windowWidth` in the Swift shell it replaces: the panel's width,
/// shadow margin excluded.
const PANEL_WIDTH = 720;

/// Breathing room reserved around the panel for its drop shadow, on every side.
/// The shadow is painted in CSS rather than by the compositor, so the window
/// has to be bigger than the panel by this much or the shadow is clipped at the
/// window edge. `--shadow-margin` in `styles.css` must stay in step.
export const SHADOW_MARGIN = 38;

/// Fraction of the work area's height the floating panel's top edge sits at.
const VERTICAL_ANCHOR = 0.22;

/// App mode's fixed panel size, shadow margin excluded.
const APP_PANEL = { width: 880, height: 640 };

/// A starting height, replaced by the real one as soon as the bar has laid out.
const INITIAL_PANEL_HEIGHT = 92;

export type Mode = "floating" | "app";

interface Rect {
  x: number;
  y: number;
  width: number;
  height: number;
}

const win = getCurrentWindow();

/// On a phone the web view *is* the window: there is no frame to move.
///
/// Checked up front rather than by trying, because trying is fatal. tao's iOS
/// monitor handle may only be touched on the main thread, and every call from
/// here arrives on the IPC worker — so a single `currentMonitor()` aborts the
/// app during launch with "`MonitorHandle` methods can only be run on the main
/// thread on iOS". A guard that flips after the first failure never gets the
/// chance.
///
/// The user agent rather than the shell, because asking the shell is
/// asynchronous and the first layout happens before an answer could arrive.
/// Being wrong costs a window that does not resize, which on a phone is the
/// correct behaviour anyway.
const mobile = /iPhone|iPad|iPod|Android/i.test(navigator.userAgent);

/// True until a reshape is refused. False from the start where reshaping is not
/// a thing — mobile, and `npm run dev` in a browser with no shell at all.
let reshapeable = "__TAURI_INTERNALS__" in window && !mobile;

/// The last panel height reported, remembered because the morph interpolates
/// *from* the command bar's frame — and the bar's height is whatever the reply
/// currently in it laid out to, so the starting rectangle cannot be recomputed
/// without it.
let panelHeight = INITIAL_PANEL_HEIGHT;

// -- The work area ------------------------------------------------------------

/// Cached because it is read on every frame of both springs and changes only
/// when the user moves the window to another display, which is not something
/// that happens mid-animation.
let workArea: Rect | null = null;

/// The usable rectangle of the current display, in logical pixels.
///
/// `workArea` excludes the menu bar and the dock; `size`/`position` do not.
/// Preferring it matters for the floating shape, whose top edge is anchored a
/// fraction of the way down — measured from the top of the *screen* the bar
/// sits a menu bar's height too high.
async function area(): Promise<Rect> {
  if (workArea) return workArea;
  // Never ask on a phone. This is the call that aborts the app; see `mobile`.
  if (!reshapeable) return { x: 0, y: 0, width: 1440, height: 900 };
  const monitor = await currentMonitor();
  if (!monitor) {
    // No monitor to ask (headless, or a browser tab). A plausible rectangle
    // beats throwing: the springs still run and the layout can still be looked
    // at, the window just does not move.
    return { x: 0, y: 0, width: 1440, height: 900 };
  }
  const scale = monitor.scaleFactor || 1;
  const usable = monitor.workArea ?? {
    position: monitor.position,
    size: monitor.size,
  };
  workArea = {
    x: usable.position.x / scale,
    y: usable.position.y / scale,
    width: usable.size.width / scale,
    height: usable.size.height / scale,
  };
  return workArea;
}

/// Forget the cached work area.
///
/// ponytail: refreshed only on a mode switch, not on every display change. The
/// alternative is asking the platform for the monitor on every frame of both
/// springs, and the cost of being stale is that a window dragged to a second
/// screen anchors to the first one's geometry until the next switch. Hook this
/// to the window's `onMoved` if that stops being an acceptable trade.
function invalidateWorkArea(): void {
  workArea = null;
}

// -- The two shapes -----------------------------------------------------------

/// The frame the command bar occupies for a panel of `height`.
///
/// The bar grows downward as a reply arrives. Anchoring the top rather than the
/// centre is what stops the whole window creeping up the screen every time a
/// longer answer comes back.
function floatingFrame(a: Rect, height: number): Rect {
  const width = PANEL_WIDTH + SHADOW_MARGIN * 2;
  const total = height + SHADOW_MARGIN * 2;
  return {
    x: a.x + (a.width - width) / 2,
    y: a.y + a.height * VERTICAL_ANCHOR - SHADOW_MARGIN,
    width,
    height: total,
  };
}

/// The frame the skills panel occupies: a fixed size, centred.
function appFrame(a: Rect): Rect {
  const width = APP_PANEL.width + SHADOW_MARGIN * 2;
  const height = APP_PANEL.height + SHADOW_MARGIN * 2;
  return {
    x: a.x + (a.width - width) / 2,
    y: a.y + (a.height - height) / 2,
    width,
    height,
  };
}

// -- Moving the window --------------------------------------------------------

let inFlight = false;
let queued: Rect | null = null;

/// Ask the platform to move the window, never more than once at a time.
///
/// A call made while one is still in flight replaces whatever was waiting:
/// these all say "be this rectangle", so the newest is the only one that still
/// matters by the time the platform is free again. Superseding rather than
/// queueing is what keeps a settling spring from leaving a tail of reshapes the
/// window still has to work through after it has visually stopped.
function reshape(rect: Rect): void {
  if (!reshapeable) return;
  if (inFlight) {
    queued = rect;
    return;
  }
  inFlight = true;
  void Promise.all([
    win.setPosition(new LogicalPosition(Math.round(rect.x), Math.round(rect.y))),
    win.setSize(new LogicalSize(Math.round(rect.width), Math.round(rect.height))),
  ])
    .catch(() => {
      // No frame to move — a mobile web view, or a browser. Stop asking.
      reshapeable = false;
      queued = null;
    })
    .finally(() => {
      inFlight = false;
      const next = queued;
      if (next) {
        queued = null;
        reshape(next);
      }
    });
}

/// Resize to fit a command bar of `height`, keeping the top edge anchored.
export async function setPanelHeight(height: number): Promise<void> {
  panelHeight = height;
  reshape(floatingFrame(await area(), height));
}

/// Place the window `t` of the way from the command bar to the skills panel.
///
/// `t` is deliberately *not* clamped. The spring in `App.tsx` carries past its
/// target and comes back, and extrapolating the rectangle past the panel is
/// exactly what turns that overshoot into a visible bounce — clamp it here and
/// the spring is reduced to an ease-out with extra steps.
///
/// Interpolating the whole rectangle rather than a width and a height is what
/// lets the two shapes anchor differently: the bar hangs from a fixed fraction
/// down the screen and the panel is centred, and there is no single size that
/// expresses travelling between those two rules.
export async function setMorph(t: number): Promise<void> {
  const a = await area();
  const from = floatingFrame(a, panelHeight);
  const to = appFrame(a);
  reshape({
    x: from.x + (to.x - from.x) * t,
    y: from.y + (to.y - from.y) * t,
    width: from.width + (to.width - from.width) * t,
    height: from.height + (to.height - from.height) * t,
  });
}

/// Re-level the window for the shape it is becoming.
///
/// Floating mode is summoned over whatever you were doing and has to stay on
/// top of it; app mode is a place you go, and a 880x640 panel pinned above
/// every other window is a nuisance rather than a convenience. It changes at
/// once rather than over the morph: a panel sinking below other windows is not
/// something to animate.
///
/// The geometry is deliberately not set here — `setMorph` drives it frame by
/// frame immediately after, and snapping to the destination first would put the
/// window there before the animation meant to carry it had drawn anything.
/// Let the bar be summoned wherever you are.
///
/// Aether is a Spotlight-style bar: it is called up over whatever you were
/// doing, and "whatever you were doing" includes another desktop, or an app in
/// full screen. Without this the window belongs to the Space it was created on
/// and is simply absent everywhere else — which reads as the app having
/// crashed, not as a window-management nicety. The Swift shell this replaces
/// set `canJoinAllSpaces` and `fullScreenAuxiliary` for the same reason.
export function joinAllSpaces(): void {
  if (!reshapeable) return;
  void win.setVisibleOnAllWorkspaces(true).catch(() => {});
}

export function setMode(mode: Mode): void {
  // The one moment worth paying an IPC round trip to re-measure the display:
  // the window may have been dragged to another screen since the last switch,
  // and the morph is about to interpolate against that rectangle.
  invalidateWorkArea();
  if (!reshapeable) return;
  void win.setAlwaysOnTop(mode === "floating").catch(() => {});
}

/// Automation hides the bar so it stays out of its own screenshots.
export function hide(): void {
  if (!reshapeable) return;
  void win.hide().catch(() => {});
}

export function show(): void {
  if (!reshapeable) return;
  void win
    .show()
    .then(() => win.setFocus())
    .catch(() => {});
}

export function quit(): void {
  if (!reshapeable) return;
  void win.close().catch(() => {});
}

// -- Appearance ---------------------------------------------------------------

/// Follow the system appearance.
///
/// The Qt build this all descends from measured the luminance of a screenshot
/// of the desktop behind the window instead; there is no captured image to do
/// that with here, and the platform already knows the answer.
export async function watchTheme(apply: (dark: boolean) => void): Promise<void> {
  const fromMedia = () =>
    window.matchMedia("(prefers-color-scheme: light)").matches ? "light" : "dark";
  let theme: Theme | null = null;
  try {
    // Skipped on mobile for the same reason as the monitor: a window query
    // that has to be on the main thread is an abort, not an exception, so a
    // try/catch would not save it.
    if (!mobile) theme = await win.theme();
  } catch {
    // No shell. The media query is the same answer by another route.
  }
  apply((theme ?? fromMedia()) === "dark");
  try {
    if (mobile) throw new Error("watch the media query instead");
    await win.onThemeChanged(({ payload }) => apply(payload === "dark"));
  } catch {
    window
      .matchMedia("(prefers-color-scheme: dark)")
      .addEventListener("change", (e) => apply(e.matches));
  }
}

// -- Springs ------------------------------------------------------------------

export interface SpringSpec {
  mass: number;
  stiffness: number;
  damping: number;
}

/// The spring the window's height rides.
///
/// Underdamped on purpose — a critically damped spring is just a nicer curve,
/// and the overshoot is the entire point. Roughly one visible rebound before it
/// settles; more than that stops reading as water and starts reading as broken.
export const HEIGHT_SPRING: SpringSpec = { mass: 1, stiffness: 380, damping: 21 };

/// The spring the window rides between the two shapes.
///
/// Softer than [HEIGHT_SPRING], and deliberately: that one moves a reply's
/// worth of height, this one moves the window from 796x168 to 956x716. The same
/// damping ratio over four times the distance is an overshoot of a hundred-odd
/// pixels, which stops reading as weight and starts reading as a glitch. A
/// ratio near 0.7 — `damping / 2*sqrt(stiffness)` — is one soft rebound of a
/// few percent, which is what "calm" buys.
export const MORPH_SPRING: SpringSpec = { mass: 1, stiffness: 200, damping: 20 };

/// A value travelling to a target under a spring.
///
/// Integrated numerically rather than solved in closed form: the analytic
/// solution needs a different branch per damping ratio and has to be re-derived
/// every time the target moves mid-flight, which is the common case here.
/// Sub-stepped at 240Hz so a stiff spring stays stable across a dropped frame.
export class Spring {
  value: number;
  velocity = 0;
  private target: number;
  private frame = 0;
  private last = 0;

  constructor(
    private readonly spec: SpringSpec,
    value: number,
    private readonly onTick: (value: number) => void,
    private readonly onSettle?: () => void,
  ) {
    this.value = value;
    this.target = value;
  }

  get animating(): boolean {
    return this.frame !== 0;
  }

  /// Jump, with no animation and no velocity left over.
  jump(value: number): void {
    this.stop();
    this.value = value;
    this.target = value;
    this.velocity = 0;
    this.onTick(value);
  }

  /// Start (or redirect) the spring.
  ///
  /// A target changed mid-flight keeps the current velocity, so a mode flipped
  /// while the window is still moving turns around from where it got to instead
  /// of snapping back to an end it had already left.
  animateTo(target: number): void {
    this.target = target;
    if (this.frame !== 0) return;
    this.last = performance.now();
    this.frame = requestAnimationFrame(this.step);
  }

  stop(): void {
    if (this.frame !== 0) cancelAnimationFrame(this.frame);
    this.frame = 0;
  }

  private step = (now: number): void => {
    // Clamped: a backgrounded window resumes with a gap of seconds, and
    // integrating that in one go throws the spring across the screen.
    const elapsed = Math.min((now - this.last) / 1000, 1 / 20);
    this.last = now;

    const dt = 1 / 240;
    for (let t = 0; t < elapsed; t += dt) {
      const step = Math.min(dt, elapsed - t);
      const force =
        -this.spec.stiffness * (this.value - this.target) -
        this.spec.damping * this.velocity;
      this.velocity += (force / this.spec.mass) * step;
      this.value += this.velocity * step;
    }
    this.onTick(this.value);

    // Settled when it has both arrived and stopped. Checking only the position
    // would stop it at the top of its first overshoot, mid-flight.
    if (
      Math.abs(this.value - this.target) < 0.02 &&
      Math.abs(this.velocity) < 0.05
    ) {
      this.frame = 0;
      // The simulation stops *near* its endpoint, not on it. Pinning it means a
      // caller comparing against the target is doing an exact comparison rather
      // than one guarding an epsilon.
      this.value = this.target;
      this.velocity = 0;
      this.onTick(this.value);
      this.onSettle?.();
      return;
    }
    this.frame = requestAnimationFrame(this.step);
  };
}
