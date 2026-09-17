// Package config holds the tuning constants and the prompt text the rest of
// the backend is built from.
//
// Ported from aether/constants.py and aether/paths.py. Two things live here
// that look like they belong elsewhere, and both are deliberate:
//
//   - The *prompts* sit next to the numbers that bound them. A prompt that
//     offers a model an action the dispatcher cannot perform spends a step on
//     something that was never going to land, so the blocks describing what can
//     be pressed and launched are generated from the dispatcher's own
//     capability rather than written out by hand — see HotkeyReference.
//   - The model ids are read from the environment. Swapping a model was always
//     "a one-line change", but the line was in source, so trying one meant
//     editing code and reverting meant remembering what it used to say. Which
//     models you can reach depends on what you have pulled with `ollama pull`
//     and on how much memory the machine has, so the right value differs per
//     user with no correct default.
package config

import (
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"sort"
	"strconv"
	"strings"
	"time"
)

// Application identity, used for the per-user data directory.
const (
	AppName = "Aether"
	AppOrg  = "AetherOrg"

	// Version is the released version, and the release workflow checks a tag
	// against it. A tag that disagrees ships a binary whose reported version is
	// wrong — cheap to check, miserable to discover after the fact.
	Version = "0.1.0"
)

// Platform is the Python platform.system() spelling, kept because the prompts
// and several per-platform maps are keyed by it.
var Platform = platformName()

func platformName() string {
	switch runtime.GOOS {
	case "darwin":
		return "Darwin"
	case "windows":
		return "Windows"
	default:
		return "Linux"
	}
}

// ---------------------------------------------------------------------------
// Ollama (local — nothing leaves the machine)
//
// Three models, one local server. No key, because nothing is being billed.
//
// # Why the native API rather than the OpenAI-compatible one
//
// Ollama serves both, and the OpenAI-compatible endpoint is the obvious
// choice — until you measure it. It ignores num_ctx, silently truncates any
// prompt past Ollama's 2k default rather than erroring, and then reports the
// truncated figure as the prompt's token count. Measured directly: a 13,870
// token prompt with a marker at the top came back reporting "2050
// prompt_tokens" and could not recall the marker. The same prompt through
// /api/chat with options.num_ctx recalled it and reported all 13,870.
//
// So every prompt this program sent was being cut to roughly an eighth of
// itself, invisibly. That is the real reason the memory budgets below are so
// tight and the reason a screen description could overflow a "4096-token"
// window: the window was never the model's, it was Ollama's default.
//
// The split follows the shape of the work, not a benchmark table:
//
//	VISION    — reading a cluttered desktop: overlapping windows, a sheet on
//	            top of the control you wanted, a disabled button that looks
//	            enabled. Needs a multimodal checkpoint, and a misread here
//	            becomes a click in the wrong place rather than a slightly
//	            worse sentence.
//	REASONING — planning a task, weighing retrieved evidence, answering the
//	            questions that actually have an answer to get wrong.
//	CHAT      — greetings, thanks, goodbyes, "what can you do". These are
//	            latency, not intelligence.
//
// The two text models also back each other up on the conversation path —
// same dialect, different weights — so a turn one of them fluffs gets a
// genuinely different second opinion rather than a re-run of the first.
// ---------------------------------------------------------------------------

// OllamaBaseURL is the root the local Ollama server listens on (`ollama
// serve`), overridable for a non-default host or port. No key is sent or
// required.
//
// A trailing "/v1" is stripped rather than rejected: that is what this
// setting used to be documented as, it is what Ollama's own OpenAI-compat
// docs show, and a value carried over from either would otherwise produce a
// 404 on every call with nothing to explain it.
func OllamaBaseURL() string {
	host := modelSlot("AETHER_OLLAMA_HOST", "http://localhost:11434")
	host = strings.TrimSuffix(strings.TrimSuffix(host, "/"), "/v1")
	return strings.TrimSuffix(host, "/")
}

// modelSlot is the model id for one slot, overridable from the environment.
func modelSlot(env, fallback string) string {
	if v := strings.TrimSpace(os.Getenv(env)); v != "" {
		return v
	}
	return fallback
}

