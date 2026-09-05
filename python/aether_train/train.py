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
