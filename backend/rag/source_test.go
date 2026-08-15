package rag

import (
	"strings"
	"testing"
)

// The tiers are data, so the tests are about the *rules* that read them:
// suffix inheritance, the block winning over everything, and the spam pattern
// staying narrow enough not to eat legitimate domains.

func TestScoreDomainInheritsBySuffix(t *testing.T) {
	cases := []struct {
		domain string
		want   int
		why    string
	}{
		{"wikipedia.org", ScoreAuthoritative, "listed directly"},
		{"en.wikipedia.org", ScoreAuthoritative, "subdomain inherits the parent"},
		{"nasa.gov", ScoreAuthoritative, ".gov confers standing on its own"},
		{"mit.edu", ScoreAuthoritative, ".edu likewise"},
		{"stackoverflow.com", ScoreReputable, "secondary but edited"},
		{"some-random-blog.dev", ScoreUnknown, "usable, but never trusted"},
		{"quora.com", ScoreDrop, "user-generated answers are dropped"},
		{"some-blog.blogspot.com", ScoreDrop, "subdomain inherits the block"},
		{"", ScoreDrop, "an unparseable URL cannot be cited"},
	}
	for _, c := range cases {
		if got := ScoreDomain(c.domain); got != c.want {
			t.Errorf("ScoreDomain(%q) = %d, want %d (%s)", c.domain, got, c.want, c.why)
		}
	}
}

func TestDroppingIsCheckedBeforePromotion(t *testing.T) {
	// The tiers are consulted in order, and the order is load-bearing: a warez
	// mirror that has got itself onto a trusted TLD must still be dropped
	// rather than promoted to authoritative by the .edu suffix.
	//
	// Note what this does *not* claim. Blocking coursehero.com does not block
	// coursehero.edu — the lists match registrable domains, and a different
	// TLD is a different organisation. An earlier version of this test
	// asserted otherwise and was simply wrong about the contract.
	if got := ScoreDomain("freeapk.edu"); got != ScoreDrop {
		t.Errorf("spam domain on a trusted TLD scored %d, want %d", got, ScoreDrop)
	}
	if got := ScoreDomain("medium.gov"); got != ScoreAuthoritative {
		t.Errorf("medium.gov scored %d; blocking medium.com must not reach it", got)
	}
}

func TestSpamPatternIsNarrowEnoughToBeSafe(t *testing.T) {
	// The catch-all exists for the long tail of warez mirrors, and the risk of
	// a pattern like that is collateral damage. "mod" is deliberately not a
	// bare alternative, or these two would be dropped.
	survives := []string{"moderna.com", "modelscope.cn", "modularity.io"}
	for _, d := range survives {
		if ScoreDomain(d) == ScoreDrop {
			t.Errorf("%q was dropped by the spam pattern; it is a legitimate domain", d)
		}
	}
	dropped := []string{"freeapk.net", "cracked-games.to", "keygen.site", "torrentz.eu"}
	for _, d := range dropped {
		if ScoreDomain(d) != ScoreDrop {
			t.Errorf("%q survived the spam pattern; it should be dropped", d)
		}
	}
}

func TestRegistrableDomainStripsWWWAndPort(t *testing.T) {
	cases := map[string]string{
		"https://www.bbc.co.uk/news":   "bbc.co.uk",
		"http://EN.Wikipedia.org/wiki": "en.wikipedia.org",
		"https://example.com:8443/x":   "example.com",
		"not a url at all":             "",
	}
	for raw, want := range cases {
		if got := RegistrableDomain(raw); got != want {
			t.Errorf("RegistrableDomain(%q) = %q, want %q", raw, got, want)
		}
	}
}

func TestCleanTitleCollapsesAndCaps(t *testing.T) {
	if got := CleanTitle("  a   glued\n\ntitle ", "fallback"); got != "a glued title" {
		t.Errorf("whitespace not collapsed: %q", got)
	}
	if got := CleanTitle("", "fallback"); got != "fallback" {
		t.Errorf("empty title should fall back, got %q", got)
	}

	long := ""
	for i := 0; i < 200; i++ {
		long += "x"
	}
	got := CleanTitle(long, "fallback")
	if len([]rune(got)) != TitleChars+1 { // +1 for the ellipsis
		t.Errorf("capped title is %d runes, want %d", len([]rune(got)), TitleChars+1)
	}
}

func TestCleanTitleDoesNotSplitAMultiByteCharacter(t *testing.T) {
	// Byte slicing here would emit invalid UTF-8 straight into the citation
	// footer the user reads.
	long := ""
	for i := 0; i < 200; i++ {
		long += "é"
	}
	got := CleanTitle(long, "fallback")
	for _, r := range got {
		if r == '�' {
			t.Fatalf("title was sliced mid-character: %q", got)
		}
	}
}

