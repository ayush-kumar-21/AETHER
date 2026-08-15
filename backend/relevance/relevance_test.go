package relevance

import "testing"

// Exercised end to end through package shortcuts and package syscmd, but
// neither proves the generic itself works for a type that is not their
// two-field shape — this does, directly, so a change to Rank's signature
// cannot silently break for whatever the next consumer turns out to be.

type entry struct {
	name, does, category string
}

func TestRankScoresDoesAndCategoryAndCaps(t *testing.T) {
	candidates := []entry{
		{"a", "save the current document", "document"},
		{"b", "take a screenshot", "screenshot"},
		{"c", "print the current document", "document"},
		{"d", "unrelated entirely", "other"},
	}
	does := func(e entry) string { return e.does }
	category := func(e entry) string { return e.category }

	got := Rank(candidates, does, category, "save the document", 5)
	if len(got) == 0 || got[0].name != "a" {
		t.Fatalf("best match = %v, want %q first", got, "a")
	}

	// "document" is a goal word here, and it is also the category shared by
	// two entries — both should surface even though only one's phrasing is a
	// tight match.
	got = Rank(candidates, does, category, "open a document", 5)
	var names []string
	for _, e := range got {
		names = append(names, e.name)
	}
	if !contains(names, "a") || !contains(names, "c") {
		t.Errorf("category match = %v, want both document entries", names)
	}

	if got := Rank(candidates, does, category, "save the document", 1); len(got) != 1 {
		t.Errorf("limit was not respected: got %d, want 1", len(got))
	}
}

func TestRankOnNoMatchOrNoGoalReturnsNothing(t *testing.T) {
	candidates := []entry{{"a", "save the current document", "document"}}
	does := func(e entry) string { return e.does }
	category := func(e entry) string { return e.category }

	if got := Rank(candidates, does, category, "completely unrelated request", 5); len(got) != 0 {
		t.Errorf("an unrelated goal matched: %v", got)
	}
	// A goal that is entirely stop words has nothing to score against.
	if got := Rank(candidates, does, category, "the a of it", 5); len(got) != 0 {
		t.Errorf("a stop-word-only goal matched: %v", got)
	}
	if got := Rank(candidates, does, category, "save the document", 0); len(got) != 0 {
		t.Errorf("a zero limit still returned results: %v", got)
	}
}

func TestRankIsStableAcrossRepeatedCalls(t *testing.T) {
	candidates := []entry{
		{"a", "copy the selection", "clipboard"},
		{"b", "cut the selection", "clipboard"},
		{"c", "paste the selection", "clipboard"},
	}
	does := func(e entry) string { return e.does }
	category := func(e entry) string { return e.category }

	first := Rank(candidates, does, category, "clipboard the selection", 3)
	second := Rank(candidates, does, category, "clipboard the selection", 3)
	if len(first) != len(second) {
		t.Fatalf("lengths differ: %d vs %d", len(first), len(second))
	}
	for i := range first {
		if first[i].name != second[i].name {
			t.Errorf("unstable ordering at %d: %q then %q", i, first[i].name, second[i].name)
		}
	}
}

func contains(names []string, want string) bool {
	for _, n := range names {
		if n == want {
			return true
		}
	}
	return false
}
