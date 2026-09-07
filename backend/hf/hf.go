// Package hf is the Groq Inference client.
//
// Ported from aether/hf_thinker.py (originally a Hugging Face client — the
// name stuck after the backing vendor changed, since every caller already
// spells it this way). One client, one model per instance. The worker builds
// three of them — vision, reasoning and chat — and routes each job to the one
// whose model suits it. Nothing here knows about that split: every method is
// written against whichever model this instance was given, and the vision
// path simply requires that it be a multimodal one.
//
// The client holds every job rather than one type per role because Groq
// speaks a single dialect for all of them. It absorbed the vision and
// planning methods that used to live in a separate Google client for the same
// reason: a second vendor's client would have been the same code with a
// different base URL.
//
// net/http only, every method degrading to a zero value when the token is
// absent or the call fails, and the caller free to fall back. Nothing here
// returns an error to be handled: the callers are a worker goroutine and a
// desktop automation loop, and neither is positioned to do anything useful with
// a transport failure beyond taking the other path.
//
// # Privacy notice
//
// With GROQ_API_KEY set, prompts — and, on the vision path, a PNG of the
// entire primary display — are sent to Groq. Aether has no local model to
// fall back to, so without the key it cannot converse or read the screen at
// all.
package hf

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"log"
	"math/rand/v2"
	"net/http"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/azuredrive/aether/backend/config"
	"github.com/azuredrive/aether/backend/dispatch"
	"github.com/azuredrive/aether/backend/sys"
)

// Message is one chat-completions message. Content is a string for a text turn
// and a []any of content parts for the vision turn, which is why it is not
// typed more narrowly.
type Message struct {
	Role    string `json:"role"`
	Content any    `json:"content"`
}

// TextMessage builds an ordinary text turn.
func TextMessage(role, content string) Message {
	return Message{Role: role, Content: content}
}

// warnedMissingToken is process-wide, because the missing token is a property
// of the process rather than of a client. Three clients are built at startup
// and the warning is identical for all of them — printed three times it reads
// like three separate faults.
var warnedMissingToken sync.Once

// Client talks to the router for one model.
type Client struct {
	model string
	token string
	http  *http.Client
	// endpoint overrides the router URL. Empty means the real one.
	endpoint string
}

// url is where this client posts.
func (c *Client) url() string {
	if c.endpoint != "" {
		return c.endpoint
	}
	return baseURL
}

// New returns a client for model. An empty model means the default slot.
func New(model string) *Client {
	if model == "" {
		model = config.HFModel()
	}
	c := &Client{
		model: model,
		token: config.Token(),
		// One client, so connections are pooled across the many calls a single
		// vision run makes. Per-request timeouts are applied with a context
		// rather than here, because the vision path needs a longer one.
		http: &http.Client{},
	}
	if c.token != "" {
		log.Printf("[aether] Groq: key found — remote inference is ENABLED (%s)", model)
	} else {
		warnedMissingToken.Do(func() {
			log.Printf("[aether] Groq: no key set (tried %s). Aether can still run "+
				"deterministic automation, but it cannot converse or see.",
				strings.Join(config.TokenEnv, ", "))
		})
	}
	return c
}

// NewWithEndpoint returns a client aimed at endpoint instead of the router.
//
// This exists for tests in other packages — the vision loop is the most
// intricate thing in this backend and deserves to be exercised end to end, and
// the only way to do that without a network is to point a real client at a
// local server. A test hook rather than an interface: there is exactly one
// implementation of this client, and inventing a second one to satisfy a mock
// would be more machinery than the four lines below.
func NewWithEndpoint(model, token, endpoint string) *Client {
	return &Client{model: model, token: token, http: &http.Client{}, endpoint: endpoint}
}

// Available reports whether a token is set and the router can be called.
func (c *Client) Available() bool { return c != nil && c.token != "" }

// Model is the model id this client was built for.
func (c *Client) Model() string { return c.model }

// ---------------------------------------------------------------------------
// Conversation
// ---------------------------------------------------------------------------

// ErrorPrefix begins every reply that is an engine failure rather than an
// answer.
//
// Infer reports failures through the same text field a real answer arrives in,
// because every caller displays that field. This constant is how a caller tells
// the two apart — see IsFailureReply.
const ErrorPrefix = "Error:"

// IsFailureReply reports whether reply is an engine error rather than an
// answer.
func IsFailureReply(reply string) bool {
	return strings.HasPrefix(strings.TrimSpace(reply), ErrorPrefix)
}

