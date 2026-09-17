// Package planner turns a sentence into deterministic steps without asking a
// model.
//
// Ported from aether/planner.py. It exists because a regex that knows it does
// not understand something is worth more than a model that guesses: anything
// this cannot parse comes back as an InteractiveGoal for the vision loop, which
// can actually look at the screen. A regex cannot, so a regex that guesses is
// just a confident mistake typed into a live desktop.
//
// Everything here is matched against the *original* text, never a lower-cased
// copy: the capture is typed straight into the desktop, and lower-casing it
// turns "type Hello World" into "hello world" and mangles the case-sensitive
// part of a URL path.
package planner

import (
	"fmt"
	"log"
	"net/url"
	"regexp"
	"strings"

	"github.com/azuredrive/aether/backend/config"
	"github.com/azuredrive/aether/backend/dispatch"
	"github.com/azuredrive/aether/backend/sys"
)

// Actions the dispatcher understands.
const (
	ActionLaunch  = "launch"
	ActionOpenURL = "open_url"
	ActionHotkey  = "hotkey"
	ActionType    = "type"
	ActionWait    = "wait"
)

// Step is one action for the dispatcher to carry out.
type Step struct {
	Action    string
	Text      string
	App       string
	Reasoning string
	// Seconds is only meaningful for a wait step.
	Seconds float64
}

// ToAction renders the step in the shape the dispatcher executes.
//
// The deterministic planner and a model's plan both end up as this one type, so
// the worker runs one loop. Two near-identical loops was the previous shape,
// and every fix to one silently skipped the other — including the check that
// stops a failed step from letting the rest fire into the wrong window.
func (s Step) ToAction() dispatch.Action {
	a := dispatch.Action{"action": s.Action, "reasoning": s.Reasoning}
	if s.Text != "" {
		a["text"] = s.Text
	}
	if s.App != "" {
		a["app"] = s.App
	}
	if s.Action == ActionWait {
		a["seconds"] = s.Seconds
	}
	return a
}

// Describe renders a step for the log and for status narration.
func (s Step) Describe() string {
	if s.App != "" {
		return fmt.Sprintf("%s %s in %s", s.Action, s.Text, s.App)
	}
	return fmt.Sprintf("%s %s", s.Action, s.Text)
}

// Result holds the steps to run now, plus whatever could not be parsed.
type Result struct {
	Steps []Step
	// InteractiveGoal is the remainder, for the vision loop. Empty when the
	// sentence was fully understood.
	InteractiveGoal string
}

// Actions renders the whole plan for the dispatcher.
func (r Result) Actions() []dispatch.Action {
	out := make([]dispatch.Action, len(r.Steps))
	for i, s := range r.Steps {
		out[i] = s.ToAction()
	}
	return out
}

// ---------------------------------------------------------------------------
// Platform shortcuts, used only where the native launch path is unavailable
// ---------------------------------------------------------------------------

var (
	launcherHotkey = map[string]string{"Darwin": "cmd+space", "Windows": "ctrl+esc", "Linux": "super"}
	urlBarHotkey   = map[string]string{"Darwin": "cmd+l", "Windows": "ctrl+l", "Linux": "ctrl+l"}
	closeAppHotkey = map[string]string{"Darwin": "cmd+q", "Windows": "alt+f4", "Linux": "alt+f4"}
	newTabHotkey   = map[string]string{"Darwin": "cmd+t", "Windows": "ctrl+t", "Linux": "ctrl+t"}
	defaultBrowser = map[string]string{"Darwin": "Safari", "Windows": "Edge", "Linux": "Firefox"}
)

func platformOr(m map[string]string, fallback string) string {
	if v, ok := m[config.Platform]; ok {
		return v
	}
	return fallback
}

// browserNames are recognised so "open Safari and search for X" searches in the
// browser the user just opened, instead of launching a second one on top of it.
var browserNames = map[string]bool{
	"safari": true, "chrome": true, "google chrome": true, "firefox": true,
	"edge": true, "microsoft edge": true, "brave": true, "brave browser": true,
	"opera": true, "vivaldi": true, "arc": true, "chromium": true,
	"duckduckgo": true, "tor browser": true,
}

func isBrowser(appName string) bool {
	return browserNames[strings.ToLower(strings.TrimSpace(appName))]
}

