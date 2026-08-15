# Continuous perception, complexity-aware planning, and correction

**Date:** 2026-08-11
**Status:** implemented — 2026-08-11, `db3f4fb`–`78aa46d`

Landed close to the design below, with five knowing deviations and four
pre-existing bugs this work surfaced along the way — both recorded in their
own sections after *Decisions taken*, so the design narrative above stays
readable as what was intended rather than being interrupted by what actually
happened.

## Problem

Aether is competent and incurious. It does what it is told, at one level of
effort, and never says a word about whether the thing it was told is sensible or
achievable. Three symptoms, in the order a user meets them:

1. **Every task costs the same.** "open safari" and "download last quarter's
   report from Drive and file it" take the same route at the same effort. The
   second one silently escalates to the vision loop and starts clicking, and the
   first the user hears about it is a status line four steps in.
2. **Nothing is ever refused honestly.** A task Aether cannot finish is attempted
   until a budget runs out, and then reported as a stall. "I can do the first
   three steps but the fourth needs a login I will not drive" is a sentence it
   has no way to say.
3. **Being wrong costs the user nothing.** Aether corrects a false claim only
   when live search evidence happens to contradict it, and search is opt-in
   behind three literal phrases. Ask a question built on a false premise in the
   ordinary way and the premise is answered as stated.

Underneath all three sits a perception problem. The interaction loop sees one
still frame per step and infers change by diffing two frames a second apart,
which cannot tell a dead control from an app that was mid-transition.

The user's framing was "make it intelligent and friendly — if the user is wrong
it should correct the user, provide true information, understand the complexity
of automation tasks and perform accordingly with a plan", plus live screen
recording during automation with the video deleted afterwards and structured
logs kept instead.

## What already exists

Recorded because the request substantially overlaps code that is already here,
and a reader who assumes otherwise will build a second copy of it.

| Capability | Location | Notes |
| --- | --- | --- |
| Evidence beats user assertion | `worker/conversation.go:317` | *"If anything the user has told you contradicts this evidence, go with the evidence and say plainly that the two disagree. The user asserting something does not make it true."* Fires only on the grounded path. |
| Honest uncertainty when ungrounded | `worker/conversation.go:295-299` | Already instructs the model to state plainly that an answer is unverified. |
| Model task decomposition | `hf/hf.go:210` `PlanTask` | Ordered atomic steps, screen-aware, with anti-hallucination rules. |
| Stop-when-unsure | `hf/hf.go` `PlanTask` prompt | *"Stop at the first step whose result you cannot predict."* |
| `done` as the only completion signal | `worker/automation.go:134` `claimsDone` | A plan that runs out is explicitly not a plan that finished. |
| Post-condition verification | `worker/vision.go:138-155` | Each step states an `expect`; the next step judges it via `prev_met`. Two budgets, stall and misfire. |
| Confirmation handshake | `worker/worker.go:269` `askConfirmation` | Blocks the worker, survives the kill switch, already used for shell steps. |
| Scope discipline | `config/prompts.go:108` `ScopeDiscipline` | Prevents the model doing reasonable things nobody asked for. |
| Screen capture, never on disk | `sys/screen_darwin.go:64-114` | ScreenCaptureKit, in memory, explicitly never written to a file. |
| Deterministic-then-model idiom | `classifier`, `msgintent`, `facts`, `worker/routing.go` | Regex gate first, model only past it. Four independent instances; this spec adds a fifth rather than inventing a shape. |
| Episode records for complex runs | `docs/superpowers/specs/2026-08-08-episodic-memory-and-history-design.md` | **Designed, not implemented.** The structured-log half of the request. Out of scope here; see *Seam with the episodic spec*. |

**The request's "record the screen, then delete the video" is already solved by a
stronger guarantee.** `sys/screen_darwin.go:66` is explicit: *"Nothing is written
to disk at any point. A screenshot of somebody's desktop is about as sensitive as
a file gets, and the only reliable way not to leave one lying around is never to
create it."* Writing an encoded video and deleting it on completion is weaker in
exactly the cases that matter — a crash, a cancel, or a kill-switch fire leaves
the file behind. This spec keeps frames in memory and never opens an encoder, so
there is nothing to delete.

