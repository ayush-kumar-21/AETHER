package rag

// Reading PDFs.
//
// Dropping them was costing the most authoritative sources on the page. A
// question about parliamentary procedure returned a govinfo.gov PDF of the
// House Practice manual; one about TCP returned a Cornell lecture. Both are
// primary sources, and both were refused for not being HTML.
//
// This is the one place the backend takes a dependency it could otherwise
// avoid, and that was a deliberate call rather than an oversight: PDF text
// extraction means an xref table (or an xref *stream*), object streams,
// FlateDecode, font descriptors and CID encodings before a single character
// comes out. A hand-rolled version would not fail loudly on the formats it did
// not implement — it would emit plausible-looking garbage into an evidence
// block, which is the worst possible failure for something whose entire job is
// being citable. ledongthuc/pdf is a maintained fork of rsc.io/pdf (same API,
// zero transitive dependencies) kept for exactly this reason: the original is
// unmaintained and carries an unfixed stack-overflow DoS, GO-2026-5781.

import (
	"bytes"
	"fmt"
	"math"
	"sort"
	"strings"
	"unicode"

	"github.com/ledongthuc/pdf"
)

const (
	// PDFBytes caps a PDF response. Larger than the HTML cap because a PDF
	// carries its fonts and images inline, so the same amount of prose costs
	// several times the bytes.
	PDFBytes = 8 << 20 // 8 MiB

	// PDFMaxPages bounds extraction. The evidence block is capped at a few
	// thousand characters regardless, so reassembling page 200 is work whose
	// output is discarded before it is read.
	PDFMaxPages = 30

	// spaceGapRatio is the horizontal gap, as a fraction of font size, that
	// counts as a word break rather than kerning.
	//
	// Far below the width of a space glyph (~0.25 em) on purpose. Plenty of
	// real PDFs report every fragment with W = 0 and barely advance X — the
	// govinfo House Practice manual does — so the gap at a genuine word break
	// is a rounding artefact of a point or less, not a space width. At 0.15 it
	// extracted as "PreviousQuestion" and "ScopeofMotion"; at 0.05 the same
	// document reads correctly.
	//
	// This is also why the threshold matters more than it looks: relevance.Rank
	// tokenises on word boundaries, so a welded "PreviousQuestion" is a single
	// token that a search for "previous question" cannot match, and the passage
	// carrying the answer never gets picked.
	spaceGapRatio = 0.05

	// lineTolerance is how far apart two baselines can be, in points, and still
	// count as the same line of text. Roughly a third of a normal body-text
	// line, which is enough to absorb subscripts and the small vertical drift
	// of a justified line without merging two real ones.
	lineTolerance = 3.0
)

// PDFText extracts the readable text of a PDF.
//
// Returns an error rather than partial nonsense when the document cannot be
// read: a source that contributes garbage is worse than one that contributes
// nothing, because the garbage still arrives labelled as evidence.
func PDFText(data []byte) (text string, err error) {
	// rsc.io/pdf reports structural problems by panicking rather than
	// returning — a malformed xref, an unsupported filter, a missing object.
	// This input came off the internet, so every one of those is reachable by
	// anything that can get itself into a search result, and none of them may
	// take the backend down.
	defer func() {
		if r := recover(); r != nil {
			text, err = "", fmt.Errorf("malformed PDF: %v", r)
		}
	}()

	reader, err := pdf.NewReader(bytes.NewReader(data), int64(len(data)))
	if err != nil {
		return "", err
	}

	pages := reader.NumPage()
	if pages > PDFMaxPages {
		pages = PDFMaxPages
	}

	var out strings.Builder
	for i := 1; i <= pages; i++ {
		page := reader.Page(i)
		if page.V.IsNull() {
			continue
		}
		if body := pageText(page.Content().Text); body != "" {
			out.WriteString(body)
			out.WriteString("\n")
		}
	}

	result := strings.TrimSpace(out.String())
	if result == "" {
		// A scanned document is images of text, and no amount of parsing gets
		// prose out of it. Saying so beats returning "" and letting the caller
		// treat an image-only PDF as an empty page.
		return "", fmt.Errorf("no extractable text (likely a scan)")
	}
	if !looksLikeProse(result) {
		return "", fmt.Errorf("extracted text is not readable prose (subset font encoding)")
	}
	return result, nil
}

