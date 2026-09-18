package worker

import (
	"fmt"
	"log"
	"regexp"
	"strings"

	"github.com/azuredrive/aether/backend/classifier"
	"github.com/azuredrive/aether/backend/msgintent"
	"github.com/azuredrive/aether/backend/protocol"
)

// Cross-path task segmentation.
//
// routeTask tries a task against one path at a time — messaging, then
// automation, then conversation — but a task can genuinely ask for more than
// one: "text mom saying I'm on my way and open spotify" is a message and an
// automation step, not one or the other. Left unsplit, that sentence either
// gets swallowed whole into a message body (msgintent's body capture is
// greedy) or has its message half handed to the vision loop, which can only
// click and type — it has no notion of Contacts, ambiguity, or the send
// confirmation that runMessaging exists to enforce.
//
// segmentTask splits a task into the independent instructions it contains,
// so each one reaches routeSegment — today's whole-task routing logic,
// unchanged — on its own. The split has to be conservative: a message body
// is free text and may legitimately contain "and" or "then", so a wrong
// split truncates what gets sent to a real person, which is worse than not
// splitting at all. Under-splitting just reproduces today's behaviour for
// the glued-together remainder.

// segmentSeparatorRE finds a connective that might begin a new, independent
// instruction: a comma, "and", or "then" — a comma may also consume its own
// following connective (", then open Notes").
//
// Shape matches planner.separatorRE by hand, not by shared symbol: this
// package's needs are a strict subset of that one (no bare-run splitting,
// see looksLikeNewSegment), so exporting it would widen planner's public
// surface for a single partial use. Duplication-with-a-cross-reference is
// the established trade-off here already — commandVerbs/strongVerbs are
// hand-kept in sync across planner.go and routing.go, and msgintent's prefix
// constant is textually identical to routing.go's commandPrefix.
var segmentSeparatorRE = regexp.MustCompile(`(?i)(\s*,\s*(?:and\s+|then\s+)?|\s+(?:and|then)\s+(?:then\s+)?)`)

// looksLikeNewSegment reports whether tail is worth routing on its own
// rather than being folded into whatever precedes it.
//
// Reuses the two gates that already answer this question for their own
// paths — IsAutomationTask and msgintent.LooksLikeSendRequest — instead of a
// third verb list that could drift from both. Deliberately not
// worthAskingAboutAutomation's model-assisted stage: the splitter stays free
// and synchronous, so a tail only a model would recognise as automation is
// left glued to what precedes it. That is the safe direction — routeSegment
// still classifies the whole glued fragment the ordinary way once it is a
// segment, so nothing is lost, only left for the existing per-path logic to
// resolve exactly as it does today.
func looksLikeNewSegment(tail string) bool {
	tail = strings.TrimSpace(tail)
	return tail != "" && (IsAutomationTask(tail) || msgintent.LooksLikeSendRequest(tail))
}

// segmentTask splits task into the independent instructions it contains.
//
// Mirrors planner.splitOnConnectives's structure exactly: find every
// connective span, walk the alternating [fragment, separator, fragment, …]
// list it produces, and accumulate each fragment onto the current segment
// unless it looks like the start of a new one — in which case it starts a
// fresh segment instead. Deliberately missing planner's second pass
// (splitBareCommands, which splits a run of commands with no connective at
// all): that pass is precision-tuned for application names ("open the
// search folder" must not split mid-phrase) and does not generalise to
// arbitrary message-body prose, the one place in Aether where
// predictability matters most because the output is delivered verbatim
// under the user's name.
//
// A single-element result means nothing looked like a second instruction;
// routeTask treats that identically to an unsplit task.
func segmentTask(task string) []string {
	locs := segmentSeparatorRE.FindAllStringIndex(task, -1)
	if len(locs) == 0 {
		return []string{task}
	}

	// Rebuilt as the alternating [fragment, separator, fragment, …] list, the
	// same shape planner.splitOnConnectives produces and for the same reason:
	// the stitching below needs the separator text back verbatim to glue a
	// fragment onto what precedes it without losing the word between them.
	pieces := make([]string, 0, len(locs)*2+1)
	last := 0
	for _, loc := range locs {
		pieces = append(pieces, task[last:loc[0]], task[loc[0]:loc[1]])
		last = loc[1]
	}
	pieces = append(pieces, task[last:])

	segs := []string{pieces[0]}
	for i := 1; i+1 < len(pieces); i += 2 {
		separator, fragment := pieces[i], pieces[i+1]
		if looksLikeNewSegment(fragment) {
			segs = append(segs, fragment)
		} else {
			segs[len(segs)-1] += separator + fragment
		}
	}

	out := make([]string, 0, len(segs))
	for _, s := range segs {
		if trimmed := strings.TrimSpace(s); trimmed != "" {
			out = append(out, trimmed)
		}
	}
	if len(out) == 0 {
		return []string{task}
	}
	return out
}

