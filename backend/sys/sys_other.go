//go:build !darwin

package sys

// FrontmostApp has nothing to ask elsewhere; the automation is macOS-only
// today, and "" reads as "no match" throughout the callers.
func FrontmostApp() string { return "" }

// RunningApps likewise: nil reads as "nothing else is open" throughout.
func RunningApps() []string { return nil }
