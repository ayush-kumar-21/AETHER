package skills

import (
	"strings"
	"testing"
)

// Nothing here runs osascript. What is worth pinning is the part that decides
// *who* a message reaches — the handle detection, the ranking, and the
// ambiguity margin — because every one of those is a wrong-person bug rather
// than a failed one.

func TestLooksLikeHandleRecognisesRealAddresses(t *testing.T) {
	cases := map[string]string{
		"+15551234567":    "phone",
		"555-123-4567":    "phone",
		"555.123.4567":    "phone",
		"sam@example.com": "email",
		// A leading bracket is not a handle. The pattern requires a digit (or a
		// country-code plus) first, so "(555) 123 4567" goes to Contacts as a
		// name instead — which finds nothing and asks, rather than dialling
		// something half-parsed.
		"(555) 123 4567":   "",
		"a.b+c@example.co": "email",
		"Priya":            "",
		"mom":              "",
		"":                 "",
		// Not a handle: no dot in the domain, so this is somebody's nickname
		// with an at-sign, not an address to send to.
		"@handle": "",
	}
	for in, want := range cases {
		if got := LooksLikeHandle(in); got != want {
			t.Errorf("LooksLikeHandle(%q) = %q, want %q", in, got, want)
		}
	}
}

func TestNormalisePhoneKeepsOnlyTheCountryCodePlus(t *testing.T) {
	cases := map[string]string{
		"+1 (555) 123-4567": "+15551234567",
		"555.123.4567":      "5551234567",
		"+44 20 7123 4567":  "+442071234567",
	}
	for in, want := range cases {
		if got := NormalisePhone(in); got != want {
			t.Errorf("NormalisePhone(%q) = %q, want %q", in, got, want)
		}
	}
}

func TestIsAddressableRejectsWordsThatNameNobody(t *testing.T) {
	// "tell me a joke" is grammatically a send request. There is nobody to
	// address, and treating "me" as a contact would search Contacts for it.
	for _, name := range []string{"me", "us", "them", "someone", "everyone", "  ", "Me."} {
		if IsAddressable(name) {
			t.Errorf("%q was treated as addressable", name)
		}
	}
	for _, name := range []string{"Priya", "mom", "Sarah Chen", "sam@example.com"} {
		if !IsAddressable(name) {
			t.Errorf("%q was rejected as a recipient", name)
		}
	}
}

func TestScoreNameRewardsHowPeopleActuallyRefer(t *testing.T) {
	// A first name against a full name is a poor string ratio and an excellent
	// match, which is exactly why the tiers exist above plain similarity.
	if got := ScoreName("sarah", "Sarah Chen"); got < 0.9 {
		t.Errorf("first-name match scored %.2f, want a strong match", got)
	}
	if got := ScoreName("Sarah Chen", "Sarah Chen"); got < 1.1 {
		t.Errorf("exact match scored %.2f, want the top tier", got)
	}
	if got := ScoreName("chen", "Sarah Chen"); got < MatchThreshold {
		t.Errorf("surname match scored %.2f, want it above the threshold", got)
	}
	if got := ScoreName("bob", "Sarah Chen"); got >= MatchThreshold {
		t.Errorf("an unrelated name scored %.2f, want it below the threshold", got)
	}
}

func TestIsAmbiguousAsksWhenTwoContactsAreTooClose(t *testing.T) {
	// Picking the higher score silently is how a message addressed to one
	// Sarah reaches the other.
	close := []Recipient{{Score: 1.0}, {Score: 0.95}}
	if !IsAmbiguous(close) {
		t.Error("two near-identical scores did not read as ambiguous")
	}

	clear := []Recipient{{Score: 1.0}, {Score: 0.6}}
	if IsAmbiguous(clear) {
		t.Error("a clear winner read as ambiguous")
	}

	if IsAmbiguous([]Recipient{{Score: 1.0}}) {
		t.Error("a single candidate read as ambiguous")
	}
	if IsAmbiguous(nil) {
		t.Error("no candidates read as ambiguous")
	}
}

func TestDescribeAlwaysCarriesTheHandle(t *testing.T) {
	// The confirmation screen is the last point at which a wrong contact can be
	// caught, and two different Priyas read identically without the handle.
	fromContacts := Recipient{DisplayName: "Priya Sharma", Handle: "+15550101",
		Kind: "phone", FromContacts: true}
	if got := fromContacts.Describe(); !strings.Contains(got, "+15550101") ||
		!strings.Contains(got, "Priya Sharma") {
		t.Errorf("Describe = %q, want both the name and the handle", got)
	}

	// A handle the user typed themselves needs no parenthetical repeat.
	direct := Recipient{DisplayName: "+15550101", Handle: "+15550101", Kind: "phone"}
	if got := direct.Describe(); got != "+15550101" {
		t.Errorf("Describe = %q, want just the handle", got)
	}
}

func TestHandlesForHonoursThePreferredChannel(t *testing.T) {
	// iMessage reaches an Apple ID email perfectly well, so an email is a valid
	// fallback — but only a fallback when the user asked for a text.
	card := Contact{
		Name:   "Priya",
		Phones: []string{"+1 555 010 1234"},
		Emails: []string{"priya@example.com"},
	}
	if got := handlesFor(card, "phone"); got[0][1] != "phone" {
		t.Errorf("texting preferred %q first", got[0][1])
	}
	if got := handlesFor(card, "email"); got[0][1] != "email" {
		t.Errorf("emailing preferred %q first", got[0][1])
	}

	noPhone := Contact{Name: "Priya", Emails: []string{"priya@example.com"}}
	if got := handlesFor(noPhone, "phone"); len(got) != 1 || got[0][1] != "email" {
		t.Errorf("a card with no number gave %v, want the email as a fallback", got)
	}
}

func TestSendRefusesAnEmptyHandleOrBody(t *testing.T) {
	// A message with no body is never what the user meant, and sending one
	// cannot be undone.
	if _, err := SendIMessage("", "hello"); err == nil {
		t.Error("sent with no handle")
	}
	if _, err := SendIMessage("+15550101", "   "); err == nil {
		t.Error("sent an empty message")
	}
	if _, err := SendEmail("", "subject", "body"); err == nil {
		t.Error("emailed with no address")
	}
	if _, err := SendEmail("a@example.com", "subject", ""); err == nil {
		t.Error("emailed an empty message")
	}
}
