# Trained Intent Classifier Implementation Plan

> **For agentic workers:** REQUIRED SUB-SKILL: Use superpowers:subagent-driven-development (recommended) or superpowers:executing-plans to implement this plan task-by-task. Steps use checkbox (`- [ ]`) syntax for tracking.

**Goal:** Replace the seven hand-written regexes in `backend/classifier/classifier.go` with a logistic-regression model trained in Python and executed in pure Go, with `Classify`'s signature, the seven intents, all three call sites and all five existing tests unchanged.

**Architecture:** Python owns training only and never ships. It writes exactly two files into the Go tree — `backend/classifier/model.json` (weights, sparse, embedded with `go:embed`) and `backend/classifier/testdata/parity.json` (a featuriser agreement fixture). Go does the forward pass itself: normalise, hash n-grams with FNV-1a into 2^18 buckets, one sparse matrix-vector product, softmax, and abstain to `GeneralChat` below a calibrated threshold. There is no runtime coupling between the two languages.

**Tech Stack:** Python 3.11+ with numpy, scipy, scikit-learn and pytest (training only). Go 1.26 with `hash/fnv`, `encoding/json`, `math`, `sort`, `sync`, `embed` — stdlib only, no new module dependency.

**Spec:** `docs/superpowers/specs/2026-09-05-trained-intent-classifier-design.md`

## Global Constraints

- `func Classify(message string) Intent` — signature unchanged. Three call sites (`worker/conversation.go:58`, `worker/segment.go:139`, and `worker/routing.go:91` which consumes the result) are not edited.
- The `Intent` enum, its seven values, their `iota` order and their `String()` spellings (`general_chat`, `wellbeing`, `capabilities`, `identity`, `acknowledgement`, `farewell`, `greeting`) are unchanged.
- `backend/classifier/classifier_test.go` is **not edited**. Its five tests are acceptance criteria.
- `Classify` is deterministic: same input, same output, every run, every platform. **Feature accumulation must iterate in sorted index order** — floating-point addition is not associative and Go map iteration order is randomised, so a map-ordered sum is a non-deterministic sum.
- No new entry in `backend/go.mod`. No cgo. No network call or file read at runtime.
- `go build ./...` succeeds on a clean checkout with no Python installed. `model.json` is committed, never generated at build time.
- Hash is FNV-1a 32-bit. Dimension is `1 << 18` = 262144. Never Python's builtin `hash()` (salted per process).
- Normalisation is **ASCII-only** lowercasing. Unicode case folding differs between Go and Python; it is avoided rather than matched.
- Python lives in `python/` at the repo root. It is not part of the Go module and not part of the Flutter app.

---

### Task 1: Python scaffold and the featuriser

The featuriser is the foundation everything else mirrors or consumes. It gets written first and pinned by tests before any data or model exists.

**Files:**
- Create: `python/pyproject.toml`
- Create: `python/aether_train/__init__.py`
- Create: `python/aether_train/labels.py`
- Create: `python/aether_train/features.py`
- Create: `python/tests/__init__.py`
- Create: `python/tests/test_features.py`
- Modify: `.gitignore`

**Interfaces:**
- Consumes: nothing.
- Produces:
  - `labels.INTENTS: list[str]` — the seven intent names in `Intent` iota order.
  - `labels.GENERAL_CHAT: str` — `"general_chat"`.
  - `features.DIM: int` — `1 << 18`.
  - `features.normalise(text: str) -> str`
  - `features.fnv1a32(data: bytes) -> int`
  - `features.featurise(text: str) -> tuple[list[int], list[float]]` — parallel arrays, indices strictly ascending, values L2-normalised. Returns `([], [])` for text that normalises to empty.

- [ ] **Step 1: Write the failing tests**

Create `python/tests/test_features.py`:

```python
import math

from aether_train import features as f
from aether_train.labels import INTENTS


def test_intents_are_the_seven_in_iota_order():
    assert INTENTS == [
        "general_chat",
        "wellbeing",
        "capabilities",
        "identity",
        "acknowledgement",
        "farewell",
        "greeting",
    ]


def test_fnv1a32_matches_the_published_vectors():
    # Reference values for FNV-1a 32-bit; Go's hash/fnv.New32a produces these.
    assert f.fnv1a32(b"") == 0x811C9DC5
    assert f.fnv1a32(b"a") == 0xE40C292C
    assert f.fnv1a32(b"foobar") == 0xBF9CF968


def test_normalise_lowercases_ascii_only():
    # A-Z fold; non-ASCII passes through untouched so Go and Python agree.
    assert f.normalise("HeLLo") == "hello"
    assert f.normalise("É") == "É"
    assert f.normalise("CAFÉ") == "cafÉ"


def test_normalise_collapses_whitespace_runs_and_strips():
    assert f.normalise("  hey   there\t\nyou  ") == "hey there you"


def test_normalise_of_blank_is_empty():
    assert f.normalise("") == ""
    assert f.normalise("   \t\n ") == ""


def test_featurise_of_blank_is_empty():
    assert f.featurise("") == ([], [])
    assert f.featurise("   ") == ([], [])


def test_featurise_indices_are_strictly_ascending():
    idx, _ = f.featurise("hey how you doing")
    assert idx == sorted(idx)
    assert len(idx) == len(set(idx))


def test_featurise_indices_are_in_range():
    idx, _ = f.featurise("what can you do")
    assert all(0 <= i < f.DIM for i in idx)


def test_featurise_is_l2_normalised():
    _, val = f.featurise("thanks, now open Safari")
    assert math.isclose(math.sqrt(sum(v * v for v in val)), 1.0, rel_tol=1e-9)


def test_featurise_is_deterministic_across_calls():
    assert f.featurise("hello there") == f.featurise("hello there")


def test_featurise_is_case_insensitive_for_ascii():
    assert f.featurise("HELLO") == f.featurise("hello")


def test_featurise_survives_hostile_input():
    for s in ["🙂", "école", "heyyyyyyyy", "x" * 10000, "\x00\x01"]:
        idx, val = f.featurise(s)
        assert len(idx) == len(val)
        assert idx == sorted(idx)
```

Note the last assertion: `"CAFÉ"` normalises to `"cafÉ"`, not `"café"`. That looks wrong and is not. ASCII-only folding is what keeps the Go mirror provable, and the alternative — matching Python's and Go's Unicode case folding against each other — is the silent-divergence risk this whole file is arranged to avoid. A non-ASCII capital simply stays capital in both languages, which is all the featuriser needs.

- [ ] **Step 2: Run the tests to verify they fail**

```bash
cd python && python3 -m pytest tests/test_features.py -v
```

Expected: collection error, `ModuleNotFoundError: No module named 'aether_train'`.

- [ ] **Step 3: Create the project scaffold**

`python/pyproject.toml`:

```toml
[project]
name = "aether-train"
version = "0.1.0"
description = "Trains the Aether intent classifier. Training only — nothing here ships."
requires-python = ">=3.11"
dependencies = [
    "numpy>=1.26",
    "scipy>=1.11",
    "scikit-learn>=1.4",
]

[project.optional-dependencies]
dev = ["pytest>=8.0"]

[build-system]
requires = ["setuptools>=68"]
build-backend = "setuptools.build_meta"

[tool.setuptools.packages.find]
include = ["aether_train*"]

[tool.pytest.ini_options]
testpaths = ["tests"]
```

`python/aether_train/__init__.py`: empty file.

`python/tests/__init__.py`: empty file.

`python/aether_train/labels.py`:

```python
"""The seven conversational intents.

The order here is load-bearing: it is the `iota` order of `Intent` in
backend/classifier/classifier.go, and the exported model's per-class weight
rows are indexed by it. Reordering this list silently remaps every prediction.
"""

GENERAL_CHAT = "general_chat"
WELLBEING = "wellbeing"
CAPABILITIES = "capabilities"
IDENTITY = "identity"
ACKNOWLEDGEMENT = "acknowledgement"
FAREWELL = "farewell"
GREETING = "greeting"

INTENTS = [
    GENERAL_CHAT,
    WELLBEING,
    CAPABILITIES,
    IDENTITY,
    ACKNOWLEDGEMENT,
    FAREWELL,
    GREETING,
]

INDEX = {name: i for i, name in enumerate(INTENTS)}
```

- [ ] **Step 4: Implement the featuriser**

`python/aether_train/features.py`:

```python
"""Text to a sparse feature vector.

This file has a twin: backend/classifier/features.go. The two must agree
bucket for bucket, because a one-bucket disagreement does not crash — it
silently returns wrong answers forever. Every choice below is made to keep
the mirror easy to write and easy to prove:

  * FNV-1a 32-bit, not Python's hash() (salted per process) and not a
    library's (a version dependency). Go has it in hash/fnv.
  * ASCII-only lowercasing. Unicode case folding differs subtly between Go
    and Python, so it is sidestepped rather than matched.
  * Indices come back strictly ascending. Go accumulates logits in this
    order because floating-point addition is not associative and Go's map
    iteration order is randomised — a map-ordered sum is a non-deterministic
    sum.

backend/classifier/testdata/parity.json is the proof, regenerated by
export.py and asserted by parity_test.go.
"""

import math

# 2^18 buckets. Large enough that collisions among a few hundred thousand
# distinct n-grams are rare, small enough that the exported weight table
# stays a file a human can hold an opinion about.
DIM = 1 << 18

_FNV_OFFSET = 0x811C9DC5
_FNV_PRIME = 0x01000193
_MASK32 = 0xFFFFFFFF

# Character n-gram widths, over the boundary-padded string.
CHAR_NS = (3, 4, 5)
# Word n-gram widths, over whitespace-separated tokens.
WORD_NS = (1, 2)

_WHITESPACE = {" ", "\t", "\n", "\r", "\v", "\f"}


def fnv1a32(data: bytes) -> int:
    h = _FNV_OFFSET
    for b in data:
        h ^= b
        h = (h * _FNV_PRIME) & _MASK32
    return h


def normalise(text: str) -> str:
    """Lowercase ASCII, collapse whitespace runs, strip the ends.

    Nothing else is stripped: punctuation carries the signal that separates
    "ok bye" from "ok got it", and emoji are a real thing people send.
    """
    out = []
    prev_space = True  # leading whitespace is dropped
    for ch in text:
        if ch in _WHITESPACE:
            if not prev_space:
                out.append(" ")
                prev_space = True
            continue
        prev_space = False
        if "A" <= ch <= "Z":
            out.append(chr(ord(ch) + 32))
        else:
            out.append(ch)
    if out and out[-1] == " ":
        out.pop()
    return "".join(out)


def _raw_features(norm: str):
    """Yield the feature strings for an already-normalised string."""
    # Boundary markers make "hey" at the start distinguishable from "hey"
    # inside "whattheyhey".
    padded = "^" + norm + "$"
    for n in CHAR_NS:
        if len(padded) < n:
            continue
        for i in range(len(padded) - n + 1):
            yield f"c{n}:{padded[i : i + n]}"

    tokens = norm.split(" ")
    for n in WORD_NS:
        if len(tokens) < n:
            continue
        for i in range(len(tokens) - n + 1):
            yield f"w{n}:{' '.join(tokens[i : i + n])}"


def featurise(text: str) -> tuple[list[int], list[float]]:
    """Return (indices, values): ascending indices, L2-normalised values."""
    norm = normalise(text)
    if not norm:
        return [], []

    counts: dict[int, float] = {}
    for feat in _raw_features(norm):
        idx = fnv1a32(feat.encode("utf-8")) % DIM
        counts[idx] = counts.get(idx, 0.0) + 1.0

    indices = sorted(counts)
    values = [counts[i] for i in indices]
    norm2 = math.sqrt(sum(v * v for v in values))
    if norm2 > 0:
        values = [v / norm2 for v in values]
    return indices, values
```

