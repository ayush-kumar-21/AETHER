"""The held-out evaluation set.

Every row here is a bug that reached a user, or an adversarial sibling of one.
The first five groups are lifted verbatim from
backend/classifier/classifier_test.go — those five tests are the acceptance
criteria for this whole change, so the model is scored against them directly
rather than being trusted to generalise onto them by luck.

generate.py never emits into this file and train.py never reads it.
"""

from .labels import (
    ACKNOWLEDGEMENT,
    CAPABILITIES,
    FAREWELL,
    GENERAL_CHAT,
    GREETING,
    IDENTITY,
    WELLBEING,
)

# --- From TestOrderingIsLoadBearing -----------------------------------------
_ORDERING = [
    ("hey how you doing", WELLBEING),
    ("hey", GREETING),
    ("ok bye", FAREWELL),
    ("ok got it", ACKNOWLEDGEMENT),
    # Adversarial siblings of the same four collisions.
    ("hi how are you", WELLBEING),
    ("hello how's it going", WELLBEING),
    ("yo", GREETING),
    ("hiya", GREETING),
    ("alright bye then", FAREWELL),
    ("thanks bye", FAREWELL),
    ("ok cool", ACKNOWLEDGEMENT),
    ("alright got it thanks", ACKNOWLEDGEMENT),
]

# --- From TestACommandInsideAPolitePhraseIsNotSwallowed ----------------------
# A loose acknowledgement tail eats the instruction and the request is lost.
_COMMAND_BEHIND_POLITENESS = [
    ("thanks, now open Safari", GENERAL_CHAT),
    ("cool, launch chrome", GENERAL_CHAT),
    ("ok now open the downloads folder", GENERAL_CHAT),
    ("great, send that to Priya", GENERAL_CHAT),
    ("perfect now close the window", GENERAL_CHAT),
    ("nice, open spotify and play something", GENERAL_CHAT),
    ("appreciate it, now empty the trash", GENERAL_CHAT),
    ("got it, take a screenshot", GENERAL_CHAT),
]

# --- From TestAFarewellIsTheWholeMessage ------------------------------------
_FAREWELL_WORDS_NOT_FAREWELLS = [
    ("take care of the folder first", GENERAL_CHAT),
    ("how do you say goodbye in French", GENERAL_CHAT),
    ("see you later is a strange thing to write in an email", GENERAL_CHAT),
    ("bye bye is what my daughter says", GENERAL_CHAT),
    ("take care of the invoices before friday", GENERAL_CHAT),
]
_REAL_FAREWELLS = [
    ("bye", FAREWELL),
    ("see ya", FAREWELL),
    ("ok bye then", FAREWELL),
    ("take care", FAREWELL),
    ("goodbye", FAREWELL),
    ("ttyl", FAREWELL),
    ("cya", FAREWELL),
    ("see you later", FAREWELL),
    ("alright, take care!", FAREWELL),
]

# --- From TestHelpMeWithIsNotACapabilitiesQuestion ---------------------------
_HELP_IS_NOT_CAPABILITIES = [
    ("help me with this error message", GENERAL_CHAT),
    ("help me write a cover letter", GENERAL_CHAT),
    ("can you help me fix this python traceback", GENERAL_CHAT),
    ("help me understand what this stack trace means", GENERAL_CHAT),
]
_REAL_CAPABILITIES = [
    ("what can you do", CAPABILITIES),
    ("how can you help", CAPABILITIES),
    ("what are your capabilities", CAPABILITIES),
    ("what kind of things can you do", CAPABILITIES),
    ("what do you support", CAPABILITIES),
]

# --- From TestAnythingElseIsGeneralChat -------------------------------------
_GENERAL = [
    ("what is the capital of Australia?", GENERAL_CHAT),
    ("summarise this document", GENERAL_CHAT),
    ("", GENERAL_CHAT),
    ("open safari", GENERAL_CHAT),
    ("my downloads folder is a mess", GENERAL_CHAT),
    ("what's the weather in Berlin", GENERAL_CHAT),
    ("text Priya saying I'm running late", GENERAL_CHAT),
    ("remind me to call the dentist", GENERAL_CHAT),
    ("write a python function that reverses a list", GENERAL_CHAT),
    ("what time is my flight", GENERAL_CHAT),
]

# --- Identity, and things that only look like it ----------------------------
_IDENTITY = [
    ("who are you", IDENTITY),
    ("what's your name", IDENTITY),
    ("tell me about yourself", IDENTITY),
    ("introduce yourself", IDENTITY),
    ("who r u", IDENTITY),
]
_NOT_IDENTITY = [
    ("what is the name of this file", GENERAL_CHAT),
    ("who is the prime minister of Japan", GENERAL_CHAT),
    ("what's your favourite colour of paint for a kitchen", GENERAL_CHAT),
    ("tell me about the french revolution", GENERAL_CHAT),
]

# --- Wellbeing, and things that only look like it ---------------------------
_NOT_WELLBEING = [
    ("how are the sales numbers looking", GENERAL_CHAT),
    ("how is the build going", GENERAL_CHAT),
    ("are you able to open safari", GENERAL_CHAT),
]

# --- Greeting, and things that only look like it ----------------------------
_NOT_GREETING = [
    ("say hello to Priya for me", GENERAL_CHAT),
    ("hello world program in rust", GENERAL_CHAT),
    ("hey can you open the calendar", GENERAL_CHAT),
]

ROWS = (
    _ORDERING
    + _COMMAND_BEHIND_POLITENESS
    + _FAREWELL_WORDS_NOT_FAREWELLS
    + _REAL_FAREWELLS
    + _HELP_IS_NOT_CAPABILITIES
    + _REAL_CAPABILITIES
    + _GENERAL
    + _IDENTITY
    + _NOT_IDENTITY
    + _NOT_WELLBEING
    + _NOT_GREETING
)

# The four cases classifier_test.go asserts by exact string. These must be
# right or the Go test fails, so eval.py reports them separately.
MUST_PASS = [
    ("hey how you doing", WELLBEING),
    ("hey", GREETING),
    ("ok bye", FAREWELL),
    ("ok got it", ACKNOWLEDGEMENT),
    ("thanks, now open Safari", GENERAL_CHAT),
    ("cool, launch chrome", GENERAL_CHAT),
    ("take care of the folder first", GENERAL_CHAT),
    ("how do you say goodbye in French", GENERAL_CHAT),
    ("bye", FAREWELL),
    ("see ya", FAREWELL),
    ("ok bye then", FAREWELL),
    ("take care", FAREWELL),
    ("help me with this error message", GENERAL_CHAT),
    ("what is the capital of Australia?", GENERAL_CHAT),
    ("summarise this document", GENERAL_CHAT),
    ("", GENERAL_CHAT),
]
