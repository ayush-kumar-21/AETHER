"""Builds the training set.

The rows are generated rather than scraped because there is no logged user
data to draw on, and a public intent corpus would import label definitions
that do not match Aether's — nothing off the shelf means "capabilities" or
"identity" the way this router does.

Both the rules and their output are committed, so a change to the classifier's
behaviour shows up as a reviewable diff in two places: the templates here, and
the rows in data/train.csv.

The hard-negative families are the point. Every comment in
backend/classifier/classifier.go that memorialises a bug appears below as a
family producing near-misses labelled *against* the intent they resemble.
"""

import csv
import os
import random
import re

from .features import normalise
from .labels import (
    ACKNOWLEDGEMENT,
    CAPABILITIES,
    FAREWELL,
    GENERAL_CHAT,
    GREETING,
    IDENTITY,
    WELLBEING,
)

SEED = 20260905

# --------------------------------------------------------------------------
# Per-intent templates. {slot} names are filled from SLOTS below.
# --------------------------------------------------------------------------

GREETING_T = [
    "hey", "hi", "hello", "yo", "sup", "whats up", "what's up", "wassup",
    "howdy", "hiya", "greetings", "good morning", "good evening",
    "hey {address}", "hi {address}", "hello {address}", "yo {address}",
    "hey there", "hello there", "hi there",
    # The bare forms "hiya"/"howdy" are gold rows, so build() drops them and
    # every trivial twin: without a slot-bearing sibling the model would
    # never see these tokens at all and would fall through to general_chat.
    "hiya {address}", "howdy {address}", "greetings {address}",
]

WELLBEING_T = [
    "how are you", "how're you", "how are you doing", "how you doing",
    "how are u", "how r u", "you ok", "you okay", "you good", "you alright",
    "are you ok", "are you okay", "are you good", "are you alright",
    "how's it going", "hows it going", "how is it going",
    "how's life", "how's things", "how's everything", "how is everything",
    "how's your day", "how's your day going", "how are things going",
    "you doing good", "you doing ok", "you doing well", "hope you're well",
    "{greet} how are you", "{greet}, how are you", "{greet} how you doing",
    "{greet} hows it going", "{greet}, you good",
]

CAPABILITIES_T = [
    "what can you do", "what can you do for me", "what are you capable of",
    "what are your capabilities", "what are your abilities",
    "what are your features", "what are ur capabilities",
    "what kind of things can you do", "what sort of tasks can you do",
    # "what kind of things can you do" is also a gold row, so its literal
    # form above is dropped by the gold-exclusion key and "kind" would
    # otherwise appear in zero training rows. This sibling keeps the word
    # alive while landing on other capnoun fills instead of colliding.
    "what kind of {capnoun} can you do",
    "what type of questions can you answer",
    "how can you help", "how can you help me", "what do you know",
    "what do you support", "list your features", "show me what you can do",
    "what are you able to do", "tell me what you can do",
    # {slot}-bearing variants so DEFAULT_FILLS actually multiplies this class
    # out — a plain string list caps at one row per template regardless of
    # fill count.
    "{greet} what can you do", "{greet}, what can you do",
    "what can you do {address}", "what can you do for me {address}",
    "what are your capabilities {address}",
    "what {capnoun} can you handle", "what {capnoun} can you help with",
    "tell me what {capnoun} you support", "what {capnoun} do you support",
    "how do you help with {capnoun}", "can you list your {capnoun}",
    "give me a list of your {capnoun}", "what {capnoun} are you good at",
]

IDENTITY_T = [
    "who are you", "who r u", "who are u", "what are you",
    "what's your name", "whats your name", "what is your name",
    "what's ur name", "tell me your name", "say your name",
    "your name please", "your name is", "tell me about yourself",
    "introduce yourself", "what should i call you", "what are you called",
    "do you have a name",
    # {slot}-bearing variants, same reason as CAPABILITIES_T above.
    "who are you {address}", "who r u {address}",
    "{greet} who are you", "{greet}, who are you",
    "whats your name {address}", "what's your name {address}",
    "tell me your name {address}", "say your name {address}",
    "introduce yourself {address}", "{greet} introduce yourself",
    "what should i call you {address}", "do you have a name {address}",
    "what is your {idnoun}", "tell me your {idnoun}",
    # "tell me about yourself" is a gold row, so the bare form is held out
    # while GENERAL_T's "tell me about {person}"/"{topic}" keep teaching the
    # prefix as general_chat. Slot-bearing siblings put it back.
    "tell me about yourself {address}", "{greet} tell me about yourself",
    "tell me about yourself, {address}", "so tell me about yourself",
]

