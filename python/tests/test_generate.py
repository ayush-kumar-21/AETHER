import re

from aether_train import generate, gold
from aether_train.features import normalise
from aether_train.labels import GENERAL_CHAT, INTENTS


def test_every_row_has_a_known_label():
    for text, intent in generate.build():
        assert intent in INTENTS, (text, intent)


def test_generation_is_deterministic_under_a_fixed_seed():
    assert generate.build(seed=7) == generate.build(seed=7)


def test_a_different_seed_gives_a_different_set():
    assert generate.build(seed=7) != generate.build(seed=8)


def test_the_set_is_big_enough_to_train_on():
    assert len(generate.build()) >= 8000


def test_every_intent_is_represented():
    seen = {intent for _, intent in generate.build()}
    assert seen == set(INTENTS)


def test_general_chat_is_the_largest_class():
    # It is the fallback and the safe direction for errors; the training
    # distribution says so too.
    rows = generate.build()
    counts = {i: 0 for i in INTENTS}
    for _, intent in rows:
        counts[intent] += 1
    assert counts[GENERAL_CHAT] == max(counts.values())


def test_no_class_starves():
    # A class can be far smaller than general_chat and still be trainable,
    # but it must not be too thin to learn — this is the floor that would
    # have caught capabilities/identity collapsing to ~30 rows each.
    rows = generate.build()
    counts = {i: 0 for i in INTENTS}
    for _, intent in rows:
        counts[intent] += 1
    assert min(counts.values()) >= 150, counts


def test_training_and_gold_sets_do_not_intersect():
    # Normalised, because "Hey!" and "hey" are the same example to the model.
    train = {normalise(t) for t, _ in generate.build()}
    held = {normalise(t) for t, _ in gold.ROWS}
    assert not (train & held), sorted(train & held)[:20]


def test_every_gold_word_appears_in_training():
    # A gold row that matches a training template verbatim is dropped by the
    # gold-exclusion key, which can silently delete a word's only occurrence
    # in the training set — gold then passes on char n-grams alone rather
    # than on the word actually mattering. "kind" in "what kind of things
    # can you do" was one; this guards the whole class.
    train_words = set()
    for text, _ in generate.build():
        train_words.update(re.findall(r"[a-z']+", text.lower()))

    gold_words = set()
    for text, _ in gold.ROWS:
        gold_words.update(re.findall(r"[a-z']+", text.lower()))

    missing = gold_words - train_words
    assert not missing, sorted(missing)


def test_the_hard_negative_families_are_present():
    rows = generate.build()
    texts = {normalise(t) for t, i in rows if i == GENERAL_CHAT}
    # A command hiding behind politeness must appear as general_chat, or the
    # model never learns the case that loses the user their request.
    assert any(t.startswith("thanks") and "open" in t for t in texts)
    assert any(t.startswith("take care of") for t in texts)
    assert any(t.startswith("help me with") for t in texts)