// webDestinations are names that mean a website far more often than an
// application.
//
// Consulted before the app index, but only for an *inexact* app match — so a
// machine with a real YouTube.app still opens the app, while "google" (which
// only reaches an app by being a substring of "Google Chrome") goes to the web
// where the user meant.
var webDestinations = map[string]string{
	"google":         "https://www.google.com",
	"gmail":          "https://mail.google.com",
	"youtube":        "https://www.youtube.com",
	"github":         "https://github.com",
	"stackoverflow":  "https://stackoverflow.com",
	"stack overflow": "https://stackoverflow.com",
	"wikipedia":      "https://www.wikipedia.org",
	"reddit":         "https://www.reddit.com",
	"chatgpt":        "https://chatgpt.com",
}

// looksLikeURL reports whether target is an address rather than a place inside
// an app.
//
// "go to github.com" is a browser instruction wherever it appears; "go to
// settings" is one for whatever is already on screen.
func looksLikeURL(target string) bool {
	target = strings.TrimSpace(target)
	lower := strings.ToLower(target)
	return strings.HasPrefix(lower, "http://") ||
		strings.HasPrefix(lower, "https://") ||
		strings.HasPrefix(lower, "www.") ||
		(!strings.Contains(target, " ") && strings.Contains(target, "."))
}

// SearchURL is the address that runs query as a web search.
func SearchURL(query string) string {
	return strings.ReplaceAll(config.WebSearchURL, "{query}",
		url.QueryEscape(strings.TrimSpace(query)))
}

func step(action, text, reasoning string) Step {
	return Step{Action: action, Text: text, Reasoning: reasoning}
}

func wait(seconds float64, reason string) Step {
	return Step{Action: ActionWait, Seconds: seconds, Reasoning: reason}
}

// ---------------------------------------------------------------------------
// Atomic plan builders
// ---------------------------------------------------------------------------

// planOpenApp brings an application to the front.
//
// One deterministic step where LaunchServices is available, six blind ones
// where it is not. The keystroke version is what the whole plan used to be
// built on, and it is worth spelling out why it went: it assumes the launcher
// opened, that it had finished indexing, that the first result is the app the
// user meant, and that nothing stole focus between the six — and every one of
// those assumptions failing types an application name into somebody's document.
func planOpenApp(appName string) []Step {
	if sys.CanLaunchNatively() {
		return []Step{step(ActionLaunch, appName, "Open "+appName)}
	}
	launcher := platformOr(launcherHotkey, "super")
	return []Step{
		step(ActionHotkey, launcher, "Open launcher to search for "+appName),
		wait(0.8, "Wait for launcher to appear"),
		step(ActionType, appName, "Type application name: "+appName),
		wait(0.5, "Wait for search results"),
		step(ActionHotkey, "enter", "Launch "+appName),
		wait(2.0, "Wait for "+appName+" to open"),
	}
}

// planURLBar puts text into the URL bar of an already-open browser.
//
// Searching and navigating differ only in their wording — sharing the body is
// what keeps a fix to one from missing the other.
func planURLBar(text string, searching bool) []Step {
	what, focus, execute, waited := "URL", "Focus browser URL bar",
		"Navigate to URL", "Wait for page to load"
	if searching {
		what, focus, execute, waited = "search query", "Focus browser URL/search bar",
			"Execute search", "Wait for search results to load"
	}
	return []Step{
		step(ActionHotkey, platformOr(urlBarHotkey, "ctrl+l"), focus),
		wait(0.3, "Wait for URL bar focus"),
		step(ActionType, text, "Type "+what+": "+text),
		step(ActionHotkey, "enter", execute),
		wait(2.0, waited),
	}
}

// planInBrowser navigates the browser to text — a query or an address.
func planInBrowser(text string, searching bool, browser string) []Step {
	if sys.CanLaunchNatively() {
		target, reasoning := text, "Open "+text
		if searching {
			target, reasoning = SearchURL(text), "Search the web for "+text
		}
		s := step(ActionOpenURL, target, reasoning)
		// Named browser only when the user named one; otherwise the machine's
		// default handler wins, which is what "open github.com" should do.
		s.App = browser
		return []Step{s}
	}
	if browser == "" {
		browser = platformOr(defaultBrowser, "Safari")
	}
	return append(planOpenApp(browser), planURLBar(text, searching)...)
}