// The model slots. A slot naming a model you have not `ollama pull`ed
// answers 404, which reaches the frontend as a task that plans nothing —
// check `ollama list` before the code.
//
// Functions rather than variables, and that is load-bearing: the entry point
// loads .env at the top of main, while package-level variables are initialised
// *before* main runs. Read eagerly, every slot would be fixed at its default
// before the file that overrides it had been opened, and AETHER_VISION_MODEL
// would silently do nothing. Reading here is a map lookup on a path taken a
// handful of times per process.
//
// The vision slot is the constrained one: it is the only slot that must
// accept an image, so a text-only model here fails on the screenshot, not on
// the prompt — pick one from Ollama's vision-capable families (qwen2.5vl,
// llama3.2-vision, llava, ...).
func VisionModel() string {
	return modelSlot("AETHER_VISION_MODEL", "qwen2.5vl")
}

func ReasoningModel() string {
	return modelSlot("AETHER_REASONING_MODEL", "qwen2.5")
}

func ChatModel() string {
	return modelSlot("AETHER_CHAT_MODEL", "llama3.2")
}

// DefaultModel is the default for a bare client: the vision model, because it
// is the only one that can do every job — the other two cannot see a
// screenshot.
func DefaultModel() string { return VisionModel() }

// ContextWindow is num_ctx: how much of its own context the model is allowed
// to use, in tokens.
//
// This is the single most consequential number here. Ollama's default is
// 4096 and its OpenAI-compatible endpoint quietly enforced something nearer
// 2048 — against models that support 32k (qwen2.5) and 128k (qwen2.5vl).
// Every budget below was tuned under that invisible ceiling.
//
// Not simply set to each model's maximum, because context is paid for in
// memory: the KV cache grows linearly with it, roughly 1GB per 7B model at
// 16k and double that at 32k. Three models resident on a 24GB machine makes
// 16k the setting that buys back an 8x window while leaving room to actually
// run something else. Raise it with AETHER_CONTEXT on a machine with more.
func ContextWindow() int {
	return intSlot("AETHER_CONTEXT", 16384)
}

// intSlot is modelSlot for a number: same environment-first rule, but a
// value that is not a positive integer falls back to the default rather than
// silently becoming zero — num_ctx=0 would mean "unlimited" to Ollama and
// hand a 128k window to a machine that cannot hold one.
func intSlot(env string, fallback int) int {
	raw := strings.TrimSpace(os.Getenv(env))
	if raw == "" {
		return fallback
	}
	n, err := strconv.Atoi(raw)
	if err != nil || n <= 0 {
		return fallback
	}
	return n
}

// Request tuning.
const (
	Temperature    = 0.2
	RequestTimeout = 60 * time.Second
	// A vision request uploads a whole desktop as PNG before the model starts,
	// and a multimodal model run locally is not a flash-tier API call. A
	// timeout mid-task aborts the entire automation rather than merely
	// slowing it down.
	VisionRequestTimeout = 120 * time.Second

	// Action JSON is terse; a grounded conversational answer needs far more
	// room, and running out mid-string is what truncates the JSON envelope.
	MaxOutputTokens = 1024
	// Vision replies carry a full reasoning sentence about the screen on top of
	// the action envelope; too tight a ceiling truncates the JSON mid-string,
	// which reads downstream as a model that cannot answer rather than one cut
	// off.
	VisionMaxOutputTokens = 2048
	ConversationMaxTokens = 1024
)

// Retry, for the failures that recover on their own.
//
// A locally-run model can still answer 503 while it loads into memory, or a
// gateway in front of it can hiccup — both mean "the same request will work
// shortly" rather than "this request is wrong". A single attempt is not a
// fair test of whether a model can answer, and without this the whole
// automation step would die on the first one.
//
// Bounded twice over, by attempts *and* by wall time, because both ends matter.
// Aether is interactive: a bar that sits silent for a minute retrying is worse
// than one that says it failed, and a vision step can already cost two minutes
// on its own before any of this is added to it.
const (
	MaxRetries     = 4
	RetryBaseDelay = 500 * time.Millisecond
	RetryMaxDelay  = 8 * time.Second
	// The ceiling on time spent *waiting* between attempts, request time
	// excluded. A Retry-After longer than what is left of this is a rate limit
	// measured in minutes — a daily quota rather than a busy second — and
	// sleeping on it would hang the task for no gain.
	RetryBudget = 20 * time.Second
)

