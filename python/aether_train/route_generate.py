"""Training data for the automation/conversation decision.

Built the same way generate.py builds the intent set — templates, slot fills,
and the same three augmenters — because the featuriser is shared and data
that does not look like the intent set's data would be learning a different
distribution than the one the model meets.

What this set has to teach is narrower and harder than seven-way intent. The
two classes share most of their vocabulary: "open", "close", "clean up" and
"find" appear on both sides, and so do "my", "this" and "again". The
separable signal is what the sentence is *about* — the machine, or the
person using it — and that has to be taught with pairs rather than keywords,
so the templates below are written in facing groups:

    open the settings window        → automation
    open the window, it is stuffy   → conversation
    my downloads folder is a mess   → automation
    my week was a mess              → conversation

A model trained only on imperatives-versus-statements gets the easy 80% and
fails exactly where the current LLM router already fails. Those pairs are
the point of this file.
"""

from __future__ import annotations

import os
import random

from . import generate as gen
from .route_gold import AUTOMATION, CONVERSATION, EXAMPLES as GOLD_EXAMPLES
from .route_test import EXAMPLES as TEST_EXAMPLES

SEED = 20260917

# --------------------------------------------------------------- slot values

APPS = [
    "chrome", "safari", "spotify", "slack", "finder", "mail", "notes",
    "terminal", "vs code", "discord", "zoom", "preview", "calendar",
    "photoshop", "firefox", "messages", "system settings", "activity monitor",
    "roblox", "steam", "minecraft", "netflix", "youtube", "whatsapp",
    "telegram", "excel", "word", "powerpoint", "outlook", "teams", "obsidian",
    "docker", "postman", "figma", "chatgpt", "the app store", "the browser",
]

FILE_NOUNS = [
    "the invoice", "that screenshot", "my lease", "the report",
    "last month's statement", "the photos from the trip", "that pdf",
    "the draft", "my notes", "the spreadsheet", "those downloads",
]

PLACES = [
    "downloads", "my desktop", "documents", "the trash", "my pictures",
    "the downloads folder", "this folder",
]

PEOPLE = ["priya", "my landlord", "the team", "mum", "dave", "my manager", "sam"]

MACHINE_NOUNS = [
    "my downloads folder", "my desktop", "the trash", "this laptop",
    "my disk", "the cache", "my browser", "this machine", "the wifi",
]

MACHINE_STATES = [
    "is a mess", "is full", "is cluttered", "keeps freezing",
    "is running slowly", "needs clearing out", "is out of space",
    "has way too much junk in it", "keeps dropping out",
]

LIFE_NOUNS = [
    "my week", "my morning", "the meeting", "my commute", "this quarter",
    "my schedule", "that trip", "the party", "my sleep", "work",
    "my flight", "my train", "the interview", "my appointment", "my order",
    "the wedding", "my knee", "the match", "my landlord", "my boss",
]

# Life nouns that take a continuing complaint. The automation side has
# "{machine} keeps freezing" and "{machine} {state} again", and without
# matching shapes over here the model learns that "keeps" and "again" mean
# the machine — which is how "my flight got delayed again" and "my boss keeps
# changing the requirements" both routed to automation on the first fit.
LIFE_SUBJECTS = [
    "my boss", "my flight", "my train", "the client", "my neighbour",
    "the builders", "my landlord", "the delivery", "my knee", "the weather",
]

LIFE_CONTINUING = [
    "keeps changing the requirements", "keeps getting delayed",
    "keeps cancelling on me", "keeps me up at night",
    "keeps turning up unannounced", "has been playing up again",
    "got delayed again", "fell through again", "went wrong again",
    "is being difficult about it",
]

# Descriptive facts about life, in the shape "my X is <measurement>". The
# automation side owns "my X is full/cluttered/slow", and the model needs to
# see that "my X is <not a machine state>" is a person talking.
LIFE_DESCRIPTIONS = [
    "is about an hour each way", "is on the other side of town",
    "is booked for the fourteenth", "is longer than it used to be",
    "is mostly downhill thankfully", "is the same every year",
    "is not until next month", "is finally sorted",
]

# Correspondence as something owed rather than something to send. "email",
# "message" and "reply" are strong automation words, and the only thing
# separating "email the team about tomorrow" from "i owe the team an email"
# is the grammar around them.
OWED = [
    "i owe {person} an email", "i owe {person} a reply",
    "i still have not replied to {person}", "i should email {person} back",
    "i keep forgetting to message {person}",
    "i have not heard back from {person} yet",
    "{person} is waiting on an email from me",
    "i got a long email from {person} this morning",
    "there is an email from {person} i am avoiding",
]

CLAIMS = [
    "that approach scales", "it will make any difference", "that is the real problem",
    "it is worth the effort", "that explanation holds up", "this is the right call",
    "they will deliver on time", "the numbers add up", "it is as simple as that",
    "that is what happened", "it will catch on", "the timing works",
]
CLAIM_NPS = [
    "that approach", "the whole idea", "his reasoning", "that explanation",
    "the new plan", "any of it",
]

LIFE_STATES = [
    "was a mess", "went really well", "has been exhausting",
    "was better than expected", "was a disaster", "has been fine",
    "went about as expected", "was genuinely lovely",
]

OPINION_SUBJECTS = [
    "rust", "go", "that film", "the new season", "this album",
    "her writing", "the redesign", "that restaurant", "python",
]

OPINIONS = [
    "is better than i expected", "is overrated honestly",
    "is the best thing i have seen all year", "did not land for me",
    "is worth the hype", "has grown on me", "left me cold",
]

# Physical-world objects that share verbs with the desktop. These carry the
# whole "open the window" / "open the settings window" distinction.
PHYSICAL = [
    ("open", ["the window it is stuffy in here", "the curtains a little",
              "a window before it gets warm", "the back door for the cat"]),
    ("close", ["the door behind you", "the blinds it is too bright",
               "the window it is freezing", "the gate on your way out"]),
    ("shut", ["the window i am freezing", "the door it is loud out there",
              "the curtains it is too bright", "the gate behind you",
              "the window before it rains", "the door quietly"]),
    ("open", ["a bottle for the guests", "the wine", "a window it is muggy"]),
    ("clean up", ["my diet a bit", "after dinner tonight",
                  "the garden this weekend", "my sleep schedule"]),
    ("turn down", ["that invitation politely", "the offer for now"]),
]

