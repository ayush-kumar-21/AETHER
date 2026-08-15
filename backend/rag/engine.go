package rag

import (
	"fmt"
	"html"
	"io"
	"log"
	"net"
	"net/http"
	"net/url"
	"regexp"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/azuredrive/aether/backend/config"
)

// Retrieval: fetching live web evidence and filtering it down to what is worth
// citing.
//
// Ported from the second half of aether/rag.py. The scoring in source.go
// decides *what* is citable; this decides what to ask for and how to get it.
//
// Two properties matter more than raw recall:
//
//  1. Reliability. A raw top-3 web search is a mix of encyclopedias, official
//     documentation, and SEO content farms. Results are scored by domain and
//     the untrustworthy ones dropped *before* anything reaches the prompt — a
//     grounded answer built on a content farm is worse than an ungrounded one,
//     because it reads as authoritative.
//  2. Verifiability. Every snippet carries its title and URL through to the
//     prompt and back out to the user, so a claim can be checked rather than
//     taken on faith.

const (
	// SearchFetchCount over-fetches so reliability filtering has candidates to
	// reject. Filtering only has room to work if there is something to drop.
	SearchFetchCount = 10

	// SnippetChars is the per-source budget, so source 3 is never a stub.
	SnippetChars = 320

	// ContextChars is the overall ceiling on the injected evidence block.
	ContextChars = 1800

	// ConnectivityTTL caches the online/offline verdict, so a conversation does
	// not pay a 1.5 s stall on every single turn.
	ConnectivityTTL = 30 * time.Second

	// connectivityTimeout bounds the probe itself.
	connectivityTimeout = 1500 * time.Millisecond

	// searchTimeout bounds one retrieval. A slow search must not hold up an
	// answer the model could give unverified.
	searchTimeout = 12 * time.Second
)

// queryStripPatterns remove the conversational wrapper from a user's phrasing.
//
// "hey aether, can you tell me who won…" is a poor search query. Stripping the
// wrapper measurably improves retrieval without needing a model round-trip to
// rewrite it.
//
// These must never eat the interrogative ("who", "how", …) — it carries the
// actual question, and dropping it turns "who won the final" into the far
// vaguer query "won the final".
var queryStripPatterns = []*regexp.Regexp{
	regexp.MustCompile(`(?i)^\s*((hey|hi|hello|yo|ok(ay)?|so|um+|well)\b[,\s]*)+(aether)?[,\s]*`),
	regexp.MustCompile(`(?i)^\s*(can|could|would|will)\s+(you|u)\s+(please\s+)?` +
		`(tell|show|find|search|look\s*up|explain)\s+(me|us)?\s*(about|for)?\s*`),
	regexp.MustCompile(`(?i)^\s*(i\s+(want|need|would like)\s+to\s+know|` +
		`do\s+you\s+know|please\s+(tell|find|search))\s*(me|us|about)?\s*`),
	regexp.MustCompile(`(?i)\s*,?\s*please\s*[?.!]*\s*$`),
}

// Engine retrieves and ranks web evidence.
//
// It holds only the connectivity cache, and that is the whole reason it is a
// type rather than a package-level function: a per-task engine cached nothing,
// and every single turn paid the probe before it could start answering.
type Engine struct {
	mu        sync.Mutex
	online    bool
	checked   bool
	checkedAt time.Time

	// Search is the backend, indirected so tests never touch the network.
	Search func(query string) ([]RawResult, error)

	// Probe answers "is the network up?". Indirected for the same reason as
	// Search, and it matters more than it looks: the offline verdict decides
	// whether conversation is refused outright, so a test that let this reach
	// the real network would pass or fail on whether the machine running it
	// happened to have one.
	Probe func() bool

	// Fetch reads one result page as text. Nil means the real fetcher, which
	// is why no test is allowed to leave it unset: the addresses come from a
	// live search, so a test that let this through would make outbound requests
	// to whatever the internet happened to return that day.
	Fetch func(url string) (string, error)

	// Summarise condenses one page against the question, for the questions that
	// want an explanation rather than a fact. Nil disables the depth path
	// entirely and every question falls to passage ranking — which is the right
	// behaviour with no model configured, and the reason this is a field rather
	// than an import: package rag must not depend on the model client.
	Summarise func(question, page string) string
}