// The volunteered remark after a task — see worker.notice.
const (
	// NoticeMaxTokens has to cover the whole JSON envelope, not the sentence
	// inside it.
	//
	// It was 120 — a sentence's worth, on the theory that a budget large
	// enough for a paragraph invites one. That reasoning was right about the
	// sentence and wrong about the reply: the model also fills in "reasoning",
	// and when it writes a verbose one the envelope runs past the cap and is
	// cut mid-string. The truncated JSON then fails to parse, Infer falls back
	// to treating the raw text as prose, and NoticeMaxChars drops the result
	// for length — so a genuine observation is lost, silently, and looks
	// exactly like the model having nothing to say.
	//
	// Measured at 120: one run in three came back truncated that way. The cap
	// on what the user actually sees is NoticeMaxChars, which is unchanged;
	// this one only has to be generous enough to finish a sentence.
	NoticeMaxTokens = 300

	// NoticeMaxChars is the ceiling a reply has to stay under to be shown at
	// all. One sentence was the instruction; a reply past this length is one
	// that stopped following the brief, and the brief is the only thing
	// standing between "occasionally says something useful" and "comments on
	// everything".
	NoticeMaxChars = 220
)

// LoopDelay is the pause between automation iterations.
const LoopDelay = 600 * time.Millisecond

// WebSearchURL is where "search the web for X" goes. {query} is filled with a
// percent-encoded query.
//
// safe=active is not decoration: the same family-friendly guarantee that makes
// the RAG engine pass safesearch=on applies here, and this path puts results on
// screen rather than merely into a prompt.
const WebSearchURL = "https://www.google.com/search?q={query}&safe=active"

// ---------------------------------------------------------------------------
// Persistent memory
//
// Budgets are bounded, not tight. They used to be tight — five facts, 500
// characters — for a reason that turned out to be wrong twice over.
//
// The stated reason was that an unbounded history once made a small model
// answer "I don't know" to everything, so recall had to stay small enough
// that the actual question still dominated the prompt. That is true of a
// prompt where recall is a large *fraction* of the window. It was measured
// against a window of 2048 tokens that nobody knew was 2048: Ollama's
// OpenAI-compatible endpoint was silently truncating every request (see
// ContextWindow). Five facts against 2048 tokens is a quarter of everything
// the model could see. The same five facts against 16384 are a rounding
// error — and the question still dominates.
//
// So these are raised to what continuity actually needs. An assistant that
// forgets what you told it last week is not one you trust with anything; the
// budget that prevents that is the one worth spending. The ceiling that
// remains exists because recall is prepended and the JSON rule has to stay
// the last thing read, not because the model cannot hold it.
//
// Still bounded, and deliberately well under the window: the screen
// description on the vision path shares that space, and a recall block that
// crowds it out trades a memory for a misread button.
// ---------------------------------------------------------------------------
const (
	MemoryDBFilename    = "memory.db"
	ShortcutDBFilename  = "shortcut_commands.db"
	MemoryRecallLimit   = 20   // facts injected per turn
	MemoryRecallChars   = 2000 // ceiling on the injected fact block
	MemoryTurnsInjected = 10   // prior exchanges replayed into the prompt
	MemoryTurnsChars    = 3000 // ceiling on the injected transcript
	MemoryTurnHistory   = 500  // turns retained on disk before pruning
)

// Sidecar supervision.
//
// The OS layer runs as a child process so a fault in unsafe FFI — which is
// what that code is — cannot take the orchestrator, the memory store and an
// in-flight plan down with it.
const (
	// SidecarStartTimeout bounds the wait for the child's `ready` line. Long
	// enough for a cold start on a loaded machine, short enough that a broken
	// install is reported rather than hung on.
	SidecarStartTimeout = 10 * time.Second

	// SidecarRestartBackoff spaces restart attempts.
	SidecarRestartBackoff = 250 * time.Millisecond

	// SidecarMaxRestarts is where the supervisor stops trying. A sidecar that
	// dies on every start is a broken installation, not a transient fault, and
	// retrying forever hides that from the user.
	SidecarMaxRestarts = 5
)

