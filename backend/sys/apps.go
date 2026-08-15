package sys

import (
	"fmt"
	"os/exec"
	"path/filepath"
	"runtime"
	"sort"
	"strings"
	"sync"
	"time"
	"unicode"
)

// Launching applications without simulating a human.
//
// `open -a` has a reputation for matching loosely. It does not: it wants the
// application's real name, and the two things a user is most likely to say —
// "chrome" and "vscode" — are both wrong by that standard. Every plan that
// began with one of them died on step one, with LaunchServices correctly
// reporting that no such application existed. That was the single biggest
// automation bug in the Python backend, and [ResolveApp] is the fix.

// appDirs is where LaunchServices keeps applications, in the order a name
// should win.
var appDirs = []string{
	"/Applications",
	"/Applications/Utilities",
	"/System/Applications",
	"/System/Applications/Utilities",
	// Finder lives here and nowhere else, and "open finder" is not exotic.
	"/System/Library/CoreServices",
}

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
// Callers branch on this rather than on the platform string, so a macOS box
// without `open` (it has never happened, but the check is one line) degrades to
// keystrokes instead of failing. It also decides what the prompts advertise:
// offering a model a launch action the dispatcher cannot perform spends a step
// on something that was never going to land.
var CanLaunchNatively = canLaunchNatively()

func canLaunchNatively() bool {
	if runtime.GOOS != "darwin" {
		return false
	}
	_, err := exec.LookPath("open")
	return err == nil
}

// LaunchTimeout is how long to wait for a launched app to reach the front.
//
// A running app comes forward in well under 100 ms; a cold Xcode can take ten
// seconds. One constant cannot serve both, which is why this is a deadline for
// polling rather than a sleep.
const LaunchTimeout = 12 * time.Second

// pollInterval is the gap between frontmost checks while waiting.
//
// The Python original used 250 ms, and had to: each check spawned `osascript`
// and cost ~143 ms, so polling faster would have spent more time asking than
// waiting. Natively a check is ~0.0003 ms, which inverts the tradeoff — this
// is now pure latency between an app being ready and the plan noticing. 15 ms
// is about one display frame.
const pollInterval = 15 * time.Millisecond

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
	indexOnce sync.Once
	indexMu   sync.RWMutex
	appIndex  map[string]string
)

func scanInstalled() map[string]string {
	found := make(map[string]string)
	for _, dir := range appDirs {
		entries, err := filepath.Glob(filepath.Join(dir, "*.app"))
		if err != nil {
			continue
		}
		sort.Strings(entries)
		for _, path := range entries {
			real := strings.TrimSuffix(filepath.Base(path), ".app")
			// First writer wins, so /Applications beats a later directory for a
			// name installed in both.
			if _, seen := found[Fold(real)]; !seen {
				found[Fold(real)] = real
			}
		}
	}
	return found
}

// InstalledApps returns the application index, scanned once and reused.
func InstalledApps() map[string]string {
	indexOnce.Do(func() {
		indexMu.Lock()
		appIndex = scanInstalled()
		indexMu.Unlock()
	})
	indexMu.RLock()
	defer indexMu.RUnlock()
	return appIndex
}

// RefreshApps rescans, for an application installed since startup.
func RefreshApps() {
	indexOnce.Do(func() {})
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
func WaitUntilFrontmost(name string, timeout time.Duration) bool {
	deadline := time.Now().Add(timeout)
	for time.Now().Before(deadline) {
		if FrontmostMatches(name) {
			return true
		}
		time.Sleep(pollInterval)
	}
	return FrontmostMatches(name)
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

	out, err := exec.Command("/usr/bin/open", "-a", target).CombinedOutput()
	if err != nil {
		reason := strings.TrimSpace(string(out))
		if reason == "" {
			reason = "no application by that name"
		}
		return false, reason
	}

	if WaitUntilFrontmost(target, LaunchTimeout) {
		return true, fmt.Sprintf("%s is now in front", target)
	}
	// Launched but never came forward: a modal on another app can hold focus,
	// and so can a very slow cold start. Reported rather than assumed, because
	// the caller's next step is about to type somewhere.
	return false, fmt.Sprintf("%s was launched but did not come to the front", target)
}

// OpenURL opens url in the default browser, or in a named one.
//
// Replaces "launch a browser, press cmd+L, type, press enter" — five blind
// steps whose failure mode is a search query typed into a page rather than
// into the address bar.
func OpenURL(url, browser string) (bool, string) {
	args := []string{}
	if browser != "" {
		target := browser
		if real, ok := ResolveApp(browser); ok {
			target = real
		}
		args = append(args, "-a", target)
	}
	args = append(args, url)

	out, err := exec.Command("/usr/bin/open", args...).CombinedOutput()
	if err != nil {
		reason := strings.TrimSpace(string(out))
		if reason == "" {
			reason = "the URL could not be opened"
		}
		return false, reason
	}
	return true, "opened " + url
}

// Indirected for the timing test, and to keep that test honest about what it
// measures rather than reaching for the clock through a mock.
var nowFunc = time.Now

func millis(n int) time.Duration { return time.Duration(n) * time.Millisecond }