// Infer runs messages and returns the parsed action object.
//
// Failures come back through the returned object's "text" field rather than as
// an error, because that field is what the caller displays either way.
func (c *Client) Infer(messages []Message, wantJSON bool, maxTokens int) map[string]any {
	raw, ok := c.complete(messages, maxTokens, wantJSON, config.HFRequestTimeout)
	if !ok {
		return map[string]any{
			"action":    "respond",
			"text":      ErrorPrefix + " could not reach the language model.",
			"reasoning": "inference failed",
		}
	}

	candidate := stripFence(raw)
	for _, attempt := range []string{candidate, firstJSONObject(candidate)} {
		if attempt == "" {
			continue
		}
		var parsed any
		if err := json.Unmarshal([]byte(attempt), &parsed); err != nil {
			continue
		}
		if obj, ok := parsed.(map[string]any); ok {
			return obj
		}
	}

	// Not JSON at all. The model still answered, and for a conversational turn
	// its prose is exactly what the user should see — discarding it as a parse
	// failure would be throwing away the reply.
	log.Print("[aether] HF reply was not JSON; treating it as prose")
	return map[string]any{
		"action":    "respond",
		"text":      strings.TrimSpace(raw),
		"reasoning": "plain-text reply",
	}
}

// Chat sends a conversational message and returns the text reply.
func (c *Client) Chat(systemPrompt, userMessage string) (string, bool) {
	if !c.Available() {
		return "", false
	}
	return c.complete([]Message{
		TextMessage("system", systemPrompt),
		TextMessage("user", userMessage),
	}, config.HFMaxOutputTokens, false, config.HFRequestTimeout)
}

// ---------------------------------------------------------------------------
// Planning and routing (text only)
// ---------------------------------------------------------------------------

// PlanTask decomposes a complex task into ordered steps, or returns nothing.
//
// memory is the caller's recall block. Automation needs it as much as
// conversation does: "open my email" is unplannable without knowing which
// address that is.
//
// screen is what the desktop looks like right now — the frontmost app, what
// else is running, and the frontmost window's controls. Without it the plan is
// written blind, which is how "open Safari and search for X" came back as a
// Spotlight dance while Safari was already focused.
func (c *Client) PlanTask(task, memory, screen, shortcutsText string) []map[string]any {
	if !c.Available() {
		return nil
	}

	var b strings.Builder
	b.WriteString("You are an AI desktop automation planner. " +
		"Decompose the user's task into ordered, atomic action steps.\n" +
		"Each step must be a JSON object with fields:\n" +
		`  action: "launch" | "open_url" | "hotkey" | "type" | "click" | "scroll" | "wait" | "done" | "blocked"` + "\n" +
		`  text: string (app name for launch, address for open_url, key combo for hotkey, text to type, or done summary)` + "\n" +
		"  reasoning: string (brief explanation)\n" +
		"  x: integer (pixel X, only for click/scroll)\n" +
		"  y: integer (pixel Y, only for click/scroll)\n\n")
	b.WriteString(dispatch.LaunchReference() + "\n\n")
	// Looked up for this task on this OS rather than left to recall. A model
	// asked to remember shortcuts is confidently wrong across platforms, and a
	// wrong chord is not a no-op — it goes to whatever has focus and does
	// something else.
	if shortcutsText != "" {
		b.WriteString(shortcutsText + "\n\n")
	}
	b.WriteString(dispatch.HotkeyReference + "\n\n")
	if memory != "" {
		b.WriteString(memory + "\n\n")
	}
	if screen != "" {
		b.WriteString("THE SCREEN RIGHT NOW:\n" + screen + "\n\n")
	}
	b.WriteString("Task: " + task + "\n\n")
	b.WriteString("Work out what the words mean before you plan a keystroke:\n" +
		"- A name in the task is a thing — an app, a website, a file, a " +
		"button. Decide which, then use the way of reaching that kind of " +
		"thing. \"Open Roblox and search for friends\" is: launch the " +
		"Roblox app, then find its own search control. It is never: type " +
		`"Roblox and search for friends" into a launcher.` + "\n" +
		"- Only ever type into a launcher the name of the thing being " +
		"launched. Never a sentence, never a clause about what to do next.\n" +
		"- \"search\" means the search inside whatever is in front of you " +
		"unless the task says the web. Do not open a browser for it.\n" +
		"- Anything inside an app you cannot see yet — a button, a tab, a " +
		"menu — is not plannable from here. Stop the plan at the point the " +
		"app opens and leave the rest; the step that can see the screen " +
		"will take it from there.\n\n" +
		"Plan from the screen as it is, not from a clean desktop:\n" +
		"- Work in the frontmost app when it is already the right one; do " +
		"not reopen or re-launch it.\n" +
		"- An app in the running list is already open — switch to it " +
		"rather than launching it again.\n" +
		"- Click only elements listed above, at their listed coordinates. " +
		"Never invent a coordinate for something you cannot see.\n" +
		"- If the screen shows the task is already done, return a single " +
		`"done" step saying so.` + "\n" +
		"- Stop at the first step whose result you cannot predict from " +
		"what is on screen — a shorter plan that lands beats a long one " +
		"that guesses.\n" +
		`- End with a "done" step when the steps you listed genuinely finish ` +
		"the task, and leave it off when they do not. This is the only signal " +
		"that the job is complete: a plan that simply runs out is read as " +
		"\"there is more to do that you could not see\", and whatever is left " +
		"goes to the step that can look at the screen.\n" +
		`- End with "blocked" when the next step is one you cannot take at all ` +
		"— it needs a password, a payment, a CAPTCHA, a two-factor code, or a " +
		"decision only the user can make. Put what is blocking it in `text`, in " +
		"one plain sentence addressed to the user. This is different from " +
		"stopping early because you cannot predict a result: that just ends the " +
		"plan, this ends it *and says why*. List the steps you genuinely can " +
		"take before it, so the part that is possible can still be offered.\n\n" +
		config.ScopeDiscipline + "\n\n" +
		`Return ONLY a JSON object with a single key "steps" containing an array of step objects.` + "\n" +
		`Example: {"steps": [{"action":"hotkey","text":"cmd+space","reasoning":"Open Spotlight"}]}`)

	data := c.completeJSON(b.String(), "plan_task")
	if data == nil {
		return nil
	}

	// Only objects survive: the dispatcher reads every step by key, so a stray
	// string in the array would be a type error rather than one skipped step.
	rawSteps, _ := data["steps"].([]any)
	var steps []map[string]any
	for _, s := range rawSteps {
		if step, ok := s.(map[string]any); ok {
			steps = append(steps, step)
		}
	}
	if len(steps) == 0 {
		log.Printf("[aether] the model returned no usable steps for: %s", task)
		return nil
	}
	log.Printf("[aether] planned %d steps for task: %s", len(steps), task)
	return steps
}