## Design

Three phases. D is first because B reads the perception it provides; A is
independent of both and shares only the config and prompt surface.

---

### Phase D — continuous perception

#### D1. The capture cost that is already being paid

`aether_capture_screen` (`sys/screen.m:18`) performs **two** semaphore-joined
asynchronous round trips per call: `getShareableContent`, then
`captureImageWithFilter`. Each carries a 5-second timeout. At `MaxVisionSteps =
40` that is 80 negotiations for one task, and the shareable-content query returns
the same display every time.

A persistent `SCStream` negotiates once per run. Continuous capture is therefore
*cheaper* than the current one-shot path, not an added cost — which is the reason
this phase leads rather than being an optional enhancement.

#### D2. `sys.Recorder`

New files, following the existing platform split (`recorder_darwin.go`,
`recorder_other.go`, `recorder.h`, `recorder.m`):

```go
// StartRecording opens a capture stream for the duration of one task.
func StartRecording() error
// StopRecording closes it and drops every retained frame.
func StopRecording()
// RecentFrames returns the retained frames, newest last. Empty when no
// stream is live.
func RecentFrames() []Screenshot
```

The Objective-C side is an `SCStream` with an `SCStreamOutput` delegate writing
into a fixed ring of `config.PerceptionRingFrames` buffers under a mutex. No
encoder is linked, no `AVAssetWriter`, no file handle. `recorder_other.go` is a
no-op returning `ErrCaptureRefused`, matching how `screen_other.go` already
handles non-darwin.

`CaptureScreen()` keeps its exact signature and returns the newest ring frame
when a stream is live, falling back to today's one-shot path otherwise. Every
existing caller is unchanged.

**The ring holds pixels, and encodes on demand.** `InteractiveElements`
(`sys/elements.go:87`) calls `CaptureScreen` purely for `.Elements` and discards
the PNG encode and base64 it just paid for — today, on every planner
observation. Storing raw buffers and encoding only when `Base64` is actually
read removes that waste, and is what makes a 5 fps ring affordable: encoding
every frame the stream delivers would cost more than the one-shot path this
phase replaces.

No flag and no laziness on the struct is needed to get this: the two callers are
already separate functions with separate needs. `CaptureScreen` encodes, because
its caller is the vision loop and the image is the point. `InteractiveElements`
reads the newest frame's elements and returns them, never touching the encoder.
`Screenshot.Base64` keeps its plain-string type and every existing call site is
untouched.

#### D3. Lifecycle

The stream's lifetime is one automation run, opened in `runAutomation` right
after `hideBar()` and closed by `defer`:

```go
func (w *Worker) runAutomation(task string) {
    w.hideBar()
    if err := sys.StartRecording(); err != nil {
        log.Printf("[aether] continuous capture unavailable, using one-shot: %v", err)
    }
    defer sys.StopRecording()
    ...
}
```

`defer` rather than explicit calls on each terminal path, for the same reason
`run` already defers its `Finished` emission: the guarantee has to hold for the
panic path too, and an unreleased stream keeps the macOS recording indicator lit
after the task is over. The kill switch reaches it through the same defer.

#### D4. What the frames buy

`screenState.equal` (`worker/vision.go:233`) currently compares the frame before
an action with the frame after it. When they match, the loop cannot distinguish
*nothing happened* from *the app had not repainted yet*, which is why
`SettleRetryDelay` exists: a second, longer look bolted on to suppress the false
positive.

With a ring, the question changes from "are these two frames equal" to "did any
frame since the last action differ". A transition that started and finished
inside the settle window is now visible; a genuinely dead control still reads as
a stall on the first try.

`SettleRetryDelay` and its double-read are **retained**, not deleted — they are
the degraded path when no stream is live (non-darwin, or permission refused), and
deleting them would make that path worse than it is today. They are skipped when
the ring is populated.

#### D5. Downscale for the model, full resolution for OCR

The episodic spec flagged the vision path running into Groq's 8000
tokens-per-minute ceiling because full-resolution frames are sent one per step.
Text detection needs full resolution; the model does not.

