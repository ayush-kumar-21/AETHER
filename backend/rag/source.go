// Package rag scores and filters retrieved web results before any of them are
// allowed near a prompt.
//
// Ported from aether/rag.py. This is the half of retrieval that decides what
// is worth citing, and it is deliberately conservative: an unknown domain is
// usable-but-unranked rather than trusted, and a whole tier of user-generated
// and content-farm domains is dropped outright. Those rank well and are wrong
// often enough that citing them is a liability.
//
// It lives in Go rather than Rust because everything around it is network- and
// concurrency-bound — fan out a search, rank what comes back, give up on a
// deadline — which is the one part of this backend where goroutines and
// net/http genuinely earn their place.
package rag

import (
	"fmt"
	"net/url"
	"regexp"
	"sort"
	"strconv"
	"strings"
)

// Reliability scores. Ordering is the whole contract: Trusted is >= Reputable.
const (
	ScoreDrop          = 0 // never cite
	ScoreUnknown       = 1 // usable, unranked
	ScoreReputable     = 2 // secondary but edited
	ScoreAuthoritative = 3 // editorial standing, official, or primary source
)

// Per-source display budget, so source 3 is never a stub.
const (
	TitleChars = 90
	MaxSources = 4
)

// tierAuthoritative: reference, wire services, primary research, standards
// bodies, intergovernmental statistics, and vendor documentation — which is
// the primary source for a software question.
var tierAuthoritative = set(
	"wikipedia.org", "britannica.com", "merriam-webster.com",
	"reuters.com", "apnews.com", "bbc.com", "bbc.co.uk", "npr.org",
	"pbs.org", "afp.com", "bloomberg.com", "ft.com", "economist.com",
	"nytimes.com", "washingtonpost.com", "wsj.com", "theguardian.com",
	"nature.com", "science.org", "arxiv.org", "pubmed.ncbi.nlm.nih.gov",
	"thelancet.com", "nejm.org", "ieee.org", "acm.org", "rfc-editor.org",
	"iso.org", "w3.org", "ietf.org",
	"who.int", "un.org", "worldbank.org", "imf.org", "oecd.org", "europa.eu",
	"docs.python.org", "python.org", "developer.mozilla.org", "pypi.org",
	"kernel.org", "postgresql.org", "docs.oracle.com", "learn.microsoft.com",
	"cloud.google.com", "ai.google.dev", "docs.aws.amazon.com",
	"docs.anthropic.com", "github.com", "gitlab.com",
	"espn.com", "espn.in", "olympics.com", "fifa.com",
)

// tierReputable: secondary but edited. Usable, ranked below authoritative.
var tierReputable = set(
	"cnn.com", "cnbc.com", "forbes.com", "time.com", "theatlantic.com",
	"arstechnica.com", "wired.com", "techcrunch.com", "theverge.com",
	"sciencedirect.com", "springer.com", "jstor.org", "healthline.com",
	"mayoclinic.org", "clevelandclinic.org", "investopedia.com",
	"stackoverflow.com", "wikihow.com", "imdb.com", "goodreads.com",
)

// blocked: user-generated answers, aggregator spam, content farms, and
// warez mirrors. The last group rank surprisingly well on plain product
// queries ("what is youtube") and are never a citable source.
var blocked = set(
	"quora.com", "answers.com", "answers.yahoo.com", "ask.com", "ehow.com",
	"pinterest.com", "buzzfeed.com", "wattpad.com", "scribd.com",
	"coursehero.com", "chegg.com", "studocu.com", "slideshare.net",
	"blogspot.com", "wordpress.com", "medium.com", "substack.com",
	"tumblr.com", "facebook.com", "x.com", "twitter.com", "tiktok.com",
	"instagram.com", "pinterest.co.uk", "fandom.com", "wikia.com",
	"apkmody.com", "apkpure.com", "apkmirror.com", "uptodown.com",
	"softonic.com", "malavida.com", "filehippo.com", "getintopc.com",
	"oceanofgames.com", "rarbg.to", "1337x.to", "thepiratebay.org",
)

// spamDomain catches the long tail a static list will never keep up with —
// new APK and crack mirrors appear constantly.
//
// Deliberately narrow: a bare "mod" is excluded so moderna.com and
// modelscope.cn survive. Go's RE2 has no backtracking, which is a feature
// here: this runs on every result of every search and cannot blow up on a
// pathological domain.
var spamDomain = regexp.MustCompile(
	`(?i)(^|[.\-])(apk\w*|\w+apk|modapk|crack(ed|s)?\w*|torrent\w*|warez|keygen|` +
		`nulled|piratebay|free-?downloads?)([.\-]|$)`)

// trustedTLDs confer standing on their own: government, education, military,
// and intergovernmental treaty organisations.
var trustedTLDs = []string{".gov", ".edu", ".mil", ".int"}

var whitespace = regexp.MustCompile(`\s+`)

func set(items ...string) map[string]struct{} {
	m := make(map[string]struct{}, len(items))
	for _, it := range items {
		m[it] = struct{}{}
	}
	return m
}

// Source is one retrieved, reliability-scored web result.
type Source struct {
	Title   string `json:"title"`
	URL     string `json:"url"`
	Domain  string `json:"domain"`
	Snippet string `json:"snippet"`
	Score   int    `json:"score"`
	// Body is the readable text of the page itself, when it could be opened.
	// Empty means the fetch failed and Snippet — the search preview — is all
	// there is for this source.
	Body string `json:"body,omitempty"`
}

// Trusted reports whether the domain carries editorial or official standing.
func (s Source) Trusted() bool { return s.Score >= ScoreReputable }