// ClassifyAutomation decides whether task asks Aether to *do* something rather
// than to say something.
//
// Called only when the regex router declined and the message is not a question
// — the long tail no verb list can cover. "my downloads folder is a mess" is a
// desktop chore phrased as an observation; "I had a great day" is not. Nothing
// distinguishes them grammatically, which is why this is a model's job.
//
// The second return is false when the call failed. The caller treats that as
// "leave it in conversation", the safer default, since a chat answered as
// automation hides the bar and drives the mouse.
func (c *Client) ClassifyAutomation(task string) (verdict bool, ok bool) {
	if !c.Available() {
		return false, false
	}

	prompt := "Decide whether a message to a desktop assistant is asking it to " +
		"DO something on the computer, or to SAY something back.\n\n" +
		"true — anything that changes or inspects the machine: opening, " +
		"closing or switching apps; files and folders; system maintenance " +
		"(caches, trash, disk space, logs, updates); settings; browsing to " +
		"a page; clicking, typing or navigating inside an app. Also true " +
		"when the request is phrased as a complaint or an observation " +
		"about the machine's state that implies a fix.\n" +
		"false — questions, explanations, definitions, opinions, small " +
		"talk, statements about the user's own life, and anything asking " +
		"HOW to do a thing rather than asking for it to be done.\n\n" +
		"Examples:\n" +
		`  "my downloads folder is a mess" -> true` + "\n" +
		`  "the trash needs emptying" -> true` + "\n" +
		`  "I keep running out of disk space" -> true` + "\n" +
		`  "get roblox up and find my friends" -> true` + "\n" +
		`  "how do I empty the trash" -> false` + "\n" +
		`  "what is a cache" -> false` + "\n" +
		`  "my sister is called Priya" -> false` + "\n" +
		`  "I had a great day today" -> false` + "\n\n" +
		"Return ONLY a JSON object: " +
		`{"is_automation": true|false, "reasoning": "<one short sentence>"}` +
		"\n\nMessage: " + task

	data := c.completeJSON(prompt, "classify_automation")
	if data == nil {
		return false, false
	}

	value, isBool := data["is_automation"].(bool)
	if !isBool {
		log.Printf("[aether] classify_automation: no usable verdict in %s",
			clip(fmt.Sprint(data), 200))
		return false, false
	}

	route := "CONVERSATION"
	if value {
		route = "AUTOMATION"
	}
	reasoning, _ := data["reasoning"].(string)
	log.Printf("[aether] routed %q to %s — %s", task, route, clip(reasoning, 120))
	return value, true
}

// ExtractMessageIntent decides whether task asks Aether to send someone a
// message.
//
// Called only after the regex grammar has already declined, so this handles the
// long tail of phrasing. The prompt is deliberately conservative: the result
// decides what text reaches a real person, so an unsure model should say
// is_message false and let Aether fall back to ordinary chat.
func (c *Client) ExtractMessageIntent(task string) map[string]any {
	if !c.Available() {
		return nil
	}

	prompt := "You extract message-sending requests from a user's instruction to " +
		"their desktop assistant.\n\n" +
		"Return ONLY a JSON object with these fields:\n" +
		`  is_message: boolean — true ONLY if the user is telling the ` +
		"assistant to send a message to a specific person right now\n" +
		`  channel:   "imessage" for texts/messages, "email" for email` + "\n" +
		`  recipient: the person's name, phone number, or email address, ` +
		"exactly as the user wrote it\n" +
		`  subject:   email subject if the user gave one, else ""` + "\n" +
		`  body:      the message to send, in the user's own words, ` +
		"rewritten to first person as the sender would write it\n" +
		"  reasoning: one short sentence\n\n" +
		"Rules:\n" +
		"- Never invent a recipient or a body. If either is missing, set " +
		"is_message to false.\n" +
		"- Questions about messaging ('what should I text Dan?') are NOT " +
		"send requests.\n" +
		"- Requests aimed at the user themselves ('remind me', 'tell me a " +
		"joke') are NOT send requests.\n" +
		"- Do not add greetings, sign-offs, or padding to the body.\n\n" +
		"Examples:\n" +
		`  "shoot mom a quick note that I landed" → ` +
		`{"is_message":true,"channel":"imessage","recipient":"mom",` +
		`"subject":"","body":"I landed","reasoning":"text to mom"}` + "\n" +
		`  "what can you do?" → ` +
		`{"is_message":false,"channel":"imessage","recipient":"",` +
		`"subject":"","body":"","reasoning":"not a send request"}` + "\n\n" +
		"Instruction: " + task

	data := c.completeJSON(prompt, "extract_message_intent")
	if data == nil {
		return nil
	}
	log.Printf("[aether] message-intent extraction: is_message=%v recipient=%v",
		data["is_message"], data["recipient"])
	return data
}

