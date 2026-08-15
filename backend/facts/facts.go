// Package facts extracts durable facts and memory commands from what the user
// says.
//
// Ported from aether/fact_extraction.py. It mirrors the regex-grammar approach
// of package msgintent: match a small set of unambiguous phrasings
// deterministically, before any model is involved.
//
// Precision is weighted far above recall here, and deliberately so. A missed
// fact costs nothing — the user can restate it. A *wrong* fact persists across
// every future session and silently corrupts answers that look confident, and
// the user has no obvious way to discover why Aether now believes their sister
// is called "tired". So the patterns only fire on statements where the user
// plainly asserted the fact, questions are refused outright, and no model is
// asked to guess: an LLM extractor would happily invent a plausible fact from
// an ambiguous sentence, which is exactly the failure this package must not
// have.
package facts

import (
	"log"
	"regexp"
	"strings"
)

// MaxValueChars caps a stored value. A capture longer than this has almost
// certainly swallowed a following clause.
const MaxValueChars = 200

// Action is a direct instruction about memory itself, rather than a fact.
type Action int

const (
	// None means the message was not a memory instruction.
	None      Action = iota
	RecallAll        // "what do you remember about me?"
	ForgetAll        // "forget everything"
	ForgetOne        // "forget my phone number"
)

// Command is a recognised memory instruction, with its target for ForgetOne.
type Command struct {
	Action Action
	Target string
}

// Fact is something the user stated, ready to hand to the memory store.
type Fact struct {
	Kind   string
	Key    string
	Value  string
	Source string
}

// ---------------------------------------------------------------------------
// Guards
// ---------------------------------------------------------------------------

// question anchors at the start, which is right for deciding whether a sentence
// *asserts* a fact. "what is my name?" states nothing — it asks. Without this
// guard the relationship pattern below would happily store name = "my name".
var question = regexp.MustCompile(`(?i)^\s*(?:what|whats|what's|who|whose|when|where|which|why|how|do|does|did|` +
	`can|could|is|are|am|was|were|will|would|should|tell\s+me)\b`)

// junkValues are never a real answer, and are usually produced by a partial
// match.
var junkValues = regexp.MustCompile(`(?i)^(?:a|an|the|my|your|it|that|this|there|here|not|no|yes|ok|okay|` +
	`going|doing|feeling|sure|fine)$`)

const relations = `mom|mum|mother|dad|father|brother|sister|wife|husband|partner|` +
	`girlfriend|boyfriend|son|daughter|boss|manager|friend|roommate|` +
	`colleague|doctor|landlord`

var (
	whitespace     = regexp.MustCompile(`\s+`)
	trailingClause = regexp.MustCompile(`(?i)\s+(?:and|but|so|because|although)\s+`)
	slugWords      = regexp.MustCompile(`[a-z0-9]+`)
)

// cleanValue normalises a captured value: strips filler, quotes and trailing
// marks.
func cleanValue(raw string) string {
	value := strings.TrimSpace(whitespace.ReplaceAllString(raw, " "))
	value = strings.Trim(value, "\"'“”‘’")
	value = strings.TrimRight(value, ".,;:!?")
	// Drop a trailing clause the pattern over-captured ("Priya and she lives…").
	if loc := trailingClause.FindStringIndex(value); loc != nil {
		value = value[:loc[0]]
	}
	value = strings.TrimSpace(value)
	// Runes, not bytes: a name cut mid-character would be stored as invalid
	// UTF-8 and read back mangled forever.
	if runes := []rune(value); len(runes) > MaxValueChars {
		value = string(runes[:MaxValueChars])
	}
	return value
}

// slug builds a stable key fragment from free text.
func slug(text string) string {
	words := slugWords.FindAllString(strings.ToLower(text), -1)
	if len(words) > 4 {
		words = words[:4]
	}
	if len(words) == 0 {
		return "note"
	}
	return strings.Join(words, "_")
}

// ---------------------------------------------------------------------------
// Fact grammar
//
// An empty key means "derive it from the match", handled per-rule below.
// ---------------------------------------------------------------------------