// RegistrableDomain extracts a comparable domain from raw ("www." and port
// stripped). Empty when the URL cannot be parsed — which is itself the signal
// to drop the result, since an unparseable URL cannot be cited.
func RegistrableDomain(raw string) string {
	u, err := url.Parse(raw)
	if err != nil {
		return ""
	}
	host := strings.ToLower(u.Hostname())
	return strings.TrimPrefix(host, "www.")
}

// CleanTitle normalises a result title for display.
//
// Search backends occasionally return several results' titles concatenated
// into one string; left alone that lands verbatim in the user's citation list.
func CleanTitle(raw, fallback string) string {
	title := strings.TrimSpace(whitespace.ReplaceAllString(raw, " "))
	if title == "" {
		return fallback
	}
	// Runes, not bytes: slicing a multi-byte title mid-character would emit
	// invalid UTF-8 into the citation footer.
	runes := []rune(title)
	if len(runes) <= TitleChars {
		return title
	}
	return strings.TrimRight(string(runes[:TitleChars]), " -|,") + "…"
}

// ScoreDomain rates a domain's reliability. ScoreDrop means discard.
//
// Matching is suffix-based, so en.wikipedia.org inherits wikipedia.org and
// some-blog.blogspot.com inherits the block. Comparing the handful of suffixes
// a domain *has* against each tier is the same test as walking every tier
// entry, and does not grow with the lists.
func ScoreDomain(domain string) int {
	if domain == "" {
		return ScoreDrop
	}

	labels := strings.Split(domain, ".")
	suffixes := make([]string, 0, len(labels))
	for i := range labels {
		suffixes = append(suffixes, strings.Join(labels[i:], "."))
	}

	for _, suffix := range suffixes {
		if _, bad := blocked[suffix]; bad {
			return ScoreDrop
		}
	}
	if spamDomain.MatchString(domain) {
		return ScoreDrop
	}

	for _, suffix := range suffixes {
		if _, ok := tierAuthoritative[suffix]; ok {
			return ScoreAuthoritative
		}
	}
	for _, tld := range trustedTLDs {
		if strings.HasSuffix(domain, tld) {
			return ScoreAuthoritative
		}
	}
	for _, suffix := range suffixes {
		if _, ok := tierReputable[suffix]; ok {
			return ScoreReputable
		}
	}
	return ScoreUnknown
}

// Result is the outcome of a retrieval attempt.
type Result struct {
	Context string   `json:"context"`
	Sources []Source `json:"sources"`
	Online  bool     `json:"online"`
}

// Grounded reports whether at least one usable source was retrieved.
func (r Result) Grounded() bool { return len(r.Sources) > 0 }

// Corroborated reports whether 2+ distinct trusted domains back the answer.
//
// Single-source grounding is still grounding, but the model is told to hedge
// on it: one page can be wrong, two independent ones rarely are in the same
// direction.
func (r Result) Corroborated() bool {
	domains := make(map[string]struct{}, len(r.Sources))
	for _, s := range r.Sources {
		if s.Trusted() {
			domains[s.Domain] = struct{}{}
		}
	}
	return len(domains) >= 2
}

// CitationFooter renders the user-visible source list, or "" when ungrounded.
func (r Result) CitationFooter() string {
	if len(r.Sources) == 0 {
		return ""
	}
	var b strings.Builder
	b.WriteString("Sources:")
	for i, s := range r.Sources {
		fmt.Fprintf(&b, "\n[%d] %s — %s", i+1, s.Title, s.URL)
	}
	return b.String()
}

// citationMarker matches the "[1]", "[1, 2]" and "[1][2]" forms a reply uses to
// attribute a claim.
var citationMarker = regexp.MustCompile(`\[(\d+(?:\s*,\s*\d+)*)\]`)

// CitationFooterFor renders only the sources the reply actually cited.
//
// Retrieval fetches several pages and the model uses whichever help. Listing
// all of them under "Sources:" claims the whole list backs the answer, and a
// reader who opens an uncited one to check a sentence finds nothing about it —
// the opposite of what a citation is for. The footer exists to make the answer
// checkable, so it has to list what is actually checkable.
//
// The original numbers are kept rather than renumbered: the markers in the
// reply text point at them, and renumbering a filtered list silently repoints
// every one of them at the wrong page.
func (r Result) CitationFooterFor(reply string) string {
	if len(r.Sources) == 0 {
		return ""
	}
	cited := citedIndices(reply, len(r.Sources))
	if len(cited) == 0 {
		// The model attributed nothing to anything. Dropping the list here
		// would leave an answer with no way to check it at all, which is worse
		// than an unattributed list: "here is what this was drawn from" is
		// still the honest answer when nothing finer was recorded.
		return r.CitationFooter()
	}

	var b strings.Builder
	b.WriteString("Sources:")
	for _, n := range cited {
		s := r.Sources[n-1]
		fmt.Fprintf(&b, "\n[%d] %s — %s", n, s.Title, s.URL)
	}
	return b.String()
}

// citedIndices returns the 1-based source numbers a reply refers to, ascending
// and deduplicated. Out-of-range markers are dropped: a model that cites [7]
// against four sources has invented it, and following it would panic.
func citedIndices(reply string, count int) []int {
	seen := make(map[int]bool)
	var out []int
	for _, match := range citationMarker.FindAllStringSubmatch(reply, -1) {
		for _, part := range strings.Split(match[1], ",") {
			n, err := strconv.Atoi(strings.TrimSpace(part))
			if err != nil || n < 1 || n > count || seen[n] {
				continue
			}
			seen[n] = true
			out = append(out, n)
		}
	}
	sort.Ints(out)
	return out
}
