package llm

import (
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/azuredrive/aether/backend/config"
	"github.com/azuredrive/aether/backend/sys"
)

// Nothing here reaches the network. The router is replaced by a local server,
// which is what makes it possible to pin the behaviour that actually matters:
// what happens when a model answers with something other than the clean JSON
// object every prompt asks for.

// serve points the package at a stub router for the duration of one test and
// returns the client plus the requests it received.
func serve(t *testing.T, handler http.HandlerFunc) (*Client, *[]map[string]any) {
	t.Helper()
	var seen []map[string]any
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		var payload map[string]any
		json.Unmarshal(body, &payload)
		seen = append(seen, payload)
		handler(w, r)
	}))
	t.Cleanup(srv.Close)

	previous := baseURL
	baseURL = func() string { return srv.URL }
	t.Cleanup(func() { baseURL = previous })

	return &Client{model: "test-model", http: &http.Client{}}, &seen
}

// promptText joins every message in a recorded request, so a test can assert
// on what the model was actually shown without caring which message carried it.
func promptText(t *testing.T, payload map[string]any) string {
	t.Helper()
	messages, _ := payload["messages"].([]any)
	var parts []string
	for _, m := range messages {
		msg, _ := m.(map[string]any)
		if content, ok := msg["content"].(string); ok {
			parts = append(parts, content)
		}
	}
	return strings.Join(parts, "\n")
}

// reply writes an /api/chat envelope carrying content.
func reply(content string) http.HandlerFunc {
	return func(w http.ResponseWriter, _ *http.Request) {
		json.NewEncoder(w).Encode(map[string]any{
			"done_reason": "stop",
			"message":     map[string]any{"role": "assistant", "content": content},
		})
	}
}

func TestNilClientNeverCalls(t *testing.T) {
	// A nil client is what a caller gets when a slot never started (see
	// worker.Options) — no round-trip, not a failed one. Every entry point has
	// to agree on that, or the automation path pays a network timeout per step
	// on a machine where a slot was deliberately left off.
	var c *Client
	if c.Available() {
		t.Fatal("a nil client reported itself available")
	}
	if got := c.PlanTask("open safari", "", "", ""); got != nil {
		t.Errorf("PlanTask = %v", got)
	}
	if got := c.completeJSON("x", "probe"); got != nil {
		t.Errorf("completeJSON = %v on a nil client", got)
	}
	if got := c.ExtractMessageIntent("x"); got != nil {
		t.Errorf("ExtractMessageIntent = %v", got)
	}
	if _, ok := c.UnstickInteraction("goal", ""); ok {
		t.Error("UnstickInteraction answered on a nil client")
	}
	if got := c.DecideNextAction("goal", sys.Screenshot{}, "", "", "", "", ""); got != nil {
		t.Errorf("DecideNextAction = %v", got)
	}
	// Infer is the exception: it always returns something, because its caller
	// displays the text field either way.
	if got := c.Infer(nil, false, 10); !IsFailureReply(got["text"].(string)) {
		t.Errorf("Infer = %v, want a failure reply", got)
	}
}

// TestTheHostIsReadAtCallTimeNotAtPackageInit covers a silent regression:
// baseURL was briefly a *string* evaluated at package-init time, which happens
// before main() calls loadDotenv(). AETHER_OLLAMA_HOST set in .env was
// therefore ignored on every request, while the startup log — which reads the
// env live — printed the host that was being ignored. Nothing failed; traffic
// just quietly went somewhere else.
func TestTheHostIsReadAtCallTimeNotAtPackageInit(t *testing.T) {
	const want = "http://192.0.2.1:11434"
	// Set with the "/v1" a user may still be carrying from when this setting
	// pointed at the OpenAI-compatible endpoint: it has to be stripped, or
	// every native call 404s with nothing to explain it.
	t.Setenv("AETHER_OLLAMA_HOST", want+"/v1")

	c := &Client{model: "m", http: &http.Client{}}
	if got := c.url(); got != want {
		t.Errorf("url() = %q, want %q — the host must be read per call, not "+
			"frozen before .env is loaded", got, want)
	}
}