`CaptureScreen` gains one change: `detectText` continues to run on the full-size
buffer, and the PNG encoded into `Base64` is scaled to at most
`config.VisionImageMaxWidth`.

**The coordinate contract must move with it.** `toLogicalCoords`
(`worker/vision.go:337`) maps the model's normalised grid through
`shot.Width/Height` and then divides by `shot.Scale`. So after downscaling:

- `Width` and `Height` become the dimensions of the **encoded** image, since that
  is what the model measured its answer against;
- `Scale` becomes `encodedWidth / logicalWidth`, so `ToLogical` still lands on a
  clickable point.

Written this way the change is confined to `CaptureScreen`, and
`toLogicalCoords` needs no edit at all. Getting this wrong puts every
model-derived click at a fraction of its intended offset — the same class of bug
the `Scale` field's doc comment already describes.

---

### Phase B — complexity-aware planning

#### B1. Complexity is derived, never asked for

No new model call and no new classifier. The verdict falls out of what the
planner already produced:

| Verdict | Condition | Behaviour |
| --- | --- | --- |
| `Simple` | the regex planner consumed the task; `InteractiveGoal` empty | runs as today |
| `Moderate` | the model planned `≤ config.ComplexPlanSteps` steps and ended in `done` | runs; the plan is emitted as status lines |
| `Complex` | more than `config.ComplexPlanSteps` steps, **or** no `done` step, **or** a goal falls through to the vision loop | the plan is shown and **approval is required before anything runs** |

Each condition is read off state that exists at `worker/automation.go:113`, the
point where the model's steps are in hand and `executeSteps` has not yet been
called. `claimsDone` is already written and already means "the model believes
this finishes the job".

A task that reaches the vision loop is `Complex` by definition — the loop is
entered precisely when nothing could predict the outcome, which is the honest
meaning of the word.

#### B2. The approval gate

`Complex` routes through `askConfirmation`, the existing handshake:

```text
This looks like a complex one. Here's my plan:
  1. Launch Safari
  2. Go to drive.google.com
  3. Click 'Q3'
  4. …then I'll work the rest out from the screen.

↵ to run · esc to cancel
```

No new protocol event. `ConfirmRequest` already carries a multi-line `Text`, and
the shell confirmation at `worker/vision.go:438` already renders a
multi-line body through it. Reusing it means the Dart side needs no change at
all.

Shell steps inside an approved plan **still confirm individually**. The plan gate
approves the shape of the work; the shell gate approves a specific command
string. Collapsing them would let an approved plan run a command the user never
read.

A denied plan emits `Cancelled — I didn't run that plan.` and ends the task. A
kill switch fired while the prompt is open is already read as a denial by
`askConfirmation`.

#### B3. Honest partial capability

`PlanTask`'s action enum gains one kind:

```
blocked: something stops the plan going further, and it is not a step
         you can take. text: what is blocking it, in one sentence.
```

The prompt gains a rule beside the existing `done` rule: end with `blocked`
rather than guessing when the next step needs a credential, a payment, a CAPTCHA,
or a decision only the user can make. This is a narrower instruction than the
existing "stop at the first step whose result you cannot predict" — that one
produces a short plan, this one produces a short plan *plus a reason*.

`claimsBlocked` mirrors `claimsDone`. When a plan is blocked, the approval prompt
becomes the partial offer:

```text
That task needs me to sign into your bank, and I won't drive a login screen.

I can get as far as opening the page and navigating to Statements —
you take it from there?

↵ do the first part · esc cancel
```

Approval runs `plan[:blockedIndex]` and then reports what remains. The blocking
reason is the model's own sentence, verbatim — not re-described, for the same
reason the episodic spec insists replayed steps are verbatim.

#### B4. Friendliness

Friendliness is a property of these three messages, not a new prompt telling a
model to be warm. Aether is friendly when it says what it is about to do, admits
what it cannot, and offers the part it can. All three strings are written in Go,
not generated, so they cannot be lost to sampling — the same reasoning
`acknowledge` (`worker/conversation.go:438`) already records for memory
confirmations.

---

