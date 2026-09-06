"""Fits the classifier and hands it to export.py.

Multinomial logistic regression over the hashed n-grams from features.py. A
small MLP would capture feature interactions a linear model cannot, and a
fine-tuned transformer would beat both — but the Go side has to run this
without a native runtime, and a linear model's forward pass is forty lines of
stdlib. The deciding factor is inspectability: top_features() can answer "why
did it say that" when a regression lands, which is the question you actually
have at 3am.
"""

import numpy as np
from scipy.sparse import csr_matrix
from sklearn.linear_model import LogisticRegression

from .features import DIM, featurise
from .labels import INDEX, INTENTS

# Inverse regularisation strength. Tuned on the validation split; higher fits
# the training set harder, which on generated data mostly means memorising the
# templates.
C = 4.0
MAX_ITER = 1000
SEED = 20260905

# Floor for the calibrated abstention threshold. The calibration sweep in
# _main() can bottom out at 0.0 because the validation split shares
# augmentation siblings with the fit split (see the comment at the call
# site) and so shows the model no genuine out-of-distribution uncertainty.
# 0.65, not 0.50: real short messages ("alright then, ship it", "sounds good
# lets do it") land in a dense confidence band around 0.50-0.60, so a 0.50
# gate catches almost none of them — it sits exactly where ordinary retrain
# drift flips live routing behaviour. 0.65 clears that band while a sweep
# from 0.50 to 0.70 held gold macro-F1 at 1.0000 and all MUST_PASS cases
# passing throughout, so the margin is free by the project's own gates.
# Revisit once the model is calibrated against real logged traffic instead of
# generated + augmented data.
MIN_THRESHOLD = 0.65


def matrix(rows: list[tuple[str, str]]) -> tuple[csr_matrix, np.ndarray]:
    """(text, intent) pairs to a CSR matrix and a label vector."""
    indptr = [0]
    indices: list[int] = []
    data: list[float] = []
    labels: list[int] = []

    for text, intent in rows:
        idx, val = featurise(text)
        indices.extend(idx)
        data.extend(val)
        indptr.append(len(indices))
        labels.append(INDEX[intent])

    X = csr_matrix(
        (np.asarray(data, dtype=np.float64),
         np.asarray(indices, dtype=np.int32),
         np.asarray(indptr, dtype=np.int32)),
        shape=(len(rows), DIM),
    )
    return X, np.asarray(labels, dtype=np.int32)


def fit(X: csr_matrix, y: np.ndarray) -> LogisticRegression:
    clf = LogisticRegression(
        C=C,
        max_iter=MAX_ITER,
        solver="lbfgs",
        random_state=SEED,
        # The classes are deliberately imbalanced toward general_chat and the
        # error costs are asymmetric in the same direction, so the imbalance
        # is signal. Do not pass class_weight="balanced" — it argues against
        # the safe fallback this router depends on.
    )
    clf.fit(X, y)

    # LogisticRegression collapses to a single (1, DIM) row when only two
    # classes are present. Every caller assumes one row per intent.
    if clf.coef_.shape[0] != len(INTENTS):
        raise ValueError(
            f"fit produced {clf.coef_.shape[0]} weight rows, expected "
            f"{len(INTENTS)} — the training set is missing an intent"
        )
    return clf


def accuracy(clf: LogisticRegression, X: csr_matrix, y: np.ndarray) -> float:
    return float((clf.predict(X) == y).mean())


def top_features(clf: LogisticRegression, intent: str, n: int = 20) -> list[int]:
    """The n bucket indices arguing hardest for an intent.

    Hashing is one-way, so these are buckets rather than n-grams. To name
    one, hash the candidate string and look for its index here.
    """
    row = clf.coef_[INDEX[intent]]
    return np.argsort(row)[-n:][::-1].tolist()


