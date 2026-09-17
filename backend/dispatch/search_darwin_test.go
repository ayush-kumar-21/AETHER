//go:build darwin

package dispatch

import (
	"os"
	"os/exec"
	"strings"
	"testing"
)

// mdfind is an index query, not a filesystem walk — there is no mode that
// reads the disk live. That makes every test below that touches it careful
// to assert only what does not depend on Spotlight's index being current: a
// freshly cloned CI checkout has had no time to be indexed at all, so a test
// asserting "finds N real files" would pass on a warm laptop and fail, or
// worse pass emptily, on a cold runner. What is safe to assert is the part
// under this package's own control — argument building, path resolution,
// result formatting, and that a well-formed query does not error out.

func TestResolveSearchScope(t *testing.T) {
	home, err := os.UserHomeDir()
	if err != nil {
		t.Skipf("no home directory to resolve against: %v", err)
	}

	cases := []struct {
		path string
		want string
	}{
		{"", home},
		{"~", home},
		{"~/Desktop", home + "/Desktop"},
		{"Desktop", home + "/Desktop"},
		{"Documents/Work", home + "/Documents/Work"},
		{"/absolute/path", "/absolute/path"},
		{"  Desktop  ", home + "/Desktop"}, // model-supplied whitespace
	}
	for _, c := range cases {
		got, err := resolveSearchScope(c.path)
		if err != nil {
			t.Errorf("resolveSearchScope(%q): %v", c.path, err)
			continue
		}
		if got != c.want {
			t.Errorf("resolveSearchScope(%q) = %q, want %q", c.path, got, c.want)
		}
	}
}

func TestFormatSearchResultsReportsNoneFound(t *testing.T) {
	got := formatSearchResults("", "/tmp", `kind:image nonexistent`)
	if !strings.HasPrefix(got, "No files matched") {
		t.Errorf("empty result = %q, want a clear \"no files\" summary", got)
	}
}

func TestFormatSearchResultsCountsAndListsPaths(t *testing.T) {
	raw := "/a/one.png\n/a/two.png\n/a/three.png\n"
	got := formatSearchResults(raw, "/a", "kind:image")
	if !strings.Contains(got, "Found 3 file(s)") {
		t.Errorf("summary = %q, want the count", got)
	}
	for _, want := range []string{"/a/one.png", "/a/two.png", "/a/three.png"} {
		if !strings.Contains(got, want) {
			t.Errorf("summary = %q, missing %q", got, want)
		}
	}
	if strings.Contains(got, "showing the first") {
		t.Errorf("summary = %q, want no truncation note under the cap", got)
	}
}

func TestFormatSearchResultsTruncatesAndSaysSo(t *testing.T) {
	var b strings.Builder
	for i := 0; i < 30; i++ {
		b.WriteString("/a/file.png\n")
	}
	got := formatSearchResults(b.String(), "/a", "kind:image")
	if !strings.Contains(got, "Found 30 file(s)") {
		t.Errorf("summary = %q, want the true total", got)
	}
	if !strings.Contains(got, "showing the first 20") {
		t.Errorf("summary = %q, want a truncation note naming the cap", got)
	}
	if n := strings.Count(got, "/a/file.png"); n != 20 {
		t.Errorf("listed %d paths, want exactly the 20-result cap", n)
	}
}

func TestSearchFilesRejectsAnUnrecognisedKind(t *testing.T) {
	// "video" specifically: it is a real trap, not a made-up example. mdfind
	// silently fails to recognise it and either matches nothing or, worse,
	// (via "movie") matches CMake's plain-text .ts dependency files instead
	// of actual videos — a UTI collision with the .ts extension. Refusing an
	// unrecognised kind outright is what keeps that failure from ever
	// reaching a real query.
	got := newDispatcher().Do(Action{
		"action": "search_files", "kind": "video", "text": "holiday",
	})
	if !strings.Contains(got, "does not support kind") {
		t.Errorf("got %q, want an unrecognised-kind refusal", got)
	}
	if !Failed(got) {
		t.Errorf("got %q, want Failed() to recognise this as a failure", got)
	}
}

func TestSearchFilesRejectsAnEmptyQuery(t *testing.T) {
	got := newDispatcher().Do(Action{"action": "search_files"})
	if !Failed(got) {
		t.Errorf("got %q, want a query with neither text nor kind refused", got)
	}
}

// TestSearchFilesActuallyRunsMdfind is the one integration-shaped test here,
// and it deliberately does not assert on what mdfind finds — only that a
// well-formed query reaches it and comes back without a transport or
// argument error, which is what an argv-building regression would break.
// Skips outright if mdfind is not on PATH, the same posture
// TestEverySeededKeyCanActuallyBePressed takes for a platform it cannot
// exercise.
func TestSearchFilesActuallyRunsMdfind(t *testing.T) {
	if _, err := exec.LookPath("mdfind"); err != nil {
		t.Skip("mdfind not on PATH; nothing to run this test against")
	}
	wd, err := os.Getwd()
	if err != nil {
		t.Skipf("no working directory to scope the query to: %v", err)
	}

	// Scoped to this package's own directory rather than the whole disk —
	// this test only needs to prove the call reaches mdfind and returns
	// cleanly, and a narrow scope is both faster and less exposed to
	// whatever else is mounted on the machine running it.
	got := newDispatcher().Do(Action{
		"action": "search_files", "kind": "folder", "path": wd,
	})
	if Failed(got) {
		t.Errorf("a well-formed search_files query failed: %q", got)
	}
}
