package dispatch

import (
	"strconv"
	"strings"
)

// Action is one instruction, as it arrives.
//
// A map rather than a struct, and deliberately so. These come from three
// sources — the deterministic planner, a model's planning reply, and a model's
// per-step vision reply — and only the first has a fixed shape. A model writes
// the index as 3, "3" or 3.0 depending on its mood, puts the target in "text"
// one step and "app" the next, and invents fields that mean nothing here.
// Decoding into a struct would turn each of those into a hard parse failure of
// the whole step; reading them through the coercing accessors below turns them
// into one field that is simply absent, which is recoverable.
type Action map[string]any

// Str returns the first key that holds a non-empty string, trimmed.
//
// Callers pass the aliases a model actually uses in preference order —
// Str("app", "text") — instead of testing each one.
func (a Action) Str(keys ...string) string {
	for _, k := range keys {
		v, ok := a[k]
		if !ok || v == nil {
			continue
		}
		if s, ok := v.(string); ok {
			if trimmed := strings.TrimSpace(s); trimmed != "" {
				return trimmed
			}
		}
	}
	return ""
}

// Kind is the action's name, lower-cased and trimmed.
func (a Action) Kind() string { return strings.ToLower(a.Str("action")) }

// Int coerces a numeric field, reporting false when it is not one.
//
// Coordinates and element indices arrive as 3, "3", 3.0 and null depending on
// the model. Only a genuine absence should mean "no value was given", so
// everything else is coerced rather than rejected — without this a
// perfectly well-aimed click failed on its type rather than on its target.
//
// A bool is explicitly not a number here. JSON true would otherwise coerce to
// 1 and become a click at x=1.
func (a Action) Int(key string) (int, bool) {
	v, ok := a[key]
	if !ok || v == nil {
		return 0, false
	}
	switch n := v.(type) {
	case bool:
		return 0, false
	case float64: // every JSON number decodes to this
		return int(n), true
	case int:
		return n, true
	case string:
		f, err := strconv.ParseFloat(strings.TrimSpace(n), 64)
		if err != nil {
			return 0, false
		}
		return int(f), true
	default:
		return 0, false
	}
}

// Float coerces a numeric field to a float, reporting false when it is not
// one. Used for wait durations, which a plan may legitimately phrase as "1.5".
func (a Action) Float(key string) (float64, bool) {
	v, ok := a[key]
	if !ok || v == nil {
		return 0, false
	}
	switch n := v.(type) {
	case bool:
		return 0, false
	case float64:
		return n, true
	case int:
		return float64(n), true
	case string:
		f, err := strconv.ParseFloat(strings.TrimSpace(n), 64)
		if err != nil {
			return 0, false
		}
		return f, true
	default:
		return 0, false
	}
}

// Bool reports whether key holds the literal JSON true.
//
// Deliberately strict: this backs the shell confirmation gate, where anything
// other than a genuine true — a truthy string, a 1, an absent key — must read
// as "not confirmed".
func (a Action) Bool(key string) bool {
	v, ok := a[key].(bool)
	return ok && v
}

// TriBool reads a field that is meaningfully true, false, or unstated.
//
// The vision loop's "prev_met" needs all three: true and false are the model's
// verdict on its own last prediction, and null means it made none. Collapsing
// null into false would count every unpredicted step as a misfire and end the
// run three steps in.
func (a Action) TriBool(key string) (value bool, stated bool) {
	v, ok := a[key].(bool)
	return v, ok
}

// Clone returns a shallow copy, so a caller can add resolved coordinates
// without mutating the reply it was handed.
func (a Action) Clone() Action {
	out := make(Action, len(a)+2)
	for k, v := range a {
		out[k] = v
	}
	return out
}
