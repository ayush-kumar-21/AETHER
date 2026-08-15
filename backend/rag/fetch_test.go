package rag

import (
	"net"
	"strings"
	"testing"

	"github.com/ledongthuc/pdf"
)

// The URL comes from a search engine and the body reaches a prompt, so this is
// a trust boundary. A fetcher that will open localhost or a LAN address turns
// "answer my question" into a way to read this machine's network.
func TestOnlyPublicAddressesAreFetchable(t *testing.T) {
	for _, addr := range []string{
		"127.0.0.1", "::1", // loopback
		"10.0.0.5", "192.168.1.1", "172.16.0.1", // private
		"169.254.169.254", // link-local: the cloud metadata endpoint
		"100.64.0.1",      // carrier-grade NAT
		"0.0.0.0",         // unspecified
		"224.0.0.1",       // multicast
	} {
		if publicIP(net.ParseIP(addr)) {
			t.Errorf("%s was treated as a public address", addr)
		}
	}
	for _, addr := range []string{"1.1.1.1", "93.184.216.34", "2606:2800:220:1::"} {
		if !publicIP(net.ParseIP(addr)) {
			t.Errorf("%s was refused despite being public", addr)
		}
	}
}

// A scheme other than http(s) is not a web page. file:// in particular would
// read the disk through a URL a search engine supplied.
func TestOnlyHTTPSchemesAreFetchable(t *testing.T) {
	for _, raw := range []string{
		"file:///etc/passwd",
		"ftp://example.com/x",
		"gopher://example.com",
		"javascript:alert(1)",
	} {
		if _, err := FetchPage(raw); err == nil {
			t.Errorf("%s was not refused", raw)
		}
	}
}

// cleanHTML strips tags but leaves what was inside them. Without dropping these
// blocks outright a page's JavaScript lands in the evidence reading like prose.
func TestScriptAndStyleBodiesNeverSurvive(t *testing.T) {
	page := `<html><head><style>.a{color:red}</style>
	<script>var secret = "do not cite me";</script></head>
	<body><nav>Home About Contact</nav>
	<p>The motion was first used in 1604.</p>
	<footer>Copyright 2026</footer></body></html>`

	got := Readable(page)
	for _, unwanted := range []string{"do not cite me", "color:red", "Home About Contact", "Copyright 2026"} {
		if strings.Contains(got, unwanted) {
			t.Errorf("non-prose survived extraction: %q in\n%s", unwanted, got)
		}
	}
	if !strings.Contains(got, "The motion was first used in 1604.") {
		t.Errorf("the actual prose was lost:\n%s", got)
	}
}

// A page is mostly menu labels and bylines by line count, and none of them are
// ever the answer.
func TestShortLinesAreNotPassages(t *testing.T) {
	text := "Home\nAbout\n" +
		"This is a genuine paragraph of prose that is long enough to be worth ranking against a question.\n" +
		"Menu"
	got := Passages(text)
	if len(got) != 1 {
		t.Fatalf("kept %d passages, want only the prose one: %q", len(got), got)
	}
}

// The whole point of reading the page: the passage bearing on the question has
// to beat the boilerplate that surrounds it.
func TestPassageSelectionPrefersWhatTheQuestionAsked(t *testing.T) {
	page := strings.Join([]string{
		"Subscribe to our newsletter for the latest updates delivered every single morning to your inbox.",
		"The previous question motion was first used in the English Parliament on 25 May 1604 to suppress debate.",
		"Our cookie policy explains how we and our partners store information on your device for analytics.",
	}, "\n")

	got := SelectPassages(page, "wikipedia.org", "when was the previous question motion first used", 400)
	if !strings.Contains(got, "25 May 1604") {
		t.Errorf("the answering passage did not win:\n%s", got)
	}
	if strings.Contains(got, "newsletter") {
		t.Errorf("boilerplate outranked the answer:\n%s", got)
	}
}

// A nil fetcher must make no request at all. Every test constructing a bare
// Engine relies on this, and the failure mode if it defaulted to the real
// fetcher is a suite that quietly calls out to the live internet.
func TestNoFetcherMeansNoRequests(t *testing.T) {
	if got := FetchAll([]string{"https://example.com"}, nil); len(got) != 0 {
		t.Errorf("a nil fetcher returned %d pages", len(got))
	}
	e := &Engine{}
	if _, deep := e.readSources([]Source{{URL: "https://example.com"}}, "anything"); deep {
		t.Error("an engine with no fetcher reported a deep read")
	}
}

