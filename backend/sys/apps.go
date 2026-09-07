package sys

import (
	"context"
	"errors"
	"log"
	"strings"
	"sync"
	"time"
	"unicode"

	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	"github.com/azuredrive/aether/backend/config"
	"github.com/azuredrive/aether/backend/sys/pb"
)

// Launching applications without simulating a human.
//
// `open -a` has a reputation for matching loosely. It does not: it wants the
// application's real name, and the two things a user is most likely to say —
// "chrome" and "vscode" — are both wrong by that standard. Every plan that
// began with one of them died on step one, with LaunchServices correctly
// reporting that no such application existed. That was the single biggest
// automation bug in the Python backend, and [ResolveApp] is the fix.
//
// The index itself, and the actual launch, now come from the Rust sidecar
// rather than a local glob and `open -a`; only the resolution logic below
// (Fold, ResolveIn, ResolveApp) stays in Go.

// aliases are spoken names no amount of substring matching will reach.
//
// Only the ones that genuinely need it. "chrome" already finds "Google Chrome"
// by being a substring of it, and every alias that is not needed is one more
// thing to keep true. These are different: "vscode" is not a substring of
// "visualstudiocode" — the space the user drops is the one place the two
// strings differ — and "code" *is* a substring of both "Xcode" and "Visual
// Studio Code", where the shorter match is the wrong one.
var aliases = map[string]string{
	"vscode":   "Visual Studio Code",
	"vs code":  "Visual Studio Code",
	"code":     "Visual Studio Code",
	"idea":     "IntelliJ IDEA",
	"intellij": "IntelliJ IDEA",
}

// CanLaunchNatively reports whether the deterministic launch path exists at
// all.
//
// Callers branch on this rather than on the platform string: launching now
// goes through the sidecar on all three platforms, so the only thing that
// actually gates it is whether the sidecar is up, not which OS this is. It
// also decides what the prompts advertise: offering a model a launch action
// the dispatcher cannot perform spends a step on something that was never
// going to land.
//
// A function rather than a var computed at package-init: the sidecar starts
// partway through main(), well after Go has finished initialising package
// vars, so a var here would freeze at "not available" forever.
func CanLaunchNatively() bool {
	sidecarMu.RLock()
	defer sidecarMu.RUnlock()
	return sidecar != nil
}

// LaunchTimeout is how long to wait for a launched app to reach the front.
//
// A running app comes forward in well under 100 ms; a cold Xcode can take ten
// seconds. One constant cannot serve both. It is sent to the sidecar on every
// call rather than held there, so timeout policy stays in Go.
const LaunchTimeout = 12 * time.Second

// Fold reduces a name to lowercase alphanumerics for comparison.
func Fold(name string) string {
	var b strings.Builder
	for _, r := range name {
		if unicode.IsLetter(r) || unicode.IsDigit(r) {
			b.WriteRune(unicode.ToLower(r))
		}
	}
	return b.String()
}

var (
	indexMu  sync.RWMutex
	appIndex map[string]string

	// pathMu/appPaths hold the opaque launch handle for each folded name,
	// alongside appIndex. Go never parses these; it only hands them back to
	// the sidecar so a launch does not have to resolve the name a second time.
	pathMu   sync.RWMutex
	appPaths map[string]string
)

var (
	sidecarMu sync.RWMutex
	sidecar   *Sidecar
)

// UseSidecar installs the running sidecar. Until it is called, the launch
// functions report that the OS layer is unavailable rather than falling back to
// a half-working path — a silent degradation here would look like an
// application that simply ignores instructions.
func UseSidecar(s *Sidecar) {
	sidecarMu.Lock()
	sidecar = s
	sidecarMu.Unlock()
}

func client() (pb.AppsClient, error) {
	sidecarMu.RLock()
	defer sidecarMu.RUnlock()
	if sidecar == nil {
		return nil, errors.New("the OS layer is not running")
	}
	return sidecar.Apps(), nil
}