# ---------------------------------------------------------- verb alternation
#
# The first fit scored 100% on the gold set and 73.2% on phrasings it had
# never seen — it had learned the templates, not the distinction. Every
# action below had exactly one verb ("open {app}"), so "boot up docker",
# "fire up spotify" and "whack the brightness down" had no support at all.
#
# Verbs and objects are therefore crossed rather than written out: one
# action group is a list of phrasings by a list of things to do it to, and
# the wrappers below cross that again with how people actually ask. This is
# where generalisation has to come from; more rows of the same shape only
# ever taught the shape harder.

UI_OBJECTS = [
    "that tab", "this tab", "a new tab", "another tab", "that window",
    "this window", "a new window", "that file", "this folder", "the sidebar",
    "a private window", "the downloads folder", "that document",
    "the settings window", "the preferences window", "the terminal window",
    "the chrome window", "the finder window", "the settings panel",
    "the properties window", "the console window", "the file browser",
]

OPENERS = [
    "open {x}", "launch {x}", "fire up {x}", "boot up {x}", "pull up {x}",
    "bring up {x}", "start {x}", "start up {x}", "load up {x}", "run {x}",
    "pop open {x}", "get {x} going", "get {x} open", "fire {x} up",
    "boot {x} up", "bring {x} up", "switch to {x}", "jump over to {x}",
    "get {x} up", "get {x} fired up", "whack {x} open", "chuck {x} open",
    "throw {x} up on screen", "give me {x}",
]

CLOSERS = [
    "close {x}", "quit {x}", "shut {x} down", "shut down {x}", "kill {x}",
    "exit {x}", "close down {x}", "force quit {x}", "close {x} down",
    "stop {x}", "end {x}", "get out of {x}", "log me out of {x}",
    "shut {x}", "kill off {x}", "close out {x}", "bin off {x}",
]

DELETERS = [
    "delete {x}", "bin {x}", "chuck {x} in the bin", "get rid of {x}",
    "trash {x}", "remove {x}", "wipe {x}", "throw {x} away",
    "chuck {x} out", "bin off {x}", "clear out {x}", "erase {x}",
]

FINDERS = [
    "find {x}", "dig out {x}", "track down {x}", "locate {x}",
    "look for {x}", "search for {x}", "where did i put {x}",
    "where is {x}", "i cannot find {x}", "dig {x} out",
    "hunt down {x}", "pull up {x}", "show me {x}", "find me {x}",
    "i need {x}", "get me {x}", "fish out {x}",
]

BACKUP_OBJECTS = [
    "my files", "my documents", "my work", "the drive", "my whole system",
    "the config", "my emails", "everything", "this folder", "my projects",
    "the database", "my photos", "the server", "all of this",
]

# Vague references to a file. FILE_NOUNS are all tidy noun phrases ("the
# invoice"); people say "that thing i saved somewhere".
VAGUE_FILES = [
    "that thing i saved somewhere", "the file i was working on",
    "that document i had open", "the pdf i downloaded",
    "that file from last month", "the thing i saved last week",
    "that contract i saved somewhere", "whatever i called that report",
    "the spreadsheet i was in yesterday", "that note i made at the weekend",
]

FINDABLE = [
    "that email from {person}", "the email from the bank", "that message from {person}",
    "the attachment {person} sent", "that link {person} sent me", "the thread about the invoice",
    "that photo from the weekend", "the receipt from last week", "my boarding pass",
    "that voicemail", "the calendar invite", "that screenshot i took",
]

# Reaching someone, in the verbs people actually use for it.
MESSAGE_VERBS = [
    "text {person}", "message {person}", "ping {person}", "buzz {person}",
    "drop {person} a line", "shoot {person} a message", "dm {person}",
    "email {person}", "send {person} a message", "let {person} know",
    "give {person} a shout", "tell {person}",
]
MESSAGE_TAILS = [
    " that i am running late", " that i will be ten minutes", " and say i am on my way",
    " about tomorrow", " and say i cannot make it", " that it is sorted",
    " and let them know i am leaving now", " that i will call later", "",
]

MOVERS = [
    "move {x} to {place}", "shift {x} to {place}", "stick {x} in {place}",
    "shove {x} into {place}", "drop {x} in {place}", "put {x} in {place}",
    "copy {x} to {place}", "chuck {x} in {place}", "file {x} under {place}",
    "zip up {x}", "rename {x}", "duplicate {x}", "back up {x}",
    "sort {x} by date", "compress {x}",
]

# Dials. "turn the volume down" was the only phrasing; "drop the volume",
# "whack the brightness down" and "bump it up" are the same request.
DIALS = ["volume", "brightness", "text size", "font size", "screen brightness"]
DIAL_DOWN = [
    "turn the {d} down", "drop the {d}", "lower the {d}", "whack the {d} down",
    "knock the {d} down", "take the {d} down a bit", "turn down the {d}",
    "put the {d} down", "{d} down a bit",
]
DIAL_UP = [
    "turn the {d} up", "bump the {d} up", "crank the {d} up", "whack the {d} up",
    "put the {d} up", "raise the {d}", "turn up the {d}", "make the {d} bigger",
    "{d} up a bit",
]

# Toggles phrased as a preference rather than a command. "i want dark mode on"
# routed to conversation because every settings row was an imperative.
TOGGLES = [
    "dark mode", "light mode", "do not disturb", "bluetooth", "wifi",
    "airplane mode", "night shift", "notifications", "the wifi", "silent mode",
]
TOGGLE_FORMS = [
    "turn {t} on", "turn {t} off", "switch {t} on", "switch {t} off",
    "i want {t} on", "i want {t} off", "i need {t} on", "can i get {t} on",
    "{t} on please", "{t} off please", "put {t} on", "get {t} going",
    "i need {t} back on", "stick {t} on",
]

# Indirect machine complaints. The third-person "{machine} {state}" rows did
# not cover "there is no room left on this thing" or "show me what is hogging
# the cpu" — same request, no shared vocabulary.
RESOURCES = ["cpu", "memory", "ram", "disk", "disk space", "battery", "storage"]
MACHINE_THINGS = ["this thing", "this machine", "this laptop", "here", "my drive", "this disk"]
MACHINE_INDIRECT = [
    "there is no room left on {thing}", "nothing is responding",
    "everything has ground to a halt", "the fan will not stop",
    "it is running hot", "{thing} is crawling",
    "show me what is hogging the {res}", "what is eating all my {res}",
    "i am nearly out of {res}", "my {res} is nearly full",
    "check how much {res} i have left", "what is using all the {res}",
    "{thing} is nearly out of {res}", "i am running low on {res}",
    "the printer is not showing up", "the wifi has dropped again",
    "nothing will open", "it has frozen again", "the screen is stuck",
    "{thing} sounds like it is about to take off", "{thing} is making a racket",
    "the fan on {thing} is going mad", "{thing} is whirring like mad",
    "{thing} is roasting hot", "the fan noise on {thing} is unbearable",
    "{thing} is screaming at me", "the fans have kicked in again",
]

