// Command proxy is an HTTP front door for the stdio backend — a dev harness,
// not a transport.
//
// Ported from backend/bruno/proxy.py. Aether speaks JSON lines over
// stdin/stdout and package protocol explains at length why it does not open a
// port. None of that changes here. This process does exactly what the Flutter
// frontend does — spawn the backend as a child and talk to its pipes — and puts
// an HTTP wrapper around *its own* side of the conversation, so Bruno (or curl,
// or anything) can drive the real backend.
//
// The point of proxying rather than adding a server to the backend is that
// there is nothing to keep in sync: this speaks the protocol by *forwarding*
// it, so a command added to the backend works here the day it lands, and a
// reply that reaches Bruno is a reply the real binary actually produced.
//
// Two shapes, because the protocol is asynchronous and HTTP is not:
//
//	POST /command                       send one command, return immediately
//	POST /command?wait=60&until=finished
//	                                    send it and block for the event trace
//	GET  /events?since=0&wait=25        drain the buffer from a cursor
//	GET  /health                        is the child alive
//
// Every response carries a cursor; pass it back as `since` to continue where
// you stopped. Events are numbered from the start of the process, so since=0
// always replays the whole session, `ready` included.
//
// Run it from the repo:
//
//	$ go run ./cmd/proxy          # 127.0.0.1:8765
//	$ go run ./cmd/proxy 9000
//
// The backend's own logs still go to stderr, interleaved with this one's.
package main

import (
	"bufio"
	"encoding/json"
	"fmt"
	"io"
	"log"
	"net/http"
	"os"
	"os/exec"
	"strconv"
	"strings"
	"sync"
	"time"
)

const (
	// maxWait is the ceiling on ?wait=. A vision task runs for minutes, so this
	// is generous; it exists to stop a typo pinning a request until the process
	// dies.
	maxWait = 600 * time.Second

	defaultPort = 8765
)

var routes = []string{"POST /command", "GET /events", "GET /health"}

// Backend is one aether child, its stdin, and every event it has emitted.
//
// The event list is the whole history rather than a queue: a cursor into an
// append-only list means two clients can read at their own pace, and a request
// that arrives after a task finished still sees what it missed.
//
// ponytail: history is unbounded in RAM. A long session with a chatty vision
// loop is still kilobytes; add a ring buffer when that stops being true.
type Backend struct {
	mu     sync.Mutex
	cond   *sync.Cond
	events []map[string]any

	cmd   *exec.Cmd
	stdin io.WriteCloser
	done  bool
}

// StartBackend spawns the backend and begins reading its stdout.
func StartBackend(argv []string) (*Backend, error) {
	b := &Backend{}
	b.cond = sync.NewCond(&b.mu)

	b.cmd = exec.Command(argv[0], argv[1:]...)
	// The child's stderr is its log and goes straight through to ours, which is
	// most of the value of watching a session through this proxy.
	b.cmd.Stderr = os.Stderr

	stdin, err := b.cmd.StdinPipe()
	if err != nil {
		return nil, err
	}
	stdout, err := b.cmd.StdoutPipe()
	if err != nil {
		return nil, err
	}
	b.stdin = stdin

	if err := b.cmd.Start(); err != nil {
		return nil, err
	}
	go b.read(stdout)
	return b, nil
}

// read appends every line the backend writes, until its stdout closes.
func (b *Backend) read(stdout io.Reader) {
	scanner := bufio.NewScanner(stdout)
	scanner.Buffer(make([]byte, 0, 64*1024), 4*1024*1024)

	for scanner.Scan() {
		line := strings.TrimSpace(scanner.Text())
		if line == "" {
			continue
		}
		var event map[string]any
		if err := json.Unmarshal([]byte(line), &event); err != nil {
			// stdout is the protocol, and one stray print puts a line here that
			// the frontend would silently drop. Surfacing it is the whole
			// reason to look through this proxy.
			event = map[string]any{"event": "unparsed", "line": line}
		}
		b.append(event)
	}

	code := 0
	if err := b.cmd.Wait(); err != nil {
		if exitErr, ok := err.(*exec.ExitError); ok {
			code = exitErr.ExitCode()
		} else {
			code = -1
		}
	}
	b.mu.Lock()
	b.done = true
	b.mu.Unlock()
	b.append(map[string]any{"event": "backend_exited", "code": code})
}

func (b *Backend) append(event map[string]any) {
	b.mu.Lock()
	b.events = append(b.events, event)
	b.mu.Unlock()
	b.cond.Broadcast()
}

// Alive reports whether the child is still running.
func (b *Backend) Alive() bool {
	b.mu.Lock()
	defer b.mu.Unlock()
	return !b.done
}

// Cursor is the current end of the event history.
func (b *Backend) Cursor() int {
	b.mu.Lock()
	defer b.mu.Unlock()
	return len(b.events)
}

// Send writes one command to the backend's stdin.
func (b *Backend) Send(command map[string]any) error {
	encoded, err := json.Marshal(command)
	if err != nil {
		return err
	}
	if _, err := b.stdin.Write(append(encoded, '\n')); err != nil {
		return fmt.Errorf("the backend is gone — check stderr: %w", err)
	}
	return nil
}

