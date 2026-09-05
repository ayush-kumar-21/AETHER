"""Writes backend/classifier/model.json.

A dense 7 x 2^18 matrix is 1.8M floats, which is not a file anyone ships or
reviews. The exported table keeps only the TOP_K buckets with the largest
weight of any class; everything else contributes exactly zero, which is what
an unseen n-gram should contribute anyway. test_export.py asserts the pruning
is nearly free rather than assuming it.

Layout is parallel arrays rather than an object keyed by index: JSON object
keys are strings, so the map form would spend a quarter of the file on quotes
and Go would parse the indices out of them for no reason.
"""

import json
import math
import os

import numpy as np

from .features import DIM, featurise
from .labels import GENERAL_CHAT, INTENTS

# Buckets retained in the exported table. This repo's pre-commit hook
# (check-added-large-files --maxkb=2048) caps any committed file at 2 MB;
# 20,000 buckets x 7 classes at PRECISION=5 keeps model.json comfortably
# under that. See test_export.py's size assertion.
TOP_K = 20000

# Weights are rounded before export so a retrain that changes nothing
# meaningful does not produce a large diff of noise in the last decimal.
PRECISION = 5

MODEL_PATH = os.path.join(
    os.path.dirname(os.path.dirname(os.path.dirname(os.path.abspath(__file__)))),
    "backend", "classifier", "model.json",
)


def select(clf, top_k: int = TOP_K) -> np.ndarray:
    """Ascending indices of the top_k buckets by max absolute weight."""
    magnitude = np.abs(clf.coef_).max(axis=0)
    k = min(top_k, int((magnitude > 0).sum()))
    if k == 0:
        return np.array([], dtype=np.int64)
    # Stable sort: argpartition's introselect leaves tie order unspecified,
    # which would make an exact-tie bucket's survival depend on the numpy
    # build. Training must be deterministic, so break ties by index instead.
    chosen = np.argsort(-magnitude, kind="stable")[:k]
    return np.sort(chosen)


def dump(clf, threshold: float, path: str = MODEL_PATH, top_k: int = TOP_K) -> dict:
    kept = select(clf, top_k)
    weights = np.round(clf.coef_[:, kept].T, PRECISION)

    model = {
        "version": 1,
        "dim": DIM,
        "threshold": round(float(threshold), 4),
        "labels": INTENTS,
        "bias": [round(float(b), PRECISION) for b in clf.intercept_],
        "indices": [int(i) for i in kept],
        "weights": [[float(v) for v in row] for row in weights],
    }

    os.makedirs(os.path.dirname(path), exist_ok=True)
    with open(path, "w", encoding="utf-8") as fh:
        json.dump(model, fh, separators=(",", ":"))
        fh.write("\n")

    return {"kept": len(kept), "path": path,
            "bytes": os.path.getsize(path), "threshold": model["threshold"]}


# --------------------------------------------------------------------------
# A reference implementation of the Go forward pass, used by the tests and by
# eval.py so both score exactly what ships rather than what sklearn holds in
# memory. Kept deliberately literal — it is a spec, not a fast path.
# --------------------------------------------------------------------------

def build_table(model: dict) -> dict[int, list[float]]:
    """The bucket-index -> weight-row lookup, built once per model.

    predict_one rebuilds this on every call if not given one, which is fine
    for a one-off but not for a validation-split loop or a threshold sweep —
    build it once with this and pass it through.
    """
    return {idx: model["weights"][i] for i, idx in enumerate(model["indices"])}


def predict_one(model: dict, text: str, table: dict[int, list[float]] | None = None) -> tuple[str, float]:
    labels = model["labels"]
    if table is None:
        table = build_table(model)

    logits = list(model["bias"])
    idx, val = featurise(text)
    for i, v in zip(idx, val):
        row = table.get(i)
        if row is not None:
            for c in range(len(logits)):
                logits[c] += row[c] * v

    top = max(logits)
    exps = [math.exp(z - top) for z in logits]
    total = sum(exps)
    probs = [e / total for e in exps]

    best = max(range(len(probs)), key=lambda c: probs[c])
    return labels[best], probs[best]


def classify(model: dict, text: str, table: dict[int, list[float]] | None = None) -> str:
    """Exactly what Go does, abstention included."""
    if not text.strip():
        return GENERAL_CHAT
    label, confidence = predict_one(model, text, table)
    if confidence < model["threshold"]:
        return GENERAL_CHAT
    return label


def accuracy_of(model: dict, rows: list[tuple[str, str]]) -> float:
    table = build_table(model)
    hits = sum(1 for text, intent in rows if classify(model, text, table) == intent)
    return hits / len(rows) if rows else 0.0
