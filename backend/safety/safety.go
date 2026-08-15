// Package safety is the family-friendly input gate.
//
// Aether is meant to be usable with anyone looking over your shoulder, so a
// message that is abusive, sexually explicit or violently aggressive is
// answered with a request to rephrase rather than acted on. The check runs
// *before* routing, which means it covers every path at once — chat, desktop
// automation and, most importantly, the messaging skill, where an unfiltered
// message would otherwise be delivered to a real person's phone.
//
// # Why a word list rather than a moderation model
//
// This decision gates whether the user gets an answer at all, so it has to be
// deterministic, offline and free. A model round-trip would add latency to
// *every* message, could not run when the network is down, and would still be
// wrong sometimes — except unpredictably, which is worse for a filter than
// being conservative.
//
// Precision matters more than recall. A missed profanity is a mild
// embarrassment; a false positive refuses to do real work and there is nothing
// the user can do about it. So matching is word-boundary anchored — which is
// what keeps "Scunthorpe", "assassin" and "classic" out of it — the list holds
// only genuinely offensive terms, and mild expletives ("damn", "hell", "crap")
// are deliberately absent: blocking "damn it, open Safari" would be a worse
// product than letting it through.
package safety

import (
	"log"
	"regexp"
	"sort"
	"strings"
)

// RefrainMessage is shown verbatim when the gate fires.
//
// Phrased as a request rather than an accusation: the goal is to get a usable
// message on the next try, not to lecture someone who stubbed their toe.
const RefrainMessage = "I'd rather keep things family-friendly, so I'm going to skip that one. " +
	"Please try to refrain from profane or aggressive language and rephrase " +
	"your request — I'm happy to help with it."

// leet folds common character substitutions before matching, so "sh1t" and
// "@ss" are not a way around the list. Digits map to the letter they imitate.
var leet = strings.NewReplacer(
	"@", "a", "4", "a", "3", "e", "1", "i", "!", "i",
	"0", "o", "$", "s", "5", "s", "7", "t", "+", "t",
)

// profanity holds terms that make a message unsuitable to answer or forward.
//
// Stored bare; the elongation and leetspeak tolerance is generated below
// rather than written out per entry, so adding a term is a one-word change.
var profanity = []string{
	"fuck", "fucker", "fucking", "motherfucker", "shit", "bullshit",
	"bitch", "bastard", "cunt", "dick", "cock", "prick", "pussy", "twat",
	"wanker", "asshole", "arsehole", "dickhead", "jackass", "douchebag",
	"slut", "whore", "hoe", "nigger", "nigga", "faggot", "fag", "retard",
	"retarded", "spastic", "chink", "kike", "wetback", "tranny",
	"rape", "rapist", "molest", "pedo", "pedophile", "paedophile",
	"porn", "porno", "pornography", "blowjob", "handjob", "cumshot",
	"creampie", "hentai", "bestiality", "incest",
}

// aggression is violence aimed at a person.
//
// These are phrases rather than words, so they get their own list: "kill"
// alone is ordinary computing vocabulary ("kill the process") and belongs
// nowhere near a block list.
var aggression = []string{
	`kill\s+(?:your\s?self|urself|u)`,
	`kys\b`,
	`go\s+(?:and\s+)?die`,
	`i(?:'?ll|\s+will|\s+am\s+going\s+to|'?m\s+gonna)\s+(?:kill|murder|hurt|beat)\s+(?:you|u|him|her|them)`,
	`(?:hope|wish)\s+you\s+(?:die|rot)`,
	`shut\s+the\s+f\w*\s+up`,
}

// elastic builds a pattern for word that tolerates elongated letters.
//
// "fuck" becomes `f+u+c+k+`, so "fuuuuck" and "shiiit" match without the list
// needing an entry per spelling. Cheaper and far more maintainable than
// normalising repeats out of the input, which would also mangle innocent words
// ("assess" -> "ases") on the way past.
func elastic(word string) string {
	var b strings.Builder
	for _, r := range word {
		b.WriteString(regexp.QuoteMeta(string(r)))
		b.WriteByte('+')
	}
	return b.String()
}

var pattern = buildPattern()

func buildPattern() *regexp.Regexp {
	terms := make([]string, len(profanity))
	copy(terms, profanity)
	// Sorted so the compiled pattern is identical run to run, which keeps a
	// diff of this file honest and matches the Python original.
	sort.Strings(terms)

	parts := make([]string, 0, len(terms)+len(aggression))
	for _, w := range terms {
		parts = append(parts, elastic(w))
	}
	parts = append(parts, aggression...)

	// Go's regexp is RE2, so this is linear-time in the input no matter what
	// is thrown at it — worth having on a gate that runs on every message
	// before anything else gets to look at it.
	return regexp.MustCompile(`(?i)\b(?:` + strings.Join(parts, "|") + `)\b`)
}

// normalise folds leetspeak so substitutions do not slip past the list.
func normalise(text string) string {
	return leet.Replace(strings.ToLower(text))
}

// Check returns the refrain message when text is unsuitable, else "".
//
// Empty is the overwhelmingly common answer and callers treat it as "carry
// on", so the gate costs one regex scan on the normal path.
func Check(text string) string {
	if !pattern.MatchString(normalise(text)) {
		return ""
	}
	// The matched term is never logged: the whole point is to keep this
	// material out of the system, and a log file is still the system.
	log.Print("[aether] family-friendly filter matched — request not routed")
	return RefrainMessage
}

// Allowed reports whether text may be acted on. A thin reading of [Check] for
// call sites that only branch.
func Allowed(text string) bool { return Check(text) == "" }
