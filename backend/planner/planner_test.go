package planner

import (
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"github.com/azuredrive/aether/backend/sys"
)

// TestMain registers a fake sidecar for the whole package so
// sys.CanLaunchNatively() reports true and nativeOnly's tests actually run,
// instead of silently skipping. The gate used to be a platform check and is
// now "is a sidecar registered" — nothing here ever registered one, so every
// nativeOnly test quietly stopped running. The fake speaks the real gRPC
// contract sys's own supervision tests use; these tests only need
// CanLaunchNatively() to be true, never a real Launch call, so starting it is
// enough.
func TestMain(m *testing.M) {
	dir, err := os.MkdirTemp("", "aether-planner-fakesidecar")
	if err != nil {
		fmt.Fprintf(os.Stderr, "planner: %v\n", err)
		os.Exit(1)
	}

	name := "fakesidecar"
	if runtime.GOOS == "windows" {
		// Windows resolves an exec by its literal file name — an absolute
		// path with no extension is never found, unlike on Unix where the
		// executable bit is what matters.
		name += ".exe"
	}
	bin := filepath.Join(dir, name)
	build := exec.Command("go", "build", "-o", bin, "../sys/internal/fakesidecar")
	if out, err := build.CombinedOutput(); err != nil {
		fmt.Fprintf(os.Stderr, "planner: build fake sidecar: %v\n%s\n", err, out)
		os.RemoveAll(dir)
		os.Exit(1)
	}

	side, err := sys.StartSidecar(bin, sys.SidecarOptions{})
	if err != nil {
		fmt.Fprintf(os.Stderr, "planner: start fake sidecar: %v\n", err)
		os.RemoveAll(dir)
		os.Exit(1)
	}
	sys.UseSidecar(side)

	code := m.Run()

	side.Stop()
	os.RemoveAll(dir)
	os.Exit(code)
}

// A fixed application index. Asserting against whatever happens to be installed
// on the machine running the suite would make these pass or fail by accident.
func fakeResolver(names ...string) Resolver {
	index := make(map[string]string, len(names))
	for _, n := range names {
		index[sys.Fold(n)] = n
	}
	return func(name string) (string, bool) { return sys.ResolveIn(index, name) }
}

func testPlanner() Planner {
	return Planner{Resolve: fakeResolver(
		"Safari", "Google Chrome", "Visual Studio Code", "Roblox", "Terminal",
	)}
}

func actions(t *testing.T, task string) []Step {
	t.Helper()
	return testPlanner().Parse(task).Steps
}

// kinds lists the action names in order, which is how most of these assert: the
// exact wording of a reasoning string is not the contract, the sequence is.
func kinds(steps []Step) []string {
	out := make([]string, len(steps))
	for i, s := range steps {
		out[i] = s.Action
	}
	return out
}

// nativeOnly skips a test that asserts the LaunchServices shape on a platform
// that has no such path. The keystroke fallback is a genuinely different plan,
// not a degraded version of the same one, so asserting one shape against the
// other would only mean writing the test twice.
func nativeOnly(t *testing.T) {
	t.Helper()
	if !sys.CanLaunchNatively() {
		t.Skip("no native launch path on this platform")
	}
}

func TestOpeningAnAppEmitsTheNameAsSpoken(t *testing.T) {
	nativeOnly(t)
	// Resolution happens at the LaunchServices boundary, not here, so a plan is
	// the same on every machine.
	for _, spoken := range []string{"chrome", "vscode"} {
		steps := actions(t, "open "+spoken)
		if len(steps) != 1 || steps[0].Action != ActionLaunch || steps[0].Text != spoken {
			t.Errorf("open %s -> %+v, want a single launch of %q", spoken, steps, spoken)
		}
	}
}