// RawResult is one unfiltered hit from the search backend.
type RawResult struct {
	Title   string
	URL     string
	Snippet string
}

// NewEngine returns an engine backed by the real search.
func NewEngine() *Engine {
	e := &Engine{}
	e.Search = duckDuckGoSearch
	e.Fetch = FetchPage
	return e
}

// CheckConnectivity reports whether the network is reachable, cached for
// ConnectivityTTL.
//
// A socket to a DNS resolver rather than an HTTP request: it answers in
// milliseconds, needs no name resolution of its own, and cannot be confused by
// a captive portal returning 200 for everything.
func (e *Engine) CheckConnectivity() bool {
	e.mu.Lock()
	if e.checked && time.Since(e.checkedAt) < ConnectivityTTL {
		online := e.online
		e.mu.Unlock()
		return online
	}
	e.mu.Unlock()

	probe := e.Probe
	if probe == nil {
		probe = dialResolver
	}
	online := probe()

	e.mu.Lock()
	e.online, e.checked, e.checkedAt = online, true, time.Now()
	e.mu.Unlock()
	return online
}

// dialResolver is the real probe: a socket to a DNS resolver rather than an
// HTTP request. It answers in milliseconds, needs no name resolution of its
// own, and cannot be fooled by a captive portal returning 200 for everything.
func dialResolver() bool {
	conn, err := net.DialTimeout("tcp", "1.1.1.1:53", connectivityTimeout)
	if conn != nil {
		conn.Close()
	}
	return err == nil
}

// BuildQuery strips conversational filler from task to form a search query.
func (e *Engine) BuildQuery(task string) string {
	query := strings.TrimSpace(task)
	for _, p := range queryStripPatterns {
		// Once each, matching Python's count=1: these are anchored, and
		// replacing repeatedly would keep eating into a genuine question.
		if loc := p.FindStringIndex(query); loc != nil {
			query = query[:loc[0]] + query[loc[1]:]
		}
	}
	query = strings.Trim(query, " ,.!?\t\n")
	// If stripping ate the whole message, the original was the query.
	if query == "" {
		return strings.TrimSpace(task)
	}
	return query
}

// referring marks a message whose meaning is carried by what came before it.
//
// A pronoun with no antecedent in the sentence is the clearest case, and the
// one that produced the worst failure: "how do I tune it", asked straight after
// a question about TCP slow start, was searched literally and answered with
// five ways to tune a guitar.
//
// Deliberately loose. A false positive costs one fast model call that returns
// the query unchanged; a false negative searches the wrong subject entirely and
// cites sources for it.
var referring = regexp.MustCompile(`(?i)\b(?:it|its|it's|that|this|those|these|them|they)\b` +
	`|\bthe\s+(?:first|second|third|last|other|previous)\s+one\b` +
	`|\bthe\s+(?:latter|former|same)\b`)

// Bare "previous" is deliberately not enough on its own. "the previous
// question motion" is a parliamentary term and a perfectly self-contained
// subject; only "the previous one" is actually pointing at something earlier.
// "that" is left in despite doubling as a relative pronoun ("the algorithm that
// controls congestion") — the cost of being wrong there is one model call that
// hands the query straight back.

// ContextDependent reports whether question needs the conversation to be
// searchable on its own.
func ContextDependent(question string) bool {
	if referring.MatchString(question) {
		return true
	}
	// A very short question leans on what came before by construction: nobody
	// opens a conversation with "and the second one?".
	return len(strings.Fields(question)) <= 4
}

