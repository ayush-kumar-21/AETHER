package correction

import "testing"

func TestRecognisesAComplaintAndKeepsTheInstruction(t *testing.T) {
	cases := []struct{ task, guidance string }{
		{"no, use the toolbar button instead", "the toolbar button instead"},
		{"No — not like that, click the second tab", "click the second tab"},
		{"that's wrong, I meant the Archive folder", "the Archive folder"},
		{"wrong one, try the one in the sidebar", "the one in the sidebar"},
		{"not that. use Safari", "Safari"},
		{"that didn't work, open it from the Dock", "open it from the Dock"},
	}
	for _, c := range cases {
		got, ok := Detect(c.task)
		if !ok {
			t.Errorf("%q should read as a correction", c.task)
			continue
		}
		if got.Guidance != c.guidance {
			t.Errorf("%q: guidance = %q, want %q", c.task, got.Guidance, c.guidance)
		}
	}
}

// "No, that's wrong" is a complete correction. It teaches nothing beyond "not
// that", and that is still worth acting on — it demotes what just ran.
func TestABareComplaintIsStillACorrection(t *testing.T) {
	for _, task := range []string{
		"no", "No.", "nope that's wrong", "that's not right",
		"not like that", "wrong", "no, that was wrong",
	} {
		got, ok := Detect(task)
		if !ok {
			t.Errorf("%q should read as a correction", task)
			continue
		}
		if got.Guidance != "" {
			t.Errorf("%q: should carry no guidance, got %q", task, got.Guidance)
		}
	}
}

// The expensive mistake. A false positive demotes a process that works and
// files nonsense against it, so Aether gets worse at something it had right.
func TestOrdinaryRequestsAreNotCorrections(t *testing.T) {
	for _, task := range []string{
		"open notes and check if there's no meeting today",
		"text Priya saying no worries",
		"what's the weather?",
		"empty the trash",
		"remember that I have no siblings",
		"tell me why the build is wrong",
		"search the web for what went wrong with the Mars lander",
		"knowing when to say no is a skill",
	} {
		if _, ok := Detect(task); ok {
			t.Errorf("%q must not be read as a correction", task)
		}
	}
}

// A question after the complaint is a change of subject, not guidance about
// what just ran.
func TestATrailingQuestionIsNotGuidance(t *testing.T) {
	got, ok := Detect("no, what's the weather?")
	if !ok {
		t.Fatal("it still opens with a complaint")
	}
	if got.Guidance != "" {
		t.Fatalf("a question is a new request, not guidance: got %q", got.Guidance)
	}
}
