package sys

import (
	"strconv"
	"strings"
	"testing"
)

// The parsing and matching here decide where a click lands. Nothing in this
// file runs the detector: the record shape is fed in directly, which is the
// only way to test the cases that matter — a label containing the field
// separator, a box that rounded away to nothing, and the pixel-to-point
// conversion that a Retina display makes the difference between a click on the
// button and a click at twice its offset.

// box renders one detector record. Coordinates are captured pixels.
func box(text string, x, y, w, h int) string {
	parts := []string{text, strconv.Itoa(x), strconv.Itoa(y),
		strconv.Itoa(w), strconv.Itoa(h)}
	return strings.Join(parts, fieldSep) + recordSep
}

var detected = box("Save", 100, 200, 80, 30) +
	box("Cancel", 300, 200, 80, 30) +
	box("Search", 10, 40, 200, 24)

func TestParsesLabelsAndGeometry(t *testing.T) {
	got := parseTextBoxes(detected, 1)
	if len(got) != 3 {
		t.Fatalf("parsed %d elements, want 3", len(got))
	}
	if got[1].Name != "Save" {
		t.Errorf("second element = %+v, want Save", got[1])
	}
	if got[1].CenterX() != 140 || got[1].CenterY() != 215 {
		t.Errorf("centre = (%d, %d), want (140, 215)", got[1].CenterX(), got[1].CenterY())
	}
}

func TestPixelsAreConvertedToPointsOnAHiDPIDisplay(t *testing.T) {
	// The detector reads the captured image, which is pixels; the cursor moves
	// in points. On a 2x display, passing the measurement through unconverted
	// puts every click at twice its intended offset — usually off screen, which
	// reads as a hallucinated coordinate rather than a unit mismatch.
	got := parseTextBoxes(box("Save", 100, 200, 80, 30), 2.0)
	if len(got) != 1 {
		t.Fatalf("parsed %d elements, want 1", len(got))
	}
	if got[0].X != 50 || got[0].Y != 100 || got[0].Width != 40 || got[0].Height != 15 {
		t.Errorf("geometry = %+v, want it halved to points", got[0])
	}
}

func TestElementsAreNumberedInReadingOrder(t *testing.T) {
	// The index is what the model answers with, and the detector promises no
	// particular order. A list that jumps around the screen is harder to pick
	// from and harder to read back in a log.
	raw := box("bottom", 10, 900, 50, 20) +
		box("top right", 800, 10, 50, 20) +
		box("top left", 10, 10, 50, 20)

	got := parseTextBoxes(raw, 1)
	var order []string
	for _, e := range got {
		order = append(order, e.Name)
	}
	if strings.Join(order, ",") != "top left,top right,bottom" {
		t.Errorf("order = %v, want top-to-bottom then left-to-right", order)
	}
	for i, e := range got {
		if e.Index != i+1 {
			t.Errorf("element %d carries index %d", i, e.Index)
		}
	}
}

func TestALabelContainingTheSeparatorDoesNotShiftTheGeometry(t *testing.T) {
	// Vanishingly unlikely with a control character, but the geometry is read
	// from the *end* of the record precisely so that when it does happen the
	// result is a visibly odd name rather than a click at the wrong place.
	raw := "File" + fieldSep + "Edit" + fieldSep + "5" + fieldSep + "10" +
		fieldSep + "60" + fieldSep + "20" + recordSep

	got := parseTextBoxes(raw, 1)
	if len(got) != 1 {
		t.Fatalf("parsed %d elements", len(got))
	}
	if got[0].X != 5 || got[0].Y != 10 || got[0].Width != 60 || got[0].Height != 20 {
		t.Errorf("geometry = %+v, want it read from the end of the record", got[0])
	}
}

func TestAZeroSizedBoxIsNeverOfferedAsATarget(t *testing.T) {
	// Its centre is (0, 0) — the Apple menu on macOS — so clicking it is both
	// wrong and disruptive.
	if got := parseTextBoxes(box("Ghost", 0, 0, 0, 0), 1); len(got) != 0 {
		t.Errorf("a zero-sized element was offered as a click target: %+v", got)
	}
}

func TestASubPointBoxIsNotOfferedEither(t *testing.T) {
	// A 1x1 pixel box on a 2x display rounds to nothing in points, and the
	// conversion has to happen before the geometry check or it survives as a
	// target at the origin.
	if got := parseTextBoxes(box("speck", 400, 400, 1, 1), 2.0); len(got) != 0 {
		t.Errorf("a sub-point box survived the conversion: %+v", got)
	}
}

func TestMalformedRecordsAreIgnored(t *testing.T) {
	raw := "no separators at all" + recordSep +
		"text" + fieldSep + "not a number" + fieldSep + "10" + fieldSep + "20" + fieldSep + "30" + recordSep +
		box("Real", 10, 10, 40, 20)

	got := parseTextBoxes(raw, 1)
	if len(got) != 1 || got[0].Name != "Real" {
		t.Errorf("parsed %+v, want only the well-formed record", got)
	}
}

