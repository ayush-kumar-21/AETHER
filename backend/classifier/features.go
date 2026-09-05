// Text to a sparse feature vector.
//
// This file has a twin: python/aether_train/features.py. The two must agree
// bucket for bucket. A one-bucket disagreement does not crash — it silently
// returns wrong answers forever — so testdata/parity.json pins the agreement
// and parity_test.go asserts it on every CI run.
//
// Three choices exist only to keep that mirror provable:
//
//   - FNV-1a 32-bit, from hash/fnv. Python's builtin hash() is salted per
//     process and a library's would be a version dependency; this one is four
//     lines in either language.
//   - ASCII-only lowercasing. Unicode case folding differs subtly between Go
//     and Python, so it is sidestepped rather than matched.
//   - Indices come back strictly ascending. predict accumulates in this order
//     because floating-point addition is not associative — summing in map
//     order would make Classify non-deterministic between runs.
package classifier

import (
	"hash/fnv"
	"math"
	"sort"
	"strconv"
	"strings"
)

// featureDim is 2^18. Large enough that collisions among a few hundred
// thousand distinct n-grams are rare; small enough that the exported weight
// table stays a file a human can hold an opinion about.
const featureDim uint32 = 1 << 18

var (
	charNs = [...]int{3, 4, 5}
	wordNs = [...]int{1, 2}
)

func isSpace(b byte) bool {
	switch b {
	case ' ', '\t', '\n', '\r', '\v', '\f':
		return true
	}
	return false
}

// normalise lowercases ASCII, collapses whitespace runs to one space, and
// strips the ends. Nothing else is removed: punctuation carries the signal
// separating "ok bye" from "ok got it", and emoji are a real thing people
// send.
//
// It works over bytes rather than runes deliberately. Every byte of a
// multi-byte UTF-8 sequence is >= 0x80, so it can never be mistaken for an
// ASCII letter or a space — a byte loop and a rune loop give the same answer
// here, and the byte loop is the one Python's char loop is easy to match.
func normalise(text string) string {
	var b strings.Builder
	b.Grow(len(text))
	prevSpace := true // leading whitespace is dropped
	for i := 0; i < len(text); i++ {
		c := text[i]
		if isSpace(c) {
			if !prevSpace {
				b.WriteByte(' ')
				prevSpace = true
			}
			continue
		}
		prevSpace = false
		if c >= 'A' && c <= 'Z' {
			c += 'a' - 'A'
		}
		b.WriteByte(c)
	}
	out := b.String()
	return strings.TrimSuffix(out, " ")
}

// eachFeature calls yield with every feature string of an already-normalised
// input. Char n-grams slide over the rune-padded string, matching Python's
// character loop, which slides over code points, not bytes.
func eachFeature(norm string, yield func(string)) {
	padded := "^" + norm + "$"
	runes := []rune(padded)
	for _, n := range charNs {
		if len(runes) < n {
			continue
		}
		for i := 0; i+n <= len(runes); i++ {
			yield("c" + strconv.Itoa(n) + ":" + string(runes[i:i+n]))
		}
	}

	tokens := strings.Split(norm, " ")
	for _, n := range wordNs {
		if len(tokens) < n {
			continue
		}
		for i := 0; i+n <= len(tokens); i++ {
			yield("w" + strconv.Itoa(n) + ":" + strings.Join(tokens[i:i+n], " "))
		}
	}
}

func hashFeature(feature string) uint32 {
	h := fnv.New32a()
	_, _ = h.Write([]byte(feature))
	return h.Sum32() % featureDim
}

// featurise returns ascending indices and the matching L2-normalised values.
// Blank input returns nothing, which predict reads as "no evidence".
func featurise(text string) ([]uint32, []float64) {
	norm := normalise(text)
	if norm == "" {
		return nil, nil
	}

	counts := make(map[uint32]float64)
	eachFeature(norm, func(feature string) {
		counts[hashFeature(feature)]++
	})

	indices := make([]uint32, 0, len(counts))
	for idx := range counts {
		indices = append(indices, idx)
	}
	sort.Slice(indices, func(i, j int) bool { return indices[i] < indices[j] })

	values := make([]float64, len(indices))
	var sumSquares float64
	for i, idx := range indices {
		values[i] = counts[idx]
		sumSquares += values[i] * values[i]
	}
	if sumSquares > 0 {
		inv := 1 / math.Sqrt(sumSquares)
		for i := range values {
			values[i] *= inv
		}
	}
	return indices, values
}
