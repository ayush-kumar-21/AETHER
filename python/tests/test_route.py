"""Guards on the router's data, not on the model's score.

The first router scored 100% on its evaluation set and 73.2% on phrasings it
had never seen. Two things caused that, and both are properties of the data
rather than of the fit, so both are asserted here:

  - evaluation rows leaking into training. The slot lists generate ordinary
    English, and "desk" crossed with "is an absolute state" reproduced a test
    row exactly. A leak inflates every number quietly and forever.
  - wrappers that only ever frame one class. If "can you ..." only wrapped
    automation rows, the model learns the frame instead of the request, which
    is the same failure in a different coat.
"""

import re

from aether_train import generate as gen
from aether_train import route_generate as rg
from aether_train.route_gold import AUTOMATION, CONVERSATION
from aether_train.route_gold import EXAMPLES as DEV
from aether_train.route_test import EXAMPLES as TEST

LABELS = {AUTOMATION, CONVERSATION}


def _keys(rows):
    return {gen._gold_key(text) for text in rows}


def test_every_row_has_a_known_label():
    for text, label in rg.build():
        assert label in LABELS, (text, label)


def test_generation_is_deterministic_under_a_fixed_seed():
    assert rg.build(seed=7) == rg.build(seed=7)


def test_the_dev_set_never_reaches_training():
    train = _keys(t for t, _ in rg.build())
    leaked = train & _keys(t for t, _, _ in DEV)
    assert not leaked, sorted(leaked)[:20]


def test_the_sealed_test_set_never_reaches_training():
    # The one that actually fired: LIFE_CONTAINERS "desk" and
    # CONTAINER_STATES "is an absolute state" generate a test row verbatim.
    train = _keys(t for t, _ in rg.build())
    leaked = train & _keys(t for t, _ in TEST)
    assert not leaked, sorted(leaked)[:20]


def test_dev_and_test_do_not_overlap():
    overlap = _keys(t for t, _, _ in DEV) & _keys(t for t, _ in TEST)
    assert not overlap, sorted(overlap)


def test_no_row_leaves_a_slot_unfilled():
    """A template slot that was never registered in SLOTS stays literal.

    CLAIMS and CLAIM_NPS were written, used by nine templates, and never
    added to the SLOTS dict — so 303 rows trained on the string "{claim}"
    and the hedged-disagreement category silently did not exist. The dev set
    still passed, because it passed for a different reason.
    """
    leaked = [t for t, _ in rg.build() if "{" in t or "}" in t]
    assert not leaked, leaked[:10]


def test_neither_class_starves():
    counts = {label: 0 for label in LABELS}
    for _, label in rg.build():
        counts[label] += 1
    thin, fat = min(counts.values()), max(counts.values())
    assert thin >= 5000, counts
    # A linear model reads a skewed prior straight off the intercept, and a
    # skew here shows up as short or unfamiliar input defaulting to the
    # larger class.
    assert fat / thin <= 1.5, counts


def test_politeness_frames_appear_on_both_sides():
    rows = rg.build()
    for frame in ("can you ", "please ", "i need to "):
        for label in LABELS:
            assert any(t.startswith(frame) for t, l in rows if l == label), (frame, label)


def test_short_forms_are_trained_on_both_sides():
    # Without these, worker/routing.go needs a word-count gate to keep "ugh"
    # out of the router — and that gate also refuses "open chrome".
    rows = rg.build()
    for label in LABELS:
        assert any(len(t.split()) <= 2 for t, l in rows if l == label), label


def test_the_sealed_test_set_contains_unseen_vocabulary():
    """The inverse of the intent set's guard, and deliberately so.

    tests/test_generate.py asserts every gold word appears in training,
    because those gold rows are near-template and a missing word means the
    exclusion key silently deleted its only occurrence.

    This set is the opposite kind of object. It was written independently to
    measure generalisation to phrasings the templates never had, so unseen
    words are the point: the model reaches 91.7% on it through char n-grams
    and shared structure, not through having memorised the words. If this
    ever goes to zero, someone has padded the training data with the test
    set's vocabulary, and the score stops meaning anything.
    """
    train_words = set()
    for text, _ in rg.build():
        train_words.update(re.findall(r"[a-z']+", text.lower()))

    test_words = set()
    for text, _ in TEST:
        test_words.update(re.findall(r"[a-z']+", text.lower()))

    unseen = test_words - train_words
    assert len(unseen) >= 10, sorted(test_words)