type rule struct {
	pattern *regexp.Regexp
	kind    string
	key     string
}

var factRules = []rule{
	// --- Identity ---
	{regexp.MustCompile(`(?i)\bmy\s+name(?:'s|\s+is)\s+(?P<value>[\w .'\-]{2,60})`),
		"identity", "user.name"},
	{regexp.MustCompile(`(?i)\b(?:call\s+me|i\s+go\s+by)\s+(?P<value>[\w .'\-]{2,60})`),
		"identity", "user.name"},

	// --- Contact details ---
	{regexp.MustCompile(`(?i)\bmy\s+e-?mail(?:\s+address)?(?:'s|\s+is)\s+(?P<value>\S+@\S+)`),
		"identity", "user.email"},
	{regexp.MustCompile(`(?i)\bmy\s+(?:phone|mobile|cell)(?:\s+number)?(?:'s|\s+is)\s+(?P<value>[\d +()\-]{6,25})`),
		"identity", "user.phone"},
	{regexp.MustCompile(`(?i)\bmy\s+birthday(?:'s|\s+is)\s+(?P<value>[\w ,]{3,40})`),
		"identity", "user.birthday"},

	// --- Situation ---
	{regexp.MustCompile(`(?i)\bi\s+(?:live|am\s+based|'m\s+based)\s+in\s+(?P<value>[\w .'\-]{2,60})`),
		"identity", "user.location"},
	{regexp.MustCompile(`(?i)\bi\s+work\s+(?:at|for)\s+(?P<value>[\w .'&\-]{2,60})`),
		"identity", "user.employer"},
	{regexp.MustCompile(`(?i)\bi\s+work\s+as\s+(?:an?\s+)?(?P<value>[\w .'\-]{2,60})`),
		"identity", "user.job"},

	// --- Relationships: key derived from the relation word ---
	{regexp.MustCompile(`(?i)\bmy\s+(?P<rel>` + relations + `)(?:'s\s+name)?(?:'s|\s+is)\s+(?P<value>[\w .'\-]{2,60})`),
		"contact", ""},

	// --- Preferences ---
	{regexp.MustCompile(`(?i)\bi\s+(?:really\s+)?(?:prefer|like|love|enjoy)\s+(?P<value>[\w .'\-]{3,80})`),
		"preference", ""},
	{regexp.MustCompile(`(?i)\bi\s+(?:hate|dislike|can'?t\s+stand|don'?t\s+like)\s+(?P<value>[\w .'\-]{3,80})`),
		"preference", ""},
}

// remember captures an explicit instruction — the highest-value signal, since
// the user asked for it by name.
var remember = regexp.MustCompile(`(?is)\b(?:remember|note|keep\s+in\s+mind|don'?t\s+forget)\s*` +
	`(?:that\s+|this[:,]?\s*|:\s*)?(?P<value>.{3,200})`)

// rememberInstruction is the connective that marks "remember" as an
// instruction rather than a query.
var rememberInstruction = regexp.MustCompile(
	`(?i)\b(?:remember|note|keep\s+in\s+mind|don'?t\s+forget)\s*(?:that\b|to\b|this\b|:)`)

// rememberLeads is the verb simply leading the message, which is what an
// imperative looks like ("remember my flight is at 6").
//
// One of the two is required. Matched bare, "I don't remember what I did
// yesterday" read as an order to store a note called "what I did yesterday" —
// and a wrong fact is permanent, invisible to the user, and repeated back with
// confidence.
var rememberLeads = regexp.MustCompile(`(?i)^\s*(?:please\s+|can\s+you\s+|could\s+you\s+|would\s+you\s+|also\s+|` +
	`and\s+|oh\s+|hey\s+aether[,\s]+|aether[,\s]+)*` +
	`(?:remember|note|keep\s+in\s+mind|don'?t\s+forget)\b`)

// negativePref catches a dislike, which must be stored as a dislike rather
// than silently as a preference.
var negativePref = regexp.MustCompile(`(?i)\b(?:hate|dislike|can'?t\s+stand|don'?t\s+like)\b`)

