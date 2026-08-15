// Package msgintent turns "text Sarah saying I'll be 10 late" into a
// structured send request.
//
// Ported from aether/message_intent.py. Two stages, cheapest first:
//
//  1. Regex grammar — covers the phrasings people actually use, costs nothing,
//     works offline, and is fully predictable. Predictability matters more here
//     than anywhere else in Aether: the output of this package decides what
//     text gets sent to a real person.
//  2. Model extraction — consulted only when the message *looks* like a send
//     request but no pattern matched, so ordinary chat never pays for a cloud
//     round-trip.
//
// Either way the caller still resolves the recipient and asks the user to
// confirm before anything is sent.
package msgintent

import (
	"log"
	"regexp"
	"strings"

	"github.com/azuredrive/aether/backend/skills"
)

// Channels a message may be sent over.
const (
	ChannelIMessage = "imessage"
	ChannelEmail    = "email"
)

// Extractor is the slice of the inference client used here.
//
// An interface rather than the concrete type: depending on the whole cloud
// client just to name a parameter would make this package impossible to test
// without one, and the model half is the part a test most needs to stub.
type Extractor interface {
	Available() bool
	// ExtractMessageIntent returns the model's parsed send request. The result
	// is validated exactly like a regex match before it is trusted.
	ExtractMessageIntent(task string) map[string]any
}

// Intent is a request to send Body to Recipient over Channel.
type Intent struct {
	Channel   string // "imessage" | "email"
	Recipient string // a name, phone number, or email as the user said it
	Body      string
	Subject   string
	Source    string // which stage produced this — for logging only
}

// Grammar fragments, assembled into the patterns below.
const (
	// prefix is optional politeness ahead of the verb.
	prefix = `(?:please\s+|can\s+you\s+|could\s+you\s+|would\s+you\s+|` +
		`i\s+want\s+you\s+to\s+|hey\s+aether[,\s]+|aether[,\s]+)?`

	// name is a short run of name-ish characters. Always non-greedy, so the
	// body separator that follows wins the earliest position it can.
	name = `(?P<name>[\w .'\-+@]{1,60}?)`

	// sep is what separates the recipient from the message body.
	sep = `(?:saying|that\s+says|to\s+say|telling\s+(?:them|him|her)|that|:|,)`

	textVerb = `(?:text|imessage|i-message|message|msg|dm|ping|shoot)`
	mailVerb = `(?:email|e-mail|mail)`

	// sendVerb heads the "<verb> <person> a <noun> saying …" shape. Kept
	// separate from textVerb so "shoot mom a text saying I landed" cannot be
	// parsed as a recipient literally named "mom a text".
	sendVerb = `(?:send|shoot|ping|dm|drop|fire\s+off|write|text|message)`

	nounText = `(?:text|message|imessage|sms|note|dm)`
	nounMail = `(?:email|e-mail|mail)`

	// adj is filler between the article and the noun: "a quick note".
	adj = `(?:quick\s+|short\s+|brief\s+|little\s+|fast\s+)?`
)

type pattern struct {
	re      *regexp.Regexp
	channel string
}

