"""Asserts the committed model.json still clears its gates.

Separate from train.py because CI must never train: a retrain is a deliberate
act that produces a reviewable diff, and a CI job that silently refits would
make the committed weights decorative.
"""

import json
import os
import sys

from . import baseline, evaluate, export, generate, gold

# The floor the model shipped at. Raise it when a retrain beats it; never
# lower it to make a red build green.
MACRO_F1_FLOOR = 0.90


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

    return 0 if ok else 1


if __name__ == "__main__":
    sys.exit(main())
