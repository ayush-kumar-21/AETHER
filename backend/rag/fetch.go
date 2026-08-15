package rag

// Reading the pages, not just the search engine's previews.
//
// Retrieval used to stop at DuckDuckGo's results page: it scraped the ~320
// character blurb shown under each hit and put that in the prompt. The model
// was never reasoning about a source, only about a search preview, and an
// answer built on two sentences of preview reads exactly as thin as it is.
//
// This opens the results. Everything here treats a URL as hostile input,
// because it is: the address came from a search engine, the body came from a
// stranger, and both reach a prompt. Hence the address guard below, the size
// cap, the content-type check and the per-request deadline — a fetch that goes
// wrong has to fail as one dropped source, never as a hang or a request to
// something on the local network.

import (
	"context"
	"fmt"
	"html"
	"io"
	"log"
	"net"
	"net/http"
	"net/url"
	"regexp"
	"strings"
	"sync"
	"time"
)

const (
	// FetchTimeout bounds one page. Generous enough for a slow news site,
	// short enough that three of them in parallel cannot stall a reply.
	FetchTimeout = 8 * time.Second

	// FetchBytes caps a single response. A page that needs more than this to
	// say anything is a page whose prose is not the point.
	FetchBytes = 2 << 20 // 2 MiB

	// FetchSources is how many of the ranked sources are actually opened.
	// Beyond this the marginal source adds latency and tokens without adding a
	// distinct claim, and Corroborated() only needs two.
	FetchSources = 3

	// PassageChars is the per-source budget once a real page has been read —
	// far larger than SnippetChars, because there is finally something worth
	// spending it on.
	PassageChars = 2200

	// DeepContextChars is the evidence ceiling when pages were read. The
	// snippet-only ceiling stays at ContextChars; this one is what having real
	// prose is for.
	DeepContextChars = 9000
)

// fetchClient is separate from anything else in the process: it carries the
// address guard, and it must never be reused for a request to somewhere trusted.
var fetchClient = &http.Client{
	Timeout: FetchTimeout,
	Transport: &http.Transport{
		DialContext:         guardedDial,
		TLSHandshakeTimeout: FetchTimeout,
		DisableKeepAlives:   true,
	},
	// A search result routinely redirects. Each hop is re-dialled through the
	// same guard, so a redirect cannot be used to reach an address the first
	// one was refused for.
	CheckRedirect: func(req *http.Request, via []*http.Request) error {
		if len(via) >= 5 {
			return fmt.Errorf("too many redirects")
		}
		return checkURL(req.URL)
	},
}

// guardedDial refuses to open a connection to anything that is not a public
// address.
//
// The check is on the resolved IP and the dial is to that same IP, which is
// what closes the DNS-rebinding window: a name that resolves public on the
// check and private a moment later never gets a second lookup.
func guardedDial(ctx context.Context, network, addr string) (net.Conn, error) {
	host, port, err := net.SplitHostPort(addr)
	if err != nil {
		return nil, err
	}
	ips, err := net.DefaultResolver.LookupIPAddr(ctx, host)
	if err != nil {
		return nil, err
	}
	dialer := &net.Dialer{Timeout: FetchTimeout}
	for _, ip := range ips {
		if !publicIP(ip.IP) {
			continue
		}
		return dialer.DialContext(ctx, network, net.JoinHostPort(ip.IP.String(), port))
	}
	return nil, fmt.Errorf("refusing to fetch %s: no public address", host)
}

// publicIP reports whether ip is somewhere on the internet rather than on this
// machine or this network.
func publicIP(ip net.IP) bool {
	if ip.IsLoopback() || ip.IsPrivate() || ip.IsUnspecified() ||
		ip.IsLinkLocalUnicast() || ip.IsLinkLocalMulticast() || ip.IsMulticast() {
		return false
	}
	// Carrier-grade NAT, 100.64.0.0/10. Not covered by IsPrivate, and it is
	// where a fair number of home routers and VPN endpoints live.
	if v4 := ip.To4(); v4 != nil && v4[0] == 100 && v4[1] >= 64 && v4[1] <= 127 {
		return false
	}
	return true
}

// checkURL rejects a URL before a connection is attempted.
func checkURL(u *url.URL) error {
	if u.Scheme != "http" && u.Scheme != "https" {
		return fmt.Errorf("refusing to fetch a %q URL", u.Scheme)
	}
	if u.Hostname() == "" {
		return fmt.Errorf("refusing to fetch a URL with no host")
	}
	return nil
}