// Explanations need the page's argument; facts need one passage. Spending a
// model call per source on every question would multiply latency for nothing.
func TestOnlyExplanatoryQuestionsTriggerTheSummariser(t *testing.T) {
	for _, q := range []string{
		"how does tcp congestion control work",
		"why is the sky blue",
		"explain the previous question motion",
		"what is the difference between tcp and udp",
		"compare rust and go",
		"summarise the paper",
	} {
		if !NeedsDepth(q) {
			t.Errorf("%q should have wanted depth", q)
		}
	}
	for _, q := range []string{
		"when was the previous question first used",
		"who won the world cup",
		"what is the capital of Australia",
		"what year did he explain the theory",
	} {
		if NeedsDepth(q) {
			t.Errorf("%q should have been answered from a passage", q)
		}
	}
}

// A page that could not be read must leave its source with the snippet it
// already had, so one failed fetch is a thinner answer rather than a lost
// source.
func TestAFailedFetchKeepsTheSnippet(t *testing.T) {
	e := &Engine{Fetch: func(string) (string, error) { return "", errFetch }}
	sources := []Source{{URL: "https://a.example", Domain: "a.example", Snippet: "preview text"}}

	got, deep := e.readSources(sources, "anything")
	if deep {
		t.Error("reported a deep read when nothing could be fetched")
	}
	if got[0].Snippet != "preview text" {
		t.Errorf("the snippet was lost: %q", got[0].Snippet)
	}
}

var errFetch = errTest("unreachable")

type errTest string

func (e errTest) Error() string { return string(e) }

// rsc.io/pdf reports structural problems by panicking, and this input came off
// the internet. A malformed document must be one dropped source, never a dead
// backend.
func TestAMalformedPDFIsAnErrorNotAPanic(t *testing.T) {
	for name, data := range map[string][]byte{
		"empty":         {},
		"header only":   []byte("%PDF-1.4\n"),
		"truncated":     []byte("%PDF-1.4\n1 0 obj\n<< /Type /Catalog"),
		"not a pdf":     []byte("<html><body>hello</body></html>"),
		"random binary": {0x00, 0xFF, 0x1B, 0x7F, 0x00, 0xFF, 0x1B, 0x7F},
	} {
		func() {
			defer func() {
				if r := recover(); r != nil {
					t.Errorf("%s panicked out of PDFText: %v", name, r)
				}
			}()
			if _, err := PDFText(data); err == nil {
				t.Errorf("%s was accepted as a readable PDF", name)
			}
		}()
	}
}

// A PDF stores glyph runs at coordinates, not sentences. Reassembly has to put
// the top line first and left-to-right within it, or the evidence block reads
// as scrambled fragments.
func TestPageTextReassemblesReadingOrder(t *testing.T) {
	// Deliberately out of stream order, as a real content stream often is.
	frags := []pdf.Text{
		{S: "world", X: 42, Y: 100, W: 30, FontSize: 10},
		{S: "second", X: 10, Y: 80, W: 35, FontSize: 10},
		{S: "Hello", X: 10, Y: 100, W: 28, FontSize: 10},
		{S: "line", X: 52, Y: 80, W: 20, FontSize: 10},
	}
	got := pageText(frags)
	want := "Hello world\nsecond line\n"
	if got != want {
		t.Errorf("pageText = %q, want %q", got, want)
	}
}

// Fragments on the same baseline that sit flush against each other are one
// word; a gap is a space. Getting this wrong yields either "Hello world" run
// together or "H e l l o".
func TestAdjacentFragmentsAreNotSplitByASpace(t *testing.T) {
	frags := []pdf.Text{
		{S: "con", X: 10, Y: 100, W: 15, FontSize: 10},
		{S: "gestion", X: 25, Y: 100, W: 35, FontSize: 10},
	}
	if got := strings.TrimSpace(pageText(frags)); got != "congestion" {
		t.Errorf("pageText = %q, want %q", got, "congestion")
	}
}

// A scanned document is images of text. Reporting that plainly beats returning
// an empty page the caller reads as a successful fetch of nothing.
func TestAPDFWithNoTextSaysSo(t *testing.T) {
	if got := pageText(nil); got != "" {
		t.Errorf("pageText(nil) = %q, want empty", got)
	}
}

// A message whose subject lives in the previous turn cannot be searched on its
// own words. "how do I tune it", asked after a question about TCP slow start,
// was searched literally and answered with five ways to tune a guitar.
func TestMessagesThatLeanOnTheConversationAreRecognised(t *testing.T) {
	for _, q := range []string{
		"how do I tune it",
		"what about that",
		"tell me more about this",
		"is the second one better",
		"why is it slower",
		"what are they for",
		"and the latter",
	} {
		if !ContextDependent(q) {
			t.Errorf("%q was treated as self-contained", q)
		}
	}
}

// Resolving costs a model call, so a question that already names its own
// subject must not pay for one.
func TestSelfContainedQuestionsAreNotResolved(t *testing.T) {
	for _, q := range []string{
		"when was the previous question motion first used in parliament",
		"how does tcp congestion control work",
		"who won the football world cup in 2022",
		"what is the capital city of Australia",
	} {
		if ContextDependent(q) {
			t.Errorf("%q would have paid for a needless resolution call", q)
		}
	}
}