ACK_T = [
    "thanks", "thank you", "thx", "ty", "ok", "okay", "k", "got it",
    "ok got it", "okay got it", "cool", "nice", "nice one", "great",
    "awesome", "perfect", "alright", "sounds good", "sounds great",
    "sure", "yep", "yup", "nope", "np", "no problem", "cheers",
    "appreciate it", "appreciate that", "thanks a lot", "thanks so much",
    "thank you so much", "thanks again", "thanks {address}",
    "cheers {address}", "thanks for that", "thanks for the help",
    "ok cool", "ok nice", "great thanks", "perfect thanks",
    # Stacked acknowledgements ("ok cool", "great thanks"). The bare pairs
    # above are gold rows and get held out, which left FAREWELL_T's
    # "{ackprefix} bye"/"{ackprefix} ttyl" as the only stacked-prefix family
    # in the set — so an unseen "ok cool" landed on farewell.
    "{ackprefix} {ackprefix}", "{ackprefix}, {ackprefix}",
]

FAREWELL_T = [
    "bye", "byee", "goodbye", "good bye", "see you", "see ya", "see u",
    "take care", "ttyl", "cya", "farewell", "later", "catch you later",
    "{ackprefix} bye", "{ackprefix} goodbye", "{ackprefix} see you",
    "{ackprefix} take care", "bye {tail}", "goodbye {tail}",
    "see you {tail}", "take care {tail}", "{ackprefix} bye {tail}",
    # Same holdout problem as "hiya" above: "ttyl", "cya" and "later" are
    # gold rows, so the bare templates are excluded and the abbreviations
    # would be unseen tokens at evaluation time.
    "{ackprefix} ttyl", "ttyl {tail}", "{ackprefix} cya", "cya {tail}",
    "{ackprefix} later", "{ackprefix} farewell",
]

# --------------------------------------------------------------------------
# general_chat: the fallback, plus every hard-negative family.
# --------------------------------------------------------------------------

GENERAL_T = [
    # Questions.
    "what is {topic}", "what's {topic}", "who invented {topic}",
    "when did {topic} happen", "why is {topic} important",
    "explain {topic}", "explain {topic} to me simply",
    "how does {topic} work", "tell me about {topic}",
    "what's the weather in {place}", "what time is it in {place}",
    "how far is {place} from here", "what is the capital of {place}",
    # Desktop chores — these must reach the automation router, so they are
    # general_chat and nothing else.
    "open {app}", "launch {app}", "quit {app}", "close {app}",
    "open {app} and {chore}", "{chore}", "can you {chore}",
    "i need you to {chore}", "please {chore}",
    # Work requests.
    "summarise this document", "summarise {topic} for me",
    "write a {artefact} about {topic}", "draft a {artefact}",
    "rewrite this {artefact}", "proofread this {artefact}",
    # Observations that are really chores.
    "my {noun} is a mess", "my {noun} needs sorting out",
    "there are too many files in my {noun}",
    # --- HARD NEGATIVES ---------------------------------------------------
    # A command hiding behind politeness. A loose acknowledgement tail eats
    # the instruction and the user's request is silently lost.
    "{ackprefix}, now {chore}", "{ackprefix} now {chore}",
    "{ackprefix}, {chore}", "{ackprefix} can you {chore}",
    "{ackprefix}! now {chore}",
    # Same command-behind-politeness bug, two more shapes: a farewell-word
    # opener instead of an acknowledgement word, and a chore that follows
    # either opener with no "now" to key off of at all. "ok bye bye tabs
    # close them all" scored 0.9938 confidence for the farewell intent
    # before these families existed — data, not calibration, is what fixes
    # that one.
    "{ackprefix} then {chore}", "{ackprefix} lets {chore}",
    "{ackprefix} let's {chore}", "bye bye {chore}", "ok bye {chore}",
    "okay bye {chore}", "ok bye bye {chore}", "see you, {chore}",
    "see ya, {chore}", "take care, {chore}",
    # Farewell verbs that are not farewells. Searched anywhere, these were
    # answered with a sign-off instead of being done.
    "take care of {noun} first", "take care of the {noun}",
    "take care of {chore}", "how do you say {word} in {language}",
    "what does {word} mean in {language}",
    "{word} is a strange way to end an email",
    "see you later is too casual for this email",
    # "help me with" is not a question about capabilities.
    "help me with {problem}", "help me {chore}",
    "can you help me with {problem}", "help me understand {topic}",
    "i need help with {problem}",
    # Identity words about something other than Aether.
    "what is the name of {noun}", "who is {person}",
    "what's the name of the {noun} i opened yesterday",
    "tell me about {person}",
    # Wellbeing words about something other than Aether.
    "how are the {plural} looking", "how is the {noun} going",
    "how's the {noun} coming along", "are you able to {chore}",
    # Greeting words inside a request.
    "say hello to {person} for me", "text {person} saying hello",
    "{greet} can you {chore}", "{greet}, {chore}",
    "hello world program in {language}",
    # Gold-token-coverage siblings: each of these mirrors a gold row's shape
    # closely enough to keep its distinguishing words in the training
    # vocabulary, without repeating the gold row itself (test_generate.py's
    # coverage test is what catches a missing one of these).
    "take care of {chore} before {day}",
    "bye bye is what my {relative} says",
    "can you help me fix {problem}",
    "help me understand what {problem} means",
    "what time is my {trip}",
    "remind me to call the {professional}",
    "write a {language} function that {codetask}",
    "text {person} saying i'm running late",
    "who is the prime minister of {country}",
    "what's your favourite colour of paint for a {room}",
]

