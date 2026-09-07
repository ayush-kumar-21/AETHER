// Package dispatch carries out one action against the real machine.
//
// Ported from aether/actor.py. Everything that physically happens to the user's
// desktop happens here: clicks, keystrokes, launches, and the one action that
// does not go through the desktop at all — a shell command.
//
// Every entry point reports what it did as a sentence rather than as an error
// value, because the caller is a model-driven loop and that sentence goes back
// into the next prompt. [Failed] is how a *caller* tests the same string, and
// it lives beside the strings themselves so the two cannot drift apart.
package dispatch

import (
	"fmt"
	"log"
	"strings"
	"sync/atomic"
	"time"

	"github.com/azuredrive/aether/backend/config"
	"github.com/azuredrive/aether/backend/sys"
)

// Prompt blocks describing exactly what this dispatcher can do on this
// platform.
//
// Generated from the dispatcher's own capability rather than written by hand.
// A key the prompt offers but the dispatcher cannot press fails at runtime; a
// key the dispatcher supports but the prompt omits is a shortcut the model
// never tries. One source, so neither can happen.
var HotkeyReference = config.HotkeyReference(sys.AvailableKeys())

// LaunchReference is a function, not a var: sys.CanLaunchNatively reflects
// whether the sidecar is up, and the sidecar starts partway through main(),
// after package vars are already initialised. A var here would freeze at
// whatever CanLaunchNatively said before the sidecar ever started.
func LaunchReference() string {
	return config.LaunchReference(sys.CanLaunchNatively())
}

// MaxWait is the longest a single wait step may pause for.
//
// A model asked for a delay in seconds will occasionally answer in
// milliseconds ("wait 2000"), and an uninterruptible 33-minute sleep is
// indistinguishable from a hang.
const MaxWait = 30 * time.Second

// KillSwitch is the shared abort flag.
//
// One flag for the whole process, set by the global hotkey and cleared at the
// start of each task, exactly as the Python original's threading.Event was. It
// is checked between steps *and* inside the long-running ones — a click glides
// for 300 ms and a shell command can run for two minutes, and an emergency stop
// that only takes effect between actions is not much of an emergency stop.
type KillSwitch struct{ fired atomic.Bool }

func (k *KillSwitch) Set()        { k.fired.Store(true) }
func (k *KillSwitch) Clear()      { k.fired.Store(false) }
func (k *KillSwitch) Fired() bool { return k.fired.Load() }

// failurePrefixes begin every summary reported for an action that did not
// happen.
//
// Kept beside the strings themselves: a caller sniffing for these from another
// package would silently start treating failures as successes the day one is
// reworded. "Refused" belongs here for exactly that reason — shell's
// confirmation gate (dispatch/shell.go) returns "Refused: ..." for a command
// that arrived without a real confirmation behind it, and without this a
// caller checking Failed() cannot tell a refusal from a command that actually
// ran, which is the one distinction that matters most for a shell step.
var failurePrefixes = []string{"Action failed", "Unsupported action", "Action aborted", "Refused"}

// Failed reports whether a Do summary describes an action that did not happen.
func Failed(result string) bool {
	for _, p := range failurePrefixes {
		if strings.HasPrefix(result, p) {
			return true
		}
	}
	return false
}

// Dispatcher executes physical OS actions under a kill switch.
type Dispatcher struct {
	kill *KillSwitch
}

// New returns a dispatcher sharing kill.
func New(kill *KillSwitch) *Dispatcher { return &Dispatcher{kill: kill} }

// Kill exposes the shared switch, so the worker can clear it per task and the
// hotkey listener can set it.
func (d *Dispatcher) Kill() *KillSwitch { return d.kill }

// StartKillListener registers the global emergency-stop hotkey.
//
// Returns false when the OS will not deliver key events to this process, so no
// hotkey could ever fire; the caller should say so rather than implying a
// working kill switch.
func (d *Dispatcher) StartKillListener() bool {
	ok := sys.StartKillSwitch(config.KillHotkey, func() {
		log.Printf("[aether] KILL SWITCH ACTIVATED via %s", config.KillHotkey)
		d.kill.Set()
	})
	if !ok {
		log.Printf("[aether] input monitoring is not permitted, so the global "+
			"kill-switch hotkey (%s) cannot fire. Grant access under System "+
			"Settings › Privacy & Security › Accessibility to enable it. Escape "+
			"in the command bar still cancels a running task.", config.KillHotkey)
	}
	return ok
}