### Phase A — truthfulness and correction

#### A1. `backend/claims`

A new package beside `facts`, `classifier` and `msgintent`, deterministic and
free, exporting:

```go
type Kind int // Assertion | FalsePremise

type Claim struct {
    Text string // the span that makes the claim
    Kind Kind
}

// Detect reports the checkable claims in text, or nil.
func Detect(text string) []Claim
```

Two families of pattern:

- **Assertion** — a declarative statement of external fact: `X is/are/was/were
  Y`, `X causes Y`, `X has N …`, a bare date or quantity attached to a named
  thing.
- **False premise** — a question that presupposes its own subject: `why does X
  …`, `why is X …`, `how come X …`, `since X, …`. A *why* question cannot be
  answered honestly if its premise is false, which is exactly the case Aether
  answers as stated today.

Three exclusions, all reusing code that exists:

1. `facts.IsPersonal(text)` — "my sister is Priya" is not a checkable claim about
   the world, and correcting it would be both wrong and offensive.
2. `w.memory.HasRelevantFact(text)` — the same reasoning the conversation path
   already applies before searching.
3. Fewer than `config.ClaimMinWords` words. "is it?" asserts nothing.

#### A2. Where it fires

One line in `runConversation`, alongside the existing gate:

```go
case wantsWebSearch(task), len(claims.Detect(task)) > 0:
    result := w.retrieveContext(task, priorTurns)
    ragResult = &result
```

`wantsWebSearch` is left exactly as it is. Its doc comment argues at length that
the safe direction to be wrong in is under-triggering, and widening the regex
would relitigate that decision instead of adding a second, differently-motivated
trigger beside it.

#### A3. What the model is told

The grounded branch of `groundPrompt` already carries the correction rule. Its
ungrounded branch does not, and that is the gap: today a detected false premise
with no reachable evidence is answered as though the premise held.

A new `config.CorrectionRule`, appended to **both** branches, fixing the reply
shape:

```text
The user's message may contain a claim that is not true. If it is wrong,
say so in one sentence before answering, then answer the question they
meant to ask. State the correction once and move on — do not repeat it,
do not lecture, and do not refuse to answer because the premise was
wrong. If you cannot tell whether the claim is right, say that plainly
instead of guessing in either direction. Never manufacture a correction:
if the user is right, or you have no reason to think otherwise, simply
answer.
```

The last sentence is the load-bearing one. A model handed a prompt about
correcting the user will find something to correct.

#### A4. The risk, stated plainly

This is the one phase that can make Aether confidently annoying. A pedantic
correction of a user who was right is worse than silence, and unlike a failed
automation step it leaves no evidence that anything went wrong.

Two controls: `Detect`'s patterns start narrow and are pinned by tests naming
specific strings that must **not** match, and `config.ClaimMinWords` is tunable.
Under-triggering leaves today's behaviour, which is the correct direction to fail
in.

---

## Configuration

All new knobs live in `config/config.go` beside the existing vision constants,
each with the sentence of reasoning the file's house style requires.

| Constant | Start | What it controls |
| --- | --- | --- |
| `PerceptionFPS` | `5` | Ring refresh rate. High enough that a transition inside `SettleDelay` produces a frame; low enough not to compete with the app being driven. |
| `PerceptionRingFrames` | `4` | ~800 ms of history at 5 fps, covering `SettleDelay` plus a slow repaint. |
| `VisionImageMaxWidth` | `1280` | Encoded width sent to the model. OCR keeps full resolution. |
| `ComplexPlanSteps` | `5` | Above this a plan needs approval. |
| `ClaimMinWords` | `5` | Below this a message asserts nothing worth checking. |

`PerceptionFPS` and `PerceptionRingFrames` are timing values tuned against real
repaint behaviour, not derived constants. They will need adjusting on hardware
this was not written on, which is why they are named constants rather than
literals.

## Seam with the episodic spec

The episodic memory spec (2026-08-08) records what Aether did; this one decides
what it does. They meet at one point: `Complexity` and the approved plan are
exactly the fields an episode wants to store, and a `Complex` run is the only
kind whose record is worth keeping.