func TestCorroborationNeedsTwoDistinctTrustedDomains(t *testing.T) {
	trusted := func(domain string) Source {
		return Source{Domain: domain, Score: ScoreAuthoritative}
	}

	single := Result{Sources: []Source{trusted("bbc.com")}}
	if !single.Grounded() {
		t.Error("one source is still grounding")
	}
	if single.Corroborated() {
		t.Error("one source must not count as corroborated")
	}

	// Two pages from the *same* domain are one source of truth, not two.
	sameDomain := Result{Sources: []Source{trusted("bbc.com"), trusted("bbc.com")}}
	if sameDomain.Corroborated() {
		t.Error("two pages on one domain are not independent corroboration")
	}

	// An untrusted domain cannot supply the second opinion.
	withUnknown := Result{Sources: []Source{
		trusted("bbc.com"),
		{Domain: "some-blog.dev", Score: ScoreUnknown},
	}}
	if withUnknown.Corroborated() {
		t.Error("an unranked domain must not corroborate")
	}

	two := Result{Sources: []Source{trusted("bbc.com"), trusted("reuters.com")}}
	if !two.Corroborated() {
		t.Error("two distinct trusted domains should corroborate")
	}
}

func TestCitationFooterIsEmptyWhenUngrounded(t *testing.T) {
	if got := (Result{}).CitationFooter(); got != "" {
		t.Errorf("ungrounded result produced a footer: %q", got)
	}
	r := Result{Sources: []Source{
		{Title: "A", URL: "https://a.example"},
		{Title: "B", URL: "https://b.example"},
	}}
	want := "Sources:\n[1] A — https://a.example\n[2] B — https://b.example"
	if got := r.CitationFooter(); got != want {
		t.Errorf("footer =\n%q\nwant\n%q", got, want)
	}
}

// A reader who opens an uncited source to check a sentence finds nothing about
// it. Listing every retrieved page under "Sources:" claims the whole list backs
// the answer, which is the opposite of what a citation is for.
func TestTheFooterListsOnlyWhatTheReplyCited(t *testing.T) {
	r := Result{Sources: []Source{
		{Title: "One", URL: "https://a.example"},
		{Title: "Two", URL: "https://b.example"},
		{Title: "Three", URL: "https://c.example"},
		{Title: "Four", URL: "https://d.example"},
	}}

	got := r.CitationFooterFor("The motion was first used in 1604 [1, 2].")
	for _, want := range []string{"[1] One", "[2] Two"} {
		if !strings.Contains(got, want) {
			t.Errorf("footer is missing %q:\n%s", want, got)
		}
	}
	for _, unwanted := range []string{"Three", "Four"} {
		if strings.Contains(got, unwanted) {
			t.Errorf("footer listed uncited source %q:\n%s", unwanted, got)
		}
	}
}

// The markers in the reply point at the original numbers. Renumbering a
// filtered list silently repoints every one of them at the wrong page.
func TestFilteredSourcesKeepTheirOriginalNumbers(t *testing.T) {
	r := Result{Sources: []Source{
		{Title: "One", URL: "https://a.example"},
		{Title: "Two", URL: "https://b.example"},
		{Title: "Three", URL: "https://c.example"},
	}}

	got := r.CitationFooterFor("Two things are true [2][3].")
	if !strings.Contains(got, "[2] Two") || !strings.Contains(got, "[3] Three") {
		t.Errorf("numbers were rewritten:\n%s", got)
	}
	if strings.Contains(got, "[1]") {
		t.Errorf("a filtered source was renumbered to [1]:\n%s", got)
	}
}

// An answer that attributes nothing must still be checkable: "here is what this
// was drawn from" beats no sources at all.
func TestAnUnattributedReplyStillGetsTheWholeList(t *testing.T) {
	r := Result{Sources: []Source{{Title: "One", URL: "https://a.example"}}}
	if got := r.CitationFooterFor("No markers here."); !strings.Contains(got, "[1] One") {
		t.Errorf("the list was dropped entirely:\n%s", got)
	}
}

// A model that cites [7] against four sources has invented it; following that
// index would panic.
func TestAnOutOfRangeCitationIsIgnored(t *testing.T) {
	r := Result{Sources: []Source{{Title: "One", URL: "https://a.example"}}}
	got := r.CitationFooterFor("Claim [7].")
	if !strings.Contains(got, "[1] One") {
		t.Errorf("an invented marker should fall back to the full list:\n%s", got)
	}
}
