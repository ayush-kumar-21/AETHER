package classifier

import (
	"encoding/json"
	"testing"
)

// Python writes LABELS in one order and Go reads weight rows by position. A
// reordering upstream inverts every decomposition decision: atomic steps
// would recurse forever and goals would be handed straight to the dispatcher.
func TestAtomModelLabelsAreInTheOrderGoReadsThem(t *testing.T) {
	var m model
	if err := json.Unmarshal(atomModelJSON, &m); err != nil {
		t.Fatalf("atom_model.json is unparseable: %v", err)
	}
	if len(m.Labels) != 2 {
		t.Fatalf("labels = %v, want exactly atomic and composite", m.Labels)
	}
	if m.Labels[atomAtomic] != "atomic" || m.Labels[atomComposite] != "composite" {
		t.Errorf("labels = %v, want [atomic composite]", m.Labels)
	}
}

func TestIsAtomicSeparatesStepsFromGoals(t *testing.T) {
	// A sample, not a score: python/aether_train/check.py holds the floors.
	// This asserts the embedded model is the trained one and is the right way
	// round — an inverted model still answers every call.
	for _, c := range []struct {
		step string
		want bool
	}{
		{"open chrome", true},
		{"click the send button", true},
		{"press cmd s", true},
		{"delete that file", true},
		{"go to gmail", true},

		{"clean up my whole computer", false},
		{"sort out my inbox", false},
		{"delete the files i do not need", false},
		{"book me a flight to lisbon", false},
		{"organise my photos by year", false},
	} {
		if got := IsAtomic(c.step); got != c.want {
			t.Errorf("IsAtomic(%q) = %v, want %v", c.step, got, c.want)
		}
	}
}

// Recursion termination. A decomposer that calls IsAtomic must be able to
// stop, so an empty or contentless step is atomic rather than something to
// split again.
func TestIsAtomicTerminatesOnContentlessSteps(t *testing.T) {
	for _, step := range []string{"", " ", "\t\n"} {
		if !IsAtomic(step) {
			t.Errorf("IsAtomic(%q) = false; a decomposer would not terminate", step)
		}
	}
}

func TestIsAtomicIsDeterministic(t *testing.T) {
	const step = "delete the files i do not need"
	first := IsAtomic(step)
	for i := 0; i < 100; i++ {
		if IsAtomic(step) != first {
			t.Fatalf("IsAtomic(%q) is not deterministic", step)
		}
	}
}
