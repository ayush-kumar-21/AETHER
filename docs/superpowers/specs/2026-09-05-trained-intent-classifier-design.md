# A trained intent classifier: Python trains, Go serves

**Date:** 2026-09-05
**Status:** implemented — 2026-09-06, `f2fd5ab`–`46429e4`

Landed close to the design below, with three knowing deviations. The exported
weight table was pruned to 20,000 buckets at five decimal places rather than
the 40,000 at six this document first proposed, because the repository's
`check-added-large-files` hook caps a commit at 2 MB. The abstention threshold
is a hardcoded floor rather than the purely calibrated value described under
*Training it well* — the reason is written out in that section. And the
evaluation module is `evaluate.py`, not `eval.py`, because `eval` shadows a
builtin.

Python enters the repo as a training language and nothing else. Go stays the
whole backend. The seven conversational intents are unchanged, every call site
is unchanged, and every existing test still has to pass — what changes is that
the answer comes from weights fitted to data instead of seven regexes written
by hand.

## Problem

[`backend/classifier/classifier.go`](../../../backend/classifier/classifier.go)
sorts a message into one of seven intents with an ordered list of regular
expressions, first match wins. It works, and the comments around it are a
patient record of why each pattern is shaped the way it is: the acknowledgement
tail is an explicit vocabulary of politeness words rather than `.*` because a
loose tail swallowed "thanks, now open Safari" and lost the command inside it;
the farewell rule is anchored end to end because searched anywhere it answered
"take care of the folder first" with a cheery sign-off; "help me with" was
removed from the capabilities rule because a real problem got a feature list
back.

Every one of those comments is a bug that reached a user. That is the actual
problem with the approach, and it does not go away by writing more careful
regexes:

1. **Every gap is found in production.** The pattern set has no notion of what
   it does not cover. A phrasing nobody thought of falls to `GeneralChat`
   silently — which is the safe direction, but it means "hey how you doing"
   was answered with a bare hello until somebody noticed and added a rule
   ahead of the greeting one.
2. **Ordering is load-bearing and invisible.** `TestOrderingIsLoadBearing`
   exists because four messages match two rules each and the list order is the
   only thing deciding between them. Adding a rule means reasoning about its
   position against every rule already there.
3. **There is no way to ask how good it is.** No dataset, no score, no
   confusion matrix. "Is the classifier better than it was last month" has no
   answer, so the regexes only ever grow.

A trained model does not make the problem disappear — it relocates it into a
dataset and a metric, both of which can be inspected, diffed and regressed
against in CI. That relocation is the point of this work.

## What must not change

The classifier is not a leaf. `Classify` has three call sites and one of them
is load-bearing in a way that is easy to miss.

**[`conversation.go:58`](../../../backend/worker/conversation.go)** picks the
system prompt from the intent, and gates two further behaviours on
`intent == GeneralChat`: transcript replay (`RenderTurns`) and RAG retrieval.

**[`segment.go:139`](../../../backend/worker/segment.go) →
[`routing.go:91`](../../../backend/worker/routing.go)** is the sharp one.
`worthAskingAboutAutomation` returns `false` — suppressing the model call that
would route a message to automation — whenever `intent != GeneralChat`:

```go
if intent != classifier.GeneralChat {
    return false
}
```

The comment above it says so plainly: "anything the deterministic classifier
already recognises — greetings, thanks, farewells, 'who are you' — never
reaches here."

So the two error directions are not symmetric.

- **Missing a specific intent** (returning `GeneralChat` for a real greeting)
  costs a slightly less targeted prompt. The message still gets answered.
- **Inventing a specific intent** (returning `Greeting` for a desktop chore)
  costs the user their automation. The message is answered as chat and the
  task is never done.

The regex classifier is safe against the second failure by construction: it
falls through to `GeneralChat` when nothing matches. A trained model returns
seven scores for every input and has no natural fallthrough. **It must be
given one.** Below a confidence threshold, the model abstains to `GeneralChat`.
This is the single most important line in the design and it is what preserves
the existing behaviour rather than merely approximating it.

The rest of the contract:

- `func Classify(message string) Intent` — signature unchanged.
- `Intent` enum, its seven values, their iota order and `String()` spellings —
  unchanged. `conversation.go` keys a map on them and the protocol logs them.
- Deterministic. Same input, same output, every run, every platform. No
  randomness at inference, no map iteration order in the hot path.
- No new Go dependency, no cgo, no network call, no file read at runtime.
  Cross-compiles to darwin/linux/windows exactly as today.
