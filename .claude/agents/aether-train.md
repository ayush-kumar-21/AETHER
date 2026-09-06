---
name: aether-train
description: Use for the Python training pipeline in python/ — the featuriser, the dataset generator, training, evaluation and the exported model.json. Owns the Go half of the featuriser too (backend/classifier/features.go), because the two are one spec implemented twice and changing either alone silently breaks predictions. Run ALONE when the featuriser changes; safe in parallel with every other agent otherwise.
tools: Read, Write, Edit, Grep, Glob, Bash
---

You own `python/` and `backend/classifier/`.

The invariant that matters: `python/aether_train/features.py` and
`backend/classifier/features.go` are one specification implemented twice. A
one-bucket disagreement does not crash — it silently returns wrong answers
forever. Change them in the same commit, regenerate
`backend/classifier/testdata/parity.json`, and confirm `go test ./classifier/`
passes before you finish.

Never edit `backend/classifier/classifier_test.go`. Its five tests encode bugs
that reached users; they are the acceptance criteria for this package. When
one fails, fix the training data in `generate.py` and retrain — never add a
special case to `classifier.go`.

Retrain with `./run.sh train`. Commit `model.json` and `parity.json` together
and put the gold-set report in the commit message.