// UnstickInteraction picks a UI element index from elementsText.
//
// The last resort on the text-only path: the screen could not be captured, so
// all that is left is the element list.
func (c *Client) UnstickInteraction(goal, elementsText string) (int, bool) {
	if !c.Available() {
		return 0, false
	}

	prompt := fmt.Sprintf(
		"You are picking a UI element to click to achieve this goal: %s\n\n%s\n\n"+
			"Reply with ONLY a JSON object: "+
			`{"index": <element_number>, "reasoning": "why"}`, goal, elementsText)

	data := c.completeJSON(prompt, "unstick_interaction")
	if data == nil {
		return 0, false
	}

	idx, ok := asInt(data["index"])
	if !ok {
		log.Printf("[aether] unstick_interaction: %v is not an index", data["index"])
		return 0, false
	}
	if idx < 0 {
		return 0, false
	}
	log.Printf("[aether] picked element index %d for goal: %s", idx, goal)
	return idx, true
}

// asInt coerces a model-supplied number the same way the dispatcher does.
func asInt(v any) (int, bool) {
	switch n := v.(type) {
	case bool:
		return 0, false
	case float64:
		return int(n), true
	case string:
		var f float64
		if _, err := fmt.Sscanf(strings.TrimSpace(n), "%g", &f); err != nil {
			return 0, false
		}
		return int(f), true
	default:
		return 0, false
	}
}

// ---------------------------------------------------------------------------
// Vision
// ---------------------------------------------------------------------------