- [ ] **Step 5: Run the tests to verify they pass**

```bash
cd python && python3 -m pip install -e '.[dev]' && python3 -m pytest tests/test_features.py -v
```

Expected: all PASS.

- [ ] **Step 6: Add Python build output to .gitignore**

Append to `.gitignore`:

```
# Python training tree (python/). The trained artefacts — model.json and the
# parity fixture — are committed under backend/classifier/ on purpose; these
# are just the build droppings.
python/**/__pycache__/
python/.pytest_cache/
python/*.egg-info/
python/.venv/
```

- [ ] **Step 7: Commit**

```bash
git add python/ .gitignore
git commit -m "feat(train): add the Python training scaffold and the featuriser

FNV-1a into 2^18 buckets over char 3-5 grams and word 1-2 grams, ASCII-only
lowercasing, ascending indices. Every choice is made so the Go mirror in the
next commit is easy to write and provable.

Co-Authored-By: Claude Opus 5 <noreply@anthropic.com>"
```

---

### Task 2: The Go featuriser and the parity fixture

**Files:**
- Create: `python/aether_train/parity.py`
- Create: `backend/classifier/testdata/parity.json` (generated)
- Create: `backend/classifier/features.go`
- Create: `backend/classifier/parity_test.go`

**Interfaces:**
- Consumes: `features.featurise`, `features.DIM` (Task 1).
- Produces:
  - Go: `const featureDim uint32 = 1 << 18`
  - Go: `func normalise(text string) string`
  - Go: `func featurise(text string) (indices []uint32, values []float64)` — ascending indices, L2-normalised values, `(nil, nil)` for blank input.
  - Python: `parity.CASES: list[str]`, `parity.write(path: str) -> None`

- [ ] **Step 1: Write the parity fixture emitter**

`python/aether_train/parity.py`:

```python
"""Emits the featuriser agreement fixture the Go test asserts against.

The cases are chosen to be hostile: the failure this guards is a one-bucket
disagreement between two implementations of the same spec, which does not
crash — it quietly returns wrong answers.
"""

import json
import os

from . import features

CASES = [
    "",
    " ",
    "\t\n\r ",
    "a",
    "ab",
    "hey",
    "HEY",
    "HeY!",
    "heyyyyyyyy",
    "hey how you doing",
    "  hey   how\tyou\ndoing  ",
    "thanks, now open Safari",
    "ok bye",
    "ok got it",
    "take care of the folder first",
    "how do you say goodbye in French",
    "help me with this error message",
    "what is the capital of Australia?",
    "who are you",
    "what's your name",
    "É",
    "CAFÉ",
    "café",
    "école",
    "école",
    "🙂",
    "🙂🙂 hey 🙂",
    "日本語のテスト",
    "mixed ASCII と日本語 text",
    "\x00\x01\x02",
    "line1\nline2\nline3",
    "!@#$%^&*()",
    "x" * 5000,
    "the quick brown fox jumps over the lazy dog " * 20,
]


def write(path: str) -> None:
    cases = []
    for text in CASES:
        idx, val = features.featurise(text)
        cases.append({"text": text, "indices": idx, "values": val})
    payload = {"dim": features.DIM, "cases": cases}
    os.makedirs(os.path.dirname(path), exist_ok=True)
    with open(path, "w", encoding="utf-8") as fh:
        json.dump(payload, fh, ensure_ascii=False, indent=1, sort_keys=True)
        fh.write("\n")


if __name__ == "__main__":
    here = os.path.dirname(os.path.dirname(os.path.abspath(__file__)))
    write(os.path.join(here, "..", "backend", "classifier", "testdata", "parity.json"))
```

- [ ] **Step 2: Generate the fixture**

```bash
cd python && python3 -m aether_train.parity
ls -la ../backend/classifier/testdata/parity.json
```

Expected: the file exists and is valid JSON with a `cases` array of 34 entries.

- [ ] **Step 3: Write the failing Go parity test**

`backend/classifier/parity_test.go`:

```go
package classifier

import (
	"encoding/json"
	"math"
	"os"
	"testing"
)

// The featuriser has a twin in python/aether_train/features.py. A one-bucket
// disagreement between them does not crash — it silently returns wrong
// answers forever, which is why this fixture exists and why the cases in it
// are deliberately awful.
func TestFeaturiserAgreesWithPython(t *testing.T) {
	raw, err := os.ReadFile("testdata/parity.json")
	if err != nil {
		t.Fatalf("read fixture: %v", err)
	}

	var fixture struct {
		Dim   uint32 `json:"dim"`
		Cases []struct {
			Text    string    `json:"text"`
			Indices []uint32  `json:"indices"`
			Values  []float64 `json:"values"`
		} `json:"cases"`
	}
	if err := json.Unmarshal(raw, &fixture); err != nil {
		t.Fatalf("parse fixture: %v", err)
	}

	if fixture.Dim != featureDim {
		t.Fatalf("fixture dim = %d, Go featureDim = %d", fixture.Dim, featureDim)
	}
	if len(fixture.Cases) == 0 {
		t.Fatal("fixture has no cases")
	}

	for _, c := range fixture.Cases {
		gotIdx, gotVal := featurise(c.Text)

		if len(gotIdx) != len(c.Indices) {
			t.Errorf("featurise(%q): %d features, Python produced %d",
				c.Text, len(gotIdx), len(c.Indices))
			continue
		}
		for i := range gotIdx {
			if gotIdx[i] != c.Indices[i] {
				t.Errorf("featurise(%q) index %d = %d, Python %d",
					c.Text, i, gotIdx[i], c.Indices[i])
				break
			}
			if math.Abs(gotVal[i]-c.Values[i]) > 1e-9 {
				t.Errorf("featurise(%q) value %d = %g, Python %g",
					c.Text, i, gotVal[i], c.Values[i])
				break
			}
		}
	}
}

func TestFeaturiseIndicesAreAscending(t *testing.T) {
	// Go accumulates logits in index order because float addition is not
	// associative. Unsorted indices would make Classify non-deterministic.
	idx, _ := featurise("hey how you doing, thanks")
	for i := 1; i < len(idx); i++ {
		if idx[i] <= idx[i-1] {
			t.Fatalf("indices not strictly ascending at %d: %d then %d",
				i, idx[i-1], idx[i])
		}
	}
}

func TestFeaturiseOfBlankIsEmpty(t *testing.T) {
	for _, s := range []string{"", " ", "\t\n "} {
		if idx, val := featurise(s); len(idx) != 0 || len(val) != 0 {
			t.Errorf("featurise(%q) = %v, %v; want empty", s, idx, val)
		}
	}
}
```

- [ ] **Step 4: Run to verify it fails**

```bash
cd backend && go test ./classifier/ -run TestFeaturiser -v
```

Expected: FAIL to compile — `undefined: featureDim`, `undefined: featurise`.

- [ ] **Step 5: Implement the Go featuriser**

`backend/classifier/features.go`:

```go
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
// input. Char n-grams slide over the byte-padded string, matching Python's
// character loop for ASCII and — because both sides slide over the same
// sequence of code units in the same order — for everything else too, since
// the only requirement is that the two produce identical strings to hash.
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
```

- [ ] **Step 6: Run to verify the tests pass**

```bash
cd backend && go test ./classifier/ -run 'TestFeaturis' -v
```

Expected: all PASS. If `TestFeaturiserAgreesWithPython` fails on a non-ASCII case, the char n-gram iteration units disagree — Python iterates code points, so Go must too. That is why `eachFeature` converts to `[]rune`. Do not "fix" a parity failure by editing the fixture.

- [ ] **Step 7: Commit**

```bash
git add python/aether_train/parity.py backend/classifier/features.go \
        backend/classifier/parity_test.go backend/classifier/testdata/parity.json
git commit -m "feat(classifier): mirror the featuriser in Go, pinned by a parity fixture

A one-bucket disagreement between the two implementations does not crash, it
silently returns wrong answers — so the agreement is a CI-enforced fixture of
34 deliberately hostile strings rather than a shared intention.

Co-Authored-By: Claude Opus 5 <noreply@anthropic.com>"
```

---

### Task 3: The dataset generator and the gold set

**Files:**
- Create: `python/aether_train/generate.py`
- Create: `python/aether_train/gold.py`
- Create: `python/data/gold.csv` (generated from `gold.py`, then committed)
- Create: `python/data/train.csv` (generated, committed)
- Create: `python/tests/test_generate.py`

**Interfaces:**
- Consumes: `labels.INTENTS` (Task 1).
- Produces:
  - `generate.build(seed: int = 20260905) -> list[tuple[str, str]]` — `(text, intent)` pairs.
  - `generate.write_csv(rows, path) -> None`
  - `gold.ROWS: list[tuple[str, str]]` — the held-out set.
  - `python/data/train.csv` and `python/data/gold.csv`, both `text,intent` with a header.

- [ ] **Step 1: Write the gold set**

`python/aether_train/gold.py`:

```python
"""The held-out evaluation set.

Every row here is a bug that reached a user, or an adversarial sibling of one.
The first five groups are lifted verbatim from
backend/classifier/classifier_test.go — those five tests are the acceptance
criteria for this whole change, so the model is scored against them directly
rather than being trusted to generalise onto them by luck.

generate.py never emits into this file and train.py never reads it.
"""

from .labels import (
    ACKNOWLEDGEMENT,
    CAPABILITIES,
    FAREWELL,
    GENERAL_CHAT,
    GREETING,
    IDENTITY,
    WELLBEING,
)

# --- From TestOrderingIsLoadBearing -----------------------------------------
_ORDERING = [
    ("hey how you doing", WELLBEING),
    ("hey", GREETING),
    ("ok bye", FAREWELL),
    ("ok got it", ACKNOWLEDGEMENT),
    # Adversarial siblings of the same four collisions.
    ("hi how are you", WELLBEING),
    ("hello how's it going", WELLBEING),
    ("yo", GREETING),
    ("hiya", GREETING),
    ("alright bye then", FAREWELL),
    ("thanks bye", FAREWELL),
    ("ok cool", ACKNOWLEDGEMENT),
    ("alright got it thanks", ACKNOWLEDGEMENT),
]

# --- From TestACommandInsideAPolitePhraseIsNotSwallowed ----------------------
# A loose acknowledgement tail eats the instruction and the request is lost.
_COMMAND_BEHIND_POLITENESS = [
    ("thanks, now open Safari", GENERAL_CHAT),
    ("cool, launch chrome", GENERAL_CHAT),
    ("ok now open the downloads folder", GENERAL_CHAT),
    ("great, send that to Priya", GENERAL_CHAT),
    ("perfect now close the window", GENERAL_CHAT),
    ("nice, open spotify and play something", GENERAL_CHAT),
    ("appreciate it, now empty the trash", GENERAL_CHAT),
    ("got it, take a screenshot", GENERAL_CHAT),
]

# --- From TestAFarewellIsTheWholeMessage ------------------------------------
_FAREWELL_WORDS_NOT_FAREWELLS = [
    ("take care of the folder first", GENERAL_CHAT),
    ("how do you say goodbye in French", GENERAL_CHAT),
    ("see you later is a strange thing to write in an email", GENERAL_CHAT),
    ("bye bye is what my daughter says", GENERAL_CHAT),
    ("take care of the invoices before friday", GENERAL_CHAT),
]
_REAL_FAREWELLS = [
    ("bye", FAREWELL),
    ("see ya", FAREWELL),
    ("ok bye then", FAREWELL),
    ("take care", FAREWELL),
    ("goodbye", FAREWELL),
    ("ttyl", FAREWELL),
    ("cya", FAREWELL),
    ("see you later", FAREWELL),
    ("alright, take care!", FAREWELL),
]

# --- From TestHelpMeWithIsNotACapabilitiesQuestion ---------------------------
_HELP_IS_NOT_CAPABILITIES = [
    ("help me with this error message", GENERAL_CHAT),
    ("help me write a cover letter", GENERAL_CHAT),
    ("can you help me fix this python traceback", GENERAL_CHAT),
    ("help me understand what this stack trace means", GENERAL_CHAT),
]
_REAL_CAPABILITIES = [
    ("what can you do", CAPABILITIES),
    ("how can you help", CAPABILITIES),
    ("what are your capabilities", CAPABILITIES),
    ("what kind of things can you do", CAPABILITIES),
    ("what do you support", CAPABILITIES),
]

# --- From TestAnythingElseIsGeneralChat -------------------------------------
_GENERAL = [
    ("what is the capital of Australia?", GENERAL_CHAT),
    ("summarise this document", GENERAL_CHAT),
    ("", GENERAL_CHAT),
    ("open safari", GENERAL_CHAT),
    ("my downloads folder is a mess", GENERAL_CHAT),
    ("what's the weather in Berlin", GENERAL_CHAT),
    ("text Priya saying I'm running late", GENERAL_CHAT),
    ("remind me to call the dentist", GENERAL_CHAT),
    ("write a python function that reverses a list", GENERAL_CHAT),
    ("what time is my flight", GENERAL_CHAT),
]

# --- Identity, and things that only look like it ----------------------------
_IDENTITY = [
    ("who are you", IDENTITY),
    ("what's your name", IDENTITY),
    ("tell me about yourself", IDENTITY),
    ("introduce yourself", IDENTITY),
    ("who r u", IDENTITY),
]
_NOT_IDENTITY = [
    ("what is the name of this file", GENERAL_CHAT),
    ("who is the prime minister of Japan", GENERAL_CHAT),
    ("what's your favourite colour of paint for a kitchen", GENERAL_CHAT),
    ("tell me about the french revolution", GENERAL_CHAT),
]

# --- Wellbeing, and things that only look like it ---------------------------
_NOT_WELLBEING = [
    ("how are the sales numbers looking", GENERAL_CHAT),
    ("how is the build going", GENERAL_CHAT),
    ("are you able to open safari", GENERAL_CHAT),
]

# --- Greeting, and things that only look like it ----------------------------
_NOT_GREETING = [
    ("say hello to Priya for me", GENERAL_CHAT),
    ("hello world program in rust", GENERAL_CHAT),
    ("hey can you open the calendar", GENERAL_CHAT),
]

ROWS = (
    _ORDERING
    + _COMMAND_BEHIND_POLITENESS
    + _FAREWELL_WORDS_NOT_FAREWELLS
    + _REAL_FAREWELLS
    + _HELP_IS_NOT_CAPABILITIES
    + _REAL_CAPABILITIES
    + _GENERAL
    + _IDENTITY
    + _NOT_IDENTITY
    + _NOT_WELLBEING
    + _NOT_GREETING
)

# The four cases classifier_test.go asserts by exact string. These must be
# right or the Go test fails, so eval.py reports them separately.
MUST_PASS = [
    ("hey how you doing", WELLBEING),
    ("hey", GREETING),
    ("ok bye", FAREWELL),
    ("ok got it", ACKNOWLEDGEMENT),
    ("thanks, now open Safari", GENERAL_CHAT),
    ("cool, launch chrome", GENERAL_CHAT),
    ("take care of the folder first", GENERAL_CHAT),
    ("how do you say goodbye in French", GENERAL_CHAT),
    ("bye", FAREWELL),
    ("see ya", FAREWELL),
    ("ok bye then", FAREWELL),
    ("take care", FAREWELL),
    ("help me with this error message", GENERAL_CHAT),
    ("what is the capital of Australia?", GENERAL_CHAT),
    ("summarise this document", GENERAL_CHAT),
    ("", GENERAL_CHAT),
]
```

- [ ] **Step 2: Write the failing generator tests**

`python/tests/test_generate.py`:

```python
from aether_train import generate, gold
from aether_train.features import normalise
from aether_train.labels import GENERAL_CHAT, INTENTS


def test_every_row_has_a_known_label():
    for text, intent in generate.build():
        assert intent in INTENTS, (text, intent)


def test_generation_is_deterministic_under_a_fixed_seed():
    assert generate.build(seed=7) == generate.build(seed=7)


def test_a_different_seed_gives_a_different_set():
    assert generate.build(seed=7) != generate.build(seed=8)


def test_the_set_is_big_enough_to_train_on():
    assert len(generate.build()) >= 8000


def test_every_intent_is_represented():
    seen = {intent for _, intent in generate.build()}
    assert seen == set(INTENTS)


def test_general_chat_is_the_largest_class():
    # It is the fallback and the safe direction for errors; the training
    # distribution says so too.
    rows = generate.build()
    counts = {i: 0 for i in INTENTS}
    for _, intent in rows:
        counts[intent] += 1
    assert counts[GENERAL_CHAT] == max(counts.values())


def test_training_and_gold_sets_do_not_intersect():
    # Normalised, because "Hey!" and "hey" are the same example to the model.
    train = {normalise(t) for t, _ in generate.build()}
    held = {normalise(t) for t, _ in gold.ROWS}
    assert not (train & held), sorted(train & held)[:20]


def test_the_hard_negative_families_are_present():
    rows = generate.build()
    texts = {normalise(t) for t, i in rows if i == GENERAL_CHAT}
    # A command hiding behind politeness must appear as general_chat, or the
    # model never learns the case that loses the user their request.
    assert any(t.startswith("thanks") and "open" in t for t in texts)
    assert any(t.startswith("take care of") for t in texts)
    assert any(t.startswith("help me with") for t in texts)
```

- [ ] **Step 3: Run to verify they fail**

```bash
cd python && python3 -m pytest tests/test_generate.py -v
```

Expected: `ImportError: cannot import name 'generate'`.

- [ ] **Step 4: Implement the generator**

`python/aether_train/generate.py`:

```python
"""Builds the training set.

The rows are generated rather than scraped because there is no logged user
data to draw on, and a public intent corpus would import label definitions
that do not match Aether's — nothing off the shelf means "capabilities" or
"identity" the way this router does.

Both the rules and their output are committed, so a change to the classifier's
behaviour shows up as a reviewable diff in two places: the templates here, and
the rows in data/train.csv.

The hard-negative families are the point. Every comment in
backend/classifier/classifier.go that memorialises a bug appears below as a
family producing near-misses labelled *against* the intent they resemble.
"""

import csv
import os
import random

from .labels import (
    ACKNOWLEDGEMENT,
    CAPABILITIES,
    FAREWELL,
    GENERAL_CHAT,
    GREETING,
    IDENTITY,
    WELLBEING,
)

SEED = 20260905

# --------------------------------------------------------------------------
# Per-intent templates. {slot} names are filled from SLOTS below.
# --------------------------------------------------------------------------

GREETING_T = [
    "hey", "hi", "hello", "yo", "sup", "whats up", "what's up", "wassup",
    "howdy", "hiya", "greetings", "good morning", "good evening",
    "hey {address}", "hi {address}", "hello {address}", "yo {address}",
    "hey there", "hello there", "hi there",
]

WELLBEING_T = [
    "how are you", "how're you", "how are you doing", "how you doing",
    "how are u", "how r u", "you ok", "you okay", "you good", "you alright",
    "are you ok", "are you okay", "are you good", "are you alright",
    "how's it going", "hows it going", "how is it going",
    "how's life", "how's things", "how's everything", "how is everything",
    "how's your day", "how's your day going", "how are things going",
    "you doing good", "you doing ok", "you doing well", "hope you're well",
    "{greet} how are you", "{greet}, how are you", "{greet} how you doing",
    "{greet} hows it going", "{greet}, you good",
]

CAPABILITIES_T = [
    "what can you do", "what can you do for me", "what are you capable of",
    "what are your capabilities", "what are your abilities",
    "what are your features", "what are ur capabilities",
    "what kind of things can you do", "what sort of tasks can you do",
    "what type of questions can you answer",
    "how can you help", "how can you help me", "what do you know",
    "what do you support", "list your features", "show me what you can do",
    "what are you able to do", "tell me what you can do",
]

IDENTITY_T = [
    "who are you", "who r u", "who are u", "what are you",
    "what's your name", "whats your name", "what is your name",
    "what's ur name", "tell me your name", "say your name",
    "your name please", "your name is", "tell me about yourself",
    "introduce yourself", "what should i call you", "what are you called",
    "do you have a name",
]

ACK_T = [
    "thanks", "thank you", "thx", "ty", "ok", "okay", "k", "got it",
    "ok got it", "okay got it", "cool", "nice", "nice one", "great",
    "awesome", "perfect", "alright", "sounds good", "sounds great",
    "sure", "yep", "yup", "nope", "np", "no problem", "cheers",
    "appreciate it", "appreciate that", "thanks a lot", "thanks so much",
    "thank you so much", "thanks again", "thanks {address}",
    "cheers {address}", "thanks for that", "thanks for the help",
    "ok cool", "ok nice", "great thanks", "perfect thanks",
]

FAREWELL_T = [
    "bye", "byee", "goodbye", "good bye", "see you", "see ya", "see u",
    "take care", "ttyl", "cya", "farewell", "later", "catch you later",
    "{ackprefix} bye", "{ackprefix} goodbye", "{ackprefix} see you",
    "{ackprefix} take care", "bye {tail}", "goodbye {tail}",
    "see you {tail}", "take care {tail}", "{ackprefix} bye {tail}",
]

# --------------------------------------------------------------------------
# general_chat: the fallback, plus every hard-negative family.
# --------------------------------------------------------------------------

GENERAL_T = [
    # Questions.
    "what is {topic}", "what's {topic}", "who invented {topic}",
    "when did {topic} happen", "why is {topic} important",
    "explain {topic}", "explain {topic} to me simply",
    "how does {topic} work", "tell me about {topic}",
    "what's the weather in {place}", "what time is it in {place}",
    "how far is {place} from here", "what is the capital of {place}",
    # Desktop chores — these must reach the automation router, so they are
    # general_chat and nothing else.
    "open {app}", "launch {app}", "quit {app}", "close {app}",
    "open {app} and {chore}", "{chore}", "can you {chore}",
    "i need you to {chore}", "please {chore}",
    # Work requests.
    "summarise this document", "summarise {topic} for me",
    "write a {artefact} about {topic}", "draft a {artefact}",
    "rewrite this {artefact}", "proofread this {artefact}",
    # Observations that are really chores.
    "my {noun} is a mess", "my {noun} needs sorting out",
    "there are too many files in my {noun}",
    # --- HARD NEGATIVES ---------------------------------------------------
    # A command hiding behind politeness. A loose acknowledgement tail eats
    # the instruction and the user's request is silently lost.
    "{ackprefix}, now {chore}", "{ackprefix} now {chore}",
    "{ackprefix}, {chore}", "{ackprefix} can you {chore}",
    "{ackprefix}! now {chore}",
    # Farewell verbs that are not farewells. Searched anywhere, these were
    # answered with a sign-off instead of being done.
    "take care of {noun} first", "take care of the {noun}",
    "take care of {chore}", "how do you say {word} in {language}",
    "what does {word} mean in {language}",
    "{word} is a strange way to end an email",
    "see you later is too casual for this email",
    # "help me with" is not a question about capabilities.
    "help me with {problem}", "help me {chore}",
    "can you help me with {problem}", "help me understand {topic}",
    "i need help with {problem}",
    # Identity words about something other than Aether.
    "what is the name of {noun}", "who is {person}",
    "what's the name of the {noun} i opened yesterday",
    "tell me about {person}",
    # Wellbeing words about something other than Aether.
    "how are the {plural} looking", "how is the {noun} going",
    "how's the {noun} coming along", "are you able to {chore}",
    # Greeting words inside a request.
    "say hello to {person} for me", "text {person} saying hello",
    "{greet} can you {chore}", "{greet}, {chore}",
    "hello world program in {language}",
]

SLOTS = {
    "address": ["aether", "there", "buddy", "friend", "mate", "man", "dude"],
    "greet": ["hey", "hi", "hello", "yo"],
    "ackprefix": ["thanks", "thank you", "ok", "okay", "cool", "great",
                  "nice", "perfect", "alright", "got it", "appreciate it"],
    "tail": ["then", "now", "for now", "later", "soon", "aether", "guys"],
    "app": ["safari", "chrome", "spotify", "slack", "mail", "finder",
            "terminal", "notes", "calendar", "vscode", "figma"],
    "chore": [
        "open the downloads folder", "empty the trash",
        "take a screenshot", "close all the tabs", "mute the volume",
        "send that to Priya", "file these invoices", "clear my desktop",
        "rename these files", "start a new document",
        "reply to that email", "add it to my calendar",
    ],
    "topic": [
        "photosynthesis", "the french revolution", "quantum computing",
        "the roman empire", "machine learning", "inflation",
        "the water cycle", "black holes", "the industrial revolution",
        "tectonic plates", "compound interest", "DNS",
    ],
    "place": ["Berlin", "Tokyo", "Australia", "Lagos", "Reykjavik",
              "Buenos Aires", "Mumbai", "Lisbon"],
    "artefact": ["email", "cover letter", "summary", "blog post", "report",
                 "message", "proposal", "readme"],
    "noun": ["downloads folder", "desktop", "inbox", "documents folder",
             "photo library", "project", "build", "spreadsheet"],
    "plural": ["sales numbers", "test results", "logs", "metrics",
               "response times", "reviews"],
    "problem": ["this error message", "this python traceback",
                "this failing test", "my wifi", "this bug",
                "this stack trace", "a broken link"],
    "word": ["goodbye", "hello", "thank you", "see you", "take care"],
    "language": ["French", "Japanese", "Spanish", "German", "rust",
                 "python", "Portuguese"],
    "person": ["Priya", "Marcus", "my sister", "the team", "Dana",
               "my landlord"],
}

TEMPLATES = [
    (GREETING_T, GREETING),
    (WELLBEING_T, WELLBEING),
    (CAPABILITIES_T, CAPABILITIES),
    (IDENTITY_T, IDENTITY),
    (ACK_T, ACKNOWLEDGEMENT),
    (FAREWELL_T, FAREWELL),
    (GENERAL_T, GENERAL_CHAT),
]

# general_chat is the fallback and the safe error direction, so it is
# oversampled relative to the six specific intents.
FILLS_PER_TEMPLATE = {GENERAL_CHAT: 14}
DEFAULT_FILLS = 6


def _fill(template: str, rng: random.Random) -> str:
    out = template
    while "{" in out:
        start = out.index("{")
        end = out.index("}", start)
        slot = out[start + 1 : end]
        out = out[:start] + rng.choice(SLOTS[slot]) + out[end + 1 :]
    return out


# --------------------------------------------------------------------------
# Augmentation. Each function must preserve the label — nothing here may
# prepend a greeting to a chore or strip the verb that makes a farewell.
# --------------------------------------------------------------------------

_ADJACENT = {
    "a": "sq", "e": "wr", "i": "uo", "o": "ip", "u": "yi",
    "n": "bm", "m": "n", "s": "ad", "t": "ry", "r": "et",
    "l": "k", "h": "gj", "y": "tu", "c": "xv", "d": "sf",
}


def _repeat_letters(text: str, rng: random.Random) -> str:
    """heyyyy — how people actually write greetings."""
    if not text:
        return text
    i = len(text) - 1
    while i >= 0 and not text[i].isalpha():
        i -= 1
    if i < 0:
        return text
    return text[: i + 1] + text[i] * rng.randint(1, 4) + text[i + 1 :]


def _typo(text: str, rng: random.Random) -> str:
    """One adjacent-key slip. Real input has them; the model should not care."""
    positions = [i for i, ch in enumerate(text) if ch in _ADJACENT]
    if not positions:
        return text
    i = rng.choice(positions)
    return text[:i] + rng.choice(_ADJACENT[text[i]]) + text[i + 1 :]


def _recase(text: str, rng: random.Random) -> str:
    return rng.choice([str.upper, str.title, str.capitalize])(text)


def _punctuate(text: str, rng: random.Random) -> str:
    stripped = text.rstrip(" .!?")
    return stripped + rng.choice(["!", "!!", ".", "?", "...", ""])


def _pad(text: str, rng: random.Random) -> str:
    """Stray whitespace. Normalisation should erase this entirely."""
    return rng.choice(["  ", " ", "\t"]) + text + rng.choice(["  ", " ", "\n"])


AUGMENTERS = [_repeat_letters, _typo, _recase, _punctuate, _pad]
AUGMENTS_PER_ROW = 2


def build(seed: int = SEED) -> list[tuple[str, str]]:
    """Return (text, intent) pairs. Deterministic for a given seed."""
    rng = random.Random(seed)
    seen: set[str] = set()
    rows: list[tuple[str, str]] = []

    def add(text: str, intent: str) -> None:
        key = text.strip().lower()
        if not key or key in seen:
            return
        seen.add(key)
        rows.append((text, intent))

    for templates, intent in TEMPLATES:
        fills = FILLS_PER_TEMPLATE.get(intent, DEFAULT_FILLS)
        for template in templates:
            variants = fills if "{" in template else 1
            for _ in range(variants):
                base = _fill(template, rng)
                add(base, intent)
                for _ in range(AUGMENTS_PER_ROW):
                    add(rng.choice(AUGMENTERS)(base, rng), intent)

    rng.shuffle(rows)
    return rows


def write_csv(rows: list[tuple[str, str]], path: str) -> None:
    os.makedirs(os.path.dirname(path), exist_ok=True)
    with open(path, "w", encoding="utf-8", newline="") as fh:
        writer = csv.writer(fh)
        writer.writerow(["text", "intent"])
        writer.writerows(rows)


def read_csv(path: str) -> list[tuple[str, str]]:
    with open(path, encoding="utf-8", newline="") as fh:
        reader = csv.reader(fh)
        next(reader, None)  # header
        return [(row[0], row[1]) for row in reader if row]


DATA_DIR = os.path.join(os.path.dirname(os.path.dirname(os.path.abspath(__file__))), "data")


if __name__ == "__main__":
    from . import gold

    train = build()
    held = {t.strip().lower() for t, _ in gold.ROWS}
    train = [(t, i) for t, i in train if t.strip().lower() not in held]

    write_csv(train, os.path.join(DATA_DIR, "train.csv"))
    write_csv(gold.ROWS, os.path.join(DATA_DIR, "gold.csv"))
    print(f"train.csv: {len(train)} rows")
    print(f"gold.csv:  {len(gold.ROWS)} rows")
```

- [ ] **Step 5: Generate the data and run the tests**

```bash
cd python && python3 -m aether_train.generate && python3 -m pytest tests/test_generate.py -v
```

Expected: `train.csv` reports at least 8000 rows, `gold.csv` reports its row count, all tests PASS.

If `test_the_set_is_big_enough_to_train_on` fails, raise `FILLS_PER_TEMPLATE[GENERAL_CHAT]` and `DEFAULT_FILLS` — do **not** raise `AUGMENTS_PER_ROW` past 3, since augmented rows are near-duplicates and inflate the count without adding signal.

- [ ] **Step 6: Commit**

```bash
git add python/aether_train/generate.py python/aether_train/gold.py \
        python/tests/test_generate.py python/data/
git commit -m "feat(train): generate the dataset, hard negatives first

Every comment in classifier.go memorialising a bug becomes a generator family
producing near-misses labelled against the intent they resemble. The gold set
is lifted from classifier_test.go and held out completely — those five tests
are the acceptance criteria, so the model is scored on them rather than
trusted to reach them by luck.

Co-Authored-By: Claude Opus 5 <noreply@anthropic.com>"
```

---

### Task 4: Training and export

**Files:**
- Create: `python/aether_train/train.py`
- Create: `python/aether_train/export.py`
- Create: `backend/classifier/model.json` (generated, committed)
- Create: `python/tests/test_export.py`

**Interfaces:**
- Consumes: `features.featurise`, `features.DIM`, `labels.INTENTS`, `generate.read_csv`, `gold.ROWS`.
- Produces:
  - `train.matrix(rows) -> tuple[scipy.sparse.csr_matrix, numpy.ndarray]`
  - `train.fit(X, y) -> sklearn.linear_model.LogisticRegression`
  - `export.dump(clf, threshold: float, path: str, top_k: int) -> dict` — writes `model.json`, returns its summary.
  - `backend/classifier/model.json` with keys `version`, `dim`, `threshold`, `labels`, `bias`, `indices`, `weights`.

- [ ] **Step 1: Write the failing export test**

`python/tests/test_export.py`:

```python
import json
import os

import numpy as np

from aether_train import export, features, generate, train
from aether_train.labels import INTENTS


def _tiny_model():
    rows = generate.build(seed=3)[:2000]
    X, y = train.matrix(rows)
    return train.fit(X, y)


def test_matrix_shape_matches_the_featuriser():
    rows = [("hey", "greeting"), ("bye", "farewell")]
    X, y = train.matrix(rows)
    assert X.shape == (2, features.DIM)
    assert list(y) == [INTENTS.index("greeting"), INTENTS.index("farewell")]


def test_fit_learns_something_separable():
    clf = _tiny_model()
    assert clf.coef_.shape == (len(INTENTS), features.DIM)
    assert clf.intercept_.shape == (len(INTENTS),)


def test_export_writes_a_readable_model(tmp_path):
    clf = _tiny_model()
    path = os.path.join(tmp_path, "model.json")
    summary = export.dump(clf, threshold=0.5, path=path, top_k=5000)

    with open(path, encoding="utf-8") as fh:
        model = json.load(fh)

    assert model["version"] == 1
    assert model["dim"] == features.DIM
    assert model["labels"] == INTENTS
    assert model["threshold"] == 0.5
    assert len(model["bias"]) == len(INTENTS)
    assert len(model["indices"]) == len(model["weights"]) <= 5000
    assert all(len(row) == len(INTENTS) for row in model["weights"])
    assert model["indices"] == sorted(model["indices"])
    assert summary["kept"] == len(model["indices"])


def test_export_keeps_the_largest_weights():
    clf = _tiny_model()
    magnitude = np.abs(clf.coef_).max(axis=0)
    kept = export.select(clf, top_k=100)
    assert len(kept) == 100
    # Nothing outside the kept set may outrank anything inside it.
    assert magnitude[kept].min() >= np.delete(magnitude, kept).max()


def test_pruning_does_not_wreck_accuracy(tmp_path):
    """The whole point of top_k is that it is nearly free. Prove it."""
    rows = generate.build(seed=3)
    X, y = train.matrix(rows)
    clf = train.fit(X, y)

    full = train.accuracy(clf, X, y)
    path = os.path.join(tmp_path, "m.json")
    export.dump(clf, threshold=0.0, path=path, top_k=export.TOP_K)
    with open(path, encoding="utf-8") as fh:
        pruned = export.accuracy_of(json.load(fh), rows)

    assert pruned >= full - 0.01, f"pruning cost {full - pruned:.3f} accuracy"
```

