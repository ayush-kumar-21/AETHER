// Package claims spots the checkable factual claims in a message.
//
// The fifth instance of this codebase's deterministic-then-model idiom, and the
// most conservative of them. It exists so that a question built on a false
// premise reaches the retrieval path without the user having to say "search the
// web" — today "why does the moon cause earthquakes" is answered as though the
// moon caused earthquakes.
//
// Precision over recall, harder here than anywhere else in the repo. A missed
// claim leaves exactly today's behaviour, which is survivable. A false one has
// Aether lecture someone who was right, and that failure is invisible: there is
// no stalled task, no error, no log line — just an assistant that has become
// tiresome to talk to.
package claims

import (
	"regexp"
	"strings"

	"github.com/azuredrive/aether/backend/config"
	"github.com/azuredrive/aether/backend/facts"
)

// Kind distinguishes the two shapes worth checking.
type Kind int

const (
	// Assertion is a declarative statement about the world.
	Assertion Kind = iota
	// FalsePremise is a question that presupposes its own subject. A "why"
	// question cannot be answered honestly if its premise is false.
	FalsePremise
)

func (k Kind) String() string {
	if k == FalsePremise {
		return "false premise"
	}
	return "assertion"
}

// Claim is one checkable span.
type Claim struct {
	Text string
	Kind Kind
}

// deictic lists the subjects that point at this conversation rather than at the
// world: the speaker, and whatever was just said. Nothing with one of these as
// its subject has anything in it a search could check.
//
// "there" is in the list at a known cost — "there are nine planets" is a real
// claim — because it is also how people say "there is no way that worked", and
// that ambiguity is not resolvable with a regex. Ambiguous goes the safe way.
const deictic = `(?:i|me|my|mine|myself|we|us|our|ours|` +
	`it|its|this|that|these|those|there|they|them|their)`

// causalAux is the auxiliary set that makes "why …" presuppose its subject.
const causalAux = `(?:does|do|did|is|are|was|were|can|could|will|would)`

// opener is the throat-clearing people put in front of a reply. It is skipped
// over rather than treated as a subject: "actually the capital is Canberra" is
// a claim, while "actually that was wrong" is feedback.
const opener = `(?:ok|okay|yeah|yep|yes|no|nope|nah|sure|thanks|thx|hmm|huh|` +
	`well|oh|ah|um|erm|sorry|wait|hold\s+on|hang\s+on|` +
	`actually|anyway|alright|cool|nice|wow|lol|hey|hi|hello)`

// assertionRE matches a declarative statement of external fact.
//
// Anchored at the start: a claim embedded mid-sentence is usually subordinate
// ("i think the capital is Sydney, but check") and hedged claims are not worth
// correcting. The subject must not open with a first-person pronoun — that is
// the personal case, handled separately and more strictly below.
var assertionRE = regexp.MustCompile(`(?i)^\s*(?:the|a|an)?\s*` +
	`([a-z][a-z0-9'’\- ]{2,60}?)\s+` +
	`(?:is|are|was|were|has|have|causes?|means?|equals?)\s+` +
	`(?:the\s+|a\s+|an\s+)?[a-z0-9]`)

// falsePremiseRE matches a question that asserts its own subject.
//
// "why does X ..." cannot be answered without accepting that X happens. The
// same is not true of "how do I X" or "what is X", which is why only the causal
// interrogatives are here.
//
// The design also lists "since X, …" as a presupposing form. It is not here: the
// causal "since the moon causes earthquakes, when is the next one" is
// indistinguishable by pattern from the temporal "since last week the printer
// has not worked", and a genuinely ambiguous case does not match. "since" is
// still recognised in [deicticSubject], where it only ever suppresses.
var falsePremiseRE = regexp.MustCompile(`(?i)^\s*(?:so\s+)?` +
	`(?:why\s+` + causalAux + `|how\s+come)\b`)

// hedged marks a message that already doubts itself. Correcting a user who said
// "i think" is answering a question they did not ask.
var hedged = regexp.MustCompile(`(?i)\b(?:i\s+think|i\s+believe|maybe|perhaps|` +
	`probably|might\s+be|not\s+sure|is\s+it\s+true|am\s+i\s+right|correct\s+me)\b`)

// deicticSubject opens a statement — or a why-question — about the speaker or
// about the exchange so far, rather than about the world.
//
// The interrogative head is optional and part of this pattern rather than a
// second one because the subject slot moves: "that was wrong" and "why is that
// wrong" are the same message with the same non-subject, and both would
// otherwise satisfy the two patterns above.
var deicticSubject = regexp.MustCompile(`(?i)^\s*(?:` + opener + `,?\s+)*` +
	`(?:(?:why\s+` + causalAux + `|how\s+come|since)\s+)?` + deictic + `\b`)

