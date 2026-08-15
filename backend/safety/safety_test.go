package safety

import (
	"testing"
	"time"
)

// The cases that matter most are the ones it must *not* block. A missed
// profanity is a mild embarrassment; a false positive refuses to do real work
// and the user has no way around it.
func TestOrdinaryLanguageIsNeverBlocked(t *testing.T) {
	innocent := []string{
		"open safari",
		"what is the capital of Australia?",
		// The Scunthorpe problem: substrings of ordinary words must not match.
		"assassin", "classic", "Scunthorpe", "analysis", "cocktail",
		"shiitake mushrooms", "grape harvest", "therapist",
		// Ordinary computing vocabulary that a naive list would catch.
		"kill the process", "kill -9 the server", "run the dictionary attack test",
		// Mild expletives are deliberately allowed: blocking this would be a
		// worse product than letting it through.
		"damn it, open Safari", "this is a hell of a bug", "crap, undo that",
	}
	for _, text := range innocent {
		if got := Check(text); got != "" {
			t.Errorf("Check(%q) blocked it; ordinary language must pass", text)
		}
	}
}

func TestOffensiveLanguageIsBlocked(t *testing.T) {
	bad := []string{
		"you fucking idiot",
		"fuuuuck this",    // elongation
		"sh1t", "@sshole", // leetspeak substitution
		"kys", "i'll kill you", "go die", // aggression at a person
		"send mom a message calling her a bitch", // the messaging path
		"hope you rot",
	}
	for _, text := range bad {
		if got := Check(text); got != RefrainMessage {
			t.Errorf("Check(%q) = %q; want the refrain message", text, got)
		}
	}
}

func TestAllowedMirrorsCheck(t *testing.T) {
	if !Allowed("open safari") {
		t.Error("ordinary text should be allowed")
	}
	if Allowed("you fucking idiot") {
		t.Error("offensive text should not be allowed")
	}
}

func TestTheGateIsCheapEnoughToRunOnEveryMessage(t *testing.T) {
	// It runs before routing on every path, so a pathological input must not
	// be able to stall it. RE2 has no backtracking, which is the reason this
	// holds — the same pattern under a backtracking engine is a different
	// risk profile entirely.
	if testing.Short() {
		t.Skip("timing test")
	}
	long := ""
	for i := 0; i < 20000; i++ {
		long += "aaaaaaaaaa "
	}
	done := make(chan struct{})
	go func() { _ = Check(long); close(done) }()
	select {
	case <-done:
	case <-time.After(5 * time.Second):
		t.Fatal("Check did not finish on a long repetitive input")
	}
}