// KillHotkey is the OS failsafe.
//
// "K" rather than "Q". The listener observes the hotkey but cannot swallow it,
// so whatever else the combination is bound to still fires — and Q was bound to
// something destructive on every platform: cmd+shift+Q is Log Out on macOS, and
// ctrl+shift+Q quits Firefox on Linux. Reaching for the emergency stop should
// not end the session it is trying to rescue.
var KillHotkey = killHotkey()

func killHotkey() string {
	if runtime.GOOS == "darwin" {
		return "cmd+shift+k"
	}
	return "ctrl+shift+k"
}

// VoiceHotkey is the push-to-talk chord. Distinct from KillHotkey so holding
// one never fires the other.
var VoiceHotkey = voiceHotkey()

func voiceHotkey() string {
	if runtime.GOOS == "darwin" {
		return "cmd+shift+v"
	}
	return "ctrl+shift+v"
}

// VoiceMaxUtterance bounds a single push-to-talk recording. Long enough for
// a real command, short enough that a stuck key does not record forever.
const VoiceMaxUtterance = 30 * time.Second

// ---------------------------------------------------------------------------
// Keyboard shortcuts
//
// There is no list of "every shortcut on macOS, Windows and Linux" here, and
// there should never be one. It would be thousands of lines, wrong the week
// after it was written, and still silent about whichever app happens to be
// frontmost. The models already know the shortcuts — what they need from us is
// the opposite of a list: permission to use the ones they know, and the exact
// vocabulary the dispatcher can actually press.
// ---------------------------------------------------------------------------

var platformLaunchers = map[string]string{
	// Spotlight is deliberately not offered as the way to launch an app: the
	// launch action does that exactly, and offering both invites the model back
	// onto the guesswork path. See LaunchReference.
	"Darwin": "• cmd+space → Spotlight (searching files and settings, not launching)\n" +
		"• cmd+tab → switch apps · cmd+l → browser address bar\n" +
		"• cmd+shift+4 → screenshot a region · cmd+opt+esc → force quit",
	"Windows": "• ctrl+esc → Start menu (type an app name, then enter, to launch it)\n" +
		"• win+r → Run dialog · alt+tab → switch apps · ctrl+l → address bar\n" +
		"• win+shift+s → screenshot a region · ctrl+shift+esc → Task Manager",
	"Linux": "• super → activities / app launcher (type an app name, then enter)\n" +
		"• ctrl+alt+t → terminal · alt+tab → switch windows · ctrl+l → address bar\n" +
		"• alt+f2 → run a command · print_screen → screenshot",
}

// PlatformShortcuts is the launcher block for the running platform.
var PlatformShortcuts = platformShortcuts()

func platformShortcuts() string {
	if s, ok := platformLaunchers[Platform]; ok {
		return s
	}
	return platformLaunchers["Linux"]
}

// LaunchReference is the block telling a model how to start apps and open
// pages.
//
// Built from the dispatcher's actual capability rather than hardcoded, for the
// same reason HotkeyReference is: offering an action the dispatcher cannot
// perform spends a step on something that was never going to land. Where the
// native path is missing, the model is pointed back at the launcher shortcut.
func LaunchReference(native bool) string {
	if !native {
		return "OPENING APPS AND PAGES\n" +
			"There is no direct launch action on this platform. Use the " +
			"launcher shortcut above: press it, type the application name, " +
			"then press enter, waiting between each."
	}
	return "OPENING APPS AND PAGES — prefer these over keystrokes\n" +
		`• {"action":"launch","text":"<app name>"} — brings an application to ` +
		"the front, starting it if needed. Resolves the name the way the Dock " +
		"does, so \"chrome\" finds Google Chrome. It waits until the app is " +
		"actually frontmost and reports a failure if it never gets there.\n" +
		`• {"action":"open_url","text":"<address>"} — opens a web address in ` +
		"the default browser, or in a named one with an extra " +
		`"app":"<browser>" field. Use it for a specific page AND for a web ` +
		"search: put the full search URL in \"text\".\n" +
		"Never open an app by pressing the launcher shortcut and typing its " +
		"name — that is six guesses where launch is one certainty, and if the " +
		"launcher does not have focus the name is typed into the user's work. " +
		"Never navigate by pressing the address-bar shortcut and typing a URL " +
		"when open_url will do it exactly."
}

