package classifier

import (
	"testing"
)

func TestTheModelLoads(t *testing.T) {
	m := loaded()
	if m == nil {
		t.Fatal("model did not load")
	}
	if m.Dim != featureDim {
		t.Fatalf("model dim %d, featuriser dim %d", m.Dim, featureDim)
	}
	if len(m.Labels) != len(names) {
		t.Fatalf("model has %d labels, Intent has %d", len(m.Labels), len(names))
	}
	for i, label := range m.Labels {
		if got := Intent(i).String(); got != label {
			t.Errorf("label %d is %q in model.json, %q in Go", i, label, got)
		}
	}
	if len(m.Indices) != len(m.Weights) {
		t.Fatalf("%d indices but %d weight rows", len(m.Indices), len(m.Weights))
	}
	if m.Threshold < 0 || m.Threshold > 1 {
		t.Fatalf("threshold %v is not a probability", m.Threshold)
	}
}

func TestLoadedPanicsOnShortBias(t *testing.T) {
	// len(Bias) != len(Labels) must panic rather than silently produce
	// Intent(len(Bias)), whose String() falls through to "general_chat" —
	// which would kill automation routing with no visible error.
	defer func() {
		if recover() == nil {
			t.Fatal("expected a panic on a truncated Bias slice")
		}
	}()
	m := &model{
		Version: 1,
		Labels:  []string{"a", "b", "c", "d", "e", "f", "g"},
		Bias:    []float64{0, 0, 0},
		Indices: []uint32{},
		Weights: [][]float64{},
	}
	validate(m, len(names))
}

func TestClassifyIsDeterministic(t *testing.T) {
	// Feature accumulation sums floats, and float addition is not
	// associative — summing in Go's randomised map order would make this
	// flaky rather than wrong, which is worse.
	const msg = "hey how you doing, thanks for that"
	first := Classify(msg)
	for i := 0; i < 1000; i++ {
		if got := Classify(msg); got != first {
			t.Fatalf("run %d gave %v, first run gave %v", i, got, first)
		}
	}
}

func TestBlankInputIsGeneralChat(t *testing.T) {
	for _, msg := range []string{"", " ", "\t\n  ", " "} {
		if got := Classify(msg); got != GeneralChat {
			t.Errorf("Classify(%q) = %v, want GeneralChat", msg, got)
		}
	}
}

func TestLowConfidenceAbstainsToGeneralChat(t *testing.T) {
	// worthAskingAboutAutomation suppresses automation routing whenever the
	// intent is not GeneralChat, so an uncertain guess costs the user their
	// task. Uncertainty must fall to the safe class.
	m := loaded()
	saved := m.Threshold
	defer func() { m.Threshold = saved }()

	m.Threshold = 1.01 // nothing can clear this
	for _, msg := range []string{"hey", "bye", "who are you", "what can you do"} {
		if got := Classify(msg); got != GeneralChat {
			t.Errorf("with an unreachable threshold Classify(%q) = %v, want GeneralChat",
				msg, got)
		}
	}
}

func TestAVeryLongInputDoesNotPanic(t *testing.T) {
	long := ""
	for i := 0; i < 2000; i++ {
		long += "the quick brown fox "
	}
	_ = Classify(long)
}

func TestEveryIntentIsReachable(t *testing.T) {
	// A model that has quietly collapsed to two classes still passes the
	// five behavioural tests; this is what catches it.
	want := map[Intent]string{
		Greeting:        "hey",
		Wellbeing:       "how are you",
		Capabilities:    "what can you do",
		Identity:        "who are you",
		Acknowledgement: "thanks",
		Farewell:        "bye",
		GeneralChat:     "what is the capital of Australia?",
	}
	for intent, msg := range want {
		if got := Classify(msg); got != intent {
			t.Errorf("Classify(%q) = %v, want %v", msg, got, intent)
		}
	}
}