// TestMissingModelsNamesOnlyWhatIsAbsent covers the startup probe, and with it
// the failure it exists to catch: Ollama matches a model id exactly, tag
// included, so a slot set to "llama3.2" against a pulled "llama3.2:3b" is
// missing even though the name looks right.
func TestMissingModelsNamesOnlyWhatIsAbsent(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		json.NewEncoder(w).Encode(map[string]any{"models": []any{
			map[string]any{"name": "llama3.2:3b"},
			map[string]any{"name": "qwen2.5vl:7b"},
		}})
	}))
	t.Cleanup(srv.Close)

	previous := baseURL
	baseURL = func() string { return srv.URL }
	t.Cleanup(func() { baseURL = previous })

	missing, err := MissingModels(
		[]string{"llama3.2:3b", "llama3.2", "qwen2.5vl:7b"}, 5*time.Second)
	if err != nil {
		t.Fatalf("MissingModels: %v", err)
	}
	if len(missing) != 1 || missing[0] != "llama3.2" {
		t.Errorf("missing = %v, want exactly [llama3.2] — the untagged name must "+
			"not be satisfied by a pulled llama3.2:3b", missing)
	}
}

// An unreachable server is a different problem from a missing model, and the
// caller says so differently, so it must not come back as "nothing missing".
func TestMissingModelsReportsAnUnreachableServerAsAnError(t *testing.T) {
	previous := baseURL
	baseURL = func() string { return "http://127.0.0.1:0/v1" }
	t.Cleanup(func() { baseURL = previous })

	if _, err := MissingModels([]string{"anything"}, time.Second); err == nil {
		t.Error("an unreachable server must be an error, not an empty missing list")
	}
}

// TestEveryRequestCarriesTheContextWindow is the regression guard on the
// reason this transport was rewritten at all.
//
// Aether used to speak to Ollama's OpenAI-compatible endpoint, which ignores
// num_ctx and silently truncates anything past its own default — measured, a
// 13,870-token prompt came back reporting "2050 prompt_tokens" and could not
// recall a marker placed at the top. Nothing errored. Prompts were simply
// being cut to roughly an eighth of themselves on every call, which is why
// the memory budgets in package config had to be so small and why a screen
// description could overflow a window the model itself sized at 128k.
//
// If num_ctx ever stops being sent, that failure comes back exactly as quiet
// as it was the first time. Hence a test that asserts on the request rather
// than on any reply.
func TestEveryRequestCarriesTheContextWindow(t *testing.T) {
	c, seen := serve(t, reply("hi"))
	c.Infer([]Message{TextMessage("user", "hello")}, false, 50)

	options, ok := (*seen)[0]["options"].(map[string]any)
	if !ok {
		t.Fatalf("no options block in the request: %v", (*seen)[0])
	}
	numCtx, ok := options["num_ctx"].(float64) // every JSON number decodes to this
	if !ok || int(numCtx) != config.ContextWindow() {
		t.Errorf("num_ctx = %v, want %d — without it Ollama silently truncates "+
			"the prompt to its own default", options["num_ctx"], config.ContextWindow())
	}
	// num_predict is the native spelling; max_tokens at the top level is
	// simply ignored here, which would cap every reply at Ollama's default.
	if _, present := options["num_predict"]; !present {
		t.Error("num_predict missing from options — the output cap would not apply")
	}
	if _, stale := (*seen)[0]["max_tokens"]; stale {
		t.Error("max_tokens sent at the top level, where the native API ignores it")
	}
}

func TestInferSalvagesAFencedEnvelope(t *testing.T) {
	c, _ := serve(t, reply("```json\n{\"action\":\"respond\",\"text\":\"hi\"}\n```"))
	got := c.Infer([]Message{TextMessage("user", "hey")}, true, 100)
	if got["text"] != "hi" {
		t.Errorf("got %v, want the fenced object unwrapped", got)
	}
}

func TestInferSalvagesANarratedEnvelope(t *testing.T) {
	// Reasoning models routinely narrate before answering. The envelope is
	// still in there, and recovering it is the difference between a working
	// step and one that reports a parse failure.
	c, _ := serve(t, reply(
		`Looking at the list, element 4 is the one. {"action":"click","text":"4"}`))
	got := c.Infer([]Message{TextMessage("user", "pick")}, true, 100)
	if got["text"] != "4" {
		t.Errorf("got %v, want the trailing object", got)
	}
}

