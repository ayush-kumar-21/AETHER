package sys

import (
	"encoding/json"
	"os"
	"path/filepath"
	"testing"
)

// Fold has a twin in rust/aether-sys/src/fold.rs, because WaitFrontmost runs
// server-side and the sidecar must fold what it reads from the OS. The two
// implementations disagree in ways that do not crash: Go's unicode.ToLower is
// a simple 1:1 mapping where Rust's to_lowercase is a full 1:many one, and
// Go's unicode.IsDigit is category Nd where Rust's is_numeric is Nd, Nl and
// No. Either difference makes a successful launch report as a failure, only
// for non-ASCII names, intermittently.
//
// So the agreement is a fixture rather than an intention. This test writes it;
// a Rust test asserts against it; CI fails on drift.
var foldCases = []string{
	"",
	" ",
	"Safari",
	"Google Chrome",
	"Visual Studio Code",
	"IntelliJ IDEA",
	"1Password 7",
	"Adobe Photoshop 2024",
	"Café",    // decomposed e + combining acute
	"Café",     // precomposed é
	"İstanbul", // Turkish dotted capital I: Go folds to "i", Rust's
	// full lowercase yields "i" + combining dot above
	"ıstanbul", // Turkish dotless i
	"Στο",      // Greek capital sigma
	"ς",        // Greek final sigma
	"ß",        // German sharp s: full uppercase is "SS", lowercase is itself
	"ẞ",        // capital sharp s
	"١٢٣",      // Arabic-Indic digits (category Nd)
	"①",        // circled digit one (category No: Go excludes, Rust's
	// is_numeric would include)
	"Ⅰ",          // Roman numeral one (category Nl: Go excludes)
	"日本語",        // CJK
	"微信",         // CJK app name
	"\U0001f600", // emoji
	"App — Name", // em dash
	"a.b-c_d",
	"   Spaced   Out   ",
	"MiXeD CaSe 123",
}

func fixturePath(t *testing.T) string {
	t.Helper()
	return filepath.Join("..", "..", "rust", "aether-sys", "testdata", "fold.json")
}

type foldFixture struct {
	Cases []foldCase `json:"cases"`
}

type foldCase struct {
	Input  string `json:"input"`
	Folded string `json:"folded"`
}

func buildFixture() foldFixture {
	f := foldFixture{Cases: make([]foldCase, 0, len(foldCases))}
	for _, in := range foldCases {
		f.Cases = append(f.Cases, foldCase{Input: in, Folded: Fold(in)})
	}
	return f
}

// TestFoldFixtureIsCurrent regenerates the fixture and fails if the committed
// copy disagrees. Run with -update to rewrite it.
func TestFoldFixtureIsCurrent(t *testing.T) {
	want := buildFixture()
	encoded, err := json.MarshalIndent(want, "", "  ")
	if err != nil {
		t.Fatalf("encode fixture: %v", err)
	}
	encoded = append(encoded, '\n')

	path := fixturePath(t)
	if os.Getenv("UPDATE_FOLD_FIXTURE") == "1" {
		if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
			t.Fatalf("create testdata dir: %v", err)
		}
		if err := os.WriteFile(path, encoded, 0o644); err != nil {
			t.Fatalf("write fixture: %v", err)
		}
		return
	}

	onDisk, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("read fixture (regenerate with UPDATE_FOLD_FIXTURE=1 go test ./sys/ -run TestFoldFixtureIsCurrent): %v", err)
	}
	if string(onDisk) != string(encoded) {
		t.Error("rust/aether-sys/testdata/fold.json is stale; regenerate with " +
			"UPDATE_FOLD_FIXTURE=1 go test ./sys/ -run TestFoldFixtureIsCurrent")
	}
}

// TestFoldFixtureCoversTheDivergences is the reason the fixture is worth
// having: it asserts the cases that actually separate the two implementations
// are present, so nobody trims the list down to ASCII and calls it covered.
func TestFoldFixtureCoversTheDivergences(t *testing.T) {
	present := make(map[string]bool, len(foldCases))
	for _, c := range foldCases {
		present[c] = true
	}
	for _, required := range []string{
		"İstanbul", // 1:1 vs 1:many lowercase
		"①",        // category No, which Go excludes and Rust's is_numeric includes
		"Ⅰ",        // category Nl, same
		"١٢٣",      // category Nd outside ASCII, which both must include
	} {
		if !present[required] {
			t.Errorf("fixture no longer covers %q, the case it exists for", required)
		}
	}
}