// ---------------------------------------------------------------------------
// Memory command grammar
// ---------------------------------------------------------------------------

var cmdRecall = regexp.MustCompile(`(?i)\b(?:what\s+do\s+you\s+(?:remember|know)(?:\s+about\s+me)?|` +
	`what'?s\s+in\s+your\s+memory|list\s+(?:what\s+you\s+know|your\s+memory)|` +
	`show\s+(?:me\s+)?your\s+memory)\b`)

// cmdForgetAll requires an explicit totality word: a bare "forget it" is a
// dismissal, and wiping a user's memory because they shrugged is unrecoverable.
var cmdForgetAll = regexp.MustCompile(`(?i)\b(?:forget|clear|wipe|erase|delete|reset)\s+` +
	`(?:everything|all(?:\s+of)?(?:\s+it)?|your\s+memory|my\s+data|` +
	`all\s+you\s+know|what\s+you\s+know)\b`)

// cmdForgetOne is anchored to the start of the message, because this is the one
// command that destroys data and there is no undo.
//
// Searched anywhere, "I always forget my keys at home" and "how do I forget
// about someone" both read as an order to delete a stored fact, and the user is
// never told which one went. As an imperative, "forget my phone number" leads
// the sentence.
//
// "drop" is deliberately absent: it reads as a memory verb but is far more
// often part of a real action ("drop the file into Trash").
var cmdForgetOne = regexp.MustCompile(`(?i)^\s*(?:please\s+|can\s+you\s+|could\s+you\s+|aether[,\s]+)*` +
	`(?:forget|erase)\s+(?:that\s+|about\s+|my\s+|the\s+)?(?P<target>.{2,80})`)

// DetectCommand returns a Command when task is about memory itself.
func DetectCommand(task string) Command {
	if cmdRecall.MatchString(task) {
		return Command{Action: RecallAll}
	}
	// Checked before the single-item form so "forget everything" is not read as
	// forgetting a thing called "everything".
	if cmdForgetAll.MatchString(task) {
		return Command{Action: ForgetAll}
	}
	if m := cmdForgetOne.FindStringSubmatch(task); m != nil {
		target := cleanValue(group(cmdForgetOne, m, "target"))
		if target != "" && !junkValues.MatchString(target) {
			return Command{Action: ForgetOne, Target: target}
		}
	}
	return Command{Action: None}
}

// ---------------------------------------------------------------------------
// Personal-scope detection
// ---------------------------------------------------------------------------

// personal marks a message as being about the user rather than the world.
//
// A possessive is the reliable marker: "my sister is Priya" is about the user,
// while "I want to know how photosynthesis works" is not, despite the "I". Bare
// first-person pronouns are therefore excluded — treating every "I" as personal
// would silently disable web retrieval for ordinary questions.
var personal = regexp.MustCompile(`(?i)\b(?:my|mine|myself)\b|` +
	`\bi\s*(?:'m|\s+am|\s+was)\b|` +
	`\bi\s+(?:live|work|like|love|hate|prefer|enjoy|dislike|own|use)\b`)

// ContainsQuestion reports whether task asks something, wherever the question
// sits.
//
// Looser than the assertion guard on purpose: "my name is Ayush, what's the
// weather?" states a fact *and* asks, and must still reach the model rather
// than being answered with a bare confirmation that the name was stored.
func ContainsQuestion(task string) bool {
	return strings.Contains(task, "?") || question.MatchString(task)
}

// IsPersonal reports whether task is about the user rather than the world.
//
// Callers use this to suppress web retrieval. Searching the internet for "my
// sister is Priya" returns strangers' family trivia, and grounding an answer in
// it is worse than not searching at all: the reply arrives with citations that
// make invented detail look sourced.
func IsPersonal(task string) bool { return personal.MatchString(task) }

