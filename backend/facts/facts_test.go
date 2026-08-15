// Fact extraction weights precision far above recall — so do these tests.
//
// A missed fact costs nothing; the user restates it. A *wrong* fact persists
// across every future session and silently corrupts confident-looking answers.
// The negative cases below are therefore the important ones.
package facts

import (
	"strings"
	"testing"
)

// only returns the facts of one kind, which is how nearly every case here
// checks its result: a message often produces a note *and* a keyed fact.
func only(list []Fact, kind string) []Fact {
	var out []Fact
	for _, f := range list {
		if f.Kind == kind {
			out = append(out, f)
		}
	}
	return out
}

func find(list []Fact, key string) (Fact, bool) {
	for _, f := range list {
		if f.Key == key {
			return f, true
		}
	}
	return Fact{}, false
}

func TestExtractsPlainlyStatedFacts(t *testing.T) {
	cases := []struct{ task, key, value string }{
		{"my name is Ayush", "user.name", "Ayush"},
		{"call me Ayush", "user.name", "Ayush"},
		{"my email is ayush@example.com", "user.email", "ayush@example.com"},
		{"i live in Delhi", "user.location", "Delhi"},
		{"i work at Acme", "user.employer", "Acme"},
		{"my phone is +1 555 010 1234", "user.phone", "+1 555 010 1234"},
	}
	for _, c := range cases {
		t.Run(c.task, func(t *testing.T) {
			got, ok := find(Extract(c.task), c.key)
			if !ok {
				t.Fatalf("no %s extracted from %q", c.key, c.task)
			}
			if got.Value != c.value {
				t.Errorf("%s = %q, want %q", c.key, got.Value, c.value)
			}
		})
	}
}

func TestRelationshipKeyDerivesFromTheRelationWord(t *testing.T) {
	contacts := only(Extract("my sister is Priya"), "contact")
	if len(contacts) != 1 {
		t.Fatalf("got %d contact facts, want 1", len(contacts))
	}
	if contacts[0].Key != "contact.sister" || contacts[0].Value != "Priya" {
		t.Errorf("got %s = %q", contacts[0].Key, contacts[0].Value)
	}
}

func TestExplicitRememberInstructionIsStoredAsANote(t *testing.T) {
	// The highest-value signal: the user asked for it directly.
	notes := only(Extract("remember that I take oat milk"), "note")
	if len(notes) != 1 || !strings.Contains(notes[0].Value, "oat milk") {
		t.Fatalf("got %v, want one note mentioning oat milk", notes)
	}
}

func TestQuestionsNeverProduceFacts(t *testing.T) {
	// Without this guard, "what is my name?" stores name = "my name".
	for _, task := range []string{
		"what is my name?", "who is my sister?", "do i work at Acme?", "tell me my email",
	} {
		if got := Extract(task); len(got) != 0 {
			t.Errorf("%q produced %v", task, got)
		}
	}
}

func TestOverCapturedTrailingClauseIsDropped(t *testing.T) {
	contacts := only(Extract("my sister is Priya and she lives in Pune"), "contact")
	if len(contacts) != 1 || contacts[0].Value != "Priya" {
		t.Errorf("got %v, want just Priya", contacts)
	}
}

func TestValueIsCappedSoARamblingSentenceCannotBloatThePrompt(t *testing.T) {
	got := Extract("remember that " + strings.Repeat("x", 500))
	if len(got) == 0 {
		t.Fatal("a long remember-instruction should still extract")
	}
	for _, f := range got {
		if len([]rune(f.Value)) > MaxValueChars {
			t.Errorf("value is %d runes, over the %d cap", len([]rune(f.Value)), MaxValueChars)
		}
	}
}

func TestPreferencePolarityIsStored(t *testing.T) {
	// A dislike stored as a preference would have Aether recommending the one
	// thing the user said they hate.
	liked := only(Extract("i love cilantro"), "preference")
	if len(liked) != 1 || !strings.HasPrefix(liked[0].Value, "likes ") {
		t.Errorf("got %v, want a 'likes' preference", liked)
	}
	disliked := only(Extract("i can't stand cilantro"), "preference")
	if len(disliked) != 1 || !strings.HasPrefix(disliked[0].Value, "dislikes ") {
		t.Errorf("got %v, want a 'dislikes' preference", disliked)
	}
}

// ---------------------------------------------------------------------------
// Memory commands
//
// ForgetOne is the only command that destroys user data, and there is no undo.
// It used to be matched anywhere in the message, so ordinary chat containing
// the word "forget" silently deleted a stored fact — and the user was never
// told which one.
// ---------------------------------------------------------------------------

func TestConversationMentioningForgetDeletesNothing(t *testing.T) {
	for _, message := range []string{
		"I always forget my keys at home",
		"how do I forget about someone",
		"i never forget a face",
		"why do we forget our dreams",
		"help me forget about work for a bit",
		"forget it", // a dismissal, not an instruction
	} {
		if got := DetectCommand(message).Action; got == ForgetOne {
			t.Errorf("%q would have deleted a stored fact", message)
		}
	}
}