# Containers that belong to the machine, in the shape a person complains in.
MACHINE_CONTAINERS = [
    "inbox", "desktop", "downloads", "photo library", "browser", "email",
    "documents folder", "trash", "screenshots", "downloads folder", "files",
]
CONTAINER_STATES = [
    "is completely out of control", "is an absolute state", "is a disaster",
    "is overflowing", "is chaos", "has got out of hand",
    "is a complete mess", "needs sorting out", "is full of junk",
]

# First-person counts. "i have got three finder windows i do not need".
COUNTS = [
    "i have got {n} {app} windows i do not need",
    "i have about {n} tabs open",
    "there are {n} apps running i am not using",
    "i have got {n} files on my desktop",
    "this browser has about {n} tabs open",
]
NUMBERS = ["three", "four", "five", "twenty", "a hundred", "about fifty", "two"]

# ------------------------------------------------------- conversation gaps
#
# Narrative past tense and third-party reports. "she said the same thing last
# time we spoke" and "the traffic on the way in was unbelievable" both routed
# to automation: the conversation side was almost entirely present-tense
# first-person, so a sentence about someone else had nowhere to land.

NARRATIVE = [
    "{person} said the same thing last time",
    "{person} apologised eventually",
    "{person} has been off with me all week",
    "{person} never got back to me",
    "{person} talked me into it",
    "we ended up {ending}",
    "it took me {duration}",
    "nobody told me {news}",
    "i had the strangest dream last night",
    "we used to go there every summer",
    "i pulled a muscle at the gym",
    "i barely got any sleep",
    "the kids were up half the night",
    "he talked about it for an hour",
    "she has been distant since then",
    "they cancelled at the last minute",
    "i ran into {person} in town",
    "it went better than i thought",
]
ENDINGS = [
    "walking the whole way back", "staying much later than planned",
    "getting a taxi", "cancelling anyway", "having to start over",
    "going somewhere else entirely",
]
DURATIONS = [
    "three months", "the whole weekend", "far longer than it should have",
    "most of the afternoon", "about a year",
]
NEWS = [
    "the deadline moved", "it would take this long", "the place had closed",
    "she was leaving", "it was cancelled", "there would be roadworks",
]

# External-world observation. "the traffic was unbelievable."
WORLD_SUBJECTS = [
    "the traffic", "the weather", "the queue", "the food", "the film",
    "the match", "the service", "the journey", "the party", "the coffee",
]
WORLD_VERDICTS = [
    "was unbelievable", "has been miserable", "was a nightmare",
    "was better than expected", "was worse than i expected", "was fine",
    "was genuinely lovely", "dragged in the middle", "is unreal",
    "was not worth it",
]

# Life containers, facing MACHINE_CONTAINERS above. The pair is the lesson:
# "my inbox is out of control" and "my diary is out of control" differ only
# in the noun.
LIFE_CONTAINERS = [
    "diary", "schedule", "social life", "workload", "week", "life",
    "garden", "finances", "head", "desk", "to do list", "calendar at work",
]

# Automation verbs on abstract objects. "find me a reason to stay" is the
# strongest automation verb in the set applied to something unfindable.
ABSTRACT = [
    "find me a reason to {inf}", "i need to find the time to {inf}",
    "i cannot find a way to {inf}", "i need to find my feet here",
    "i cannot find the motivation to {inf}", "find me someone who {does}",
    "i need to back up a second", "let me back up a bit",
    "i am trying to work out how to {inf}",
]
INFINITIVES = [
    "stay", "start", "say no", "keep going", "tell him", "make it work",
    "get through this", "carry on",
]
DOES = ["actually listens", "knows what they are doing", "can explain it"]

# Politeness and framing. Crossed with every imperative above, because how a
# request is wrapped is independent of what it asks for — and the first fit
# only ever saw bare imperatives and "{x} for me".
WRAPPERS = [
    "{}", "{}", "{}",  # weighted: most requests are bare
    "can you {}", "could you {}", "please {}", "{} please", "{} for me",
    "{} would you", "i need you to {}", "{} for me please", "hey {}",
    "can you just {}", "just {}", "{} now", "would you {}", "{} quickly",
    "do me a favour and {}", "{} when you get a sec", "i want you to {}",
    # First-person framings. "i need to ..." was only ever on the conversation
    # side (ABSTRACT's "i need to back up a second"), which made the frame
    # itself a conversation cue and cost "i need to back up my files".
    "i need to {}", "i have to {}", "i should {}", "i want to {}",
    "i keep meaning to {}", "remind me to {}", "i must {}",
]

# --------------------------------------------------------------- templates

AUTOMATION_TEMPLATES = [
    "open {app}",
    "launch {app} for me",
    "quit {app}",
    "close {app} please",
    "restart {app} it has frozen",
    "bring {app} to the front",
    "switch to {app}",
    "open {app} and check my messages",
    "find {file}",
    "find {file} in {place}",
    "search {place} for {file}",
    "delete {file}",
    "move {file} to {place}",
    "rename {file} to something sensible",
    "make a new folder in {place}",
    "empty {place}",
    "clear out {place}",
    "clean up {place}",
    "show me what is in {place}",
    "take a screenshot",
    "take a screenshot of this window",
    "turn the volume down",
    "turn the volume up a bit",
    "mute the sound",
    "turn the brightness down",
    "switch to dark mode",
    "connect to the office wifi",
    "turn bluetooth off",
    "check how much disk space is left",
    "clear my browser cache",
    "close all these tabs",
    "open a new tab",
    "copy that to my clipboard",
    "text {person} that i am running late",
    "message {person} about tomorrow",
    "email {person} the report",
    "send {person} a quick note",
    "draft an email to {person}",
    "{machine} {state}",
    "{machine} {state} again",
    "honestly {machine} {state}",
    # Window management. Positional phrasings share no vocabulary with the
    # imperatives above, and without them "put this window on the left half
    # of the screen" reads as a sentence about furniture.
    "put this window on the left half of the screen",
    "move this window to the other display",
    "make this window full screen",
    "snap {app} to the right half",
    "tile these two windows side by side",
    "minimise everything",
    "hide the other windows",
    "bring all my {app} windows together",
    # First-person machine complaints. The {machine} templates are all
    # third-person ("the trash is full"); a person more often says "i have"
    # or "i keep", and that grammar was only on the conversation side.
    "i have way too many apps running",
    "i have about forty tabs open",
    "i have too many windows open right now",
    "i keep running out of space on this disk",
    "i have not emptied the trash in months",
    "i have screenshots all over my desktop",
    # Annoyance-framed machine complaints. "driving me mad" and "doing my
    # head in" are complaint idioms the conversation side owned outright.
    "that notification sound is driving me mad",
    "these popups are driving me mad",
    "this spinning beachball is doing my head in",
    "the fan noise on this thing is unbearable",
    "these notifications will not stop",
]

