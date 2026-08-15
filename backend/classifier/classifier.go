// Package classifier sorts a conversational message into one intent, before
// the model is called.
//
// The point is the prompt that follows. Knowing the message is a thank-you
// rather than a question means the model gets a targeted, single-example
// system prompt instead of a long multi-example one it may misread — and it
// means a thank-you is not answered by running a web search and grounding a
// reply in it.
//
// Rules are ordered most-specific first and the first match wins. That
// ordering is load-bearing, not tidiness: "hey how you doing" has to reach
// Wellbeing rather than being swallowed by the pure-greeting rule.
package classifier

import "regexp"

// Intent is what the message is doing.
type Intent int

const (
	// GeneralChat is the fallback: anything conversational that is not one of
	// the specific shapes below.
	GeneralChat Intent = iota
	Wellbeing
	Capabilities
	Identity
	Acknowledgement
	Farewell
	Greeting
)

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

type rule struct {
	intent  Intent
	pattern *regexp.Regexp
}

// rules are tested in order; first match wins.
var rules = []rule{
	// Wellbeing must precede Greeting, or "hey how you doing" is read as a
	// bare hello and answered with one.
	{Wellbeing, regexp.MustCompile(`(?i)\b(how are you|how('?re| are) (you|u)|you (ok|okay|good|alright)|` +
		`(doing|feeling) (good|well|fine|ok|okay|great|alright)|` +
		`how('?s| is) (it going|life|things|everything)|are you (ok|okay|good|alright)|` +
		`how you doing|how('?s| is) (your day|things going)|you doing (good|ok|well|alright|fine)|` +
		`(hey|hi|hello)[,\s]+(how|doing|you (good|ok|doing)|how are you))\b`)},

	// "help me with" deliberately does not appear here. It used to, matching
	// anywhere, so "help me with this error message" was answered with a
	// feature list instead of an answer. "how can you help" covers the
	// question it was meant for.
	{Capabilities, regexp.MustCompile(`(?i)\b(what can you do|what (are|r) (you|ur|your) (capabilities|abilities|features)|` +
		`what (kind|type|sorts?) of (questions?|things?|tasks?)|` +
		`how can you help|what do you (know|support))\b`)},

	// "what's" carries no space before the verb, so the contraction sits
	// inside the alternation rather than after a literal space.
	{Identity, regexp.MustCompile(`(?i)\b(what(?:\s+(?:is|are)|'?s)\s+(?:your|ur)\s+name|` +
		`who are you|who (r|are) u|tell me (about yourself|your name)|` +
		`introduce yourself|say your name|your name (is|please))\b`)},

	// A real farewell *is* the message, so this is anchored end to end.
	// Searched anywhere, "take care of the folder first" and "how do you say
	// goodbye in French" were both answered with a cheery sign-off instead of
	// being done, or answered.
	{Farewell, regexp.MustCompile(`(?i)^\s*(?:ok(?:ay)?|alright|well|thanks?|thank\s+you)?[,\s]*` +
		`(?:bye+|goodbye|good\s+bye|see\s+(?:you|ya|u)|take\s+care|ttyl|cya|farewell)` +
		`[,\s]*(?:aether|then|now|for\s+now|later|soon|guys)?[\s!.]*$`)},

	// The trailing filler run is what makes this cover how people actually
	// write. Anchored tight, "thanks so much for that" and "cheers mate" fell
	// through to GeneralChat — which answers a thank-you with a web search.
	//
	// That tail is an explicit vocabulary of politeness words and never `.*`:
	// a loose tail would swallow "thanks, now open Safari" and lose the
	// command inside it.
	{Acknowledgement, regexp.MustCompile(`(?i)^\s*(thanks?|thank\s+you|thx|ty|` +
		`ok(ay)?(\s+got\s+it)?|got\s+it|cool|nice\s*(one)?|great|` +
		`awesome|perfect|alright|sounds\s+(good|great)|sure|` +
		`yep|yup|nope|np|no\s+problem|cheers|appreciate\s+(it|that))` +
		`(?:\s+(?:so|very|much|a|lot|bunch|ton|again|man|mate|dude|buddy|` +
		`for|that|it|this|your|help|everything|thanks?|cool|nice|great|` +
		`perfect|awesome))*` +
		`\s*[.!]*\s*$`)},

	// Pure greeting, tolerating repeated letters (heyyyy) and fused words
	// (whatsup).
	{Greeting, regexp.MustCompile(`(?i)^\s*(` +
		`he+y+[!,\s]*|` + // hey, heyy, hey!
		`h+i+[!,\s]*|` + // hi, hii
		`he+llo+[!,\s]*|` + // hello, helloo
		`yo+[!,\s]*|` + // yo, yoo
		`w[ah]+[t\s']*s+[\s]*up[!,\s]*|` + // whatsup, what's up, wassup
		`s+u+p+[!,\s]*|` + // sup, supp
		`howdy[!,\s]*|hiya[!,\s]*|greetings[!,\s]*` +
		`)(aether|there|buddy|friend|bot|assistant)?[!.\s]*$`)},
}

// Classify sorts message into an intent, falling back to [GeneralChat].
func Classify(message string) Intent {
	for _, r := range rules {
		if r.pattern.MatchString(message) {
			return r.intent
		}
	}
	return GeneralChat
}
