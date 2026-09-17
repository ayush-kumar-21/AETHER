"""Trains the atomicity decision and exports it for Go.

Same machinery as route_train.py — shared featuriser, shared export format,
shared Go forward pass. The decision is different: not "is this a chore or a
conversation" but "is this chore one action, or does it still need breaking
down".

# Why this exists

backend/planner/planner.go decomposes in one flat pass: splitSubtasks, then
parseSingle per piece, and whatever it cannot parse becomes an interactive
goal handed to the vision loop. There is no second pass — a sub-task that is
still three actions wide goes to the screen as one, and the vision loop starts
clicking at a goal instead of executing a step.

worker/automation.go rates that with rateComplexity, which counts steps and
checks whether the model claimed "done". A count is not a judgement about
whether a step is executable.

This model is that judgement, and it is what makes decomposition recursive:
split, ask of each piece, split again the ones that are not yet atomic, until
every leaf is one dispatch action.

# The binary collapse

sklearn returns a single (1, DIM) coefficient row for a two-class fit; Go
reads one row per label and takes an argmax. The single row is expanded into
the equivalent two-row form so Go needs no second code path:

    logit(atomic)    = 0
    logit(composite) = w·x + b
"""
from __future__ import annotations

import json
import os

import numpy as np
from scipy.sparse import csr_matrix
from sklearn.linear_model import LogisticRegression

from .features import DIM, featurise
from .atom_generate import build
from .atom_gold import EXAMPLES as GOLD
from .atom_test import ATOMIC, COMPOSITE

# Mirrors train.py. Lower C would underfit a set this small; higher mostly
# memorises the templates.
C = 4.0
MAX_ITER = 1000
SEED = 20260917
# This set is a tenth the router's size, so the fit is far smaller; 40000
# keeps effectively all of it. Revisit alongside the mass measurement in
# route_train.py if the data grows.
TOP_K = 40000
PRECISION = 5

# Index order is load-bearing: it is the order Go reads the weight rows in.
LABELS = [ATOMIC, COMPOSITE]
INDEX = {name: i for i, name in enumerate(LABELS)}

MODEL_PATH = os.path.join(
    os.path.dirname(os.path.dirname(os.path.dirname(os.path.abspath(__file__)))),
    "backend", "classifier", "atom_model.json",
)


def matrix(rows: list[tuple[str, str]]) -> tuple[csr_matrix, np.ndarray]:
    indptr = [0]
    indices: list[int] = []
    data: list[float] = []
    labels: list[int] = []

    for text, label in rows:
        idx, val = featurise(text)
        indices.extend(idx)
        data.extend(val)
        indptr.append(len(indices))
        labels.append(INDEX[label])

    X = csr_matrix(
        (np.asarray(data, dtype=np.float64),
         np.asarray(indices, dtype=np.int32),
         np.asarray(indptr, dtype=np.int32)),
        shape=(len(rows), DIM),
    )
    return X, np.asarray(labels, dtype=np.int32)


def fit(X: csr_matrix, y: np.ndarray) -> LogisticRegression:
    clf = LogisticRegression(C=C, max_iter=MAX_ITER, solver="lbfgs",
                             random_state=SEED)
    clf.fit(X, y)
    if clf.coef_.shape[0] != 1:
        raise ValueError(
            f"expected the binary single-row fit, got {clf.coef_.shape[0]} rows"
        )
    return clf


def two_row_form(clf: LogisticRegression) -> tuple[np.ndarray, np.ndarray]:
    """The (1, DIM) binary fit as the (2, DIM) argmax form Go reads."""
    weights = np.vstack([np.zeros_like(clf.coef_[0]), clf.coef_[0]])
    bias = np.asarray([0.0, float(clf.intercept_[0])])
    return weights, bias


def dump(clf: LogisticRegression, path: str = MODEL_PATH, top_k: int = TOP_K) -> dict:
    weights, bias = two_row_form(clf)

    # Keep the buckets that argue hardest either way. The zero row contributes
    # nothing to the ranking, so this is the automation row's magnitude.
    magnitude = np.abs(weights[1])
    kept = np.sort(np.argsort(magnitude)[-top_k:])
    kept = np.asarray([i for i in kept if magnitude[i] > 0], dtype=np.int64)

    model = {
        "version": 1,
        "dim": DIM,
        # No abstention gate. The seven-way classifier abstains to
        # general_chat because a wrong specific intent suppresses automation
        # routing outright; here both classes are live answers and there is
        # no third thing to fall back to.
        "threshold": 0.0,
        "labels": LABELS,
        "bias": [round(float(b), PRECISION) for b in bias],
        "indices": [int(i) for i in kept],
        "weights": [[round(float(v), PRECISION) for v in row]
                    for row in weights[:, kept].T],
    }

    os.makedirs(os.path.dirname(path), exist_ok=True)
    with open(path, "w", encoding="utf-8") as fh:
        json.dump(model, fh, separators=(",", ":"))
        fh.write("\n")
    return {"kept": len(kept), "path": path, "bytes": os.path.getsize(path)}


def classify(model: dict, text: str) -> str:
    """The Go forward pass, in Python, so evaluation scores what ships."""
    table = {idx: model["weights"][i] for i, idx in enumerate(model["indices"])}
    logits = list(model["bias"])
    idx, val = featurise(text)
    for i, v in zip(idx, val):
        row = table.get(i)
        if row is None:
            continue
        for k in range(len(logits)):
            logits[k] += row[k] * v
    return model["labels"][max(range(len(logits)), key=logits.__getitem__)]


def _main() -> int:
    rows = build()
    counts = {label: sum(1 for _, l in rows if l == label) for label in LABELS}
    print(f"training rows: {len(rows)} ({counts})")

    X, y = matrix(rows)
    clf = fit(X, y)
    print(f"training accuracy: {float((clf.predict(X) == y).mean()):.4f}")

    summary = dump(clf)
    print(f"exported {summary['kept']} buckets, {summary['bytes']} bytes "
          f"→ {os.path.relpath(summary['path'])}")

    with open(summary["path"], encoding="utf-8") as fh:
        model = json.load(fh)

    correct = hard = hard_correct = 0
    wrong: list[str] = []
    for text, label, is_hard in GOLD:
        got = classify(model, text)
        if is_hard:
            hard += 1
        if got == label:
            correct += 1
            if is_hard:
                hard_correct += 1
        else:
            wrong.append(f"  {text:52} want {label:12} got {got}")

    print(f"\n=== TRAINED ATOMICITY MODEL, on dev ===")
    print(f"overall : {correct}/{len(GOLD)} = {100 * correct / len(GOLD):.1f}%")
    print(f"hard    : {hard_correct}/{hard} = {100 * hard_correct / hard:.1f}%")
    if wrong:
        print("\nmisrouted:\n" + "\n".join(wrong))
    return 0


if __name__ == "__main__":  # pragma: no cover
    raise SystemExit(_main())
