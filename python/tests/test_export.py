import json
import os

import numpy as np

from aether_train import export, features, generate, train
from aether_train.labels import INTENTS


def _tiny_model():
    rows = generate.build(seed=3)[:2000]
    X, y = train.matrix(rows)
    return train.fit(X, y)


def test_matrix_shape_matches_the_featuriser():
    rows = [("hey", "greeting"), ("bye", "farewell")]
    X, y = train.matrix(rows)
    assert X.shape == (2, features.DIM)
    assert list(y) == [INTENTS.index("greeting"), INTENTS.index("farewell")]


def test_fit_learns_something_separable():
    clf = _tiny_model()
    assert clf.coef_.shape == (len(INTENTS), features.DIM)
    assert clf.intercept_.shape == (len(INTENTS),)


def test_export_writes_a_readable_model(tmp_path):
    clf = _tiny_model()
    path = os.path.join(tmp_path, "model.json")
    summary = export.dump(clf, threshold=0.5, path=path, top_k=5000)

    with open(path, encoding="utf-8") as fh:
        model = json.load(fh)

    assert model["version"] == 1
    assert model["dim"] == features.DIM
    assert model["labels"] == INTENTS
    assert model["threshold"] == 0.5
    assert len(model["bias"]) == len(INTENTS)
    assert len(model["indices"]) == len(model["weights"]) <= 5000
    assert all(len(row) == len(INTENTS) for row in model["weights"])
    assert model["indices"] == sorted(model["indices"])
    assert summary["kept"] == len(model["indices"])


def test_select_of_an_all_zero_model_keeps_nothing():
    class _Zero:
        coef_ = np.zeros((len(INTENTS), 10))

    kept = export.select(_Zero(), top_k=5)
    assert len(kept) == 0


def test_export_keeps_the_largest_weights():
    clf = _tiny_model()
    magnitude = np.abs(clf.coef_).max(axis=0)
    kept = export.select(clf, top_k=100)
    assert len(kept) == 100
    # Nothing outside the kept set may outrank anything inside it.
    assert magnitude[kept].min() >= np.delete(magnitude, kept).max()


def test_pruning_does_not_wreck_accuracy(tmp_path):
    """The whole point of top_k is that it is nearly free. Prove it."""
    rows = generate.build(seed=3)
    X, y = train.matrix(rows)
    clf = train.fit(X, y)

    full = train.accuracy(clf, X, y)
    path = os.path.join(tmp_path, "m.json")
    export.dump(clf, threshold=0.0, path=path, top_k=export.TOP_K)
    with open(path, encoding="utf-8") as fh:
        pruned = export.accuracy_of(json.load(fh), rows)

    assert pruned >= full - 0.01, f"pruning cost {full - pruned:.3f} accuracy"


def test_production_model_json_fits_under_the_precommit_size_hook(tmp_path):
    """.pre-commit-config.yaml runs check-added-large-files --maxkb=2048.

    A model.json over 2 MB fails that hook the moment it is committed.
    TOP_K and PRECISION were both chosen to stay well clear of the limit;
    this asserts it rather than discovering it at commit time.
    """
    rows = generate.build(seed=3)
    X, y = train.matrix(rows)
    clf = train.fit(X, y)
    path = os.path.join(tmp_path, "model.json")
    export.dump(clf, threshold=0.0, path=path, top_k=export.TOP_K)
    assert os.path.getsize(path) < 2_000_000