// scanInstalled asks the sidecar for the index.
//
// The map is still folded-name to display-name, because ResolveIn and the
// tests that pin "code" to the editor rather than Xcode read it that way. Only
// the source of the entries changed.
func scanInstalled() map[string]string {
	apps, err := client()
	if err != nil {
		log.Printf("[aether] application index unavailable: %v", err)
		return map[string]string{}
	}
	ctx, cancel := context.WithTimeout(context.Background(), config.SidecarStartTimeout)
	defer cancel()

	list, err := apps.ListInstalled(ctx, &pb.Empty{})
	if err != nil {
		log.Printf("[aether] listing installed applications: %v", err)
		return map[string]string{}
	}

	found := make(map[string]string, len(list.GetApps()))
	launchPaths := make(map[string]string, len(list.GetApps()))
	for _, app := range list.GetApps() {
		key := Fold(app.GetDisplayName())
		if key == "" {
			continue
		}
		// First writer wins, matching the sidecar's own ordering.
		if _, seen := found[key]; seen {
			continue
		}
		found[key] = app.GetDisplayName()
		launchPaths[key] = app.GetLaunchPath()
	}

	pathMu.Lock()
	appPaths = launchPaths
	pathMu.Unlock()
	return found
}

// launchPathFor returns the opaque platform handle for a resolved name.
//
// Go never parses it — it is an .app bundle on macOS, a .desktop id on Linux
// and a shortcut path on Windows — it only hands it back to the sidecar so the
// launch does not have to resolve the name a second time.
func launchPathFor(displayName string) string {
	pathMu.RLock()
	defer pathMu.RUnlock()
	return appPaths[Fold(displayName)]
}

// InstalledApps returns the application index, scanned once and reused.
//
// An empty result is not cached: the sidecar may simply not be up yet (the
// startup race), and every desktop has at least one real application, so a
// scan that came back empty is treated as "not yet succeeded" rather than as
// the answer. That keeps a transient sidecar failure from permanently
// emptying the index for the rest of the process's life — the next caller
// retries instead of inheriting a poisoned cache.
func InstalledApps() map[string]string {
	indexMu.RLock()
	cached := appIndex
	indexMu.RUnlock()
	if len(cached) > 0 {
		return cached
	}
	fresh := scanInstalled()
	indexMu.Lock()
	appIndex = fresh
	indexMu.Unlock()
	return fresh
}

// RefreshApps rescans, for an application installed since startup.
func RefreshApps() {
	fresh := scanInstalled()
	indexMu.Lock()
	appIndex = fresh
	indexMu.Unlock()
}

// ResolveIn resolves against an explicit index.
//
// The entry point for tests, which must not depend on what happens to be
// installed on the machine running them.
func ResolveIn(index map[string]string, name string) (string, bool) {
	spoken := strings.ToLower(strings.TrimSpace(name))
	wanted := Fold(spoken)
	if wanted == "" {
		return "", false
	}

	if real, ok := index[wanted]; ok {
		return real, true
	}
	if target, ok := aliases[spoken]; ok {
		if real, ok := index[Fold(target)]; ok {
			return real, true
		}
	}

	// "chrome" inside "googlechrome". Shortest wins: it is the closest thing to
	// what was actually asked for rather than the first one encountered.
	// Iterating a map is randomly ordered, so ties must be broken explicitly or
	// this returns a different answer on different runs.
	best, found := "", false
	for folded, real := range index {
		if strings.Contains(folded, wanted) {
			if !found || len(real) < len(best) || (len(real) == len(best) && real < best) {
				best, found = real, true
			}
		}
	}
	if found {
		return best, true
	}

	// The other direction — the user said more than the app is called, as in
	// "visual studio code editor". Longest wins, accounting for most of it.
	for folded, real := range index {
		if folded != "" && strings.Contains(wanted, folded) {
			if !found || len(real) > len(best) || (len(real) == len(best) && real < best) {
				best, found = real, true
			}
		}
	}
	return best, found
}

// ResolveApp turns what the user said into what the application is called.
//
// The second return is false when nothing installed answers to it — which is
// itself useful: it is how the planner tells "open google and search for x"
// from an application it cannot find.
func ResolveApp(name string) (string, bool) {
	if real, ok := ResolveIn(InstalledApps(), name); ok {
		return real, true
	}
	// It may simply be newly installed, so rescan once before giving up.
	RefreshApps()
	return ResolveIn(InstalledApps(), name)
}

