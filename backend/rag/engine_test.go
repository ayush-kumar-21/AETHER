package rag

import (
	"errors"
	"strings"
	"testing"
)

// Nothing here reaches the network. The search backend is injected, which is
// the point of it being a field: retrieval decisions are testable and the
// scraping is tested separately against a captured page shape.

func engineReturning(results []RawResult, err error) *Engine {
	return &Engine{Search: func(string) ([]RawResult, error) { return results, err }}
}

func TestBuildQueryStripsConversationalWrapper(t *testing.T) {
	cases := map[string]string{
		"hey aether, who won the world cup":        "who won the world cup",
		"can you tell me about photosynthesis":     "photosynthesis",
		"i want to know how tides work":            "how tides work",
		"what is the capital of Australia, please": "what is the capital of Australia",
		"ok so what is a cache":                    "what is a cache",
	}
	for in, want := range cases {
		if got := (&Engine{}).BuildQuery(in); got != want {
			t.Errorf("BuildQuery(%q) = %q, want %q", in, got, want)
		}
	}
}

func TestBuildQueryNeverEatsTheInterrogative(t *testing.T) {
	// The interrogative carries the actual question. Dropping it turns "who
	// won the final" into the far vaguer query "won the final".
	for _, in := range []string{
		"hey aether, who won the final",
		"can you tell me who won the final",
		"so how does this work",
	} {
		got := (&Engine{}).BuildQuery(in)
		if !strings.HasPrefix(got, "who") && !strings.HasPrefix(got, "how") {
			t.Errorf("BuildQuery(%q) = %q, which lost the interrogative", in, got)
		}
	}
}

func TestBuildQueryFallsBackToTheOriginal(t *testing.T) {
	// If stripping ate the whole message, the original was the query.
	if got := (&Engine{}).BuildQuery("hey aether"); got == "" {
		t.Error("stripping produced an empty query instead of falling back")
	}
}

func TestRetrieveDropsUntrustworthyDomains(t *testing.T) {
	// A grounded answer built on a content farm is worse than an ungrounded
	// one, because it reads as authoritative.
	e := engineReturning([]RawResult{
		{Title: "Quora answer", URL: "https://quora.com/q/1", Snippet: "someone's opinion"},
		{Title: "APK mirror", URL: "https://apkmody.com/x", Snippet: "download now"},
		{Title: "Wikipedia", URL: "https://en.wikipedia.org/wiki/Canberra", Snippet: "Canberra is…"},
	}, nil)

	got := e.Retrieve("capital of australia")
	if len(got.Sources) != 1 || got.Sources[0].Domain != "en.wikipedia.org" {
		t.Fatalf("sources = %v, want only the encyclopedia", got.Sources)
	}
	if !got.Grounded() {
		t.Error("a surviving source should be grounded")
	}
}

func TestRetrieveKeepsOneSourcePerDomain(t *testing.T) {
	// Otherwise "3 sources" can mean "one site three times", which fakes
	// corroboration — and corroboration is what decides whether the model is
	// told to hedge.
	e := engineReturning([]RawResult{
		{Title: "A", URL: "https://en.wikipedia.org/wiki/A", Snippet: "one"},
		{Title: "B", URL: "https://en.wikipedia.org/wiki/B", Snippet: "two"},
		{Title: "C", URL: "https://reuters.com/c", Snippet: "three"},
	}, nil)

	got := e.Retrieve("anything")
	if len(got.Sources) != 2 {
		t.Fatalf("got %d sources, want one per domain", len(got.Sources))
	}
	if !got.Corroborated() {
		t.Error("two distinct trusted domains should count as corroborated")
	}
}

func TestSingleSourceIsGroundedButNotCorroborated(t *testing.T) {
	// Single-source grounding is still grounding, but the model is told to
	// hedge on it: one page can be wrong, two independent ones rarely are in
	// the same direction.
	e := engineReturning([]RawResult{
		{Title: "A", URL: "https://en.wikipedia.org/wiki/A", Snippet: "one"},
	}, nil)
	got := e.Retrieve("anything")
	if !got.Grounded() {
		t.Error("one source is still grounding")
	}
	if got.Corroborated() {
		t.Error("one source must not read as corroborated")
	}
}

func TestRetrieveSurvivesASearchFailure(t *testing.T) {
	// The network layer has many failure modes and none of them should end the
	// turn — the model can still answer, it just has to say it is unverified.
	got := engineReturning(nil, errors.New("boom")).Retrieve("anything")
	if got.Grounded() {
		t.Error("a failed search must not report as grounded")
	}
	if !strings.Contains(got.Context, "No verified sources") {
		t.Errorf("context = %q, want it to say the answer is unverified", got.Context)
	}
}

func TestRetrieveWithNothingUsableSaysSo(t *testing.T) {
	e := engineReturning([]RawResult{
		{Title: "Quora", URL: "https://quora.com/x", Snippet: "opinion"},
	}, nil)
	got := e.Retrieve("anything")
	if got.Grounded() {
		t.Error("nothing survived filtering, so this is not grounded")
	}
	if !strings.Contains(got.Context, "reliable enough to cite") {
		t.Errorf("context = %q", got.Context)
	}
}

func TestEmptyTopicIsNotSearched(t *testing.T) {
	called := false
	e := &Engine{Search: func(string) ([]RawResult, error) { called = true; return nil, nil }}
	e.Retrieve("   ")
	if called {
		t.Error("an empty topic cost a search")
	}
}