Neither spec depends on the other landing first. If episodic memory is built
later, it reads a `Complexity` that already exists; if it is built first, this
spec adds one field to a table that already exists. Nothing here should
anticipate it beyond keeping the verdict on the plan rather than local to a
function.

## Testing

| Area | What is pinned |
| --- | --- |
| `sys` | The ring holds at most `PerceptionRingFrames`, newest last. `StopRecording` is idempotent and drops every frame. `RecentFrames` on a closed recorder returns empty, not stale. |
| `sys` | `CaptureScreen` with a live stream returns the newest frame; with none, the one-shot path. |
| `sys` | `InteractiveElements` returns the newest frame's elements and leaves `Base64` empty, so a regression that reintroduces the discarded encode is visible. |
| `sys` | A downscaled capture reports encoded `Width`/`Height` and a `Scale` such that `ToLogical` maps the image's far corner to the display's far corner. Pinned at 1× and 2× backing scale. |
| `worker` | `toLogicalCoords` is unchanged by downscaling — same input grid coordinates, same output point, at both scales. |
| `worker` | Complexity: regex-only → `Simple`; short model plan ending in `done` → `Moderate`; over-length, missing `done`, and vision-loop-bound → `Complex`. |
| `worker` | A `Complex` plan emits `confirm_request` **before** the first `dispatch.Do`. Pinned by call order, not by message text. |
| `worker` | A denied plan runs nothing. A kill switch during the prompt is read as denial. |
| `worker` | A shell step inside an approved plan still raises its own confirmation. |
| `worker` | A `blocked` plan runs `plan[:blockedIndex]` and reports the model's blocking sentence verbatim. |
| `claims` | `Detect` matches representative assertions and false-premise questions; returns nil for personal statements, for questions the memory store can answer, and for short interjections. A table of strings that must **not** match. |
| `worker` | A detected claim triggers retrieval without the message containing a `wantsWebSearch` phrase; casual chat still triggers nothing. |
| `config` | `CorrectionRule` appears in both branches of `groundPrompt`. |

## What this does not fix

**The vision token ceiling is reduced, not removed.** `VisionImageMaxWidth` cuts
the per-step image cost substantially, but 40 steps of a large image against 8000
tokens per minute can still exhaust the budget on a long run. Fewer vision steps
— which the episodic spec's plan replay provides — is the other half.

**Multi-display.** The recorder streams `displays.firstObject`, exactly as
`aether_capture_screen` does today. A task on a second monitor is as invisible as
it already is.

**Non-darwin perception.** `recorder_other.go` no-ops. Phases B and A are
platform-free and work everywhere.

**Correction of claims the model itself is wrong about.** Grounding helps when
sources are reachable; offline, the correction rests on model knowledge and is
explicitly marked unverified. There is no way around this that does not involve
trusting something.

## Decisions taken, with the alternatives rejected

| Decision | Rejected alternative | Why |
| --- | --- | --- |
| Frames in memory, never encoded | Record video, delete on completion | A file that must be deleted survives crashes, cancels and kill-switch fires. Never creating one is a guarantee; deleting one is a hope. It also adds encode latency to a loop already bounded by round trips. |
| Persistent `SCStream` | Keep one-shot `SCScreenshotManager` | The current path re-negotiates shareable content on every one of up to 40 steps. A stream removes that, so continuous capture is a net cost *reduction*. |
| Complexity derived from the planner | One cheap model call rating the task | The rating would be a guess with nothing grounding it, and it would add a call and its latency to every automation task. Step count, a missing `done`, and vision-loop escalation are facts already in hand. |
| Approve before executing | Show the plan and start anyway | The gate exists to stop a wrong plan touching the desktop. A gate that fires after two steps have run does not do that. |
| Reuse `ConfirmRequest` | A new `plan_request` event | The event already carries multi-line text and already blocks the worker. A new event means a protocol change, a Dart change, and a second confirmation path to keep in sync. |
| Shell steps confirm inside an approved plan | Plan approval covers everything in it | Approving a shape is not approving a command string the user never read. |
| `blocked` as a step kind | A separate model call asking "can you do this?" | The planner already knows where it stopped and why. Asking again costs a call to recover information that was discarded. |
| A second trigger beside `wantsWebSearch` | Widen `wantsWebSearch`'s regex | Its doc comment argues specifically for narrowness. Two triggers with two stated motivations stay readable; one regex serving both does not. |
| Correction rule in both `groundPrompt` branches | Grounded branch only | The ungrounded branch is exactly where a false premise currently passes unchallenged. |
| Fixed Go strings for plan, refusal and partial offer | Ask the model to phrase them | These are the messages that make Aether feel friendly and honest. They must not be at the mercy of sampling — the same reasoning `acknowledge` already records. |

