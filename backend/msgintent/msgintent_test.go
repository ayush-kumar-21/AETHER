// Send-request parsing.
//
// This grammar decides whether Aether sends something that leaves the machine.
// A false positive mails a stranger, so the refusal cases carry the weight.
package msgintent

import (
	"reflect"
	"testing"
)

func TestParsesSendRequests(t *testing.T) {
	cases := []struct{ task, channel, recipient, body string }{
		{"text Priya saying I'm running late", ChannelIMessage, "Priya", "I'm running late"},
		{"imessage Priya that I'm running late", ChannelIMessage, "Priya", "I'm running late"},
		{"email bob@example.com that the report is ready", ChannelEmail,
			"bob@example.com", "the report is ready"},
		{`text Priya "on my way"`, ChannelIMessage, "Priya", "on my way"},
		{"shoot mom a quick note saying I landed", ChannelIMessage, "mom", "I landed"},
		{"tell Priya that dinner is at 8", ChannelIMessage, "Priya", "dinner is at 8"},
	}
	for _, c := range cases {
		t.Run(c.task, func(t *testing.T) {
			intent, ok := ExtractByPattern(c.task)
			if !ok {
				t.Fatalf("%q was not parsed", c.task)
			}
			if intent.Channel != c.channel {
				t.Errorf("channel = %q, want %q", intent.Channel, c.channel)
			}
			if intent.Recipient != c.recipient {
				t.Errorf("recipient = %q, want %q", intent.Recipient, c.recipient)
			}
			if intent.Body != c.body {
				t.Errorf("body = %q, want %q", intent.Body, c.body)
			}
			if intent.Source != "regex" {
				t.Errorf("source = %q, want regex", intent.Source)
			}
		})
	}
}

func TestParsedChannelIsAlwaysOneTheSenderUnderstands(t *testing.T) {
	intent, ok := ExtractByPattern("text Priya saying hello")
	if !ok {
		t.Fatal("not parsed")
	}
	if intent.Channel != ChannelIMessage && intent.Channel != ChannelEmail {
		t.Errorf("channel = %q, which no sender handles", intent.Channel)
	}
}

func TestQuestionsAndNonRequestsAreRefused(t *testing.T) {
	// Asking *about* messaging must never actually send a message.
	for _, task := range []string{
		"what is the weather",
		"how do i send an email",
		"should i text Priya",
		"open safari",
		"",
	} {
		if _, ok := ExtractByPattern(task); ok {
			t.Errorf("%q was parsed as a send request", task)
		}
	}
}

func TestSelfDirectedRequestsAreRefused(t *testing.T) {
	// "tell me a joke" is grammatically a send request with nobody to address.
	for _, task := range []string{
		"tell me a joke",
		"send me the report",
		"email me the summary",
		"text them that I'm late",
	} {
		if LooksLikeSendRequest(task) {
			t.Errorf("%q was treated as worth extracting", task)
		}
	}
}

func TestLooksLikeSendRequest(t *testing.T) {
	accepted := []string{"text Priya saying hi", "email bob@example.com that it's done"}
	for _, task := range accepted {
		if !LooksLikeSendRequest(task) {
			t.Errorf("%q was rejected by the gate", task)
		}
	}
	rejected := []string{"what is the weather", "how do i text someone", ""}
	for _, task := range rejected {
		if LooksLikeSendRequest(task) {
			t.Errorf("%q passed the gate", task)
		}
	}
}

// ---------------------------------------------------------------------------
// Model fallback
// ---------------------------------------------------------------------------

// stubExtractor satisfies Extractor without a network.
type stubExtractor struct {
	payload   map[string]any
	available bool
	calls     []string
}

func (s *stubExtractor) Available() bool { return s.available }

func (s *stubExtractor) ExtractMessageIntent(task string) map[string]any {
	s.calls = append(s.calls, task)
	return s.payload
}

// unparseable looks like a send request but no regex rule can parse it — the
// only route that reaches the model-backed fallback.
const unparseable = "text Priya about the thing tomorrow"

func TestModelResultIsUsedWhenNoPatternMatches(t *testing.T) {
	stub := &stubExtractor{available: true, payload: map[string]any{
		"is_message": true, "channel": "imessage",
		"recipient": "Priya", "body": "about the thing tomorrow",
	}}
	intent, ok := Extract(unparseable, stub)
	if !ok {
		t.Fatal("the model result was not used")
	}
	if intent.Recipient != "Priya" || intent.Source != "model" {
		t.Errorf("got %+v", intent)
	}
	if !reflect.DeepEqual(stub.calls, []string{unparseable}) {
		t.Errorf("calls = %v", stub.calls)
	}
}