func TestBrowserAndSearchBecomeALaunchAndOneURL(t *testing.T) {
	nativeOnly(t)
	steps := actions(t, "open chrome and search for cats")
	if len(steps) != 2 {
		t.Fatalf("got %d steps, want 2: %+v", len(steps), steps)
	}
	if steps[0].Action != ActionLaunch || steps[0].Text != "chrome" {
		t.Errorf("first step %+v, want launch chrome", steps[0])
	}
	if steps[1].Action != ActionOpenURL || !strings.Contains(steps[1].Text, "q=cats") {
		t.Errorf("second step %+v, want a cats search", steps[1])
	}
	if steps[1].App != "chrome" {
		t.Errorf("search should target the browser just opened, got %q", steps[1].App)
	}
}

func TestGoogleMeansTheWebNotTheBrowserItIsASubstringOf(t *testing.T) {
	nativeOnly(t)
	// The bug this guards: "google" reaches Google Chrome by substring, so the
	// plan launched a browser on a blank tab and shoved the search at the
	// vision loop.
	result := testPlanner().Parse("open google and search for python tutorials")
	if result.InteractiveGoal != "" {
		t.Errorf("nothing should reach the vision loop, got %q", result.InteractiveGoal)
	}
	last := result.Steps[len(result.Steps)-1]
	if last.Action != ActionOpenURL || !strings.Contains(last.Text, "q=python+tutorials") {
		t.Errorf("last step %+v, want a python tutorials search", last)
	}
	for _, s := range result.Steps {
		if s.Action == ActionLaunch {
			t.Errorf("no browser should be launched blind, got %+v", s)
		}
	}
}

func TestAnInstalledAppBeatsAWebDestination(t *testing.T) {
	nativeOnly(t)
	// A machine with a real YouTube.app should open the app. The web mapping is
	// only a fallback for names that reach no application exactly.
	p := Planner{Resolve: fakeResolver("YouTube")}
	steps := p.Parse("open youtube").Steps
	if len(steps) != 1 || steps[0].Action != ActionLaunch {
		t.Errorf("got %+v, want a launch of the installed app", steps)
	}
}

func TestABareWebDestinationOpensItsSite(t *testing.T) {
	steps := actions(t, "open google")
	if len(steps) != 1 || steps[0].Text != "https://www.google.com" {
		t.Errorf("got %+v, want the google site", steps)
	}
}

func TestTheAppOpensAndTheRestReachesTheScreen(t *testing.T) {
	for _, task := range []string{
		"open spotify and play some jazz",
		"open vscode and create a new project called demo",
	} {
		result := testPlanner().Parse(task)
		if len(result.Steps) == 0 {
			t.Errorf("%q: the app should still be opened", task)
		}
		if result.InteractiveGoal == "" {
			t.Errorf("%q: the rest must reach the vision loop", task)
		}
	}
}

func TestASearchInsideAnAppIsNotAWebSearch(t *testing.T) {
	nativeOnly(t)
	// Googling "friends" is a different task from Roblox's friend search.
	result := testPlanner().Parse("open roblox and search for friends")
	if len(result.Steps) != 1 || result.Steps[0].Action != ActionLaunch {
		t.Fatalf("got %+v, want only a launch", result.Steps)
	}
	if result.InteractiveGoal != "search for friends" {
		t.Errorf("goal %q, want %q", result.InteractiveGoal, "search for friends")
	}
}

func TestASearchNamingALocalFolderIsNotAWebSearch(t *testing.T) {
	// "search for pdfs in my downloads" has nothing open either, so the old
	// rule — nothing in front, so it must be the web — guessed a Google
	// query for "pdfs in my downloads" that found nothing real. Deferring
	// lets the model-based planner route it to search_files instead, which
	// actually queries the filesystem.
	for _, task := range []string{
		"search for pdfs in my downloads",
		"search for images on my desktop",
		"search for the report in my documents",
		"search for notes on this computer",
	} {
		result := testPlanner().Parse(task)
		if len(result.Steps) != 0 || result.InteractiveGoal != task {
			t.Errorf("%q: got %+v / %q, want it deferred whole to the model",
				task, result.Steps, result.InteractiveGoal)
		}
	}
}

