//go:build !darwin

package sys

// RunningApps has nothing to ask elsewhere; the automation is macOS-only
// today, and nil reads as "nothing else is open" throughout the callers.
func RunningApps() []string { return nil }