func TestInferKeepsProseThatIsNotJSON(t *testing.T) {
	// For a conversational turn the model's prose is exactly what the user
	// should see — discarding it as a parse failure throws away the reply.
	c, _ := serve(t, reply("Canberra has been the capital since 1913."))
	got := c.Infer([]Message{TextMessage("user", "capital?")}, true, 100)
	if !strings.Contains(got["text"].(string), "Canberra") {
		t.Errorf("prose reply was lost: %v", got)
	}
	if IsFailureReply(got["text"].(string)) {
		t.Error("a real answer was reported as a failure")
	}
}

func TestInferReportsTransportFailureThroughText(t *testing.T) {
	c, _ := serve(t, func(w http.ResponseWriter, _ *http.Request) {
		http.Error(w, "boom", http.StatusInternalServerError)
	})
	got := c.Infer([]Message{TextMessage("user", "x")}, false, 10)
	if !IsFailureReply(got["text"].(string)) {
		t.Errorf("got %v, want a failure reply the caller can detect", got)
	}
}

func TestCompleteFallsBackToTheThinkingField(t *testing.T) {
	// A thinking model that spends its whole budget reasoning omits "content"
	// entirely. The envelope is often still inside the sibling field, and
	// reading it turns a dead step into a recoverable one.
	c, _ := serve(t, func(w http.ResponseWriter, _ *http.Request) {
		json.NewEncoder(w).Encode(map[string]any{
			"done_reason": "length",
			"message": map[string]any{
				"content":  "",
				"thinking": `{"is_automation": true}`,
			},
		})
	})
	data := c.completeJSON("empty the trash", "probe")
	if verdict, _ := data["is_automation"].(bool); !verdict {
		t.Errorf("data = %v, want the envelope recovered from thinking", data)
	}
}

// The reasoning_effort negotiation that used to live here is gone with the
// OpenAI-compatible endpoint that needed it. That field was rejected by some
// models and accepted by others, so the transport had to send it, watch for a
// 400 naming it, and retry without — three moving parts to turn thinking off.
// The native API takes "think": false from every model, so there is nothing
// left to negotiate and nothing left to test.

// noSleep stops the retry path from actually waiting, and records what it would
// have waited for.
func noSleep(t *testing.T) *[]time.Duration {
	t.Helper()
	var waited []time.Duration
	previous := sleep
	sleep = func(d time.Duration) { waited = append(waited, d) }
	t.Cleanup(func() { sleep = previous })
	return &waited
}

func TestCapacityAndRateLimitsAreRetried(t *testing.T) {
	// A local model sheds load or is still loading with 503, and a proxy in
	// front of it throttles with 429 — both clear on their own. Failing the
	// call on the first one throws away a model that was about to answer, and
	// takes the automation step with it.
	for _, status := range []int{
		http.StatusTooManyRequests,
		http.StatusBadGateway,
		http.StatusServiceUnavailable,
		http.StatusGatewayTimeout,
	} {
		t.Run(http.StatusText(status), func(t *testing.T) {
			noSleep(t)
			calls := 0
			c, _ := serve(t, func(w http.ResponseWriter, _ *http.Request) {
				calls++
				if calls <= 2 {
					http.Error(w, "busy", status)
					return
				}
				reply(`{"is_automation": false}`)(w, nil)
			})

			if c.completeJSON("what is a cache", "probe") == nil {
				t.Fatalf("HTTP %d was not retried into an answer", status)
			}
			if calls != 3 {
				t.Errorf("made %d calls, want two failures then a success", calls)
			}
		})
	}
}

func TestRetriesAreBounded(t *testing.T) {
	// The other half of retrying: it has to stop. An interactive bar that sits
	// silent retrying forever is worse than one that reports a failure.
	waited := noSleep(t)
	calls := 0
	c, _ := serve(t, func(w http.ResponseWriter, _ *http.Request) {
		calls++
		http.Error(w, "over capacity", http.StatusServiceUnavailable)
	})

	if c.completeJSON("x", "probe") != nil {
		t.Error("answered despite every attempt failing")
	}
	if want := config.MaxRetries + 1; calls != want {
		t.Errorf("made %d calls, want %d (one attempt plus %d retries)",
			calls, want, config.MaxRetries)
	}
	var total time.Duration
	for _, d := range *waited {
		total += d
		if d > config.RetryMaxDelay {
			t.Errorf("waited %s, over the %s per-attempt cap", d, config.RetryMaxDelay)
		}
	}
	if total > config.RetryBudget {
		t.Errorf("waited %s in total, over the %s budget", total, config.RetryBudget)
	}
}

