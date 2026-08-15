package sys

import (
	"fmt"
	"log"
	"sort"
	"strconv"
	"strings"
	"unicode"

	"github.com/azuredrive/aether/backend/similar"
)

// Where things are on screen.
//
// This used to be an accessibility bridge: System Events was asked, through
// `osascript`, for the frontmost application's UI element tree. It worked and
// it was the slowest thing in the interaction loop by a wide margin — a
// scripting host per query, an Apple Event across a process boundary, and the
// target app then walking its own tree on its main thread. It also only ever
// saw one window of one app, and returned nothing at all for anything not
// natively accessible.
//
// Now the same question is answered from the pixels, by [detectText], on the
// frame the vision loop was capturing anyway. The model still does the seeing;
// this only does the aiming. A misread produces the wrong button rather than a
// click at a coordinate that exists nowhere on screen.

// maxScreenElements caps how many labels one frame may contribute.
//
// Not a memory bound — the whole list is rendered into the prompt, and a dense
// screen (a spreadsheet, a wall of documentation) can OCR into many hundreds of
// lines that cost tokens on every single step and bury the handful of controls
// that matter.
const maxScreenElements = 120

// Field and record separators for the C side's output.
//
// Control characters rather than punctuation: a label containing "|" is
// ordinary ("File | Edit"), a label containing U+001F is not.
const (
	fieldSep  = "\x1f"
	recordSep = "\x1e"
)

// UIElement is one thing on screen that can be aimed at.
//
// Geometry is in logical points, which is what the cursor moves in — the
// conversion from captured pixels happens once, in [parseTextBoxes], where the
// display scale is known.
type UIElement struct {
	Index  int
	Role   string // "Text" for anything read off the screen
	Name   string
	X, Y   int
	Width  int
	Height int
}

// CenterX is the horizontal midpoint of the element's rectangle.
func (e UIElement) CenterX() int { return e.X + e.Width/2 }

// CenterY is the vertical midpoint of the element's rectangle.
func (e UIElement) CenterY() int { return e.Y + e.Height/2 }

// Label is the best human-readable name for this element.
func (e UIElement) Label() string {
	if e.Name != "" {
		return e.Name
	}
	return "Unnamed " + e.Role
}

// HasGeometry reports whether this element occupies a real, clickable
// rectangle.
//
// A box that rounded away to nothing has a centre of (0, 0) — the Apple menu on
// macOS — so clicking it is both wrong and disruptive. Those are dropped rather
// than offered as targets.
func (e UIElement) HasGeometry() bool { return e.Width > 0 && e.Height > 0 }

// InteractiveElements returns everything legible on screen, with coordinates.
//
// The planner's cheap look at the desktop: the interaction loop already has a
// frame in hand and reads Screenshot.Elements straight off it, but the planner
// has no image and needs one taken.
//
// It wants labels and never an image, so this deliberately does not go through
// CaptureScreen: that encodes a PNG and base64s it for the vision loop, and
// every byte of that work was being thrown away here on every observation.
func InteractiveElements() []UIElement {
	shot, ok := elementsFrame()
	if !ok {
		return nil
	}
	return shot.Elements
}

// parseTextBoxes turns the detector's record list into elements.
//
// scale is captured pixels per logical point. The detector answers in pixels
// because that is the space it read; everything downstream clicks in points,
// and doing the division here means nothing else has to know that HiDPI
// displays exist.
func parseTextBoxes(raw string, scale float64) []UIElement {
	if scale <= 0 {
		scale = 1
	}

	var elements []UIElement
	for _, record := range strings.Split(raw, recordSep) {
		if record == "" {
			continue
		}
		parts := strings.Split(record, fieldSep)
		if len(parts) < 5 {
			continue
		}

		// The four numbers are taken from the *end* of the record: a label
		// containing the separator would shift every field after it, and a
		// shifted geometry is a click at the wrong place on screen rather than a
		// visibly wrong name.
		geom := parts[len(parts)-4:]
		x, okX := parseCoord(geom[0], scale)
		y, okY := parseCoord(geom[1], scale)
		w, okW := parseCoord(geom[2], scale)
		h, okH := parseCoord(geom[3], scale)
		if !(okX && okY && okW && okH) {
			continue
		}

		text := cleanLabel(strings.Join(parts[:len(parts)-4], fieldSep))
		if text == "" {
			continue
		}

		element := UIElement{Role: "Text", Name: text, X: x, Y: y, Width: w, Height: h}
		if !element.HasGeometry() {
			continue
		}
		elements = append(elements, element)
	}

	// Reading order. Vision does not promise one, and the index is what the
	// model is asked to answer with — a list that jumps around the screen is
	// both harder to pick from and harder to read back in a log.
	sort.SliceStable(elements, func(i, j int) bool {
		if elements[i].Y != elements[j].Y {
			return elements[i].Y < elements[j].Y
		}
		return elements[i].X < elements[j].X
	})
	for i := range elements {
		elements[i].Index = i + 1
	}
	return elements
}

// isGlyphNoise reports whether r is the sort of character an icon reads as.
func isGlyphNoise(r rune) bool {
	return unicode.IsPunct(r) || unicode.IsSymbol(r) || unicode.IsSpace(r)
}