// planCloseApp closes an application.
//
// Focus it first, then send the platform's quit chord. The focus half is
// deterministic where LaunchServices exists; the quit half stays a keystroke
// because AppleScript's `quit` blocks on a per-app Automation prompt the first
// time it is used, and an emergency stop should never be the thing waiting on a
// dialog.
func planCloseApp(appName string) []Step {
	closeKey := platformOr(closeAppHotkey, "alt+f4")

	if sys.CanLaunchNatively() {
		return []Step{
			step(ActionLaunch, appName, "Bring "+appName+" to the front to close it"),
			step(ActionHotkey, closeKey, "Close "+appName),
		}
	}
	launcher := platformOr(launcherHotkey, "super")
	return []Step{
		step(ActionHotkey, launcher, "Open launcher to find "+appName),
		wait(0.8, "Wait for launcher"),
		step(ActionType, appName, "Type app name: "+appName),
		wait(0.5, "Wait for search results"),
		step(ActionHotkey, "enter", "Switch to "+appName),
		wait(1.0, "Wait for "+appName+" to be in focus"),
		step(ActionHotkey, closeKey, "Close "+appName),
	}
}

// planCreateFolder creates a folder via Terminal.
//
// The name is shell-quoted. It arrives verbatim from the user, and this string
// is typed into a live shell and executed: unquoted, "My Notes" silently
// creates two folders and "notes; rm -rf ~/Documents" runs the second command.
// The "~" stays outside the quoting so the shell still expands it.
func planCreateFolder(folderName, path string) []Step {
	base := "~/Desktop/"
	if path != "" {
		base = strings.TrimRight(path, "/") + "/"
	}
	return append(planOpenApp("Terminal"),
		step(ActionType, "mkdir -p "+base+ShellQuote(folderName),
			"Type mkdir command for "+folderName),
		step(ActionHotkey, "enter", "Execute mkdir"),
		wait(0.5, "Wait for folder creation"),
	)
}

// shellSafe matches what needs no quoting, mirroring Python's shlex.quote.
var shellSafe = regexp.MustCompile(`^[a-zA-Z0-9_@%+=:,./-]+$`)

// ShellQuote makes s safe to paste into a shell command line.
//
// Exported because it is the security-relevant half of planCreateFolder and
// deserves to be testable on its own: this is the one string in the plan that
// gets executed rather than typed into a text field.
func ShellQuote(s string) string {
	if s == "" {
		return "''"
	}
	if shellSafe.MatchString(s) {
		return s
	}
	// Single quotes protect everything except a single quote itself, which has
	// to leave the quoted run, be escaped, and re-enter it.
	return "'" + strings.ReplaceAll(s, "'", `'"'"'`) + "'"
}

func planTypeText(text string) []Step {
	return []Step{step(ActionType, text, "Type text: "+text)}
}

func planNewTab() []Step {
	return []Step{
		step(ActionHotkey, platformOr(newTabHotkey, "ctrl+t"), "Open new browser tab"),
		wait(0.5, "Wait for new tab"),
	}
}

// ---------------------------------------------------------------------------
// Compound-command splitting
//
// "and" / "then" / "," join two commands often enough to be worth splitting on,
// but they appear inside a single command's argument far more often than that:
// "search for cats and dogs" is one search, not a search plus a task called
// "dogs". So a separator only splits when what follows actually starts a new
// command; otherwise it is part of the argument and is stitched back in.
// ---------------------------------------------------------------------------

// separatorRE also consumes a connective that follows a comma (", then open
// Notes"); both have to go together, or the fragment starts with a bare "then"
// and no longer looks like a command.
var separatorRE = regexp.MustCompile(`(?i)(\s*,\s*(?:and\s+|then\s+)?|\s+(?:and|then)\s+(?:then\s+)?)`)

// commandVerbs are the words that begin an instruction.
//
// Kept in step with `strongVerbs` and the maintenance verbs in
// `worker/routing.go` on purpose: that file decides a message is a desktop
// command at all, and every verb it recognises has to be one this can split on
// too. They drifted apart once, and the result was that "clear cache" was
// routed here as automation and then silently glued onto the end of whatever
// preceded it — "open cache directory and clear cache" planned a launch of an
// application called "cache directory" and nothing else.
const commandVerbs = `open|launch|start|run|search|google|look\s+up|go\s+to|` +
	`navigate\s+to|visit|browse\s+to|close|quit|exit|kill|create|make|new|` +
	`type|write|enter|play|click|scroll|paste|(?:un)?subscribe|switch\s+to|` +
	`minimi[sz]e|maximi[sz]e|download|install|screenshot|` +
	`delete|remove|move|copy|rename|clear|empty|flush|purge|clean|wipe|free\s+up`

