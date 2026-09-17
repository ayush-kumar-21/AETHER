package worker

import (
	"log"
	"regexp"
	"strings"

	"github.com/azuredrive/aether/backend/claims"
	"github.com/azuredrive/aether/backend/classifier"
	"github.com/azuredrive/aether/backend/config"
	"github.com/azuredrive/aether/backend/facts"
	"github.com/azuredrive/aether/backend/llm"
	"github.com/azuredrive/aether/backend/memory"
	"github.com/azuredrive/aether/backend/protocol"
	"github.com/azuredrive/aether/backend/rag"
)

// intentPrompt maps a classified intent to its targeted system prompt.
//
// The point of classifying first is this table: knowing the message is a
// thank-you rather than a question means the model gets a single-example prompt
// instead of a long multi-example one it may misread.
var intentPrompt = map[classifier.Intent]string{
	classifier.Greeting:        config.PromptGreeting,
	classifier.Wellbeing:       config.PromptWellbeing,
	classifier.Identity:        config.PromptIdentity,
	classifier.Capabilities:    config.PromptCapabilities,
	classifier.Acknowledgement: config.PromptAcknowledgement,
	classifier.Farewell:        config.PromptFarewell,
	classifier.GeneralChat:     config.PromptGeneralChat,
}

// runConversation answers the user in words — no screenshot, no automation.
//
// Two engines answer here, chat first and reasoning as the fallback. Both run
// locally, so a failure is the server being down or the model never having
// been pulled — reported rather than guessed around.
//
// Conversation is stateless at the prompt level. An earlier version replayed
// the whole exchange back into every request, and the model answered "I don't
// know" to everything once the history grew past a few turns — the unrelated
// context crowded out the question. The budgets are still deliberately tight
// for that reason, even though the model behind them is now a much larger one.
//
// Continuity comes from the memory store instead, whose recall is capped at a
// handful of relevant facts and the last few turns, so the prompt never grows
// into the wall of unrelated history that broke the model here before.
func (w *Worker) runConversation(task string) {
	// 0. Instructions *about* memory are answered from the store directly.
	//    Asking a model to recite its own database would only invite it to
	//    embellish, and these answers must be exact.
	if command := facts.DetectCommand(task); command.Action != facts.None {
		if w.handleMemoryCommand(command) {
			return
		}
	}

	// 1. Classify deterministically — no model needed.
	intent := classifier.Classify(task)
	systemPrompt, ok := intentPrompt[intent]
	if !ok {
		systemPrompt = config.PromptGeneralChat
	}
	log.Printf("[aether] conversation intent classified as: %s", intent)

	// 1b. Snapshot the transcript *before* the current message joins it. Logged
	//     first, the question the model is about to answer also appears in its
	//     own "earlier in this conversation" block — which wastes a tight
	//     budget and reads as though it had already been answered.
	priorTurns := ""
	if intent == classifier.GeneralChat && w.memory != nil {
		priorTurns = w.memory.RenderTurns(config.MemoryTurnsInjected * 2)
	}

	// 1c. Learn before answering, so "my name is X, what's my name?" in a
	//     single message still resolves.
	w.addTurn("user", task)
	learned := w.learnFromTask(task)

	// A bare statement of fact gets a direct confirmation — but only when there
	// is no question attached, since that still needs answering.
	if len(learned) > 0 && !facts.ContainsQuestion(task) {
		ack := acknowledge(learned)
		w.addTurn("assistant", ack)
		w.emit(protocol.Response(ack))
		return
	}

	// 1d. Prepend recall. Prepended rather than appended because every
	//     conversational prompt ends with the JSON format rule, and that rule
	//     has to stay the last thing the model reads.
	if block := w.recallBlock(task, priorTurns); block != "" {
		systemPrompt = block + "\n\n" + systemPrompt
	}

	// 2a. GENERAL_CHAT: retrieve live evidence BEFORE choosing an engine.
	//
	// Retrieval is deliberately independent of which model answers. A factual
	// question deserves verified sources whichever engine is configured, and
	// citations are what let the user check the answer rather than take the
	// model's word for it.
	//
	// Personal messages are excluded: they are answered from memory, and the
	// web has nothing to say about the user's own sister or flight. Two
	// separate signals suppress it — phrasing catches the possessive cases ("my
	// sister is Priya"), and a memory hit catches the rest, since "what am I
	// allergic to" and "do I need a visa for Japan" are indistinguishable by
	// grammar and differ only in whether Aether was ever told the answer.
	var ragResult *rag.Result
	if intent == classifier.GeneralChat {
		switch {
		case facts.AboutThisConversation(task):
			// A question about the exchange so far has its answer in the
			// transcript and none on the internet. Without this it was searched
			// for: "what was my previous question" came back with an
			// explanation of the parliamentary motion of that name, cited.
			log.Print("[aether] question about this conversation — answering from the transcript, skipping web search")
		case facts.IsPersonal(task), w.memory != nil && w.memory.HasRelevantFact(task):
			log.Print("[aether] personal message — answering from memory, skipping web search")
		// A second trigger beside wantsWebSearch rather than a wider regex.
		// That function's comment argues specifically for narrowness — the
		// safe direction to be wrong in is under-triggering — and widening it
		// would relitigate that decision instead of adding a
		// differently-motivated gate next to it. This one fires on a checkable
		// claim: a false premise answered from model knowledge alone is the
		// case with no other guard.
		case wantsWebSearch(task), len(claims.Detect(task)) > 0:
			result := w.retrieveContext(task, priorTurns)
			ragResult = &result
		default:
			// Ordinary chat does not pay for a search it never asked for. A
			// factual-sounding question still gets answered — from the
			// model's own knowledge, honestly unverified, exactly like the
			// offline case already reads — unless the message itself asks to
			// look something up (wantsWebSearch), which is what "Ask Aether
			// (Web search)" and its "search the web for …" prefill exist for.
			log.Print("[aether] casual chat — answering without a web search")
		}
	}

	userContent := task
	if ragResult != nil {
		userContent = groundPrompt(task, *ragResult)
	}

	// 2b. Being offline is no longer terminal: the model runs on this machine,
	//     so an unreachable network costs the *evidence*, not the answer.
	//     groundPrompt has already folded rag.OfflineFallback into userContent
	//     above, which is what tells the model to answer only if confident and
	//     to say plainly that nothing was verified.
	//
	// 2c. The order depends on the intent — see enginesFor.
	//
	// Whichever runs second is a genuine fallback rather than a retry: a model
	// with different weights is a different attempt, which is the one case
	// where trying again is worth the wait.
	engines := w.enginesFor(intent)

	messages := []llm.Message{
		llm.TextMessage("system", systemPrompt),
		llm.TextMessage("user", userContent),
	}

	for position, engine := range engines {
		if !engine.Available() {
			continue
		}
		if position > 0 {
			w.emit(protocol.Status("Trying again …"))
		}
		action := engine.Infer(messages, true, config.ConversationMaxTokens)
		reply := replyText(action)
		if !llm.IsFailureReply(reply) {
			log.Printf("[aether] conversation answered by %s", engine.Model())
			w.emitGrounded(reply, ragResult)
			return
		}
		log.Printf("[aether] %s did not answer this turn", engine.Model())
	}

	w.emit(protocol.Errorf("%s", "I couldn't reach the language model. Check that "+
		"`ollama serve` is running and the configured model has been pulled."))
}