CONVERSATION_TEMPLATES = [
    "{life} {lifestate}",
    "{life} {lifestate} honestly",
    "i think {subject} {opinion}",
    "{subject} {opinion}",
    "i reckon {subject} {opinion}",
    "i had a good day today",
    "i am pretty tired this evening",
    "i finished that book last night",
    "i have been learning spanish",
    "my sister is called priya",
    "my brother is visiting next weekend",
    "i grew up near the coast",
    "i never learned to drive",
    "my cat knocked a plant over",
    "the weather has been miserable",
    "i should probably call {person} back",
    "i keep meaning to write to {person}",
    "{subj} {continuing}",
    "{subj} {continuing} honestly",
    "and {subj} {continuing}",
    "{life} {description}",
    "{life} {description} these days",
    "{owed}",
    "i disagree with that completely",
    "i am not convinced {claim}",
    "i am not sure {claim}",
    "i do not buy that {claim}",
    "i have my doubts that {claim}",
    "i remain unconvinced that {claim}",
    "i am sceptical that {claim}",
    "i doubt {claim}",
    "i am not sold on {claim_np}",
    "i cannot see how {claim}",
    "that is a fair point actually",
    "i am not sure i agree with that",
    "work has been busy lately",
    "i barely slept last night",
    "the presentation went fine in the end",
    "i am thinking about moving next year",
    "this app crashes constantly and it drives me mad",
    "the new update ruined the interface",
    "i never liked that redesign",
    "notifications are the worst invention of the century",
    "i miss when software was simple",
]


# ------------------------------------------------- round three: more domains
#
# The previous round went from 5.4k rows to 29k and from 73.2% to 91.7% by
# adding phrasings, not volume: verbs crossed with objects crossed with
# frames. What it did not add was *subject matter*. Every automation row was
# apps, files, settings or the machine's own health, and every conversation
# row was the user's week — so a whole computer's worth of ordinary work
# (browsers, media, calendars, documents, peripherals, calls) and most of
# ordinary life (health, food, sport, money, family) were simply absent.
#
# The seam at the bottom is the part that matters most. English reuses its
# verbs: you save a file and save your energy, run a script and run a
# marathon, install an app and install a boiler. Those pairs cannot be
# learned from either side alone.

SITES = [
    "gmail", "youtube", "the bbc news site", "twitter", "reddit", "amazon",
    "my bank", "linkedin", "google docs", "wikipedia", "netflix", "the news",
    "my emails", "the weather", "companies house", "my bank account",
]

QUERIES = [
    "train times to leeds", "the weather tomorrow", "a recipe for lasagne",
    "flights to dublin", "the football scores", "opening hours",
    "reviews of that place", "the cheapest ticket", "what time it closes",
]

# Navigating the browser is automation. Searching the web is not.
#
# "search the web for ..." is skills.dart's prefill for the Ask Aether (Web
# search) card and has to reach retrieveContext, which lives on the
# conversation side — Go does the fetching and the reliability filtering, and
# the answer comes back as an answer. Routing it to automation instead makes
# Aether drive a browser to a search page and read nothing, which is what
# TestAnExplicitWebSearchRequestDoesSearch caught.
#
# Local file search stays automation: "search my desktop for the invoice" is
# a chore, and AUTOMATION_TEMPLATES keeps it.
WEB_NAV = [
    "go to {site}", "pull up {site}", "open {site}", "visit {site}",
    "take me to {site}", "get me on {site}", "head to {site}",
    "bookmark this page", "save this page for later", "open that link",
    "open that in a new tab", "clear my cookies", "clear my browsing history",
    "go back a page", "reload this", "close this tab and open {site}",
]

WEB_SEARCH = [
    "search the web for {query}", "search for {query}", "google {query}",
    "look up {query}", "find me {query} online", "look {query} up",
    "search online for {query}", "have a look for {query}",
    "see what you can find about {query}", "google it for me",
    "look it up", "search the web and tell me about {query}",
]

MEDIA_N = ["song", "track", "episode", "video", "podcast", "film", "playlist"]

MEDIA = [
    "skip this {media}", "play the next {media}", "pause the {media}",
    "stop the {media}", "play that {media} again", "put the {media} back on",
    "turn the subtitles on", "turn the subtitles off", "rewind a bit",
    "skip the intro", "shuffle the {media}", "play something quiet",
    "turn it up a bit", "next {media} please", "mute the {media}",
]

DAYS = ["monday", "thursday", "the weekend", "tomorrow", "friday morning", "next week"]
TIMES = ["nine", "half four", "six", "three o clock", "midday", "eight thirty"]
SPANS = ["ten minutes", "an hour", "twenty minutes", "five minutes", "half an hour"]
EVENTS = ["the dentist", "a call with the team", "lunch with priya", "the school run",
          "a review meeting", "the deadline", "a haircut"]

SCHEDULE = [
    "put a meeting in for {day}", "add {event} to my calendar",
    "book {event} in for {day}", "cancel the {time} meeting",
    "move my {time} to {time}", "set an alarm for {time}",
    "set a timer for {span}", "remind me about {event} at {time}",
    "remind me to call back at {time}", "clear my {day}",
    "block out {span} on {day}", "what is in my calendar for {day}",
    "shift {event} to {day}", "decline that invite",
]

DOCTYPES = ["spreadsheet", "document", "presentation", "note", "doc", "slide deck"]
FORMATS = ["pdf", "word doc", "csv", "png", "excel file", "plain text"]

