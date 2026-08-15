package claims

import "testing"

// The must-NOT-match table is the more important of the two. A missed claim
// leaves today's behaviour; a false one makes Aether pedantically correct a
// user who was right, and unlike a failed automation step that leaves no
// evidence anything went wrong.

func TestDetectMatchesRealClaims(t *testing.T) {
	cases := []struct {
		text string
		kind Kind
	}{
		{"the capital of Australia is Sydney", Assertion},
		{"python was released in the year 2005", Assertion},
		{"why does the moon cause earthquakes every month", FalsePremise},
		{"why is the great wall visible from space with the naked eye", FalsePremise},
		{"how come goldfish only have a three second memory", FalsePremise},
	}

	for _, tc := range cases {
		t.Run(tc.text, func(t *testing.T) {
			got := Detect(tc.text)
			if len(got) == 0 {
				t.Fatalf("Detect(%q) found nothing, want a %v", tc.text, tc.kind)
			}
			if got[0].Kind != tc.kind {
				t.Errorf("Detect(%q) kind = %v, want %v", tc.text, got[0].Kind, tc.kind)
			}
		})
	}
}

func TestDetectIgnores(t *testing.T) {
	// Every one of these would be actively harmful to "correct".
	cases := []string{
		"my sister is called Priya",         // personal, not about the world
		"i am a software engineer",          // personal
		"my favourite colour is blue",       // personal
		"is it?",                            // too short to assert anything
		"why though",                        // too short
		"hmm ok",                            // filler
		"what is the capital of Australia",  // a question, not a claim
		"how do i open safari",              // a request
		"can you tell me why birds migrate", // a real why-question, premise true
		"open safari and search for cats",   // an automation task

		// Beyond the plan's table. Every one of these was matched by the
		// patterns as first written, and every one is a message where a
		// correction would be the tiresome failure this package exists to
		// avoid.
		"thanks that was really helpful",             // praise parses as "X was Y"
		"that is not what i asked for",               // feedback on the last reply
		"ok that is fine then thanks",                // filler above the word floor
		"you are wrong about that one",               // the user correcting Aether
		"the answer you gave me was wrong",           // second person inside the subject
		"why did you do that instead",                // a why-question about Aether
		"why is this taking so long",                 // a complaint, not a premise
		"how come you stopped halfway through",       // same
		"since that did not work try the other one",  // "since" pointing at the conversation
		"sarah is coming over tomorrow night",        // someone's plans; no "my" to catch it
		"i think the capital of Australia is Sydney", // hedged, and already doubted
		"maybe the great wall is visible from space", // hedged without a pronoun
		"text sarah that we are running late",        // a messaging command
		"is the great wall visible from space",       // a yes/no question asserts nothing
		"no that is not right at all",                // a bare correction of Aether
		"hold on that was not what i meant",          // an interruption
		"since last week the printer has not worked", // a subordinate clause read as a subject
		"the wifi is really slow again today",        // the user's world, not the world
		"the deadline is next friday at noon",        // a diary entry, nothing to check
	}

	for _, text := range cases {
		t.Run(text, func(t *testing.T) {
			if got := Detect(text); len(got) != 0 {
				t.Errorf("Detect(%q) = %v, want nothing", text, got)
			}
		})
	}
}