// StopKillListener tears the listener down.
func (d *Dispatcher) StopKillListener() { sys.StopKillSwitch() }

// Do executes one action and returns a summary of what happened.
//
// Never returns an error: a bad action reports, it does not crash the agent.
// The caller is an automation loop whose only obligation is to keep going or to
// stop cleanly, and neither is served by an exception from four frames down.
func (d *Dispatcher) Do(action Action) string {
	if d.kill.Fired() {
		return "Action aborted: kill switch active."
	}

	switch action.Kind() {
	case "click":
		return d.click(action)
	case "type":
		return d.typeText(action)
	case "hotkey":
		return d.hotkey(action)
	case "scroll":
		return d.scroll(action)
	case "wait":
		return d.wait(action)
	case "shell":
		return d.shell(action)
	case "launch":
		return d.launch(action)
	case "open_url":
		return d.openURL(action)
	case "search":
		return "Triggered internet search."
	case "done":
		return "Goal reached."
	case "respond":
		return "Responded to user."
	default:
		kind := action.Kind()
		if kind == "" {
			kind = "unknown"
		}
		log.Printf("[aether] unsupported action requested: %s", kind)
		return "Unsupported action: " + kind
	}
}

// ---------------------------------------------------------------------------
// Deterministic launching
//
// These two exist so that neither the planner nor a model ever has to spell
// "open an app" as a Spotlight dance. They resolve through LaunchServices, they
// verify the result, and they report a failure the next step can act on.
// ---------------------------------------------------------------------------

func (d *Dispatcher) launch(a Action) string {
	name := a.Str("app", "text")
	if name == "" {
		return "Failed to launch: no application name was given."
	}
	if !sys.CanLaunchNatively() {
		return fmt.Sprintf("Action failed: could not open %s — native app "+
			"launching is macOS-only (this is %s).", name, config.Platform)
	}
	ok, detail := sys.Launch(name)
	if !ok {
		// "Action failed" so [Failed] catches it: a plan whose first step did
		// not open the app must not go on to type into what is still in front.
		return fmt.Sprintf("Action failed: could not open %s — %s.", name, detail)
	}
	return fmt.Sprintf("Opened %s; it is now frontmost.", name)
}

func (d *Dispatcher) openURL(a Action) string {
	url := a.Str("url", "text")
	if url == "" {
		return "Failed to open URL: no address was given."
	}
	if !sys.CanLaunchNatively() {
		return fmt.Sprintf("Action failed: could not open %s — native URL "+
			"opening is macOS-only (this is %s).", url, config.Platform)
	}

	// A bare "github.com" is what a model usually produces, and LaunchServices
	// treats a schemeless string as a file path rather than a web address.
	if !strings.HasPrefix(url, "http://") && !strings.HasPrefix(url, "https://") &&
		!strings.HasPrefix(url, "file://") {
		url = "https://" + strings.TrimLeft(url, "/")
	}

	ok, detail := sys.OpenURL(url, a.Str("app"))
	if !ok {
		return fmt.Sprintf("Action failed: could not open %s — %s.", url, detail)
	}
	return "Opened " + url + "."
}

// ---------------------------------------------------------------------------
// Timing
// ---------------------------------------------------------------------------

// wait pauses in slices, so the kill switch is honoured while waiting.
func (d *Dispatcher) wait(a Action) string {
	seconds, ok := a.Float("seconds")
	if !ok {
		if seconds, ok = a.Float("text"); !ok {
			// A planner step is free to phrase the delay as text ("a moment").
			seconds = 1.0
		}
	}
	duration := time.Duration(seconds * float64(time.Second))
	if duration < 0 {
		duration = 0
	}
	if duration > MaxWait {
		duration = MaxWait
	}

	deadline := time.Now().Add(duration)
	for {
		remaining := time.Until(deadline)
		if remaining <= 0 {
			break
		}
		if d.kill.Fired() {
			return "Wait aborted: kill switch active."
		}
		if remaining > 100*time.Millisecond {
			remaining = 100 * time.Millisecond
		}
		time.Sleep(remaining)
	}
	return fmt.Sprintf("Waited %gs.", duration.Seconds())
}