OFFICE = [
    "make me a new {doctype}", "start a new {doctype}", "open the {doctype} i was on",
    "export this as a {fmt}", "save this as a {fmt}", "convert that to a {fmt}",
    "save it as a {fmt} instead", "print this", "print two copies of this",
    "print the {doctype}", "add a row to the {doctype}",
    "sum up that column", "make that column wider", "spell check this",
    "turn this {doctype} into a {fmt}", "email the {doctype} to {person}",
]

EDITING = [
    "copy that", "copy that link", "copy this to the clipboard",
    "paste it into the {doctype}", "paste that here", "cut that paragraph",
    "undo that", "redo it", "select all of it", "find the word invoice in this",
    "search this page for my name", "replace all of those", "make the font bigger",
    "bold that heading", "delete that line", "indent that bit",
]

DEVICES_N = ["usb stick", "headphones", "printer", "external drive", "keyboard",
             "mouse", "second monitor", "webcam", "scanner"]

DEVICES = [
    "eject the {device}", "pair my {device}", "connect to the {device}",
    "disconnect the {device}", "unpair my {device}", "set up the {device}",
    "forget this network", "forget that wifi network", "turn airdrop on",
    "switch to the other output", "use the {device} instead",
    "check if the {device} is connected", "the {device} is not showing up",
]

INSTALLS = [
    "install {app}", "uninstall {app}", "update {app}", "reinstall {app}",
    "update everything that needs it", "check for updates", "install the update",
    "get rid of {app} completely", "download {app}", "set {app} to update itself",
]

RECORDING = [
    "record my screen", "record this window", "start a screen recording",
    "stop the recording", "record the next five minutes", "screenshot the whole screen",
    "take a shot of just this window", "copy the screen to the clipboard",
]

CALLS = [
    "mute me", "unmute me", "mute me on the call", "share my screen",
    "stop sharing my screen", "turn my camera off", "turn my camera on",
    "raise my hand", "leave the meeting", "join the call", "let me into the meeting",
    "turn on the blur background", "record the meeting",
]

SECURITY = [
    "lock the screen", "lock it before i go", "log out of everything",
    "sign me out", "change my password", "turn the vpn on", "turn the firewall on",
    "block that website", "block notifications for an hour", "put it in private mode",
    "check if anything is logged into my account",
]

MACHINE_MORE = [
    "{thing} has been slow since this morning", "i keep getting the spinning wheel",
    "my battery is draining really fast", "the screen keeps going dim",
    "it will not connect to the wifi", "everything takes forever to open",
    "the cursor keeps sticking", "it woke itself up again in the night",
    "the keyboard has stopped responding", "sound has stopped working",
    "it will not wake up", "the update has been sat there for weeks",
    "i am getting warnings about storage", "nothing prints any more",
]

# ------------------------------------------------- conversation: subject matter

BODYPARTS = ["shoulder", "knee", "back", "neck", "wrist", "ankle", "head", "hip"]
VICES = ["coffee", "sugar", "takeaways", "screen time", "wine", "biscuits"]

HEALTH = [
    "my {bodypart} has been aching for weeks", "my {bodypart} is playing up again",
    "i have not been sleeping properly", "i think i am coming down with something",
    "the doctor said it is nothing serious", "i am trying to cut down on {vice}",
    "i pulled something at the gym", "i have been getting headaches",
    "i slept right through for once", "my {bodypart} gave out on the stairs",
]

DISHES = ["a curry", "lasagne", "a roast", "soup", "a stir fry", "bread"]
MEALS = ["breakfast", "the meal", "lunch", "dinner", "the whole thing"]

FOOD = [
    "i made {dish} from scratch last night", "we are trying that new place on {day}",
    "i have gone off {vice} completely", "{dish} again for dinner",
    "{meal} was incredible", "the portions were tiny",
    "i burnt {dish} completely", "we ate far too much",
    "they got my order wrong again", "i am doing the shop tonight",
]

SCORES = ["three nil", "two one", "four two", "on penalties", "by a mile"]
RACES = ["half marathon", "ten k", "charity run", "cycling thing", "swim"]

SPORT = [
    "we lost {score}", "we won {score}", "i have signed up for a {race}",
    "he has been playing really well this season", "the match was called off",
    "they were robbed honestly", "i have not trained in weeks",
    "she came second in the {race}", "it went to extra time",
]

TRAVEL = [
    "we are flying out on the tenth", "the hotel was nicer than the photos",
    "the flight was delayed {span}", "we are driving up on {day}",
    "it has not stopped raining all week", "the roads were awful",
    "the train was packed", "we are going back next year",
    "it was thirty degrees the whole time", "i barely unpacked",
]

MONEY = [
    "everything has got so expensive", "i am putting a bit aside each month",
    "the bill came to more than i thought", "i am saving for a new car",
    "the rent has gone up again", "i got a small raise",
    "i have been meaning to switch providers", "it was cheaper than i expected",
]

RELATIVES = ["nephew", "sister", "brother", "mum", "dad", "cousin", "niece", "gran"]

FAMILY = [
    "my {relative} turned four yesterday", "my {relative} is coming to stay",
    "the dog has been limping", "my {relative} is moving to bristol",
    "the cat has knocked something over again", "my {relative} rang last night",
    "we are all going down for christmas", "my {relative} has been unwell",
]

WORKLIFE = [
    "the restructure has everyone on edge", "i got good feedback in my review",
    "we are short staffed again", "my manager is off this week",
    "the deadline moved again", "nobody reads those emails anyway",
    "the new starter seems good", "that meeting could have been an email",
    "i am covering for two people", "the contract got extended",
]

INSTRUMENTS = ["piano", "guitar", "drums", "violin"]
CRAFTS = ["knitting a scarf", "a jigsaw", "that model kit", "a painting"]

HOBBY = [
    "i have started learning the {instrument}", "i am halfway through {craft}",
    "i have been reading a lot lately", "i picked the {instrument} back up",
    "i have got back into running", "i am no good at it but i enjoy it",
]

ACTIVITIES = ["running in the mornings", "cooking properly", "going to bed earlier",
              "cycling to work", "swimming again"]
PLANS_NP = ["getting a bigger place", "moving closer to my parents",
            "going back to study", "taking a proper break", "changing jobs"]

PLANS = [
    "i am going to start {activity}", "we are thinking about {plan}",
    "i might {plan} next year", "i keep saying i will start {activity}",
    "we have decided against {plan}", "i am giving {activity} another go",
]