// FrontmostMatches reports whether name is the application in front.
//
// Substring in both directions: the user says "chrome" for "Google Chrome",
// and a process occasionally reports a suffix the user would never type.
func FrontmostMatches(name string) bool {
	front, wanted := Fold(FrontmostApp()), Fold(name)
	if front == "" || wanted == "" {
		return false
	}
	return strings.Contains(front, wanted) || strings.Contains(wanted, front)
}

// WaitUntilFrontmost blocks until name is frontmost, or timeout elapses.
//
// This is the post-condition for a launch: without it the next step types into
// whatever is still in front, which is the most common way a plan goes wrong
// after step one.
//
// One call rather than a poll loop — the deadline lives in the sidecar, which
// polls locally where a frontmost check costs fractions of a millisecond.
func WaitUntilFrontmost(name string, timeout time.Duration) bool {
	apps, err := client()
	if err != nil {
		return false
	}
	ctx, cancel := context.WithTimeout(context.Background(), timeout+2*time.Second)
	defer cancel()

	result, err := apps.WaitFrontmost(ctx, &pb.WaitRequest{
		FoldedName: Fold(name),
		TimeoutMs:  timeout.Milliseconds(),
	})
	if err != nil {
		return false
	}
	return result.GetMatched()
}

// Launch brings name to the front, starting it if necessary.
//
// The detail is a short phrase fit to put in front of the user or feed back to
// the model — "no application by that name" is actionable in a way a bare
// false is not.
func Launch(name string) (bool, string) {
	// Resolve first, and carry the real name through the launch *and* the
	// frontmost check: verifying "vscode" against a process reporting "Visual
	// Studio Code" would fail a launch that had in fact worked.
	target := name
	if real, ok := ResolveApp(name); ok {
		target = real
	}

	apps, err := client()
	if err != nil {
		return false, "the OS layer is not running"
	}

	// The wait runs server-side. Polled across the socket at the 15 ms interval
	// this used to use, it would be sixty-six round trips a second.
	ctx, cancel := context.WithTimeout(context.Background(), LaunchTimeout+2*time.Second)
	defer cancel()

	result, err := apps.Launch(ctx, &pb.LaunchRequest{
		LaunchPath:  launchPathFor(target),
		DisplayName: target,
		FoldedName:  Fold(target),
		WaitMs:      LaunchTimeout.Milliseconds(),
	})
	if err != nil {
		if status.Code(err) == codes.NotFound {
			return false, "no application by that name"
		}
		return false, err.Error()
	}
	return result.GetOk(), result.GetDetail()
}

// OpenURL opens url in the default browser, or in a named one.
//
// Replaces "launch a browser, press cmd+L, type, press enter" — five blind
// steps whose failure mode is a search query typed into a page rather than
// into the address bar.
func OpenURL(url, browser string) (bool, string) {
	apps, err := client()
	if err != nil {
		return false, "the OS layer is not running"
	}

	browserPath := ""
	if browser != "" {
		target := browser
		if real, ok := ResolveApp(browser); ok {
			target = real
		}
		browserPath = launchPathFor(target)
	}

	ctx, cancel := context.WithTimeout(context.Background(), LaunchTimeout+2*time.Second)
	defer cancel()

	result, err := apps.OpenURL(ctx, &pb.OpenURLRequest{
		Url:               url,
		BrowserLaunchPath: browserPath,
	})
	if err != nil {
		return false, err.Error()
	}
	return result.GetOk(), result.GetDetail()
}

// FrontmostApp returns the localized name of the frontmost application, or ""
// when there is none, or when the sidecar is unavailable.
//
// Empty is a real answer rather than only an error: during a Space switch, or
// while the login window is up, there genuinely is no frontmost application.
// Callers treat empty as "no match" instead of retrying, because a retry would
// spin the whole timeout waiting for a state that will not change on its own.
func FrontmostApp() string {
	apps, err := client()
	if err != nil {
		return ""
	}
	ctx, cancel := context.WithTimeout(context.Background(), config.SidecarStartTimeout)
	defer cancel()

	front, err := apps.Frontmost(ctx, &pb.Empty{})
	if err != nil {
		return ""
	}
	return front.GetDisplayName()
}

// Indirected for the timing test, and to keep that test honest about what it
// measures rather than reaching for the clock through a mock.
var nowFunc = time.Now

func millis(n int) time.Duration { return time.Duration(n) * time.Millisecond }