// enginesFor puts the right model first for the question being asked.
//
// Both engines still run if the first produces nothing, so this changes which
// model *usually* answers rather than what is reachable. That distinction is
// the whole reason it matters: the fallback only fires on an outright
// failure, and the failure being guarded against here is not an error — it is
// a small model producing a fluent, wrong answer that no automatic check can
// catch.
//
// Measured, with llama3.2:3b answering everything first: asked "are you
// conscious?" it repeated the persona's own instructions back verbatim,
// second-person pronouns and all, and asked "who are you?" it claimed in one
// sentence to send messages and in the next to be unable to. Neither reply is
// a failure by IsFailureReply, so the 7B reasoner was never consulted about
// either.
//
// The split is by what a wrong answer costs, not by how hard the question
// looks:
//
//   - Greeting, acknowledgement, farewell are reflexes. There is no wrong
//     answer to "thanks", and these are the messages where latency is most
//     noticeable because there is nothing else to wait for.
//   - Everything else makes a claim — about what Aether is, what it can do,
//     or about the world. A confident wrong answer there is the kind the user
//     finds out about later, so it gets the better model first and the extra
//     second that costs.
func (w *Worker) enginesFor(intent classifier.Intent) []*llm.Client {
	switch intent {
	case classifier.Greeting, classifier.Acknowledgement, classifier.Farewell:
		return []*llm.Client{w.chat, w.reason}
	default:
		return []*llm.Client{w.reason, w.chat}
	}
}