// HotkeyReference is the shortcut block injected into every prompt that can
// press keys.
//
// availableKeys is the alias set the dispatcher resolved on this platform, not
// the full alias table. Half a dozen names exist only on Windows and Linux, and
// offering macOS a print_screen it cannot press is how a plan spends a step on
// a keystroke that was never going to land.
func HotkeyReference(availableKeys []string) string {
	keys := append([]string(nil), availableKeys...)
	sort.Strings(keys)
	return fmt.Sprintf("KEYBOARD SHORTCUTS — %s\n", Platform) +
		"Use any standard shortcut this OS or the frontmost app provides. You " +
		"already know them; the few below are the ones tasks usually start " +
		"with, not a list of what you are allowed to press. A shortcut beats " +
		"clicking through menus whenever one exists — it is faster and it " +
		"cannot miss.\n" +
		PlatformShortcuts + "\n" +
		"Write a combination as lowercase names joined by '+', modifiers " +
		`first: "cmd+shift+4", "ctrl+alt+t", "alt+f4", "cmd+c". A single ` +
		"character stands for itself. Anything longer must be one of these " +
		"names, or the key press fails:\n" + strings.Join(keys, ", ") + "\n" +
		"Never press " + KillHotkey + " — that " +
		"is the user's emergency stop. Never press a combination that logs " +
		"out, shuts down, sleeps or force-quits unless the user asked for " +
		"exactly that."
}

// ---------------------------------------------------------------------------
// Vision interaction loop
// ---------------------------------------------------------------------------

const (
	// MaxVisionSteps is the safety cap on interaction steps. Ten was too few
	// for anything with a multi-pane settings window: the loop ran out of
	// budget mid-task and reported the partial result as a success. The cap is
	// no longer the thing that ends a stuck run — VisionStallLimit is — so it
	// can be generous.
	MaxVisionSteps = 40

	// VisionStallLimit is how many consecutive actions may leave the screen
	// completely unchanged before the loop gives up and says so. Without this
	// the only way out of a loop clicking a dead control was to exhaust the
	// whole step budget, one full vision inference at a time.
	VisionStallLimit = 4

	// VisionMisfireLimit is how many consecutive steps whose stated
	// expectation the model itself judged unmet before the loop gives up.
	// Lower than VisionStallLimit on purpose: a stalled screen can be a
	// slow-loading app, but an unmet expectation means the model's picture of
	// the desktop is wrong, and three in a row means it is lost. This number is
	// a guess, not a measurement — the misfire messages are the instrument for
	// correcting it.
	VisionMisfireLimit = 3

	// VisionHistorySteps is how many recent actions are replayed into the
	// vision prompt. This is what stops the model reopening the same menu
	// forever. It has to be a decent fraction of MaxVisionSteps: a window of
	// six inside a run of forty means the model forgets what it tried.
	VisionHistorySteps = 14

	// SettleDelay is the pause after an action before the screen is read.
	//
	// Optimistic on purpose. This was a flat 800 ms chosen to cover the slowest
	// case, and every step paid it whether or not anything was still moving —
	// with the 600 ms between iterations that was 1.4 s of sleeping per step,
	// or the best part of a minute across a long task, against roughly 400 ms
	// of actual work. Most actions land well inside 250 ms; the ones that do
	// not are caught by reading again after SettleRetryDelay rather than by
	// making every step wait for them.
	SettleDelay = 250 * time.Millisecond

	// SettleRetryDelay is the second, longer chance given to a screen that has
	// not moved since the last action.
	//
	// This is what makes the optimistic first read safe. Without it a cold
	// window or a spinner reads as a dead control, and the stall budget spends
	// itself on an app that was about to work. Paid only when the first read
	// found nothing changed, which is the rare case.
	SettleRetryDelay = 700 * time.Millisecond

	// ShortcutsPerPrompt caps how many key combinations one prompt carries.
	//
	// Small on purpose. The point of looking shortcuts up is to hand the model
	// the two that do the job; handing it forty turns a reference into a menu to
	// browse, costs tokens on every step, and buries the ones that matter.
	ShortcutsPerPrompt = 6

	// SysCommandsPerPrompt caps how many system commands one prompt carries.
	//
	// Same reasoning as ShortcutsPerPrompt, kept as its own constant rather than
	// reused because the two lists are tuned independently: a shell command
	// costs more prompt tokens per row than a key chord, so the right cap for
	// one is not necessarily the right cap for the other.
	SysCommandsPerPrompt = 4

	// VisionCoordGrid is the normalised grid the vision prompt asks for
	// fallback coordinates on, rather than pixels. Qwen3-VL and Qwen3.6 ground
	// on exactly this grid natively and cannot be talked out of it — told the
	// image was 1440x900 and asked for absolute pixels, Qwen3.6 still answered
	// 690,545 for a button centred at 1000,500, which is 694,556 on a 0-1000
	// grid. So the prompt asks for the grid it already uses and the conversion
	// happens in code, where it is arithmetic instead of persuasion.
	VisionCoordGrid = 1000
)