// DecideNextAction reads the whole screen and chooses the single next action
// toward goal.
//
// Two views of the desktop go out together on every step, and they answer
// different questions:
//
//   - the screenshot shows what is actually in front of the user — which window
//     is on top, whether a sheet is blocking the control we want, whether the
//     last action did anything at all;
//   - the label list carries measured coordinates for every string the
//     platform's own text detection could read in that same frame.
//
// Asking for an element *index* rather than a pixel is what makes the result
// reliable: the model does the seeing, the detector does the aiming, and a
// misread produces the wrong button rather than a click at a coordinate that
// exists nowhere on screen. What the detector cannot see is anything with no
// text in it, which is why rule 2 below still exists.
//
// memory is the caller's recall block, so a step needing a detail the user gave
// earlier ("send it to my usual address") can use it instead of stopping to ask
// for something already known.
func (c *Client) DecideNextAction(goal string, shot sys.Screenshot,
	elementsText, shortcutsText, commandsText, history, memory string) map[string]any {
	if !c.Available() {
		return nil
	}

	var b strings.Builder
	fmt.Fprintf(&b, "You are Aether, driving a %s desktop by looking at its screen.\n\n",
		config.Platform)
	b.WriteString("GOAL: " + goal + "\n\n")
	if memory != "" {
		b.WriteString(memory + "\n\n")
	}
	b.WriteString(elementsText + "\n\n")
	if history != "" {
		b.WriteString("ALREADY TRIED THIS TASK:\n" + history + "\n\n")
	}
	b.WriteString("The image is the entire screen, not one window. Read it all " +
		"before answering: which window is frontmost and which are behind " +
		"it, the menu bar and dock, every open tab in a browser, the " +
		"contents of the pane you are looking at, whether a dialog or " +
		"sheet is covering things, whether anything is greyed out, and " +
		"whether the last action in the history actually changed " +
		"anything.\n" +
		"What you cannot see is not there to be used: an app that is not " +
		"running, a tab that is closed, a settings pane that is not open. " +
		"Open it as a step of its own before acting on it.\n\n" +
		"Choose exactly ONE next action and return ONLY this JSON object:\n" +
		`{"action":"launch"|"open_url"|"click"|"type"|"hotkey"|"scroll"|` +
		`"shell"|"done"|"ask",` + "\n" +
		` "index":<element number or null>,` + "\n" +
		` "x":<int or null>, "y":<int or null>,` + "\n" +
		` "text":"", "command":"", "reasoning":"",` + "\n" +
		` "expect":"<what this action should cause>",` + "\n" +
		` "prev_met":true|false|null}` + "\n\n")
	b.WriteString(dispatch.LaunchReference() + "\n\n")
	// Looked up for this task on this OS rather than left to recall. A model
	// asked to remember shortcuts is confidently wrong across platforms, and a
	// wrong chord is not a no-op — it goes to whatever has focus and does
	// something else.
	if shortcutsText != "" {
		b.WriteString(shortcutsText + "\n\n")
	}
	// Same reasoning, for the "shell" action: looked up rather than recalled,
	// because a model's memory of the right x-apple.systempreferences pane or
	// ms-settings: URI is exactly as unreliable as its memory of a shortcut, and
	// wrong here means a plausible-looking command the user is asked to approve.
	if commandsText != "" {
		b.WriteString(commandsText + "\n\n")
	}
	b.WriteString("RULES\n" +
		"0. \"expect\" is your prediction of what the screen will show " +
		"after this action — one short sentence, e.g. \"the Settings " +
		"window is frontmost\". On the NEXT step you will be shown the " +
		"result: set \"prev_met\" to true if what you predicted last time " +
		"actually happened, false if it did not, and null if you made no " +
		"prediction. Judge it honestly against the image — an unmet " +
		"expectation is how the run recovers instead of continuing down a " +
		"wrong branch.\n" +
		"   Both keys are REQUIRED in every reply. When ALREADY TRIED " +
		"shows a previous expectation, \"prev_met\" must be true or false, " +
		"never null and never omitted — saying in \"reasoning\" that the " +
		"last step failed while leaving \"prev_met\" out is the one thing " +
		"that stops the run noticing it is stuck.\n" +
		"1. To click or scroll, give the \"index\" of an entry from the " +
		"list above. Its coordinates were measured off the screen and are " +
		"exact — prefer this over guessing at pixels whenever the thing you " +
		"want has a label.\n" +
		"2. The list is text only. Use \"x\"/\"y\" when the target has no " +
		"words in it — a bare toolbar icon, a checkbox, a close button, an " +
		"image, a canvas — or when you can see it in the image but it is not " +
		"in the list.\n")
	fmt.Fprintf(&b, "   Give them on a NORMALISED 0-%d grid over the image, origin "+
		"top-left: x=0 is the left edge, x=%d the right edge, y=0 the "+
		"top, y=%d the bottom. So the exact centre of the screen is "+
		"x=%d, y=%d, whatever the real resolution is. Aether rescales "+
		"them to the display itself — do not use pixels.\n",
		config.VisionCoordGrid, config.VisionCoordGrid, config.VisionCoordGrid,
		config.VisionCoordGrid/2, config.VisionCoordGrid/2)
	b.WriteString("3. \"type\" puts \"text\" into whatever is focused. \"hotkey\" " +
		"presses a combination. Focus the right field first.\n")
	b.WriteString(dispatch.HotkeyReference + "\n")
	b.WriteString("4. For system maintenance — caches, trash, DNS, logs, disk space, " +
		"package managers, settings panes — prefer \"shell\" with the exact " +
		"command in \"command\" over clicking through menus, which is slow " +
		"and unreliable. If a SYSTEM COMMANDS block above names one for this " +
		"task, use it and replace any <placeholder> with the real value; " +
		"otherwise write the command yourself. The user is shown the command " +
		"and must approve it before it runs, so write it plainly and never " +
		"chain unrelated commands into one line.\n" +
		"5. Never repeat an action from the history that changed nothing. " +
		"If it did not work, do something different.\n" +
		"6. \"done\" only when the image shows the goal is actually " +
		"achieved. Put the summary in \"text\".\n" +
		"7. \"ask\" when you cannot tell how to proceed or the goal is " +
		"ambiguous. Put the question in \"text\". This is better than " +
		"guessing at a destructive action.\n")
	// Last, where it is read most closely.
	b.WriteString("\n" + config.ScopeDiscipline + "\n")

	messages := []Message{{
		Role: "user",
		Content: []any{
			map[string]any{"type": "text", "text": b.String()},
			// A data URI rather than a hosted URL: the capture lives in RAM and
			// is never written anywhere, so there is no URL to give.
			map[string]any{"type": "image_url", "image_url": map[string]any{
				"url": "data:image/png;base64," + shot.Base64,
			}},
		},
	}}

	raw, ok := c.complete(messages, config.HFVisionMaxOutputTokens, true,
		config.HFVisionRequestTimeout)
	if !ok {
		return nil
	}

	result := parseObject(raw, "decide_next_action")
	if result == nil {
		return nil
	}
	log.Printf("[aether] chose %v for goal %q: %v",
		result["action"], goal, result["reasoning"])
	return result
}

// ---------------------------------------------------------------------------
// Low-level REST caller
// ---------------------------------------------------------------------------

// completeJSON sends a single text prompt and parses the reply as an object.
func (c *Client) completeJSON(prompt, where string) map[string]any {
	raw, ok := c.complete([]Message{TextMessage("user", prompt)},
		config.HFMaxOutputTokens, true, config.HFRequestTimeout)
	if !ok {
		return nil
	}
	return parseObject(raw, where)
}