// TestASearchNamingTheWordDesktopIsStillAWebSearch guards the other
// direction: "desktop" and "downloads" are also ordinary English words, and
// localSearchCue is deliberately phrase-shaped ("on my desktop") rather than
// word-shaped so it does not defer a real web search just because it
// mentions one.
func TestASearchNamingTheWordDesktopIsStillAWebSearch(t *testing.T) {
	result := testPlanner().Parse("search for desktop wallpapers")
	if len(result.Steps) != 1 || result.Steps[0].Action != ActionOpenURL {
		t.Errorf("got %+v, want an ordinary web search, not a deferral", result.Steps)
	}
}

func TestGoogleAlwaysMeansTheWebEvenInsideAnApp(t *testing.T) {
	nativeOnly(t)
	// "search" is ambiguous once an app is in front; "google" never is.
	result := testPlanner().Parse("open roblox and google minecraft")
	last := result.Steps[len(result.Steps)-1]
	if last.Action != ActionOpenURL || !strings.Contains(last.Text, "q=minecraft") {
		t.Errorf("got %+v, want an explicit web search", result.Steps)
	}
}

func TestASentenceIsNeverSentToALauncher(t *testing.T) {
	task := "open the file I was working on yesterday afternoon"
	result := testPlanner().Parse(task)
	if len(result.Steps) != 0 {
		t.Errorf("got %+v, want nothing acted on", result.Steps)
	}
	if result.InteractiveGoal == "" {
		t.Error("the whole sentence should reach the vision loop")
	}
}

func TestAURLNavigatesButAPlaceInsideAnAppDoesNot(t *testing.T) {
	if steps := actions(t, "go to github.com"); len(steps) == 0 {
		t.Error("go to github.com produced no navigation")
	}
	result := testPlanner().Parse("go to the settings pane")
	if len(result.Steps) != 0 || result.InteractiveGoal != "go to the settings pane" {
		t.Errorf("got %+v / %q, want it deferred to the screen", result.Steps, result.InteractiveGoal)
	}
}

func TestSearchURLsEscapeWhatWouldBreakThem(t *testing.T) {
	got := SearchURL("rust & go")
	if !strings.Contains(got, "rust+%26+go") {
		t.Errorf("SearchURL = %q, want the ampersand escaped", got)
	}
	// safe=active is the same family-friendly guarantee the retrieval path
	// makes, and this one puts results on screen rather than into a prompt.
	if !strings.Contains(got, "safe=active") {
		t.Errorf("SearchURL = %q, want safe search kept on", got)
	}
}

func TestEmptyTaskDoesNothing(t *testing.T) {
	for _, task := range []string{"", "   "} {
		result := testPlanner().Parse(task)
		if len(result.Steps) != 0 || result.InteractiveGoal != "" {
			t.Errorf("%q produced %+v / %q", task, result.Steps, result.InteractiveGoal)
		}
	}
}

// ---------------------------------------------------------------------------
// Compound splitting
// ---------------------------------------------------------------------------

func TestASeparatorInsideAnArgumentDoesNotSplit(t *testing.T) {
	// "search for cats and dogs" is one search, not a search plus a task called
	// "dogs".
	for _, task := range []string{
		"search for cats and dogs",
		"type hello and goodbye",
		"search for cats and dogs and birds",
	} {
		if got := splitSubtasks(task); len(got) != 1 {
			t.Errorf("%q split into %q, want one command", task, got)
		}
	}
}

func TestASeparatorBeforeARealCommandDoesSplit(t *testing.T) {
	for _, task := range []string{
		"open safari and open notes",
		"open safari, then open notes",
		"open safari, open notes",
		"open safari then go to apple.com",
	} {
		if got := splitSubtasks(task); len(got) != 2 {
			t.Errorf("%q split into %q, want two commands", task, got)
		}
	}
}

