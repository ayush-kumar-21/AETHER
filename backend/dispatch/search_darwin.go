//go:build darwin

package dispatch

import (
	"bytes"
	"context"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"

	"github.com/azuredrive/aether/backend/config"
)

// searchKinds maps the "kind" hint a model may send to the keyword mdfind's
// own natural-language query parser accepts for it.
//
// Verified live against real files rather than taken from memory: every
// entry here was run against a directory known to hold that kind of file and
// checked that the results were actually that kind, not just non-empty.
// "video" and "movie" are deliberately absent — "video" is not a keyword
// mdfind recognises at all (it prints "Couldn't determine the mapping
// between prefab keywords and predicates" and matches nothing), and "movie"
// does match, but the results included CMake's plain-text
// compiler_depend.ts files: a UTI collision, since .ts is also the MPEG
// Transport Stream video extension. A kind filter that sometimes returns
// build artifacts instead of videos is worse than no kind filter, so neither
// is offered until there is a verified way to ask for video specifically.
var searchKinds = map[string]string{
	"image":    "kind:image",
	"pdf":      "kind:pdf",
	"document": "kind:document",
	"audio":    "kind:audio",
	"folder":   "kind:folder",
}

// searchFiles runs a read-only Spotlight query. Unlike shell, this needs no
// user confirmation: mdfind only reads the index, and the command line is
// built entirely from fixed arguments plus the model's search terms — there
// is no shell in between for those terms to break out of (see os/exec: each
// argument reaches the child process directly, unparsed).
func (d *Dispatcher) searchFiles(a Action) string {
	query := strings.TrimSpace(a.Str("text"))
	kind := strings.ToLower(strings.TrimSpace(a.Str("kind")))

	var terms []string
	if kind != "" {
		predicate, ok := searchKinds[kind]
		if !ok {
			return fmt.Sprintf("Action failed: search_files does not support "+
				"kind %q — use one of image, pdf, document, audio, folder.", kind)
		}
		terms = append(terms, predicate)
	}
	if query != "" {
		terms = append(terms, query)
	}
	if len(terms) == 0 {
		return "Action failed: search_files needs \"text\", a \"kind\", or both."
	}

	scope, err := resolveSearchScope(a.Str("path"))
	if err != nil {
		return "Action failed: " + err.Error()
	}

	ctx, cancel := context.WithTimeout(context.Background(), config.FileSearchTimeout)
	defer cancel()

	cmd := exec.CommandContext(ctx, "mdfind", "-onlyin", scope, strings.Join(terms, " "))
	var out, errOut bytes.Buffer
	cmd.Stdout = &out
	cmd.Stderr = &errOut
	if err := cmd.Run(); err != nil {
		if ctx.Err() == context.DeadlineExceeded {
			return fmt.Sprintf("Action failed: file search timed out after %s.",
				config.FileSearchTimeout)
		}
		return fmt.Sprintf("Action failed: mdfind: %v (%s)", err,
			strings.TrimSpace(errOut.String()))
	}

	return formatSearchResults(out.String(), scope, strings.Join(terms, " "))
}

// resolveSearchScope turns what a model writes for "path" into a real
// directory: empty means the whole home directory, "~/X" and a bare relative
// name ("Desktop", "Documents/Work") resolve against it, and an absolute path
// is used as given. mdfind itself does not fail on a path that does not
// exist — it just returns no results — so this does not stat one either;
// wrongness here shows up as an honest empty result, not a crash.
func resolveSearchScope(path string) (string, error) {
	home, err := os.UserHomeDir()
	if err != nil {
		return "", fmt.Errorf("could not resolve the home directory: %w", err)
	}
	path = strings.TrimSpace(path)
	switch {
	case path == "":
		return home, nil
	case strings.HasPrefix(path, "~"):
		return filepath.Join(home, strings.TrimPrefix(path, "~")), nil
	case filepath.IsAbs(path):
		return path, nil
	default:
		return filepath.Join(home, path), nil
	}
}

// formatSearchResults turns mdfind's newline-separated paths into the
// sentence-shaped summary every other dispatch entry point returns — this is
// what lands in history and, from there, the next prompt.
func formatSearchResults(raw, scope, terms string) string {
	var paths []string
	for _, line := range strings.Split(raw, "\n") {
		if line = strings.TrimSpace(line); line != "" {
			paths = append(paths, line)
		}
	}

	if len(paths) == 0 {
		return fmt.Sprintf("No files matched %q in %s.", terms, scope)
	}

	shown := paths
	truncated := false
	if len(paths) > config.FileSearchMaxResults {
		shown = paths[:config.FileSearchMaxResults]
		truncated = true
	}

	summary := fmt.Sprintf("Found %d file(s) matching %q in %s", len(paths), terms, scope)
	if truncated {
		summary += fmt.Sprintf(" (showing the first %d)", len(shown))
	}
	return summary + ":\n" + strings.Join(shown, "\n")
}