var commandLeadRE = regexp.MustCompile(`(?i)^(?:` + commandVerbs + `)\b`)

// shortArgLeadRE marks the sub-commands whose argument is a *name* — an
// application, a URL, a window — rather than prose.
//
// Only after one of these is a bare command verb safe to treat as the start of
// a new instruction. "type clear the cache" and "search for clear and present
// danger" both contain a command verb inside an argument that is meant to be
// taken literally, and splitting those would type half a sentence or search for
// the wrong thing.
// "run" is deliberately absent. "run npm install" is a whole command line, not
// an application called "npm" followed by an instruction to install something —
// so a bare verb after "run" belongs to its argument. A "run" clause can still
// be split *to*, it just does not go on splitting what follows it.
var shortArgLeadRE = regexp.MustCompile(`(?i)^(?:open|launch|start|close|quit|exit|kill|` +
	`switch\s+to|go\s+to|navigate\s+to|visit|browse\s+to)\b`)

// bareLeadRE finds a command verb that begins a later clause with no connective
// in front of it.
//
// People write commands as bare sequences — "open safari search youtube" — far
// more often than they punctuate them. Without this the whole tail was taken as
// the application's name, and Aether tried to launch an app called "safari
// search youtube": a step that cannot succeed, which then aborted the rest of
// the plan and dumped the remainder on the vision loop.
//
// Leftmost match, so a sentence splits at the *first* new command rather than
// the last.
var bareLeadRE = regexp.MustCompile(`(?i)\s+((?:` + commandVerbs + `)\b.*)$`)

// determinerTailRE marks a head that has been cut mid-phrase.
//
// "open the search folder" would otherwise split into "open the" and "search
// folder": the verb there is part of the *name* of the thing being opened, and
// a head ending in a determiner is the sign that the split landed inside a noun
// phrase rather than between two commands.
var determinerTailRE = regexp.MustCompile(`(?i)\s(?:the|a|an|my|your|this|that|some|all)$`)

// splitSubtasks splits task into the separate commands it contains.
//
// Two passes, because commands are joined two different ways: with a connective
// ("open Safari and search YouTube") and without one ("open Safari search
// YouTube"). The connective pass runs first so that its fragments are then each
// checked for a bare command of their own.
func splitSubtasks(task string) []string {
	var out []string
	for _, part := range splitOnConnectives(task) {
		out = append(out, splitBareCommands(part)...)
	}
	return out
}

// splitBareCommands breaks "open safari search youtube" into "open safari" and
// "search youtube".
//
// Loops, so a run of three bare commands splits into three rather than two.
func splitBareCommands(sub string) []string {
	var out []string
	current := strings.TrimSpace(sub)

	// Only a name-taking command can be followed by a bare one; everything else
	// owns the rest of its sentence as an argument.
	for shortArgLeadRE.MatchString(current) {
		loc := bareLeadRE.FindStringSubmatchIndex(current)
		if loc == nil {
			break
		}
		head := strings.TrimSpace(current[:loc[0]])
		// A head of just the verb ("open", then "search …") names nothing to
		// open, and a head cut off after a determiner has split a noun phrase in
		// half. Both mean this was one command, not two.
		if head == "" || !strings.ContainsRune(head, ' ') || determinerTailRE.MatchString(head) {
			break
		}
		out = append(out, head)
		current = strings.TrimSpace(current[loc[2]:])
	}

	if current != "" {
		out = append(out, current)
	}
	return out
}

