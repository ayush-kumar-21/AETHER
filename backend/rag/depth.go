package rag

// Deciding how hard to read.
//
// Two strategies over the same fetched pages, because the questions are not the
// same shape. "When was X first used" is answered by one passage that either
// contains the date or does not, and picking that passage is a ranking problem
// with a right answer. "How does X work" is answered by a page's argument
// rather than by any line in it, and no amount of ranking assembles an
// explanation out of the sentences that scored highest.
//
// So: rank passages by default, and spend a model call per source only on the
// questions that are actually asking for an explanation.

import (
	"fmt"
	"log"
	"regexp"
	"strings"

	"github.com/azuredrive/aether/backend/relevance"
)

// depthQuestion marks a question whose answer is an explanation rather than a
// fact.
//
// Anchored at the start of the sentence, like the automation router's verbs and
// for the same reason: "explain" appearing anywhere is far too common ("what
// year did he explain the theory"), and matching it there would spend five
// model calls on a question one passage answers.
var depthQuestion = regexp.MustCompile(`(?i)^\s*(?:` +
	`how\s+(?:does|do|did|is|are|can|would|should)` + `|` +
	`why\s+(?:does|do|did|is|are|was|were|would|should|can)` + `|` +
	`explain\b` + `|` +
	`what(?:'s|\s+is|\s+are)\s+the\s+(?:difference|differences|relationship|tradeoff|trade-off)` + `|` +
	`compare\b` + `|` +
	`(?:what|which)\s+(?:is|are)\s+better` + `|` +
	`walk\s+me\s+through` + `|` +
	`summari[sz]e\b` + `|` +
	`pros\s+and\s+cons` +
	`)`)

// NeedsDepth reports whether question is asking for an explanation.
//
// A false here is not "shallow question" — it is "a passage can answer this",
// which is the common and cheaper case.
func NeedsDepth(question string) bool {
	return depthQuestion.MatchString(strings.TrimSpace(question))
}

// passage is one candidate block of page text, carrying the source it came
// from so the ranker can favour blocks from a more trusted domain.
type passage struct {
	text   string
	domain string
}

// SelectPassages picks the parts of a page that bear on the question.
//
// Uses the same ranker the on-screen label matcher and contact resolution use,
// rather than a second scoring function invented here: a goal word matching the
// text counts, and matching the source's own domain counts more, which is what
// keeps a page's boilerplate from outranking its subject.
//
// Falls back to the opening of the page when nothing scores. The top of an
// article is where its subject is stated, so it is the least-bad thing to send
// when the question's words simply do not appear.
func SelectPassages(text, domain, question string, budget int) string {
	blocks := Passages(text)
	if len(blocks) == 0 {
		return ""
	}

	candidates := make([]passage, len(blocks))
	for i, b := range blocks {
		candidates[i] = passage{text: b, domain: domain}
	}

	ranked := relevance.Rank(candidates,
		func(p passage) string { return p.text },
		func(p passage) string { return p.domain },
		question, len(candidates))

	if len(ranked) == 0 {
		return truncate(strings.Join(blocks, "\n\n"), budget)
	}

	var b strings.Builder
	for _, p := range ranked {
		if b.Len() >= budget {
			break
		}
		if b.Len() > 0 {
			b.WriteString("\n\n")
		}
		b.WriteString(p.text)
	}
	return truncate(b.String(), budget)
}

// readSources turns fetched pages into the evidence each source contributes.
//
// Mutates nothing outside the returned slice: a source whose page could not be
// read keeps the search snippet it already had, so a failed fetch degrades to
// the old behaviour for that one source rather than losing it.
func (e *Engine) readSources(sources []Source, question string) ([]Source, bool) {
	// No fetcher wired means snippets only — the behaviour before pages were
	// ever opened, and what every test gets unless it asks for more.
	if e.Fetch == nil {
		return sources, false
	}

	links := make([]string, 0, min(FetchSources, len(sources)))
	for i, s := range sources {
		if i >= FetchSources {
			break
		}
		links = append(links, s.URL)
	}

	pages := FetchAll(links, e.Fetch)
	if len(pages) == 0 {
		log.Print("[aether] no source page could be read — falling back to search snippets")
		return sources, false
	}

	deep := NeedsDepth(question) && e.Summarise != nil
	if deep {
		log.Printf("[aether] question wants an explanation — summarising %d pages against it", len(pages))
	}

	out := make([]Source, len(sources))
	copy(out, sources)
	read := 0
	for i := range out {
		page, ok := pages[out[i].URL]
		if !ok {
			continue
		}
		body := ""
		if deep {
			body = strings.TrimSpace(e.Summarise(question, truncate(page, DeepContextChars)))
		}
		// Both the shallow path and a summariser that came back empty land
		// here: a model that declined to summarise must not cost the source its
		// evidence entirely.
		if body == "" {
			body = SelectPassages(page, out[i].Domain, question, PassageChars)
		}
		if body == "" {
			continue
		}
		out[i].Body = body
		read++
	}

	log.Printf("[aether] read %d of %d source pages", read, len(links))
	return out, read > 0
}

// FormatDeepContext renders sources that carry real page text.
//
// Same shape as FormatContext — "SOURCE n", never "[n]", for the same reason —
// but with the page's own prose in place of the search preview, and a far
// larger ceiling because there is finally something worth spending it on.
func FormatDeepContext(sources []Source) string {
	blocks := make([]string, 0, len(sources))
	for i, s := range sources {
		body := s.Body
		if body == "" {
			body = s.Snippet
		}
		blocks = append(blocks,
			fmt.Sprintf("SOURCE %d — %s (%s)\n%s", i+1, s.Title, s.Domain, body))
	}
	return "EVIDENCE:\n" + truncate(strings.Join(blocks, "\n\n"), DeepContextChars)
}
