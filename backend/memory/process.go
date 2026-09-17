package memory

// Procedural memory: what Aether learned about *doing*, as opposed to what it
// was told.
//
// Facts come from what the user says and turns are the conversation. Neither
// survives contact with the question "how did I do this last time?" — the turns
// roll off and are cleared on request, and a fact is a statement rather than a
// sequence. So a task that was worked out once, possibly over several rounds of
// looking at the screen and guessing, was worked out again from nothing the
// next time it was asked for.
//
// This is the third store, and the one the other two cannot be:
//
//   - It is written by the *worker*, from what actually happened, not by
//     package facts from what was said.
//   - It survives `Clear`, which deletes from `facts` and `turns` by name.
//     Erasing the conversation is not meant to erase the skill, and that is a
//     property of the schema rather than of anyone remembering to be careful.
//   - Nothing is ever deleted. A process that stops working is not removed, it
//     is *outscored* — every run records success or failure against the exact
//     variant that ran, so a recipe an app update broke sinks below the one
//     that replaced it without the knowledge being thrown away. If the app ever
//     changes back, the old variant is still there and rises again.
//
// A "variant" matters: the same request can have more than one way of being
// carried out, and which one works changes over time. Keying on the request
// alone would make each new way overwrite the last, which is forgetting by
// another name.

import (
	"crypto/sha256"
	"encoding/hex"
	"regexp"
	"strings"
	"time"

	"github.com/azuredrive/aether/backend/similar"
)

const processSchema = `
CREATE TABLE IF NOT EXISTS processes (
    id         INTEGER PRIMARY KEY AUTOINCREMENT,
    key        TEXT    NOT NULL,
    variant    TEXT    NOT NULL,
    task       TEXT    NOT NULL,
    steps      TEXT    NOT NULL,
    successes  INTEGER NOT NULL DEFAULT 0,
    failures   INTEGER NOT NULL DEFAULT 0,
    created_at REAL    NOT NULL,
    updated_at REAL    NOT NULL,
    UNIQUE (key, variant)
);
CREATE INDEX IF NOT EXISTS idx_processes_key ON processes (key);
`

// How alike two requests must be before one's process is offered for the
// other.
//
// Tuned against `similar.Ratio`, which is a character-level ratio: "text Priya
// saying I am late" and "text Mum saying I am late" land around 0.85, while
// "text Priya" against "empty the trash" is near zero. 0.62 admits the first
// kind and refuses the second. It is a floor for *offering* a process, not for
// trusting one — that is the caller's call, from Confidence.
const processMatch = 0.62

// Process is one remembered way of carrying out one kind of request.
type Process struct {
	ID int64
	// Task is the sentence that taught it, kept verbatim for the prompt and so
	// a human reading the table can tell what it is.
	Task string
	// Steps is the action list as JSON.
	//
	// Opaque here on purpose. This package is a store; decoding the steps would
	// make it depend on the dispatcher's vocabulary and give the action shape a
	// second place to be edited.
	Steps               string
	Successes, Failures int
	UpdatedAt           time.Time
}

// Confidence is how often this way of doing it has worked, Laplace-smoothed.
//
// The smoothing is what stops a single run being read as certainty: one success
// gives 0.67 rather than 1.0, and one failure 0.33 rather than 0. A process has
// to earn its confidence over several runs, which is the difference between
// "this worked once" and "this works".
func (p Process) Confidence() float64 {
	return float64(p.Successes+1) / float64(p.Successes+p.Failures+2)
}

// Attempts is how many times this way has actually been run.
func (p Process) Attempts() int { return p.Successes + p.Failures }

var processPunct = regexp.MustCompile(`[^\p{L}\p{N}\s]+`)
var processSpace = regexp.MustCompile(`\s+`)

// processKey normalises a request down to its shape.
//
// Case, punctuation and spacing only. Stopwords are deliberately *not* dropped:
// "text Priya" and "email Priya" differ by one word that carries the whole
// meaning, and a keying that treats them as the same request would hand the
// wrong process to one of them.
func processKey(task string) string {
	k := strings.ToLower(strings.TrimSpace(task))
	k = processPunct.ReplaceAllString(k, " ")
	return strings.TrimSpace(processSpace.ReplaceAllString(k, " "))
}

// variantOf fingerprints an action list, so the same steps recorded twice are
// the same row and different steps are a competing row rather than an
// overwrite.
func variantOf(steps string) string {
	sum := sha256.Sum256([]byte(steps))
	return hex.EncodeToString(sum[:8])
}