// replyText pulls the answer out of an action object, falling back to the
// reasoning field.
//
// A model that returned only its reasoning still said something useful, and
// showing it beats showing nothing.
func replyText(action map[string]any) string {
	if text, ok := action["text"].(string); ok && strings.TrimSpace(text) != "" {
		return text
	}
	if reasoning, ok := action["reasoning"].(string); ok && strings.TrimSpace(reasoning) != "" {
		return reasoning
	}
	return "..."
}

// ---------------------------------------------------------------------------
// Retrieval
// ---------------------------------------------------------------------------

// wantsWebSearchRE matches the phrasings that ask, unambiguously, for a
// web-grounded answer rather than an ordinary conversational one.
//
// This is also skills.dart's prefill for the "Ask Aether (Web search)"
// card — "search the web for …" — so picking that card and finishing the
// sentence satisfies the gate by construction. If the phrase there ever
// changes, this has to change with it, the same hand-kept-in-sync
// relationship the rest of Aether already has between a skill's prefill and
// the verb it routes on (see skills.dart's own package doc).
//
// Deliberately narrow: the safe direction to be wrong in is under-triggering
// a search, not over-triggering one. A genuinely time-sensitive question
// asked without one of these cues still gets answered — from the model's own
// knowledge, honestly unverified (see groundPrompt's ungrounded branch) —
// rather than a search nobody asked to pay the latency for.
var wantsWebSearchRE = regexp.MustCompile(
	`(?i)search\s+the\s+web|\blook\s+(?:it|that|this)\s+up\b|\bgoogle\s+(?:it|that|this)\b`)

// wantsWebSearch reports whether task explicitly asks for a web-grounded
// answer.
//
// GeneralChat used to trigger a live search for nearly every factual-sounding
// message routed here, including casual chat that only happened to mention a
// fact. A search is opt-in now: this deterministic gate, or nothing — the
// same "regex first, and a narrow one" idiom the rest of Aether already
// applies to messaging and automation.
func wantsWebSearch(task string) bool {
	return wantsWebSearchRE.MatchString(task)
}

// retrieveContext fetches live, reliability-filtered web evidence.
//
// priorTurns is the conversation *without* the current message — the snapshot
// runConversation already takes for the prompt. Passed in rather than read
// here, because by this point the current message has been logged, and letting
// the resolver see the question it is resolving is how "how do I tune it"
// resolves to itself.
func (w *Worker) retrieveContext(task, priorTurns string) rag.Result {
	w.emit(protocol.Status("Searching…"))

	if !w.rag.CheckConnectivity() {
		log.Print("[aether] offline — answering without web verification")
		return rag.Result{Context: rag.OfflineFallback(), Online: false}
	}

	result := w.rag.Retrieve(w.searchSubject(task, priorTurns))
	log.Printf("[aether] RAG context: %d chars, %d sources, corroborated=%v",
		len(result.Context), len(result.Sources), result.Corroborated())
	return result
}

// searchSubject works out what the user is actually asking about.
//
// Two stages, the shape used everywhere else here: a regex notices that a
// message leans on the conversation, and only then does a model say what it
// leans on. The regex cannot resolve a pronoun and the model call is not worth
// paying on every self-contained question, so neither stage does the other's
// job.
//
// Falls back to the message itself whenever anything is missing — no
// transcript, no model, a failed call. That is the behaviour this replaced, so
// the worst case is what used to happen every time.
func (w *Worker) searchSubject(task, priorTurns string) string {
	if priorTurns == "" || !rag.ContextDependent(task) {
		return task
	}
	resolved, ok := w.chat.ResolveQuery(task, priorTurns)
	if !ok || strings.EqualFold(strings.TrimSpace(resolved), strings.TrimSpace(task)) {
		return task
	}
	log.Printf("[aether] resolved %q against the conversation → %q", task, resolved)
	return resolved
}