func TestCommandsRunTogetherWithoutAConnectiveStillSplit(t *testing.T) {
	// People write commands as bare sequences far more often than they
	// punctuate them. Splitting only on "and"/"then"/"," meant "open safari
	// search youtube" took the whole tail as the application's name and planned
	// a launch of an app called "safari search youtube" — a step that cannot
	// succeed, and whose failure then aborted the rest of the plan.
	for _, tc := range []struct {
		task string
		want []string
	}{
		{
			"open safari search youtube",
			[]string{"open safari", "search youtube"},
		},
		{
			"open safari search youtube and play a hindi song",
			[]string{"open safari", "search youtube", "play a hindi song"},
		},
		{
			"launch terminal run npm install",
			[]string{"launch terminal", "run npm install"},
		},
		{
			"open cache directory and clear cache",
			[]string{"open cache directory", "clear cache"},
		},
	} {
		got := splitSubtasks(tc.task)
		if strings.Join(got, "|") != strings.Join(tc.want, "|") {
			t.Errorf("%q split into %q, want %q", tc.task, got, tc.want)
		}
	}
}

func TestABareVerbInsideAnArgumentDoesNotSplit(t *testing.T) {
	// The other half of the rule above. A command verb appearing inside an
	// argument that is meant literally must not start a new command, or a typed
	// sentence is cut in half and a search runs on the wrong words.
	for _, task := range []string{
		// The argument of "type" is text, all of it.
		"type clear the cache",
		"type open the door",
		"write delete this line",
		// A verb that is part of the name of the thing being opened.
		"open the search folder",
		"open the downloads folder",
		// Free-text search arguments.
		"search for clear and present danger",
		"google how to open a jar",
	} {
		if got := splitSubtasks(task); len(got) != 1 {
			t.Errorf("%q split into %q, want one command", task, got)
		}
	}
}

func TestTheSplitterKnowsEveryVerbTheRouterDoes(t *testing.T) {
	// The router decides a message is a desktop command at all; this file
	// decides where one command ends and the next begins. A verb the router
	// accepts but the splitter does not is silently glued onto the end of
	// whatever preceded it — which is how "clear cache" ended up as part of an
	// application's name rather than a command of its own.
	for _, verb := range []string{
		"clear", "empty", "flush", "purge", "clean", "wipe", "delete",
		"remove", "move", "copy", "rename", "install", "download",
		"click", "scroll", "paste", "screenshot", "subscribe",
	} {
		task := "open safari and " + verb + " something"
		if got := splitSubtasks(task); len(got) != 2 {
			t.Errorf("%q split into %q, want the %q clause to be its own command",
				task, got, verb)
		}
	}
}

func TestSubscribeStartsItsOwnCommand(t *testing.T) {
	nativeOnly(t)
	// Regression: "subscribe" was missing from commandVerbs, so "search for X
	// and subscribe to his channel" never split — the whole tail was typed into
	// Google as part of the search query and the subscribe step never happened.
	result := testPlanner().Parse("search for alex ziskind and subscribe to his youtube channel")
	if len(result.Steps) != 1 || !strings.Contains(result.Steps[0].Text, "q=alex+ziskind") {
		t.Fatalf("got %+v, want only the search for %q", result.Steps, "alex ziskind")
	}
	if result.InteractiveGoal != "subscribe to his youtube channel" {
		t.Errorf("goal %q, want the subscribe clause handed to the vision loop", result.InteractiveGoal)
	}
}

func TestASplitFragmentNeverStartsWithABareConnective(t *testing.T) {
	// A comma may be followed by its own connective. Consuming only the comma
	// leaves a fragment starting with "then", which no longer looks like a
	// command and gets stitched back on.
	got := splitSubtasks("open safari, then open notes")
	if len(got) == 2 && strings.HasPrefix(strings.ToLower(got[1]), "then") {
		t.Errorf("fragment %q kept its connective", got[1])
	}
}

// ---------------------------------------------------------------------------
// The remaining sub-commands
// ---------------------------------------------------------------------------

func TestClosingAnAppFocusesItFirst(t *testing.T) {
	nativeOnly(t)
	// Sending the quit chord without focusing first quits whatever happens to
	// be in front, which is the user's work rather than the named app.
	steps := actions(t, "close safari")
	if got := kinds(steps); len(got) != 2 || got[0] != ActionLaunch || got[1] != ActionHotkey {
		t.Errorf("got %v, want a focus then a quit chord", got)
	}
}