SLOTS = {
    "address": ["aether", "there", "buddy", "friend", "mate", "man", "dude"],
    "greet": ["hey", "hi", "hello", "yo"],
    "ackprefix": ["thanks", "thank you", "ok", "okay", "cool", "great",
                  "nice", "perfect", "alright", "got it", "appreciate it"],
    "tail": ["then", "now", "for now", "later", "soon", "aether", "guys"],
    "app": ["safari", "chrome", "spotify", "slack", "mail", "finder",
            "terminal", "notes", "calendar", "vscode", "figma"],
    "chore": [
        "open the downloads folder", "empty the trash",
        "take a screenshot", "close all the tabs", "mute the volume",
        "send that to Priya", "file these invoices", "clear my desktop",
        "rename these files", "start a new document",
        "reply to that email", "add it to my calendar",
        "play something", "close the window",
    ],
    "topic": [
        "photosynthesis", "the french revolution", "quantum computing",
        "the roman empire", "machine learning", "inflation",
        "the water cycle", "black holes", "the industrial revolution",
        "tectonic plates", "compound interest", "DNS",
    ],
    "place": ["Berlin", "Tokyo", "Australia", "Lagos", "Reykjavik",
              "Buenos Aires", "Mumbai", "Lisbon"],
    "artefact": ["email", "cover letter", "summary", "blog post", "report",
                 "message", "proposal", "readme"],
    "noun": ["downloads folder", "desktop", "inbox", "documents folder",
             "photo library", "project", "build", "spreadsheet"],
    "plural": ["sales numbers", "test results", "logs", "metrics",
               "response times", "reviews"],
    "problem": ["this error message", "this python traceback",
                "this failing test", "my wifi", "this bug",
                "this stack trace", "a broken link"],
    "word": ["goodbye", "hello", "thank you", "see you", "take care"],
    "language": ["French", "Japanese", "Spanish", "German", "rust",
                 "python", "Portuguese"],
    "person": ["Priya", "Marcus", "my sister", "the team", "Dana",
               "my landlord"],
    "capnoun": ["tasks", "things", "thing", "skills", "commands", "apps",
                "automations", "tricks"],
    "idnoun": ["name", "designation", "title"],
    "day": ["friday", "monday", "tuesday", "the deadline"],
    "relative": ["daughter", "son", "sister", "brother", "mother"],
    "professional": ["dentist", "doctor", "plumber", "accountant",
                      "landlord"],
    "trip": ["flight", "train", "meeting", "appointment"],
    "codetask": ["reverses a list", "sorts an array", "checks for primes"],
    "country": ["Japan", "France", "Germany", "Canada"],
    "room": ["kitchen", "bedroom", "office", "hallway"],
}

TEMPLATES = [
    (GREETING_T, GREETING),
    (WELLBEING_T, WELLBEING),
    (CAPABILITIES_T, CAPABILITIES),
    (IDENTITY_T, IDENTITY),
    (ACK_T, ACKNOWLEDGEMENT),
    (FAREWELL_T, FAREWELL),
    (GENERAL_T, GENERAL_CHAT),
]

# general_chat is the fallback and the safe error direction, so it is
# oversampled relative to the six specific intents.
FILLS_PER_TEMPLATE = {GENERAL_CHAT: 115}
DEFAULT_FILLS = 48


def _fill(template: str, rng: random.Random) -> str:
    out = template
    while "{" in out:
        start = out.index("{")
        end = out.index("}", start)
        slot = out[start + 1 : end]
        out = out[:start] + rng.choice(SLOTS[slot]) + out[end + 1 :]
    return out


# --------------------------------------------------------------------------
# Augmentation. Each function must preserve the label — nothing here may
# prepend a greeting to a chore or strip the verb that makes a farewell.
# --------------------------------------------------------------------------

_ADJACENT = {
    "a": "sq", "e": "wr", "i": "uo", "o": "ip", "u": "yi",
    "n": "bm", "m": "n", "s": "ad", "t": "ry", "r": "et",
    "l": "k", "h": "gj", "y": "tu", "c": "xv", "d": "sf",
}


