"""Training data for the atomicity decision.

The distinction is not about verbs. "delete that file" and "delete the files
i do not need" share every word that matters; what separates them is whether
the object is *identified* or still has to be *worked out*. So the templates
below are built from three signal families rather than from verb lists:

  identified object   → atomic     "that file", "the invoice from march"
  quantified object   → composite  "all these", "everything", "anything older"
  qualified object    → composite  "the useful ones", "the bits i need"

plus conjunction, which is composite for a reason that has nothing to do with
meaning: two actions cannot be one action.

Written after atom_test.py, which states the rule and holds the sealed rows.
"""

from __future__ import annotations

import random

from . import generate as gen
from .atom_gold import EXAMPLES as GOLD_EXAMPLES
from .atom_test import ATOMIC, COMPOSITE
from .atom_test import EXAMPLES as TEST_EXAMPLES

SEED = 20260917
AUGMENTS_PER_ROW = 2

# ---------------------------------------------------------------- vocabulary

APPS = ["chrome", "safari", "spotify", "slack", "finder", "mail", "notes",
        "terminal", "vs code", "discord", "zoom", "preview", "calendar",
        "firefox", "messages", "system settings", "excel", "word", "teams",
        "photoshop", "docker", "steam", "netflix", "youtube", "outlook"]

# Objects that are already identified. Deictics and definite descriptions:
# the executor does not have to choose anything.
IDENTIFIED = [
    "that file", "this document", "the invoice", "that screenshot",
    "the invoice from march", "this folder", "that email", "the first result",
    "the attachment", "my lease", "the spreadsheet", "that pdf",
    "this window", "that tab", "the second one", "this page",
    "the report", "my cv", "that link", "the receipt from tuesday",
]

# Objects that still have to be worked out. A plural or a universal means the
# executor must first decide which ones.
QUANTIFIED = [
    "all these files", "everything in here", "anything older than a year",
    "all the screenshots", "every invoice", "all of them", "these documents",
    "all my downloads", "everything i am not using", "any duplicates",
    "all the old ones", "each of these", "every attachment",
    "anything i have not opened in months", "all the tabs",
]

# Objects described by a judgement rather than by identity.
QUALIFIED = [
    "the useful ones", "the bits i need", "the important stuff",
    "the ones that matter", "whatever i was working on", "the good ones",
    "the junk", "anything obviously rubbish", "the ones i do not need",
    "whatever is taking up space", "the relevant bits",
    "whichever looks right", "the useless ones", "anything sensitive",
]

ATOMIC_VERBS = [
    "open", "close", "delete", "move", "rename", "copy", "print", "email",
    "find", "save", "download", "attach", "share", "archive", "select",
]

CLICK_TARGETS = ["the send button", "ok", "cancel", "the first result",
                 "the save icon", "submit", "the plus button", "next",
                 "the search box", "that link", "the menu", "continue",
                 "the blue button", "the x in the corner", "done"]

TYPE_TEXTS = ["my email address", "hello world", "my password", "the code",
              "the address", "my name", "the subject line", "a short reply",
              "the postcode", "my order number"]

CHORDS = ["cmd s", "cmd c", "cmd v", "escape", "enter", "tab", "cmd w",
          "cmd q", "cmd shift 4", "cmd f", "cmd z", "alt tab", "cmd space"]

SITES = ["gmail", "youtube", "my bank", "reddit", "wikipedia", "twitter",
         "amazon", "linkedin", "the news", "netflix", "google docs"]

PLACES = ["downloads", "my desktop", "documents", "the trash", "my pictures",
          "this folder", "the downloads folder"]

TOGGLES = ["dark mode", "bluetooth", "wifi", "do not disturb", "airplane mode",
           "night shift", "silent mode"]

# Goals: a whole outcome, never one action.
GOALS = [
    "clean up my {place}", "sort out my {place}", "organise my {place}",
    "tidy my {place} up", "make my {place} usable again",
    "sort my inbox out", "plan my week", "get everything ready for the demo",
    "set up my new laptop", "book me a flight to lisbon",
    "put together a summary of this month", "prepare the slides for monday",
    "work out why this is so slow", "figure out what is using my storage",
    "free up some space", "deal with my notifications",
    "get my tax documents together", "make this look consistent",
    "sort my music library out", "collect the invoices from this year",
    "set everything up how i had it", "write up notes and send them round",
    "compare these and tell me what changed", "plan the trip",
    "get the photos off my phone and sort them", "do my expenses",
]

# Purpose and manner clauses. "rename these" is borderline; "rename these so
# they sort properly" is unmistakably a judgement to make first.
TRAILERS = [
    " properly", " sensibly", " however you think best",
    " so they sort properly", " the way i had it before",
    " into something sensible", " so i can find them",
    " in a way that makes sense", " by month", " by year",
    " and tell me what you find", " if you think they are worth keeping",
]

CONNECTIVES = [" and ", " then ", ", then ", " and then "]

POLITE = ["{}", "{}", "{}", "can you {}", "please {}", "{} please",
          "{} for me", "could you {}", "i need you to {}", "just {}"]


def _pick(rng, values):
    return rng.choice(values)


