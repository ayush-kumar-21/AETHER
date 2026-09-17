"""Asserts the committed model.json still clears its gates.

Separate from train.py because CI must never train: a retrain is a deliberate
act that produces a reviewable diff, and a CI job that silently refits would
make the committed weights decorative.
"""

import json
import os
import sys

from . import baseline, evaluate, export, generate, gold
from . import atom_gold, atom_test, atom_train
from . import route_gold, route_test, route_train

# The floor the model shipped at. Raise it when a retrain beats it; never
# lower it to make a red build green.
MACRO_F1_FLOOR = 0.90

# The router's floors, below what it shipped at (100.0% dev, 94.9% on the
# 117-row sealed test) by enough to absorb a retrain's noise and not enough to
# hide a regression. Same rule as above: raise them when a retrain beats them.
ROUTE_DEV_FLOOR = 0.97
ROUTE_TEST_FLOOR = 0.90

# What the router replaced, measured on the same sealed 117 rows: the stage-1
# regexes with a llama3.2:3b call behind them, 74.4% at ~270ms per message
# (the chat model alone managed 65.0%). Recorded rather than re-measured
# because CI has no model server, and the point of the floor is that the
# trained router must not quietly fall back below the thing it was allowed to
# delete.
ROUTE_PIPELINE_BASELINE = 0.744

# The atomicity model's floors, below what it shipped at (100.0% dev, 95.9%
# on the 74-row sealed test). There is no baseline to beat here: nothing did
# this job before, so the comparison is against the floor alone.
ATOM_DEV_FLOOR = 0.95
ATOM_TEST_FLOOR = 0.90


def check_router() -> bool:
    """Gates on the committed route_model.json. Trains nothing."""
    with open(route_train.MODEL_PATH, encoding="utf-8") as fh:
        model = json.load(fh)

    ok = True
    for name, rows, floor in (
        ("dev", [(t, l) for t, l, _ in route_gold.EXAMPLES], ROUTE_DEV_FLOOR),
        ("sealed test", list(route_test.EXAMPLES), ROUTE_TEST_FLOOR),
    ):
        correct = sum(route_train.classify(model, t) == l for t, l in rows)
        score = correct / len(rows)
        if score < floor:
            ok = False
            print(f"FAIL  router {name} {score:.3f} < floor {floor}")
        else:
            print(f"pass  router {name} {score:.3f} >= floor {floor} "
                  f"({correct}/{len(rows)})")
        if name == "sealed test" and score < ROUTE_PIPELINE_BASELINE:
            ok = False
            print(f"FAIL  router {score:.3f} loses to the pipeline it replaced "
                  f"{ROUTE_PIPELINE_BASELINE}")
    return ok


def check_atomicity() -> bool:
    """Gates on the committed atom_model.json. Trains nothing."""
    with open(atom_train.MODEL_PATH, encoding="utf-8") as fh:
        model = json.load(fh)

    ok = True
    for name, rows, floor in (
        ("dev", [(t, l) for t, l, _ in atom_gold.EXAMPLES], ATOM_DEV_FLOOR),
        ("sealed test", list(atom_test.EXAMPLES), ATOM_TEST_FLOOR),
    ):
        correct = sum(atom_train.classify(model, t) == l for t, l in rows)
        score = correct / len(rows)
        if score < floor:
            ok = False
            print(f"FAIL  atomicity {name} {score:.3f} < floor {floor}")
        else:
            print(f"pass  atomicity {name} {score:.3f} >= floor {floor} "
                  f"({correct}/{len(rows)})")
    return ok


def main() -> int:
    with open(export.MODEL_PATH, encoding="utf-8") as fh:
        model = json.load(fh)

    gold_rows = generate.read_csv(os.path.join(generate.DATA_DIR, "gold.csv"))
    table = export.build_table(model)

    def classify(text: str) -> str:
        return export.classify(model, text, table)

    model_gold = evaluate.report_fn(classify, gold_rows, "model / GOLD")
    regex_gold = evaluate.report_fn(baseline.classify, gold_rows, "regex / GOLD")
    evaluate.print_report(model_gold)

    ok = True

    failed = [(t, w) for t, w in gold.MUST_PASS if classify(t) != w]
    if failed:
        ok = False
        print(f"\nFAIL  {len(failed)} classifier_test.go cases miss:")
        for text, want in failed:
            print(f"      {text!r} want {want} got {classify(text)}")
    else:
        print(f"\npass  all {len(gold.MUST_PASS)} classifier_test.go cases")

    if model_gold["macro_f1"] < MACRO_F1_FLOOR:
        ok = False
        print(f"FAIL  gold macro-F1 {model_gold['macro_f1']:.4f} < "
              f"floor {MACRO_F1_FLOOR}")
    else:
        print(f"pass  gold macro-F1 {model_gold['macro_f1']:.4f} >= "
              f"floor {MACRO_F1_FLOOR}")

    if model_gold["macro_f1"] < regex_gold["macro_f1"]:
        ok = False
        print(f"FAIL  model {model_gold['macro_f1']:.4f} loses to the regexes "
              f"{regex_gold['macro_f1']:.4f}")
    else:
        print(f"pass  model {model_gold['macro_f1']:.4f} beats the regexes "
              f"{regex_gold['macro_f1']:.4f}")

    if not check_router():
        ok = False

    if not check_atomicity():
        ok = False

    return 0 if ok else 1


if __name__ == "__main__":
    sys.exit(main())
