// Package skills is first-party app control that bypasses the vision loop.
//
// Where the planner fakes keystrokes and the worker's interaction loop clicks
// accessibility elements, a *skill* talks to the target application directly
// through its scripting interface. For anything that leaves the machine — a
// text message, an email — that difference is the whole point: a mis-clicked
// coordinate can send a private note to the wrong conversation, while an
// addressed handle either works or fails loudly.
//
// Ported from aether/skills/. macOS-only; every entry point fails with a clear
// reason elsewhere rather than silently doing nothing.
package skills

import (
	"fmt"
	"log"
	"regexp"
	"sort"
	"strings"
	"time"

	"github.com/azuredrive/aether/backend/similar"
	"github.com/azuredrive/aether/backend/sys"
)

// Contact resolution: turning a spoken name into a real messaging handle.
//
// "Text Sarah" is only safe if Aether can say *which* Sarah, and show that
// answer to the user before anything is sent. This resolves a name against the
// macOS Contacts database and returns ranked candidates with the phone number
// or email each one would actually be reached at.
//
// A recipient that is already a handle ("+15551234567", "sam@example.com") is
// passed straight through — no Contacts access, so no permission prompt for the
// common case where the user already knows the address.

const (
	// MatchThreshold is the score below which a candidate is treated as "not
	// really this person".
	MatchThreshold = 0.45

	// AmbiguityMargin is how close two candidates must be to count as
	// genuinely ambiguous, in which case the user gets asked rather than Aether
	// picking one.
	AmbiguityMargin = 0.12

	// MaxCandidates caps the lookup. Contacts can return a very long list for a
	// short query, and there is no point ranking hundreds of people the user
	// will never have meant.
	MaxCandidates = 25
)

var (
	phoneRE  = regexp.MustCompile(`^\+?[0-9][0-9\s().\-]{5,}$`)
	emailRE  = regexp.MustCompile(`^[^@\s]+@[^@\s]+\.[^@\s]+$`)
	nonDigit = regexp.MustCompile(`[^\d+]`)
)

// nonRecipients look like a name in the grammar but never identify somebody to
// send to.
var nonRecipients = map[string]bool{
	"me": true, "myself": true, "us": true, "you": true, "them": true,
	"him": true, "her": true, "someone": true, "somebody": true,
	"everyone": true, "everybody": true, "anyone": true, "people": true,
}

// Recipient is a resolved messaging target.
type Recipient struct {
	DisplayName  string
	Handle       string // the phone number or email actually addressed
	Kind         string // "phone" | "email"
	Score        float64
	FromContacts bool
}

// Describe identifies the recipient for the confirmation screen, e.g.
// "Sarah Chen (+15550101234)".
//
// This string is the last thing standing between a message and the wrong
// person, so it always carries the handle — a display name alone would let two
// different Sarahs read identically.
func (r Recipient) Describe() string {
	if r.FromContacts && r.DisplayName != r.Handle {
		return fmt.Sprintf("%s (%s)", r.DisplayName, r.Handle)
	}
	return r.Handle
}

// Contact is one person from the Contacts database.
type Contact struct {
	Name   string
	Phones []string
	Emails []string
}

// contactsScript queries Contacts for people whose name contains the query.
//
// Every property read is wrapped: a card missing a name or a phone label is
// ordinary, and must not abort the whole lookup.
const contactsScript = `
tell application "Contacts"
    set out to ""
    set shown to 0
    try
        set matched to (every person whose name contains %s)
    on error
        set matched to {}
    end try
    repeat with p in matched
        if shown >= %d then exit repeat
        set pn to ""
        try
            set pn to name of p
        end try
        if pn is not "" then
            set phoneList to ""
            try
                repeat with ph in (phones of p)
                    try
                        set phoneList to phoneList & (value of ph) & ";"
                    end try
                end repeat
            end try
            set mailList to ""
            try
                repeat with em in (emails of p)
                    try
                        set mailList to mailList & (value of em) & ";"
                    end try
                end repeat
            end try
            set out to out & "PERSON:" & pn & "|" & phoneList & "|" & mailList & linefeed
            set shown to shown + 1
        end if
    end repeat
    return out
end tell
`

// LooksLikeHandle returns "phone", "email" or "" for a raw recipient string.
func LooksLikeHandle(value string) string {
	candidate := strings.TrimSpace(value)
	if emailRE.MatchString(candidate) {
		return "email"
	}
	if phoneRE.MatchString(candidate) {
		return "phone"
	}
	return ""
}

// NormalisePhone strips formatting so Messages sees a dialable handle.
func NormalisePhone(value string) string {
	cleaned := nonDigit.ReplaceAllString(value, "")
	// A "+" is only meaningful as a country-code prefix.
	if len(cleaned) > 1 {
		cleaned = cleaned[:1] + strings.ReplaceAll(cleaned[1:], "+", "")
	}
	return cleaned
}

// IsAddressable reports whether this token could plausibly name a person to
// send something to.
func IsAddressable(name string) bool {
	stripped := strings.ToLower(strings.Trim(strings.TrimSpace(name), ".,!?"))
	return stripped != "" && !nonRecipients[stripped]
}