// baseURL is indirected so tests can point the client at a local server
// without a network.
var baseURL = config.HFAPIBaseURL

// complete POSTs an OpenAI-style chat completion and returns the reply text.
func (c *Client) complete(messages []Message, maxTokens int, wantJSON bool,
	timeout time.Duration) (string, bool) {
	if !c.Available() {
		return "", false
	}

	payload := map[string]any{
		"model":       c.model,
		"messages":    messages,
		"temperature": config.HFTemperature,
		"max_tokens":  maxTokens,
		"stream":      false,
		// Every prompt here asks for a terse JSON envelope with its own
		// "reasoning" field, so a thinking pass buys nothing and costs twice:
		// latency per step, and — measured on Qwen3.6 — a budget spent thinking
		// until finish_reason=length, which returns no envelope at all. Off,
		// the same call answered in 0.8 s and 24 tokens instead of 2.5 s and
		// 136.
		"reasoning_effort": "none",
	}
	if wantJSON && mentionsJSON(messages) {
		// The prompts already spell the envelope out in full, so this is a
		// belt-and-braces hint. json_object rather than a json_schema: schema
		// support varies by provider, and a request rejected for an unsupported
		// field is worse than a slightly looser reply.
		//
		// Gated on the prompt actually saying "json" because Groq rejects the
		// whole request otherwise: "'messages' must contain the word 'json' in
		// some form, to use 'response_format' of type 'json_object'". A prompt
		// that shows the envelope as {"query":"..."} without naming the format
		// looks complete and 400s every time — which is how the query resolver
		// shipped silently doing nothing, its failure indistinguishable from
		// "no rewrite needed". Dropping the hint costs a little strictness;
		// dropping the request costs the whole feature.
		payload["response_format"] = map[string]any{"type": "json_object"}
	}

	body, retryWithoutEffort := c.post(payload, timeout)
	if retryWithoutEffort {
		// Not every model behind the router takes reasoning_effort, and a slot
		// is meant to be swappable without touching code. Losing the
		// thinking-off hint costs latency; a 400 costs the whole step.
		delete(payload, "reasoning_effort")
		log.Printf("[aether] %s rejected reasoning_effort — retrying without it", c.model)
		body, _ = c.post(payload, timeout)
	}
	if body == nil {
		return "", false
	}

	var data struct {
		Choices []struct {
			FinishReason string `json:"finish_reason"`
			Message      struct {
				Content          string `json:"content"`
				ReasoningContent string `json:"reasoning_content"`
				Reasoning        string `json:"reasoning"`
			} `json:"message"`
		} `json:"choices"`
	}
	if err := json.Unmarshal(body, &data); err != nil {
		log.Printf("[aether] HF: failed to parse response JSON — %v", err)
		return "", false
	}
	if len(data.Choices) == 0 {
		log.Printf("[aether] HF: no choices in the response | %s", clip(string(body), 300))
		return "", false
	}

	choice := data.Choices[0]
	if text := strings.TrimSpace(choice.Message.Content); text != "" {
		return text, true
	}

	// The reasoning rides in a sibling field whose name is not standardised:
	// "reasoning_content" on some providers, "reasoning" on others. A thinking
	// model that spends its whole budget reasoning omits "content" entirely,
	// and the envelope is often still inside one of these.
	for name, value := range map[string]string{
		"reasoning_content": choice.Message.ReasoningContent,
		"reasoning":         choice.Message.Reasoning,
	} {
		if trimmed := strings.TrimSpace(value); trimmed != "" {
			log.Printf("[aether] HF reply had no content, only %s — using it. "+
				"finish_reason=%s", name, choice.FinishReason)
			return trimmed, true
		}
	}

	log.Printf("[aether] HF returned no answer text | finish_reason=%s", choice.FinishReason)
	return "", false
}

// mentionsJSON reports whether any message names the format, which Groq
// requires before it will accept response_format: json_object.
//
// Content is a string on a text turn and a slice of parts on the vision turn,
// so both shapes are walked rather than type-asserted to string.
func mentionsJSON(messages []Message) bool {
	for _, m := range messages {
		switch content := m.Content.(type) {
		case string:
			if strings.Contains(strings.ToLower(content), "json") {
				return true
			}
		case []any:
			for _, part := range content {
				if p, ok := part.(map[string]any); ok {
					if text, ok := p["text"].(string); ok &&
						strings.Contains(strings.ToLower(text), "json") {
						return true
					}
				}
			}
		}
	}
	return false
}