const (
	// minProseChars is the least text worth judging. A title page legitimately
	// has few enough characters that the ratio below says nothing.
	minProseChars = 200

	// minLetterRatio is the share of non-space characters that must be letters
	// or digits for the extraction to be prose. English runs about 0.85 even
	// counting punctuation; a glyph-code dump runs far below 0.4, so the
	// threshold sits in the gap with room either side.
	minLetterRatio = 0.6
)

// looksLikeProse reports whether extracted text is words rather than glyph
// codes.
//
// A PDF that subsets its font can map "T" to byte 0x21, and a reader without
// the font's ToUnicode table hands back "!" with complete confidence. Cornell's
// TCP lecture extracts as `!"#$%&'()*'&+"(,-.)` — the right number of
// characters, every one of them wrong.
//
// That failure has to be caught here rather than left to the model. The text
// arrives labelled EVIDENCE from a .edu domain, which is exactly the framing
// that makes nonsense look like something worth quoting. Dropping the source is
// the outcome that was already happening before PDFs were read at all, so this
// costs nothing that was previously working.
func looksLikeProse(s string) bool {
	var letters, printable int
	for _, r := range s {
		if unicode.IsSpace(r) {
			continue
		}
		printable++
		if unicode.IsLetter(r) || unicode.IsDigit(r) {
			letters++
		}
	}
	if printable < minProseChars {
		return false
	}
	return float64(letters)/float64(printable) >= minLetterRatio
}

// pageText reassembles positioned glyph runs into reading order.
//
// A PDF stores text as fragments at coordinates, not as sentences: one word can
// arrive as four fragments, and the line above one already emitted can come
// later in the stream. Grouping by baseline and sorting each group left to
// right is what turns that back into something readable.
//
// Bucketed by a quantised Y rather than sorted with a tolerance comparator,
// because "within 3 points of" is not transitive — a can match b and b match c
// while a and c do not — and a sort comparator that is not a strict weak
// ordering silently produces a wrong order rather than an error.
func pageText(frags []pdf.Text) string {
	if len(frags) == 0 {
		return ""
	}

	lines := make(map[int][]pdf.Text)
	for _, f := range frags {
		if strings.TrimSpace(f.S) == "" {
			continue
		}
		key := int(math.Round(f.Y / lineTolerance))
		lines[key] = append(lines[key], f)
	}

	keys := make([]int, 0, len(lines))
	for k := range lines {
		keys = append(keys, k)
	}
	// PDF's Y increases upward, so the top of the page is the largest key.
	sort.Sort(sort.Reverse(sort.IntSlice(keys)))

	var out strings.Builder
	for _, k := range keys {
		row := lines[k]
		sort.SliceStable(row, func(i, j int) bool { return row[i].X < row[j].X })

		var line strings.Builder
		for i, f := range row {
			if i > 0 {
				prev := row[i-1]
				// A PDF puts no spaces between fragments; the gap is the
				// space. Fragments inside a word are laid flush, so any real
				// gap is meaningful — but kerning and rounding leave small
				// positive ones, hence a floor rather than "> 0".
				//
				// Erring low on purpose. The two failure modes are not equally
				// bad: a missed space welds two words into one token no reader
				// or model recovers ("congestioncontrol"), while a spurious one
				// merely splits a word that is still legible either side of it.
				if f.X-(prev.X+prev.W) > f.FontSize*spaceGapRatio {
					line.WriteString(" ")
				}
			}
			line.WriteString(f.S)
		}
		if text := strings.TrimSpace(line.String()); text != "" {
			out.WriteString(text)
			out.WriteString("\n")
		}
	}
	return out.String()
}