// FastMatchThreshold is the similarity a label read off the screen must reach
// for the no-model fast path to click it outright.
//
// The old default of 0.3 is barely above noise: "clear the cache" scored well
// enough against unrelated buttons to click them confidently. 0.9 is the floor
// FindBestMatch gives a substring hit, so the fast path fires only when the
// goal genuinely names the element, and everything else goes to the vision loop
// where the screen can settle the question.
const FastMatchThreshold = 0.9

// ---------------------------------------------------------------------------
// Continuous perception
//
// The vision loop used to take one still per step and infer change by diffing
// two frames a second apart, which cannot tell a dead control from an app that
// had not repainted yet. A persistent capture stream answers that directly.
//
// It is also cheaper than what it replaces: the one-shot path negotiated
// shareable content on every one of up to MaxVisionSteps calls, and a stream
// negotiates once for the whole task.
// ---------------------------------------------------------------------------

// PerceptionFPS is how often the capture stream delivers a frame while an
// automation task is running.
//
// Chosen against SettleDelay rather than against smoothness: the ring exists so
// that a transition which starts and finishes inside the settle window still
// leaves a frame behind. Much below this and that window can pass unobserved,
// which is the guessing-from-two-stills case again; much above it and the
// capture competes for the GPU with the app being driven.
//
// A timing value tuned against real repaint behaviour, not a derived constant.
// Expect to adjust it on hardware this was not written on.
const PerceptionFPS = 5

// PerceptionRingFrames is how many frames are retained.
//
// Four at PerceptionFPS is ~800ms of history, covering SettleDelay plus a slow
// repaint. Retaining more would let the loop mistake a change from two actions
// ago for a change caused by this one, which is worse than missing a change:
// it reports progress that never happened.
const PerceptionRingFrames = 4

// PerceptionChangeThreshold is the mean per-pixel difference, over a 32×32
// grayscale reduction, above which two frames count as different screens.
//
// Tolerant on purpose. The two things that change every frame and mean nothing —
// a blinking caret and the menu-bar clock — vanish into a level or two at that
// reduction, and an exact comparison would call every frame different forever:
// the stall budget would never fire and a run clicking a dead control would end
// only by exhausting MaxVisionSteps.
//
// A timing-style value measured rather than derived, on a 3456×2234 display:
// consecutive frames of a genuinely still desktop differ by 0, a caret by 0, the
// clock by 1, a 200×400pt menu opening by 8, a dialog by 17. So the floor is not
// where the noise is — the noise is at zero — it is how small a real change may
// be and still be seen. This sits at half a menu.
//
// Raise it if a stall is reported while something is visibly animating; lower it
// if a genuinely dead control is not being caught. Note the mean is over the
// whole frame, so the same window is a smaller number on a larger display.
const PerceptionChangeThreshold = 4

// VisionImageMaxWidth is the widest image sent to the vision model.
//
// Text detection runs on the full-resolution buffer and is unaffected; only the
// encoded copy is scaled. Image tokens scale with area, so halving the width
// quarters them — and on a local model that is paid in prefill time and in
// memory, on the single largest input this program produces, once per step for
// up to MaxVisionSteps steps. Raise it only against a measured win in what the
// model can actually read.
const VisionImageMaxWidth = 1280

// ---------------------------------------------------------------------------
// Plan complexity and claim detection
// ---------------------------------------------------------------------------