// LookupContacts fetches Contacts entries whose name contains query.
//
// Fails when Contacts cannot be queried at all — wrong platform, or the
// permission prompt was declined. The caller tells those apart with sys.Denied.
func LookupContacts(query string) ([]Contact, error) {
	script := fmt.Sprintf(contactsScript, sys.AsLiteral(strings.TrimSpace(query)), MaxCandidates)
	raw, err := sys.RunAppleScript(script, 25*time.Second)
	if err != nil {
		return nil, err
	}

	var contacts []Contact
	for _, line := range strings.Split(raw, "\n") {
		if !strings.HasPrefix(line, "PERSON:") {
			continue
		}
		parts := strings.Split(line[len("PERSON:"):], "|")
		if len(parts) < 3 {
			continue
		}
		name := strings.TrimSpace(parts[0])
		if name == "" {
			continue
		}
		contacts = append(contacts, Contact{
			Name:   name,
			Phones: splitList(parts[1]),
			Emails: splitList(parts[2]),
		})
	}
	log.Printf("[aether] contacts lookup for %q returned %d card(s)", query, len(contacts))
	return contacts, nil
}

func splitList(raw string) []string {
	var out []string
	for _, item := range strings.Split(raw, ";") {
		if v := strings.TrimSpace(item); v != "" {
			out = append(out, v)
		}
	}
	return out
}

// ScoreName rates how well name answers query. Higher is better, 0–1.15.
//
// The tiers above plain similarity exist because people refer to contacts by
// first name far more often than by anything a string-distance metric rewards:
// "sarah" against "Sarah Chen" is a poor ratio and an excellent match.
func ScoreName(query, name string) float64 {
	q := strings.ToLower(strings.TrimSpace(query))
	n := strings.ToLower(strings.TrimSpace(name))
	if q == "" || n == "" {
		return 0
	}
	if q == n {
		return 1.15
	}

	qWords := strings.Fields(q)
	nWords := strings.Fields(n)

	// "sarah" should resolve "Sarah Chen" strongly.
	if len(qWords) == 1 && len(nWords) > 0 && qWords[0] == nWords[0] {
		return 1.0
	}

	if subset(qWords, nWords) {
		return 0.95
	}
	if strings.HasPrefix(n, q) {
		return 0.85
	}

	ratio := similar.Ratio(q, n)
	overlap := 0
	nSet := make(map[string]bool, len(nWords))
	for _, w := range nWords {
		nSet[w] = true
	}
	for _, w := range qWords {
		if nSet[w] {
			overlap++
		}
	}
	if overlap > 0 {
		ratio += 0.15 * float64(overlap)
		if ratio > 1.0 {
			ratio = 1.0
		}
	}
	return ratio
}

func subset(a, b []string) bool {
	if len(a) == 0 {
		return false
	}
	set := make(map[string]bool, len(b))
	for _, w := range b {
		set[w] = true
	}
	for _, w := range a {
		if !set[w] {
			return false
		}
	}
	return true
}

// handlesFor returns ordered (handle, kind) pairs for a contact, best channel
// first.
//
// iMessage reaches an Apple ID email perfectly well, so an email is a valid
// fallback when a card has no number.
func handlesFor(c Contact, prefer string) [][2]string {
	var phones, emails [][2]string
	for _, p := range c.Phones {
		if n := NormalisePhone(p); n != "" {
			phones = append(phones, [2]string{n, "phone"})
		}
	}
	for _, e := range c.Emails {
		emails = append(emails, [2]string{e, "email"})
	}
	if prefer == "email" {
		return append(emails, phones...)
	}
	return append(phones, emails...)
}

// ResolveRecipients resolves a spoken name into ranked candidates.
//
// prefer is "phone" for texting or "email" for mail, and only orders the
// handles within a single contact card. Returns the candidates best-first, or
// nothing if none matched.
func ResolveRecipients(name, prefer string) ([]Recipient, error) {
	raw := strings.Trim(strings.TrimSpace(name), ".,!?")

	// Already a handle — address it verbatim rather than guessing at a card.
	if kind := LooksLikeHandle(raw); kind != "" {
		handle := raw
		if kind == "phone" {
			handle = NormalisePhone(raw)
		}
		log.Printf("[aether] recipient %q is already a %s handle; skipping Contacts", raw, kind)
		return []Recipient{{DisplayName: handle, Handle: handle, Kind: kind, Score: 1.0}}, nil
	}

	contacts, err := LookupContacts(raw)
	if err != nil {
		return nil, err
	}

	var scored []Recipient
	for _, c := range contacts {
		score := ScoreName(raw, c.Name)
		if score < MatchThreshold {
			continue
		}
		handles := handlesFor(c, prefer)
		if len(handles) == 0 {
			log.Printf("[aether] contact %q matched but has no phone or email", c.Name)
			continue
		}
		scored = append(scored, Recipient{
			DisplayName:  c.Name,
			Handle:       handles[0][0],
			Kind:         handles[0][1],
			Score:        score,
			FromContacts: true,
		})
	}

	// Stable, so two equally-scored cards keep the order Contacts returned them
	// in rather than swapping between runs — which would make IsAmbiguous
	// report a different "top two" each time it is asked.
	sort.SliceStable(scored, func(i, j int) bool { return scored[i].Score > scored[j].Score })
	return scored, nil
}

// IsAmbiguous reports whether the top two candidates are too close to choose
// between.
//
// When it is true the user is asked. Picking the higher score silently is how a
// message addressed to one Sarah reaches the other.
func IsAmbiguous(candidates []Recipient) bool {
	return len(candidates) >= 2 &&
		(candidates[0].Score-candidates[1].Score) < AmbiguityMargin
}