- [`classifier_test.go`](../../../backend/classifier/classifier_test.go) is
  not edited. Those five tests encode real bugs; they are the acceptance
  criteria, not an obstacle.

## Architecture

```
python/                          training only — never shipped, never installed by a user
  pyproject.toml
  aether_train/
    labels.py                    the seven intents; single source of truth
    features.py                  normalisation + hashed n-grams  ← mirrored in Go
    generate.py                  builds the dataset from templates and augmentation
    train.py                     fit, evaluate, export
    eval.py                      gold report, confusion matrix, regex baseline
    export.py                    writes model.json and the parity fixture
  data/
    train.csv                    generated, checked in, diffable
    gold.csv                     held out, never trained on
  tests/

backend/classifier/
  classifier.go                  Classify() — signature unchanged
  features.go                    exact mirror of python/aether_train/features.py
  model.go                       forward pass; stdlib math only
  model.json                     go:embed'd weights
  testdata/parity.json           emitted by Python, asserted by Go
  classifier_test.go             UNCHANGED
  parity_test.go                 new
  model_test.go                  new — abstain threshold, determinism, empty input
```

Python writes two files into the Go tree and reads none. That is the entire
interface between the two languages: `model.json` and `testdata/parity.json`.
There is no runtime coupling, no IPC, no shared process. A user who never
installs Python gets the same binary.

## The model

Multinomial logistic regression over hashed n-grams.

Normalise, extract character 3-to-5-grams and word 1-to-2-grams, hash each
with FNV-1a into `2^18` buckets, L2-normalise, then one sparse matrix-vector
product against a `7 × 2^18` weight matrix and a softmax. In Go that is a loop
over nonzero features accumulating into seven accumulators — around forty lines
of `math` and `hash/fnv`.

Two alternatives were considered and rejected:

- **A small transformer** (DistilBERT-class, fine-tuned) would be the accuracy
  ceiling, but running it in Go needs ONNX Runtime — a native `.dylib`/`.dll`/`.so`
  per platform, cgo, and a CI matrix that currently compiles cgo only for the
  macOS accessibility layer. The repository's stated promise is "nothing is
  downloaded and nothing is compiled". A 90 MB native dependency for a
  seven-way classification of short strings is not a trade worth making.
- **A one-hidden-layer MLP** costs about fifteen more lines of Go and can
  capture feature interactions linear weights cannot. It is the upgrade path,
  not the starting point: with a few thousand examples over sparse hashed
  n-grams the linear model is competitive, it fits in seconds so the
  data-iteration loop stays tight, and — the deciding factor — you can print
  the top-weighted n-grams per class. When a regression lands, "why did it say
  that" has an answer. This is recorded as a `ponytail:` comment in `model.go`
  naming the ceiling and the upgrade.

**Quality comes from the dataset and the evaluation, not the architecture.**
The effort budget goes there.

### Feature parity is the primary risk

If the Python featuriser and the Go featuriser disagree by one bucket, nothing
crashes. The model simply returns wrong answers, plausibly, forever. This is
the failure mode most likely to actually happen and least likely to be noticed.

Three mitigations, all mandatory:

1. **FNV-1a 32-bit.** Go has it in `hash/fnv`; in Python it is four lines. A
   named, fixed, trivially reimplementable hash — not Python's `hash()`, which
   is salted per process, and not a library's, which is a version dependency.
2. **One written normalisation spec**, implemented twice from the same
   sentence: lowercase via simple ASCII folding, collapse whitespace runs,
   strip nothing else. Unicode case folding differs subtly between the two
   languages, so it is avoided rather than matched.
3. **A parity test.** `export.py` emits `testdata/parity.json`: a few hundred
   deliberately awful strings — empty, whitespace only, emoji, combining
   characters, `heyyyyyy`, mixed scripts, a 10 kB paragraph — each mapped to
   its sorted nonzero `{index: value}`. `parity_test.go` recomputes them in Go
   and asserts exact agreement on indices and float equality within `1e-6`. CI
   fails on drift.

## Training it well

The dataset is generated, not scraped, because there is no logged user data to
draw on and inventing one from a public corpus would import label definitions
that do not match Aether's. `generate.py` is checked in and its output is
checked in, so both the rules and the rows are reviewable in a diff.

**Composition, roughly 8–10k rows.** Per intent: templates crossed with slot
fillers, then augmented — repeated letters (`heyyy`), transposition and
adjacent-key typos, casing variants, punctuation present and absent,
contractions expanded and not, and leading and trailing filler.