func TestBackoffGrowsAndStaysUnderTheCap(t *testing.T) {
	// Exponential, jittered, capped. Asserted as bounds rather than exact values
	// because half of each delay is deliberately random.
	for attempt := range 8 {
		delay := backoffDelay(attempt)
		ceiling := min(config.RetryBaseDelay<<attempt, config.RetryMaxDelay)
		if delay < ceiling/2 || delay > ceiling {
			t.Errorf("backoffDelay(%d) = %s, want within [%s, %s]",
				attempt, delay, ceiling/2, ceiling)
		}
	}
}

func TestRetryAfterIsHonoured(t *testing.T) {
	// The limiter knows when it reopens; guessing shorter only burns an attempt.
	waited := noSleep(t)
	calls := 0
	c, _ := serve(t, func(w http.ResponseWriter, _ *http.Request) {
		calls++
		if calls == 1 {
			w.Header().Set("Retry-After", "2.5")
			http.Error(w, "slow down", http.StatusTooManyRequests)
			return
		}
		reply(`{"is_automation": false}`)(w, nil)
	})

	if c.completeJSON("x", "probe") == nil {
		t.Fatal("the retry did not produce an answer")
	}
	if len(*waited) != 1 || (*waited)[0] != 2500*time.Millisecond {
		t.Errorf("waited %v, want one pause of 2.5s from the header", *waited)
	}
}

func TestARetryAfterBeyondTheBudgetIsNotSleptOn(t *testing.T) {
	// A limit measured in minutes is a daily quota, not a busy second. Sleeping
	// on it would hang the task to arrive at the same failure.
	waited := noSleep(t)
	calls := 0
	c, _ := serve(t, func(w http.ResponseWriter, _ *http.Request) {
		calls++
		w.Header().Set("Retry-After", "600")
		http.Error(w, "daily limit reached", http.StatusTooManyRequests)
	})

	if c.completeJSON("x", "probe") != nil {
		t.Error("answered despite the rate limit")
	}
	if calls != 1 {
		t.Errorf("made %d calls, want no retry past the budget", calls)
	}
	if len(*waited) != 0 {
		t.Errorf("slept %v, want no wait at all", *waited)
	}
}

func TestParseRetryAfterReadsBothForms(t *testing.T) {
	if got := parseRetryAfter(http.Header{"Retry-After": []string{"7.66"}}); got != 7660*time.Millisecond {
		t.Errorf("fractional seconds parsed as %s", got)
	}
	if got := parseRetryAfter(http.Header{}); got != 0 {
		t.Errorf("a missing header gave %s, want 0", got)
	}
	if got := parseRetryAfter(http.Header{"Retry-After": []string{"soon"}}); got != 0 {
		t.Errorf("an unparseable header gave %s, want 0 so the backoff decides", got)
	}
	// A date already in the past means "now", not a negative sleep.
	past := time.Now().Add(-time.Hour).UTC().Format(http.TimeFormat)
	if got := parseRetryAfter(http.Header{"Retry-After": []string{past}}); got != 0 {
		t.Errorf("a past date gave %s, want 0", got)
	}
}

func TestTransportErrorsAreNotRetried(t *testing.T) {
	// A refused connection is a machine that is offline or a timeout that
	// already spent its full budget. Four more of those reach the same answer
	// four timeouts later.
	waited := noSleep(t)
	previous := baseURL
	// Port 0 is never listening, so this fails at connect rather than in a
	// handler that could count calls.
	baseURL = func() string { return "http://127.0.0.1:0/v1" }
	t.Cleanup(func() { baseURL = previous })

	c := &Client{model: "m", http: &http.Client{}}
	if c.completeJSON("x", "probe") != nil {
		t.Error("answered despite the transport failing")
	}
	if len(*waited) != 0 {
		t.Errorf("slept %v before giving up, want no retry", *waited)
	}
}