func TestBlankTextIsNotAnElement(t *testing.T) {
	// The detector trims, but a record of pure whitespace would otherwise
	// become an unnamed click target sitting on top of real content.
	if got := parseTextBoxes(box("   ", 10, 10, 40, 20), 1); len(got) != 0 {
		t.Errorf("whitespace became an element: %+v", got)
	}
}

func TestFindBestMatchOnlyFiresOnAGenuineNaming(t *testing.T) {
	// The threshold is what stops a confident click on the wrong control. The
	// old default of 0.3 was barely above noise: "clear the cache" scored well
	// enough against unrelated buttons to click them.
	elements := parseTextBoxes(detected, 1)

	if got, ok := FindBestMatch(elements, "Save", 0.9); !ok || got.Label() != "Save" {
		t.Errorf("exact naming matched %v (%v)", got.Label(), ok)
	}
	if _, ok := FindBestMatch(elements, "clear the cache", 0.9); ok {
		t.Error("an unrelated goal matched a control at the high threshold")
	}
}

func TestFindBestMatchOnAnEmptyScreenFindsNothing(t *testing.T) {
	if _, ok := FindBestMatch(nil, "anything", 0.1); ok {
		t.Error("matched against an empty screen")
	}
}

func TestElementAtIsALookupNotASliceOffset(t *testing.T) {
	// Models invent indices freely, so asking for element 12 of a three-element
	// list must be a miss rather than a panic.
	elements := parseTextBoxes(detected, 1)
	if got, ok := ElementAt(elements, 1); !ok || got.Label() != "Search" {
		t.Errorf("ElementAt(1) = %v (%v)", got.Label(), ok)
	}
	if _, ok := ElementAt(elements, 12); ok {
		t.Error("an out-of-range index resolved")
	}
	if _, ok := ElementAt(elements, 0); ok {
		t.Error("index 0 resolved; indices start at 1")
	}
}

func TestFormatElementsNumbersWhatTheModelMustAnswerWith(t *testing.T) {
	got := FormatElements(parseTextBoxes(detected, 1))
	if !strings.Contains(got, `[2] "Save"`) {
		t.Errorf("formatted list = %q", got)
	}
	if !strings.Contains(got, "(140, 215)") {
		t.Errorf("formatted list lost the coordinates: %q", got)
	}
}

func TestFormatElementsSaysSoWhenThereAreNone(t *testing.T) {
	// An empty string would read to the model as a missing section rather than
	// as a genuinely unreadable screen.
	if got := FormatElements(nil); !strings.Contains(got, "No text") {
		t.Errorf("empty list rendered as %q", got)
	}
}

// ---------------------------------------------------------------------------
// Glyph noise
//
// Every string below was read off a real desktop by the probe that motivated
// cleanLabel — the Apple menu, whose every item carries its icon as a leading
// bullet.
// ---------------------------------------------------------------------------

func TestAnIconReadAsAGlyphDoesNotPoisonTheLabel(t *testing.T) {
	for raw, want := range map[string]string{
		"• About This Mac":     "About This Mac",
		"* App Store":          "App Store",
		"• System Settings...": "System Settings...", // trailing ellipsis kept
		"* Force Quit...":      "Force Quit...",
		"24BCE2705ibmrep":      "24BCE2705ibmrep", // a leading digit is not noise
		"Notes":                "Notes",
	} {
		got := parseTextBoxes(box(raw, 10, 10, 100, 20), 1)
		if len(got) != 1 {
			t.Fatalf("%q parsed to %d elements", raw, len(got))
		}
		if got[0].Name != want {
			t.Errorf("cleaned %q to %q, want %q", raw, got[0].Name, want)
		}
	}
}

func TestTheFastPathFiresOnAMenuItemCarryingItsIcon(t *testing.T) {
	// The bug this exists to prevent: "restart" against the raw "• Restart..."
	// scores 0.74, below the 0.9 the fast path demands, so the no-model click
	// never fired for any menu item on screen.
	elements := parseTextBoxes(box("• Restart...", 10, 10, 100, 20), 1)
	got, ok := FindBestMatch(elements, "restart", 0.9)
	if !ok {
		t.Fatal("a menu item carrying its icon did not match its own name")
	}
	if got.Label() != "Restart..." {
		t.Errorf("matched %q", got.Label())
	}
}

func TestAPureGlyphIsNotAClickTarget(t *testing.T) {
	// An icon with no text beside it reads as "••" at confidence 1.000 —
	// Vision is certain, and it is still not a thing anyone can ask for.
	for _, raw := range []string{"••", "◦", "—", " * "} {
		if got := parseTextBoxes(box(raw, 10, 10, 40, 20), 1); len(got) != 0 {
			t.Errorf("%q survived as a target: %+v", raw, got)
		}
	}
}

func TestCleaningDoesNotMakeUnrelatedGoalsMatch(t *testing.T) {
	// Stripping noise must not lower the bar: the threshold is what stops a
	// confident click on the wrong control.
	elements := parseTextBoxes(box("• Restart...", 10, 10, 100, 20)+
		box("• Shut Down...", 10, 40, 100, 20), 1)
	if _, ok := FindBestMatch(elements, "empty the trash", 0.9); ok {
		t.Error("an unrelated goal matched a cleaned label")
	}
}