def _atomic_rows(rng) -> list[str]:
    out = []
    for _ in range(320):
        out.append(f"{_pick(rng, ATOMIC_VERBS)} {_pick(rng, IDENTIFIED)}")
    for _ in range(140):
        out.append(f"open {_pick(rng, APPS)}")
        out.append(f"close {_pick(rng, APPS)}")
        out.append(f"switch to {_pick(rng, APPS)}")
        out.append(f"quit {_pick(rng, APPS)}")
        out.append(f"launch {_pick(rng, APPS)}")
    for _ in range(160):
        out.append(f"click {_pick(rng, CLICK_TARGETS)}")
        out.append(f"click on {_pick(rng, CLICK_TARGETS)}")
        out.append(f"type {_pick(rng, TYPE_TEXTS)}")
        out.append(f"enter {_pick(rng, TYPE_TEXTS)}")
        out.append(f"press {_pick(rng, CHORDS)}")
        out.append(f"hit {_pick(rng, CHORDS)}")
    for _ in range(120):
        out.append(f"go to {_pick(rng, SITES)}")
        out.append(f"open {_pick(rng, SITES)}")
        out.append(f"find {_pick(rng, IDENTIFIED)}")
        out.append(f"search {_pick(rng, PLACES)} for {_pick(rng, IDENTIFIED)}")
        out.append(f"move {_pick(rng, IDENTIFIED)} to {_pick(rng, PLACES)}")
        out.append(f"turn {_pick(rng, TOGGLES)} on")
        out.append(f"turn {_pick(rng, TOGGLES)} off")
    out += [
        "scroll down", "scroll up", "scroll to the bottom", "scroll to the top",
        "scroll down a bit", "wait five seconds", "wait ten seconds",
        "wait for it to load", "wait for the page", "hold on a moment",
        "empty the trash", "clear the cache", "clear my browser history",
        "take a screenshot", "screenshot this window", "copy that",
        "paste it here", "undo that", "redo it", "select all",
        "minimise this window", "make this full screen", "close this tab",
        "open a new tab", "lock the screen", "mute", "unmute", "volume down",
        "volume up", "eject the usb stick", "restart", "shut down", "log out",
        "print this page", "save this", "go back", "refresh the page",
    ] * 12
    return out


def _composite_rows(rng) -> list[str]:
    out = []
    for _ in range(320):
        out.append(f"{_pick(rng, ATOMIC_VERBS)} {_pick(rng, QUANTIFIED)}")
        out.append(f"{_pick(rng, ATOMIC_VERBS)} {_pick(rng, QUALIFIED)}")
    for _ in range(200):
        verb, obj = _pick(rng, ATOMIC_VERBS), _pick(rng, QUANTIFIED)
        out.append(f"{verb} {obj}{_pick(rng, TRAILERS)}")
        verb, obj = _pick(rng, ATOMIC_VERBS), _pick(rng, IDENTIFIED)
        out.append(f"{verb} {obj}{_pick(rng, TRAILERS)}")
    # Two actions are never one action.
    for _ in range(420):
        first = f"{_pick(rng, ATOMIC_VERBS)} {_pick(rng, IDENTIFIED)}"
        second = rng.choice([
            f"{_pick(rng, ATOMIC_VERBS)} {_pick(rng, IDENTIFIED)}",
            f"open {_pick(rng, APPS)}", f"go to {_pick(rng, SITES)}",
            f"click {_pick(rng, CLICK_TARGETS)}", "send it",
            "tell me what it says", "put it in documents",
        ])
        out.append(first + _pick(rng, CONNECTIVES) + second)
    for _ in range(300):
        goal = _pick(rng, GOALS)
        if "{place}" in goal:
            goal = goal.replace("{place}", _pick(rng, PLACES))
        out.append(goal)
    for _ in range(160):
        out.append(f"go through {_pick(rng, QUANTIFIED)} and {_pick(rng, ATOMIC_VERBS)} {_pick(rng, QUALIFIED)}")
        out.append(f"{_pick(rng, ATOMIC_VERBS)} {_pick(rng, QUALIFIED)}{_pick(rng, TRAILERS)}")
    return out


def _blocked() -> set[str]:
    """Every evaluation row, normalised, so training never sees one."""
    return ({gen._gold_key(t) for t, _, _ in GOLD_EXAMPLES}
            | {gen._gold_key(t) for t, _ in TEST_EXAMPLES})


def build(seed: int = SEED) -> list[tuple[str, str]]:
    rng = random.Random(seed)
    blocked = _blocked()
    rows: list[tuple[str, str]] = []
    seen: set[str] = set()

    for texts, label in ((_atomic_rows(rng), ATOMIC),
                         (_composite_rows(rng), COMPOSITE)):
        for text in texts:
            # Politeness frames go on both sides: a frame that only ever wraps
            # one class becomes a cue for it.
            text = _pick(rng, POLITE).format(text)
            variants = [text]
            for _ in range(AUGMENTS_PER_ROW):
                variants.append(rng.choice(gen.AUGMENTERS)(text, rng))
            for variant in variants:
                key = gen._gold_key(variant)
                if not key or key in blocked or key in seen:
                    continue
                seen.add(key)
                rows.append((variant, label))

    rng.shuffle(rows)
    return rows


if __name__ == "__main__":  # pragma: no cover
    generated = build()
    counts: dict[str, int] = {}
    for _, label in generated:
        counts[label] = counts.get(label, 0) + 1
    print(f"{len(generated)} rows: {counts}")