func TestAMissingModelIsNotRetried(t *testing.T) {
	// The other 400/404 a server returns for a slot naming a model that was
	// never pulled. It names no field we sent as a hint, so it must not be
	// mistaken for the recoverable one: retrying spends a second round-trip to
	// be told the same thing, and the fix is `ollama pull`, not a dropped
	// field.
	calls := 0
	c, _ := serve(t, func(w http.ResponseWriter, _ *http.Request) {
		calls++
		http.Error(w, `{"error":{"message":"model `+"`x`"+` not found, try `+
			`pulling it first","code":"not_found"}}`, http.StatusBadRequest)
	})
	if c.completeJSON("x", "probe") != nil {
		t.Error("answered despite a 400")
	}
	if calls != 1 {
		t.Errorf("made %d calls, want no retry on a missing model", calls)
	}
}

func TestOtherErrorsAreNotRetried(t *testing.T) {
	// Only the one recoverable 400 is worth a second attempt. Retrying a 500
	// spends another round-trip to be told the same thing.
	calls := 0
	c, _ := serve(t, func(w http.ResponseWriter, _ *http.Request) {
		calls++
		http.Error(w, "internal error", http.StatusInternalServerError)
	})
	if c.completeJSON("x", "probe") != nil {
		t.Error("answered despite a 500")
	}
	if calls != 1 {
		t.Errorf("made %d calls, want no retry on a 500", calls)
	}
}

func TestPlanTaskDropsNonObjectSteps(t *testing.T) {
	// The dispatcher reads every step by key, so a stray string in the array
	// would be a type error rather than one skipped step.
	c, _ := serve(t, reply(
		`{"steps":[{"action":"launch","text":"Safari"},"nonsense",42,{"action":"done"}]}`))
	steps := c.PlanTask("open safari", "", "", "")
	if len(steps) != 2 {
		t.Fatalf("got %d steps, want the two objects", len(steps))
	}
	if steps[0]["text"] != "Safari" {
		t.Errorf("first step = %v", steps[0])
	}
}

func TestPlanTaskReturnsNothingWhenNoStepsSurvive(t *testing.T) {
	c, _ := serve(t, reply(`{"steps":[]}`))
	if got := c.PlanTask("open safari", "", "", ""); got != nil {
		t.Errorf("got %v, want nothing so the caller falls back", got)
	}
}

func TestPlanTaskPromptCarriesTheScreenAndMemory(t *testing.T) {
	// Both are what stop a plan being written against an imagined clean
	// desktop, or against a user whose email address it does not know.
	c, seen := serve(t, reply(`{"steps":[{"action":"done"}]}`))
	c.PlanTask("open my email", "WHAT THE USER TOLD YOU:\n- email: a@example.com",
		"Frontmost app: Safari", "")

	messages := (*seen)[0]["messages"].([]any)
	prompt := messages[0].(map[string]any)["content"].(string)
	if !strings.Contains(prompt, "a@example.com") {
		t.Error("the recall block did not reach the planning prompt")
	}
	if !strings.Contains(prompt, "Frontmost app: Safari") {
		t.Error("the screen description did not reach the planning prompt")
	}
}

func TestDecideNextActionSendsTheImageInline(t *testing.T) {
	// Two things at once. The capture lives in RAM and is never written
	// anywhere, so there is no URL to give — if this ever becomes a hosted
	// URL, a screenshot of the user's desktop is being uploaded somewhere it
	// can persist. And the native API wants bare base64 in "images": an
	// OpenAI-shaped image part is accepted and silently ignored, which is a
	// vision model answering about a screenshot it was never shown.
	c, seen := serve(t, reply(`{"action":"done","text":"finished","prev_met":true}`))
	got := c.DecideNextAction("close the window",
		sys.Screenshot{Base64: "AAAA", Width: 100, Height: 100, Scale: 1}, "elements", "", "", "", "")
	if got["action"] != "done" {
		t.Fatalf("got %v", got)
	}

	message := (*seen)[0]["messages"].([]any)[0].(map[string]any)
	images, ok := message["images"].([]any)
	if !ok || len(images) != 1 {
		t.Fatalf("images = %v, want exactly one inline image", message["images"])
	}
	if images[0] != "AAAA" {
		t.Errorf("image sent as %q, want the bare base64 with no data: prefix", images[0])
	}
	if _, isString := message["content"].(string); !isString {
		t.Errorf("content = %T, want the prompt as a plain string beside the image",
			message["content"])
	}
}