// Since returns the events after cursor, and the new cursor.
//
// With wait, it blocks until something arrives — or, if until is given, until
// an event of that name does, which is what turns a whole task into one
// request/response pair instead of a polling loop.
func (b *Backend) Since(cursor int, wait time.Duration, until string) ([]map[string]any, int) {
	deadline := time.Now().Add(wait)

	// A cond has no timed wait, so a timer broadcasts to wake the waiter when
	// the deadline passes. Without it a request with ?wait= would hang until
	// the next event, which on an idle backend is never.
	if wait > 0 {
		timer := time.AfterFunc(wait, func() { b.cond.Broadcast() })
		defer timer.Stop()
	}

	b.mu.Lock()
	defer b.mu.Unlock()
	for {
		if cursor > len(b.events) {
			cursor = len(b.events)
		}
		fresh := append([]map[string]any(nil), b.events[cursor:]...)

		satisfied := len(fresh) > 0
		if until != "" {
			satisfied = false
			for _, e := range fresh {
				if name, _ := e["event"].(string); name == until {
					satisfied = true
					break
				}
			}
		}
		if satisfied || !time.Now().Before(deadline) {
			return fresh, len(b.events)
		}
		b.cond.Wait()
	}
}

// ---------------------------------------------------------------------------
// HTTP
// ---------------------------------------------------------------------------

type server struct{ backend *Backend }

func (s *server) reply(w http.ResponseWriter, code int, payload any) {
	body, err := json.MarshalIndent(payload, "", "  ")
	if err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(code)
	w.Write(append(body, '\n'))
}

// params reads the since/wait/until trio.
func params(r *http.Request) (cursor int, wait time.Duration, until string, err error) {
	q := r.URL.Query()

	if raw := q.Get("since"); raw != "" {
		cursor, err = strconv.Atoi(raw)
		if err != nil {
			return 0, 0, "", fmt.Errorf("since must be a number")
		}
		if cursor < 0 {
			return 0, 0, "", fmt.Errorf("since must not be negative")
		}
	}

	if raw := q.Get("wait"); raw != "" {
		seconds, convErr := strconv.ParseFloat(raw, 64)
		if convErr != nil {
			return 0, 0, "", fmt.Errorf("wait must be a number")
		}
		if seconds < 0 {
			seconds = 0
		}
		wait = time.Duration(seconds * float64(time.Second))
		if wait > maxWait {
			wait = maxWait
		}
	}

	return cursor, wait, q.Get("until"), nil
}

func (s *server) health(w http.ResponseWriter, _ *http.Request) {
	alive := s.backend.Alive()
	code := http.StatusOK
	if !alive {
		code = http.StatusServiceUnavailable
	}
	s.reply(w, code, map[string]any{"alive": alive, "cursor": s.backend.Cursor()})
}

func (s *server) events(w http.ResponseWriter, r *http.Request) {
	cursor, wait, until, err := params(r)
	if err != nil {
		s.reply(w, http.StatusBadRequest, map[string]any{"error": err.Error()})
		return
	}
	events, next := s.backend.Since(cursor, wait, until)
	s.reply(w, http.StatusOK, map[string]any{"events": events, "cursor": next})
}

func (s *server) command(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		s.reply(w, http.StatusMethodNotAllowed,
			map[string]any{"error": "use POST", "routes": routes})
		return
	}

	_, wait, until, err := params(r)
	if err != nil {
		s.reply(w, http.StatusBadRequest, map[string]any{"error": err.Error()})
		return
	}

	body, _ := io.ReadAll(io.LimitReader(r.Body, 4<<20))
	if len(body) == 0 {
		body = []byte("{}")
	}
	var command map[string]any
	if err := json.Unmarshal(body, &command); err != nil {
		s.reply(w, http.StatusBadRequest,
			map[string]any{"error": "body is not JSON: " + err.Error()})
		return
	}
	if name, _ := command["cmd"].(string); name == "" {
		s.reply(w, http.StatusBadRequest,
			map[string]any{"error": `body must be an object with a "cmd" key`})
		return
	}

	// Read the cursor *before* sending: a fast reply (pong) can land while this
	// handler is still in Send, and reading after would skip it.
	cursor := s.backend.Cursor()
	if err := s.backend.Send(command); err != nil {
		s.reply(w, http.StatusServiceUnavailable, map[string]any{"error": err.Error()})
		return
	}

	events, next := s.backend.Since(cursor, wait, until)
	code := http.StatusAccepted
	if wait > 0 {
		code = http.StatusOK
	}
	s.reply(w, code, map[string]any{"events": events, "cursor": next})
}

func main() {
	log.SetOutput(os.Stderr)
	log.SetFlags(log.Ltime)

	port := defaultPort
	if len(os.Args) > 1 {
		parsed, err := strconv.Atoi(os.Args[1])
		if err != nil {
			log.Fatalf("usage: proxy [port]  (got %q)", os.Args[1])
		}
		port = parsed
	}

	// The sibling binary, found the same way `go run` leaves it: on PATH, or
	// built alongside this one.
	argv := []string{"aether"}
	if env := strings.TrimSpace(os.Getenv("AETHER_BACKEND_CMD")); env != "" {
		argv = strings.Fields(env)
	}

	backend, err := StartBackend(argv)
	if err != nil {
		log.Fatalf("could not start the backend %v: %v", argv, err)
	}

	s := &server{backend: backend}
	mux := http.NewServeMux()
	mux.HandleFunc("/health", s.health)
	mux.HandleFunc("/events", s.events)
	mux.HandleFunc("/command", s.command)
	mux.HandleFunc("/", func(w http.ResponseWriter, r *http.Request) {
		s.reply(w, http.StatusNotFound,
			map[string]any{"error": "no route for " + r.URL.Path, "routes": routes})
	})

	// ponytail: 127.0.0.1 and no auth. This hands anything that can reach the
	// port full control of the machine's keyboard and mouse — it is a dev
	// harness on the loopback interface, and it should never learn to bind
	// 0.0.0.0.
	addr := fmt.Sprintf("127.0.0.1:%d", port)
	log.Printf("proxying http://%s → %v", addr, argv)
	if err := http.ListenAndServe(addr, mux); err != nil {
		log.Fatal(err)
	}
}