// groundPrompt wraps task in retrieval evidence plus rules for using it
// honestly.
//
// The previous instruction was "do NOT contradict" the search results, which is
// the wrong failure mode in both directions: it forced agreement with a single
// snippet that might be wrong, and it said nothing about what to do when the
// snippets simply did not answer the question — leaving the model free to fall
// back on memory while the user read the answer as sourced.
//
// config.CorrectionRule closes both branches, the ungrounded one being the
// point: a false premise with no reachable evidence used to be answered as
// though it held. It sits before the closing shape instruction on the grounded
// branch, the same place respondJSONRule keeps for itself in the prompt file.
func groundPrompt(task string, result rag.Result) string {
	if !result.Grounded() {
		return "Question: " + task + "\n\n" + result.Context + "\n\n" +
			"No verified sources are available for this question. Answer only " +
			"if you are confident, and state plainly that the answer is " +
			"unverified. Do not invent sources, links, statistics, or dates.\n\n" +
			config.CorrectionRule
	}

	singleSourceNote := ""
	if !result.Corroborated() {
		singleSourceNote = "- Only one reliable source backs this. Say the answer rests " +
			"on a single source.\n"
	}

	return result.Context + "\n\nQUESTION: " + task + "\n\n" +
		"Write your own sentence answering the question from the evidence " +
		"above. Do not copy or list the source headings.\n" +
		"- Cite the source number in brackets after each fact, e.g. [1].\n" +
		"- If the evidence does not answer the question, say you could not " +
		"verify it. Do not fill the gap from memory.\n" +
		"- If the sources disagree, say so rather than picking one.\n" +
		singleSourceNote +
		"- Never invent a source, link, statistic, or date that is not above.\n" +
		"- If anything the user has told you contradicts this evidence, go " +
		"with the evidence and say plainly that the two disagree. The user " +
		"asserting something does not make it true.\n\n" +
		config.CorrectionRule + "\n\n" +
		`Example of the shape wanted: "Canberra has been the capital of ` +
		`Australia since 1913 [1]."`
}

// emitGrounded sends reply, appending the source list when the answer is
// grounded.
//
// The citations are what make the answer checkable — without them the user has
// only the model's word that the claim came from anywhere. Failures get no
// footer: sources under an error message imply the error was somehow
// researched, and the links are pure noise to someone whose question did not
// get answered.
func (w *Worker) emitGrounded(reply string, result *rag.Result) {
	if result != nil && result.Grounded() && !llm.IsFailureReply(reply) {
		if footer := result.CitationFooterFor(reply); footer != "" {
			reply = reply + "\n\n" + footer
		}
	}

	// Log the answer, not the citation footer — replaying a wall of URLs into
	// the next turn's context would crowd out the conversation.
	if !llm.IsFailureReply(reply) {
		w.addTurn("assistant", strings.SplitN(reply, "\n\nSources:", 2)[0])
	}

	w.emit(protocol.Response(reply))
}

// ---------------------------------------------------------------------------
// Persistent memory
// ---------------------------------------------------------------------------

// handleMemoryCommand answers a memory instruction directly.
//
// Returns false when the command was recognised but has nothing to act on, so
// the caller falls through to a normal reply rather than answering "I forgot
// that" about something never stored.
func (w *Worker) handleMemoryCommand(command facts.Command) bool {
	if w.memory == nil {
		return false
	}

	switch command.Action {
	case facts.RecallAll:
		stored := w.memory.AllFacts()
		if len(stored) == 0 {
			w.emit(protocol.Response("I haven't stored anything about you yet. Tell me " +
				`something like "my name is …" or "remember that …" and I'll keep it.`))
			return true
		}
		lines := make([]string, len(stored))
		for i, f := range stored {
			lines[i] = f.Render()
		}
		w.emit(protocol.Response("Here's what I remember:\n" + strings.Join(lines, "\n")))
		return true

	case facts.ForgetAll:
		count := len(w.memory.AllFacts())
		w.memory.Clear(true, true)
		noun := "facts"
		if count == 1 {
			noun = "fact"
		}
		w.emit(protocol.Response(strings.Join([]string{
			"Cleared everything I'd stored (", itoa(count), " ", noun,
			") and wiped the conversation log.",
		}, "")))
		return true

	case facts.ForgetOne:
		if removed := w.memory.ForgetMatching(command.Target); len(removed) > 0 {
			w.emit(protocol.Response("Forgotten — I no longer have your " + command.Target + "."))
			return true
		}
		log.Printf("[aether] nothing stored matched %q; treating as ordinary chat", command.Target)
		return false
	}

	return false
}