func TestDecideNextActionAsksForTheNormalisedGrid(t *testing.T) {
	// The models ground on this grid natively and cannot be talked out of it.
	// Asking for pixels instead is what put every fallback click at roughly
	// two-thirds of its intended offset.
	c, seen := serve(t, reply(`{"action":"done"}`))
	c.DecideNextAction("goal", sys.Screenshot{Base64: "AAAA"}, "elements", "", "", "", "")

	prompt := (*seen)[0]["messages"].([]any)[0].(map[string]any)["content"].(string)
	if !strings.Contains(prompt, "NORMALISED 0-1000 grid") {
		t.Error("the vision prompt no longer asks for the normalised grid")
	}
	if !strings.Contains(prompt, "do not use pixels") {
		t.Error("the vision prompt no longer rules pixels out")
	}
}

func TestUnstickInteractionCoercesTheIndex(t *testing.T) {
	for _, body := range []string{`{"index": 4}`, `{"index": "4"}`, `{"index": 4.0}`} {
		c, _ := serve(t, reply(body))
		idx, ok := c.UnstickInteraction("goal", "elements")
		if !ok || idx != 4 {
			t.Errorf("%s → (%d, %v), want 4", body, idx, ok)
		}
	}
	// A negative index is the model's way of saying "none of these", and must
	// not become a click on element -1.
	c, _ := serve(t, reply(`{"index": -1}`))
	if _, ok := c.UnstickInteraction("goal", "elements"); ok {
		t.Error("a negative index was accepted")
	}
}

func TestFirstJSONObjectHandlesBracesInsideStrings(t *testing.T) {
	// A message body full of braces is exactly what these models write, and a
	// naive brace count ends the scan in the middle of one.
	raw := `noise {"text":"use {this} and {that}","action":"respond"} trailing`
	got := firstJSONObject(raw)
	want := `{"text":"use {this} and {that}","action":"respond"}`
	if got != want {
		t.Errorf("got %q, want %q", got, want)
	}
}

func TestFirstJSONObjectHandlesEscapedQuotes(t *testing.T) {
	raw := `{"text":"she said \"hi\"","action":"respond"}`
	if got := firstJSONObject(raw); got != raw {
		t.Errorf("got %q, want the whole object", got)
	}
}

func TestParseObjectRejectsNonObjects(t *testing.T) {
	// Every caller reads the result by key, so a bare list that happened to be
	// valid JSON would be a type error rather than a degraded answer.
	for _, raw := range []string{`[1,2,3]`, `"just a string"`, `42`, `not json at all`} {
		if got := parseObject(raw, "test"); got != nil {
			t.Errorf("parseObject(%q) = %v, want nil", raw, got)
		}
	}
}

// ---------------------------------------------------------------------------
// Salvage
//
// Every reply shape below lost the whole step before the multi-candidate scan:
// the extractor took the first balanced {…}, failed to parse it, and gave up
// with the real answer sitting further along the same string.
// ---------------------------------------------------------------------------

func TestNarrationContainingBracesDoesNotDiscardTheAnswer(t *testing.T) {
	for name, raw := range map[string]string{
		"braced reference": `Looking at the list, {1} is Save. {"action":"click","index":1}`,
		"set notation":     `First: the set {a,b} matters. {"action":"click","index":1}`,
		"unterminated":     `oops { never closed... {"action":"click","index":1}`,
	} {
		got := parseObject(raw, "test")
		if got == nil {
			t.Errorf("%s: lost the step entirely", name)
			continue
		}
		if got["action"] != "click" {
			t.Errorf("%s: got %v, want the action object", name, got)
		}
	}
}