// ---------------------------------------------------------------------------
// Input
// ---------------------------------------------------------------------------

// glideSteps and glideDuration animate the cursor toward its target.
//
// Cosmetic on the face of it, but not only: a few applications only reveal
// hover state on a real movement, and an instantaneous jump has been enough to
// make a menu not open.
const (
	glideSteps    = 20
	glideDuration = 300 * time.Millisecond
)

func (d *Dispatcher) click(a Action) string {
	x, okX := a.Int("x")
	y, okY := a.Int("y")
	if !okX || !okY {
		return "Failed to click: missing or non-numeric x/y coordinates."
	}

	startX, startY := float64(x), float64(y)
	if px, py, ok := sys.CursorPosition(); ok {
		startX, startY = px, py
	}

	for i := 1; i <= glideSteps; i++ {
		if d.kill.Fired() {
			// Abandoning the glide but clicking anyway is the worst of both:
			// the kill switch fired, and the button still got pressed — from
			// wherever the cursor happened to have reached.
			return "Click aborted: kill switch active."
		}
		t := float64(i) / glideSteps
		// Ease-out cubic, for a natural deceleration.
		eased := 1 - (1-t)*(1-t)*(1-t)
		sys.MoveCursor(startX+(float64(x)-startX)*eased, startY+(float64(y)-startY)*eased)
		time.Sleep(glideDuration / glideSteps)
	}

	button := 0
	if strings.EqualFold(a.Str("button"), "right") {
		button = 1
	}
	sys.Click(float64(x), float64(y), button, 1)
	if button == 1 {
		return fmt.Sprintf("Right-clicked at (%d, %d).", x, y)
	}
	return fmt.Sprintf("Clicked at (%d, %d).", x, y)
}

func (d *Dispatcher) typeText(a Action) string {
	text := a.Str("text")
	if text == "" {
		return "Failed to type: missing text."
	}
	if d.kill.Fired() {
		return "Action aborted: kill switch active before typing began."
	}
	// Typed as one Unicode post rather than a character at a time. The Python
	// version slept 10 ms per character so it could poll the kill switch
	// between them, which made a 200-character URL take two seconds and could
	// still leave half of it in the address bar. One post is atomic: it either
	// happened or it did not.
	sys.TypeText(text)
	return fmt.Sprintf("Typed text: '%s'.", text)
}

func (d *Dispatcher) hotkey(a Action) string {
	text := a.Str("text")
	if text == "" {
		return "Failed to trigger hotkey: missing text string."
	}
	if err := sys.Hotkey(text); err != nil {
		return fmt.Sprintf("Failed to trigger hotkey '%s': %v.", text, err)
	}
	return "Triggered hotkey: " + text
}

func (d *Dispatcher) scroll(a Action) string {
	x, okX := a.Int("x")
	y, okY := a.Int("y")

	// The scroll distance is its own field. Reading it from "y" — as an early
	// version did — meant a scroll at y=700 scrolled 700 clicks up the page.
	delta, ok := a.Int("delta")
	if !ok {
		// Models tend to express direction in the text field instead.
		if strings.HasPrefix(strings.ToLower(a.Str("text")), "up") {
			delta = 3
		} else {
			delta = -3
		}
	}

	if okX && okY {
		sys.MoveCursor(float64(x), float64(y))
		time.Sleep(100 * time.Millisecond)
	}
	// Scaled to pixels: the event is created in pixel units, where a bare 3 is
	// three pixels and imperceptible rather than three notches of a wheel.
	sys.Scroll(0, delta*10)

	if okX && okY {
		return fmt.Sprintf("Scrolled at (%d, %d) by %d.", x, y, delta)
	}
	return fmt.Sprintf("Scrolled by %d.", delta)
}