## Where the implementation diverges from the design

Five points where what shipped is not what the design above describes. Each
was a decision made against something measured while building it, not a
shortcut — recorded here so a reader who trusts the paragraphs above does not
walk away believing something that is no longer true.

**A1's `since X, …` false-premise pattern was never built.** `claims.Detect`
(`backend/claims/claims.go`) has no rule for it, and `falsePremiseRE` matches
only `why …` and `how come …`. The reason is the ambiguity the design's own
§A4 warned about in general terms, applied specifically here: a causal "since
the moon causes earthquakes, when is the next one" is not distinguishable by
regex from the temporal "since last week the printer has not worked", and a
pattern that cannot tell those apart either corrects a well-formed complaint
about a printer or lets the moon question through — there is no version of it
that gets both right. `since` still appears twice in the shipped file
(`deicticSubject`, `questionOrCommand`), but only to suppress a match, never
to create one. Leaving this family undetected is exactly the direction §A4
says to fail in: today's behaviour, not a wrong correction.

**D4's ring comparison shipped as a pixel thumbnail, not the label diff the
design implies.** `screenState.equal` — the comparison the design's §D4 reads
the ring through — is built from `sys.UIElement` labels, which meant the ring
had to run text detection on every polled frame to feed it. That is what
Task 2 of the implementation plan actually built first, and it was reverted
within the same day (`b401d27`, on top of `045c45d`): text detection cost
113–295ms against a 200ms tick on the machine it was built on, and 335ms on a
3456×2234 capture — "saturated a core for the whole task," in the shipped
code's own words, exactly what `PerceptionFPS`'s doc comment warns competing
with the driven app would look like. `sys.FrameMoved` replaced it: a 32×32
grayscale reduction of each
frame, sampled rather than fully read (a full read of a 30MB frame cost 13ms
on its own; an 8-sample-per-cell stride brought that to about 376µs), compared
by mean absolute difference against `config.PerceptionChangeThreshold`. OCR is
no longer in the poll loop at all — `grabStreamFrame` (`sys/recorder_darwin.go`)
only memcpys and reduces; `CaptureScreen` (`sys/screen_darwin.go`) runs
`detectTextGo` once per vision step instead, against a cloud round trip that
can absorb it.

**`PerceptionChangeThreshold` is 4, not the 6 the implementation plan's Task 2b
first proposed** (the design above never named a value for it — the ring's
comparison mechanism was underspecified until the pivot just described forced
the question). The config doc comment records the measurement behind it,
against a real 3456×2234 display: a still desktop and a blinking caret both
read 0 across consecutive frames — the stream is uncompressed, so there is no
codec noise to filter — the menu-bar clock reads 1, a 200×400pt menu opening
reads 8, and a 500×300pt dialog reads 17. Six left a real menu only a 1.3×
margin over measured noise that was already at zero; four sits at half the
smallest real change measured, which is the floor stated directly in the
constant's own comment.

**A 120×60pt popover reads 0 and is invisible to the thumbnail**, for the same
reason the caret and the clock do: at a 32×32 reduction a change that small
does not move any cell's average past the threshold. This is why `ringMoved`
(`worker/vision.go`) is written as a veto and never as a detector — its own
doc comment says so directly: it can say "something definitely moved" and can
never say "nothing moved". A silent ring is therefore undecided, not
proof of a stall, and the caller falls through to the pre-existing
`SettleRetryDelay` double-read and label-based stall accounting exactly as it
did before this phase existed. Worth stating plainly as a limitation: the ring
adds sensitivity to transitions large enough to see, and adds nothing for
anything smaller — most dialogs, but not every popover.