func TestAThinkBlockIsNotMinedForADecision(t *testing.T) {
	// The dangerous case, not merely the noisy one. A model reasoning about
	// what it might do writes plausible JSON inside the block and then states
	// its real answer after it. Taking the first object dispatches the idea it
	// talked itself out of.
	raw := `<think>Maybe {"action":"click","index":9}? No — wrong pane.</think>` +
		`{"action":"click","index":2}`

	got := parseObject(raw, "test")
	if got == nil {
		t.Fatal("lost the step")
	}
	if idx, _ := got["index"].(float64); idx != 2 {
		t.Errorf("dispatched index %v, want 2 — the rejected idea won", got["index"])
	}
}

func TestThinkingWithNoAnswerIsAFailureNotADecision(t *testing.T) {
	// A model that spent its whole budget reasoning never answered. Mining a
	// decision out of the deliberation would act on something it never chose.
	raw := `<think>I could {"action":"click","index":9} but I am not sure`
	if got := parseObject(raw, "test"); got != nil {
		t.Errorf("mined %v out of unfinished thinking", got)
	}
}

func TestSalvageStillPrefersACleanReply(t *testing.T) {
	// The common path must not regress: a reply that is exactly one object is
	// returned whole, nested braces and all.
	raw := `{"action":"type","text":"use {this}","reasoning":"fill the field"}`
	got := parseObject(raw, "test")
	if got == nil {
		t.Fatal("a clean reply failed to parse")
	}
	if got["text"] != "use {this}" {
		t.Errorf("got %v, want the nested braces preserved", got["text"])
	}
}

func TestTheShortcutBlockReachesBothPrompts(t *testing.T) {
	// Six positional strings reach these prompts. A transposed pair is silent —
	// the request still succeeds, the model just never sees the shortcuts.
	const block = "SHORTCUTS THAT APPLY TO THIS TASK\n• cmd+s → save the current document"

	c, seen := serve(t, reply(`{"steps":[{"action":"done"}]}`))
	c.PlanTask("save my work", "", "", block)
	planPrompt := (*seen)[0]["messages"].([]any)[0].(map[string]any)["content"].(string)
	if !strings.Contains(planPrompt, "cmd+s") {
		t.Error("the shortcut block did not reach the planning prompt")
	}

	c2, seen2 := serve(t, reply(`{"action":"done","text":"ok"}`))
	c2.DecideNextAction("save my work",
		sys.Screenshot{Base64: "AAAA", Width: 100, Height: 100, Scale: 1},
		"elements", block, "", "history", "memory")
	visionPrompt := (*seen2)[0]["messages"].([]any)[0].(map[string]any)["content"].(string)
	if !strings.Contains(visionPrompt, "cmd+s") {
		t.Error("the shortcut block did not reach the vision prompt")
	}
	if !strings.Contains(visionPrompt, "elements") || !strings.Contains(visionPrompt, "history") {
		t.Error("an argument was transposed: the other blocks went missing")
	}
}

func TestTheSystemCommandBlockReachesTheVisionPrompt(t *testing.T) {
	// PlanTask has no equivalent of this: "shell" is not in its declared
	// action vocabulary, because executeSteps has no confirmation gate for it
	// — see syscmd's package comment. Only the vision loop offers it, so only
	// DecideNextAction needs to carry the block.
	const block = "SYSTEM COMMANDS THAT APPLY TO THIS TASK\n• df -h → show disk space"

	c, seen := serve(t, reply(`{"action":"done","text":"ok"}`))
	c.DecideNextAction("check disk space",
		sys.Screenshot{Base64: "AAAA", Width: 100, Height: 100, Scale: 1},
		"elements", "shortcuts", block, "history", "memory")

	visionPrompt := promptText(t, (*seen)[0])
	if !strings.Contains(visionPrompt, "df -h") {
		t.Error("the system-command block did not reach the vision prompt")
	}
	if !strings.Contains(visionPrompt, "shortcuts") || !strings.Contains(visionPrompt, "history") {
		t.Error("an argument was transposed: the other blocks went missing")
	}
}