def _main() -> int:
    import json
    import os
    import tempfile

    from . import baseline, evaluate, export, generate, gold
    from .labels import GENERAL_CHAT

    train_rows = generate.read_csv(os.path.join(generate.DATA_DIR, "train.csv"))
    gold_rows = generate.read_csv(os.path.join(generate.DATA_DIR, "gold.csv"))

    # Deterministic split: every 8th row is validation. A shuffled split would
    # move the calibrated threshold between runs for no reason.
    val_rows = train_rows[::8]
    fit_rows = [r for i, r in enumerate(train_rows) if i % 8]
    print(f"fit {len(fit_rows)}  val {len(val_rows)}  gold {len(gold_rows)}")

    X, y = matrix(fit_rows)
    clf = fit(X, y)

    Xv, yv = matrix(val_rows)
    print(f"raw argmax accuracy: train {accuracy(clf, X, y):.4f}  "
          f"val {accuracy(clf, Xv, yv):.4f}")

    # Export once with no abstention so calibration reads the shipping code
    # path, then again with the chosen threshold. The scratch file goes to a
    # temp dir, not data/ — a crash between write and delete would otherwise
    # leave a stray untracked file in a committed directory.
    with tempfile.TemporaryDirectory() as tmpdir:
        tmp = os.path.join(tmpdir, "uncalibrated.json")
        export.dump(clf, threshold=0.0, path=tmp)
        with open(tmp, encoding="utf-8") as fh:
            model = json.load(fh)

    table = export.build_table(model)

    base_val = evaluate.report_fn(baseline.classify, val_rows, "regex / val")
    floor = base_val["per_class"][GENERAL_CHAT]["recall"]

    calibrated = evaluate.calibrate_fn(
        lambda t: export.predict_one(model, t, table), val_rows, floor=floor)
    # val_rows is sliced from train_rows *after* augmentation, so most rows
    # have a near-duplicate augmented sibling (_repeat_letters/_typo) sitting
    # in fit_rows. That makes val_rows a memorisation check, not an
    # out-of-distribution one — it can never show the model an input it's
    # genuinely unsure about, so calibrate_fn's sweep against it can bottom
    # out at 0.0 (regex general_chat recall on val is 1.0, and so is the
    # model's, at threshold 0). A threshold of 0.0 makes the abstention gate
    # inert: the model always takes the argmax and never falls back to
    # general_chat, defeating the reason the gate exists (see module intro /
    # task brief: inventing a specific intent for a desktop chore is far more
    # costly than a missed one, because worthAskingAboutAutomation only routes
    # on non-general_chat intents). MIN_THRESHOLD is a floor to compensate:
    # 0.50 means the winning intent's probability must beat everything else
    # combined, not just edge out the runner-up. It's a proxy for the
    # uncertainty this val split structurally cannot show us. Revisit this
    # floor (and ideally the split itself) once training on real logged
    # traffic gives us genuine out-of-distribution validation data.
    threshold = max(MIN_THRESHOLD, calibrated)
    print(f"\ncalibrated threshold {threshold:.2f} "
          f"(regex general_chat recall on val: {floor:.4f})")

    summary = export.dump(clf, threshold=threshold)
    print(f"wrote {summary['path']}  {summary['kept']} buckets  "
          f"{summary['bytes']} bytes ({summary['bytes'] / 1e6:.2f} MB)")

    with open(summary["path"], encoding="utf-8") as fh:
        shipped = json.load(fh)
    shipped_table = export.build_table(shipped)

    def model_classify(text: str) -> str:
        return export.classify(shipped, text, shipped_table)

    reports = [
        base_val,
        evaluate.report_fn(model_classify, val_rows, "model / val"),
        evaluate.report_fn(baseline.classify, gold_rows, "regex / GOLD"),
        evaluate.report_fn(model_classify, gold_rows, "model / GOLD"),
    ]
    for r in reports:
        evaluate.print_report(r)

    regex_gold, model_gold = reports[2], reports[3]

    print("\n=== gates ===")
    ok = True

    failed = [(t, w) for t, w in gold.MUST_PASS if model_classify(t) != w]
    if failed:
        ok = False
        print(f"FAIL  {len(failed)} of the classifier_test.go cases miss:")
        for text, want in failed:
            print(f"      {text!r} want {want} got {model_classify(text)}")
    else:
        print(f"pass  all {len(gold.MUST_PASS)} classifier_test.go cases")

    if model_gold["macro_f1"] < regex_gold["macro_f1"]:
        ok = False
        print(f"FAIL  gold macro-F1 {model_gold['macro_f1']:.4f} < "
              f"regex {regex_gold['macro_f1']:.4f}")
    else:
        print(f"pass  gold macro-F1 {model_gold['macro_f1']:.4f} >= "
              f"regex {regex_gold['macro_f1']:.4f}")

    if not ok:
        print("\nmodel.json was written but does not pass the gates — "
              "fix the data and retrain before committing it.")
        return 1
    return 0


if __name__ == "__main__":
    raise SystemExit(_main())