// routeSegment is routeTask's whole-task routing logic — messaging, then
// automation, then conversation — applied to one piece of a possibly
// multi-segment task.
//
// The safety gate is not repeated here: it already ran once, over the
// original text, before segmentation, and segmentation only ever narrows a
// substring of text that gate already scanned.
func (w *Worker) routeSegment(task string) {
	// Does a native skill own this request outright?
	if intent, ok := msgintent.Extract(task, w.reason); ok {
		log.Printf("[aether] task routed to the messaging skill (%s)", intent.Source)
		w.addTurn("user", task)
		w.runMessaging(intent)
		return
	}

	// "No, not like that" — a complaint about the task that just finished.
	//
	// Ahead of everything, including the messaging skill: "no, use Mail
	// instead" opens with a correction and names an app, and routing it as a
	// request to send mail would act on the complaint rather than learn from
	// it. Harmless when nothing has just run — see handleCorrection.
	if w.handleCorrection(task) {
		return
	}

	// Has this been done before, and did it work?
	//
	// Ahead of the classifier on purpose. The classifier is a general model of
	// what a sentence looks like; this is evidence about what *this* request
	// actually is, on this machine. A phrasing Aether has carried out twice
	// successfully is something it does, whatever the general model thinks a
	// sentence of that shape usually is — and the classifier's failure mode
	// here is to answer a request to do something with a sentence about doing
	// it, which is the most annoying way to be wrong.
	//
	// Gated on the same bar as replay itself, so this only ever fires for a
	// process with a demonstrated record. One lucky run is not evidence.
	if w.knowsHowTo(task) {
		log.Print("[aether] task routed to AUTOMATION by what Aether has learned")
		w.addTurn("user", task)
		w.runAutomation(task)
		return
	}

	// Classify: conversation or automation? One trained model, in process.
	//
	// This was a live call to the 3B chat model behind a regex pre-filter.
	// On route_test.py — 117 messages written before the training data and
	// excluded from it — that pipeline scored 74.4% at ~270ms per message;
	// the model below scores 94.9% at 13µs and needs no server running.
	isAutomation := worthRoutingAsAutomation(task, classifier.Classify(task)) &&
		classifier.IsAutomation(task)

	if isAutomation {
		log.Print("[aether] task classified as: AUTOMATION")
		w.addTurn("user", task)
		w.runAutomation(task)
		return
	}

	log.Print("[aether] task classified as: CONVERSATION")
	w.runConversation(task)
}

// routeSegments runs each piece of a multi-segment task in order, folding
// every segment's terminal Response/Error into one final event.
//
// aether-protocol.md: "Events are one-at-a-time, never accumulated" — the
// frontend shows the latest event and keeps no history, so firing a Response
// per segment would only flicker, each overwriting the last before it could
// be read. Response/Error are captured rather than forwarded (see
// captureSegment) and joined into exactly one emission here. Status,
// Progress, ConfirmRequest and HideWindow still fire live per segment —
// those already fire multiple times per single task today (automation.go's
// phases) and are how the user watches a segment in progress, including the
// confirmation prompt a message segment still blocks on.
//
// The kill switch is checked before starting each segment, not mid-segment —
// each path already handles its own kill-responsiveness exactly as it does
// for a single-segment task today. On kill, no new segment starts, but
// whatever was already captured is still emitted: silently dropping a
// completed segment's outcome because a later one was cancelled would hide
// real progress from the user.
func (w *Worker) routeSegments(segments []string) {
	var outcomes []string
	anyFailed := false

	for i, seg := range segments {
		if w.killed() {
			break
		}
		if i > 0 {
			w.emit(protocol.Status(fmt.Sprintf("Part %d of %d …", i+1, len(segments))))
		}
		text, failed := w.captureSegment(seg)
		if text != "" {
			outcomes = append(outcomes, text)
		}
		anyFailed = anyFailed || failed
	}

	if len(outcomes) == 0 {
		return
	}
	joined := strings.Join(outcomes, "\n\n")
	if anyFailed {
		w.emit(protocol.Errorf("%s", joined))
	} else {
		w.emit(protocol.Response(joined))
	}
}

// captureSegment runs routeSegment for one segment, forwarding every live
// event except the terminal Response/Error, which is captured and returned
// as text instead of forwarded — see routeSegments.
//
// Safe to swap w.emit without a mutex: it is only ever read or written from
// the run() goroutine's own call tree. Cancel and Confirm, which answer from
// a different goroutine, touch only w.dispatch.Kill() and
// w.confirm/w.confirmMu — never w.emit. The same install-a-hook-then-defer-
// its-teardown shape already covers w.confirm in askConfirmation.
func (w *Worker) captureSegment(task string) (text string, failed bool) {
	real := w.emit
	w.emit = func(e protocol.Event) {
		switch e.Event {
		case protocol.EventResponse:
			text = e.Text
		case protocol.EventError:
			text, failed = e.Text, true
		default:
			real(e)
		}
	}
	defer func() { w.emit = real }()

	w.routeSegment(task)
	return text, failed
}