func TestSourcesAreOrderedByTrust(t *testing.T) {
	e := engineReturning([]RawResult{
		{Title: "Unknown blog", URL: "https://someblog.dev/x", Snippet: "a claim"},
		{Title: "Wikipedia", URL: "https://en.wikipedia.org/wiki/X", Snippet: "the fact"},
	}, nil)
	got := e.Retrieve("x")
	if len(got.Sources) != 2 || got.Sources[0].Domain != "en.wikipedia.org" {
		t.Errorf("sources = %v, want the authoritative one first", got.Sources)
	}
}

func TestContextBlockOmitsURLsButTheFooterCarriesThem(t *testing.T) {
	// URLs cost tokens in the prompt and give the model one more string to
	// parrot; the user still needs them to check the claim.
	e := engineReturning([]RawResult{
		{Title: "Canberra", URL: "https://en.wikipedia.org/wiki/Canberra", Snippet: "since 1913"},
	}, nil)
	got := e.Retrieve("capital")

	if strings.Contains(got.Context, "https://") {
		t.Errorf("evidence block leaked a URL: %q", got.Context)
	}
	if !strings.Contains(got.Context, "SOURCE 1") {
		t.Errorf("evidence block lost its numbering: %q", got.Context)
	}
	footer := got.CitationFooter()
	if !strings.Contains(footer, "https://en.wikipedia.org/wiki/Canberra") {
		t.Errorf("citation footer lost the URL: %q", footer)
	}
}

func TestSnippetsAndContextAreBounded(t *testing.T) {
	var raw []RawResult
	for _, d := range []string{"en.wikipedia.org", "reuters.com", "bbc.com", "npr.org"} {
		raw = append(raw, RawResult{
			Title: "T", URL: "https://" + d + "/x", Snippet: strings.Repeat("long ", 500),
		})
	}
	got := engineReturning(raw, nil).Retrieve("x")
	for _, s := range got.Sources {
		if len([]rune(s.Snippet)) > SnippetChars {
			t.Errorf("snippet is %d runes, over the %d budget", len([]rune(s.Snippet)), SnippetChars)
		}
	}
	if len([]rune(got.Context)) > ContextChars+len("EVIDENCE:\n") {
		t.Errorf("context is %d runes, over the %d budget", len([]rune(got.Context)), ContextChars)
	}
}

// ---------------------------------------------------------------------------
// The DuckDuckGo page shape
// ---------------------------------------------------------------------------

// A trimmed capture of the endpoint's markup, enough to exercise the pairing,
// the redirect unwrapping and the entity decoding all at once.
const ddgPage = `
<div class="result results_links results_links_deep web-result">
 <h2 class="result__title">
  <a rel="nofollow" class="result__a" href="//duckduckgo.com/l/?uddg=https%3A%2F%2Fen.wikipedia.org%2Fwiki%2FCanberra&amp;rut=abc">Canberra &mdash; <b>Wikipedia</b></a>
 </h2>
 <a class="result__snippet" href="//duckduckgo.com/l/?uddg=x">Canberra has been the <b>capital</b> since 1913.</a>
</div>
<div class="result results_links results_links_deep web-result">
 <h2 class="result__title">
  <a rel="nofollow" class="result__a" href="//duckduckgo.com/l/?uddg=https%3A%2F%2Fwww.britannica.com%2Fplace%2FCanberra">Canberra | Britannica</a>
 </h2>
 <a class="result__snippet" href="#">The city was selected in 1908.</a>
</div>
`

func TestParseDDGUnwrapsRedirectsAndStripsMarkup(t *testing.T) {
	// Left wrapped, every result would score as duckduckgo.com and the
	// reliability tiers would never see a real domain.
	got := parseDDG(ddgPage)
	if len(got) != 2 {
		t.Fatalf("parsed %d results, want 2: %+v", len(got), got)
	}
	if got[0].URL != "https://en.wikipedia.org/wiki/Canberra" {
		t.Errorf("url = %q, want the unwrapped destination", got[0].URL)
	}
	if got[0].Title != "Canberra — Wikipedia" {
		t.Errorf("title = %q, want tags stripped and entities decoded", got[0].Title)
	}
	if got[0].Snippet != "Canberra has been the capital since 1913." {
		t.Errorf("snippet = %q", got[0].Snippet)
	}
	if got[1].URL != "https://www.britannica.com/place/Canberra" {
		t.Errorf("second url = %q", got[1].URL)
	}
}

func TestParseDDGPairsTitlesWithTheirOwnSnippets(t *testing.T) {
	// The pairing is by document position. If it ever drifts, a citation
	// carries one page's title against another page's text — which looks
	// entirely plausible and is completely wrong.
	got := parseDDG(ddgPage)
	if got[1].Snippet != "The city was selected in 1908." {
		t.Errorf("second snippet = %q, want the one following its own title", got[1].Snippet)
	}
}

func TestParseDDGDropsResultsWithNoSnippet(t *testing.T) {
	// The snippet is the evidence; a result without one cannot be cited.
	page := `<a class="result__a" href="https://en.wikipedia.org/wiki/X">Title</a>`
	if got := parseDDG(page); len(got) != 0 {
		t.Errorf("got %+v, want nothing citable", got)
	}
}

func TestResolveDDGLinkRejectsNonHTTP(t *testing.T) {
	for _, href := range []string{"javascript:alert(1)", "", "mailto:a@b.c"} {
		if got := resolveDDGLink(href); got != "" {
			t.Errorf("resolveDDGLink(%q) = %q, want it rejected", href, got)
		}
	}
}