**`Screenshot.Scale` can now be less than 1**, which the design's §D5 requires
but which its own doc comment does not yet say. On a display wide enough that
`VisionImageMaxWidth` (1280) is narrower than the logical width — a
3456-pixel-wide, 2x-backing-scale display has 1728 logical points, and
1280/1728 ≈ 0.741 — the encoded image is genuinely smaller than the desktop it
was captured from. `Screenshot.Scale`'s comment (`sys/screen_darwin.go:26`)
still reads as though captured pixels are never fewer than logical points,
which was true before downscaling existed and is not true now. `ToLogical`'s
arithmetic (`x / s.Scale`) is unaffected — division does not care which side
of 1 the factor sits on — but anyone reading the comment before the code
would draw the wrong conclusion. Flagged here rather than fixed, since fixing
a doc comment inside a `.go` file is `sys`'s call, not this document's.

## Bugs this surfaced, not caused

Four defects this work found in code the design never asked to touch. None of
these are consequences of a decision made above; they were already wrong and
this is where they became visible, which is worth recording so nobody reads
the history and assumes this phase introduced them.

**A shell step inside any plan could only ever fail, silently.** `executeSteps`
(`worker/automation.go`) dispatched a `"shell"` action straight to
`w.dispatch.Do`, the same as every other kind. `dispatch.shell` refuses any
command that does not carry `confirmed: true`, and `confirmed` is only ever
set by `runShell`'s own confirmation prompt — which `executeSteps` never
called. So a shell step inside a deterministic or model-planned run hit the
refusal path, `dispatch.Failed` read `"Refused: shell commands require
explicit user confirmation."` as a failed step (`"Refused"` is one of
`dispatch.Failed`'s recognised prefixes), and the whole plan aborted having
never asked the user anything. This predates the approval gate and would have
misfired identically before it. Fixed by routing `executeSteps`'s shell case
through `runShell`, the same path `perform` already used on the vision loop
(`7ee1849`).

**`sys/screen_test.go` was failing the Linux and Windows legs of the test
matrix.** `Screenshot.ToLogical` is the identity function off darwin — there
is no backing-scale concept to convert on a platform with no capture at all —
so a test written against real coordinate-mapping geometry never held there.
The file carried no build constraint, so `go test ./sys/` ran it, and failed
it, on every non-darwin runner. Now tagged `//go:build darwin` (`220af26`),
matching the geometry it actually tests.

**`TestAPlanThatRunsOutStillHandsTheGoalOn` began hanging once the approval
gate existed.** Its scripted plan has no `done` step by design — that is the
case it exists to pin — and `rateComplexity` reads a plan with no `done` as
"there is more to do that you could not see," the same reading `claimsDone`
already encodes, which is `Complex` by definition. Before the gate, that plan
just ran. After, it stops at
`askConfirmation` and blocks on a channel the test never answers, exactly the
same block a real unanswered prompt would hit, and the run hung (307s in one
observed run, until the test binary's own timeout ended it). Fixed by having
the test approve the confirmation before asserting on the leftover goal
(`answerConfirmations(rec, w, true)`) — the point being pinned was always
where the goal goes, not whether the gate fires.

**The companion implementation plan's own example test fixtures used bare
`scroll` steps, which would have scrolled whatever screen ran `go test`.**
Not this document — the design above never wrote test code — but the
task-by-task plan that carried it out did: its draft tests for the approval
gate (Tasks 9 and 10) built plans out of `{"action": "scroll"}` and similar
actions with no coordinates and a real dispatcher behind them, and
`dispatch.Do` reaches `sys.Scroll` for a bare `scroll` action, which is a real
synthetic scroll on whatever machine runs the suite. The shipped tests
(`worker/worker_test.go`) use a `harmless()` helper instead — a scripted
`wait` action, "the same reason the planner tests script `wait` and `done`
and nothing else," per its own comment — so the approval-gate suite exercises
the real dispatcher and confirmation handshake without ever touching a
developer's desktop.
