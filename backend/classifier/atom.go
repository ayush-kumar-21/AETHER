// The third forward pass: is this step one action, or still a goal?
//
// Same arithmetic as model.go and route.go, same featuriser, a third trained
// model. Trained by python/aether_train/atom_train.py.
//
// # What it is for
//
// Decomposition in planner.go is one flat pass: splitSubtasks, parseSingle
// per piece, and anything unparsed becomes an interactive goal for the vision
// loop. Nothing asks whether a piece is small enough to execute. A sub-task
// that is still three actions wide reaches the screen as one, and the vision
// loop starts clicking at a goal rather than performing a step.
//
// This is the missing test. It makes decomposition recursive: split, ask of
// each piece, split the ones that are not yet atomic, stop when every leaf is
// a single dispatch action.
//
// # The rule it was trained on
//
//	atomic    — one of the twelve dispatch kinds does it, with nothing left
//	            to decide. "delete that file".
//	composite — more than one action, or a judgement about what to act on
//	            before any action can be chosen. "delete the files i do not
//	            need" names no file.
//
// Measured on atom_test.py, 74 steps written before the training data and
// excluded from it by key: 95.9%.
package classifier

import (
	_ "embed"
	"encoding/json"
	"sync"
)

//go:embed atom_model.json
var atomModelJSON []byte

// Index order in the exported model, which Go reads by position.
const (
	atomAtomic    = 0
	atomComposite = 1
)

var atomLabels = [...]string{atomAtomic: "atomic", atomComposite: "composite"}

var atomLoaded = sync.OnceValue(func() *model {
	var m model
	if err := json.Unmarshal(atomModelJSON, &m); err != nil {
		panic("classifier: embedded atom_model.json is unparseable: " + err.Error())
	}
	validate(&m, len(atomLabels))
	if len(m.Labels) != len(atomLabels) {
		panic("classifier: atom_model.json has the wrong number of labels")
	}
	for i, want := range atomLabels {
		if m.Labels[i] != want {
			panic("classifier: atom_model.json label " + m.Labels[i] +
				" is not " + want + " — the export order changed and every " +
				"decomposition decision would be inverted")
		}
	}
	m.table = make(map[uint32][]float64, len(m.Indices))
	for i, idx := range m.Indices {
		m.table[idx] = m.Weights[i]
	}
	return &m
})

// IsAtomic reports whether step can be executed as a single dispatch action,
// rather than needing to be broken down further.
//
// An empty featurisation is atomic: there is nothing to decompose, and the
// caller's next move is to try to execute it and fail visibly, rather than to
// recurse forever on a string with no content.
func IsAtomic(step string) bool {
	indices, values := featurise(step)
	if len(indices) == 0 {
		return true
	}
	return int(atomLoaded().predict(indices, values).intent) == atomAtomic
}