// selfReferential marks a message asking about *this conversation* rather than
// about the world.
//
// Deliberately anchored on a first- or second-person pronoun. A bare "the
// previous question" is genuinely ambiguous — it is also the name of a
// parliamentary motion, and answering that one from the web is correct — so
// only the possessive and verb forms count. Precision over recall, as
// everywhere else in this package: a missed match costs a needless search, a
// false one refuses to answer a real question about the world.
var selfReferential = regexp.MustCompile(`(?i)\b(?:` +
	`what\s+(?:did|was|were)\s+(?:i|you|we)\s+(?:just\s+)?(?:ask|asking|say|saying|said|talk|talking|discuss|discussing)` + `|` +
	`what\s+have\s+(?:i|we)\s+(?:asked|said)` + `|` +
	`my\s+(?:previous|last|first|earlier|original)\s+(?:question|message|prompt|request|task)` + `|` +
	`(?:your|the)\s+(?:previous|last)\s+(?:answer|reply|response)` + `|` +
	`repeat\s+(?:that|what\s+you\s+said|your\s+answer)` + `|` +
	`say\s+that\s+again` + `|` +
	`earlier\s+i\s+(?:asked|said)` +
	`)`)

// AboutThisConversation reports whether task asks about the exchange so far
// rather than about the world.
//
// A third suppression signal beside [IsPersonal] and a memory hit. "What did I
// just ask" has an answer in the conversation log and none on the internet;
// without this it was sent to a search engine, and "what was my previous
// question" came back with an explanation of parliamentary procedure.
func AboutThisConversation(task string) bool { return selfReferential.MatchString(task) }

// Extract returns every durable fact task plainly states.
//
// Returns nothing for questions, commands and small talk — the common case, and
// the one where staying silent is correct.
func Extract(task string) []Fact {
	text := strings.TrimSpace(task)
	if text == "" {
		return nil
	}

	var out []Fact

	// An explicit "remember X" is stored verbatim: the user chose the wording,
	// so paraphrasing it into a key/value pair would only lose information. But
	// the verb alone is not the signal — "what do you remember about me" and "I
	// don't remember what I did" both contain it and instruct nothing. The
	// instruction has to lead the message or carry a connective.
	if m := remember.FindStringSubmatch(text); m != nil &&
		(rememberLeads.MatchString(text) || rememberInstruction.MatchString(text)) {
		value := cleanValue(group(remember, m, "value"))
		if value != "" && !junkValues.MatchString(value) {
			out = append(out, Fact{
				Kind: "note", Key: "note." + slug(value), Value: value, Source: text,
			})
		}
	}

	// Questions assert nothing.
	if question.MatchString(text) {
		return out
	}

	for _, r := range factRules {
		m := r.pattern.FindStringSubmatch(text)
		if m == nil {
			continue
		}

		value := cleanValue(group(r.pattern, m, "value"))
		if value == "" || junkValues.MatchString(value) {
			continue
		}

		key := r.key
		switch {
		case key != "":
			// Fixed key.
		case r.kind == "contact":
			key = "contact." + strings.ToLower(group(r.pattern, m, "rel"))
		default:
			// Preferences key off the thing itself, so a later "I hate X"
			// replaces the earlier "I like X" instead of storing both.
			polarity := "likes"
			if negativePref.MatchString(m[0]) {
				polarity = "dislikes"
			}
			key = "preference." + polarity + "_" + slug(value)
			value = polarity + " " + value
		}

		out = append(out, Fact{Kind: r.kind, Key: key, Value: value, Source: text})
	}

	if len(out) > 0 {
		keys := make([]string, len(out))
		for i, f := range out {
			keys[i] = f.Key
		}
		log.Printf("[aether] extracted %d fact(s): %v", len(out), keys)
	}
	return out
}

// group returns the named capture from a match, or "".
//
// Go indexes submatches positionally, so the name has to be looked up. Wrapped
// because getting it wrong silently returns the whole match instead of the
// capture, which would store an entire sentence as somebody's name.
func group(re *regexp.Regexp, match []string, name string) string {
	for i, n := range re.SubexpNames() {
		if n == name && i < len(match) {
			return match[i]
		}
	}
	return ""
}