// MaxDecomposeDepth is how many times a goal may be broken into smaller
// goals before the interaction loop gets what is left.
//
// Three, because the cost is a model call per node and the benefit falls off
// fast: the first split turns an outcome into tasks, the second turns tasks
// into actions, and a third is the margin for a task that was genuinely
// nested. Past that the model is padding, and a runaway recursion on a live
// desktop is worse than one honest "I could not break this down" — the
// interaction loop can still see the screen and try.
const MaxDecomposeDepth = 3

// ComplexPlanSteps is the plan length above which a task needs approval.
//
// Not a measure of difficulty — a measure of how much of someone's desktop
// changes before they get a chance to object. Five is roughly "launch an app,
// navigate, act" with room to spare; beyond that a wrong plan is doing real
// work in the wrong place.
const ComplexPlanSteps = 5

// ClaimMinWords is the shortest message that can contain a checkable claim.
//
// "is it?" and "why though" assert nothing. The floor exists because the claim
// patterns are cheap to trip on fragments, and a correction aimed at a fragment
// is exactly the failure that makes an assistant tiresome to talk to.
const ClaimMinWords = 5

// ---------------------------------------------------------------------------
// Shell actions
//
// Bounded on purpose. A shell step only runs after the user has read the exact
// command and approved it, but "approved" is not "will terminate": a command
// that waits on stdin forever would hang the worker with the command bar
// hidden.
// ---------------------------------------------------------------------------
const (
	ShellTimeout     = 120 * time.Second
	ShellOutputChars = 800 // per stream, when reporting back to the user
)

// ---------------------------------------------------------------------------
// File search
//
// Unlike shell, this needs no confirmation — the underlying call (mdfind on
// macOS) only reads Spotlight's index, so there is nothing here to approve.
// It still needs a bound: an unindexed volume or a scope that turns out to
// cover far more than expected must not hang the worker with the command bar
// hidden, the same reasoning ShellTimeout exists for.
// ---------------------------------------------------------------------------
const (
	FileSearchTimeout = 10 * time.Second
	// FileSearchMaxResults caps what is read back into the prompt. A search
	// with no narrowing scope or kind can genuinely return tens of thousands
	// of paths (measured: ~18,600 for "every image under the home
	// directory") — useless as a list and expensive as tokens either way.
	FileSearchMaxResults = 20
)

// ---------------------------------------------------------------------------
// Paths
// ---------------------------------------------------------------------------

// DataDir returns (and eagerly creates) the per-user application data
// directory, matching platformdirs' layout so an existing memory.db is found:
//
//	Windows → %APPDATA%\AetherOrg\Aether
//	macOS   → ~/Library/Application Support/Aether
//	Linux   → ~/.local/share/Aether
func DataDir() (string, error) {
	path, err := dataDirPath()
	if err != nil {
		return "", err
	}
	if err := os.MkdirAll(path, 0o755); err != nil {
		return "", err
	}
	return path, nil
}

func dataDirPath() (string, error) {
	home, err := os.UserHomeDir()
	if err != nil {
		return "", err
	}
	switch runtime.GOOS {
	case "darwin":
		return filepath.Join(home, "Library", "Application Support", AppName), nil
	case "windows":
		base := os.Getenv("APPDATA")
		if base == "" {
			base = filepath.Join(home, "AppData", "Roaming")
		}
		// platformdirs nests the org on Windows and only there, which is why
		// this is not one shared join.
		return filepath.Join(base, AppOrg, AppName), nil
	default:
		base := strings.TrimSpace(os.Getenv("XDG_DATA_HOME"))
		if base == "" {
			base = filepath.Join(home, ".local", "share")
		}
		return filepath.Join(base, AppName), nil
	}
}

// ShortcutDBPath returns the absolute path of the shortcut reference database.
//
// Beside memory.db but separate from it: this one is shipped reference data and
// is disposable — deleting it costs nothing, because the next run rebuilds it
// from the seed compiled into the binary.
func ShortcutDBPath() (string, error) {
	dir, err := DataDir()
	if err != nil {
		return "", err
	}
	return filepath.Join(dir, ShortcutDBFilename), nil
}

// MemoryDBPath returns the absolute path of the persistent memory database.
func MemoryDBPath() (string, error) {
	dir, err := DataDir()
	if err != nil {
		return "", err
	}
	return filepath.Join(dir, MemoryDBFilename), nil
}
