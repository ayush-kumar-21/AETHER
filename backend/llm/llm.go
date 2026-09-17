// Package llm is the local Ollama client.
//
// Ported from aether/hf_thinker.py — a remote client, since replaced by a
// model running on this machine. One client, one model per instance. The
// worker builds three of them — vision, reasoning and chat — and routes each
// job to the one whose model suits it. Nothing here knows about that split:
// every method is written against whichever model this instance was given,
// and the vision path simply requires that it be a multimodal one.
//
// The client holds every job rather than one type per role because Ollama's
// OpenAI-compatible endpoint speaks a single dialect for all of them.
//
// net/http only, every method degrading to a zero value when the call fails,
// and the caller free to fall back. Nothing here returns an error to be
// handled: the callers are a worker goroutine and a desktop automation loop,
// and neither is positioned to do anything useful with a transport failure
// beyond taking the other path.
//
// # Privacy notice
//
// Prompts — and, on the vision path, a PNG of the entire primary display —
// go to the local Ollama server named by config.OllamaBaseURL and nowhere
// else. If that server is not running, or the configured model was never
// `ollama pull`ed, Aether cannot converse or read the screen at all.
package llm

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
	"time"

	"github.com/azuredrive/aether/backend/config"
	"github.com/azuredrive/aether/backend/dispatch"
	"github.com/azuredrive/aether/backend/sys"
)

// Message is one turn in the conversation sent to /api/chat.
//
// Images are a field of their own rather than parts inside Content, which is
// where the OpenAI dialect puts them. Ollama's native API takes bare base64
// strings here — no "data:image/png;base64," prefix, and no content-part
// wrapper — and silently ignores an OpenAI-shaped image part, which is a
// vision model reading a prompt about a screenshot it was never actually
// shown.
type Message struct {
	Role    string `json:"role"`
	Content string `json:"content"`
	// Images carries raw base64 PNGs, omitted entirely on a text turn.
	Images []string `json:"images,omitempty"`
}

// TextMessage builds an ordinary text turn.
func TextMessage(role, content string) Message {
	return Message{Role: role, Content: content}
}

// ImageMessage builds the vision turn: a prompt plus the screenshot it is
// asking about.
func ImageMessage(role, content, imageBase64 string) Message {
	return Message{Role: role, Content: content, Images: []string{imageBase64}}
}

// Client talks to the local Ollama server for one model.
type Client struct {
	model string
	http  *http.Client
	// endpoint overrides the server URL. Empty means the real one.
	endpoint string
}

// url is where this client posts.
func (c *Client) url() string {
	if c.endpoint != "" {
		return c.endpoint
	}
	return baseURL()
}

// New returns a client for model. An empty model means the default slot.
func New(model string) *Client {
	if model == "" {
		model = config.DefaultModel()
	}
	c := &Client{
		model: model,
		// One client, so connections are pooled across the many calls a single
		// vision run makes. Per-request timeouts are applied with a context
		// rather than here, because the vision path needs a longer one.
		http: &http.Client{},
	}
	log.Printf("[aether] Ollama: %s @ %s", model, config.OllamaBaseURL())
	return c
}

// NewWithEndpoint returns a client aimed at endpoint instead of the server.
//
// This exists for tests in other packages — the vision loop is the most
// intricate thing in this backend and deserves to be exercised end to end, and
// the only way to do that without a network is to point a real client at a
// local server. A test hook rather than an interface: there is exactly one
// implementation of this client, and inventing a second one to satisfy a mock
// would be more machinery than the three lines below.
func NewWithEndpoint(model, endpoint string) *Client {
	return &Client{model: model, http: &http.Client{}, endpoint: endpoint}
}

// Available reports whether this client can be called at all, which since the
// move to a local server means only: is there a client.
//
// It is nil-safety, not a readiness check — nothing here can know whether
// Ollama is running or the model was ever pulled without making the call. The
// call itself is what reports that, through the ok=false every method already
// returns, so a caller that skips this guard degrades identically.
func (c *Client) Available() bool { return c != nil }