- [ ] **Step 2: Run to verify it fails**

```bash
cd python && python3 -m pytest tests/test_export.py -v
```

Expected: `ImportError: cannot import name 'train'`.

- [ ] **Step 3: Implement training**

`python/aether_train/train.py`:

```python
"""Fits the classifier and hands it to export.py.

Multinomial logistic regression over the hashed n-grams from features.py. A
small MLP would capture feature interactions a linear model cannot, and a
fine-tuned transformer would beat both — but the Go side has to run this
without a native runtime, and a linear model's forward pass is forty lines of
stdlib. The deciding factor is inspectability: top_features() can answer "why
did it say that" when a regression lands, which is the question you actually
have at 3am.
"""

import numpy as np
from scipy.sparse import csr_matrix
from sklearn.linear_model import LogisticRegression

from .features import DIM, featurise
from .labels import INDEX, INTENTS

# Inverse regularisation strength. Tuned on the validation split; higher fits
# the training set harder, which on generated data mostly means memorising the
# templates.
C = 4.0
MAX_ITER = 1000
SEED = 20260905


def matrix(rows: list[tuple[str, str]]) -> tuple[csr_matrix, np.ndarray]:
    """(text, intent) pairs to a CSR matrix and a label vector."""
    indptr = [0]
    indices: list[int] = []
    data: list[float] = []
    labels: list[int] = []

    for text, intent in rows:
        idx, val = featurise(text)
        indices.extend(idx)
        data.extend(val)
        indptr.append(len(indices))
        labels.append(INDEX[intent])

    X = csr_matrix(
        (np.asarray(data, dtype=np.float64),
         np.asarray(indices, dtype=np.int32),
         np.asarray(indptr, dtype=np.int32)),
        shape=(len(rows), DIM),
    )
    return X, np.asarray(labels, dtype=np.int32)


def fit(X: csr_matrix, y: np.ndarray) -> LogisticRegression:
    clf = LogisticRegression(
        C=C,
        max_iter=MAX_ITER,
        solver="lbfgs",
        random_state=SEED,
        # The classes are deliberately imbalanced toward general_chat and the
        # error costs are asymmetric in the same direction, so the imbalance
        # is signal. Do not pass class_weight="balanced" — it argues against
        # the safe fallback this router depends on.
    )
    clf.fit(X, y)

    # LogisticRegression collapses to a single (1, DIM) row when only two
    # classes are present. Every caller assumes one row per intent.
    if clf.coef_.shape[0] != len(INTENTS):
        raise ValueError(
            f"fit produced {clf.coef_.shape[0]} weight rows, expected "
            f"{len(INTENTS)} — the training set is missing an intent"
        )
    return clf


def accuracy(clf: LogisticRegression, X: csr_matrix, y: np.ndarray) -> float:
    return float((clf.predict(X) == y).mean())


def top_features(clf: LogisticRegression, intent: str, n: int = 20) -> list[int]:
    """The n bucket indices arguing hardest for an intent.

    Hashing is one-way, so these are buckets rather than n-grams. To name
    one, hash the candidate string and look for its index here.
    """
    row = clf.coef_[INDEX[intent]]
    return np.argsort(row)[-n:][::-1].tolist()
```

- [ ] **Step 4: Implement export**

`python/aether_train/export.py`:

```python
"""Writes backend/classifier/model.json.

A dense 7 x 2^18 matrix is 1.8M floats, which is not a file anyone ships or
reviews. The exported table keeps only the TOP_K buckets with the largest
weight of any class; everything else contributes exactly zero, which is what
an unseen n-gram should contribute anyway. test_export.py asserts the pruning
is nearly free rather than assuming it.

Layout is parallel arrays rather than an object keyed by index: JSON object
keys are strings, so the map form would spend a quarter of the file on quotes
and Go would parse 40,000 integers out of them for no reason.
"""

import json
import math
import os

import numpy as np

from .features import DIM, featurise
from .labels import INDEX, INTENTS

# Buckets retained in the exported table. 40,000 x 7 float32 is a ~3 MB JSON
# file and a ~1.1 MB contribution to the binary after compression.
TOP_K = 40000

# Weights are rounded before export so a retrain that changes nothing
# meaningful does not produce a 3 MB diff of noise in the last decimal.
PRECISION = 6

MODEL_PATH = os.path.join(
    os.path.dirname(os.path.dirname(os.path.dirname(os.path.abspath(__file__)))),
    "backend", "classifier", "model.json",
)


def select(clf, top_k: int = TOP_K) -> np.ndarray:
    """Ascending indices of the top_k buckets by max absolute weight."""
    magnitude = np.abs(clf.coef_).max(axis=0)
    k = min(top_k, int((magnitude > 0).sum()))
    chosen = np.argpartition(magnitude, -k)[-k:]
    return np.sort(chosen)


def dump(clf, threshold: float, path: str = MODEL_PATH, top_k: int = TOP_K) -> dict:
    kept = select(clf, top_k)
    weights = np.round(clf.coef_[:, kept].T, PRECISION)

    model = {
        "version": 1,
        "dim": DIM,
        "threshold": round(float(threshold), 4),
        "labels": INTENTS,
        "bias": [round(float(b), PRECISION) for b in clf.intercept_],
        "indices": [int(i) for i in kept],
        "weights": [[float(v) for v in row] for row in weights],
    }

    os.makedirs(os.path.dirname(path), exist_ok=True)
    with open(path, "w", encoding="utf-8") as fh:
        json.dump(model, fh, separators=(",", ":"))
        fh.write("\n")

    return {"kept": len(kept), "path": path,
            "bytes": os.path.getsize(path), "threshold": model["threshold"]}


# --------------------------------------------------------------------------
# A reference implementation of the Go forward pass, used by the tests and by
# eval.py so both score exactly what ships rather than what sklearn holds in
# memory. Kept deliberately literal — it is a spec, not a fast path.
# --------------------------------------------------------------------------

def predict_one(model: dict, text: str) -> tuple[str, float]:
    labels = model["labels"]
    table = {idx: model["weights"][i] for i, idx in enumerate(model["indices"])}

    logits = list(model["bias"])
    idx, val = featurise(text)
    for i, v in zip(idx, val):
        row = table.get(i)
        if row is not None:
            for c in range(len(logits)):
                logits[c] += row[c] * v

    top = max(logits)
    exps = [math.exp(z - top) for z in logits]
    total = sum(exps)
    probs = [e / total for e in exps]

    best = max(range(len(probs)), key=lambda c: probs[c])
    return labels[best], probs[best]


def classify(model: dict, text: str) -> str:
    """Exactly what Go does, abstention included."""
    if not text.strip():
        return INTENTS[0]
    label, confidence = predict_one(model, text)
    if confidence < model["threshold"]:
        return INTENTS[0]
    return label


def accuracy_of(model: dict, rows: list[tuple[str, str]]) -> float:
    hits = sum(1 for text, intent in rows if classify(model, text) == intent)
    return hits / len(rows) if rows else 0.0
```

- [ ] **Step 5: Run the tests**

```bash
cd python && python3 -m pytest tests/test_export.py -v
```

Expected: all PASS. `test_pruning_does_not_wreck_accuracy` is the one that matters — if it fails, raise `TOP_K` to 80000 and rerun before changing anything else.

- [ ] **Step 6: Commit**

```bash
git add python/aether_train/train.py python/aether_train/export.py \
        python/tests/test_export.py
git commit -m "feat(train): fit the model and export a pruned weight table

Multinomial logistic regression, exported as the top 40k buckets by weight
magnitude in parallel arrays. export.py also carries a literal reference
implementation of the Go forward pass, so eval scores what ships rather than
what sklearn holds in memory.

Co-Authored-By: Claude Opus 5 <noreply@anthropic.com>"
```

---

### Task 5: Evaluation, the regex baseline, and threshold calibration

This task produces the committed `model.json`. Nothing before it has one.

**Files:**
- Create: `python/aether_train/baseline.py`
- Create: `python/aether_train/eval.py`
- Create: `python/tests/test_eval.py`
- Create: `backend/classifier/model.json` (generated, committed)
- Modify: `python/aether_train/train.py` — add the `__main__` entry point

**Interfaces:**
- Consumes: everything from Tasks 1, 3, 4.
- Produces:
  - `baseline.classify(text: str) -> str` — the current regexes, ported.
  - `eval.calibrate(model_without_threshold, val_rows, floor: float) -> float`
  - `eval.report(model: dict, rows, name: str) -> dict`
  - `python -m aether_train.train` writes `backend/classifier/model.json` and prints the full report.

- [ ] **Step 1: Port the regex baseline**

`python/aether_train/baseline.py`:

```python
"""The current regex classifier, ported verbatim from
backend/classifier/classifier.go as of commit 7fa7b68.

It exists to be beaten. eval.py scores it on the same gold and validation
sets as the model and prints both, because shipping a trained model that is
merely *different* from what it replaces is the outcome worth guarding
against. The patterns are copied character for character; do not tidy them.
"""

import re

from .labels import (
    ACKNOWLEDGEMENT,
    CAPABILITIES,
    FAREWELL,
    GENERAL_CHAT,
    GREETING,
    IDENTITY,
    WELLBEING,
)

RULES = [
    (WELLBEING, re.compile(
        r"(?i)\b(how are you|how('?re| are) (you|u)|you (ok|okay|good|alright)|"
        r"(doing|feeling) (good|well|fine|ok|okay|great|alright)|"
        r"how('?s| is) (it going|life|things|everything)|are you (ok|okay|good|alright)|"
        r"how you doing|how('?s| is) (your day|things going)|you doing (good|ok|well|alright|fine)|"
        r"(hey|hi|hello)[,\s]+(how|doing|you (good|ok|doing)|how are you))\b")),
    (CAPABILITIES, re.compile(
        r"(?i)\b(what can you do|what (are|r) (you|ur|your) (capabilities|abilities|features)|"
        r"what (kind|type|sorts?) of (questions?|things?|tasks?)|"
        r"how can you help|what do you (know|support))\b")),
    (IDENTITY, re.compile(
        r"(?i)\b(what(?:\s+(?:is|are)|'?s)\s+(?:your|ur)\s+name|"
        r"who are you|who (r|are) u|tell me (about yourself|your name)|"
        r"introduce yourself|say your name|your name (is|please))\b")),
    (FAREWELL, re.compile(
        r"(?i)^\s*(?:ok(?:ay)?|alright|well|thanks?|thank\s+you)?[,\s]*"
        r"(?:bye+|goodbye|good\s+bye|see\s+(?:you|ya|u)|take\s+care|ttyl|cya|farewell)"
        r"[,\s]*(?:aether|then|now|for\s+now|later|soon|guys)?[\s!.]*$")),
    (ACKNOWLEDGEMENT, re.compile(
        r"(?i)^\s*(thanks?|thank\s+you|thx|ty|"
        r"ok(ay)?(\s+got\s+it)?|got\s+it|cool|nice\s*(one)?|great|"
        r"awesome|perfect|alright|sounds\s+(good|great)|sure|"
        r"yep|yup|nope|np|no\s+problem|cheers|appreciate\s+(it|that))"
        r"(?:\s+(?:so|very|much|a|lot|bunch|ton|again|man|mate|dude|buddy|"
        r"for|that|it|this|your|help|everything|thanks?|cool|nice|great|"
        r"perfect|awesome))*"
        r"\s*[.!]*\s*$")),
    (GREETING, re.compile(
        r"(?i)^\s*("
        r"he+y+[!,\s]*|"
        r"h+i+[!,\s]*|"
        r"he+llo+[!,\s]*|"
        r"yo+[!,\s]*|"
        r"w[ah]+[t\s']*s+[\s]*up[!,\s]*|"
        r"s+u+p+[!,\s]*|"
        r"howdy[!,\s]*|hiya[!,\s]*|greetings[!,\s]*"
        r")(aether|there|buddy|friend|bot|assistant)?[!.\s]*$")),
]


def classify(text: str) -> str:
    for intent, pattern in RULES:
        if pattern.search(text):
            return intent
    return GENERAL_CHAT
```

