# Procedural memory — design

**Status:** the store, recording, replay, routing and corrections are built.
Classifier adaptation and the fine-tuning corpus are not. 2026-09-18
**Scope:** Aether getting better at doing things by doing them, and keeping
that when the conversation is gone.

## The problem

Aether remembered two things and neither was a skill.

**Facts** are what the user *said* — "your sister is Priya" — extracted by
package `facts` and keyed so a later statement updates rather than duplicates.
**Turns** are the conversation log, replayed a few at a time into a prompt.

Nothing recorded what Aether *did*. `memory.Remember` had exactly one caller,
in `learnFromTask`, and it stores things the user stated. So a task worked out
once — possibly over several rounds of screenshotting the desktop and asking a
7B model what to click — was worked out again from nothing the next time it was
asked for. And `Clear` wiping the conversation would have taken any of it that
did live in the turns.

## The store

A third table, `processes`, in the same database:

| column | what it is |
|---|---|
| `key` | the request, normalised — case, punctuation and spacing only |
| `variant` | fingerprint of the steps, so two ways of doing one thing coexist |
| `task` | the sentence verbatim, for the log and for a human reading the table |
| `steps` | the action list as JSON, opaque to this package |
| `successes` / `failures` | the whole record of whether this way works |

Three properties, each load-bearing:

**It survives `Clear`.** `Clear` deletes `FROM facts` and `FROM turns` by name.
A third table is untouched by construction rather than by anyone remembering to
be careful. Erasing the conversation is not meant to erase the skill — that was
the requirement, and this is the line of SQL that satisfies it.

**Nothing is ever deleted.** A process that stops working is not removed, it is
*outscored*. Every run files success or failure against the exact variant that
ran, so a recipe an app update broke sinks below the one that replaced it with
the knowledge still on disk. If the app ever changes back, the old variant is
still there and rises again. There is no `ForgetProcess`, on purpose.

**Variants compete.** Keying on the request alone would make each new way of
doing something overwrite the last, which is forgetting under another name.
`UNIQUE (key, variant)` is what lets the store hold "this used to work" and
"this works now" at the same time.

### Scoring

`Confidence` is Laplace-smoothed: `(successes + 1) / (attempts + 2)`. One
success is 0.67, not certainty; one failure is 0.33, not zero. A process earns
confidence over several runs, which is the difference between *this worked
once* and *this works*.

Recall scores `similarity × confidence` across the table and returns the best
above a similarity floor of 0.62, measured with the existing `similar.Ratio`.

A losing variant is still returned when it is the only one. Refusing to offer
anything under 50% would mean a process that failed twice could never be tried,
and so could never recover — a trap that looks like caution and is actually a
one-way door. Recall is a suggestion; acting on it is the caller's decision.

## What gets recorded

An `episode`, in the worker: the actions that actually ran, in order, plus
whether the task failed.

The failure flag is *observed*, not declared. `SetEmit` wraps the emit function
and marks the episode whenever an `error` event goes out. Asking each path that
can end a task badly to report itself would have missed the panic handler in
`run`, which is precisely the path nobody would remember.

Two things are deliberately excluded:

- **`reasoning`** — a sentence a model wrote about one moment on one screen.
  Useful in the log, misleading in a recipe replayed next week, and keeping it
  would make two identical runs fingerprint as different processes.
- **`done` and `wait` from the vision loop** — they describe the loop's own
  state, not a change to the desktop. Replaying them would teach Aether to
  pause and then announce success without having done anything.

## Where it is used

Two places, both gated on the same bar: confidence ≥ 0.6 with at least two runs
behind it. That is two clean successes, or three against one failure.

**Replay**, in `runAutomation`, between the deterministic planner and the
vision loop. The planner stays first because it is free and exact for sentences
it genuinely understands. The loop is several model calls and a screenshot per
step, and that is the cost this removes. A replay that fails falls through to
planning from scratch and has already recorded its own failure, so a broken
recipe costs one wasted attempt, once, and then stops being chosen.

**Routing**, in `routeSegment`, ahead of the classifier. A request Aether has
carried out successfully twice is something it *does*, whatever a general model
of sentence shapes thinks. This was found by testing rather than designed: a
seeded process was unreachable because the classifier sent the phrasing to
conversation, and answering a request to do something with a sentence about
doing it is the most annoying way to be wrong.

The asymmetry in the trust bar is intentional. Below it Aether still *knows* the
process — it is on disk and recall still offers it — it just will not act on it
unprompted. Being slow is an annoyance; doing the wrong thing to someone's
desktop is not.

## Corrections

Outcomes miss the case that matters most: the task that *finished* and was
still wrong. Aether clicked something, reported success, and the user watched
it do the wrong thing. Nothing in the exit status knows that.

`backend/correction` is the grammar for them saying so — a regex, not a model
call, because a complaint has to be recognised before anything else looks at
the sentence and a second guess in front of an unambiguous instruction is worse
than none.

**It needed no protocol change and no new UI.** A correction is just something
you type in the bar. That fell out of putting the check in `routeSegment` ahead
of everything else, including the messaging skill — "no, use Mail instead"
opens with a complaint and names an app, and routing it as a request to send
mail would act on the complaint rather than learn from it.

Three things happen, for different reasons:

1. **The variant is demoted.** `Demote(id)` rather than `RecordProcess`,
   because the caller knows *which* way was wrong and does not have the steps
   to hand. This is the only path by which the user's judgement reaches the
   score.
2. **Guidance is filed against the request, not the variant.** The note is
   about what the *right* answer looks like, and the variant it was said about
   is the one never going to be used again. Attaching it there would file the
   lesson with the mistake. Duplicates collapse — being told twice is emphasis
   — and at most three are carried, because a model handed nine contradictory
   instructions about one button follows none of them.
3. **With guidance, the task runs again.** Without it there is nothing new to
   go on and a retry would repeat itself, so it is acknowledged and left there.

Guidance reaches the model by being appended to the *goal string* rather than
threaded through every prompt-building call. The episode still records the
original task, so a note never fragments the key a process is learned under.

### Precision over recall

The two directions cost very differently. A missed correction is one lost
lesson and the user can say it again. A false positive demotes a process that
works and files nonsense against it, so Aether gets *worse* at something it had
right. Every pattern is anchored at the start of the sentence and requires an
explicit negation.

The guard that makes it safe to put ahead of everything is not in the grammar
at all: `lastRun` is in memory and per session, so with nothing just finished
"no" is only a word and routes like any other message. A restart clears it.

## Not built

1. **Classifier adaptation.** `backend/classifier` is a trained logistic
   regression with an exported `model.json` and a Python pipeline in `python/`.
   Corrections are now labelled examples, and stored; an online SGD step would
   make routing fit this user's phrasing. The featuriser is implemented twice
   (Go and Python) and must stay in step — see `aether-train`.
2. **A fine-tuning corpus.** `AllProcesses` exists partly for this: task,
   steps and outcome is exactly the shape a LoRA run wants. Note honestly that
   Ollama has no online fine-tuning path, so this means an offline training
   loop and re-importing models. The corpus export is cheap and useful on its
   own; the training loop is a separate project.

## Privacy

Procedural memory records what the user does on their machine — app names, UI
targets, and any text a step typed. It is local, in the same SQLite file as the
rest, and never leaves the device. But it is a new surface, and `Clear` does not
touch it *by design*, so a user who clears their history still has this. That
is the requirement and it is also a thing they should be able to see. A view of
`AllProcesses` in the Devices panel, with the ability to forget one, is the
obvious next piece of UI — and the one place where "never forget" should yield
to the person whose machine it is.