func TestAnUnavailableExtractorIsNeverCalled(t *testing.T) {
	// No token configured means no round-trip, not a failed one.
	stub := &stubExtractor{available: false, payload: map[string]any{"is_message": true}}
	if _, ok := Extract(unparseable, stub); ok {
		t.Error("extracted without an available model")
	}
	if len(stub.calls) != 0 {
		t.Errorf("an unavailable extractor was called: %v", stub.calls)
	}
}

func TestANegativeVerdictIsRespected(t *testing.T) {
	stub := &stubExtractor{available: true, payload: map[string]any{"is_message": false}}
	if _, ok := Extract(unparseable, stub); ok {
		t.Error("sent despite the model saying this was not a send request")
	}
}

func TestAnEmptyPayloadIsRefused(t *testing.T) {
	stub := &stubExtractor{available: true, payload: nil}
	if _, ok := Extract(unparseable, stub); ok {
		t.Error("extracted from an empty payload")
	}
}

func TestAnUnknownChannelFallsBackToIMessage(t *testing.T) {
	// A hallucinated channel must not reach the sender unvalidated.
	stub := &stubExtractor{available: true, payload: map[string]any{
		"is_message": true, "channel": "carrier-pigeon",
		"recipient": "Priya", "body": "hello",
	}}
	intent, ok := Extract(unparseable, stub)
	if !ok {
		t.Fatal("not extracted")
	}
	if intent.Channel != ChannelIMessage {
		t.Errorf("channel = %q, want a fallback to imessage", intent.Channel)
	}
}

func TestAModelNamedRecipientIsStillValidated(t *testing.T) {
	// The model gets no more latitude than a regex match: a recipient that
	// build would reject must be rejected here too, or "tell me a joke"
	// reaches the sender because a model said it was a message.
	stub := &stubExtractor{available: true, payload: map[string]any{
		"is_message": true, "channel": "imessage",
		"recipient": "me", "body": "hello",
	}}
	if _, ok := Extract(unparseable, stub); ok {
		t.Error("a non-addressable recipient from the model was accepted")
	}
}

func TestTheModelIsNotConsultedWhenAPatternAlreadyMatched(t *testing.T) {
	// The regex grammar is authoritative; the model is only a fallback.
	stub := &stubExtractor{available: true, payload: map[string]any{
		"is_message": true, "recipient": "Wrong", "body": "wrong",
	}}
	intent, ok := Extract("text Priya saying I'm running late", stub)
	if !ok {
		t.Fatal("not extracted")
	}
	if intent.Recipient != "Priya" || intent.Source != "regex" {
		t.Errorf("got %+v, want the regex result", intent)
	}
	if len(stub.calls) != 0 {
		t.Errorf("the model was consulted unnecessarily: %v", stub.calls)
	}
}

func TestANonSendRequestNeverReachesTheModel(t *testing.T) {
	stub := &stubExtractor{available: true, payload: map[string]any{"is_message": true}}
	if _, ok := Extract("what is the weather", stub); ok {
		t.Error("ordinary chat was extracted as a send request")
	}
	if len(stub.calls) != 0 {
		t.Errorf("ordinary chat cost a model round-trip: %v", stub.calls)
	}
}

func TestAnAddressNamedAfterAtWinsOverTheWordsBeforeIt(t *testing.T) {
	// "Ayush at ayushdaskumar1@gmail.com" has no Contacts card by that literal
	// name — the address after "at" is what the user actually meant, and
	// skills.ResolveRecipients already knows how to address a raw handle
	// directly, with no Contacts lookup at all.
	intent, ok := ExtractByPattern("email Ayush at ayushdaskumar1@gmail.com saying I'm running late")
	if !ok {
		t.Fatal("not parsed")
	}
	if intent.Recipient != "ayushdaskumar1@gmail.com" {
		t.Errorf("recipient = %q, want the address", intent.Recipient)
	}
}

func TestAtIsOrdinaryEnglishWhenWhatFollowsIsNotAHandle(t *testing.T) {
	// "Stuart at work" names nobody Contacts can look up literally, but
	// "work" is not a handle either — this must be left alone to fail
	// downstream as an unmatched name, the same as any other typo, rather
	// than silently mangled here.
	intent, ok := ExtractByPattern("text Stuart at work saying running late")
	if !ok {
		t.Fatal("not parsed")
	}
	if intent.Recipient != "Stuart at work" {
		t.Errorf("recipient = %q, want the phrase left untouched", intent.Recipient)
	}
}

func TestBodyKeepsTheUsersOwnWords(t *testing.T) {
	// Only framing comes off. This text is delivered verbatim under the user's
	// name, so anything beyond unwrapping quotes is a rewrite.
	intent, ok := ExtractByPattern(`text Priya saying "I'll be 10 late, sorry!"`)
	if !ok {
		t.Fatal("not parsed")
	}
	if intent.Body != "I'll be 10 late, sorry!" {
		t.Errorf("body = %q", intent.Body)
	}
}
