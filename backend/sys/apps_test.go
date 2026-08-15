package sys

import "testing"

func index() map[string]string {
	m := map[string]string{}
	for _, n := range []string{
		"Safari", "Google Chrome", "Visual Studio Code", "Xcode", "Finder", "IntelliJ IDEA",
	} {
		m[Fold(n)] = n
	}
	return m
}

func TestASpokenNameResolvesToTheInstalledOne(t *testing.T) {
	idx := index()
	cases := map[string]string{
		"chrome":                    "Google Chrome",      // substring of the real name
		"Chrome":                    "Google Chrome",      // case is irrelevant
		"vscode":                    "Visual Studio Code", // the dropped space an alias must cover
		"vs code":                   "Visual Studio Code",
		"safari":                    "Safari", // already exact
		"finder":                    "Finder", // CoreServices, not /Applications
		"intellij":                  "IntelliJ IDEA",
		"visual studio code editor": "Visual Studio Code", // said more than it is called
	}
	for spoken, want := range cases {
		got, ok := ResolveIn(idx, spoken)
		if !ok || got != want {
			t.Errorf("ResolveIn(%q) = %q,%v; want %q", spoken, got, ok, want)
		}
	}
}

func TestCodePrefersTheEditorOverXcode(t *testing.T) {
	// Both contain "code"; plain substring scoring picks the shorter one, which
	// is why this name is aliased rather than left to the general rule.
	if got, _ := ResolveIn(index(), "code"); got != "Visual Studio Code" {
		t.Errorf("code resolved to %q, want Visual Studio Code", got)
	}
}

func TestAnAppThatIsNotInstalledResolvesToNothing(t *testing.T) {
	// The signal the planner needs to tell an app from a website.
	for _, name := range []string{"notion", "", "   "} {
		if got, ok := ResolveIn(index(), name); ok {
			t.Errorf("ResolveIn(%q) = %q, want no match", name, got)
		}
	}
}

func TestResolutionIsStableAcrossRuns(t *testing.T) {
	// Go randomises map iteration, so a substring match with several candidates
	// would otherwise return a different app on different runs.
	idx := index()
	first, _ := ResolveIn(idx, "co")
	for i := 0; i < 200; i++ {
		if got, _ := ResolveIn(idx, "co"); got != first {
			t.Fatalf("unstable resolution: %q then %q", first, got)
		}
	}
}

func TestFrontmostIsCheapEnoughToPoll(t *testing.T) {
	// The property the native binding exists for. The osascript version this
	// replaces took ~143ms, so a generous ceiling still catches a regression
	// back to shelling out.
	if testing.Short() {
		t.Skip("timing test")
	}
	const n = 50
	start := nowFunc()
	for i := 0; i < n; i++ {
		_ = FrontmostApp()
	}
	per := nowFunc().Sub(start) / n
	if per > millis(5) {
		t.Errorf("FrontmostApp took %v per call; osascript took ~143ms, so this looks like a subprocess again", per)
	}
}
