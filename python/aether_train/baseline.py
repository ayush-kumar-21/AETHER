"""The current regex classifier, ported verbatim from
backend/classifier/classifier.go as of commit 7fa7b68.

It exists to be beaten. evaluate.py scores it on the same gold and validation
sets as the model and prints both, because shipping a trained model that is
merely *different* from what it replaces is the outcome worth guarding
against. The patterns are copied character for character; do not tidy them.
"""

import re

from .labels import (
    ACKNOWLEDGEMENT,
    CAPABILITIES,
    FAREWELL,
    GENERAL_CHAT,
    GREETING,
    IDENTITY,
    WELLBEING,
)

RULES = [
    (WELLBEING, re.compile(
        r"(?i)\b(how are you|how('?re| are) (you|u)|you (ok|okay|good|alright)|"
        r"(doing|feeling) (good|well|fine|ok|okay|great|alright)|"
        r"how('?s| is) (it going|life|things|everything)|are you (ok|okay|good|alright)|"
        r"how you doing|how('?s| is) (your day|things going)|you doing (good|ok|well|alright|fine)|"
        r"(hey|hi|hello)[,\s]+(how|doing|you (good|ok|doing)|how are you))\b")),
    (CAPABILITIES, re.compile(
        r"(?i)\b(what can you do|what (are|r) (you|ur|your) (capabilities|abilities|features)|"
        r"what (kind|type|sorts?) of (questions?|things?|tasks?)|"
        r"how can you help|what do you (know|support))\b")),
    (IDENTITY, re.compile(
        r"(?i)\b(what(?:\s+(?:is|are)|'?s)\s+(?:your|ur)\s+name|"
        r"who are you|who (r|are) u|tell me (about yourself|your name)|"
        r"introduce yourself|say your name|your name (is|please))\b")),
    (FAREWELL, re.compile(
        r"(?i)^\s*(?:ok(?:ay)?|alright|well|thanks?|thank\s+you)?[,\s]*"
        r"(?:bye+|goodbye|good\s+bye|see\s+(?:you|ya|u)|take\s+care|ttyl|cya|farewell)"
        r"[,\s]*(?:aether|then|now|for\s+now|later|soon|guys)?[\s!.]*$")),
    (ACKNOWLEDGEMENT, re.compile(
        r"(?i)^\s*(thanks?|thank\s+you|thx|ty|"
        r"ok(ay)?(\s+got\s+it)?|got\s+it|cool|nice\s*(one)?|great|"
        r"awesome|perfect|alright|sounds\s+(good|great)|sure|"
        r"yep|yup|nope|np|no\s+problem|cheers|appreciate\s+(it|that))"
        r"(?:\s+(?:so|very|much|a|lot|bunch|ton|again|man|mate|dude|buddy|"
        r"for|that|it|this|your|help|everything|thanks?|cool|nice|great|"
        r"perfect|awesome))*"
        r"\s*[.!]*\s*$")),
    (GREETING, re.compile(
        r"(?i)^\s*("
        r"he+y+[!,\s]*|"
        r"h+i+[!,\s]*|"
        r"he+llo+[!,\s]*|"
        r"yo+[!,\s]*|"
        r"w[ah]+[t\s']*s+[\s]*up[!,\s]*|"
        r"s+u+p+[!,\s]*|"
        r"howdy[!,\s]*|hiya[!,\s]*|greetings[!,\s]*"
        r")(aether|there|buddy|friend|bot|assistant)?[!.\s]*$")),
]


def classify(text: str) -> str:
    for intent, pattern in RULES:
        if pattern.search(text):
            return intent
    return GENERAL_CHAT
