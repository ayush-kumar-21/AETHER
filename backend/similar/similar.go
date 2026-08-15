// Package similar scores how alike two short strings are.
//
// This is a port of Python's difflib.SequenceMatcher.ratio(), which the backend
// used in two places that both decide something consequential: which control on
// screen a goal names, and which contact a spoken first name resolves to. The
// exact algorithm matters — a "close enough" similarity function reorders the
// borderline cases, and the borderline cases here are "click the wrong button"
// and "text the wrong person".
//
// The algorithm is Ratcliff/Obershelp: find the longest matching block, then
// recurse into the pieces on either side of it, and score twice the total
// matched length over the combined length.
//
// difflib's autojunk heuristic is deliberately not ported. It only engages on
// sequences of 200 elements or more, and everything compared here is a UI label
// or a person's name.
package similar

// Ratio returns the similarity of a and b in [0, 1].
//
// Compared by rune rather than by byte: a byte-wise comparison scores accented
// names and non-Latin labels against the shape of their UTF-8 encoding rather
// than against their letters.
func Ratio(a, b string) float64 {
	ra, rb := []rune(a), []rune(b)
	total := len(ra) + len(rb)
	if total == 0 {
		// Two empty strings are identical, which is what difflib answers too.
		return 1.0
	}
	matches := matched(ra, rb, 0, len(ra), 0, len(rb))
	return 2.0 * float64(matches) / float64(total)
}

// RealQuickRatio is difflib's cheap upper bound on Ratio, from the lengths
// alone.
//
// Worth having separately: the caller scanning the labels read off the screen
// uses it to skip the quadratic comparison entirely whenever even a perfect
// match could not beat the incumbent.
func RealQuickRatio(a, b string) float64 {
	la, lb := len([]rune(a)), len([]rune(b))
	total := la + lb
	if total == 0 {
		return 1.0
	}
	shorter := la
	if lb < shorter {
		shorter = lb
	}
	return 2.0 * float64(shorter) / float64(total)
}

// matched is the total length of all matching blocks between the two ranges.
func matched(a, b []rune, alo, ahi, blo, bhi int) int {
	i, j, size := longestMatch(a, b, alo, ahi, blo, bhi)
	if size == 0 {
		return 0
	}
	// Recurse into what lies either side of the block, exactly as difflib's
	// get_matching_blocks does. The queue there is this recursion made
	// explicit; the depth is bounded by the length of the shorter string.
	return size +
		matched(a, b, alo, i, blo, j) +
		matched(a, b, i+size, ahi, j+size, bhi)
}

// longestMatch finds the longest block matching a[alo:ahi] and b[blo:bhi],
// returning its start in each and its size.
//
// Ties go to the earliest block in a, and then the earliest in b — the same
// rule difflib follows, and the reason two equally-good matches rank
// deterministically instead of by map order.
func longestMatch(a, b []rune, alo, ahi, blo, bhi int) (bestI, bestJ, bestSize int) {
	bestI, bestJ, bestSize = alo, blo, 0
	if alo >= ahi || blo >= bhi {
		return
	}

	// Where each rune of b occurs, so the inner loop walks only the positions
	// that can actually match rather than the whole range.
	b2j := make(map[rune][]int, bhi-blo)
	for j := blo; j < bhi; j++ {
		b2j[b[j]] = append(b2j[b[j]], j)
	}

	// j2len[j] is the length of the run ending at b[j] for the current a[i].
	// Rebuilt per row from the previous one, which is what keeps this O(n*m)
	// in time and O(m) in space.
	j2len := make(map[int]int)
	for i := alo; i < ahi; i++ {
		newJ2len := make(map[int]int)
		for _, j := range b2j[a[i]] {
			if j < blo {
				continue
			}
			if j >= bhi {
				break
			}
			k := j2len[j-1] + 1
			newJ2len[j] = k
			if k > bestSize {
				bestI, bestJ, bestSize = i-k+1, j-k+1, k
			}
		}
		j2len = newJ2len
	}
	return
}
