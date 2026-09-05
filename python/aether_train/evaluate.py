"""Scores a model and picks its abstention threshold.

Two things here are not standard practice and are deliberate.

First, macro-F1 is the headline rather than accuracy. general_chat is
oversampled on purpose, so accuracy would be dominated by it and a model that
never predicted "identity" at all would still look fine.

Second, the threshold is not chosen to maximise accuracy. The two error
directions cost different amounts: missing a specific intent costs a slightly
less targeted prompt, while *inventing* one for a desktop chore makes
worthAskingAboutAutomation return false and the user's task is never done. So
the threshold is the smallest value at which general_chat recall matches the
regex baseline's — errors are pushed toward the safe class.
"""

import collections

from .labels import GENERAL_CHAT, INTENTS

__all__ = ["INTENTS", "report_fn", "calibrate_fn", "print_report"]


def report_fn(classify, rows, name: str) -> dict:
    """Score any text -> intent function over (text, intent) pairs."""
    # Each row is classified exactly once: on the validation split this runs
    # a few thousand forward passes and classifying three times (confusion,
    # hits, misses) was three times the wall clock for the same numbers.
    graded = [(text, want, classify(text)) for text, want in rows]
    confusion = collections.Counter((want, got) for _, want, got in graded)

    per_class = {}
    f1s = []
    for intent in INTENTS:
        tp = confusion[(intent, intent)]
        fp = sum(confusion[(w, intent)] for w in INTENTS if w != intent)
        fn = sum(confusion[(intent, g)] for g in INTENTS if g != intent)
        precision = tp / (tp + fp) if tp + fp else 0.0
        recall = tp / (tp + fn) if tp + fn else 0.0
        f1 = 2 * precision * recall / (precision + recall) if precision + recall else 0.0
        support = tp + fn
        if support:
            f1s.append(f1)
        per_class[intent] = {"precision": precision, "recall": recall,
                             "f1": f1, "support": support}

    hits = sum(confusion[(i, i)] for i in INTENTS)
    return {
        "name": name,
        "n": len(rows),
        "accuracy": hits / len(rows) if rows else 0.0,
        "macro_f1": sum(f1s) / len(f1s) if f1s else 0.0,
        "per_class": per_class,
        "confusion": confusion,
        "misses": [(t, w, g) for t, w, g in graded if g != w],
    }


def calibrate_fn(predict, rows, floor: float) -> float:
    """Smallest threshold whose general_chat recall reaches `floor`.

    `predict` returns (label, confidence). Candidates are swept coarsely
    because the surface is flat between real decision boundaries and a finer
    sweep would only overfit the validation split.
    """
    predictions = [(predict(text), want) for text, want in rows]
    best = 0.0
    for step in range(0, 96, 5):
        threshold = step / 100
        tp = fn = 0
        for (label, confidence), want in predictions:
            got = GENERAL_CHAT if confidence < threshold else label
            if want == GENERAL_CHAT:
                if got == GENERAL_CHAT:
                    tp += 1
                else:
                    fn += 1
        recall = tp / (tp + fn) if tp + fn else 1.0
        if recall >= floor:
            best = threshold
            break
        best = threshold
    return best


def print_report(r: dict, show_misses: int = 15) -> None:
    print(f"\n=== {r['name']}  (n={r['n']}) ===")
    print(f"accuracy  {r['accuracy']:.4f}")
    print(f"macro-F1  {r['macro_f1']:.4f}")
    print(f"\n{'intent':<16}{'prec':>8}{'rec':>8}{'f1':>8}{'n':>7}")
    for intent in INTENTS:
        c = r["per_class"][intent]
        print(f"{intent:<16}{c['precision']:>8.3f}{c['recall']:>8.3f}"
              f"{c['f1']:>8.3f}{c['support']:>7}")
    if r["misses"]:
        print(f"\nmisses ({len(r['misses'])}), first {show_misses}:")
        for text, want, got in r["misses"][:show_misses]:
            print(f"  {text!r:<50} want {want:<16} got {got}")
