// Package correction reads "no, not like that" as the instruction it is.
//
// Procedural memory learns from outcomes: a task that ran cleanly is a success,
// one that errored is a failure. That misses the case that matters most — the
// task that *finished* and was still wrong. Aether clicked something, reported
// success, and the user watched it do the wrong thing. Nothing in the exit
// status knows that, and only the person sitting there can say so.
//
// This is the grammar for them saying so. It is deliberately a regex and not a
// model call: a correction has to be recognised before anything else looks at
// the sentence, and asking a 3B model "was that a complaint?" would put a
// second guess in front of an instruction that was already unambiguous.
//
// # Precision over recall
//
// Being wrong in the two directions costs very differently. A missed correction
// is one lost lesson, and the user can say it again. A false positive demotes a
// process that works and files nonsense guidance against it, so Aether gets
// *worse* at something it had right. Every pattern here is therefore anchored
// at the start of the sentence and requires an explicit negation — "no", "not
// like that", "wrong", "that's not right". A sentence that merely contains the
// word "no" somewhere ("open notes and check if there's no meeting") is not a
// correction and must not read as one.
//
// The caller adds the guard that matters most: a correction only means anything
// when there is something to correct. See `lastProcess` in the worker — with no
// just-finished task, "no" is only a word.
package correction

import (
	"regexp"
	"strings"
)

// Correction is a recognised complaint about what just happened.
type Correction struct {
	// Guidance is what the user said to do instead, when they said anything.
	//
	// Often empty: "no, that's wrong" is a complete correction and carries no
	// instruction. That is still worth having — it demotes what just ran.
	Guidance string
}

// The opening of a complaint. Anchored, and every alternative carries its own
// negation so nothing here matches an ordinary sentence that happens to start
// with a mild word.
//
// The trailing group is optional guidance, introduced by a connective the user
// would actually say. Without one, the whole thing is still a correction — it
// just has nothing to teach beyond "not that".
var complaint = regexp.MustCompile(`(?i)^\s*(?:aether[,\s]+)?` +
	`(?:` +
	// A bare refusal, optionally elaborated. "no", "nope, that's wrong",
	// "no — not like that".
	`(?:no+|nope|nah)(?:` + sep + `(?:that(?:'s| is| was)\s+(?:not\s+right|wrong)` +
	`|not\s+(?:like\s+)?that|wrong))?` +
	`|not\s+(?:like\s+)?that` +
	`|that(?:'s| is| was)\s+(?:not\s+right|wrong|not\s+what\s+i\s+(?:meant|wanted|asked))` +
	`|wrong(?:\s+one)?` +
	`|that\s+didn'?t\s+work` +
	`)` +
	// Guidance is optional: "no." is a complete correction.
	`(?:` + sep + `(?P<guidance>.*))?$`)

// sep is what a person puts between the complaint and the instruction. The em
// dash earns its place — it is what the macOS keyboard produces for " - " and
// so it is what people actually type.
const sep = "[,.!—\\s-]+"

// stillTooVague catches a "guidance" clause that is only more complaint.
//
// "no, that was wrong" parses as a correction whose guidance is "was wrong",
// which is not an instruction and would be filed as one. Cheaper to reject the
// handful of shapes this produces than to ask a model whether a fragment is
// actionable.
var stillTooVague = regexp.MustCompile(`(?i)^(?:` +
	`(?:that\s+)?(?:was\s+)?wrong|that|it|again|at\s+all|right|` +
	`please|thanks?(?:\s+you)?|not\s+(?:like\s+)?that` +
	`)[.!\s]*$`)

// leadIn strips the connective a person puts in front of the real instruction.
var leadIn = regexp.MustCompile(`(?i)^(?:` +
	`i\s+(?:meant|wanted|said)|use|try|do|it(?:'s| is)|you\s+(?:should|need\s+to)|` +
	`instead[,\s]+|rather[,\s]+|but\s+|and\s+` +
	`)\s*`)

// Detect reports whether task is a complaint about the last thing Aether did,
// and what the user said to do instead.
//
// The boolean is the answer; Guidance may be empty even when it is true.
func Detect(task string) (Correction, bool) {
	m := complaint.FindStringSubmatch(task)
	if m == nil {
		return Correction{}, false
	}

	guidance := strings.TrimSpace(m[complaint.SubexpIndex("guidance")])
	// A trailing question is a new request, not guidance about the old one —
	// "no, what's the weather?" is a change of subject.
	if strings.Contains(guidance, "?") {
		guidance = ""
	}
	if stillTooVague.MatchString(guidance) {
		guidance = ""
	}
	guidance = strings.TrimSpace(leadIn.ReplaceAllString(guidance, ""))
	if stillTooVague.MatchString(guidance) {
		guidance = ""
	}
	return Correction{Guidance: guidance}, true
}