HYPOTHETICAL = [
    "if i had known i would have gone", "i would probably do it differently now",
    "if it were up to me i would say no", "i should have listened",
    "i would not change it though", "we could have left earlier",
    "in hindsight it was obvious", "had it been me i would have asked",
]

CLAIMS2 = ["she had already booked it", "it was fine", "they would sort it",
           "he had not been told", "it was not his fault", "they are moving"]

RECOUNT = [
    "{person} told me {claim2}", "{person} said {claim2} and never did anything",
    "{person} reckons {claim2}", "{person} mentioned {claim2}",
    "apparently {claim2}", "{person} swore blind {claim2}",
]

# Reminders to self. "remind me about the dentist at nine" is a request to
# the machine; "i need to remember to call my mother" is someone thinking out
# loud, and SCHEDULE's reminder patterns plus the "remind me to {}" wrapper
# had claimed the whole shape.
CHORES = [
    "call my mother", "call the dentist", "book the car in", "renew my passport",
    "pay that bill", "reply to her", "post that parcel", "ring the bank",
    "chase that refund", "sort the insurance", "get a card for mum",
]

SELF_REMINDERS = [
    "i need to remember to {chore}", "i must remember to {chore}",
    "i keep forgetting to {chore}", "i really should {chore}",
    "i always forget to {chore}", "i have been meaning to {chore}",
    "note to self {chore}", "i still have not managed to {chore}",
    "that reminds me i need to {chore}",
]

# Apps talked about rather than talked to. Every occurrence of an app name
# was an imperative, so the name itself had become an automation cue and
# "slack notifications are the worst thing ever invented" routed as a command.
APP_OPINIONS = [
    "{app} notifications are the worst thing ever invented",
    "i hate how {app} looks now", "{app} calls are exhausting",
    "i never use {app} any more", "{app} has got so bloated",
    "nobody needs {app} to do that", "the new {app} update is awful",
    "{app} was better before the redesign", "i only keep {app} for work",
    "everyone at work lives in {app}", "i have never got on with {app}",
    "{app} is where good ideas go to die",
]

EMOTION = [
    "i am just worn out", "i felt awful about it afterwards",
    "that made my whole day", "i am a bit gutted about it",
    "it really got to me", "i am dreading it", "i am quite chuffed actually",
    "i could not stop laughing", "i have been on edge all day",
    "it is such a relief", "i am not looking forward to it",
]

TECH_OPINION = [
    "i hate how the new update looks", "these apps all feel the same now",
    "i miss physical buttons", "everything wants a subscription now",
    "the old version was better", "nobody asked for that redesign",
    "it used to be so much simpler", "i do not trust any of them with my data",
    "the ads are unbearable these days",
]

# ------------------------------------------------------------- the verb seam
#
# Written as facing lists on purpose. English reuses its verbs, and for the
# twenty or so below the verb carries no information at all — only the object
# does. A model that has seen "run the backup script" and never "i run every
# other morning" has learned that "run" means automation, which is how the
# previous rounds lost "sort the recycling out" and "back up a minute".
#
# Each entry here has a partner in the other list. Keep them that way: adding
# to one side alone is how a verb quietly becomes a class cue.

POLY_AUTOMATION = [
    "save this file", "save my work", "save that as a copy",
    "share this folder with {person}", "share that file with the team",
    "run the backup script", "run a virus scan", "run that again",
    "install the update", "install that extension",
    "refresh the page", "refresh this window",
    "load that file up", "load the page again",
    "start {app}", "start the export",
    "connect to the vpn", "connect to the wifi",
    "block that website", "block those popups",
    "sync my files", "sync it with the cloud",
    "restore those deleted photos", "restore it from the backup",
    "kill that process", "kill the app it has hung",
    "boot into safe mode", "boot it back up",
    "cut that paragraph out", "cut those two rows",
    "drag that into the folder", "drag it over to the other screen",
    "the app crashed again", "it crashed when i opened the file",
    "the screen has frozen", "{app} keeps freezing on me",
    "{app} is hanging again", "it has hung completely",
    "mute the tab", "mute that notification",
    "update the software", "update it to the latest version",
    "clear the cache", "clear the downloads out",
    "check my emails", "check if it finished",
    "set the volume to half", "set it as the default",
    "fix the resolution on this screen", "fix that broken link",
    "sort these files out", "sort this folder by size",
    "back up my documents", "back the drive up",
    "open the attachment", "open this document",
    "close this document", "close that window down",
    "take a copy of that file", "take it off the desktop",
    "put this on mute", "put that file on the drive",
    "pull up the spreadsheet", "bring up the settings",
    "make a folder for this", "make it full screen",
    "get the file off my desktop", "get that off the screen",
]

POLY_CONVERSATION = [
    "save your energy for tomorrow", "save me a seat",
    "that saved me a lot of hassle", "share the last slice with him",
    "he never shares anything", "i run every other morning",
    "she runs a small business", "we installed a new boiler",
    "they installed him as chairman", "i need to refresh my memory on that",
    "it was refreshing to hear", "that is a load of nonsense",
    "i have a load of work on", "i start my new job on monday",
    "do not start with me", "we connected straight away",
    "i cannot connect with him at all", "the road was blocked for hours",
    "he has blocked me out of it", "we are not in sync at all",
    "that restored my faith in people", "i am just killing time until then",
    "this heat is killing me", "she got booted off the team",
    "we hung about outside for ages", "hang the washing out",
    "the car crashed into the barrier", "i crashed at his place",
    "it is freezing out there", "i froze on the spot",
    "cut back on the sugar", "he cut me off mid sentence",
    "the meeting dragged on forever", "she dragged me along to it",
    "keep me updated on how it goes", "any update on the house",
    "clear the air with her", "the sky cleared up eventually",
    "check on your gran this week", "i need to check myself sometimes",
    "set a good example", "he is set in his ways",
    "fix us a drink", "the match was fixed",
    "sort my head out", "sort yourself out",
    "back me up if he asks", "i had to back out of it",
    "open up to people more", "she opened up about it",
    "close the conversation down", "we are close again now",
    "take it easy this weekend", "that takes some doing",
    "put your feet up", "put it behind you",
    "pull yourself together", "bring the kids round",
    "make an effort with him", "make do with what we have",
    "get over yourself", "get some rest",
]


AUGMENTS_PER_ROW = 2

PHYSICAL_PHRASES = [f"{verb} {obj}" for verb, objects in PHYSICAL for obj in objects]