func TestClosingAnAppClearsWhatIsInFront(t *testing.T) {
	nativeOnly(t)
	// The next sub-command must not think the closed app is still there.
	result := testPlanner().Parse("close roblox and search for cats")
	last := result.Steps[len(result.Steps)-1]
	if last.Action != ActionOpenURL || !strings.Contains(last.Text, "q=cats") {
		t.Errorf("got %+v, want the search to reach the web once the app closed", result.Steps)
	}
}

func TestNewTabIsNotAnApplicationCalledANewTab(t *testing.T) {
	for _, task := range []string{"new tab", "open a new tab", "open new tab"} {
		steps := actions(t, task)
		if len(steps) == 0 || steps[0].Action != ActionHotkey {
			t.Errorf("%q -> %+v, want a new-tab chord", task, steps)
		}
	}
}

func TestCreateFolderShellQuotesTheName(t *testing.T) {
	// This string is typed into a live shell and executed. Unquoted, "My Notes"
	// silently creates two folders and the injection below runs a second
	// command.
	steps := actions(t, `create a folder called notes; rm -rf ~/Documents`)
	typed := ""
	for _, s := range steps {
		if s.Action == ActionType && strings.HasPrefix(s.Text, "mkdir") {
			typed = s.Text
		}
	}
	if typed == "" {
		t.Fatalf("no mkdir step: %+v", steps)
	}
	if strings.Contains(typed, "; rm -rf") && !strings.Contains(typed, "'") {
		t.Errorf("mkdir command is injectable: %q", typed)
	}
	// The tilde stays outside the quoting or the shell stops expanding it and
	// the folder lands in a directory literally called "~".
	if !strings.HasPrefix(typed, "mkdir -p ~/Desktop/") {
		t.Errorf("mkdir command = %q, want it under ~/Desktop with ~ left unquoted", typed)
	}
}

func TestShellQuoteProtectsTheDangerousShapes(t *testing.T) {
	cases := map[string]string{
		"notes":       "notes", // already safe, left alone
		"":            "''",    // an empty name must still be an argument
		"My Notes":    "'My Notes'",
		"a'b":         `'a'"'"'b'`,
		"x; rm -rf /": "'x; rm -rf /'",
	}
	for in, want := range cases {
		if got := ShellQuote(in); got != want {
			t.Errorf("ShellQuote(%q) = %q, want %q", in, got, want)
		}
	}
}

func TestTypeKeepsTheUsersCase(t *testing.T) {
	// Lower-casing turns "type Hello World" into "hello world" and mangles the
	// case-sensitive part of a URL path.
	steps := actions(t, "type Hello World")
	if len(steps) != 1 || steps[0].Text != "Hello World" {
		t.Errorf("got %+v, want the case preserved", steps)
	}
}

// ---------------------------------------------------------------------------
// Rendering for the dispatcher
// ---------------------------------------------------------------------------

func TestAWaitStepCarriesItsDuration(t *testing.T) {
	// Waits only appear on the keystroke path, where they are the only thing
	// stopping the next step typing into a launcher that has not opened yet.
	if got := wait(1.5, "Wait for launcher").ToAction(); got["seconds"] != 1.5 {
		t.Errorf("wait action = %v, want the duration carried through", got)
	}
}

func TestToActionCarriesTheNamedBrowser(t *testing.T) {
	nativeOnly(t)
	steps := actions(t, "open chrome and search for cats")
	if got := steps[len(steps)-1].ToAction(); got["app"] != "chrome" {
		t.Errorf("action = %v, want the browser named", got)
	}
}

func TestActionsRendersTheWholePlan(t *testing.T) {
	result := testPlanner().Parse("open safari")
	if got := result.Actions(); len(got) != len(result.Steps) {
		t.Errorf("rendered %d actions for %d steps", len(got), len(result.Steps))
	}
}