func TestAnActualForgetInstructionStillRegisters(t *testing.T) {
	// Precision must not cost the imperative phrasings people actually use.
	for _, message := range []string{
		"forget my phone number",
		"forget my email",
		"please forget my address",
		"can you forget about the meeting",
		"Aether, forget my birthday",
		"erase my phone number",
	} {
		cmd := DetectCommand(message)
		if cmd.Action != ForgetOne {
			t.Errorf("%q was not read as a forget instruction", message)
			continue
		}
		if cmd.Target == "" {
			t.Errorf("%q captured no target", message)
		}
	}
}

func TestForgetOneCapturesItsTarget(t *testing.T) {
	if got := DetectCommand("forget my phone number"); got.Target != "phone number" {
		t.Errorf("target = %q, want %q", got.Target, "phone number")
	}
}

func TestWipeEverythingIsNotReadAsForgettingOneThing(t *testing.T) {
	// Otherwise "forget everything" deletes a fact named "everything" and
	// leaves the rest in place.
	for _, message := range []string{
		"forget everything", "wipe your memory", "clear all", "erase what you know",
	} {
		if got := DetectCommand(message).Action; got != ForgetAll {
			t.Errorf("%q read as %v, want ForgetAll", message, got)
		}
	}
}

func TestRecallIsDetected(t *testing.T) {
	for _, message := range []string{
		"what do you remember about me", "show me your memory", "what do you know",
	} {
		if got := DetectCommand(message).Action; got != RecallAll {
			t.Errorf("%q read as %v, want RecallAll", message, got)
		}
	}
}

func TestOrdinaryChatIsNotAMemoryCommand(t *testing.T) {
	for _, message := range []string{
		"what is the capital of Australia?",
		"hey there",
		"open safari and search for flights",
	} {
		if got := DetectCommand(message).Action; got != None {
			t.Errorf("%q read as memory command %v", message, got)
		}
	}
}

// ---------------------------------------------------------------------------
// Scope and question detection
// ---------------------------------------------------------------------------

func TestPossessiveAndFirstPersonStateMarkPersonalScope(t *testing.T) {
	for _, task := range []string{"my sister is Priya", "i live in Delhi", "i'm tired"} {
		if !IsPersonal(task) {
			t.Errorf("%q was not read as personal", task)
		}
	}
}

func TestGeneralKnowledgeIsNotPersonal(t *testing.T) {
	// Treating every "I" as personal would silently disable web retrieval for
	// ordinary questions.
	for _, task := range []string{
		"how does photosynthesis work",
		"who won the world cup",
		"what is the capital of France",
	} {
		if IsPersonal(task) {
			t.Errorf("%q was read as personal", task)
		}
	}
}

func TestContainsQuestionDetectsAQuestionAnywhere(t *testing.T) {
	// A message that states a fact *and* asks must still reach the model,
	// rather than being answered with a bare "got it, I'll remember that".
	cases := map[string]bool{
		"my name is Ayush, what's the weather?": true,
		"what is my name":                       true,
		"my name is Ayush":                      false,
	}
	for task, want := range cases {
		if got := ContainsQuestion(task); got != want {
			t.Errorf("ContainsQuestion(%q) = %v, want %v", task, got, want)
		}
	}
}

func TestTheVerbAloneIsNotAnInstruction(t *testing.T) {
	// Matched bare, "remember" stored a note the user never asked for — and a
	// wrong fact is permanent, invisible, and repeated back with confidence.
	for _, task := range []string{
		"I don't remember what I did yesterday",
		"I never remember people's birthdays",
		"I can barely remember my own address",
	} {
		if got := only(Extract(task), "note"); len(got) != 0 {
			t.Errorf("%q stored %v", task, got)
		}
	}
}

func TestALeadingInstructionIsStillStored(t *testing.T) {
	// Precision must not cost the imperative phrasings people actually use.
	for _, task := range []string{
		"remember my flight is at 6",
		"please remember my dentist is Dr Rao",
		"can you remember to water the plants",
	} {
		if got := only(Extract(task), "note"); len(got) == 0 {
			t.Errorf("%q stored nothing", task)
		}
	}
}

// "What did I just ask" has an answer in the transcript and none on the
// internet. Without this it was searched for, and "what was my previous
// question" came back with an explanation of the parliamentary motion.
func TestQuestionsAboutTheConversationAreRecognised(t *testing.T) {
	for _, task := range []string{
		"what did I just ask",
		"what was my previous question",
		"what did you just say",
		"my last question",
		"repeat that",
		"say that again",
		"what were we talking about",
		"earlier I asked about caches",
	} {
		if !AboutThisConversation(task) {
			t.Errorf("%q was not recognised as being about this conversation", task)
		}
	}
}

// The suppression must not swallow real questions about the world. "The
// previous question" is genuinely the name of a parliamentary motion, and
// answering that one from the web is correct.
func TestWorldQuestionsStillReachTheWeb(t *testing.T) {
	for _, task := range []string{
		"what is the previous question motion",
		"the previous question",
		"what did the committee ask the witness",
		"what is a cache",
		"who said that famous line about ships",
	} {
		if AboutThisConversation(task) {
			t.Errorf("%q was wrongly treated as being about this conversation", task)
		}
	}
}