// Model is the model id this client was built for.
func (c *Client) Model() string { return c.model }

// MissingModels reports which of want the server does not have, so a caller
// can say so at startup instead of letting the first real task discover it.
//
// The failure this exists for is quiet and expensive: Ollama matches a model
// id exactly, tag included, so a slot set to "llama3.2" against a pulled
// "llama3.2:3b" answers 404 on every call. Nothing is wrong with the server,
// nothing is wrong with the config file, and the only symptom is that every
// task fails at the point it was going to be useful.
//
// A nil error with an empty slice means every wanted model is present. An
// error means the server could not be asked at all — a different problem, and
// the caller reports it differently.
func MissingModels(want []string, timeout time.Duration) ([]string, error) {
	client := &http.Client{Timeout: timeout}
	resp, err := client.Get(baseURL() + "/api/tags")
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("listing models: HTTP %d", resp.StatusCode)
	}

	var body struct {
		Models []struct {
			Name string `json:"name"`
		} `json:"models"`
	}
	if err := json.NewDecoder(resp.Body).Decode(&body); err != nil {
		return nil, fmt.Errorf("listing models: %w", err)
	}

	have := make(map[string]bool, len(body.Models))
	for _, m := range body.Models {
		have[m.Name] = true
	}

	var missing []string
	for _, name := range want {
		if !have[name] {
			missing = append(missing, name)
		}
	}
	return missing, nil
}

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
	raw, ok := c.complete(messages, maxTokens, wantJSON, config.RequestTimeout)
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
	log.Print("[aether] Ollama reply was not JSON; treating it as prose")
	return map[string]any{
		"action":    "respond",
		"text":      strings.TrimSpace(raw),
		"reasoning": "plain-text reply",
	}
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
		`  action: "launch" | "open_url" | "hotkey" | "type" | "click" | "scroll" | "search_files" | "wait" | "done" | "blocked"` + "\n" +
		`  text: string (app name for launch, address for open_url, key combo for hotkey, text to type, search terms for search_files, or done summary)` + "\n" +
		`  kind: string, only for search_files — one of "image", "pdf", "document", "audio", "folder"` + "\n" +
		`  path: string, only for search_files — a folder to search in ("Downloads", "Desktop", "Documents/Work"); omit to search the whole home directory` + "\n" +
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
		"- \"search\" means three different things and picking the wrong one " +
		"is a step that looks plausible and does nothing real:\n" +
		"    - Finding a file, photo, document or folder ON THIS COMPUTER " +
		"(\"find my vacation photos\", \"where's that PDF I downloaded\") " +
		"is `search_files` — a real filesystem query, not a click or a " +
		"keystroke. Never simulate this by opening an app's own Find " +
		"(Cmd+F) and typing into it; that searches inside one already-open " +
		"document or page, not the disk. Three separate fields, and " +
		"conflating them is the one mistake that matters here: `kind` is " +
		"WHAT you're looking for (image/pdf/document/audio/folder — never " +
		"put the file type as plain words in `text`), `path` is WHERE to " +
		"look (a folder mentioned in the task, e.g. \"Downloads\", " +
		"\"Desktop\" — never search *for* the folder's own name), and " +
		"`text` is any further search term beyond the kind, or empty if " +
		"there isn't one. \"find pdf files in my Downloads folder\" is " +
		"kind=\"pdf\", path=\"Downloads\", text=\"\" — NOT kind=\"folder\", " +
		"text=\"Downloads\", which searches for folders named Downloads " +
		"instead of the PDFs inside one.\n" +
		"    - Searching inside whatever is already in front of you (the " +
		"open document, the open web page) is the frontmost app's own find " +
		"— a hotkey, not search_files.\n" +
		"    - Only \"search the web for X\" means open a browser.\n" +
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
		`Example: {"steps": [{"action":"hotkey","text":"cmd+space","reasoning":"Open Spotlight"}]}` + "\n" +
		`search_files example, for "find pdf files in my Downloads folder": ` +
		`{"steps": [{"action":"search_files","kind":"pdf","path":"Downloads","reasoning":"Look for PDFs in Downloads"},` +
		`{"action":"done","text":"Found them.","reasoning":"Search ran; result is in the step history."}]}`)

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