// post sends payload and reports the body, plus whether the one failure worth a
// second attempt *with a different payload* occurred: a 400 naming an argument
// the provider does not accept. Only the caller knows what to drop, so that one
// goes back up.
//
// The failures a *identical* retry fixes — Groq shedding load, Groq throttling
// — are handled here instead, so every caller gets them without knowing they
// exist. Everything else is logged and reported as no answer.
func (c *Client) post(payload map[string]any, timeout time.Duration) ([]byte, bool) {
	encoded, err := json.Marshal(payload)
	if err != nil {
		log.Printf("[aether] Groq: could not encode the request — %v", err)
		return nil, false
	}
	_, hasEffort := payload["reasoning_effort"]

	var slept time.Duration
	for attempt := 0; ; attempt++ {
		body, status, hinted := c.postOnce(encoded, timeout)

		if status == http.StatusOK {
			if attempt > 0 {
				log.Printf("[aether] Groq: %s answered on attempt %d after %s of backoff",
					c.model, attempt+1, slept.Round(time.Millisecond))
			}
			return body, false
		}

		text := string(body)
		// Match the *field name*, not the prose around it. This used to look for
		// three hand-collected phrasings, and Groq serves at least two that none
		// of them caught: llama-3.1-8b-instant says "`reasoning_effort` is not
		// supported with this model" ("not supported", never the one word
		// "unsupported"), and gpt-oss-120b — which does take the field, just not
		// the value "none" — says "`reasoning_effort` must be one of `low`,
		// `medium`, or `high`". Both 400s fell straight through to the generic
		// branch, so the whole turn failed and the user was told to check a key
		// that was fine.
		//
		// Every one of these errors names the field it is complaining about, and
		// the only reason we are here is that we sent it, so the name is the
		// reliable signal — and it cannot be broken by the next rewording.
		if status == http.StatusBadRequest && hasEffort &&
			strings.Contains(text, "reasoning_effort") {
			return nil, true
		}

		if !transient(status) || attempt >= config.HFMaxRetries {
			c.logFailure(status, text)
			return nil, false
		}

		// The provider's own hint wins when it sent one: it knows when its
		// limiter reopens, and guessing shorter only burns another attempt
		// against a limiter certain to refuse again.
		//
		// Deliberately *not* clamped to HFRetryMaxDelay — that cap belongs to
		// the delay this code invents, and applying it here silently rewrote
		// "come back in ten minutes" as "come back in eight seconds", which
		// spent every remaining attempt on a daily quota that had not moved.
		// A hint too long to honour fails the budget check below, which is the
		// correct answer to it.
		wait := hinted
		if wait <= 0 {
			wait = backoffDelay(attempt) // already capped at HFRetryMaxDelay
		}
		if slept+wait > config.HFRetryBudget {
			c.logFailure(status, text)
			log.Printf("[aether] Groq: out of retry budget for %s after %d attempts "+
				"(%s waited) — giving up on this call", c.model, attempt+1,
				slept.Round(time.Millisecond))
			return nil, false
		}

		log.Printf("[aether] Groq: %s is unavailable (HTTP %d) — retrying in %s "+
			"(attempt %d of %d)", c.model, status, wait.Round(time.Millisecond),
			attempt+2, config.HFMaxRetries+1)
		sleep(wait)
		slept += wait
	}
}