// patterns are ordered most-specific first: "send X an email saying Y" must not
// be eaten by the looser "send X … saying Y" form, which would read "an email"
// as part of the recipient's name.
var patterns = []pattern{
	// email X about SUBJECT saying BODY / email X saying BODY
	{regexp.MustCompile(`(?is)^\s*` + prefix + mailVerb + `\s+` + name + `\s+` +
		`(?:about\s+(?P<subject>.+?)\s+)?` + sep + `\s+(?P<body>.+)$`), ChannelEmail},

	// send an email to X about SUBJECT saying BODY
	{regexp.MustCompile(`(?is)^\s*` + prefix + sendVerb + `\s+(?:an?\s+)` + adj + nounMail +
		`\s+to\s+` + name + `\s+(?:about\s+(?P<subject>.+?)\s+)?` + sep + `\s+(?P<body>.+)$`), ChannelEmail},

	// send X an email about SUBJECT saying BODY
	{regexp.MustCompile(`(?is)^\s*` + prefix + sendVerb + `\s+` + name + `\s+(?:an?\s+)` + adj +
		nounMail + `\s+(?:about\s+(?P<subject>.+?)\s+)?` + sep + `\s+(?P<body>.+)$`), ChannelEmail},

	// text X "BODY" — an explicitly quoted body needs no separator word
	{regexp.MustCompile(`(?is)^\s*` + prefix + textVerb + `\s+` + name + `\s*[,:]?\s*` +
		`["“](?P<body>[^"”]+)["”]\s*$`), ChannelIMessage},

	// send a text to X saying BODY
	{regexp.MustCompile(`(?is)^\s*` + prefix + sendVerb + `\s+(?:an?\s+)` + adj + nounText +
		`\s+to\s+` + name + `\s+` + sep + `\s+(?P<body>.+)$`), ChannelIMessage},

	// send X a text saying BODY / shoot mom a quick note saying BODY
	{regexp.MustCompile(`(?is)^\s*` + prefix + sendVerb + `\s+` + name + `\s+(?:an?\s+)` + adj +
		nounText + `\s+` + sep + `\s+(?P<body>.+)$`), ChannelIMessage},

	// text X saying BODY / message X that BODY / text X: BODY
	{regexp.MustCompile(`(?is)^\s*` + prefix + textVerb + `\s+` + name + `\s*` + sep +
		`\s*(?P<body>.+)$`), ChannelIMessage},

	// tell X that BODY
	{regexp.MustCompile(`(?is)^\s*` + prefix + `tell\s+` + name + `\s+(?:that\s+|:\s*)(?P<body>.+)$`),
		ChannelIMessage},
}

// looksLikeSend is the cheap gate before the expensive stages. A message that
// does not start with a sending verb is never a send request, so chat pays
// nothing.
var looksLikeSend = regexp.MustCompile(`(?i)^\s*` + prefix +
	`(?:` + textVerb + `|` + mailVerb + `|send|tell|write)\b`)

// question catches "what should I text Sarah?" — a question about messaging,
// not an order to send one.
var question = regexp.MustCompile(`(?i)^\s*(?:what|how|why|who|when|where|which|should|can\s+i|do\s+i)\b`)

// selfDirected catches "tell me a joke", "send me the report" — a sending verb
// aimed back at the user. Caught here so these never cost a model round-trip.
var selfDirected = regexp.MustCompile(`(?i)^\s*` + prefix +
	`(?:` + textVerb + `|` + mailVerb + `|` + sendVerb + `|tell)\s+` +
	`(?:me|us|myself|him|her|them|someone|somebody|everyone|everybody|anyone)\b`)

var leadingFiller = regexp.MustCompile(`(?i)^(?:that\s+|to\s+say\s+|saying\s+)`)

// cleanBody tidies a captured body without rewriting what the user said.
//
// The line between tidying and rewriting is the whole caution here: this text
// is delivered verbatim under the user's name, so only framing comes off.
func cleanBody(raw string) string {
	body := strings.TrimSpace(raw)
	// A separator that leaked into the capture ("saying that I'm late").
	body = strings.TrimSpace(leadingFiller.ReplaceAllString(body, ""))
	// Surrounding quotes are framing, not content.
	runes := []rune(body)
	if len(runes) >= 2 &&
		strings.ContainsRune(`"“'`, runes[0]) &&
		strings.ContainsRune(`"”'`, runes[len(runes)-1]) {
		body = strings.TrimSpace(string(runes[1 : len(runes)-1]))
	}
	return body
}

// atHandleRE finds a trailing "at <handle>" clause inside a captured name —
// "Ayush at ayushdaskumar1@gmail.com". "at" is otherwise ordinary English
// inside the name grammar's charset, so the tail has to look like a real
// handle (checked against skills.LooksLikeHandle below) before it is
// trusted; "Stuart at work" must stay "Stuart at work" and go on to fail as
// a name Contacts cannot find, not silently become a broken recipient.
var atHandleRE = regexp.MustCompile(`(?i)^.+\s+at\s+(\S+)$`)