// Decompose splits a goal into smaller goals, one level down.
//
// Not steps — PlanTask does steps. These are still goals, each of which may
// itself need splitting, which is what makes the caller's recursion possible:
// the model is asked one easy question repeatedly instead of one hard
// question once. "Set up my new laptop" does not decompose into keystrokes in
// a single pass, and a model asked for keystrokes anyway invents them.
//
// Returns nil when the goal is already as small as the model can make it. The
// caller reads nil as "this is a leaf" and stops — so a refusal to split is a
// normal answer here, not a failure.
func (c *Client) Decompose(goal string) []string {
	if !c.Available() {
		return nil
	}

	prompt := "Break a desktop task into a SHORT list of smaller sub-tasks.\n\n" +
		"Rules:\n" +
		"- Each sub-task is one thing to achieve, in plain English, in order.\n" +
		"- Do NOT write keystrokes, clicks or app names unless the task named them.\n" +
		"- Between 2 and 6 sub-tasks. Prefer fewer.\n" +
		"- If the task is already a single action, return an empty list.\n" +
		"- Never restate the task as its own sub-task.\n\n" +
		"Examples:\n" +
		`  "clean up my downloads folder" -> ["list what is in downloads", ` +
		`"decide which files are no longer needed", "delete those files"]` + "\n" +
		`  "click the send button" -> []` + "\n\n" +
		"Return ONLY a JSON object: " +
		`{"subtasks": ["<sub-task>", ...]}` +
		"\n\nTask: " + goal

	data := c.completeJSON(prompt, "decompose")
	if data == nil {
		return nil
	}

	raw, isList := data["subtasks"].([]any)
	if !isList {
		log.Printf("[aether] decompose: no usable subtasks in %s",
			clip(fmt.Sprint(data), 200))
		return nil
	}

	out := make([]string, 0, len(raw))
	for _, item := range raw {
		text, isString := item.(string)
		if !isString {
			continue
		}
		text = strings.TrimSpace(text)
		// A sub-task equal to its parent is the model declining to split while
		// appearing to comply. Taken at face value it is an infinite loop.
		if text == "" || strings.EqualFold(text, strings.TrimSpace(goal)) {
			continue
		}
		out = append(out, text)
	}
	if len(out) < 2 {
		// One sub-task is not a decomposition, it is a rewording — and a
		// reworded goal costs another full round of planning to learn nothing.
		return nil
	}
	return out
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
// visionActionSchema is the envelope both deciders must return.
//
// Shared rather than written twice: the two callers differ only in how the
// screen reaches them, and a field added to one copy and not the other is a
// step that parses fine and does the wrong thing.
const visionActionSchema = "Choose exactly ONE next action and return ONLY this JSON object:\n" +
	`{"action":"launch"|"open_url"|"click"|"type"|"hotkey"|"scroll"|` +
	`"shell"|"search_files"|"done"|"ask",` + "\n" +
	` "index":<element number or null>,` + "\n" +
	` "x":<int or null>, "y":<int or null>,` + "\n" +
	` "text":"", "command":"", "kind":"", "path":"", "reasoning":"",` + "\n" +
	` "expect":"<what this action should cause>",` + "\n" +
	` "prev_met":true|false|null}` + "\n\n"

// visionRules is the rule block both deciders carry, with the one section
// that legitimately differs passed in.
//
// aiming is rules 1 and 2 — how to say *where* to click. That is the only
// thing the two paths genuinely disagree about: a model holding the image can
// read a coordinate off it, and a model holding a description can only use
// what the description handed it. Everything else — the expect/prev_met
// contract, shortcuts, shell, search_files, the repetition and done/ask rules
// — is identical, and identical is what it has to stay.
func visionRules(aiming string) string {
	return "RULES\n" +
		"0. \"expect\" is your prediction of what the screen will show " +
		"after this action — one short sentence, e.g. \"the Settings " +
		"window is frontmost\". On the NEXT step you will be shown the " +
		"result: set \"prev_met\" to true if what you predicted last time " +
		"actually happened, false if it did not, and null if you made no " +
		"prediction. Judge it honestly — an unmet expectation is how the " +
		"run recovers instead of continuing down a wrong branch.\n" +
		"   Both keys are REQUIRED in every reply. When ALREADY TRIED " +
		"shows a previous expectation, \"prev_met\" must be true or false, " +
		"never null and never omitted — saying in \"reasoning\" that the " +
		"last step failed while leaving \"prev_met\" out is the one thing " +
		"that stops the run noticing it is stuck.\n" +
		aiming +
		"3. \"type\" puts \"text\" into whatever is focused. \"hotkey\" " +
		"presses a combination. Focus the right field first.\n" +
		dispatch.HotkeyReference + "\n" +
		"4. For system maintenance — caches, trash, DNS, logs, disk space, " +
		"package managers, settings panes — prefer \"shell\" with the exact " +
		"command in \"command\" over clicking through menus, which is slow " +
		"and unreliable. If a SYSTEM COMMANDS block above names one for this " +
		"task, use it and replace any <placeholder> with the real value; " +
		"otherwise write the command yourself. The user is shown the command " +
		"and must approve it before it runs, so write it plainly and never " +
		"chain unrelated commands into one line.\n" +
		"5. To find a file, photo, document or folder ON THIS COMPUTER, use " +
		"\"search_files\" — a real filesystem query, needing no approval. " +
		"Three separate fields: \"kind\" is WHAT you're looking for (one " +
		"of image, pdf, document, audio, folder — nothing else is " +
		"recognised; never put the file type as plain words in \"text\"), " +
		"\"path\" is WHERE to look (a folder named in the task, e.g. " +
		"\"Downloads\" or \"Desktop\"; omit for the whole home directory " +
		"— never search *for* the folder's own name), and \"text\" is any " +
		"further search term beyond the kind, or empty if there isn't one. " +
		"\"find pdf files in my Downloads folder\" is kind=\"pdf\", " +
		"path=\"Downloads\", text=\"\" — not kind=\"folder\", " +
		"text=\"Downloads\", which finds folders named Downloads instead " +
		"of the PDFs inside one. Never simulate this with an app's own " +
		"Cmd+F — that searches inside one open document, not the disk, " +
		"and looks like progress while finding nothing. The result " +
		"appears in your next ALREADY TRIED block; read it before " +
		"deciding what to do with it.\n" +
		"6. Never repeat an action from the history that changed nothing. " +
		"If it did not work, do something different.\n" +
		"7. \"done\" only when the goal is actually achieved. Put the " +
		"summary in \"text\".\n" +
		"8. \"ask\" when you cannot tell how to proceed or the goal is " +
		"ambiguous. Put the question in \"text\". This is better than " +
		"guessing at a destructive action.\n"
}

// DescribeScreen asks the vision model what is on screen, and nothing else.
//
// This is half of the division of labour the interaction loop runs on: the
// multimodal model is the only one that can see, and the text model is the
// better reasoner. Asking one 7B checkpoint to perceive a cluttered desktop,
// choose an action, and emit a strict JSON envelope in a single pass is three
// jobs, and the one it does worst is the one that drives the mouse.
//
// Observed before the split, with the vision model doing all three: it
// answered a file-search goal by clicking "Watch Iron Man Movie Online" twice
// in a browser that had nothing to do with the task, and on another step
// returned `{"action":"click", "index":16, "text":"` — an envelope that never
// closed. Neither is a perception failure. Both are what happens when the
// perceiving model is also made to plan and to format.
//
// So this call returns prose. No JSON, no action, no schema to get wrong.
//
// The one thing it must supply beyond description is coordinates: the text
// model cannot see, so anything without a readable label — a bare toolbar
// icon, a checkbox, a close button — is unreachable to it unless the model
// that *can* see says where it is.
func (c *Client) DescribeScreen(goal string, shot sys.Screenshot, elementsText string) string {
	if !c.Available() {
		return ""
	}

	var b strings.Builder
	fmt.Fprintf(&b, "You are looking at a screenshot of an entire %s desktop.\n\n",
		config.Platform)
	b.WriteString("Someone else will decide what to do next. Your only job is to " +
		"tell them what is on this screen. Do not choose an action, do not " +
		"suggest one, and do not answer in JSON.\n\n")
	b.WriteString("They are working towards this goal, which is context for what " +
		"matters — not an instruction to carry it out:\n" + goal + "\n\n")
	b.WriteString(elementsText + "\n\n")
	b.WriteString("Describe, in plain prose and under 80 words — terse notes, not " +
		"an essay; the step that reads this needs facts, and every extra " +
		"sentence is latency on a loop that runs up to " +
		fmt.Sprint(config.MaxVisionSteps) + " times:\n" +
		"- Which application is frontmost, and what state it is in — a document " +
		"open, a dialog up, a menu down, a page loaded, a form half-filled.\n" +
		"- What is visible that bears on the goal, and what is plainly in the " +
		"way of it. A sheet covering the control they want matters more than " +
		"anything behind it.\n" +
		"- Whether anything looks disabled, greyed out, still loading, or empty.\n" +
		"- If the list above is missing something goal-relevant that you can " +
		"see — an icon with no text, a checkbox, a close button, an image — " +
		"name it and give its position.\n")
	fmt.Fprintf(&b, "  Positions go on a NORMALISED 0-%d grid over the image, "+
		"origin top-left, written as (x=N, y=N). The centre of the screen is "+
		"(x=%d, y=%d) whatever the real resolution is. Never write pixels.\n\n",
		config.VisionCoordGrid, config.VisionCoordGrid/2, config.VisionCoordGrid/2)
	b.WriteString("Report only what is actually visible. If you cannot tell " +
		"whether something is there, say that rather than deciding either way — " +
		"the step that follows is worth more when it knows what is uncertain.")

	messages := []Message{ImageMessage("user", b.String(), shot.Base64)}
	// wantJSON false: this is the one vision call whose answer is prose, and
	// constraining it to JSON would defeat the entire point of the split.
	raw, ok := c.complete(messages, config.VisionMaxOutputTokens, false,
		config.VisionRequestTimeout)
	if !ok {
		return ""
	}
	description := strings.TrimSpace(raw)
	log.Printf("[aether] screen described in %d chars: %s",
		len(description), clip(description, 160))
	return description
}

// DecideFromScreen chooses the next action from a description rather than an
// image, so the reasoning model can make the decision the vision model was
// making badly.
//
// It takes the same inputs as DecideNextAction and returns the same envelope;
// only the screen arrives as text. The coordinate rules differ because they
// have to: this model cannot see the image, so it can only aim at an element
// index or at a position the description explicitly handed it.
func (c *Client) DecideFromScreen(goal, screen string,
	elementsText, shortcutsText, commandsText, history, memory string) map[string]any {
	if !c.Available() {
		return nil
	}

	var b strings.Builder
	fmt.Fprintf(&b, "You are Aether, driving a %s desktop. You cannot see the "+
		"screen yourself — a model that can has described it for you below.\n\n",
		config.Platform)
	b.WriteString("GOAL: " + goal + "\n\n")
	if memory != "" {
		b.WriteString(memory + "\n\n")
	}
	b.WriteString("THE SCREEN RIGHT NOW, as described:\n" + screen + "\n\n")
	b.WriteString(elementsText + "\n\n")
	if history != "" {
		b.WriteString("ALREADY TRIED THIS TASK:\n" + history + "\n\n")
	}
	b.WriteString(visionActionSchema)
	b.WriteString(dispatch.LaunchReference() + "\n\n")
	if shortcutsText != "" {
		b.WriteString(shortcutsText + "\n\n")
	}
	if commandsText != "" {
		b.WriteString(commandsText + "\n\n")
	}
	b.WriteString(visionRules(
		"1. To click or scroll, give the \"index\" of an entry from the element " +
			"list. Those coordinates were measured off the screen and are exact.\n" +
			"2. You cannot see the screen, so you may only use \"x\"/\"y\" for a " +
			"position the description above explicitly gave you. Never invent a " +
			"coordinate, and never infer one from where a control \"usually\" is — " +
			"a click at a guessed position lands on whatever is actually there.\n" +
			"   If what you want has no element index and no described position, " +
			"it is not reachable this step: prefer a keyboard shortcut, or use " +
			"\"ask\" rather than guessing at pixels.\n"))
	b.WriteString("\n" + config.ScopeDiscipline + "\n")

	raw, ok := c.complete([]Message{TextMessage("user", b.String())},
		config.VisionMaxOutputTokens, true, config.RequestTimeout)
	if !ok {
		return nil
	}
	result := parseObject(raw, "decide_from_screen")
	if result == nil {
		return nil
	}
	log.Printf("[aether] chose %v for goal %q: %v",
		result["action"], goal, result["reasoning"])
	return result
}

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
		visionActionSchema)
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
	b.WriteString(visionRules(
		"1. To click or scroll, give the \"index\" of an entry from the " +
			"list above. Its coordinates were measured off the screen and are " +
			"exact — prefer this over guessing at pixels whenever the thing you " +
			"want has a label.\n" +
			"2. The list is text only. Use \"x\"/\"y\" when the target has no " +
			"words in it — a bare toolbar icon, a checkbox, a close button, an " +
			"image, a canvas — or when you can see it in the image but it is not " +
			"in the list.\n" +
			fmt.Sprintf("   Give them on a NORMALISED 0-%d grid over the image, origin "+
				"top-left: x=0 is the left edge, x=%d the right edge, y=0 the "+
				"top, y=%d the bottom. So the exact centre of the screen is "+
				"x=%d, y=%d, whatever the real resolution is. Aether rescales "+
				"them to the display itself — do not use pixels.\n",
				config.VisionCoordGrid, config.VisionCoordGrid, config.VisionCoordGrid,
				config.VisionCoordGrid/2, config.VisionCoordGrid/2)))
	// Last, where it is read most closely.
	b.WriteString("\n" + config.ScopeDiscipline + "\n")

	// The capture lives in RAM and is never written anywhere, so it travels as
	// base64 in the request body — there is no file and no URL to point at.
	messages := []Message{ImageMessage("user", b.String(), shot.Base64)}

	raw, ok := c.complete(messages, config.VisionMaxOutputTokens, true,
		config.VisionRequestTimeout)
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
		config.MaxOutputTokens, true, config.RequestTimeout)
	if !ok {
		return nil
	}
	return parseObject(raw, where)
}