// FetchPage retrieves one page as readable text, or "" when it could not be
// read.
//
// A failure is never an error the caller has to handle: one unreadable source
// out of several is a smaller evidence block, not a failed answer.
func FetchPage(raw string) (string, error) {
	u, err := url.Parse(raw)
	if err != nil {
		return "", err
	}
	if err := checkURL(u); err != nil {
		return "", err
	}

	req, err := http.NewRequest(http.MethodGet, u.String(), nil)
	if err != nil {
		return "", err
	}
	// The same browser agent the search endpoint needs: a good number of sites
	// serve a stub or a consent wall to anything that does not look like one.
	req.Header.Set("User-Agent", ddgUserAgent)
	req.Header.Set("Accept", "text/html,application/xhtml+xml,text/plain;q=0.9")
	req.Header.Set("Accept-Language", "en")

	resp, err := fetchClient.Do(req)
	if err != nil {
		return "", err
	}
	defer resp.Body.Close()

	if resp.StatusCode != http.StatusOK {
		return "", fmt.Errorf("HTTP %d", resp.StatusCode)
	}
	// An image, an archive or an installer is not prose, and running the tag
	// stripper over a binary produces convincing-looking noise rather than
	// nothing. PDFs are the exception and are worth the exception: they are
	// where the primary sources live — statute, standards, filings, papers.
	contentType := resp.Header.Get("Content-Type")
	isPDF := strings.Contains(contentType, "application/pdf") ||
		strings.HasSuffix(strings.ToLower(u.Path), ".pdf")
	if !isPDF && contentType != "" &&
		!strings.Contains(contentType, "text/html") &&
		!strings.Contains(contentType, "text/plain") &&
		!strings.Contains(contentType, "application/xhtml") {
		return "", fmt.Errorf("not a readable document (%s)", contentType)
	}

	limit := int64(FetchBytes)
	if isPDF {
		limit = PDFBytes
	}
	body, err := io.ReadAll(io.LimitReader(resp.Body, limit))
	if err != nil {
		return "", err
	}

	if isPDF {
		return PDFText(body)
	}
	return Readable(string(body)), nil
}

// FetchAll reads several pages at once, keyed by URL.
//
// Concurrent because this is the one genuinely network-bound thing the backend
// does: three sequential fetches is three round trips of latency added to every
// grounded answer, and they have nothing to say to each other.
// A nil fetch returns nothing rather than defaulting to the real fetcher. The
// default has to be the safe direction: a caller that forgets to wire this —
// every test constructing a bare Engine — must make no outbound request at all,
// not silently reach whatever the live search returned that day.
func FetchAll(urls []string, fetch func(string) (string, error)) map[string]string {
	if fetch == nil {
		return nil
	}

	var mu sync.Mutex
	pages := make(map[string]string, len(urls))

	var wg sync.WaitGroup
	for _, u := range urls {
		wg.Add(1)
		go func(link string) {
			defer wg.Done()
			text, err := fetch(link)
			if err != nil {
				log.Printf("[aether] could not read %s: %v", link, err)
				return
			}
			if strings.TrimSpace(text) == "" {
				return
			}
			mu.Lock()
			pages[link] = text
			mu.Unlock()
		}(u)
	}
	wg.Wait()
	return pages
}

// ---------------------------------------------------------------------------
// Turning a page into prose
// ---------------------------------------------------------------------------

// Blocks whose *contents* are not prose. cleanHTML strips tags and would leave
// the script body behind as text, which is how a page's JavaScript ends up in
// an evidence block reading like a quotation.
//
// One pattern per tag rather than one alternation with a backreference: Go's
// regexp is RE2 and has no backreferences at all, which is the same property
// that makes it safe to run over a hostile 2 MiB page — no pattern here can
// backtrack, whatever the document does.
var dropBlocks = func() []*regexp.Regexp {
	tags := []string{"script", "style", "noscript", "template", "svg",
		"nav", "footer", "header", "form", "aside"}
	out := make([]*regexp.Regexp, len(tags))
	for i, tag := range tags {
		out[i] = regexp.MustCompile(`(?is)<` + tag + `\b[^>]*>.*?</\s*` + tag + `\s*>`)
	}
	return out
}()

// Comments, and the tags that mark where one paragraph ends and the next
// begins — kept as newlines so passages can be split on them afterwards.
var (
	htmlComment = regexp.MustCompile(`(?s)<!--.*?-->`)
	blockBreak  = regexp.MustCompile(`(?i)</(p|div|section|article|li|h[1-6]|tr|blockquote)\s*>|<br\s*/?>`)
	manyNewline = regexp.MustCompile(`\n{2,}`)
	manySpace   = regexp.MustCompile(`[^\S\n]{2,}`)
)

// Readable turns an HTML document into the prose a reader would see.
//
// Deliberately not a full readability implementation: no DOM, no scoring of
// candidate containers, no dependency. Dropping the blocks that are never prose
// and keeping paragraph boundaries recovers the article on the overwhelming
// majority of pages, and the passage ranking downstream is what handles the
// rest — an unranked navigation crumb that survives simply never scores.
func Readable(document string) string {
	text := htmlComment.ReplaceAllString(document, " ")
	for _, block := range dropBlocks {
		text = block.ReplaceAllString(text, " ")
	}
	text = blockBreak.ReplaceAllString(text, "\n")
	text = htmlTagRE.ReplaceAllString(text, " ")
	text = html.UnescapeString(text)
	text = manySpace.ReplaceAllString(text, " ")

	// Trim each line, then collapse the runs of blank ones that block removal
	// leaves behind.
	lines := strings.Split(text, "\n")
	for i, l := range lines {
		lines[i] = strings.TrimSpace(l)
	}
	text = manyNewline.ReplaceAllString(strings.Join(lines, "\n"), "\n")
	return strings.TrimSpace(text)
}

// Passages splits readable text into candidate blocks for ranking.
//
// Short lines are dropped rather than ranked: a page is mostly menu labels,
// bylines and cookie notices by line count, and none of them are ever the
// answer. The floor is what keeps them out of the evidence block without
// needing to identify what they are.
func Passages(text string) []string {
	var out []string
	for _, block := range strings.Split(text, "\n") {
		block = strings.TrimSpace(block)
		if len([]rune(block)) < 80 {
			continue
		}
		out = append(out, block)
	}
	return out
}
