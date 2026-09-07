// Command aether is the backend the Flutter frontend spawns.
//
// Ported from aether/bridge.py and main.py. One JSON object per line —
// commands up stdin, events down stdout. stderr is the log, and the frontend
// forwards it to its own.
//
// **stdout is the protocol.** Nothing else may write to it: one stray print
// puts a non-JSON line in the stream and the frontend drops the message. That
// is why logging is pinned to stderr in the first line of main.
//
// Running this directly gives you the backend with no face on it, which is
// useful for exactly two things — driving it by hand and reading the protocol:
//
//	$ echo '{"cmd":"submit","task":"empty the trash"}' | aether
package main

import (
	"bufio"
	"encoding/json"
	"log"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync"

	"github.com/azuredrive/aether/backend/config"
	"github.com/azuredrive/aether/backend/memory"
	"github.com/azuredrive/aether/backend/protocol"
	"github.com/azuredrive/aether/backend/shortcuts"
	"github.com/azuredrive/aether/backend/sys"
	"github.com/azuredrive/aether/backend/worker"
)

// writeMu guards stdout. Worker events fire from the worker goroutine while the
// reader loop may be answering a ping from the main one, and two half-written
// lines interleaved are two lines the frontend cannot parse.
var writeMu sync.Mutex

// emit writes one event to stdout as a single JSON line.
//
// Unbuffered and flushed as it goes: buffered writes would let a crash strand
// events the frontend is still waiting on.
func emit(e protocol.Event) {
	line := e.Line()
	if line == "" {
		return
	}
	writeMu.Lock()
	defer writeMu.Unlock()
	if _, err := os.Stdout.WriteString(line); err != nil {
		// A closed pipe means the frontend is gone, which is a normal shutdown
		// rather than something to report into a pipe that no longer exists.
		os.Exit(0)
	}
}

func main() {
	// Before anything else: stdout is the protocol channel, so the log must not
	// share it.
	log.SetOutput(os.Stderr)
	log.SetFlags(log.Ltime)

	loadDotenv()

	// Screen captures live in RAM, but an older build wrote them to disk and
	// could leave debris behind after a crash mid-write. An image of the user's
	// desktop sitting unreferenced in the data directory is worth one scan at
	// startup.
	if dir, err := config.DataDir(); err == nil {
		sys.PurgeStaleCaptures(dir)
	}

	// The sidecar is where every OS call now lands — launching applications,
	// reading the frontmost app. Same posture as memory and the shortcut
	// database below: a failure here is logged and the backend continues,
	// matching how the kill switch already degrades when Accessibility is
	// denied, rather than refusing to boot over a machine missing the binary.
	if side, err := sys.StartSidecar(sidecarBinaryPath(), sys.SidecarOptions{}); err != nil {
		log.Printf("[aether] could not start aether-sys (%v) — continuing "+
			"without application launching.", err)
	} else {
		sys.UseSidecar(side)
		defer side.Stop()
	}

	store, err := memory.Open("")
	if err != nil {
		// Not fatal. Memory is what makes Aether feel continuous, but a task
		// still runs without it, and refusing to start over a database that
		// cannot be opened would be a worse product than starting forgetful.
		log.Printf("[aether] could not open the memory store (%v) — continuing "+
			"without persistent memory.", err)
		store = nil
	}

	// Same posture as the memory store: reference data the model reads, not
	// state a task needs. If it will not open, the worker falls back to the
	// table compiled into this binary and nothing is lost but the ability to
	// edit it on disk.
	chords, err := shortcuts.Open("")
	if err != nil {
		log.Printf("[aether] could not open the shortcut database (%v) — "+
			"continuing with the built-in table.", err)
		chords = nil
	} else {
		defer chords.Close()
	}

	w := worker.New(worker.Options{Emit: emit, Memory: store, Shortcuts: chords})

	announce()

	// The kill-switch hotkey is the backend's, not the frontend's: it has to
	// fire while Aether is hidden and another app has focus. Losing it is bad;
	// refusing to start is worse, so this degrades.
	killListener := w.Dispatcher().StartKillListener()
	defer func() {
		if killListener {
			w.Dispatcher().StopKillListener()
		}
	}()

	log.Print("[aether] backend ready — waiting for commands on stdin")
	serve(w)
	log.Print("[aether] stdin closed — backend exiting")
}

// sidecarBinaryPath finds aether-sys next to this binary, falling back to the
// dev build location so `go run` and `air` find it without a packaging step.
func sidecarBinaryPath() string {
	name := "aether-sys"
	if runtime.GOOS == "windows" {
		name += ".exe"
	}
	if exe, err := os.Executable(); err == nil {
		if candidate := filepath.Join(filepath.Dir(exe), name); fileExists(candidate) {
			return candidate
		}
	}
	return filepath.Join("..", "..", "rust", "target", "debug", name)
}

func fileExists(path string) bool {
	_, err := os.Stat(path)
	return err == nil
}

// serve reads commands until stdin closes.
func serve(w *worker.Worker) {
	scanner := bufio.NewScanner(os.Stdin)
	// A pasted task can be long; the default 64KB token limit would silently
	// truncate one rather than fail loudly.
	scanner.Buffer(make([]byte, 0, 64*1024), 4*1024*1024)

	for scanner.Scan() {
		line := strings.TrimSpace(scanner.Text())
		if line == "" {
			continue
		}

		var cmd protocol.Command
		if err := json.Unmarshal([]byte(line), &cmd); err != nil {
			// A newer frontend against an older backend must not take the
			// process down.
			log.Printf("[aether] ignoring malformed command line: %.120s", line)
			continue
		}

		switch cmd.Cmd {
		case protocol.CmdSubmit:
			w.Submit(cmd.Task)
		case protocol.CmdConfirm:
			w.Confirm(cmd.Approved)
		case protocol.CmdCancel:
			w.Cancel()
		case protocol.CmdPing:
			emit(protocol.Pong())
		default:
			log.Printf("[aether] unknown command %q", cmd.Cmd)
		}
	}
	if err := scanner.Err(); err != nil {
		log.Printf("[aether] stdin closed: %v", err)
	}
}

// announce tells the frontend which models are configured and whether the
// backend can think at all.
func announce() {
	models := map[string]string{
		"vision":    config.HFVisionModel(),
		"reasoning": config.HFReasoningModel(),
		"chat":      config.HFChatModel(),
	}
	hasToken := config.Token() != ""

	if hasToken {
		log.Print("[aether] Groq: ENABLED ✓")
	} else {
		log.Print("[aether] Groq: disabled")
	}
	for _, role := range []string{"vision", "reasoning", "chat"} {
		log.Printf("[aether]   %-9s %s", role, models[role])
	}
	if !hasToken {
		log.Print("[aether] No Groq API key found. Aether can still run " +
			"deterministic automation, but it cannot converse or read the " +
			"screen. Set GROQ_API_KEY in .env — see .env.example.")
	}

	emit(protocol.Ready(models, hasToken))
}