// Retrieve searches the web for topic and returns reliability-filtered
// sources.
//
// Grounded is false when the search found nothing usable — the caller must not
// present the answer as verified.
func (e *Engine) Retrieve(topic string) Result {
	if strings.TrimSpace(topic) == "" {
		return Result{Context: "[RAG]: No search query was provided.", Online: true}
	}

	query := e.BuildQuery(topic)
	log.Printf("[aether] executing RAG query: %q (from task %q)", query, topic)

	raw, err := e.Search(query)
	if err != nil {
		log.Printf("[aether] RAG query failed: %v", err)
		return Result{
			Context: fmt.Sprintf(
				"[RAG]: Web search failed (%v). No verified sources available.", err),
			Online: true,
		}
	}

	sources := RankSources(raw, MaxSources, SnippetChars)
	if len(sources) == 0 {
		log.Printf("[aether] RAG: no reliable sources survived filtering for %q", query)
		return Result{
			Context: fmt.Sprintf("[RAG]: A web search for '%s' returned no results "+
				"from sources reliable enough to cite.", query),
			Online: true,
		}
	}

	domains := make([]string, len(sources))
	for i, s := range sources {
		domains[i] = s.Domain
	}
	log.Printf("[aether] RAG: %d reliable sources (%s)", len(sources), strings.Join(domains, ", "))

	// Open the results rather than stopping at the search engine's previews.
	// A snippet is two sentences chosen to make you click, not to answer a
	// question; degrading back to them when nothing could be read is a thinner
	// answer, not a broken one.
	sources, deep := e.readSources(sources, topic)
	if deep {
		return Result{Context: FormatDeepContext(sources), Sources: sources, Online: true}
	}
	return Result{Context: FormatContext(sources), Sources: sources, Online: true}
}

// RankSources scores, filters and orders raw hits into citable sources.
func RankSources(raw []RawResult, maxSources, snippetChars int) []Source {
	var scored []Source
	seenDomains := make(map[string]bool)

	for _, r := range raw {
		body := strings.TrimSpace(r.Snippet)
		link := strings.TrimSpace(r.URL)
		if body == "" || link == "" {
			continue
		}

		domain := RegistrableDomain(link)
		score := ScoreDomain(domain)
		if score == ScoreDrop {
			continue
		}

		// One source per domain keeps "3 sources" from meaning "one site three
		// times", which would fake corroboration.
		if seenDomains[domain] {
			continue
		}
		seenDomains[domain] = true

		scored = append(scored, Source{
			Title:   CleanTitle(r.Title, domain),
			URL:     link,
			Domain:  domain,
			Snippet: truncate(body, snippetChars),
			Score:   score,
		})
	}

	// Stable: trusted tiers first, engine relevance order preserved within a
	// tier. An unstable sort would reorder equally-trusted sources run to run
	// and change which one the answer cites as [1].
	sort.SliceStable(scored, func(i, j int) bool { return scored[i].Score > scored[j].Score })
	if len(scored) > maxSources {
		scored = scored[:maxSources]
	}
	return scored
}

// FormatContext renders sources as a numbered, citable evidence block.
func FormatContext(sources []Source) string {
	blocks := make([]string, len(sources))
	for i, s := range sources {
		// Labelled "SOURCE n", never "[n]": a small model shown a block of
		// lines starting with "[1] Title (domain)" tends to answer by echoing
		// that first line back verbatim. Keeping the evidence format distinct
		// from the "[n]" citation we want in the prose removes the thing there
		// is to copy. URLs are omitted here and carried to the user in the
		// citation footer instead — they cost tokens and give the model one
		// more string to parrot.
		blocks[i] = fmt.Sprintf("SOURCE %d — %s (%s)\n%s", i+1, s.Title, s.Domain, s.Snippet)
	}
	return "EVIDENCE:\n" + truncate(strings.Join(blocks, "\n\n"), ContextChars)
}

// OfflineFallback is the notice injected when the network is unreachable.
func OfflineFallback() string { return config.OfflineFallback }

// truncate caps by runes rather than bytes, so a snippet is never cut mid-
// character into the prompt.
func truncate(s string, max int) string {
	runes := []rune(s)
	if len(runes) <= max {
		return s
	}
	return string(runes[:max])
}

// ---------------------------------------------------------------------------
// DuckDuckGo backend
//
// The Python original used the `ddgs` package. There is no equivalent in the Go
// ecosystem worth a dependency, and the endpoint it wrapped is a plain HTML
// form — so this speaks to it directly.
// ---------------------------------------------------------------------------

const (
	ddgEndpoint = "https://html.duckduckgo.com/html/"

	// A browser user agent. The endpoint serves a stripped page to anything
	// that does not look like one, and the stripped page has no snippets — so
	// without this every result is dropped for having an empty body.
	ddgUserAgent = "Mozilla/5.0 (Macintosh; Intel Mac OS X 10_15_7) " +
		"AppleWebKit/537.36 (KHTML, like Gecko) Chrome/120.0 Safari/537.36"
)