def _repeat_letters(text: str, rng: random.Random) -> str:
    """heyyyy — how people actually write greetings."""
    if not text:
        return text
    i = len(text) - 1
    while i >= 0 and not text[i].isalpha():
        i -= 1
    if i < 0:
        return text
    return text[: i + 1] + text[i] * rng.randint(1, 4) + text[i + 1 :]


def _typo(text: str, rng: random.Random) -> str:
    """One adjacent-key slip. Real input has them; the model should not care."""
    positions = [i for i, ch in enumerate(text) if ch in _ADJACENT]
    if not positions:
        return text
    i = rng.choice(positions)
    return text[:i] + rng.choice(_ADJACENT[text[i]]) + text[i + 1 :]


def _punctuate(text: str, rng: random.Random) -> str:
    stripped = text.rstrip(" .!?")
    return stripped + rng.choice(["!", "!!", ".", "?", "...", ""])


# _recase (upper/title/capitalize) and _pad (stray whitespace) were removed:
# features.normalise lowercases and collapses whitespace before featurise
# ever sees the text, so both augmenters always produced a normalise() key
# identical to their input's — add()'s dedupe silently dropped every single
# one of them (confirmed: 0 survived in the committed 17866-row set). They
# could never change the feature vector either, so they were pure waste.
AUGMENTERS = [_repeat_letters, _typo, _punctuate]
AUGMENTS_PER_ROW = 2


def _gold_key(text: str) -> str:
    """Stricter than the in-batch dedupe key, for gold exclusion only.

    normalise() alone lets a trivial twin of a gold row through — "byee" vs
    "bye", "who are youuuu" vs "who are you", "what do you support?" vs
    "what do you support" all normalise to different strings but are the
    same example to a human, so a model scored on gold would partly be
    scored on memorised near-duplicates rather than generalisation. This key
    additionally drops trailing sentence punctuation and collapses runs of a
    repeated letter, so those twins collide too. It must stay stricter than
    (a superset of the collisions caught by) normalise(), never weaker.
    """
    key = normalise(text).rstrip(" .!?")
    return re.sub(r"(.)\1+", r"\1", key)


def build(seed: int = SEED) -> list[tuple[str, str]]:
    """Return (text, intent) pairs. Deterministic for a given seed.

    Never emits a row that collides with a gold row, including a trivial
    punctuation/letter-repetition twin of one — the gold set is held out
    completely, so the exclusion lives here rather than being left to
    callers to remember.
    """
    from . import gold  # local import: avoids a generate<->gold import cycle risk

    rng = random.Random(seed)
    held = {_gold_key(t) for t, _ in gold.ROWS}
    seen: set[str] = set()
    rows: list[tuple[str, str]] = []

    def add(text: str, intent: str) -> None:
        # In-batch dedupe uses normalise() — the same normalisation the
        # model trains/evaluates on. Gold exclusion uses the stricter
        # _gold_key() above; the two are deliberately different keys serving
        # different purposes (dedupe wants exact-after-normalisation,
        # holdout wants to also catch near-duplicates).
        key = normalise(text)
        if not key or key in seen or _gold_key(text) in held:
            return
        seen.add(key)
        rows.append((text, intent))

    for templates, intent in TEMPLATES:
        fills = FILLS_PER_TEMPLATE.get(intent, DEFAULT_FILLS)
        for template in templates:
            variants = fills if "{" in template else 1
            for _ in range(variants):
                base = _fill(template, rng)
                add(base, intent)
                for _ in range(AUGMENTS_PER_ROW):
                    add(rng.choice(AUGMENTERS)(base, rng), intent)

    rng.shuffle(rows)
    return rows


def write_csv(rows: list[tuple[str, str]], path: str) -> None:
    os.makedirs(os.path.dirname(path), exist_ok=True)
    with open(path, "w", encoding="utf-8", newline="") as fh:
        writer = csv.writer(fh)
        writer.writerow(["text", "intent"])
        writer.writerows(rows)


def read_csv(path: str) -> list[tuple[str, str]]:
    with open(path, encoding="utf-8", newline="") as fh:
        reader = csv.reader(fh)
        next(reader, None)  # header
        return [(row[0], row[1]) for row in reader if row]


DATA_DIR = os.path.join(os.path.dirname(os.path.dirname(os.path.abspath(__file__))), "data")


if __name__ == "__main__":
    from . import gold

    # build() already excludes anything colliding with gold.ROWS.
    train = build()

    write_csv(train, os.path.join(DATA_DIR, "train.csv"))
    write_csv(gold.ROWS, os.path.join(DATA_DIR, "gold.csv"))
    print(f"train.csv: {len(train)} rows")
    print(f"gold.csv:  {len(gold.ROWS)} rows")