- [ ] **Step 2: Write the failing eval tests**

`python/tests/test_eval.py`:

```python
from aether_train import baseline, evaluate as ev, gold
from aether_train.labels import (
    ACKNOWLEDGEMENT, FAREWELL, GENERAL_CHAT, GREETING, WELLBEING,
)


def test_the_baseline_reproduces_the_go_tests():
    # If this fails the port is wrong, and every comparison against it lies.
    assert baseline.classify("hey how you doing") == WELLBEING
    assert baseline.classify("hey") == GREETING
    assert baseline.classify("ok bye") == FAREWELL
    assert baseline.classify("ok got it") == ACKNOWLEDGEMENT
    assert baseline.classify("thanks, now open Safari") != ACKNOWLEDGEMENT
    assert baseline.classify("take care of the folder first") != FAREWELL
    assert baseline.classify("help me with this error message") != "capabilities"
    assert baseline.classify("") == GENERAL_CHAT


def test_report_counts_what_it_says_it_counts():
    rows = [("hey", GREETING), ("bye", FAREWELL)]
    r = ev.report_fn(baseline.classify, rows, "baseline")
    assert r["n"] == 2
    assert 0.0 <= r["accuracy"] <= 1.0
    assert 0.0 <= r["macro_f1"] <= 1.0
    assert set(r["per_class"]) <= set(ev.INTENTS)


def test_calibrate_returns_a_probability():
    t = ev.calibrate_fn(lambda text: (GENERAL_CHAT, 0.9), gold.ROWS, floor=0.0)
    assert 0.0 <= t <= 1.0
```

- [ ] **Step 3: Run to verify it fails**

```bash
cd python && python3 -m pytest tests/test_eval.py -v
```

Expected: `ImportError: cannot import name 'evaluate'`.

- [ ] **Step 4: Implement evaluation and calibration**

`python/aether_train/evaluate.py` (named `evaluate`, not `eval`, because `eval` shadows a builtin):

```python
"""Scores a model and picks its abstention threshold.

Two things here are not standard practice and are deliberate.

First, macro-F1 is the headline rather than accuracy. general_chat is
oversampled on purpose, so accuracy would be dominated by it and a model that
never predicted "identity" at all would still look fine.

Second, the threshold is not chosen to maximise accuracy. The two error
directions cost different amounts: missing a specific intent costs a slightly
less targeted prompt, while *inventing* one for a desktop chore makes
worthAskingAboutAutomation return false and the user's task is never done. So
the threshold is the smallest value at which general_chat recall matches the
regex baseline's — errors are pushed toward the safe class.
"""

import collections

from .labels import GENERAL_CHAT, INTENTS


def report_fn(classify, rows, name: str) -> dict:
    """Score any text -> intent function over (text, intent) pairs."""
    confusion = collections.Counter()
    for text, want in rows:
        confusion[(want, classify(text))] += 1

    per_class = {}
    f1s = []
    for intent in INTENTS:
        tp = confusion[(intent, intent)]
        fp = sum(confusion[(w, intent)] for w in INTENTS if w != intent)
        fn = sum(confusion[(intent, g)] for g in INTENTS if g != intent)
        precision = tp / (tp + fp) if tp + fp else 0.0
        recall = tp / (tp + fn) if tp + fn else 0.0
        f1 = 2 * precision * recall / (precision + recall) if precision + recall else 0.0
        support = tp + fn
        if support:
            f1s.append(f1)
        per_class[intent] = {"precision": precision, "recall": recall,
                             "f1": f1, "support": support}

    hits = sum(confusion[(i, i)] for i in INTENTS)
    return {
        "name": name,
        "n": len(rows),
        "accuracy": hits / len(rows) if rows else 0.0,
        "macro_f1": sum(f1s) / len(f1s) if f1s else 0.0,
        "per_class": per_class,
        "confusion": confusion,
        "misses": [(t, w, classify(t)) for t, w in rows if classify(t) != w],
    }


def calibrate_fn(predict, rows, floor: float) -> float:
    """Smallest threshold whose general_chat recall reaches `floor`.

    `predict` returns (label, confidence). Candidates are swept coarsely
    because the surface is flat between real decision boundaries and a finer
    sweep would only overfit the validation split.
    """
    predictions = [(predict(text), want) for text, want in rows]
    best = 0.0
    for step in range(0, 96, 5):
        threshold = step / 100
        tp = fn = 0
        for (label, confidence), want in predictions:
            got = GENERAL_CHAT if confidence < threshold else label
            if want == GENERAL_CHAT:
                if got == GENERAL_CHAT:
                    tp += 1
                else:
                    fn += 1
        recall = tp / (tp + fn) if tp + fn else 1.0
        if recall >= floor:
            best = threshold
            break
        best = threshold
    return best


def print_report(r: dict, show_misses: int = 15) -> None:
    print(f"\n=== {r['name']}  (n={r['n']}) ===")
    print(f"accuracy  {r['accuracy']:.4f}")
    print(f"macro-F1  {r['macro_f1']:.4f}")
    print(f"\n{'intent':<16}{'prec':>8}{'rec':>8}{'f1':>8}{'n':>7}")
    for intent in INTENTS:
        c = r["per_class"][intent]
        print(f"{intent:<16}{c['precision']:>8.3f}{c['recall']:>8.3f}"
              f"{c['f1']:>8.3f}{c['support']:>7}")
    if r["misses"]:
        print(f"\nmisses ({len(r['misses'])}), first {show_misses}:")
        for text, want, got in r["misses"][:show_misses]:
            print(f"  {text!r:<50} want {want:<16} got {got}")
```

- [ ] **Step 5: Add the training entry point**

Append to `python/aether_train/train.py`:

```python
def _main() -> int:
    import os
    import sys

    from . import baseline, evaluate, export, generate, gold

    train_rows = generate.read_csv(os.path.join(generate.DATA_DIR, "train.csv"))
    gold_rows = generate.read_csv(os.path.join(generate.DATA_DIR, "gold.csv"))

    # Deterministic split: every 8th row is validation. A shuffled split would
    # move the calibrated threshold between runs for no reason.
    val_rows = train_rows[::8]
    fit_rows = [r for i, r in enumerate(train_rows) if i % 8]
    print(f"fit {len(fit_rows)}  val {len(val_rows)}  gold {len(gold_rows)}")

    X, y = matrix(fit_rows)
    clf = fit(X, y)

    Xv, yv = matrix(val_rows)
    print(f"raw argmax accuracy: train {accuracy(clf, X, y):.4f}  "
          f"val {accuracy(clf, Xv, yv):.4f}")

    # Export once with no abstention so calibration reads the shipping code
    # path, then again with the chosen threshold.
    tmp = os.path.join(generate.DATA_DIR, ".uncalibrated.json")
    export.dump(clf, threshold=0.0, path=tmp)
    import json
    with open(tmp, encoding="utf-8") as fh:
        model = json.load(fh)
    os.remove(tmp)

    from .labels import GENERAL_CHAT

    base_val = evaluate.report_fn(baseline.classify, val_rows, "regex / val")
    floor = base_val["per_class"][GENERAL_CHAT]["recall"]

    threshold = evaluate.calibrate_fn(
        lambda t: export.predict_one(model, t), val_rows, floor=floor)
    model["threshold"] = threshold
    print(f"\ncalibrated threshold {threshold:.2f} "
          f"(regex general_chat recall on val: {floor:.4f})")

    summary = export.dump(clf, threshold=threshold)
    print(f"wrote {summary['path']}  {summary['kept']} buckets  "
          f"{summary['bytes'] / 1e6:.2f} MB")

    with open(summary["path"], encoding="utf-8") as fh:
        shipped = json.load(fh)

    def model_classify(text: str) -> str:
        return export.classify(shipped, text)

    reports = [
        evaluate.report_fn(baseline.classify, val_rows, "regex / val"),
        evaluate.report_fn(model_classify, val_rows, "model / val"),
        evaluate.report_fn(baseline.classify, gold_rows, "regex / GOLD"),
        evaluate.report_fn(model_classify, gold_rows, "model / GOLD"),
    ]
    for r in reports:
        evaluate.print_report(r)

    model_gold, regex_gold = reports[3], reports[2]

    print("\n=== gates ===")
    ok = True

    failed = [(t, w) for t, w in gold.MUST_PASS if model_classify(t) != w]
    if failed:
        ok = False
        print(f"FAIL  {len(failed)} of the classifier_test.go cases miss:")
        for text, want in failed:
            print(f"      {text!r} want {want} got {model_classify(text)}")
    else:
        print(f"pass  all {len(gold.MUST_PASS)} classifier_test.go cases")

    if model_gold["macro_f1"] < regex_gold["macro_f1"]:
        ok = False
        print(f"FAIL  gold macro-F1 {model_gold['macro_f1']:.4f} < "
              f"regex {regex_gold['macro_f1']:.4f}")
    else:
        print(f"pass  gold macro-F1 {model_gold['macro_f1']:.4f} >= "
              f"regex {regex_gold['macro_f1']:.4f}")

    if not ok:
        print("\nmodel.json was written but does not pass the gates — "
              "fix the data and retrain before committing it.")
        return 1
    return 0


if __name__ == "__main__":
    raise SystemExit(_main())
```

Also change the `test_eval.py` import to match the module name:

```python
from aether_train import baseline, evaluate as ev, gold
```

and in `test_eval.py`, `ev.INTENTS` requires `evaluate.py` to re-export it — it already imports `INTENTS` from `.labels`, so this resolves.

- [ ] **Step 6: Train and inspect the report**

```bash
cd python && python3 -m aether_train.train
```

Expected: both gates print `pass`, and `backend/classifier/model.json` exists.

If the `classifier_test.go` cases fail, **do not lower the gate**. Read the printed misses, add the missing family to `GENERAL_T` or the relevant template list in `generate.py`, regenerate with `python3 -m aether_train.generate`, and retrain. That loop — miss, add family, retrain — is the intended way to work on this model.

- [ ] **Step 7: Run the Python suite**

```bash
cd python && python3 -m pytest -v
```

Expected: all PASS.

- [ ] **Step 8: Commit**

```bash
git add python/aether_train/baseline.py python/aether_train/evaluate.py \
        python/aether_train/train.py python/tests/test_eval.py \
        backend/classifier/model.json
git commit -m "feat(train): evaluate against the regexes and calibrate the threshold

The regex classifier is ported verbatim so it can be scored on the same sets
and beaten on the record. The threshold is not chosen to maximise accuracy:
inventing a specific intent for a desktop chore makes worthAskingAboutAutomation
return false and the task is never done, so errors are pushed toward
general_chat until its recall matches the regexes'.

Co-Authored-By: Claude Opus 5 <noreply@anthropic.com>"
```