SLOTS = {
    "app": APPS, "file": FILE_NOUNS, "place": PLACES, "person": PEOPLE,
    "machine": MACHINE_NOUNS, "state": MACHINE_STATES, "life": LIFE_NOUNS,
    "lifestate": LIFE_STATES, "subject": OPINION_SUBJECTS, "opinion": OPINIONS,
    "subj": LIFE_SUBJECTS, "continuing": LIFE_CONTINUING,
    "description": LIFE_DESCRIPTIONS, "owed": OWED,
    "d": DIALS, "t": TOGGLES, "res": RESOURCES, "thing": MACHINE_THINGS,
    "n": NUMBERS, "ending": ENDINGS, "duration": DURATIONS, "news": NEWS,
    "inf": INFINITIVES, "does": DOES,
    "ws": WORLD_SUBJECTS, "wv": WORLD_VERDICTS, "cs": CONTAINER_STATES,
    "mc": MACHINE_CONTAINERS, "lc": LIFE_CONTAINERS,
    # CLAIMS and CLAIM_NPS were added a round ago and never registered here,
    # so 303 rows trained on the literal string "{claim}" and the hedged
    # disagreement templates never produced a sentence. tests/test_route.py
    # asserts no row leaves a slot unfilled now.
    "claim": CLAIMS, "claim_np": CLAIM_NPS,
    "site": SITES, "query": QUERIES, "media": MEDIA_N, "day": DAYS,
    "time": TIMES, "span": SPANS, "event": EVENTS, "doctype": DOCTYPES,
    "fmt": FORMATS, "device": DEVICES_N, "bodypart": BODYPARTS, "vice": VICES,
    "dish": DISHES, "meal": MEALS, "score": SCORES, "race": RACES,
    "relative": RELATIVES, "instrument": INSTRUMENTS, "craft": CRAFTS,
    "activity": ACTIVITIES, "plan": PLANS_NP, "claim2": CLAIMS2,
    "chore": CHORES,
}


def _fill(pattern: str, rng: random.Random, extra: dict | None = None) -> str:
    """Fill every {slot}, including slots whose values contain slots.

    OWED entries carry a nested {person}, so this loops rather than making a
    single pass.
    """
    slots = {**SLOTS, **extra} if extra else SLOTS
    out = pattern
    for _ in range(6):
        if "{" not in out:
            break
        for token, values in slots.items():
            tok = "{" + token + "}"
            while tok in out:
                out = out.replace(tok, rng.choice(values), 1)
    return out


def _wrap(text: str, rng: random.Random) -> str:
    return rng.choice(WRAPPERS).format(text)


DELETABLE = FILE_NOUNS + [
    "these downloads", "the cache", "my browser history", "all the screenshots",
    "the old backups", "everything in downloads",
]

# (patterns, extra slots, wrap in a politeness frame, fills per pattern)
#
# `wrap` is on for every imperative on BOTH sides. If "can you ..." only ever
# framed an automation row the model would learn the frame instead of the
# request, which is the same failure as learning the templates.
# Short forms, both sides.
#
# Every generated row was a full sentence, so a bare interjection fell to
# whichever class the intercept favoured — "ugh", "wow" and "fair enough" all
# routed to automation. The word-count gate in worker/routing.go used to hide
# this by refusing to route anything under three words, but that gate also
# refused "open chrome". Teaching the short forms is what lets the gate go.
SHORT_COMMANDS = [
    "screenshot", "mute", "unmute", "sleep", "restart", "shut down", "log out",
    "volume down", "volume up", "brightness down", "brightness up", "wifi off",
    "wifi on", "bluetooth off", "dark mode", "dark mode on", "new tab",
    "close tab", "next track", "pause", "skip", "lock it", "empty trash",
    "full screen", "minimise", "quit it", "close it", "open it", "zoom in",
    "zoom out", "mute it", "close them all", "open finder", "wake up",
]

# Memory commands are answered, not performed, so they belong on the
# conversation side: worker/conversation.go runs facts.DetectCommand and owns
# them. They have to be trained rather than short-circuited by that grammar,
# because facts.cmdForgetAll also matches "delete everything" — hoisting it
# above the router would turn "delete everything in my downloads folder" into
# a memory wipe, which has no undo. The discriminating words ("your memory",
# "what i told you") are exactly what a model reads and a regex cannot.
HOUSEHOLD = [
    "put the bins out", "put the recycling out", "sort the recycling out",
    "hang the washing up", "put the washing on", "take the dog out",
    "feed the cat", "water the plants", "make the bed", "do the washing up",
    "wash up before you go", "put the kettle on", "put the oven on",
    "turn the oven down", "turn the heating up", "turn the heating down",
    "turn the tap off", "lock the front door", "take the rubbish out",
    "hoover the front room", "change the sheets", "defrost something for dinner",
    "pick the kids up at four", "put the shopping away", "clear the table",
    "lay the table", "get the washing in before it rains", "tidy the garden",
    "sort my life out", "sort myself out", "clear the air with him",
    "sort out the insurance", "sort out a plumber", "back up a minute",
    "back up a second", "pick up milk on the way home",
]

MEMORY_COMMANDS = [
    "forget everything", "forget everything i told you", "forget all of it",
    "wipe your memory", "clear your memory", "erase everything you know",
    "reset your memory", "forget what i said", "forget what i told you",
    "forget about that", "forget that i said that", "forget all of that",
    "delete everything you know about me", "clear everything you know",
    "forget my phone number", "forget my address", "forget my birthday",
    "forget where i work", "forget that i said i was tired",
    "what do you know about me", "what do you remember about me",
    "show me your memory", "list what you know", "what is in your memory",
]

INTERJECTIONS = [
    "ugh", "oh no", "hmm", "right then", "never mind", "okay fine", "wow",
    "brilliant", "no idea", "same here", "fair enough", "not really",
    "oh dear", "interesting", "true", "exactly", "i see", "makes sense",
    "oh right", "nope", "maybe", "possibly", "of course", "wonderful",
    "lovely", "honestly", "seriously", "no way", "come on", "not again",
    "typical", "whatever", "ouch", "yikes", "phew", "at last", "finally",
    "about time", "ridiculous", "absolutely", "definitely", "hard to say",
    "who knows", "good point", "nice one", "well done", "oh well",
    "that is fair", "i suppose", "if you say so", "probably not",
    "not a chance", "i doubt it", "sounds about right", "story of my life",
]