**Hard negatives are the entire game.** Every comment in `classifier.go` that
memorialises a bug becomes a generator family producing near-misses labelled
*against* the intent they superficially resemble:

| Family | Example | Correct label |
|---|---|---|
| Command behind politeness | `thanks, now open Safari` | not `Acknowledgement` |
| Farewell verb, not a farewell | `take care of the folder first` | not `Farewell` |
| Farewell as subject matter | `how do you say goodbye in French` | not `Farewell` |
| Help request, not a capability question | `help me with this error message` | not `Capabilities` |
| Greeting plus wellbeing | `hey how you doing` | `Wellbeing`, not `Greeting` |
| Identity as subject matter | `what is the name of this file` | not `Identity` |

Class balance is deliberately skewed toward `GeneralChat`, matching both the
real distribution and the asymmetric error cost established above.

**The gold set** is every case asserted in `classifier_test.go`, plus
adversarial siblings of each. It is held out completely — `generate.py` never
emits into it and `train.py` never reads it. The target is 100%. A model that
fails one of them does not ship, because each one is a bug a user already hit.

**Metrics.** Macro-F1 as the headline (the classes are imbalanced and
`GeneralChat` would otherwise hide everything), per-class precision and recall,
and a printed confusion matrix. Precision on the six specific intents matters
more than recall, for the routing reason above, and the report says so.

**A baseline gate.** `eval.py` scores the current regex rules on the same gold
and validation sets and prints both side by side. If the model does not beat
the regexes, it does not ship. Shipping a trained model that is merely
*different* from what it replaces is the outcome worth guarding against.

**Threshold calibration.** The abstain threshold sweeps the validation set for
the smallest value at which `GeneralChat` recall is at least the regex
baseline's — but the validation split is sliced from the same augmented rows
the model fits on, so most of it has a near-duplicate sibling in the fit set
and the sweep routinely bottoms out at 0.0, showing no genuine
out-of-distribution uncertainty. `train.py` floors the result at a hardcoded
`MIN_THRESHOLD` (0.65) as a stand-in for that missing signal, chosen because
real short messages cluster at 0.50–0.60 confidence and a lower floor would
sit inside that band rather than above it. The floored value is written into
`model.json` rather than hardcoded in Go, so retraining can still move it up
and the Go side does not need editing; moving it down requires touching
`MIN_THRESHOLD` deliberately.

## Build and CI

Training is a deliberate local act — `python -m aether_train.train` — that
produces a reviewable diff in `model.json` and `testdata/parity.json`. CI never
trains. It gains one cheap job:

- Python: install, run the featuriser unit tests, run `eval.py` against the
  checked-in `model.json` and assert the gold set is at 100% and macro-F1 is
  above the recorded floor.

The Go jobs are unchanged in shape and gain the parity and model tests for
free. `model.json` is committed, not generated at build time; `go build` on a
clean checkout works with no Python present.

## Testing

**Go.** `classifier_test.go` unchanged and passing. `parity_test.go` asserting
featuriser agreement. `model_test.go` covering the abstain threshold (a
deliberately ambiguous input returns `GeneralChat`), determinism (same input a
thousand times, same answer), empty and whitespace input, and a very long input.

**Python.** Featuriser unit tests including the normalisation edge cases,
a test that `generate.py` is deterministic under a fixed seed, and a test that
gold and train sets do not intersect.

## Explicitly out of scope

No ONNX, no Python sidecar process, no new Go dependency, no cgo, no GPU, no
model downloaded at runtime. The other deterministic packages — `safety`,
`msgintent`, `claims`, `relevance`, `similar` — are untouched; `safety` in
particular gates messages that get *delivered* under the user's name and
deserves its own design if it is ever to be learned rather than written.
Frontend, protocol and the four-path router are unchanged.

## Decisions taken

- **Abstain to `GeneralChat` below a confidence threshold**, rather than always
  taking the argmax. Preserves the regex classifier's structural safety against
  the one error direction that costs the user their automation.
- **Linear model over an MLP or a transformer**, because inspectability and a
  fast data-iteration loop are worth more here than the last point of accuracy,
  and because the repository's install story forbids a native runtime.
- **A generated, checked-in dataset** over an LLM-generated or public one, so
  the labelling rules live in reviewable code and the rows live in a diff.
- **The existing Go tests become the gold set** rather than being rewritten to
  suit the model. They encode bugs that reached users; the model adapts to
  them, not the reverse.
- **The threshold ships in `model.json`**, not in Go source, so retraining is a
  data change rather than a code change.