---

### Task 6: Go inference, wired into Classify

**Files:**
- Create: `backend/classifier/model.go`
- Create: `backend/classifier/model_test.go`
- Modify: `backend/classifier/classifier.go` — replace the rules with the model
- Do **not** modify: `backend/classifier/classifier_test.go`

**Interfaces:**
- Consumes: `featurise`, `featureDim` (Task 2); `model.json` (Task 5).
- Produces: `Classify(message string) Intent` — unchanged signature, model-backed.

- [ ] **Step 1: Write the failing model tests**

`backend/classifier/model_test.go`:

```go
package classifier

import (
	"testing"
)

func TestTheModelLoads(t *testing.T) {
	m := loaded()
	if m == nil {
		t.Fatal("model did not load")
	}
	if m.Dim != featureDim {
		t.Fatalf("model dim %d, featuriser dim %d", m.Dim, featureDim)
	}
	if len(m.Labels) != len(names) {
		t.Fatalf("model has %d labels, Intent has %d", len(m.Labels), len(names))
	}
	for i, label := range m.Labels {
		if got := Intent(i).String(); got != label {
			t.Errorf("label %d is %q in model.json, %q in Go", i, label, got)
		}
	}
	if len(m.Indices) != len(m.Weights) {
		t.Fatalf("%d indices but %d weight rows", len(m.Indices), len(m.Weights))
	}
	if m.Threshold < 0 || m.Threshold > 1 {
		t.Fatalf("threshold %v is not a probability", m.Threshold)
	}
}

func TestClassifyIsDeterministic(t *testing.T) {
	// Feature accumulation sums floats, and float addition is not
	// associative — summing in Go's randomised map order would make this
	// flaky rather than wrong, which is worse.
	const msg = "hey how you doing, thanks for that"
	first := Classify(msg)
	for i := 0; i < 1000; i++ {
		if got := Classify(msg); got != first {
			t.Fatalf("run %d gave %v, first run gave %v", i, got, first)
		}
	}
}

func TestBlankInputIsGeneralChat(t *testing.T) {
	for _, msg := range []string{"", " ", "\t\n  ", " "} {
		if got := Classify(msg); got != GeneralChat {
			t.Errorf("Classify(%q) = %v, want GeneralChat", msg, got)
		}
	}
}

func TestLowConfidenceAbstainsToGeneralChat(t *testing.T) {
	// worthAskingAboutAutomation suppresses automation routing whenever the
	// intent is not GeneralChat, so an uncertain guess costs the user their
	// task. Uncertainty must fall to the safe class.
	m := loaded()
	saved := m.Threshold
	defer func() { m.Threshold = saved }()

	m.Threshold = 1.01 // nothing can clear this
	for _, msg := range []string{"hey", "bye", "who are you", "what can you do"} {
		if got := Classify(msg); got != GeneralChat {
			t.Errorf("with an unreachable threshold Classify(%q) = %v, want GeneralChat",
				msg, got)
		}
	}
}

func TestAVeryLongInputDoesNotPanic(t *testing.T) {
	long := ""
	for i := 0; i < 2000; i++ {
		long += "the quick brown fox "
	}
	_ = Classify(long)
}

func TestEveryIntentIsReachable(t *testing.T) {
	// A model that has quietly collapsed to two classes still passes the
	// five behavioural tests; this is what catches it.
	want := map[Intent]string{
		Greeting:        "hey",
		Wellbeing:       "how are you",
		Capabilities:    "what can you do",
		Identity:        "who are you",
		Acknowledgement: "thanks",
		Farewell:        "bye",
		GeneralChat:     "what is the capital of Australia?",
	}
	for intent, msg := range want {
		if got := Classify(msg); got != intent {
			t.Errorf("Classify(%q) = %v, want %v", msg, got, intent)
		}
	}
}
```

- [ ] **Step 2: Run to verify it fails**

```bash
cd backend && go test ./classifier/ -run TestTheModelLoads -v
```

Expected: FAIL to compile — `undefined: loaded`.

- [ ] **Step 3: Implement the forward pass**

`backend/classifier/model.go`:

```go
// The forward pass: hashed features to one intent.
//
// Multinomial logistic regression, trained by python/aether_train/train.py
// and embedded here as model.json. The arithmetic is one sparse
// matrix-vector product and a softmax, which is why this ships as forty
// lines of stdlib instead of a native ONNX runtime — the promise upstream is
// that nothing is downloaded and nothing is compiled, and a 90 MB dependency
// for a seven-way classification of short strings does not earn its place.
//
// ponytail: linear model, one weight per bucket. A one-hidden-layer MLP would
// capture feature interactions this cannot, at the cost of about fifteen more
// lines here and the ability to print the top-weighted n-grams per class.
// Upgrade when the gold-set report in eval says a linear boundary is what is
// costing accuracy — not before.
package classifier

import (
	_ "embed"
	"encoding/json"
	"math"
	"sync"
)

//go:embed model.json
var modelJSON []byte

type model struct {
	Version   int         `json:"version"`
	Dim       uint32      `json:"dim"`
	Threshold float64     `json:"threshold"`
	Labels    []string    `json:"labels"`
	Bias      []float64   `json:"bias"`
	Indices   []uint32    `json:"indices"`
	Weights   [][]float64 `json:"weights"`

	// table is Indices and Weights joined, built once. The exported form is
	// parallel arrays because JSON object keys are strings and the map form
	// would spend a quarter of the file on quotes.
	table map[uint32][]float64
}

type prediction struct {
	intent     Intent
	confidence float64
}

// loaded parses the embedded model on first use. A panic here is correct: the
// file is embedded at build time, so a parse failure is a broken binary
// rather than a runtime condition anything could recover from.
var loaded = sync.OnceValue(func() *model {
	var m model
	if err := json.Unmarshal(modelJSON, &m); err != nil {
		panic("classifier: embedded model.json is unparseable: " + err.Error())
	}
	if len(m.Indices) != len(m.Weights) {
		panic("classifier: model.json has mismatched indices and weights")
	}
	m.table = make(map[uint32][]float64, len(m.Indices))
	for i, idx := range m.Indices {
		m.table[idx] = m.Weights[i]
	}
	return &m
})

// predict scores one already-featurised message.
//
// indices must be ascending. Floating-point addition is not associative, so
// accumulating in a different order gives a different sum — and Go randomises
// map iteration, which would make this non-deterministic between runs rather
// than merely imprecise.
func (m *model) predict(indices []uint32, values []float64) prediction {
	logits := make([]float64, len(m.Bias))
	copy(logits, m.Bias)

	for i, idx := range indices {
		row, ok := m.table[idx]
		if !ok {
			// An n-gram the training set never saw, or one pruned from the
			// exported table. Zero is the right contribution for both.
			continue
		}
		v := values[i]
		for c := range logits {
			logits[c] += row[c] * v
		}
	}

	// Softmax, shifted by the maximum so exp never overflows.
	best := 0
	for c := range logits {
		if logits[c] > logits[best] {
			best = c
		}
	}
	var total float64
	top := logits[best]
	for c := range logits {
		total += math.Exp(logits[c] - top)
	}

	return prediction{intent: Intent(best), confidence: 1 / total}
}
```

- [ ] **Step 4: Rewrite Classify**

Replace the entire contents of `backend/classifier/classifier.go` with:

```go
// Package classifier sorts a conversational message into one intent, before
// the model is called.
//
// The point is the prompt that follows. Knowing the message is a thank-you
// rather than a question means the model gets a targeted, single-example
// system prompt instead of a long multi-example one it may misread — and it
// means a thank-you is not answered by running a web search and grounding a
// reply in it.
//
// This used to be seven ordered regular expressions, and the comments around
// them were a patient record of bugs that reached users: a loose
// acknowledgement tail swallowed "thanks, now open Safari" and lost the
// command inside it; an unanchored farewell rule answered "take care of the
// folder first" with a cheery sign-off. Each fix was correct and none of them
// generalised — the pattern set had no notion of what it did not cover, so
// every gap was found in production.
//
// It is now weights fitted to a dataset, trained by python/aether_train and
// embedded as model.json. The bugs above are still the acceptance criteria:
// they are held-out rows in python/data/gold.csv, and classifier_test.go —
// unchanged — asserts them here.
//
// The abstention is the load-bearing part. worthAskingAboutAutomation in the
// worker suppresses automation routing whenever the intent is not
// GeneralChat, so the two error directions cost very different amounts:
// missing a greeting costs a slightly less targeted prompt, while inventing
// one for a desktop chore means the task is never done. The regexes were safe
// against the second by construction — nothing matched, so everything fell
// through to GeneralChat. A softmax has no fallthrough, so it is given one.
package classifier

// Intent is what the message is doing.
type Intent int

const (
	// GeneralChat is the fallback: anything conversational that is not one of
	// the specific shapes below, and anything the model is not confident
	// enough about to call.
	GeneralChat Intent = iota
	Wellbeing
	Capabilities
	Identity
	Acknowledgement
	Farewell
	Greeting
)

// names are the wire spellings. model.json carries the same list in the same
// order and model_test.go asserts they still agree — the exported weight rows
// are indexed by this order, so a reordering here silently remaps every
// prediction.
var names = map[Intent]string{
	GeneralChat:     "general_chat",
	Wellbeing:       "wellbeing",
	Capabilities:    "capabilities",
	Identity:        "identity",
	Acknowledgement: "acknowledgement",
	Farewell:        "farewell",
	Greeting:        "greeting",
}

func (i Intent) String() string {
	if n, ok := names[i]; ok {
		return n
	}
	return "general_chat"
}

// Classify sorts message into an intent, falling back to [GeneralChat].
func Classify(message string) Intent {
	indices, values := featurise(message)
	if len(indices) == 0 {
		// Nothing to go on. The old rules fell through to GeneralChat here
		// and so does this.
		return GeneralChat
	}

	m := loaded()
	p := m.predict(indices, values)
	if p.confidence < m.Threshold {
		return GeneralChat
	}
	return p.intent
}
```

- [ ] **Step 5: Run the whole classifier package**

```bash
cd backend && go test ./classifier/ -v
```

Expected: every test PASSES, including the five untouched tests in `classifier_test.go`.

If one of those five fails, the fix is in the data, not here. Go back to `python/aether_train/generate.py`, add the missing hard-negative family, `python3 -m aether_train.generate && python3 -m aether_train.train`, and rerun. Do not add a regex guard rail in front of the model — that would mean the regexes were never replaced.

- [ ] **Step 6: Run the full backend suite and vet**

```bash
cd backend && gofmt -l . && go vet ./... && go test ./...
```

Expected: `gofmt -l` prints nothing, vet is silent, all packages PASS. `worker` in particular exercises `Classify` through `runConversation` and `routeSegment`.

- [ ] **Step 7: Commit**

```bash
git add backend/classifier/classifier.go backend/classifier/model.go \
        backend/classifier/model_test.go
git commit -m "feat(classifier): classify with trained weights instead of regexes

Same signature, same seven intents, same three call sites, and the five tests
in classifier_test.go are untouched — they are the acceptance criteria and
they still pass.

The abstention is the load-bearing part. worthAskingAboutAutomation suppresses
automation routing whenever the intent is not GeneralChat, so inventing a
specific intent for a desktop chore silently costs the user their task. The
regexes were safe against that by falling through; a softmax has no
fallthrough, so it is given one below the calibrated threshold.

Co-Authored-By: Claude Opus 5 <noreply@anthropic.com>"
```