// RecordProcess files what happened, and returns the row it landed on.
//
// Called once per finished task with the steps that actually ran and whether
// the task finished cleanly. A repeat of something already known bumps its
// counters; a new way of doing a known thing is inserted alongside the old one.
//
// Nothing is recorded for a task that produced no steps: there is no process in
// "the planner understood nothing", and storing it would be a row that can
// never be useful and will always match.
func (s *Store) RecordProcess(task, steps string, ok bool) (Process, bool) {
	if strings.TrimSpace(steps) == "" || steps == "[]" || strings.TrimSpace(task) == "" {
		return Process{}, false
	}
	s.mu.Lock()
	defer s.mu.Unlock()

	key, variant := processKey(task), variantOf(steps)
	now := float64(time.Now().UnixNano()) / 1e9
	win, lose := 0, 1
	if ok {
		win, lose = 1, 0
	}

	// Upsert: the counters accumulate across every run of this exact variant,
	// which is the whole record of whether it works.
	_, err := s.db.Exec(`
		INSERT INTO processes (key, variant, task, steps, successes, failures, created_at, updated_at)
		VALUES (?, ?, ?, ?, ?, ?, ?, ?)
		ON CONFLICT (key, variant) DO UPDATE SET
			successes  = successes + excluded.successes,
			failures   = failures  + excluded.failures,
			updated_at = excluded.updated_at`,
		key, variant, strings.TrimSpace(task), steps, win, lose, now, now)
	if err != nil {
		return Process{}, false
	}

	var p Process
	var updated float64
	row := s.db.QueryRow(`
		SELECT id, task, steps, successes, failures, updated_at
		FROM processes WHERE key = ? AND variant = ?`, key, variant)
	if err := row.Scan(&p.ID, &p.Task, &p.Steps, &p.Successes, &p.Failures, &updated); err != nil {
		return Process{}, false
	}
	p.UpdatedAt = time.Unix(0, int64(updated*1e9))
	return p, true
}

// RecallProcess offers the best way Aether knows of carrying out `task`.
//
// Scored by how alike the requests are *times* how well that way has worked, so
// a close match that keeps failing loses to a looser match that works. The
// caller decides whether to trust what comes back — see [Process.Confidence] —
// because a weak process still beats no process when the alternative is
// working the whole thing out from a screenshot again.
//
// A losing variant is still returned when it is the only one, and that is
// deliberate: refusing to offer anything under 50% would mean a process that
// failed twice could never be tried again, and so could never recover. Nothing
// here is a decision to act; it is a suggestion the planner may take.
//
// ponytail: scores every row on every call. Thousands of processes is still
// under a millisecond and this runs once per task; add a key prefix index when
// that stops being true.
func (s *Store) RecallProcess(task string) (Process, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()

	key := processKey(task)
	if key == "" {
		return Process{}, false
	}
	rows, err := s.db.Query(`
		SELECT id, key, task, steps, successes, failures, updated_at FROM processes`)
	if err != nil {
		return Process{}, false
	}
	defer rows.Close()

	var best Process
	bestScore := 0.0
	for rows.Next() {
		var p Process
		var storedKey string
		var updated float64
		if err := rows.Scan(&p.ID, &storedKey, &p.Task, &p.Steps,
			&p.Successes, &p.Failures, &updated); err != nil {
			continue
		}
		likeness := similar.Ratio(key, storedKey)
		if likeness < processMatch {
			continue
		}
		if score := likeness * p.Confidence(); score > bestScore {
			p.UpdatedAt = time.Unix(0, int64(updated*1e9))
			best, bestScore = p, score
		}
	}
	return best, bestScore > 0
}

// AllProcesses returns everything learned, strongest first.
//
// For showing the user what Aether has picked up, and for exporting a training
// corpus — the two reasons anyone needs the whole table rather than one match.
func (s *Store) AllProcesses() []Process {
	s.mu.Lock()
	defer s.mu.Unlock()

	rows, err := s.db.Query(`
		SELECT id, task, steps, successes, failures, updated_at
		FROM processes ORDER BY successes - failures DESC, updated_at DESC`)
	if err != nil {
		return nil
	}
	defer rows.Close()

	var out []Process
	for rows.Next() {
		var p Process
		var updated float64
		if err := rows.Scan(&p.ID, &p.Task, &p.Steps,
			&p.Successes, &p.Failures, &updated); err != nil {
			continue
		}
		p.UpdatedAt = time.Unix(0, int64(updated*1e9))
		out = append(out, p)
	}
	return out
}
