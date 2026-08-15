# Episodic memory and the history view

**Date:** 2026-08-08
**Status:** designed, not implemented

## Problem

Aether forgets what it did. A task is submitted, steps run, something stalls,
and the only trace left is a sentence in the conversation log. Three
consequences, in the order the user notices them:

1. **A stalled task is unrecoverable.** The vision loop already detects that it
   is stuck and says so — "I'm stuck on 'play a hindi song'. My last 4 actions
   changed nothing on screen." That message is the end of the road. The plan
   that got two-thirds of the way there is gone, and the only way forward is to
   retype the whole sentence and re-run every step that already succeeded.
2. **Nothing is learned.** The same task, phrased the same way, is planned from
   scratch every time, at the same cost and with the same chance of failing the
   same way.
3. **There is no history.** No way to see what was asked, what ran, or what
   happened.

The user's framing was "teach it to break complex tasks into simple processes
and solve them step by step, without hallucinating" plus "a memory system where
Aether remembers everything and learns from it, but does not deviate from the
truth". Most of the decomposition half already exists (below). The memory half
does not.

## What already exists

Recorded because the request substantially overlaps code that is already here,
and a reader who assumes otherwise will build a second copy of it.

| Capability | Location | Notes |
| --- | --- | --- |
| Generic task decomposition | `hf/hf.go:210` `PlanTask` | Already model-driven and *not* limited to hardcoded tasks. Emits ordered atomic steps. |
| Anti-hallucination rules | `hf/hf.go:238-262` | "Click only elements listed above… Never invent a coordinate." "Stop at the first step whose result you cannot predict." |
| Deterministic planner | `planner/planner.go` | Regex-first, defers anything it cannot parse to the vision loop rather than guessing. |
| Durable facts | `memory/memory.go` `facts` table | `Remember` / `Forget` / `Recall` / `RenderRecall`, keyed and deduped. |
| Conversation log | `memory/memory.go` `turns` table | `AddTurn` / `RecentTurns` / `RenderTurns`, replayed under a token budget. |
| Fact extraction | `facts/facts.go` `Extract` | Pulls durable facts out of what the user says. |
| Stall and misfire detection | `worker/vision.go:80-155` | Two budgets; both already end a run with a description of where it got to. |
| String similarity | `similar/similar.go` `Ratio` | A real port of difflib's `SequenceMatcher.ratio()`. |
| Store-level clearing | `memory/memory.go:321` `Clear(facts, turns bool)` | Already scoped per table. No UI reaches it. |

**The one real decomposition gap** is not the planner's quality. It is
`worker/automation.go:37`: `PlanTask` is only consulted when the deterministic
planner produced *nothing at all*. A task that partly parses — the common case —
skips the model planner entirely and hands its remainder to the vision loop.
That is out of scope here and is tracked separately.

## Design

### 1. The `episodes` table

A third table in `memory.db`, beside `facts` and `turns`.

```sql
CREATE TABLE IF NOT EXISTS episodes (
    id          INTEGER PRIMARY KEY AUTOINCREMENT,
    task        TEXT    NOT NULL,
    kind        TEXT    NOT NULL,              -- 'automation' | 'conversation'
    status      TEXT    NOT NULL,              -- see below
    plan        TEXT    NOT NULL DEFAULT '',   -- JSON array of steps
    done_steps  INTEGER NOT NULL DEFAULT 0,
    goal        TEXT    NOT NULL DEFAULT '',   -- leftover interactive goal
    summary     TEXT    NOT NULL DEFAULT '',
    resumed_from INTEGER,                      -- the episode this continues
    created_at  REAL    NOT NULL,
    updated_at  REAL    NOT NULL
);
CREATE INDEX IF NOT EXISTS idx_episodes_created ON episodes (created_at DESC);
```

`resumed_from` is null for a first attempt and carries the original's id for a
resumed one, which is what lets the history view group the attempts at a task
instead of showing them as unrelated rows.

Separate from `turns` on purpose. Turns are a rolling chat log replayed into
prompts under a token budget; episodes are structured records with a status, a
plan and a resume point. Different lifetimes, different queries, and folding
them together would put JSON plans into the block that gets replayed to the
model on every conversational turn.

`status` is one of:

| status | meaning | reachable by `continue` |
| --- | --- | --- |
| `running` | in flight | no |
| `completed` | finished, nothing left | no |
| `stalled` | the loop gave up with work remaining | **yes** |
| `failed` | a step failed, or the model was unreachable | **yes** |
| `cancelled` | Escape, or the kill switch | **yes** |

A `running` episode found at startup was interrupted by a crash or a quit. It is
marked `failed` on open rather than left to sit as a permanently running task.

### 2. Recording

The worker owns the lifecycle:

- `handleTask` opens the episode as `running`, with `kind` set by the routing
  decision it has already made.
- `executeSteps` writes the plan once and bumps `done_steps` as each action
  lands. It already knows which step failed — that is the existing check that
  stops a blind plan firing into the wrong window.
- The terminal points close it: `Response` → `completed`, `Errorf` → `failed`,
  the kill switch and Escape → `cancelled`.
- The vision loop's two existing give-up paths — stall budget and misfire budget
  — close it as `stalled`, carrying the goal it was still working on.

Conversation episodes record `task`, `summary` and a status; they have no plan.

### 3. Learning: replayed plans, never invented ones

Before `PlanTask` runs, the store is asked for the most similar **completed**
automation episode, scored with `similar.Ratio` over the task text. Above a
threshold, its recorded steps are rendered into the prompt verbatim:

```text
A TASK LIKE THIS SUCCEEDED BEFORE (2026-08-06)
  "open safari search youtube"
    1. launch safari
    2. open_url https://www.google.com/search?q=youtube
  Use this only where it genuinely applies to the task above.
```

Four constraints keep it honest, and all four matter:

1. **Completed episodes only.** A plan that stalled is not evidence of anything.
2. **Verbatim steps.** Rendered from the stored JSON, never re-described by a
   model. The block can only contain actions that actually ran on this machine.
3. **One example.** The vision path is already tight against Groq's 8000
   tokens-per-minute ceiling; a second example buys little and costs a lot.
4. **A conservative threshold.** Starting at `0.75`, tunable in `config`.

This is the one place the design can make Aether *confidently* wrong — a stale
plan copied onto a task that only looks similar. The threshold is the control,
and it is deliberately set high enough to fire rarely at first.

### 4. Continue

`continue <id>` rebuilds the remainder rather than the whole task:

- steps `plan[done_steps:]`, in order, and
- the recorded `goal` for the vision loop.

Completed steps are never re-run — re-opening apps that are already open is the
specific waste that makes "just retype it" unattractive today. The resumed run
opens a **new** episode that references the original, so history shows both
attempts rather than mutating the record of what happened.

A conversation episode has no plan and no `done_steps`, so continuing one simply
re-submits its task with the recorded exchange already in context. It is the
same code path with an empty remainder, not a special case.

Continue changes nothing about safety. Shell steps and outgoing messages still
go through the existing `confirm_request` handshake; a resumed plan cannot skip
a confirmation the first run would have asked for.

### 5. Protocol

Four commands and two events, following the existing flat-object shape.

| Command | Payload | Reply |
| --- | --- | --- |
| `history` | `limit` | `history` event |
| `episode` | `id` | `episode` event |
| `continue` | `id` | the normal `busy`/`status_update`/… run |
| `clear_history` | — | `confirm_request`, then `response` |

| Event | Payload |
| --- | --- |
| `history` | `episodes`: array of `{id, task, kind, status, steps, done, at}` |
| `episode` | `episode`: one record including its rendered steps |

`Event` gains two `omitempty` fields. The struct comment already explains why it
is one struct rather than one per event; that reasoning holds.

### 6. The history view

App mode gains a tab strip. `SkillsGrid` becomes one of two views:

```text
┌─ Aether ────────────────────────────────────┐
│  Skills │ History                  [clear]  │
├─────────────────────────────────────────────┤
│ ✓ open safari search youtube            2m  │
│   3 steps · completed                       │
│ ⚠ open safari search youtube and play …  5m │
│   3 steps · stalled on step 3               │
│                            [view]  [▶]      │
└─────────────────────────────────────────────┘
```

No new window shape and no third mode: the panel, its chrome and the morph
animation are reused as they are. A row expands in place to show its recorded
steps; `▶` is offered only for the three resumable statuses.

### 7. Clear

Episodes and the conversation log. **Durable facts are kept** — the point of
clearing history is to drop what was done, not who the user is. Routed through
the same `confirm_request` handshake that gates sending a message, because
history is not recoverable.

`Clear(facts, turns bool)` gains an `episodes` parameter. Its existing callers
are updated rather than a second clearing path being added.

## Testing

| Area | What is pinned |
| --- | --- |
| `memory` | Episode round-trip; status transitions; `done_steps` advancing; a `running` episode becoming `failed` on open; clear removing episodes and turns while leaving facts. |
| `memory` | `SimilarCompleted` returns only `completed` episodes, and nothing below the threshold. |
| `worker` | An episode opens on submit and closes with the right status on each terminal path — completed, failed, cancelled, stalled. |
| `worker` | Continue runs `plan[done_steps:]` and *not* the steps already done. |
| `worker` | A resumed plan containing a shell step still raises a confirmation. |
| `hf` | The worked-example block is verbatim from stored steps, absent when nothing is similar enough, and never drawn from a non-completed episode. |
| `protocol` | The two new events round-trip; the four commands parse. |
| `frontend` | Tab switch keeps the backend subscription alive; `▶` emits `continue` with the right id; `clear` asks before clearing. |

## What this does not fix

**The vision-loop token ceiling.** Groq serves the only image-capable model on
this account at 8000 tokens per minute, and `sys/screen_darwin.go` sends
screenshots at full resolution, one per step, for up to 40 steps. Three
consecutive live vision calls failed on that limit even with backoff.

Continue and plan replay both *reduce* how often the vision loop is entered —
which is real relief — but neither raises the ceiling. Downscaling the
screenshot before encoding (full resolution retained for OCR coordinates, a
smaller image sent to the model) is the change that would, and it is tracked
separately.

## Decisions taken, with the alternatives rejected

| Decision | Rejected alternative | Why |
| --- | --- | --- |
| Continue resumes from the stall | Re-run the whole task | Re-running completed steps re-opens apps and re-types text; that waste is why retyping is unattractive today. |
| Learn from successes | Learn from failures, or both | A worked example is directly actionable; a list of dead ends costs prompt budget the vision path does not have. |
| History as a tab in app mode | A third window shape | The panel and its morph already exist; a third rectangle means a third entry in the animation and another button on the bar. |
| Clear keeps facts | Clear everything | Dropping what was done should not drop who the user is. A separate, more strongly worded reset can be added if it is ever wanted. |