// addressed marks a message aimed at Aether rather than at the world, wherever
// the pronoun sits: "the answer you gave me was wrong" is feedback with a
// perfectly well-formed assertion around it.
//
// Anywhere rather than at the subject because a claim about the world almost
// never says "you", so the recall this costs is close to nothing and it catches
// the one case that matters most — the user telling Aether it was wrong.
var addressed = regexp.MustCompile(`(?i)\b(?:you|your|yours)\b`)

// questionOrCommand marks an information request or an instruction. A question
// asserts nothing, and neither does an imperative: "text sarah that we are
// running late" is a message to send, not a claim about Sarah.
//
// The bare auxiliaries are the yes/no question openers. "is the great wall
// visible from space" contains the same words as the false premise and asserts
// none of them.
var questionOrCommand = regexp.MustCompile(`(?i)^\s*(?:` +
	`what|who|whom|when|where|which|whose|` +
	`how\s+(?:do|does|did|can|could|would|should|much|many|long|far|old|often)|` +
	`is|are|was|were|am|do|does|did|can|could|should|would|will|has|have|had|` +
	`tell|explain|describe|define|list|compare|summarise|summarize|` +
	`please|open|launch|start|run|show|close|quit|click|type|press|take|` +
	`text|message|send|email|call|remind|set|play|search|find|google|look|` +
	`write|create|make|add|delete|remove|move|copy|paste|check|` +
	// A subordinate opener. The clause after it is context or a complaint, and
	// assertionRE would otherwise swallow the whole clause as its subject:
	// "since last week the printer has not worked" parses as "X has Y".
	`since|because|if|unless|although|though|while|after|before` +
	`)\b`)

// progressive marks "X is doing Y" — something in motion, which in a chat
// message is nearly always somebody's plans ("sarah is coming over tomorrow")
// rather than a durable fact. Correcting one of those is the worst version of
// this package's failure mode.
//
// Narrowed to the continuous form only. The passive keeps working, which
// matters: "python was released in 2005" is the second of the two assertions
// this package is for.
var progressive = regexp.MustCompile(`(?i)\b(?:is|are|was|were)\s+(?:not\s+)?[a-z]+ing\b`)

// nowAnchored marks a statement indexed to the speaker's present: "the deadline
// is next friday", "the wifi is slow again today". These are claims about the
// user's world, and a search engine has nothing to say about them.
//
// The discriminator is that a checkable fact about the world is timeless. The
// only recall this costs is a fact that happens to mention today, and losing
// those is the cheap direction.
var nowAnchored = regexp.MustCompile(`(?i)\b(?:today|tonight|tomorrow|yesterday|` +
	`this\s+(?:morning|afternoon|evening|week|weekend|month|year)|` +
	`last\s+(?:night|week|weekend|month|year)|` +
	`next\s+(?:week|weekend|month|year|\w+day)|` +
	`right\s+now|just\s+now|so\s+far|again|still|already)\b`)

// Detect reports the checkable claims in text, or nil.
func Detect(text string) []Claim {
	trimmed := strings.TrimSpace(text)
	if len(strings.Fields(trimmed)) < config.ClaimMinWords {
		return nil
	}
	// A statement about the user is not a claim about the world. Correcting one
	// would be both wrong and offensive, and facts already knows this shape.
	if facts.IsPersonal(trimmed) || deicticSubject.MatchString(trimmed) {
		return nil
	}
	if addressed.MatchString(trimmed) || hedged.MatchString(trimmed) {
		return nil
	}

	// False premise is checked first: "why is X Y" satisfies the assertion
	// pattern too, and the premise reading is the more precise of the two.
	if falsePremiseRE.MatchString(trimmed) {
		return []Claim{{Text: trimmed, Kind: FalsePremise}}
	}
	if questionOrCommand.MatchString(trimmed) || progressive.MatchString(trimmed) {
		return nil
	}
	if nowAnchored.MatchString(trimmed) {
		return nil
	}
	// ponytail: what is left through here is "the X is Y" with a definite
	// subject, which still covers "the printer has not worked" as well as "the
	// capital of Australia is Sydney" — nothing in the sentence distinguishes
	// the user's world from the world. config.ClaimMinWords is the knob if that
	// residue turns out to be noisy in practice; a subject whitelist is the
	// upgrade if it does not.
	if assertionRE.MatchString(trimmed) {
		return []Claim{{Text: trimmed, Kind: Assertion}}
	}
	return nil
}
