package sys

import (
	"strings"
	"testing"
)

// AppleScript is no longer how the screen is read — that goes through the text
// detector now — but it is still how a message is sent, and a message body is
// the one string here that arrives verbatim from the user.

func TestAsLiteralCannotBeEscapedOutOf(t *testing.T) {
	// Message bodies and contact names arrive verbatim from the user. A stray
	// quote must not close the literal and turn the rest of the text into
	// executable script.
	got := AsLiteral(`he said "hi" \ then left`)
	if strings.Count(got, `"`)-strings.Count(got, `\"`) != 2 {
		t.Errorf("AsLiteral = %s, want exactly one opening and closing quote", got)
	}
	if !strings.Contains(got, `\"hi\"`) {
		t.Errorf("AsLiteral = %s, want the inner quotes escaped", got)
	}
}

func TestAsLiteralSplicesNewlinesThroughLinefeed(t *testing.T) {
	// AppleScript literals cannot span lines, so a multi-line message body has
	// to be rejoined through the linefeed constant or the script will not
	// compile at all.
	got := AsLiteral("line one\nline two")
	if !strings.Contains(got, "linefeed") {
		t.Errorf("AsLiteral = %s, want the newline spliced", got)
	}
	if strings.Contains(got, "\n") {
		t.Errorf("AsLiteral = %s, want no raw newline", got)
	}
}
