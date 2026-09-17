// The forward pass: hashed features to one intent.
//
// Multinomial logistic regression, trained by python/aether_train/train.py
// and embedded here as model.json. The arithmetic is one sparse
// matrix-vector product and a softmax, which is why this ships as forty
// lines of stdlib instead of a native ONNX runtime — the promise upstream is
// that nothing is downloaded and nothing is compiled, and a 90 MB dependency
// for a seven-way classification of short strings does not earn its place.
//
// ponytail: linear model, one weight per bucket. A one-hidden-layer MLP would
// capture feature interactions this cannot, at the cost of about fifteen more
// lines here and the ability to print the top-weighted n-grams per class.
// Upgrade when the gold-set report in eval says a linear boundary is what is
// costing accuracy — not before.
package classifier

import (
	_ "embed"
	"encoding/json"
	"math"
	"sync"
)

//go:embed model.json
var modelJSON []byte

type model struct {
	Version   int         `json:"version"`
	Dim       uint32      `json:"dim"`
	Threshold float64     `json:"threshold"`
	Labels    []string    `json:"labels"`
	Bias      []float64   `json:"bias"`
	Indices   []uint32    `json:"indices"`
	Weights   [][]float64 `json:"weights"`

	// table is Indices and Weights joined, built once. The exported form is
	// parallel arrays because JSON object keys are strings and the map form
	// would spend a quarter of the file on quotes.
	table map[uint32][]float64
}

type prediction struct {
	intent     Intent
	confidence float64
}

// validate panics on any shape the rest of this file cannot safely handle.
// A panic here is correct: the file is embedded at build time, so a bad
// shape is a broken binary rather than a runtime condition anything could
// recover from. In particular, a short Bias silently produces
// Intent(len(Bias)), whose String() falls through to "general_chat" even
// though it is != GeneralChat — automation routing would die with no
// visible error. Version guards the same class of silent-corruption risk
// for the export format itself.
func validate(m *model, labels int) {
	if len(m.Indices) != len(m.Weights) {
		panic("classifier: model.json has mismatched indices and weights")
	}
	if len(m.Bias) != labels {
		panic("classifier: model.json has wrong number of bias entries")
	}
	for _, row := range m.Weights {
		if len(row) != len(m.Bias) {
			panic("classifier: model.json weight row has wrong width")
		}
	}
	if m.Version != 1 {
		panic("classifier: model.json has unsupported version")
	}
}

// loaded parses the embedded model on first use.
var loaded = sync.OnceValue(func() *model {
	var m model
	if err := json.Unmarshal(modelJSON, &m); err != nil {
		panic("classifier: embedded model.json is unparseable: " + err.Error())
	}
	validate(&m, len(names))
	m.table = make(map[uint32][]float64, len(m.Indices))
	for i, idx := range m.Indices {
		m.table[idx] = m.Weights[i]
	}
	return &m
})

// predict scores one already-featurised message.
//
// indices must be ascending. Floating-point addition is not associative, so
// accumulating in a different order gives a different sum — and Go randomises
// map iteration, which would make this non-deterministic between runs rather
// than merely imprecise.
func (m *model) predict(indices []uint32, values []float64) prediction {
	logits := make([]float64, len(m.Bias))
	copy(logits, m.Bias)

	for i, idx := range indices {
		row, ok := m.table[idx]
		if !ok {
			// An n-gram the training set never saw, or one pruned from the
			// exported table. Zero is the right contribution for both.
			continue
		}
		v := values[i]
		for c := range logits {
			logits[c] += row[c] * v
		}
	}

	// Softmax, shifted by the maximum so exp never overflows.
	best := 0
	for c := range logits {
		if logits[c] > logits[best] {
			best = c
		}
	}
	var total float64
	top := logits[best]
	for c := range logits {
		total += math.Exp(logits[c] - top)
	}

	return prediction{intent: Intent(best), confidence: 1 / total}
}