// splitOnConnectives splits task on separators that genuinely begin a new
// command.
func splitOnConnectives(task string) []string {
	// Rebuilt as the alternating [fragment, separator, fragment, …] list that
	// Python's re.split with a capturing group produces, because the stitching
	// below needs the separator text back verbatim.
	locs := separatorRE.FindAllStringIndex(task, -1)
	pieces := make([]string, 0, len(locs)*2+1)
	last := 0
	for _, loc := range locs {
		pieces = append(pieces, task[last:loc[0]], task[loc[0]:loc[1]])
		last = loc[1]
	}
	pieces = append(pieces, task[last:])

	subs := []string{pieces[0]}
	for i := 1; i+1 < len(pieces); i += 2 {
		separator, fragment := pieces[i], pieces[i+1]
		if commandLeadRE.MatchString(strings.TrimSpace(fragment)) {
			subs = append(subs, fragment)
		} else {
			subs[len(subs)-1] += separator + fragment
		}
	}

	out := make([]string, 0, len(subs))
	for _, s := range subs {
		if trimmed := strings.TrimSpace(s); trimmed != "" {
			out = append(out, trimmed)
		}
	}
	return out
}

// ---------------------------------------------------------------------------
// Sub-command grammar
// ---------------------------------------------------------------------------

var (
	reNewTab = regexp.MustCompile(`(?i)^(?:open\s+(?:a\s+)?new\s+tab|new\s+tab)\s*$`)
	reOpen   = regexp.MustCompile(`(?i)^(?:open|launch|start|run)\s+(?:the\s+)?(.+)$`)

	// "google X" and "look X up" name the web outright. A bare "search for X"
	// does not: after "open Roblox and search for friends" it means Roblox's own
	// search, and answering it with a Google query for "friends" is a different
	// task.
	reWebSearch = regexp.MustCompile(`(?i)^(?:google\s+|look\s+up\s+)(.+)$`)
	reSearch    = regexp.MustCompile(`(?i)^search\s+(?:for\s+)?(.+)$`)

	// localSearchCue names a location on this machine rather than the web. It
	// exists because reSearch's default — nothing in front, so it must be the
	// web — is a confident guess in exactly the case it is wrong: "search for
	// pdfs in my downloads" has no app open either, and used to become a
	// Google query for "pdfs in my downloads" that found nothing real.
	//
	// Deliberately narrow phrases ("in my downloads", "on my desktop") rather
	// than bare words ("desktop", "downloads") — those also show up in
	// ordinary web queries ("search for desktop wallpapers"), and firing on
	// the bare word would defer a real web search instead of fixing anything.
	// A false positive here just costs the slower, model-based path instead
	// of the instant one; the search still runs correctly either way. A false
	// negative is the bug this exists to catch, so when even this narrower
	// phrasing misses one, that is the direction to extend it in.
	localSearchCue = regexp.MustCompile(`(?i)\b(?:on|in)\s+(?:my|this)\s+` +
		`(?:desktop|downloads?|documents?|computer|mac|pc|files?)\b`)

	reGoto      = regexp.MustCompile(`(?i)^(?:go\s+to|navigate\s+to|visit|browse\s+to)\s+(.+)$`)
	reClose     = regexp.MustCompile(`(?i)^(?:close|quit|exit|kill)\s+(?:the\s+)?(.+)$`)
	reCreateDir = regexp.MustCompile(`(?i)^(?:create|make|new)\s+(?:a\s+)?(?:new\s+)?(?:folder|directory|dir)\s+` +
		`(?:called\s+|named\s+)?(.+)$`)
	reType = regexp.MustCompile(`(?i)^(?:type|write|enter)\s+(.+)$`)

	// appNameTail separates an application's name from a clause about what to
	// do with it.
	//
	// The capture in reOpen is greedy, and the compound splitter only rescues it
	// when the tail starts with one of the command verbs. "open roblox and find
	// my friends" starts its tail with "find", which is not one of them — so the
	// whole sentence was taken as the application name and typed into Spotlight,
	// which of course matched nothing.
	//
	// An app whose real name contains one of these words ("Command and Conquer")
	// loses the tail to the vision loop, which then sees the launcher on screen
	// and can finish the job. That is the safe direction to be wrong in.
	appNameTail = regexp.MustCompile(`(?i)\s+(?:and|then|&|to|so|for|with|about|using)\s+.+$|\s*,.+$`)

	// tailConnective strips the connective itself: the goal is "find my
	// friends", not "and find my friends".
	tailConnective = regexp.MustCompile(`(?i)^(?:and|then|&|to|so|for|with|about|using)\s+`)
)

// maxAppNameWords is the longest a plausible application name is.
//
// "Visual Studio Code" is three. Anything longer is a sentence, and a sentence
// typed into a launcher matches nothing — better to let the vision loop read
// the screen instead.
const maxAppNameWords = 4

