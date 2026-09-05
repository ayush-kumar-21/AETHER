"""Emits the featuriser agreement fixture the Go test asserts against.

The cases are chosen to be hostile: the failure this guards is a one-bucket
disagreement between two implementations of the same spec, which does not
crash — it quietly returns wrong answers.
"""

import json
import os

from . import features

CASES = [
    "",
    " ",
    "\t\n\r ",
    "a",
    "ab",
    "hey",
    "HEY",
    "HeY!",
    "heyyyyyyyy",
    "hey how you doing",
    "  hey   how\tyou\ndoing  ",
    "thanks, now open Safari",
    "ok bye",
    "ok got it",
    "take care of the folder first",
    "how do you say goodbye in French",
    "help me with this error message",
    "what is the capital of Australia?",
    "who are you",
    "what's your name",
    "É",
    "CAFÉ",
    "café",
    "\u00e9cole",  # precomposed: U+00E9 LATIN SMALL LETTER E WITH ACUTE
    "e\u0301cole",  # decomposed: "e" + U+0301 COMBINING ACUTE ACCENT
    "🙂",
    "🙂🙂 hey 🙂",
    "日本語のテスト",
    "mixed ASCII と日本語 text",
    "\x00\x01\x02",
    "line1\nline2\nline3",
    "!@#$%^&*()",
    "x" * 5000,
    "the quick brown fox jumps over the lazy dog " * 20,
]


def write(path: str) -> None:
    cases = []
    for text in CASES:
        idx, val = features.featurise(text)
        cases.append({"text": text, "indices": idx, "values": val})
    payload = {"dim": features.DIM, "cases": cases}
    os.makedirs(os.path.dirname(path), exist_ok=True)
    with open(path, "w", encoding="utf-8") as fh:
        json.dump(payload, fh, ensure_ascii=False, indent=1, sort_keys=True)
        fh.write("\n")


if __name__ == "__main__":
    here = os.path.dirname(os.path.dirname(os.path.abspath(__file__)))
    write(os.path.join(here, "..", "backend", "classifier", "testdata", "parity.json"))
