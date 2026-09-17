# Aether subagents

Twelve agents, split by **file ownership** rather than by job title. That is the
only split that makes parallelism safe: two agents editing the same file race
and one silently loses its work. Job titles overlap; directories do not.

## The ownership map

Every path in the repo has exactly one writer.

| Agent | Owns (writes) | Model | Lines |
|---|---|---|---|
| `aether-protocol` | `backend/protocol/`, `backend/cmd/` (both `aether/` and `proxy/`), `frontend/src/backend.ts`, `frontend/src-tauri/src/backend.rs` | opus | ~1.5k |
| `aether-brain` | `backend/worker/`, `backend/planner/` | opus | ~3.3k |
| `aether-language` | `backend/msgintent/`, `safety/`, `claims/`, `relevance/`, `similar/` | opus | ~1.7k |
| `aether-train` | `python/`, `backend/classifier/` | sonnet | ~1.4k |
| `aether-models` | `backend/llm/`, `rag/`, `config/`, `bruno/` | sonnet | ~3.1k |
| `aether-os` | `backend/sys/` **except** `client.go`, `dispatch/`, `syscmd/`, `skills/`, `shortcuts/` | opus | ~4.8k |
| `aether-rust` | `rust/`, `proto/`, `backend/sys/client.go` | opus | — |
| `aether-memory` | `backend/memory/`, `facts/` | sonnet | ~1.4k |
| `aether-frontend` | all of `frontend/` **except** `src/backend.ts` and `src-tauri/src/backend.rs` | sonnet | ~1.9k |
| `aether-release` | `.github/`, `.pre-commit-config.yaml`, `run.sh`, `.air/`, `frontend/analysis_options.yaml` | sonnet | — |
| `aether-security` | **nothing — read-only** | opus | — |
| `aether-docs` | `*.md`, `docs/` | sonnet | — |

Five boundaries are drawn deliberately against intuition:

- **`backend/classifier/` belongs to `aether-train`, not `aether-language`.**
  It used to be a hand-written regex grammar and fit the rest of the zone; it
  is now a trained logistic-regression model plus a featuriser that has a
  Python twin in `python/aether_train/features.py`. The two implementations
  are one spec and must change together, which is a training-and-parity
  discipline, not a pattern-matching one — a different job than the other five
  packages in `aether-language`.

- **`frontend/src/backend.ts` and `frontend/src-tauri/src/backend.rs` belong to
  `aether-protocol`, not `aether-frontend`.**
  They are the frontend half of the wire contract. AGENTS.md requires both sides of a
  protocol change to be reviewed in one pass, so both sides get one owner.
- **TypeScript and Rust are one agent, not two.** They are two halves of one
  application, coupled through the window config exactly as Go and TypeScript are coupled through the
  JSON protocol. Splitting them makes every channel change a race.
- **`backend/cmd/proxy/` belongs to `aether-protocol`, not `aether-release`.**
  It spawns the backend and relays the JSON-lines stream, which makes it a third
  consumer of the vocabulary in `protocol.go` alongside `cmd/aether/` and
  `backend.ts`. A command added without it leaves one transport silently
  ignoring what the other two act on. It is also 371 lines of application code,
  and `aether-release` is defined as touching none.
- **`aether-brain` calls `aether-language`; it does not contain it.** The router
  decides what to do with a verdict. The grammars decide how the verdict is
  reached. Folding them together produced a single ~5k-line agent that no longer
  fit in one context, and — worse — let routing bugs be "fixed" by loosening a
  precision-tuned regex from the calling side.

- **`backend/sys/client.go` belongs to `aether-rust`, not `aether-os`.** It is
  the Go half of the gRPC seam to `aether-sys` — the sidecar's supervision,
  transport and wire types — and changes in lockstep with `rust/` and
  `proto/aether_sys.proto`, not with the cgo/AppleScript surface the rest of
  `backend/sys/` belongs to.

`backend/claims/` does not exist yet and is assigned in advance, to
`aether-language`. That is the point: an unowned path a task is about to create
is how two agents end up writing the same package from two different prompts.
**If a task needs a file outside every zone above, assign an owner before
starting.**

## Model policy

Each agent pins its own model, so the model you are driving from does not decide
how much thought its specialists get. Orchestrating from Sonnet to keep the
session cheap leaves `aether-security` and `aether-protocol` on Opus, which is
the whole point of pinning.

The split is by **cost of being wrong**, not by difficulty:

| Model | Agents | Why |
|---|---|---|
| opus | `security`, `protocol`, `os`, `rust`, `brain`, `language` | Every failure here is silent. A missed vulnerability, a half-updated wire contract, a bad `CGEvent` path, a divergence between `fold.rs` and Go's `Fold`, a routing regression, a loosened safety gate — none of them fail loudly, so none of them prompt a second look. |
| sonnet | `models`, `memory`, `frontend`, `release`, `docs`, `train` | Bounded surfaces with fast, loud feedback — `npm test`, a red CI run, a visibly wrong reply, `aether_train.check` failing. A mistake announces itself. |

`aether-security` is Opus despite writing nothing at all. It is the one agent
whose *omissions* are the failure mode, and an omission leaves no diff to
review.

Override per invocation with the Agent tool's `model` parameter when a task
inverts the usual stakes — a trivial `os` tweak, or a `frontend` change that
touches the focus rules.

## Seams that cross an ownership line

These couplings do not follow the directory split. Whoever touches one must
check the other side in the same pass, or hand it off explicitly.

| Seam | Lives with | Guards / is consumed by |
|---|---|---|
| `shellSafe` allowlist | `aether-brain` (`planner/planner.go`) | `aether-os` (`dispatch/shell*.go` execution) |
| `classifier.Intent` values | `aether-train` | `aether-models` — `config/prompts.go` has one prompt per intent; an unmapped intent silently falls back to `PromptGeneralChat` |
| `features.py` / `features.go` | `aether-train` | itself, both halves — one spec implemented twice; a one-bucket disagreement silently mispredicts rather than crashing |
| `claims.Detect` triggering | `aether-language` | `aether-brain` — `conversation.go`'s retrieval gate reads it |
| `relevance` scoring | `aether-language` | `aether-os` — `shortcuts/` and `syscmd/` both rank through it |
| Skill card prefill verbs | `aether-frontend` (`skills.ts`) | `aether-language` (`msgintent.go`), `aether-brain` (`planner.go` regexes) |
| `aether/window` channel | `aether-frontend` (both halves) | — self-contained, which is why they are one agent |
| `fold.rs` / Go's `Fold` | `aether-rust` (`rust/aether-sys/src/fold.rs`, `backend/sys/client.go`) | itself, both halves — one name-folding spec implemented twice, pinned by `fold.json`; regenerate the fixture in the same commit as either side |

The prefill one is the easiest to break silently: a card whose verb the planner
no longer matches still renders perfectly and just stops working.

## Running them in parallel

Safe in parallel — disjoint files:

- `aether-brain` + `aether-language` + `aether-frontend` + `aether-os` (the
  common feature fan-out)
- `aether-train` + every other agent, **except** while `features.go` or
  `features.py` is changing — see below
- `aether-memory` + anything
- `aether-security` + anything (it never writes)
- `aether-rust` + anything **except** `aether-os`, since both can touch
  `backend/sys/` — coordinate before either lands

**Not** safe in parallel:

- `aether-protocol` with `aether-brain` or `aether-frontend` — a protocol change
  reaches into both. Run protocol **first**, alone, then fan out against the
  settled contract.
- `aether-train` alone whenever the featuriser changes — `features.go` and
  `features.py` are one spec in two languages, and `parity.json` has to be
  regenerated against the settled pair before anyone else touches
  `backend/classifier/`.
- `aether-train` with `aether-models` when a `classifier.Intent` is added or
  renamed — the intent and its prompt must land together.
- `aether-docs` with anything — docs written against in-flight code document a
  version that never shipped. Run it **last**.

The usual order for a feature spanning the whole stack:

```
aether-protocol  (alone, if the wire changes)
        ↓
aether-brain ‖ aether-language ‖ aether-train ‖ aether-os ‖ aether-frontend   (parallel)
        ↓
aether-security  →  aether-release  →  aether-docs
```

Security runs before release because audit findings change what gets tested.

## Prompting one

Each agent starts with **zero conversation context**. A prompt must carry the
goal, the files to look at, the contract or constraints, and what to return.
"Fix the planner" fails. "In `backend/planner/planner.go`, `reWebSearch` does not
match `search for X`; make it, keep `reSearch` from double-matching, return the
new regex and its test" works.

**Include the graphify instruction in any prompt involving code exploration.**
`CLAUDE.md` requires `graphify query "<question>"` before raw file reads, and a
subagent cannot see that rule unless the prompt carries it. Without it the agent
greps its way through the repo and burns its context before it starts.

Their reports are not shown to the user automatically — relay what matters. And
treat a report as a claim: if it says tests pass, the output should be in the
report. If it is not there, run the tests yourself before repeating it.