// preferExplicitHandle prefers an address or number named after "at" over
// the words that led up to it.
//
// name's own grammar has no notion of "at ADDRESS" — the charset that
// captures a person's name also happily captures "Ayush at
// ayushdaskumar1@gmail.com" as one blob, because '@' and '.' are name
// characters too. Nothing downstream can recover from that: Contacts has no
// card literally named "Ayush at ayushdaskumar1@gmail.com", so a plainly
// well-formed request failed exactly like a typo would. The address is
// right there in what was captured; this only has to notice it.
func preferExplicitHandle(name string) string {
	m := atHandleRE.FindStringSubmatch(name)
	if m == nil {
		return name
	}
	if skills.LooksLikeHandle(m[1]) != "" {
		return m[1]
	}
	return name
}

// build validates the captured pieces and assembles an intent.
func build(channel, name, body, subject, source string) (Intent, bool) {
	recipient := preferExplicitHandle(strings.Trim(strings.TrimSpace(name), ".,!?"))
	cleaned := cleanBody(body)

	if recipient == "" || cleaned == "" {
		return Intent{}, false
	}
	if !skills.IsAddressable(recipient) {
		// "tell me a joke", "send us an update" — grammatically a match, but
		// there is nobody to address.
		log.Printf("[aether] rejecting non-addressable recipient %q", recipient)
		return Intent{}, false
	}

	return Intent{
		Channel:   channel,
		Recipient: recipient,
		Body:      cleaned,
		Subject:   strings.TrimSpace(subject),
		Source:    source,
	}, true
}

// ExtractByPattern is stage 1: match the task against the regex grammar.
func ExtractByPattern(task string) (Intent, bool) {
	for _, p := range patterns {
		m := p.re.FindStringSubmatch(task)
		if m == nil {
			continue
		}
		intent, ok := build(p.channel,
			group(p.re, m, "name"), group(p.re, m, "body"), group(p.re, m, "subject"), "regex")
		if ok {
			log.Printf("[aether] message intent (regex): channel=%s recipient=%q body=%q",
				intent.Channel, intent.Recipient, intent.Body)
			return intent, true
		}
	}
	return Intent{}, false
}

// LooksLikeSendRequest reports whether this message is worth spending an
// extraction attempt on.
func LooksLikeSendRequest(task string) bool {
	if !looksLikeSend.MatchString(task) {
		return false
	}
	return !question.MatchString(task) && !selfDirected.MatchString(task)
}

// Extract pulls a send request out of task, or reports false.
//
// thinker is consulted only when the task looks like a send request the regex
// grammar could not parse, and its answer is validated exactly like a regex
// match before being trusted — a model is not permitted to name a recipient
// that build would have rejected.
func Extract(task string, thinker Extractor) (Intent, bool) {
	task = strings.TrimSpace(task)
	if task == "" || !LooksLikeSendRequest(task) {
		return Intent{}, false
	}

	if intent, ok := ExtractByPattern(task); ok {
		return intent, true
	}

	if thinker == nil || !thinker.Available() {
		log.Printf("[aether] task looks like a send request but no pattern matched: %q", task)
		return Intent{}, false
	}

	log.Printf("[aether] no pattern matched %q — asking the model to extract the request", task)
	data := thinker.ExtractMessageIntent(task)
	if data == nil {
		return Intent{}, false
	}
	if isMessage, _ := data["is_message"].(bool); !isMessage {
		log.Print("[aether] the model judged this not to be a send request")
		return Intent{}, false
	}

	channel := strings.ToLower(strings.TrimSpace(str(data["channel"])))
	if channel != ChannelIMessage && channel != ChannelEmail {
		// An unrecognised channel falls back to a text rather than failing:
		// iMessage reaches an email handle too, so it is the recoverable
		// direction to be wrong in.
		channel = ChannelIMessage
	}

	intent, ok := build(channel, str(data["recipient"]), str(data["body"]),
		str(data["subject"]), "model")
	if ok {
		log.Printf("[aether] message intent (model): channel=%s recipient=%q body=%q",
			intent.Channel, intent.Recipient, intent.Body)
	}
	return intent, ok
}

func str(v any) string {
	s, _ := v.(string)
	return s
}

// group returns a named capture, or "".
//
// Go indexes submatches positionally, so the name has to be looked up. Getting
// this wrong would silently return the whole match — which here means sending
// the user's entire sentence as the message body.
func group(re *regexp.Regexp, match []string, name string) string {
	for i, n := range re.SubexpNames() {
		if n == name && i < len(match) {
			return match[i]
		}
	}
	return ""
}
