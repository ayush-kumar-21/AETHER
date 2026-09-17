package llm

import (
	"encoding/json"
	"log"
	"strings"
)

// Salvaging a JSON envelope out of whatever the model actually sent.
//
// Every prompt here asks for one JSON object and most replies are one. The rest
// are the reason this file exists: a fenced block, or a reasoning model that
// narrated first ("Looking at the list, element 4 is the one… {"index": 4}").
// The envelope is still in there, and recovering it is the difference between a
// working step and a step that reports a parse failure.

// stripFence removes a ```json … ``` wrapper if the model added one.
func stripFence(raw string) string {
	cleaned := strings.TrimSpace(raw)
	if !strings.HasPrefix(cleaned, "```") {
		return cleaned
	}
	lines := strings.Split(cleaned, "\n")
	if len(lines) > 0 && strings.HasPrefix(lines[0], "```") {
		lines = lines[1:]
	}
	for len(lines) > 0 && strings.HasPrefix(strings.TrimSpace(lines[len(lines)-1]), "```") {
		lines = lines[:len(lines)-1]
	}
	return strings.TrimSpace(strings.Join(lines, "\n"))
}

// stripThinking removes a reasoning model's <think>…</think> preamble.
//
// Not merely noise, and not the same problem as narration. A model reasoning
// about what it *might* do writes plausible JSON objects inside the block —
// "maybe {"action":"click","index":9}, but that is the wrong pane" — and then
// states its real answer after it. Scanning the whole reply for objects would
// find the rejected idea first and dispatch it, which is worse than failing:
// the step would click something the model had explicitly talked itself out of.
//
// An unterminated block means the model spent its whole budget thinking and
// never answered. That returns empty rather than the reasoning, so the caller
// reports a missing envelope instead of mining a decision out of deliberation.
func stripThinking(raw string) string {
	const open, close = "<think>", "</think>"
	start := strings.Index(raw, open)
	if start < 0 {
		return raw
	}
	rest := raw[start+len(open):]
	end := strings.Index(rest, close)
	if end < 0 {
		return strings.TrimSpace(raw[:start])
	}
	return strings.TrimSpace(raw[:start] + rest[end+len(close):])
}

// balancedEnd returns the index just past the object opening at start, or -1
// when it never closes.
//
// Brace counting rather than a regex, because the object nests and a regex
// cannot match balanced delimiters. String state is tracked so a brace inside a
// message body does not end the scan early — which matters here, since the
// bodies these models write are full of them.
func balancedEnd(raw string, start int) int {
	depth := 0
	inString := false
	escaped := false
	for i := start; i < len(raw); i++ {
		char := raw[i]
		if inString {
			// Order matters: a backslash escapes the character after it, so the
			// quote closing the string is only the one not preceded by one.
			switch {
			case escaped:
				escaped = false
			case char == '\\':
				escaped = true
			case char == '"':
				inString = false
			}
			continue
		}
		switch char {
		case '"':
			inString = true
		case '{':
			depth++
		case '}':
			depth--
			if depth == 0 {
				return i + 1
			}
		}
	}
	return -1
}

// jsonObjects returns every balanced {…} in raw, outermost first, in order.
//
// Every one, not the first. A model that narrates around its answer writes
// braces that are not JSON — "the set {a,b} matters", "element {1} is Save" —
// and taking only the first candidate meant one such phrase discarded the whole
// reply, losing a step whose answer was sitting right there after it.
//
// A brace that never closes is skipped rather than ending the scan, so an
// unterminated fragment cannot hide a well-formed object that follows it.
func jsonObjects(raw string) []string {
	var found []string
	for i := 0; i < len(raw); i++ {
		if raw[i] != '{' {
			continue
		}
		end := balancedEnd(raw, i)
		if end < 0 {
			continue
		}
		found = append(found, raw[i:end])
		// Past this object rather than into it: the outermost candidate is the
		// one the model meant, and its own fields are not separate answers.
		i = end - 1
	}
	return found
}

// firstJSONObject extracts the first balanced {…} from raw, or "".
func firstJSONObject(raw string) string {
	if objects := jsonObjects(raw); len(objects) > 0 {
		return objects[0]
	}
	return ""
}

// parseObject parses raw into a JSON object, salvaging a fenced, narrated or
// deliberated one.
//
// Returns nil — with the failure logged against where — for anything that is
// not an object. Every caller reads the result by key, so a bare list or string
// that happened to be valid JSON would be a type error rather than a degraded
// answer.
func parseObject(raw, where string) map[string]any {
	candidate := stripThinking(stripFence(raw))

	// The whole reply first, then each balanced object in it. The order is the
	// point: a clean reply costs one Unmarshal, and salvage only runs for the
	// replies that need it.
	attempts := append([]string{candidate}, jsonObjects(candidate)...)

	sawValidNonObject := false
	for _, attempt := range attempts {
		if attempt == "" {
			continue
		}
		var parsed any
		if err := json.Unmarshal([]byte(attempt), &parsed); err != nil {
			continue
		}
		if obj, ok := parsed.(map[string]any); ok {
			return obj
		}
		// Valid JSON of the wrong shape. Worth telling apart from unparseable
		// noise in the log, but not worth stopping for — a later candidate may
		// still be the object that was asked for.
		sawValidNonObject = true
	}

	if sawValidNonObject {
		log.Printf("[aether] %s: the reply was valid JSON but not an object — raw: %s",
			where, clip(raw, 200))
	} else {
		log.Printf("[aether] %s: no JSON object in the reply — raw: %s", where, clip(raw, 200))
	}
	return nil
}

// clip shortens a string for a log line, by runes so a multi-byte character is
// never cut in half.
func clip(s string, n int) string {
	runes := []rune(s)
	if len(runes) <= n {
		return s
	}
	return string(runes[:n])
}
