package similar

import (
	"math"
	"testing"
)

// The expected values are what Python's difflib.SequenceMatcher(None, a,
// b).ratio() answers. They are the contract: this package exists to agree with
// that function, so a change that drifts from these numbers has changed which
// button gets clicked.
func TestRatioMatchesDifflib(t *testing.T) {
	cases := []struct {
		a, b string
		want float64
	}{
		{"", "", 1.0},
		{"", "abc", 0.0},
		{"abc", "abc", 1.0},
		{"abcd", "bcde", 0.75},
		{"save", "save as…", 2.0 * 4 / 12},
		{"open settings", "settings", 2.0 * 8 / 21},
		{"clear the cache", "cancel", 2.0 * 4 / 21},
		{"sarah", "sarah chen", 2.0 * 5 / 15},
		{"privacy", "privacy & security", 2.0 * 7 / 25},
	}
	for _, c := range cases {
		got := Ratio(c.a, c.b)
		if math.Abs(got-c.want) > 1e-9 {
			t.Errorf("Ratio(%q, %q) = %v, want %v", c.a, c.b, got, c.want)
		}
	}
}

func TestRatioIsSymmetric(t *testing.T) {
	// difflib's ratio is not symmetric in general, but it is for the
	// junk-free case this package covers, and the callers rely on it: the
	// accessibility matcher compares goal-to-label while contacts compares
	// query-to-name, and a difference would make one of them order badly.
	pairs := [][2]string{{"delete", "deleted"}, {"cancel", "clear cache"}, {"a", "ba"}}
	for _, p := range pairs {
		if math.Abs(Ratio(p[0], p[1])-Ratio(p[1], p[0])) > 1e-9 {
			t.Errorf("Ratio not symmetric for %q / %q", p[0], p[1])
		}
	}
}

func TestRealQuickRatioBoundsRatio(t *testing.T) {
	// The whole value of the bound is that it is never an underestimate — the
	// caller skips the real comparison when the bound cannot win, and an
	// underestimate would skip a match that should have been found.
	pairs := [][2]string{
		{"save", "save as…"}, {"clear the cache", "cancel"},
		{"", "abc"}, {"privacy", "privacy & security"}, {"ok", "ok"},
	}
	for _, p := range pairs {
		if RealQuickRatio(p[0], p[1]) < Ratio(p[0], p[1])-1e-9 {
			t.Errorf("RealQuickRatio(%q, %q) underestimates Ratio", p[0], p[1])
		}
	}
}

func TestRatioComparesRunesNotBytes(t *testing.T) {
	// "é" is two bytes; compared byte-wise these two score as partly matching
	// because they share an encoding prefix, which is meaningless.
	if got := Ratio("é", "è"); got != 0.0 {
		t.Errorf("Ratio over distinct runes = %v, want 0", got)
	}
	if got := Ratio("café", "café"); got != 1.0 {
		t.Errorf("Ratio of identical accented strings = %v, want 1", got)
	}
}
