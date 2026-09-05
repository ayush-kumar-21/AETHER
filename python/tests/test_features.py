import math

from aether_train import features as f
from aether_train.labels import INTENTS


def test_intents_are_the_seven_in_iota_order():
    assert INTENTS == [
        "general_chat",
        "wellbeing",
        "capabilities",
        "identity",
        "acknowledgement",
        "farewell",
        "greeting",
    ]


def test_fnv1a32_matches_the_published_vectors():
    # Reference values for FNV-1a 32-bit; Go's hash/fnv.New32a produces these.
    assert f.fnv1a32(b"") == 0x811C9DC5
    assert f.fnv1a32(b"a") == 0xE40C292C
    assert f.fnv1a32(b"foobar") == 0xBF9CF968


def test_normalise_lowercases_ascii_only():
    # A-Z fold; non-ASCII passes through untouched so Go and Python agree.
    assert f.normalise("HeLLo") == "hello"
    assert f.normalise("É") == "É"
    assert f.normalise("CAFÉ") == "cafÉ"


def test_normalise_collapses_whitespace_runs_and_strips():
    assert f.normalise("  hey   there\t\nyou  ") == "hey there you"


def test_normalise_of_blank_is_empty():
    assert f.normalise("") == ""
    assert f.normalise("   \t\n ") == ""


def test_featurise_of_blank_is_empty():
    assert f.featurise("") == ([], [])
    assert f.featurise("   ") == ([], [])


def test_featurise_indices_are_strictly_ascending():
    idx, _ = f.featurise("hey how you doing")
    assert idx == sorted(idx)
    assert len(idx) == len(set(idx))


def test_featurise_indices_are_in_range():
    idx, _ = f.featurise("what can you do")
    assert all(0 <= i < f.DIM for i in idx)


def test_featurise_is_l2_normalised():
    _, val = f.featurise("thanks, now open Safari")
    assert math.isclose(math.sqrt(sum(v * v for v in val)), 1.0, rel_tol=1e-9)


def test_featurise_is_deterministic_across_calls():
    assert f.featurise("hello there") == f.featurise("hello there")


def test_featurise_is_case_insensitive_for_ascii():
    assert f.featurise("HELLO") == f.featurise("hello")


def test_featurise_survives_hostile_input():
    for s in ["🙂", "école", "heyyyyyyyy", "x" * 10000, "\x00\x01"]:
        idx, val = f.featurise(s)
        assert len(idx) == len(val)
        assert idx == sorted(idx)