// cleanLabel strips the glyph an icon leaves on the front of an OCR'd label.
//
// Every item in the Apple menu came back carrying one: "• About This Mac",
// "* App Store", "• Restart...". Vision is not wrong — it read the icon beside
// the text and those pixels really do look like a bullet — but the label is
// what a goal is matched against, and "restart" against "• Restart..." scores
// 0.74 where the fast path needs 0.9. So the whole no-model path was dead for
// every menu item on screen.
//
// Left only. A trailing "..." is real: it is macOS telling the user that item
// opens a dialog rather than acting immediately, which is worth the model
// seeing. [matchKey] is where it stops mattering.
//
// A label that is *entirely* noise ("••", an icon with no text beside it) is
// returned empty and dropped by the caller: nothing the user can say will ever
// name it, so it is prompt tokens with no click behind them.
func cleanLabel(s string) string {
	return strings.TrimLeftFunc(strings.TrimSpace(s), isGlyphNoise)
}

// matchKey is the form a label or a goal is compared in.
//
// Trims both ends, unlike [cleanLabel]: "Restart..." and "restart" have to
// reach each other, and the ellipsis that is worth showing the model is only in
// the way here.
func matchKey(s string) string {
	return strings.ToLower(strings.TrimFunc(s, isGlyphNoise))
}

// parseCoord reads one pixel measurement and converts it to logical points.
func parseCoord(s string, scale float64) (int, bool) {
	f, ok := parseFloat(s)
	if !ok {
		return 0, false
	}
	return int(f / scale), true
}

func parseFloat(s string) (float64, bool) {
	f, err := strconv.ParseFloat(strings.TrimSpace(s), 64)
	if err != nil {
		return 0, false
	}
	return f, true
}

// ElementAt returns the element carrying index, or false.
//
// Models invent indices freely, so this is a lookup rather than a slice offset:
// asking for element 12 of a five-element list must be a miss, not a panic.
func ElementAt(elements []UIElement, index int) (UIElement, bool) {
	for _, e := range elements {
		if e.Index == index {
			return e, true
		}
	}
	return UIElement{}, false
}

// FindBestMatch returns the element whose label best matches goal.
//
// Returns false when nothing reaches threshold. The threshold matters more than
// the scoring: a loose match here is a confident click on the wrong control,
// which is worse than asking.
func FindBestMatch(elements []UIElement, goal string, threshold float64) (UIElement, bool) {
	if len(elements) == 0 {
		return UIElement{}, false
	}

	goalLower := matchKey(goal)
	// Invariant across the whole scan — recomputing it per element re-split and
	// re-hashed the same string once for every label on screen.
	goalWords := fieldSet(goalLower)

	bestScore := 0.0
	var best UIElement
	found := false

	for _, elem := range elements {
		label := matchKey(elem.Label())
		if label == "" || strings.HasPrefix(label, "unnamed") {
			continue
		}

		// Cheap set intersection first: it feeds the keyword boost and, with
		// it, the ceiling used to decide whether the quadratic ratio is worth
		// computing at all.
		overlap := 0
		for _, w := range strings.Fields(label) {
			if goalWords[w] {
				overlap++
			}
		}
		boost := 0.1 * float64(overlap)

		var score float64
		if strings.Contains(label, goalLower) || strings.Contains(goalLower, label) {
			// Floor of 0.9 — always worth scoring precisely.
			score = 0.9 + similar.Ratio(goalLower, label)*0.1 + boost
		} else {
			// A hard upper bound obtainable from the lengths alone. When even a
			// perfect match could not beat the incumbent, skip the comparison.
			if similar.RealQuickRatio(goalLower, label)+boost <= bestScore {
				continue
			}
			score = similar.Ratio(goalLower, label) + boost
		}

		if score > bestScore {
			bestScore, best, found = score, elem, true
		}
	}

	if found && bestScore >= threshold {
		log.Printf("[aether] best match for %q: %q (score=%.2f) at (%d, %d)",
			goal, best.Label(), bestScore, best.CenterX(), best.CenterY())
		return best, true
	}
	log.Printf("[aether] no on-screen label matched goal %q (best score=%.2f)", goal, bestScore)
	return UIElement{}, false
}

func fieldSet(s string) map[string]bool {
	set := make(map[string]bool)
	for _, w := range strings.Fields(s) {
		set[w] = true
	}
	return set
}

// FormatElements renders the detected labels as a numbered list for a model.
//
// The index is what the model is asked to answer with, which is why it is the
// first thing on every line.
func FormatElements(elements []UIElement) string {
	if len(elements) == 0 {
		return "No text was readable on screen."
	}
	lines := []string{"Text found on screen, with the coordinates of its centre:"}
	for _, e := range elements {
		label := e.Label()
		if strings.HasPrefix(label, "Unnamed") {
			continue
		}
		lines = append(lines, fmt.Sprintf("  [%d] %q at (%d, %d)",
			e.Index, label, e.CenterX(), e.CenterY()))
	}
	return strings.Join(lines, "\n")
}
