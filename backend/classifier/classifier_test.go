package classifier

import "testing"

func TestOrderingIsLoadBearing(t *testing.T) {
	// Each of these matches an earlier *and* a later rule; the order decides.
	cases := map[string]Intent{
		"hey how you doing": Wellbeing, // not a bare Greeting
		"hey":               Greeting,
		"ok bye":            Farewell,        // not Acknowledgement
		"ok got it":         Acknowledgement, // not Farewell
	}
	for msg, want := range cases {
		if got := Classify(msg); got != want {
			t.Errorf("Classify(%q) = %v, want %v", msg, got, want)
		}
	}
}

func TestACommandInsideAPolitePhraseIsNotSwallowed(t *testing.T) {
	// The acknowledgement tail is an explicit vocabulary, never `.*`. A loose
	// tail eats the instruction and the user's request is silently lost.
	for _, msg := range []string{"thanks, now open Safari", "cool, launch chrome"} {
		if got := Classify(msg); got == Acknowledgement {
			t.Errorf("Classify(%q) = Acknowledgement; the command was swallowed", msg)
		}
	}
}

func TestAFarewellIsTheWholeMessage(t *testing.T) {
	// Searched anywhere, these were answered with a sign-off instead of being
	// done or answered.
	for _, msg := range []string{
		"take care of the folder first",
		"how do you say goodbye in French",
	} {
		if got := Classify(msg); got == Farewell {
			t.Errorf("Classify(%q) = Farewell; it is a request, not a goodbye", msg)
		}
	}
	for _, msg := range []string{"bye", "see ya", "ok bye then", "take care"} {
		if got := Classify(msg); got != Farewell {
			t.Errorf("Classify(%q) = %v, want Farewell", msg, got)
		}
	}
}

func TestHelpMeWithIsNotACapabilitiesQuestion(t *testing.T) {
	// It used to match anywhere, so a real problem got a feature list back.
	if got := Classify("help me with this error message"); got == Capabilities {
		t.Error("\"help me with…\" must not be read as asking what Aether can do")
	}
}

func TestAnythingElseIsGeneralChat(t *testing.T) {
	for _, msg := range []string{
		"what is the capital of Australia?",
		"summarise this document",
		"",
	} {
		if got := Classify(msg); got != GeneralChat {
			t.Errorf("Classify(%q) = %v, want GeneralChat", msg, got)
		}
	}
}