// baseURL is indirected so tests can point the client at a local server
// without a network.
//
// A func rather than a string, and that is load-bearing for the same reason
// config.go's model slots are funcs: package-level variables are initialised
// before main() calls loadDotenv(), so a string captured here would freeze the
// default before .env had been read. AETHER_OLLAMA_HOST would then silently do
// nothing while the startup log — which reads it live — cheerfully printed the
// host that was being ignored.
var baseURL = config.OllamaBaseURL

// complete POSTs an OpenAI-style chat completion and returns the reply text.
func (c *Client) complete(messages []Message, maxTokens int, wantJSON bool,
	timeout time.Duration) (string, bool) {
	if !c.Available() {
		return "", false
	}

	payload := map[string]any{
		"model":    c.model,
		"messages": messages,
		"stream":   false,
		// Ollama's per-request knobs live under "options", not at the top
		// level. num_ctx is the one that matters: without it every request
		// silently loses everything past Ollama's default window.
		"options": map[string]any{
			"temperature": config.Temperature,
			"num_predict": maxTokens,
			"num_ctx":     config.ContextWindow(),
		},
		// Thinking off. Every prompt here asks for a terse JSON envelope with
		// its own "reasoning" field, so a thinking pass buys nothing and costs
		// twice: latency per step, and a budget spent thinking until the reply
		// is cut off before the envelope closes.
		"think": false,
	}
	if wantJSON && mentionsJSON(messages) {
		// Constrained decoding rather than a hint: Ollama's format:"json"
		// makes malformed JSON unrepresentable instead of merely discouraged.
		// Still gated on the prompt naming the shape — see mentionsJSON.
		payload["format"] = "json"
	}

	body := c.post(payload, timeout)
	if body == nil {
		return "", false
	}

	var data struct {
		Message struct {
			Content  string `json:"content"`
			Thinking string `json:"thinking"`
		} `json:"message"`
		DoneReason      string `json:"done_reason"`
		PromptEvalCount int    `json:"prompt_eval_count"`
	}
	if err := json.Unmarshal(body, &data); err != nil {
		log.Printf("[aether] Ollama: failed to parse response JSON — %v", err)
		return "", false
	}

	// The prompt that was actually read, not the one that was sent. These
	// differ the moment a prompt outgrows num_ctx — Ollama drops the overflow
	// rather than refusing — and a silent drop is exactly the failure this
	// whole transport was rewritten to end, so it is worth one line of log
	// when it gets close rather than a mystery when it happens.
	if limit := config.ContextWindow(); data.PromptEvalCount > limit*9/10 {
		log.Printf("[aether] %s read %d tokens, within 10%% of the %d-token window "+
			"— raise AETHER_CONTEXT before this starts truncating",
			c.model, data.PromptEvalCount, limit)
	}

	if text := strings.TrimSpace(data.Message.Content); text != "" {
		return text, true
	}
	// A thinking model that spent its whole budget reasoning returns empty
	// content with the envelope stranded in "thinking".
	if text := strings.TrimSpace(data.Message.Thinking); text != "" {
		log.Printf("[aether] Ollama reply had no content, only thinking — using it. "+
			"done_reason=%s", data.DoneReason)
		return text, true
	}

	log.Printf("[aether] Ollama returned no answer text | done_reason=%s | %s",
		data.DoneReason, clip(string(body), 200))
	return "", false
}

