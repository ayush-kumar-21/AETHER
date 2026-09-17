package memory

import (
	"testing"
)

const (
	openMail  = `[{"action":"open","app":"Mail"},{"action":"type","text":"hello"}]`
	viaScript = `[{"action":"shell","text":"osascript -e 'tell app \"Mail\"'"}]`
)

func TestAFinishedTaskIsRememberedAsAProcess(t *testing.T) {
	s := open(t)

	p, ok := s.RecordProcess("email Priya about the invoice", openMail, true)
	if !ok {
		t.Fatal("a finished task with steps should be recorded")
	}
	if p.Successes != 1 || p.Failures != 0 {
		t.Fatalf("got %d/%d successes/failures, want 1/0", p.Successes, p.Failures)
	}

	got, ok := s.RecallProcess("email Priya about the invoice")
	if !ok {
		t.Fatal("the process should come back for the same request")
	}
	if got.Steps != openMail {
		t.Fatalf("recalled the wrong steps: %s", got.Steps)
	}
}

// The requirement in one test: clearing the conversation must not clear the
// skill. Facts and turns are what the user said; a process is what Aether
// worked out, and forgetting the conversation is not meant to unlearn it.
func TestClearingHistoryLeavesTheProcessesAlone(t *testing.T) {
	s := open(t)
	s.Remember("identity", "user.name", "Ayush", "test")
	s.AddTurn("user", "email Priya about the invoice")
	s.RecordProcess("email Priya about the invoice", openMail, true)

	s.Clear(true, true)

	if len(s.AllFacts()) != 0 {
		t.Fatal("facts should have been cleared")
	}
	if len(s.RecentTurns(10)) != 0 {
		t.Fatal("turns should have been cleared")
	}
	if _, ok := s.RecallProcess("email Priya about the invoice"); !ok {
		t.Fatal("the learned process must survive the history being erased")
	}
}

// A near-miss request should reach the same process; an unrelated one must not.
func TestASimilarRequestFindsTheSameProcess(t *testing.T) {
	s := open(t)
	s.RecordProcess("email Priya about the invoice", openMail, true)

	if _, ok := s.RecallProcess("email Priya about the invoices"); !ok {
		t.Fatal("a near-identical request should reuse what was learned")
	}
	if p, ok := s.RecallProcess("empty the trash"); ok {
		t.Fatalf("an unrelated request must not reuse it, got %q", p.Task)
	}
}

// Two ways of doing one thing compete rather than overwrite. This is the whole
// of "never forget, but adapt": the broken recipe stays on disk and loses.
func TestABetterWayOutscoresTheOldOneWithoutErasingIt(t *testing.T) {
	s := open(t)

	// The old way worked once, then broke — an app update, say.
	s.RecordProcess("email Priya", openMail, true)
	s.RecordProcess("email Priya", openMail, false)
	s.RecordProcess("email Priya", openMail, false)

	// The new way works.
	s.RecordProcess("email Priya", viaScript, true)
	s.RecordProcess("email Priya", viaScript, true)

	got, ok := s.RecallProcess("email Priya")
	if !ok {
		t.Fatal("something should be recalled")
	}
	if got.Steps != viaScript {
		t.Fatalf("the working way should win, got %s", got.Steps)
	}

	// And the old one is still on disk, not deleted.
	all := s.AllProcesses()
	if len(all) != 2 {
		t.Fatalf("both variants should be kept, got %d", len(all))
	}
	var foundOld bool
	for _, p := range all {
		if p.Steps == openMail {
			foundOld = true
			if p.Successes != 1 || p.Failures != 2 {
				t.Fatalf("the old way should keep its record, got %d/%d",
					p.Successes, p.Failures)
			}
		}
	}
	if !foundOld {
		t.Fatal("the superseded process must still be on disk — nothing is forgotten")
	}
}

// A process that has failed more often than it worked is still offered when it
// is all there is. Refusing would make failure permanent: it could never be
// tried, so it could never recover.
func TestAFailingProcessCanStillBeOfferedAndRecover(t *testing.T) {
	s := open(t)
	s.RecordProcess("empty the trash", openMail, false)
	s.RecordProcess("empty the trash", openMail, false)

	got, ok := s.RecallProcess("empty the trash")
	if !ok {
		t.Fatal("the only known way should still be offered")
	}
	if got.Confidence() >= 0.5 {
		t.Fatalf("it should be offered *weakly*, got confidence %.2f", got.Confidence())
	}

	for i := 0; i < 4; i++ {
		s.RecordProcess("empty the trash", openMail, true)
	}
	got, _ = s.RecallProcess("empty the trash")
	if got.Confidence() <= 0.5 {
		t.Fatalf("it should recover once it works again, got %.2f", got.Confidence())
	}
}

func TestConfidenceIsSmoothedSoOneRunIsNotCertainty(t *testing.T) {
	one := Process{Successes: 1}
	if got := one.Confidence(); got < 0.6 || got > 0.7 {
		t.Fatalf("one success should be ~0.67, not certainty: got %.2f", got)
	}
	none := Process{}
	if got := none.Confidence(); got != 0.5 {
		t.Fatalf("an unrun process should sit at 0.5, got %.2f", got)
	}
}

func TestNothingIsRecordedWhenThereWereNoSteps(t *testing.T) {
	s := open(t)
	for _, steps := range []string{"", "   ", "[]"} {
		if _, ok := s.RecordProcess("a task", steps, true); ok {
			t.Fatalf("an empty plan (%q) is not a process", steps)
		}
	}
	if len(s.AllProcesses()) != 0 {
		t.Fatal("nothing should have been stored")
	}
}

// Punctuation and case are noise; the verb is not. "text" and "email" are
// different channels and must not collapse onto one process.
func TestTheKeyIgnoresNoiseButNotTheVerb(t *testing.T) {
	if processKey("Email Priya, about the invoice!") != processKey("email priya about the invoice") {
		t.Fatal("case and punctuation should not make a different process")
	}
	s := open(t)
	s.RecordProcess("text Priya", openMail, true)
	s.RecordProcess("email Priya", viaScript, true)
	if len(s.AllProcesses()) != 2 {
		t.Fatal("a different verb is a different request")
	}
}
