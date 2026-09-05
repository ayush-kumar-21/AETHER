package classifier

import (
	"encoding/json"
	"math"
	"os"
	"testing"
)

// The featuriser has a twin in python/aether_train/features.py. A one-bucket
// disagreement between them does not crash — it silently returns wrong
// answers forever, which is why this fixture exists and why the cases in it
// are deliberately awful.
func TestFeaturiserAgreesWithPython(t *testing.T) {
	raw, err := os.ReadFile("testdata/parity.json")
	if err != nil {
		t.Fatalf("read fixture: %v", err)
	}

	var fixture struct {
		Dim   uint32 `json:"dim"`
		Cases []struct {
			Text    string    `json:"text"`
			Indices []uint32  `json:"indices"`
			Values  []float64 `json:"values"`
		} `json:"cases"`
	}
	if err := json.Unmarshal(raw, &fixture); err != nil {
		t.Fatalf("parse fixture: %v", err)
	}

	if fixture.Dim != featureDim {
		t.Fatalf("fixture dim = %d, Go featureDim = %d", fixture.Dim, featureDim)
	}
	if len(fixture.Cases) == 0 {
		t.Fatal("fixture has no cases")
	}

	for _, c := range fixture.Cases {
		gotIdx, gotVal := featurise(c.Text)

		if len(gotIdx) != len(c.Indices) {
			t.Errorf("featurise(%q): %d features, Python produced %d",
				c.Text, len(gotIdx), len(c.Indices))
			continue
		}
		for i := range gotIdx {
			if gotIdx[i] != c.Indices[i] {
				t.Errorf("featurise(%q) index %d = %d, Python %d",
					c.Text, i, gotIdx[i], c.Indices[i])
				break
			}
			if math.Abs(gotVal[i]-c.Values[i]) > 1e-9 {
				t.Errorf("featurise(%q) value %d = %g, Python %g",
					c.Text, i, gotVal[i], c.Values[i])
				break
			}
		}
	}
}

func TestFeaturiseIndicesAreAscending(t *testing.T) {
	// Go accumulates logits in index order because float addition is not
	// associative. Unsorted indices would make Classify non-deterministic.
	idx, _ := featurise("hey how you doing, thanks")
	for i := 1; i < len(idx); i++ {
		if idx[i] <= idx[i-1] {
			t.Fatalf("indices not strictly ascending at %d: %d then %d",
				i, idx[i-1], idx[i])
		}
	}
}

func TestFeaturiseOfBlankIsEmpty(t *testing.T) {
	for _, s := range []string{"", " ", "\t\n "} {
		if idx, val := featurise(s); len(idx) != 0 || len(val) != 0 {
			t.Errorf("featurise(%q) = %v, %v; want empty", s, idx, val)
		}
	}
}
