// Package classifier sorts a conversational message into one intent, before
// the model is called.
//
// The point is the prompt that follows. Knowing the message is a thank-you
// rather than a question means the model gets a targeted, single-example
// system prompt instead of a long multi-example one it may misread — and it
// means a thank-you is not answered by running a web search and grounding a
// reply in it.
//
// This used to be seven ordered regular expressions, and the comments around
// them were a patient record of bugs that reached users: a loose
// acknowledgement tail swallowed "thanks, now open Safari" and lost the
// command inside it; an unanchored farewell rule answered "take care of the
// folder first" with a cheery sign-off. Each fix was correct and none of them
// generalised — the pattern set had no notion of what it did not cover, so
// every gap was found in production.
//
// It is now weights fitted to a dataset, trained by python/aether_train and
// embedded as model.json. The bugs above are still the acceptance criteria:
// they are held-out rows in python/data/gold.csv, and classifier_test.go —
// unchanged — asserts them here.
//
// The abstention is the load-bearing part. worthAskingAboutAutomation in the
// worker suppresses automation routing whenever the intent is not
// GeneralChat, so the two error directions cost very different amounts:
// missing a greeting costs a slightly less targeted prompt, while inventing
// one for a desktop chore means the task is never done. The regexes were safe
// against the second by construction — nothing matched, so everything fell
// through to GeneralChat. A softmax has no fallthrough, so it is given one.
package classifier

// Intent is what the message is doing.
type Intent int

const (
	// GeneralChat is the fallback: anything conversational that is not one of
	// the specific shapes below, and anything the model is not confident
	// enough about to call.
	GeneralChat Intent = iota
	Wellbeing
	Capabilities
	Identity
	Acknowledgement
	Farewell
	Greeting
)

// names are the wire spellings. model.json carries the same list in the same
// order and model_test.go asserts they still agree — the exported weight rows
// are indexed by this order, so a reordering here silently remaps every
// prediction.
var names = map[Intent]string{
	GeneralChat:     "general_chat",
	Wellbeing:       "wellbeing",
	Capabilities:    "capabilities",
	Identity:        "identity",
	Acknowledgement: "acknowledgement",
	Farewell:        "farewell",
	Greeting:        "greeting",
}

func (i Intent) String() string {
	if n, ok := names[i]; ok {
		return n
	}
	return "general_chat"
}

// Classify sorts message into an intent, falling back to [GeneralChat].
func Classify(message string) Intent {
	indices, values := featurise(message)
	if len(indices) == 0 {
		// Nothing to go on. The old rules fell through to GeneralChat here
		// and so does this.
		return GeneralChat
	}

	m := loaded()
	p := m.predict(indices, values)
	if p.confidence < m.Threshold {
		return GeneralChat
	}
	return p.intent
}
