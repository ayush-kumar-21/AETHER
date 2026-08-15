// Package relevance scores a list of "things the model might reach for"
// against a goal phrased in English, and returns the handful worth mentioning.
//
// Extracted out of package shortcuts, which needed exactly this — a goal, a
// candidate list each carrying a short phrase of what it does and a category,
// and a capped, stable, best-first answer — and then a second table of
// system commands needed the identical problem solved the identical way.
// Duplicating a scoring algorithm across two packages is how they quietly
// drift: a stop word added to fix one goes stale in the copy nobody remembered
// to touch.
package relevance

import (
	"sort"
	"strings"
)

// stopWords are the words a goal is full of that say nothing about which
// entry it needs. Without them "open the file" scores against every row
// containing "the".
var stopWords = map[string]bool{
	"a": true, "an": true, "and": true, "at": true, "by": true, "can": true,
	"for": true, "from": true, "how": true, "i": true, "in": true, "into": true,
	"is": true, "it": true, "me": true, "my": true, "of": true, "on": true,
	"or": true, "please": true, "that": true, "the": true, "then": true,
	"this": true, "to": true, "with": true, "you": true,
}

// Words splits text into lowercase content words, dropping stop words and
// single letters.
func Words(text string) []string {
	var out []string
	for _, w := range strings.FieldsFunc(strings.ToLower(text), func(r rune) bool {
		return !('a' <= r && r <= 'z') && !('0' <= r && r <= '9')
	}) {
		if len(w) > 1 && !stopWords[w] {
			out = append(out, w)
		}
	}
	return out
}

// Rank returns the candidates that bear on goal, best first, capped at limit.
//
// does and category extract the two things every candidate is scored on: a
// phrase describing what it accomplishes, and a single word standing for the
// group it belongs to. A goal word matching the phrase counts double; matching
// the category counts triple, since naming the category ("take a screenshot")
// should reach every row in the group even when the individual phrasing
// differs.
//
// Deliberately narrow. Handing the model every row on the platform would cost
// tokens on every step and, worse, dilute the ones that matter — a list of two
// hundred reads as a menu to browse rather than as the two that do the job. An
// empty result is a real answer: most goals need none of these at all.
//
// Ties break on the candidate's original position, so the same goal against
// the same table produces the same prompt twice running — a set that reshuffles
// between steps makes the model's own history unreadable to it.
func Rank[T any](candidates []T, does, category func(T) string, goal string, limit int) []T {
	goalWords := Words(goal)
	if len(goalWords) == 0 || limit <= 0 {
		return nil
	}
	wanted := make(map[string]bool, len(goalWords))
	for _, w := range goalWords {
		wanted[w] = true
	}

	type scored struct {
		item  T
		score int
		order int
	}
	var hits []scored
	for i, c := range candidates {
		score := 0
		for _, w := range Words(does(c)) {
			if wanted[w] {
				score += 2
			}
		}
		if cat := category(c); cat != "" && wanted[strings.ToLower(cat)] {
			score += 3
		}
		if score > 0 {
			hits = append(hits, scored{item: c, score: score, order: i})
		}
	}

	sort.Slice(hits, func(i, j int) bool {
		if hits[i].score != hits[j].score {
			return hits[i].score > hits[j].score
		}
		return hits[i].order < hits[j].order
	})

	if len(hits) > limit {
		hits = hits[:limit]
	}
	out := make([]T, len(hits))
	for i, h := range hits {
		out[i] = h.item
	}
	return out
}
