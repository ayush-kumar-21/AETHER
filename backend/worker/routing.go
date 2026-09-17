package worker

import (
	"regexp"

	"github.com/azuredrive/aether/backend/classifier"
)

// Automation vs. conversation routing.
//
// The decision itself is a trained model now — classifier.IsAutomation, fed
// by route_train.py. What is left here is the gate in front of it and the
// verb patterns, which still serve the segment splitter.
//
// The patterns used to be stage 1 of the routing decision, with a model call
// behind them. They were measured against the trained router over 168
// labelled messages and broke four of them while rescuing none: "close the
// door behind you" and "open a bottle for the guests" lead with a command
// verb and are not commands. Matching automation verbs *anywhere* misroutes
// even more ordinary chat — "tell me about google", "how do I find peace" —
// which is why the verb has to lead, and why a question is never automation.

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

// IsAutomationTask reports whether this message opens with a desktop command.
//
// No longer the routing decision — routeSegment asks classifier.IsAutomation.
// This is the segment splitter's test for "does the tail of this sentence
// start a second command", where a conservative, leading-verb pattern is
// exactly what is wanted and a false means "no pattern matched".
//
// ponytail: the splitter keeps the patterns while the router uses the model.
// Upgrade when the splitter is measured against a labelled set of its own —
// the router's numbers say nothing about where a sentence should be cut.
func IsAutomationTask(task string) bool {
	if questionForm.MatchString(task) {
		return false
	}
	return automationCommand.MatchString(task) || automationObject.MatchString(task)
}

// worthRoutingAsAutomation reports whether the trained router should be asked
// about this message at all.
//
// The router was trained on the messages that actually reach this decision:
// route_gold.py holds no questions and no greetings, because both are
// answered before routing. Handing it either asks about a shape it has never
// seen, so the gate is part of the model's contract rather than an
// optimisation in front of it.
//
// The old version also refused anything under three words, to avoid spending
// a model call on "ugh". That call now costs 13µs, and the guard was refusing
// "open chrome" for the same reason — so the short forms were trained in
// instead (SHORT_COMMANDS and INTERJECTIONS in route_generate.py) and the
// guard is gone.
func worthRoutingAsAutomation(task string, intent classifier.Intent) bool {
	if questionForm.MatchString(task) {
		return false
	}
	return intent == classifier.GeneralChat
}