SYSTEM_QUERIES = [
    "check if {app} is installed", "check whether {app} is running",
    "check what version of {app} i have", "see if {app} is up to date",
    "check how much {res} i have left", "see what is taking up all the {res}",
    "check what is using the {res}", "see how much {res} is free",
    "check the battery level", "see what is running right now",
    "check if the vpn is connected", "see if i am online",
    "check my ip address", "look up my ip address",
    "check when this was last backed up", "see how big that folder is",
    "check if there are updates", "see what is in the trash",
]

COMPOUND = [
    "{first} and {second}", "{first} then {second}", "{first}, {second}",
]
COMPOUND_SECONDS = [
    "find my friends", "check my messages", "open my inbox", "pull up my notes",
    "close the rest", "mute it", "make it full screen", "check the time",
    "search for the invoice", "put it on the other screen",
]

AUTOMATION_SOURCES = [
    (OPENERS, {"x": APPS}, True, 30),
    (CLOSERS, {"x": APPS}, True, 30),
    (DELETERS, {"x": DELETABLE}, True, 30),
    (FINDERS, {"x": FILE_NOUNS}, True, 30),
    (FINDERS, {"x": FINDABLE}, True, 30),
    (FINDERS, {"x": VAGUE_FILES}, True, 30),
    (["back up {x}", "back {x} up", "make a backup of {x}"],
     {"x": BACKUP_OBJECTS}, True, 40),
    (OPENERS, {"x": UI_OBJECTS}, True, 25),
    (CLOSERS, {"x": UI_OBJECTS}, True, 25),
    ([v + t for v in MESSAGE_VERBS for t in MESSAGE_TAILS], None, True, 4),
    (COMPOUND, {"first": [p.replace('{x}', '{app}') for p in OPENERS],
                "second": COMPOUND_SECONDS}, True, 220),
    (MOVERS, {"x": FILE_NOUNS}, True, 30),
    (DIAL_DOWN, None, True, 40),
    (DIAL_UP, None, True, 40),
    (TOGGLE_FORMS, None, True, 40),
    (MACHINE_INDIRECT, None, False, 40),
    (COUNTS, {"app": APPS}, False, 40),
    (["my {mc} {cs}", "the {mc} {cs}", "my {mc} {cs} again"], None, False, 120),
    (SHORT_COMMANDS, None, False, 20),
    (SYSTEM_QUERIES, None, True, 30),
    (WEB_NAV, None, True, 30),
    (MEDIA, None, True, 30),
    (SCHEDULE, None, True, 30),
    (OFFICE, None, True, 30),
    (EDITING, None, True, 30),
    (DEVICES, None, True, 30),
    (INSTALLS, {"x": APPS}, True, 30),
    (RECORDING, None, True, 30),
    (CALLS, None, True, 30),
    (SECURITY, None, True, 30),
    (MACHINE_MORE, None, False, 30),
    (POLY_AUTOMATION, None, True, 25),
    (AUTOMATION_TEMPLATES, None, False, 30),
]

CONVERSATION_SOURCES = [
    (NARRATIVE, None, False, 200),
    (["{ws} {wv}", "{ws} {wv} honestly"], None, False, 600),
    (["my {lc} {cs}", "the {lc} {cs}", "my {lc} {cs} at the moment"], None, False, 120),
    (ABSTRACT, None, True, 200),
    (PHYSICAL_PHRASES, None, True, 130),
    (INTERJECTIONS, None, False, 20),
    (MEMORY_COMMANDS, None, True, 20),
    (HOUSEHOLD, None, True, 30),
    (HEALTH, None, False, 40),
    (FOOD, None, False, 40),
    (SPORT, None, False, 40),
    (TRAVEL, None, False, 40),
    (MONEY, None, False, 40),
    (FAMILY, None, False, 40),
    (WORKLIFE, None, False, 40),
    (HOBBY, None, False, 40),
    (PLANS, None, False, 40),
    (HYPOTHETICAL, None, False, 40),
    (RECOUNT, None, False, 40),
    (WEB_SEARCH, None, True, 30),
    (EMOTION, None, False, 40),
    (SELF_REMINDERS, None, False, 40),
    (APP_OPINIONS, None, False, 40),
    (TECH_OPINION, None, False, 40),
    (POLY_CONVERSATION, None, True, 25),
    (CONVERSATION_TEMPLATES, None, False, 260),
]


def _gold_keys() -> set[str]:
    """Every evaluation message, normalised, so training never sees one.

    Both sets are blocked, and the test set especially: its rows are ordinary
    English, and the slot lists here generate some of them by accident —
    "desk" in LIFE_CONTAINERS crossed with "is an absolute state" reproduces a
    test row exactly. Blocking by key is what makes the set actually sealed,
    rather than sealed by intention.
    """
    return ({gen._gold_key(text) for text, _, _ in GOLD_EXAMPLES}
            | {gen._gold_key(text) for text, _ in TEST_EXAMPLES})


def build(seed: int = SEED) -> list[tuple[str, str]]:
    """Generate the labelled training set.

    Gold rows are excluded by normalised key, the same guarantee
    generate.py gives — a model scored on rows it trained on is scored on
    nothing.
    """
    rng = random.Random(seed)
    blocked = _gold_keys()
    rows: list[tuple[str, str]] = []
    seen: set[str] = set()

    def add(text: str) -> bool:
        key = gen._gold_key(text)
        if not key or key in blocked or key in seen:
            return False
        seen.add(key)
        return True

    for sources, label in (
        (AUTOMATION_SOURCES, AUTOMATION),
        (CONVERSATION_SOURCES, CONVERSATION),
    ):
        for patterns, extra, wrap, fills in sources:
            for pattern in patterns:
                for _ in range(fills):
                    text = _fill(pattern, rng, extra)
                    if wrap:
                        text = _wrap(text, rng)
                    variants = [text]
                    for _ in range(AUGMENTS_PER_ROW):
                        variants.append(rng.choice(gen.AUGMENTERS)(text, rng))
                    for variant in variants:
                        if add(variant):
                            rows.append((variant, label))

    rng.shuffle(rows)
    return rows


DATA_DIR = os.path.join(
    os.path.dirname(os.path.dirname(os.path.abspath(__file__))), "data"
)
CSV_PATH = os.path.join(DATA_DIR, "route.csv")


if __name__ == "__main__":  # pragma: no cover
    generated = build()
    counts: dict[str, int] = {}
    for _, label in generated:
        counts[label] = counts.get(label, 0) + 1
    print(f"{len(generated)} rows: " + ", ".join(f"{k}={v}" for k, v in counts.items()))