// splitAppName splits "roblox and find my friends" into ("roblox", "find my
// friends").
//
// Returns an empty name when what is left does not look like an application
// name at all, which hands the whole thing to the vision loop rather than
// guessing at a launcher query.
func splitAppName(phrase string) (name, remainder string) {
	if loc := appNameTail.FindStringIndex(phrase); loc != nil {
		name = strings.TrimSpace(phrase[:loc[0]])
		tail := strings.TrimSpace(phrase[loc[0]:loc[1]])
		tail = strings.TrimSpace(strings.TrimPrefix(tail, ","))
		remainder = tailConnective.ReplaceAllString(tail, "")
	} else {
		name = strings.TrimSpace(phrase)
	}

	if name == "" || len(strings.Fields(name)) > maxAppNameWords {
		return "", strings.TrimSpace(phrase)
	}
	return name, remainder
}

// ---------------------------------------------------------------------------
// Main parser
// ---------------------------------------------------------------------------

// Resolver reports what an installed application is really called. Injected so
// tests do not depend on what happens to be installed on the machine.
type Resolver func(name string) (string, bool)

// Planner parses tasks. The zero value uses the real application index.
type Planner struct {
	// Resolve is nil in production, meaning sys.ResolveApp.
	Resolve Resolver
}

func (p Planner) resolve(name string) (string, bool) {
	if p.Resolve != nil {
		return p.Resolve(name)
	}
	return sys.ResolveApp(name)
}

// namesAnInstalledApp is deliberately strict, and only consulted for
// webDestinations.
//
// A *loose* hit does not count: "google" reaches Google Chrome only by being a
// substring of it, and somebody who says "open google" wants the search page,
// not a browser sitting on a blank tab. An exact hit does — a machine with a
// real YouTube.app should open the app.
func (p Planner) namesAnInstalledApp(name string) bool {
	real, ok := p.resolve(name)
	return ok && sys.Fold(real) == sys.Fold(name)
}

// Parse turns a task into steps plus an interactive remainder.
func (p Planner) Parse(task string) Result {
	task = strings.TrimSpace(task)
	if task == "" {
		return Result{}
	}

	var allSteps []Step
	var goals []string
	// frontApp is what the plan has put in front of the user so far. It decides
	// what the sub-commands after it can mean: "search for friends" is a web
	// search on a bare desktop and Roblox's own search once Roblox is open.
	frontApp := ""

	for _, sub := range splitSubtasks(task) {
		steps, nowInFront, unparsed := p.parseSingle(sub, frontApp)
		frontApp = nowInFront
		allSteps = append(allSteps, steps...)
		if unparsed != "" {
			goals = append(goals, unparsed)
		}
	}

	goal := strings.Join(goals, "; ")

	if len(allSteps) > 0 {
		log.Printf("[aether] planned %d deterministic steps for: %s", len(allSteps), task)
	}
	if goal != "" {
		log.Printf("[aether] interactive goal remaining: %s", goal)
	}
	if len(allSteps) == 0 && goal == "" {
		log.Printf("[aether] no steps or goals could be parsed from: %s", task)
	}

	return Result{Steps: allSteps, InteractiveGoal: goal}
}

