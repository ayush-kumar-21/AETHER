# aether-train

Trains the intent classifier in `backend/classifier`. Training only — nothing
here ships, and Aether runs with no Python installed.

Two files cross the language boundary, both written by this tree and read by
Go:

| File | Written by | Read by |
|---|---|---|
| `backend/classifier/model.json` | `train.py` | `model.go`, via `go:embed` |
| `backend/classifier/testdata/parity.json` | `parity.py` | `parity_test.go` |

## Retraining

```bash
./run.sh train
```

or by hand:

```bash
cd python
python3 -m pip install -e '.[dev]'
python3 -m aether_train.generate   # rebuild data/train.csv and data/gold.csv
python3 -m aether_train.train      # fit, calibrate, write model.json
python3 -m aether_train.parity     # refresh the Go featuriser fixture
```

Then run the Go tests, commit `model.json` and `parity.json` together, and put
the printed gold-set report in the commit message.

## When the model gets something wrong

The loop is: reproduce it in `data/gold.csv`, add the family it belongs to in
`generate.py`, regenerate, retrain, confirm the gold report improved. Adding a
special case to `classifier.go` is the thing this design exists to stop.

`train.py` prints its misses. Start there.

## The two gates

`check.py` runs in CI and fails the build if either breaks:

1. Every case from `backend/classifier/classifier_test.go` classifies
   correctly. Each is a bug that reached a user.
2. Gold macro-F1 is above `MACRO_F1_FLOOR` **and** above the regex baseline's.

Raise the floor when a retrain beats it. Never lower it.