// postOnce is a single round trip. A status of 0 means the request never got an
// answer at all, which is deliberately *not* retried: a transport error is a
// machine that is offline or a timeout that already spent the full budget, and
// four more of those is four more minutes to reach the same conclusion.
func (c *Client) postOnce(encoded []byte, timeout time.Duration) (
	body []byte, status int, retryAfter time.Duration) {

	req, err := http.NewRequest(http.MethodPost, c.url()+"/chat/completions",
		bytes.NewReader(encoded))
	if err != nil {
		log.Printf("[aether] Groq: could not build the request — %v", err)
		return nil, 0, 0
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Authorization", "Bearer "+c.token)

	client := *c.http
	client.Timeout = timeout
	resp, err := client.Do(req)
	if err != nil {
		log.Printf("[aether] Groq network error: %v", err)
		return nil, 0, 0
	}
	defer resp.Body.Close()

	body, err = io.ReadAll(resp.Body)
	if err != nil {
		log.Printf("[aether] Groq: could not read the response — %v", err)
		return nil, 0, 0
	}
	return body, resp.StatusCode, parseRetryAfter(resp.Header)
}

// sleep is time.Sleep, indirected so the retry path can be tested without the
// suite actually waiting out four backoffs.
var sleep = time.Sleep

// transient reports whether the same request is worth sending again.
//
// 503 is Groq shedding load and 429 is its rate limiter; both say "not now"
// rather than "not this". 502 and 504 are the same answer from the gateway in
// front of it, and telling them apart would only mean a bug report the day one
// of them shows up instead of the other.
func transient(status int) bool {
	switch status {
	case http.StatusTooManyRequests,
		http.StatusBadGateway,
		http.StatusServiceUnavailable,
		http.StatusGatewayTimeout:
		return true
	}
	return false
}

// backoffDelay is exponential with equal jitter: half the delay fixed, half
// random.
//
// The jitter is not a nicety. A vision run makes these calls in a tight
// sequence and the conversation path has two engines behind one another, so
// without it every retry after a shared capacity wall lines up and hits the
// same reopening moment together.
func backoffDelay(attempt int) time.Duration {
	delay := config.HFRetryBaseDelay << attempt
	if delay > config.HFRetryMaxDelay {
		delay = config.HFRetryMaxDelay
	}
	half := int64(delay / 2)
	return time.Duration(half + rand.Int64N(half+1))
}

// parseRetryAfter reads the header a limiter sets, in either documented form:
// seconds (Groq sends fractional ones, "7.66") or an HTTP date.
func parseRetryAfter(header http.Header) time.Duration {
	raw := strings.TrimSpace(header.Get("Retry-After"))
	if raw == "" {
		return 0
	}
	if seconds, err := strconv.ParseFloat(raw, 64); err == nil && seconds > 0 {
		return time.Duration(seconds * float64(time.Second))
	}
	if when, err := http.ParseTime(raw); err == nil {
		if until := time.Until(when); until > 0 {
			return until
		}
	}
	return 0
}

// logFailure explains a status. Each of these has a different fix, and a bare
// "HTTP error" sends the reader to the wrong one. They are the failures that
// actually happen.
func (c *Client) logFailure(status int, text string) {
	switch status {
	case 0:
		return // postOnce already logged the transport error with its cause
	case http.StatusUnauthorized, http.StatusForbidden:
		log.Printf("[aether] Groq rejected the key (HTTP %d). Check GROQ_API_KEY "+
			"at https://console.groq.com/keys: %s", status, clip(text, 200))
	case http.StatusPaymentRequired:
		log.Printf("[aether] Groq is out of credits (HTTP 402). Check usage and billing "+
			"at https://console.groq.com/settings/billing to keep going: %s", clip(text, 200))
	case http.StatusTooManyRequests:
		log.Printf("[aether] Groq rate-limited this request (HTTP 429) and it did not "+
			"clear within the retry budget — the free tier's per-minute or per-day "+
			"limit was hit. It will recover on its own: %s", clip(text, 200))
	case http.StatusNotFound:
		log.Printf("[aether] Groq does not serve %q (HTTP 404). Check "+
			"https://console.groq.com/docs/models and pick another for that slot in "+
			"package config: %s", c.model, clip(text, 200))
	case http.StatusRequestEntityTooLarge:
		log.Printf("[aether] Groq refused the payload as too large (HTTP 413). "+
			"On the vision path this is the screenshot: %s", clip(text, 200))
	case http.StatusServiceUnavailable:
		log.Printf("[aether] Groq has no capacity for %q (HTTP 503) and it did not "+
			"clear within the retry budget. Check https://groqstatus.com, or set "+
			"AETHER_VISION_MODEL to a model under less load: %s", c.model, clip(text, 200))
	default:
		log.Printf("[aether] Groq HTTP error %d: %s", status, clip(text, 300))
	}
}

// ResolveQuery rewrites the user's latest message into a search query that
// stands on its own.
//
// The second stage of understanding a message, after the deterministic
// ContextDependent gate in package rag. A regex can notice that "how do I tune
// it" leans on something earlier; only a model can say what "it" was. Without
// this the literal words went to the search engine, and a follow-up about TCP
// slow start came back with five ways to tune a guitar, cited.
//
// Rewrite only, and the prompt says so three ways: the model must not answer
// the question, must not add facts, and must return a self-contained message
// unchanged. A query-resolution step that starts contributing knowledge is a
// step that can put something into the search that the user never asked about.
//
// Returns ok=false on any failure, which the caller reads as "search the
// original words" — the behaviour before this existed.
func (c *Client) ResolveQuery(message, transcript string) (string, bool) {
	if !c.Available() || strings.TrimSpace(transcript) == "" {
		return "", false
	}

	action := c.Infer([]Message{
		TextMessage("system",
			"You turn the user's latest message into a web search query that "+
				"stands on its own.\n\n"+
				"- Resolve what the message refers to using the conversation. "+
				`"how do I tune it", asked after a question about TCP slow `+
				`start, is a query about tuning TCP slow start — not about `+
				"guitars.\n"+
				"- If the latest message already stands on its own, return it "+
				"unchanged.\n"+
				"- Never answer the question. Never add a fact, a name or a "+
				"number that is not already in the conversation. Rewrite only.\n"+
				"- Keep it short: what someone would actually type into a "+
				"search box.\n\n"+
				`Reply with only this JSON object: {"query":"..."}.`),
		TextMessage("user", "CONVERSATION SO FAR:\n"+transcript+
			"\n\nLATEST MESSAGE: "+message),
	}, true, resolveQueryTokens)

	query, _ := action["query"].(string)
	query = strings.TrimSpace(query)
	if query == "" || IsFailureReply(query) {
		return "", false
	}
	// A resolved query is a search box's worth of words. Anything longer is the
	// model having answered the question instead of rewriting it, which would
	// put its own guess into the search that is supposed to check it.
	if len([]rune(query)) > maxResolvedQuery {
		log.Printf("[aether] ignoring an over-long resolved query (%d chars)", len([]rune(query)))
		return "", false
	}
	return query, true
}

const (
	// resolveQueryTokens is a search query's worth of output and no more.
	resolveQueryTokens = 120

	// maxResolvedQuery is the ceiling on a rewritten query, in runes.
	maxResolvedQuery = 240
)
