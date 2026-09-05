from aether_train import baseline, evaluate as ev, gold
from aether_train.labels import (
    ACKNOWLEDGEMENT, CAPABILITIES, FAREWELL, GENERAL_CHAT, GREETING, WELLBEING,
)


def test_the_baseline_reproduces_the_go_tests():
    # If this fails the port is wrong, and every comparison against it lies.
    assert baseline.classify("hey how you doing") == WELLBEING
    assert baseline.classify("hey") == GREETING
    assert baseline.classify("ok bye") == FAREWELL
    assert baseline.classify("ok got it") == ACKNOWLEDGEMENT
    assert baseline.classify("thanks, now open Safari") != ACKNOWLEDGEMENT
    assert baseline.classify("take care of the folder first") != FAREWELL
    assert baseline.classify("help me with this error message") != CAPABILITIES
    assert baseline.classify("") == GENERAL_CHAT


def test_report_counts_what_it_says_it_counts():
    rows = [("hey", GREETING), ("bye", FAREWELL)]
    r = ev.report_fn(baseline.classify, rows, "baseline")
    assert r["n"] == 2
    assert 0.0 <= r["accuracy"] <= 1.0
    assert 0.0 <= r["macro_f1"] <= 1.0
    assert set(r["per_class"]) <= set(ev.INTENTS)


def test_calibrate_returns_a_probability():
    t = ev.calibrate_fn(lambda text: (GENERAL_CHAT, 0.9), gold.ROWS, floor=0.0)
    assert 0.0 <= t <= 1.0
