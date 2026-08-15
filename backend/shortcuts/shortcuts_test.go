package shortcuts

import (
	"path/filepath"
	"strings"
	"testing"

	"github.com/azuredrive/aether/backend/config"
	"github.com/azuredrive/aether/backend/sys"
)

// The load-bearing test in this package.
//
// The codebase's rule is that a prompt never offers an action the dispatcher
// cannot perform — HotkeyReference is generated from the key table for exactly
// that reason. A seeded shortcut naming a key that does not exist breaks the
// rule silently: the model reads it, presses it, and the step fails on its
// spelling rather than on its target. This catches that at build time, which is
// the only place it is cheap to catch.
func TestEverySeededKeyCanActuallyBePressed(t *testing.T) {
	pressable := make(map[string]bool)
	for _, k := range sys.AvailableKeys() {
		pressable[strings.ToLower(k)] = true
	}
	if len(pressable) == 0 {
		t.Skip("no input backend on this platform; nothing to validate against")
	}

	// Through the dispatcher's own parser, not a hand-rolled split. A chord
	// this package thinks is valid and ParseChord reads differently is exactly
	// the drift the single-key-table rule exists to prevent.
	for _, sc := range ForPlatform(config.Platform) {
		_, key, err := sys.ParseChord(sc.Keys)
		if err != nil {
			t.Errorf("%q does not parse: %v (%s)", sc.Keys, err, sc.Does)
			continue
		}
		if key == "" {
			t.Errorf("%q is modifiers with no key — nothing would be pressed (%s)",
				sc.Keys, sc.Does)
			continue
		}
		if !pressable[key] {
			t.Errorf("%q names %q, which this platform cannot press (%s)",
				sc.Keys, key, sc.Does)
		}
	}
}

func TestTheSeedCoversEveryPlatformAndNamesThemAsConfigDoes(t *testing.T) {
	// The platform string is the join key between config.Platform and this
	// table. Spelled "macOS" here and "Darwin" there, every lookup on a Mac
	// returns nothing and the feature is silently dead.
	for _, platform := range []string{"Darwin", "Windows", "Linux"} {
		if got := ForPlatform(platform); len(got) == 0 {
			t.Errorf("no shortcuts seeded for %q", platform)
		}
	}
	for _, sc := range Seed() {
		switch sc.Platform {
		case "Darwin", "Windows", "Linux":
		default:
			t.Errorf("%q is not a config.Platform spelling (%s)", sc.Platform, sc.Keys)
		}
		if sc.Does == "" || sc.Category == "" {
			t.Errorf("%s/%s is missing its description or category", sc.Platform, sc.Keys)
		}
	}
}

func TestNoDuplicateChordsWithinAPlatform(t *testing.T) {
	// Two rows for one chord put both in the prompt, and the model has to pick
	// between contradictory descriptions of the same key press.
	for _, platform := range []string{"Darwin", "Windows", "Linux"} {
		seen := map[string]string{}
		for _, sc := range ForPlatform(platform) {
			if prior, dup := seen[sc.Keys]; dup {
				t.Errorf("%s %q is seeded twice: %q and %q",
					platform, sc.Keys, prior, sc.Does)
			}
			seen[sc.Keys] = sc.Does
		}
	}
}

// ---------------------------------------------------------------------------
// Relevance
// ---------------------------------------------------------------------------

func TestAGoalFindsTheShortcutThatDoesIt(t *testing.T) {
	mac := ForPlatform("Darwin")
	for goal, wantKeys := range map[string]string{
		"save the document":           "cmd+s",
		"copy the selection":          "cmd+c",
		"take a screenshot":           "cmd+shift+3",
		"undo that":                   "cmd+z",
		"quit the app":                "cmd+q",
		"empty the trash":             "cmd+shift+delete",
		"find something on this page": "cmd+f",
	} {
		got := Relevant(mac, goal, 5)
		if len(got) == 0 {
			t.Errorf("%q matched no shortcut", goal)
			continue
		}
		found := false
		for _, sc := range got {
			if sc.Keys == wantKeys {
				found = true
				break
			}
		}
		if !found {
			t.Errorf("%q returned %v, want %q among them", goal, keysOf(got), wantKeys)
		}
	}
}

func TestAGoalWithNoShortcutGetsNoBlock(t *testing.T) {
	// An empty result is a real answer. Most goals need no chord at all, and
	// padding the prompt with irrelevant ones is how a list stops being read.
	mac := ForPlatform("Darwin")
	for _, goal := range []string{"text priya that I am running late", "who is the prime minister"} {
		if got := Relevant(mac, goal, 5); len(got) > 0 {
			t.Errorf("%q pulled in %v", goal, keysOf(got))
		}
	}
	if Reference(nil) != "" {
		t.Error("an empty list produced a heading with nothing under it")
	}
}

func TestRelevanceIsCappedAndStable(t *testing.T) {
	mac := ForPlatform("Darwin")
	first := Relevant(mac, "copy paste and save the document", 3)
	if len(first) > 3 {
		t.Fatalf("returned %d shortcuts, want at most 3", len(first))
	}
	// Same goal, same prompt — a set that reshuffles between steps makes the
	// model's own history unreadable to it.
	second := Relevant(mac, "copy paste and save the document", 3)
	if strings.Join(keysOf(first), ",") != strings.Join(keysOf(second), ",") {
		t.Errorf("unstable ordering: %v then %v", keysOf(first), keysOf(second))
	}
}

func TestReferenceNamesTheChordAndWhatItDoes(t *testing.T) {
	block := Reference([]Shortcut{{"Darwin", "cmd+s", "save the current document", "document"}})
	if !strings.Contains(block, "cmd+s") || !strings.Contains(block, "save the current document") {
		t.Errorf("block = %q", block)
	}
}

// ---------------------------------------------------------------------------
// The database
// ---------------------------------------------------------------------------

func TestTheDatabaseSeedsItselfAndReadsBack(t *testing.T) {
	path := filepath.Join(t.TempDir(), "shortcut_commands.db")
	store, err := Open(path)
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	defer store.Close()

	stored := store.ForPlatform("Darwin")
	if len(stored) != len(ForPlatform("Darwin")) {
		t.Errorf("stored %d shortcuts, seed has %d", len(stored), len(ForPlatform("Darwin")))
	}
	for _, sc := range stored {
		if sc.Keys == "cmd+s" && sc.Does != "" {
			return
		}
	}
	t.Error("cmd+s did not survive the round trip")
}

func TestReopeningDoesNotDuplicateRows(t *testing.T) {
	// The primary key stops literal duplicates, but a seed that appended rather
	// than replaced would still grow the table on every upgrade.
	path := filepath.Join(t.TempDir(), "shortcut_commands.db")
	for i := 0; i < 3; i++ {
		store, err := Open(path)
		if err != nil {
			t.Fatalf("open %d: %v", i, err)
		}
		got := len(store.ForPlatform("Darwin"))
		store.Close()
		if want := len(ForPlatform("Darwin")); got != want {
			t.Fatalf("after %d opens the table holds %d rows, want %d", i+1, got, want)
		}
	}
}

func keysOf(matches []Shortcut) []string {
	out := make([]string, len(matches))
	for i, sc := range matches {
		out[i] = sc.Keys
	}
	return out
}
