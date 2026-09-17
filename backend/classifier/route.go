// The second forward pass: is this message a chore or a conversation?
//
// Same arithmetic as model.go, same featuriser, a different trained model —
// so this file is the loading and the label contract, and predict() is
// shared. Trained by python/aether_train/route_train.py.
//
// This replaces a live call to the 3B chat model. Measured on
// route_test.py, a 117-row set written before the training data it measures
// and excluded from it by key:
//
//	trained router            94.9%    13µs
//	regex, then the model     74.4%    ~270ms
//	the chat model alone      65.0%    316ms
//
// Earlier rounds of that set are in route_gold.py: a set is scored once and
// then promoted, because one look is enough to start fitting it.
//
// The gates upstream (worker/routing.go) are load-bearing and must stay: the
// training distribution is *messages that reach this decision*, which is to
// say not questions and not greetings, because those are answered before the
// router is consulted. Handing it a question asks it about a shape it has
// never been trained on.
package classifier

import (
	_ "embed"
	"encoding/json"
	"sync"
)

//go:embed route_model.json
var routeModelJSON []byte

// Index order in the exported model. Python writes LABELS in this order and
// Go reads rows by position, so a silent reordering upstream would invert
// every routing decision in the product — hence the check in routeLoaded
// rather than a comment asking nicely.
const (
	routeConversation = 0
	routeAutomation   = 1
)

var routeLabels = [...]string{routeConversation: "conversation", routeAutomation: "automation"}

var routeLoaded = sync.OnceValue(func() *model {
	var m model
	if err := json.Unmarshal(routeModelJSON, &m); err != nil {
		panic("classifier: embedded route_model.json is unparseable: " + err.Error())
	}
	validate(&m, len(routeLabels))
	if len(m.Labels) != len(routeLabels) {
		panic("classifier: route_model.json has the wrong number of labels")
	}
	for i, want := range routeLabels {
		if m.Labels[i] != want {
			panic("classifier: route_model.json label " + m.Labels[i] +
				" is not " + want + " — the export order changed and every " +
				"routing decision would be inverted")
		}
	}
	m.table = make(map[uint32][]float64, len(m.Indices))
	for i, idx := range m.Indices {
		m.table[idx] = m.Weights[i]
	}
	return &m
})

// IsAutomation reports whether task asks Aether to do something to the
// machine, rather than to answer.
//
// An empty featurisation is conversation: that is the answering path, and
// the cost of being wrong is a sentence rather than a pointer moving across
// a screen the user is still using.
func IsAutomation(task string) bool {
	indices, values := featurise(task)
	if len(indices) == 0 {
		return false
	}
	return int(routeLoaded().predict(indices, values).intent) == routeAutomation
}