var (
	// Anchored on the class attributes the endpoint has used consistently.
	// Regex rather than an HTML parser because the alternative is a dependency
	// for two patterns, and RE2 is linear so a hostile page cannot hang it.
	ddgTitleRE   = regexp.MustCompile(`(?is)class="result__a"[^>]*href="([^"]+)"[^>]*>(.*?)</a>`)
	ddgSnippetRE = regexp.MustCompile(`(?is)class="result__snippet"[^>]*>(.*?)</a>`)
	htmlTagRE    = regexp.MustCompile(`(?s)<[^>]*>`)
)

// duckDuckGoSearch runs one query and returns the raw hits.
func duckDuckGoSearch(query string) ([]RawResult, error) {
	form := url.Values{
		"q": {query},
		// kp=1 is the strictest safe-search setting the endpoint takes, and the
		// family-friendly guarantee rests on it: evidence retrieved here is
		// quoted straight into an answer, so an explicit result does not just
		// get seen, it gets cited.
		"kp": {"1"},
	}

	req, err := http.NewRequest(http.MethodPost, ddgEndpoint, strings.NewReader(form.Encode()))
	if err != nil {
		return nil, err
	}
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	req.Header.Set("User-Agent", ddgUserAgent)

	resp, err := (&http.Client{Timeout: searchTimeout}).Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()

	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("search returned HTTP %d", resp.StatusCode)
	}

	body, err := io.ReadAll(io.LimitReader(resp.Body, 4<<20))
	if err != nil {
		return nil, err
	}
	return parseDDG(string(body)), nil
}

// parseDDG pulls results out of the HTML page.
//
// Each title is paired with the first snippet that appears *after* it, which is
// what keeps the pairing correct if the markup around a block changes: the two
// are matched by position in the document rather than by an assumed structure.
func parseDDG(page string) []RawResult {
	titles := ddgTitleRE.FindAllStringSubmatchIndex(page, SearchFetchCount*3)
	snippets := ddgSnippetRE.FindAllStringSubmatchIndex(page, SearchFetchCount*3)

	var out []RawResult
	next := 0
	for _, t := range titles {
		if len(out) >= SearchFetchCount {
			break
		}
		link := resolveDDGLink(page[t[2]:t[3]])
		if link == "" {
			continue
		}
		title := cleanHTML(page[t[4]:t[5]])

		// Advance to the first snippet starting after this title.
		snippet := ""
		for next < len(snippets) && snippets[next][0] < t[1] {
			next++
		}
		if next < len(snippets) {
			snippet = cleanHTML(page[snippets[next][2]:snippets[next][3]])
			next++
		}
		if snippet == "" {
			// A result with no body cannot be cited — the snippet is the
			// evidence — so it is dropped here rather than downstream.
			continue
		}

		out = append(out, RawResult{Title: title, URL: link, Snippet: snippet})
	}
	return out
}

// resolveDDGLink unwraps the endpoint's redirect into the real destination.
//
// Results come back as //duckduckgo.com/l/?uddg=<encoded>. Left wrapped, every
// single result would score as duckduckgo.com and the reliability tiers would
// never see a real domain.
func resolveDDGLink(href string) string {
	href = html.UnescapeString(strings.TrimSpace(href))
	if href == "" {
		return ""
	}
	if strings.HasPrefix(href, "//") {
		href = "https:" + href
	}

	parsed, err := url.Parse(href)
	if err != nil {
		return ""
	}
	if target := parsed.Query().Get("uddg"); target != "" {
		return target
	}
	if parsed.Scheme != "http" && parsed.Scheme != "https" {
		return ""
	}
	return href
}

// cleanHTML strips markup and decodes entities from a fragment.
//
// The endpoint bolds the matched terms inside titles and snippets, so this runs
// on every one of them; left alone the tags land verbatim in the user's
// citation list.
func cleanHTML(fragment string) string {
	text := htmlTagRE.ReplaceAllString(fragment, "")
	return strings.TrimSpace(whitespace.ReplaceAllString(html.UnescapeString(text), " "))
}
