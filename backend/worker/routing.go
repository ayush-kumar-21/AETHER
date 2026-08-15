package worker

import (
	"regexp"
	"strings"

	"github.com/azuredrive/aether/backend/classifier"
)

// Automation vs. conversation routing.
//
// Matching automation verbs *anywhere* in the message misroutes far too much
// ordinary chat: "tell me about google", "how do I find peace" and "make me
// laugh" all contain command words. So the verb has to lead the message, and
// anything phrased as a question is conversation regardless of its verbs.

// commandPrefix is optional politeness that may precede the command verb.
const commandPrefix = `(?:please\s+|can\s+you\s+|could\s+you\s+|would\s+you\s+|` +
	`i\s+want\s+you\s+to\s+|hey\s+aether[,\s]+|aether[,\s]+)?`

// strongVerbs are unambiguous desktop commands when they lead a sentence.
const strongVerbs = `open|launch|start|run|close|quit|exit|kill|click|scroll|type|paste|(?:un)?subscribe|` +
	`switch\s+to|minimi[sz]e|maximi[sz]e|go\s+to|navigate\s+to|visit|` +
	`browse\s+to|search\s+for|google|look\s+up|download|install|` +
	`take\s+a\s+screenshot|screenshot|new\s+tab`

// desktopNouns turn an otherwise ambiguous verb into a desktop command.
//
// The maintenance nouns earn their place: "clear the cache from my system" hit
// neither list before, so the single most-asked-for system task was classified
// as conversation and answered with a paragraph about what a cache is. Plural
// forms are not optional extras: "delete my temp files" and "clear the caches"
// are the ordinary way to ask, and the singular-only list sent both to chat.
const desktopNouns = `folders?|director(?:y|ies)|dirs?|files?|documents?|notes?|projects?|` +
	`tabs?|windows?|apps?|caches?|trash|bin|storage|disks?|space|logs?|` +
	`downloads|history|screenshots?`

// objectFiller may sit between a maintenance verb and the thing it acts on.
//
// A fixed determiner run was too rigid: "empty the contents of my cache folder"
// and "delete everything in my cache dir" are how people actually phrase this,
// and both were classified as conversation — so Aether explained what a cache
// is instead of clearing one. A list rather than ".*?" on purpose: "remove the
// confusion about my project" contains a desktop noun too, and it is not a
// desktop command.
const objectFiller = `a|an|the|new|my|your|all|out|of|in|from|inside|everything|` +
	`content|contents|stuff|items?|junk|old|temp|temporary|unused`

var automationCommand = regexp.MustCompile(`(?i)^\s*` + commandPrefix + `(?:` + strongVerbs + `)\b`)

// automationObject covers the verbs that only count with a desktop noun
// attached. "create", "make", "new", "delete" and friends are everyday
// conversational words ("make me laugh").
var automationObject = regexp.MustCompile(`(?i)^\s*` + commandPrefix +
	`(?:create|make|new|delete|remove|move|copy|rename|` +
	`clear|empty|flush|purge|clean(?:\s+up)?|free\s+up|wipe)` +
	`(?:\s+(?:` + objectFiller + `)){0,5}\s+` +
	`(?:` + desktopNouns + `)\b`)

// questionForm marks a message as conversation even when it contains a command
// verb.
var questionForm = regexp.MustCompile(`(?i)^\s*(what|why|how|who|when|where|which|whose|is|are|was|were|do|does|` +
	`did|should|shall|may|might|can\s+i|could\s+i|tell\s+me|explain|` +
	`describe|define|summari[sz]e|write\s+me|give\s+me)\b`)

// IsAutomationTask reports whether this message should drive the desktop rather
// than start a chat.
//
// Stage 1 of two. Fast, free and predictable, but finite by construction: it
// only knows the verbs and nouns written into it. A false here means "no
// pattern matched", not "this is conversation" — see
// worthAskingAboutAutomation.
func IsAutomationTask(task string) bool {
	if questionForm.MatchString(task) {
		return false
	}
	return automationCommand.MatchString(task) || automationObject.MatchString(task)
}

// worthAskingAboutAutomation reports whether this message is worth one model
// call to route properly.
//
// The verb lists above will never cover every phrasing — "my downloads folder
// is a mess" is a chore stated as an observation, and no pattern separates it
// from "my week was a mess". So the tail goes to a model, the same two-stage
// shape the messaging grammar uses.
//
// The gate is what keeps chat free: a question is conversation whatever it
// contains, and anything the deterministic classifier already recognises —
// greetings, thanks, farewells, "who are you" — never reaches here.
func worthAskingAboutAutomation(task string, intent classifier.Intent) bool {
	if questionForm.MatchString(task) {
		return false
	}
	if intent != classifier.GeneralChat {
		return false
	}
	// A bare interjection is not a desktop chore, and there are a lot of them.
	return len(strings.Fields(task)) >= 3
}
