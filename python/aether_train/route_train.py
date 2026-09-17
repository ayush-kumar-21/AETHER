"""Trains the automation/conversation router and exports it for Go.

Same shape as train.py, and deliberately so: the featuriser is shared, the
export format is shared, and the Go forward pass that reads the result is the
same code. What differs is the decision — two classes instead of seven, and
a far more costly one to get wrong. A misrouted intent picks a slightly odd
conversational prompt; a misrouted route hides the command bar and starts
moving the pointer, or answers a chore with a sentence.

# Why this exists at all

The decision used to be a live call to the 3B chat model, behind a stage-1
regex. Measured on route_test.py — 117 messages written before this training
data and excluded from it by key — that pipeline scored 74.4% at ~270ms per
message, and the chat model alone 65.0% at 316ms. This scores 94.9% at 13µs,
with no server running.

# What the first attempt got wrong

It scored 100% on its evaluation set and 73.2% on phrasings it had never
seen. The data was generated from about a hundred templates with one verb per
action, so "open {app}" taught the word "open" and nothing else: "boot up
docker", "fire up spotify" and "whack the brightness down" had no support at
all, and three rounds of iterating against the same held-out set measured
only how well the templates had been fitted.

What fixed it was diversity rather than more rows of the same shape — verbs
crossed with objects crossed with politeness frames — and a set/discipline
split that makes the self-deception harder: route_gold.py is dev and may be
iterated against, route_test.py is scored once. tests/test_route.py asserts
neither reaches training, because the slot lists generate ordinary English
and did in fact reproduce a test row verbatim.

# The binary collapse

sklearn returns a single (1, DIM) coefficient row for a two-class fit, while
the Go classifier expects one row per label and takes an argmax. Rather than
write a second forward pass in Go — a sigmoid path that would then need its
own parity fixture and could drift from the first — the single row is
expanded here into the two-row form that means the same thing:

    logit(conversation) = 0
    logit(automation)   = w·x + b

Argmax over those two is identical to sigmoid(w·x + b) > 0.5, and Go reads it
with the code it already has.
"""

from __future__ import annotations

import json
import os

import numpy as np
from scipy.sparse import csr_matrix
from sklearn.linear_model import LogisticRegression

from .features import DIM, featurise
from .route_generate import build
from .route_gold import AUTOMATION, CONVERSATION, EXAMPLES as GOLD

# Mirrors train.py. Lower C would underfit a set this small; higher mostly
# memorises the templates.
C = 4.0
MAX_ITER = 1000
SEED = 20260917
# Keeping 99.3% of the fitted weight mass rather than 94.2%.
#
# The fit produces 102,547 non-zero buckets; the export keeps the largest by
# magnitude and drops the rest. That is lossy compression, not
# regularisation — C above is what controls overfitting — so a dropped bucket
# is signal the model learned and then threw away. The dropped ones are the
# rare n-grams, which is exactly what a phrasing the templates never covered
# is made of, and generalising to those is the model's entire job.
#
# 80,000 costs about 1.7MB embedded, in line with the 1.3MB seven-way model
# next to it. Not tuned against the evaluation sets: a number chosen by
# measuring one set twice is a number fitted to it.
TOP_K = 80000
PRECISION = 5

# Index order is load-bearing: it is the order Go reads the weight rows in.
LABELS = [CONVERSATION, AUTOMATION]
INDEX = {name: i for i, name in enumerate(LABELS)}

MODEL_PATH = os.path.join(
    os.path.dirname(os.path.dirname(os.path.dirname(os.path.abspath(__file__)))),
    "backend", "classifier", "route_model.json",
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

    print(f"\n=== TRAINED ROUTER, on held-out gold ===")
    print(f"overall : {correct}/{len(GOLD)} = {100 * correct / len(GOLD):.1f}%")
    print(f"hard    : {hard_correct}/{hard} = {100 * hard_correct / hard:.1f}%")
    if wrong:
        print("\nmisrouted:\n" + "\n".join(wrong))
    return 0


if __name__ == "__main__":  # pragma: no cover
    raise SystemExit(_main())