// mentionsJSON reports whether any message names the format.
//
// Ollama's native format:"json" does not require this the way the OpenAI
// dialect's response_format did — but a model told to emit JSON with nothing
// in the prompt describing the shape produces valid JSON of the wrong shape,
// which parses cleanly and means nothing. The prompts here all spell their
// envelope out; this keeps the constraint tied to one that does.
func mentionsJSON(messages []Message) bool {
	for _, m := range messages {
		if strings.Contains(strings.ToLower(m.Content), "json") {
			return true
		}
	}
	return false
}

// post sends payload and reports the body, or nil when no answer came back.
//
// The failures an identical retry fixes — the server shedding load, a model
// still loading into memory — are handled here, so every caller gets them
// without knowing they exist. Everything else is logged and reported as no
// answer.
//
// There used to be a second return value here, asking the caller to drop
// reasoning_effort and try again, because the OpenAI-compat endpoint rejected
// that field on some models. The native API has no such field: thinking is
// options-level ("think": false) and accepted everywhere, so the whole
// negotiation went with the endpoint.
func (c *Client) post(payload map[string]any, timeout time.Duration) []byte {
	encoded, err := json.Marshal(payload)
	if err != nil {
		log.Printf("[aether] Ollama: could not encode the request — %v", err)
		return nil
	}

	var slept time.Duration
	for attempt := 0; ; attempt++ {
		body, status, hinted := c.postOnce(encoded, timeout)

		if status == http.StatusOK {
			if attempt > 0 {
				log.Printf("[aether] Ollama: %s answered on attempt %d after %s of backoff",
					c.model, attempt+1, slept.Round(time.Millisecond))
			}
			return body
		}

		text := string(body)
		if !transient(status) || attempt >= config.MaxRetries {
			c.logFailure(status, text)
			return nil
		}

		// The provider's own hint wins when it sent one: it knows when its
		// limiter reopens, and guessing shorter only burns another attempt
		// against a limiter certain to refuse again.
		//
		// Deliberately *not* clamped to RetryMaxDelay — that cap belongs to
		// the delay this code invents, and applying it here silently rewrote
		// "come back in ten minutes" as "come back in eight seconds", which
		// spent every remaining attempt on a daily quota that had not moved.
		// A hint too long to honour fails the budget check below, which is the
		// correct answer to it.
		wait := hinted
		if wait <= 0 {
			wait = backoffDelay(attempt) // already capped at RetryMaxDelay
		}
		if slept+wait > config.RetryBudget {
			c.logFailure(status, text)
			log.Printf("[aether] Ollama: out of retry budget for %s after %d attempts "+
				"(%s waited) — giving up on this call", c.model, attempt+1,
				slept.Round(time.Millisecond))
			return nil
		}

		log.Printf("[aether] Ollama: %s is unavailable (HTTP %d) — retrying in %s "+
			"(attempt %d of %d)", c.model, status, wait.Round(time.Millisecond),
			attempt+2, config.MaxRetries+1)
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

	req, err := http.NewRequest(http.MethodPost, c.url()+"/api/chat",
		bytes.NewReader(encoded))
	if err != nil {
		log.Printf("[aether] Ollama: could not build the request — %v", err)
		return nil, 0, 0
	}
	req.Header.Set("Content-Type", "application/json")

	client := *c.http
	client.Timeout = timeout
	resp, err := client.Do(req)
	if err != nil {
		log.Printf("[aether] Ollama network error: %v", err)
		return nil, 0, 0
	}
	defer resp.Body.Close()

	body, err = io.ReadAll(resp.Body)
	if err != nil {
		log.Printf("[aether] Ollama: could not read the response — %v", err)
		return nil, 0, 0
	}
	return body, resp.StatusCode, parseRetryAfter(resp.Header)
}

// sleep is time.Sleep, indirected so the retry path can be tested without the
// suite actually waiting out four backoffs.
var sleep = time.Sleep

// transient reports whether the same request is worth sending again.
//
// 503 is Ollama still loading the model into memory (or shedding load if it's
// serving other requests) and 429 is a rate limiter, if one sits in front of
// it; both say "not now" rather than "not this". 502 and 504 are the same
// answer from a gateway in front of it, and telling them apart would only
// mean a bug report the day one of them shows up instead of the other.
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
	delay := config.RetryBaseDelay << attempt
	if delay > config.RetryMaxDelay {
		delay = config.RetryMaxDelay
	}
	half := int64(delay / 2)
	return time.Duration(half + rand.Int64N(half+1))
}

// parseRetryAfter reads the header a limiter sets, in either documented form:
// seconds (some send fractional ones, "7.66") or an HTTP date.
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
	case http.StatusTooManyRequests:
		log.Printf("[aether] Ollama rate-limited this request (HTTP 429) and it did not "+
			"clear within the retry budget. It will recover on its own: %s", clip(text, 200))
	case http.StatusNotFound:
		log.Printf("[aether] Ollama does not have %q (HTTP 404). Run `ollama pull %s`, "+
			"or point that slot in .env at a model you've already pulled: %s",
			c.model, c.model, clip(text, 200))
	case http.StatusRequestEntityTooLarge:
		log.Printf("[aether] Ollama refused the payload as too large (HTTP 413). "+
			"On the vision path this is the screenshot: %s", clip(text, 200))
	case http.StatusServiceUnavailable:
		log.Printf("[aether] Ollama has no capacity for %q (HTTP 503) and it did not "+
			"clear within the retry budget — check `ollama ps` and that the server "+
			"(`ollama serve`) is actually running: %s", c.model, clip(text, 200))
	default:
		log.Printf("[aether] Ollama HTTP error %d: %s", status, clip(text, 300))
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
