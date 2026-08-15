# Post-condition verification in the vision loop

**Date:** 2026-08-02
**Status:** implemented

Landed as designed. `expect` / `prev_met` ride the `decide_next_action`
envelope (`hf_thinker.py`), the two budgets live in `_run_interaction_loop`
(`worker.py`), `VISION_MISFIRE_LIMIT` is in `constants.py`, and `_perform`
appends `[expected: …]` to the history line. Four tests in
`tests/test_vision_loop.py` cover the budget, its reset, the additive-when-
absent contract, and the expectation reaching the next prompt.

## Problem

`_run_interaction_loop` can detect that an action changed *nothing*. It cannot
detect that an action changed the *wrong thing*.

The stall detector at `aether/worker.py:1061-1075` fingerprints the screen as
`(frontmost_app, tuple_of_element_labels)` and counts consecutive identical
frames. Four in a row ends the run. This catches a dead control being clicked
forever.

It is structurally blind to the more common failure. A click on the wrong
button *does* change the screen, so the fingerprint differs, `stalled` resets
to zero, and the loop proceeds down a wrong branch with full confidence. The
only thing that ends such a run is exhausting `MAX_VISION_STEPS = 40` — forty
cloud round-trips on the slowest path in the system, ending in a message that
reports the last action rather than the point where it went wrong.

## What already exists

Recorded because a previous review of this codebase misjudged it from
filenames alone, and the reader of this document should not repeat that.

| Capability | Location | Notes |
| --- | --- | --- |
| Stall detection | `worker.py:1061-1075` | Screen fingerprint, `VISION_STALL_LIMIT = 4` |
| Degradation ladder | `worker.py:1131-1178` | vision → element list → `unstick_interaction` |
| Task decomposition | `hf_thinker.py:235` `plan_task` | Ordered atomic steps; deliberately stops before what it cannot predict |
| State tracking | `worker.py:1035-1106` | 14-step history window, `last_screen`, already-clicked dedup |
| Grounded clicking | `hf_thinker.py:456` | Model picks an element *index*; the AX tree supplies coordinates |
| Kill switch, safety gate, shell approval | `worker.py`, `safety.py` | — |

The tuning comments at `constants.py:357-383` show the step cap moved 10 → 20 →
40 and the fast-match threshold 0.3 → 0.9 in response to observed failures.
Treat the existing constants as measurements, not guesses.

## Design

### Envelope

`decide_next_action` already returns a JSON action dict. It gains two fields:

- **`expect`** (string) — what this action should cause, in plain language.
  Omitted when the model has no specific prediction.
- **`prev_met`** (`true` / `false` / `null`) — whether the *previous* step's
  stated expectation is satisfied by the screen now in front of it. `null` when
  there was no pending expectation.

One field out, one verdict back. **No additional API calls and no additional
latency** — both ride the `decide_next_action` request already being made.

### Loop

`_run_interaction_loop` tracks `pending_expect: str | None` and `misfired: int`
alongside the existing `last_screen` and `stalled`.

```python
pending_expect = None
misfired = 0

for step_num in 1..MAX_VISION_STEPS:
    ...existing kill-switch, settle, AX query, stall check...

    # The unambiguous-label fast path makes no prediction, so it clears any
    # pending expectation rather than leaving it to be judged by a later step.
    if target is not None and not already_clicked:
        history.append(self._click_element(target, goal, step_num))
        pending_expect = None
        continue

    action = self._decide_action(...)
    if action is None:
        emit(...); return          # existing behaviour, unchanged

    # Verdict on the previous step, before this step's outcome is appended.
    if pending_expect is not None:
        verdict = action.get("prev_met")
        if verdict is False:
            misfired += 1
            history[-1] += f"  [expectation not met: {pending_expect}]"
            if misfired >= VISION_MISFIRE_LIMIT:
                emit(...); return
        elif verdict is True:
            misfired = 0

    outcome = self._perform(action, elements, goal, step_num)
    if outcome is None:
        return
    history.append(outcome)
    pending_expect = str(action.get("expect") or "").strip() or None
```

`_perform` appends `  [expected: {expect}]` to the history line it returns, so
the expectation travels into the next prompt as part of the existing history
block. No new prompt section.

### Constants

```python
#: Consecutive steps whose stated expectation the model itself judged unmet
#: before the loop gives up.  Lower than VISION_STALL_LIMIT on purpose: a
#: stalled screen can be a slow-loading app, but an unmet expectation means the
#: model's picture of the desktop is wrong, and three in a row means it is lost.
#: This number is a guess, not a measurement — unlike the constants above it.
VISION_MISFIRE_LIMIT: int = 3
```

### Two budgets, not one

`stalled` and `misfired` count different failures — *nothing happened* versus
*the wrong thing happened* — and are reset independently. Folding them into one
counter would apply a limit tuned for dead controls to a case that legitimately
needs a recovery step or two.

### Degradation

Both fallback paths produce actions with no `expect` and no `prev_met`:

- the text-only branch of `_decide_action` (`worker.py:1161-1178`), which
  synthesises a bare `{"action": "click", "index": ...}`
- the no-model fast path `_click_element` (`worker.py:1265`)

Missing `expect` → `pending_expect` is `None` → no verdict is read and the
counter is untouched. Missing or non-boolean `prev_met` → treated as `null` →
counter untouched. Verification is additive: when it is absent the loop behaves
exactly as it does today. This matches the file's existing convention that every
degraded path keeps working rather than raising.

### Failure message

On exhausting the misfire budget the loop reports the gap rather than the last
action, because the gap is the diagnostic:

> I don't think I'm getting anywhere with '{goal}'. My last {misfired} actions
> didn't do what I expected — most recently I expected {pending_expect}.
> Tell me what to try instead and I'll pick it up from here.

## Testing

`tests/test_vision_loop.py` exists and stubs the inference layer. Add one test:
a stubbed `decide_next_action` returning `prev_met: false` on three consecutive
steps ends the run with the misfire message, and does **not** reach
`MAX_VISION_STEPS`.

One test, matching the existing file's style. No new fixtures.

## Not doing

- **Separate verification call.** Doubles spend and latency on a path already
  running a 120 s timeout. Revisit only if self-judgement proves unreliable.
- **Structured predicate DSL** (`element_appears` / `app_becomes_frontmost`
  checked in Python). Honest and free, but blind to web content and canvases,
  which is where the AX tree is already weakest. The prose expectation covers
  both; add predicates later if the prose verdicts prove noisy.
- **Backtracking / undo.** No general way to reverse a desktop action. The
  model choosing a different next action is the available recovery.
- **Widening the AX tree past the frontmost window** (`accessibility.py:85-91`
  queries `window 1` of the frontmost process). A real limit for cross-app
  tasks, and the natural next project — but verification should land first, so
  the regressions a wider tree introduces are visible when it does.

## Known weakness

The vision model grades its own click. A model confidently wrong about what is
on screen will be confidently wrong about whether its action worked, and this
design does not fix that. What it changes is the failure mode: a wrong branch
now ends in about three steps with a message naming what was expected versus
what appeared, instead of silently consuming forty steps and reporting the last
thing it did.

Every step's prompt also grows by the expectation text. Small against a
screenshot, but the vision path already runs a 2048-token output budget
(`HF_VISION_MAX_OUTPUT_TOKENS`) against a 120 s timeout.

## Tuning knobs

`VISION_MISFIRE_LIMIT` is set from reasoning, not observation. The misfire
messages are the instrument for correcting it: if real runs end at three
misfires on tasks that were recoverable, raise it.