func TestScopeDisciplineClosesBothAutomationPrompts(t *testing.T) {
	// Position matters: it is the last thing read, for the same reason
	// respondJSONRule closes the conversational prompts. A block that drifts
	// into the middle of the rules stops being the thing that lands.
	c, seen := serve(t, reply(`{"steps":[{"action":"done"}]}`))
	c.PlanTask("open safari", "", "", "")
	planPrompt := (*seen)[0]["messages"].([]any)[0].(map[string]any)["content"].(string)
	if !strings.Contains(planPrompt, "Do not explore") {
		t.Error("the planning prompt does not carry the scope discipline")
	}

	c2, seen2 := serve(t, reply(`{"action":"done","text":"ok"}`))
	c2.DecideNextAction("open safari",
		sys.Screenshot{Base64: "AAAA", Width: 100, Height: 100, Scale: 1},
		"elements", "", "", "", "")
	visionPrompt := promptText(t, (*seen2)[0])
	if !strings.Contains(visionPrompt, "Do not explore") {
		t.Fatal("the vision prompt does not carry the scope discipline")
	}
	// The JSON contract must still be the last instruction about *format*, but
	// the scope block must come after the numbered rules it qualifies.
	if strings.Index(visionPrompt, "Do not explore") < strings.Index(visionPrompt, "7. ") {
		t.Error("the scope block drifted above the rules it is meant to close")
	}
}

// The resolver rewrites; it must never answer. A step that starts contributing
// knowledge can put something into the search that the user never asked about,
// and the search exists to check the answer rather than to echo it.
func TestResolveQueryRewritesAgainstTheConversation(t *testing.T) {
	c, seen := serve(t, reply(`{"query":"how to tune TCP slow start congestion window"}`))

	got, ok := c.ResolveQuery("how do I tune it",
		"user: what is TCP slow start\nassistant: it is a congestion control algorithm")
	if !ok {
		t.Fatal("resolution failed")
	}
	if got != "how to tune TCP slow start congestion window" {
		t.Errorf("query = %q", got)
	}

	prompt := promptText(t, (*seen)[0])
	if !strings.Contains(prompt, "Never answer the question") {
		t.Error("the prompt does not forbid answering")
	}
	if !strings.Contains(prompt, "TCP slow start") {
		t.Error("the conversation never reached the resolver")
	}
}

// With nothing to resolve against there is nothing a model could add, and the
// call would be latency spent to hand the query back unchanged.
func TestResolveQueryNeedsATranscript(t *testing.T) {
	c, seen := serve(t, reply(`{"query":"anything"}`))
	if _, ok := c.ResolveQuery("how do I tune it", ""); ok {
		t.Error("resolved with no conversation to resolve against")
	}
	if len(*seen) != 0 {
		t.Errorf("made %d calls with no transcript, want none", len(*seen))
	}
}

// An over-long "query" is the model having answered rather than rewritten.
// Searching its answer would be checking the guess against itself.
func TestAnOverLongResolutionIsRefused(t *testing.T) {
	c, _ := serve(t, reply(`{"query":"`+strings.Repeat("word ", 100)+`"}`))
	if _, ok := c.ResolveQuery("how do I tune it", "user: what is TCP slow start"); ok {
		t.Error("an answer-length query was accepted as a rewrite")
	}
}

// format:"json" constrains decoding — the model *cannot* emit anything else.
// That is only safe when the prompt actually describes the shape wanted: a
// prompt that shows its envelope as {"query":"..."} without naming the format
// would otherwise get syntactically perfect JSON of some other shape, which
// parses cleanly and means nothing. The query resolver shipped broken on
// exactly this seam once already.
func TestJSONModeIsDroppedWhenThePromptNeverSaysJSON(t *testing.T) {
	c, seen := serve(t, reply(`{"ok":true}`))
	c.Infer([]Message{TextMessage("user", `reply with {"query":"..."}`)}, true, 50)

	if _, present := (*seen)[0]["format"]; present {
		t.Error("format:json was sent with a prompt that never names JSON")
	}
}

func TestJSONModeSurvivesWhenThePromptDoesSayJSON(t *testing.T) {
	c, seen := serve(t, reply(`{"ok":true}`))
	c.Infer([]Message{TextMessage("user", `reply with only this JSON object: {"query":"..."}`)}, true, 50)

	if got := (*seen)[0]["format"]; got != "json" {
		t.Errorf("format = %v, want \"json\" when the prompt names it", got)
	}
}