---

### Task 7: CI, the dev runner, and documentation

**Files:**
- Modify: `.github/workflows/ci.yml` — add a `train` job, add it to `ci-ok`
- Modify: `run.sh` — add a `train` subcommand
- Create: `python/README.md`
- Modify: `README.md` — a subsection under *How it works*
- Modify: `AGENTS.md` — record the new tree
- Create: `.claude/agents/aether-train.md`

**Interfaces:**
- Consumes: everything.
- Produces: no code interface. CI enforces the gates the plan has been asserting locally.

- [ ] **Step 1: Add the CI job**

In `.github/workflows/ci.yml`, insert this job after the `test` job:

```yaml
  train:
    name: Training pipeline (Python)
    runs-on: ubuntu-latest
    defaults:
      run:
        working-directory: python
    steps:
      - uses: actions/checkout@v7

      - uses: actions/setup-python@v6
        with:
          python-version: "3.12"
          cache: pip

      - name: Install
        run: python -m pip install -e '.[dev]'

      - name: Unit tests
        run: python -m pytest -v

      # CI never trains — a retrain is a deliberate act that produces a
      # reviewable diff in model.json. What CI checks is that the committed
      # model still clears the gates, and that the featuriser fixture the Go
      # parity test reads was regenerated alongside it.
      - name: The committed model still clears its gates
        run: python -m aether_train.check

      - name: The parity fixture matches the featuriser
        run: |
          python -m aether_train.parity
          if ! git diff --quiet -- ../backend/classifier/testdata/parity.json; then
            echo "::error::parity.json is stale — run 'python -m aether_train.parity' and commit it"
            git diff -- ../backend/classifier/testdata/parity.json
            exit 1
          fi
```

Then add `train` to the `ci-ok` job's `needs`:

```yaml
    needs: [lint, build, test, train, frontend, security]
```

- [ ] **Step 2: Write the gate checker the CI job runs**

`python/aether_train/check.py`:

```python
"""Asserts the committed model.json still clears its gates.

Separate from train.py because CI must never train: a retrain is a deliberate
act that produces a reviewable diff, and a CI job that silently refits would
make the committed weights decorative.
"""

import json
import os
import sys

from . import baseline, evaluate, export, generate, gold

# The floor the model shipped at. Raise it when a retrain beats it; never
# lower it to make a red build green.
MACRO_F1_FLOOR = 0.90


def main() -> int:
    with open(export.MODEL_PATH, encoding="utf-8") as fh:
        model = json.load(fh)

    gold_rows = generate.read_csv(os.path.join(generate.DATA_DIR, "gold.csv"))

    def classify(text: str) -> str:
        return export.classify(model, text)

    model_gold = evaluate.report_fn(classify, gold_rows, "model / GOLD")
    regex_gold = evaluate.report_fn(baseline.classify, gold_rows, "regex / GOLD")
    evaluate.print_report(model_gold)

    ok = True

    failed = [(t, w) for t, w in gold.MUST_PASS if classify(t) != w]
    if failed:
        ok = False
        print(f"\nFAIL  {len(failed)} classifier_test.go cases miss:")
        for text, want in failed:
            print(f"      {text!r} want {want} got {classify(text)}")
    else:
        print(f"\npass  all {len(gold.MUST_PASS)} classifier_test.go cases")

    if model_gold["macro_f1"] < MACRO_F1_FLOOR:
        ok = False
        print(f"FAIL  gold macro-F1 {model_gold['macro_f1']:.4f} < "
              f"floor {MACRO_F1_FLOOR}")
    else:
        print(f"pass  gold macro-F1 {model_gold['macro_f1']:.4f} >= "
              f"floor {MACRO_F1_FLOOR}")

    if model_gold["macro_f1"] < regex_gold["macro_f1"]:
        ok = False
        print(f"FAIL  model {model_gold['macro_f1']:.4f} loses to the regexes "
              f"{regex_gold['macro_f1']:.4f}")
    else:
        print(f"pass  model {model_gold['macro_f1']:.4f} beats the regexes "
              f"{regex_gold['macro_f1']:.4f}")

    return 0 if ok else 1


if __name__ == "__main__":
    sys.exit(main())
```

- [ ] **Step 3: Verify the checker locally**

```bash
cd python && python3 -m aether_train.check; echo "exit=$?"
```

Expected: three `pass` lines and `exit=0`. If `MACRO_F1_FLOOR` is above what the model actually reaches, set it to the reached value rounded down to two decimals — this is the one place the number is allowed to be chosen after the fact, and only on the first run.

- [ ] **Step 4: Add the run.sh subcommand**

Read `run.sh` first to match its existing dispatch style, then add a `train` case that runs:

```bash
cd python && python3 -m pip install -q -e '.[dev]' \
  && python3 -m aether_train.generate \
  && python3 -m aether_train.train \
  && python3 -m aether_train.parity
```

and mention it in whatever usage text `run.sh` already prints.

- [ ] **Step 5: Write the training tree's README**

`python/README.md`:

```markdown
# aether-train

Trains the intent classifier in `backend/classifier`. Training only — nothing
here ships, and Aether runs with no Python installed.

Two files cross the language boundary, both written by this tree and read by
Go:

| File | Written by | Read by |
|---|---|---|
| `backend/classifier/model.json` | `train.py` | `model.go`, via `go:embed` |
| `backend/classifier/testdata/parity.json` | `parity.py` | `parity_test.go` |

## Retraining

```bash
./run.sh train
```

or by hand:

```bash
cd python
python3 -m pip install -e '.[dev]'
python3 -m aether_train.generate   # rebuild data/train.csv and data/gold.csv
python3 -m aether_train.train      # fit, calibrate, write model.json
python3 -m aether_train.parity     # refresh the Go featuriser fixture
```

Then run the Go tests, commit `model.json` and `parity.json` together, and put
the printed gold-set report in the commit message.

## When the model gets something wrong

The loop is: reproduce it in `data/gold.csv`, add the family it belongs to in
`generate.py`, regenerate, retrain, confirm the gold report improved. Adding a
special case to `classifier.go` is the thing this design exists to stop.

`train.py` prints its misses. Start there.

## The two gates

`check.py` runs in CI and fails the build if either breaks:

1. Every case from `backend/classifier/classifier_test.go` classifies
   correctly. Each is a bug that reached a user.
2. Gold macro-F1 is above `MACRO_F1_FLOOR` **and** above the regex baseline's.

Raise the floor when a retrain beats it. Never lower it.
```

- [ ] **Step 6: Document it in the main README**

In `README.md`, under *How it works*, after the four-path table, add:

```markdown
### The classifier is trained, not written

Path 1's intent — greeting, thanks, farewell, "who are you" and three more —
comes from a small logistic-regression model rather than a list of regular
expressions. It is trained by [`python/`](python/README.md), exported as a
pruned weight table, and embedded in the binary: the forward pass is forty
lines of Go stdlib, so nothing is downloaded, nothing is compiled, and Aether
still runs with no Python installed.

The model abstains. Below a calibrated confidence it answers `general_chat`,
because a wrong specific intent is not a cosmetic error — it suppresses
automation routing, and the user's task is never done. The regexes were safe
against that by falling through when nothing matched; the model is given the
same fallthrough deliberately.
```

Add `python/` to the repository layout section if `README.md` has one.

- [ ] **Step 7: Record the tree in AGENTS.md and add the agent**

Add `python/` to whatever tree map `AGENTS.md` carries, then create
`.claude/agents/aether-train.md` following the frontmatter format of the
existing agents in `.claude/agents/`:

```markdown
---
name: aether-train
description: Use for the Python training pipeline in python/ — the featuriser, the dataset generator, training, evaluation and the exported model.json. Owns the Go half of the featuriser too (backend/classifier/features.go), because the two are one spec implemented twice and changing either alone silently breaks predictions. Run ALONE when the featuriser changes; safe in parallel with every other agent otherwise.
tools: Read, Write, Edit, Grep, Glob, Bash
---

You own `python/` and `backend/classifier/`.

The invariant that matters: `python/aether_train/features.py` and
`backend/classifier/features.go` are one specification implemented twice. A
one-bucket disagreement does not crash — it silently returns wrong answers
forever. Change them in the same commit, regenerate
`backend/classifier/testdata/parity.json`, and confirm `go test ./classifier/`
passes before you finish.

Never edit `backend/classifier/classifier_test.go`. Its five tests encode bugs
that reached users; they are the acceptance criteria for this package. When
one fails, fix the training data in `generate.py` and retrain — never add a
special case to `classifier.go`.

Retrain with `./run.sh train`. Commit `model.json` and `parity.json` together
and put the gold-set report in the commit message.
```

- [ ] **Step 8: Verify everything from a clean state**

```bash
cd backend && gofmt -l . && go vet ./... && go test ./... \
  && cd ../python && python3 -m pytest -q && python3 -m aether_train.check
```

Expected: gofmt silent, vet silent, all Go tests PASS, all Python tests PASS, `check` prints three `pass` lines.

- [ ] **Step 9: Confirm the Go build needs no Python**

```bash
cd backend && go build ./... && echo "builds clean"
```

Expected: `builds clean`. `model.json` and `parity.json` are committed, so a checkout with no Python present builds and tests fine.

- [ ] **Step 10: Update the knowledge graph**

```bash
graphify update .
```

- [ ] **Step 11: Commit**

```bash
git add .github/workflows/ci.yml run.sh python/README.md python/aether_train/check.py \
        README.md AGENTS.md .claude/agents/aether-train.md
git commit -m "ci(train): gate the committed model, document the training tree

CI never trains — a retrain is a deliberate act producing a reviewable diff.
What it checks is that the committed model still clears both gates and that
the parity fixture was regenerated alongside it, since a stale fixture is
exactly the silent featuriser drift the fixture exists to catch.

Co-Authored-By: Claude Opus 5 <noreply@anthropic.com>"
```

---

## Self-Review

**Spec coverage.** Every section of the design maps to a task: the featuriser and its parity risk to Tasks 1–2; the generated dataset and hard negatives to Task 3; the model, pruning and export to Task 4; evaluation, the regex baseline and threshold calibration to Task 5; Go inference and the abstention to Task 6; CI, docs and the build-without-Python guarantee to Task 7. The `ponytail:` comment naming the linear-model ceiling is in Task 6, Step 3.

**Known deviations from the spec, decided while planning:**

- The spec said the parity test asserts float equality within `1e-6`; the test uses `1e-9`. Both implementations do the same arithmetic in IEEE-754 double, so a looser tolerance would hide a real divergence.
- The spec listed `eval.py`; the module is `evaluate.py`, because `eval` shadows a Python builtin and `from . import eval` is a trap.
- The spec did not name a pruning size. `TOP_K = 40000`, with `test_pruning_does_not_wreck_accuracy` asserting the choice rather than trusting it.
- The spec did not mention `check.py`. It exists because "CI verifies but never trains" needs an entry point that is not `train.py`.

**Type consistency.** `featurise` returns `(indices, values)` as parallel ascending arrays in both languages and at every call site. `model.json`'s seven keys are written by `export.dump` and read by both `model.go`'s struct tags and `export.predict_one`. `INTENTS` order is asserted against Go's `names` map in `TestTheModelLoads`.

**One risk the plan cannot retire in advance.** Whether the generated dataset is rich enough for the model to clear the gold gate on the first training run is unknown until Task 5, Step 6 actually runs. The plan's answer is the miss-add-family-retrain loop documented there and in `python/README.md`, and the explicit instruction not to lower a gate or add a regex guard rail to reach it.
