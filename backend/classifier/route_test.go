package classifier

import (
	"encoding/json"
	"testing"
)

// The label contract. Python writes LABELS in one order and Go reads weight
// rows by position, so a reordering upstream inverts every routing decision
// in the product — silently, and in the worst direction: conversation
// starts driving the pointer.
func TestRouteModelLabelsAreInTheOrderGoReadsThem(t *testing.T) {
	var m model
	if err := json.Unmarshal(routeModelJSON, &m); err != nil {
		t.Fatalf("route_model.json is unparseable: %v", err)
	}
	if len(m.Labels) != 2 {
		t.Fatalf("labels = %v, want exactly conversation and automation", m.Labels)
	}
	if m.Labels[routeConversation] != "conversation" {
		t.Errorf("label %d = %q, want conversation", routeConversation, m.Labels[routeConversation])
	}
	if m.Labels[routeAutomation] != "automation" {
		t.Errorf("label %d = %q, want automation", routeAutomation, m.Labels[routeAutomation])
	}
}

func TestIsAutomationSeparatesChoresFromConversation(t *testing.T) {
	// A sample, not a score: python/aether_train/check.py holds the floors.
	// What is asserted here is that the embedded model is the trained one and
	// is wired up the right way round — a model loaded with its labels
	// inverted still answers every call, just wrongly.
	for _, c := range []struct {
		task string
		want bool
	}{
		{"open chrome", true},
		{"empty the trash", true},
		{"my downloads folder is a mess", true},
		{"fire up spotify", true},
		{"delete everything in my downloads folder", true},

		{"my week was a mess", false},
		{"open the window it is stuffy in here", false},
		{"i had a good day today", false},
		{"forget everything", false},
		{"ugh", false},
	} {
		if got := IsAutomation(c.task); got != c.want {
			t.Errorf("IsAutomation(%q) = %v, want %v", c.task, got, c.want)
		}
	}
}

// The memory grammar in facts/ matches "delete everything", so routing this
// to conversation hands it to facts.DetectCommand as a ForgetAll and wipes
// the user's stored memory instead of cleaning their downloads. There is no
// undo, which is why it is a test rather than a comment.
func TestFilesystemWipesDoNotRouteToTheMemoryPath(t *testing.T) {
	for _, task := range []string{
		"delete everything in my downloads folder",
		"delete everything in downloads",
		"clear out everything in the trash",
		"wipe all the screenshots",
	} {
		if !IsAutomation(task) {
			t.Errorf("IsAutomation(%q) = false; it would reach facts.DetectCommand "+
				"and wipe stored memory", task)
		}
	}
	for _, task := range []string{
		"forget everything",
		"forget what i told you",
		"wipe your memory",
	} {
		if IsAutomation(task) {
			t.Errorf("IsAutomation(%q) = true; the memory command never reaches "+
				"conversation.go and silently does nothing", task)
		}
	}
}

// Navigating the browser is automation; searching the web is not.
//
// "search the web for ..." is the frontend's prefill for the Ask Aether (Web
// search) card and must land in conversation, where retrieveContext does the
// fetching and the reliability filtering. Routed to automation it instead
// drives a browser to a search page and reads nothing back.
func TestWebSearchAnswersAndWebNavigationDrives(t *testing.T) {
	for _, task := range []string{
		"search the web for the capital of australia",
		"look up the train times online",
		"google it for me",
		"see what you can find about that company",
	} {
		if IsAutomation(task) {
			t.Errorf("IsAutomation(%q) = true; it would drive a browser instead "+
				"of reaching retrieveContext", task)
		}
	}
	for _, task := range []string{
		"go to gmail",
		"open youtube",
		"bookmark this page",
		"clear my cookies",
		"search my desktop for the invoice",
	} {
		if !IsAutomation(task) {
			t.Errorf("IsAutomation(%q) = false, want the browser driven", task)
		}
	}
}

func TestIsAutomationIsDeterministic(t *testing.T) {
	// Feature accumulation sums floats in map order elsewhere; this asserts
	// the router does not inherit that flakiness.
	const task = "clean up my desktop"
	first := IsAutomation(task)
	for i := 0; i < 100; i++ {
		if IsAutomation(task) != first {
			t.Fatalf("IsAutomation(%q) is not deterministic", task)
		}
	}
}

func TestIsAutomationTreatsAnEmptyFeaturisationAsConversation(t *testing.T) {
	// Answering is the safe direction: the cost of being wrong is a sentence,
	// not a pointer moving across a screen someone is using.
	for _, task := range []string{"", " ", "\t\n"} {
		if IsAutomation(task) {
			t.Errorf("IsAutomation(%q) = true, want conversation", task)
		}
	}
}