func itoa(n int) string {
	if n == 0 {
		return "0"
	}
	var digits []byte
	for n > 0 {
		digits = append([]byte{byte('0' + n%10)}, digits...)
		n /= 10
	}
	return string(digits)
}

// learnFromTask stores any durable facts the current message states.
//
// Returns only the facts that actually changed something, so restating a known
// fact does not produce a fresh "got it".
func (w *Worker) learnFromTask(task string) []facts.Fact {
	if w.memory == nil {
		return nil
	}
	var learned []facts.Fact
	for _, f := range facts.Extract(task) {
		if w.memory.Remember(f.Kind, f.Key, f.Value, f.Source) {
			learned = append(learned, f)
		}
	}
	return learned
}

// acknowledge phrases a confirmation that facts were stored.
//
// Written here rather than asked of the model: handed "my sister is Priya", a
// small model replies with a generic greeting and the user is left unsure
// whether anything was saved. A confirmation is also the only signal that
// Aether is retaining personal data, so it should not be at the mercy of
// sampling.
func acknowledge(learned []facts.Fact) string {
	parts := make([]string, 0, len(learned))
	for _, f := range learned {
		label := f.Key
		if i := strings.Index(label, "."); i >= 0 {
			label = label[i+1:]
		}
		label = strings.ReplaceAll(label, "_", " ")

		switch f.Kind {
		case "note":
			// Notes are stored verbatim in the user's own words, so the
			// pronouns have to flip to read back correctly: "remember my flight
			// is at 6" → "I'll remember that *your* flight is…".
			parts = append(parts, memory.ToSecondPerson(f.Value))
		case "preference":
			parts = append(parts, "you "+f.Value)
		default:
			parts = append(parts, "your "+label+" is "+f.Value)
		}
	}

	if len(parts) == 1 {
		return "Got it — I'll remember that " + parts[0] + "."
	}
	return "Got it — I'll remember that " + strings.Join(parts, ", and ") + "."
}

// recallBlock builds the memory context injected into this turn's system
// prompt.
//
// Facts are offered for every conversational intent — a greeting is exactly
// where using the user's name matters — and are read here rather than passed
// in, so anything just learned from this message is included.
//
// priorTurns is the already-rendered transcript, captured by the caller before
// the current message was logged. It is empty for every intent but GENERAL_CHAT:
// replaying history into a one-shot "reply to this greeting" prompt is what
// previously derailed the model.
func (w *Worker) recallBlock(task, priorTurns string) string {
	var parts []string
	if block := w.recall(task); block != "" {
		parts = append(parts, block)
	}
	if priorTurns != "" {
		parts = append(parts, priorTurns)
	}
	return strings.Join(parts, "\n\n")
}

// summarisePage condenses one retrieved page against the question that caused
// it to be fetched.
//
// The fast chat model, not the reasoning one: this runs once per source and
// sits between the user pressing enter and any text appearing, which is where
// latency is felt most. Condensing is also the job a small model is genuinely
// good at — the page is right there, and nothing has to be recalled or
// inferred.
//
// Returns "" on any failure, which the caller reads as "fall back to picking
// passages": a summariser that could not answer must cost the source its
// summary, never its evidence.
func (w *Worker) summarisePage(question, page string) string {
	if !w.chat.Available() || strings.TrimSpace(page) == "" {
		return ""
	}

	reply := w.chat.Infer([]llm.Message{
		llm.TextMessage("system",
			"You condense one web page against one question. Report only what "+
				"this page actually says about it — no outside knowledge, no "+
				"guessing at what it might mean. If the page does not address "+
				"the question, say exactly that in one line. Never invent a "+
				"fact, a figure or a date that is not in the text."),
		llm.TextMessage("user", "QUESTION: "+question+"\n\nPAGE:\n"+page+
			"\n\nWhat does this page say about the question? Six sentences at most."),
	}, false, config.ConversationMaxTokens)

	text := replyText(reply)
	if llm.IsFailureReply(text) {
		return ""
	}
	return text
}
