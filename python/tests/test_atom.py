"""Data guards for the atomicity decision.

Same properties as tests/test_route.py, for the same reasons: a leak inflates
every number quietly, and a frame that wraps only one class becomes a cue for
that class instead of the thing the class is about.
"""

from aether_train import atom_generate as ag
from aether_train import generate as gen
from aether_train.atom_gold import EXAMPLES as DEV
from aether_train.atom_test import ATOMIC, COMPOSITE
from aether_train.atom_test import EXAMPLES as TEST

LABELS = {ATOMIC, COMPOSITE}


def _keys(rows):
    return {gen._gold_key(text) for text in rows}


def test_every_row_has_a_known_label():
    for text, label in ag.build():
        assert label in LABELS, (text, label)


def test_generation_is_deterministic_under_a_fixed_seed():
    assert ag.build(seed=7) == ag.build(seed=7)


def test_no_row_leaves_a_slot_unfilled():
    leaked = [t for t, _ in ag.build() if "{" in t or "}" in t]
    assert not leaked, leaked[:10]


def test_the_dev_set_never_reaches_training():
    leaked = _keys(t for t, _ in ag.build()) & _keys(t for t, _, _ in DEV)
    assert not leaked, sorted(leaked)[:20]


def test_the_sealed_test_set_never_reaches_training():
    leaked = _keys(t for t, _ in ag.build()) & _keys(t for t, _ in TEST)
    assert not leaked, sorted(leaked)[:20]


def test_dev_and_test_do_not_overlap():
    overlap = _keys(t for t, _, _ in DEV) & _keys(t for t, _ in TEST)
    assert not overlap, sorted(overlap)


def test_neither_class_starves():
    counts = {label: 0 for label in LABELS}
    for _, label in ag.build():
        counts[label] += 1
    assert min(counts.values()) >= 1500, counts
    assert max(counts.values()) / min(counts.values()) <= 1.5, counts


def test_politeness_frames_appear_on_both_sides():
    rows = ag.build()
    for frame in ("can you ", "please "):
        for label in LABELS:
            assert any(t.startswith(frame) for t, l in rows if l == label), (frame, label)


def test_both_sides_share_their_verbs():
    """The verb must not decide; the object must.

    If "delete" only ever appeared on the composite side the model would
    learn the verb, and "delete that file" — the clearest atomic step there
    is — would recurse forever.
    """
    rows = ag.build()
    for verb in ("delete", "open", "move", "rename", "email", "print", "find"):
        for label in LABELS:
            assert any(verb in t for t, l in rows if l == label), (verb, label)