// parseSingle parses one sub-command.
//
// frontApp is the application the plan has opened so far, "" for none. Returns
// the steps, the app now in front, and the unparsed remainder.
//
// Anything this is not sure of comes back as the remainder rather than being
// guessed at. The remainder goes to the vision loop, which can look at the
// screen; a regex cannot, so a regex that guesses is just a confident mistake
// typed into a live desktop.
func (p Planner) parseSingle(subTask, frontApp string) ([]Step, string, string) {
	text := strings.TrimSpace(subTask)

	// "new tab" / "open a new tab" — checked before the generic "open" rule,
	// which would otherwise launch an application called "a new tab".
	if reNewTab.MatchString(text) {
		return planNewTab(), frontApp, ""
	}

	// "open [app]", plus anything the sentence went on to say about it.
	if m := reOpen.FindStringSubmatch(text); m != nil {
		app, remainder := splitAppName(m[1])
		if app == "" {
			log.Printf("[aether] not an application name — deferring to the screen: %q", text)
			return nil, frontApp, text
		}

		if site, isSite := webDestinations[strings.ToLower(strings.TrimSpace(app))]; isSite &&
			!p.namesAnInstalledApp(app) {
			query := ""
			if remainder != "" {
				if sm := reSearch.FindStringSubmatch(remainder); sm != nil {
					query = strings.TrimSpace(sm[1])
				}
			}
			if query != "" {
				// "open google and search for x" is one web search, not an app
				// launch followed by a goal the vision loop has to work out
				// from a screenshot.
				return p.planWeb(query, frontApp, true)
			}
			return []Step{step(ActionOpenURL, site, "Open "+app)},
				platformOr(defaultBrowser, "Safari"), remainder
		}

		// Note what is deliberately *not* happening here: the app name is not
		// rewritten to whatever is installed. Turning "roblox" into "Roblox" at
		// plan time would make the planner's output depend on which machine it
		// ran on, and a plan is supposed to be the same everywhere. The real
		// name is resolved at the moment it reaches LaunchServices, which is
		// the only place that actually needs it.
		return planOpenApp(app), app, remainder
	}

	// "google [query]" / "look up [query]" — the web, explicitly.
	if m := reWebSearch.FindStringSubmatch(text); m != nil {
		return p.planWeb(strings.TrimSpace(m[1]), frontApp, true)
	}

	// "search for [query]" — the web only when nothing else is in front to
	// search in, and nothing in the phrasing points at this machine instead.
	if m := reSearch.FindStringSubmatch(text); m != nil {
		if frontApp != "" && !isBrowser(frontApp) {
			log.Printf("[aether] searching inside %s rather than the web: %q", frontApp, text)
			return nil, frontApp, text
		}
		if localSearchCue.MatchString(text) {
			log.Printf("[aether] %q names a location on this machine — deferring to the model rather than guessing a web query", text)
			return nil, frontApp, text
		}
		return p.planWeb(strings.TrimSpace(m[1]), frontApp, true)
	}

	// "go to [url]" / "navigate to [url]" / "visit [url]"
	if m := reGoto.FindStringSubmatch(text); m != nil {
		target := strings.TrimSpace(m[1])
		if !looksLikeURL(target) {
			// "go to the settings pane" is an instruction for whatever is
			// already on screen, not for a browser.
			log.Printf("[aether] navigating inside the current app rather than the web: %q", text)
			return nil, frontApp, text
		}
		return p.planWeb(target, frontApp, false)
	}

	// "close [app]" / "quit [app]"
	if m := reClose.FindStringSubmatch(text); m != nil {
		app, remainder := splitAppName(m[1])
		if app == "" {
			return nil, frontApp, text
		}
		// Whatever was in front has just been closed.
		return planCloseApp(app), "", remainder
	}

	// "create folder [name]" / "make a new directory [name]"
	if m := reCreateDir.FindStringSubmatch(text); m != nil {
		name := strings.Trim(strings.TrimSpace(m[1]), `"'`)
		return planCreateFolder(name, ""), "Terminal", ""
	}

	// "type [text]" / "write [text]"
	if m := reType.FindStringSubmatch(text); m != nil {
		return planTypeText(strings.TrimSpace(m[1])), frontApp, ""
	}

	// Unrecognised sub-command — mark it as an interactive goal.
	log.Printf("[aether] sub-command requires vision interaction: %q", subTask)
	return nil, frontApp, subTask
}

// planWeb drives a browser — reusing the open one, or launching the default.
func (p Planner) planWeb(target, frontApp string, searching bool) ([]Step, string, string) {
	alreadyOpen := ""
	if isBrowser(frontApp) {
		alreadyOpen = frontApp
	}
	fallback := platformOr(defaultBrowser, "Safari")

	if sys.CanLaunchNatively() {
		// LaunchServices puts the address straight into a tab, so an open
		// browser needs no URL-bar keystrokes either. The browser is named only
		// when the plan already opened one — otherwise "go to github.com"
		// should honour the machine's own default handler.
		steps := planInBrowser(target, searching, alreadyOpen)
		if alreadyOpen != "" {
			return steps, alreadyOpen, ""
		}
		return steps, fallback, ""
	}

	if alreadyOpen != "" {
		return planURLBar(target, searching), alreadyOpen, ""
	}
	return planInBrowser(target, searching, ""), fallback, ""
}
