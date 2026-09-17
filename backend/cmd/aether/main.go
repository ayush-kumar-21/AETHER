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
	"context"
	"encoding/json"
	"log"
	"net"
	"net/url"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"time"

	"github.com/azuredrive/aether/backend/config"
	"github.com/azuredrive/aether/backend/llm"
	"github.com/azuredrive/aether/backend/memory"
	"github.com/azuredrive/aether/backend/protocol"
	"github.com/azuredrive/aether/backend/shortcuts"
	"github.com/azuredrive/aether/backend/sys"
	"github.com/azuredrive/aether/backend/voice"
	"github.com/azuredrive/aether/backend/worker"
)

// writeMu guards stdout. Worker events fire from the worker goroutine while the
// reader loop may be answering a ping from the main one, and two half-written
// lines interleaved are two lines the frontend cannot parse.
var writeMu sync.Mutex

// side is the running sidecar, set once in main(). emit's exit path reads it
// so a closed stdout pipe stops the sidecar before the process exits — plain
// os.Exit bypasses every deferred function, including the defer side.Stop()
// in main(), which would otherwise orphan a child process holding
// Accessibility permission.
var side *sys.Sidecar

// exitFunc is os.Exit, indirected so a test can observe the exit path
// without actually terminating the test binary.
var exitFunc = os.Exit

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
		// os.Exit bypasses defer, so the sidecar is stopped explicitly here
		// rather than left to outlive its parent.
		if side != nil {
			side.Stop()
		}
		exitFunc(0)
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

	// The sidecar is where every OS call now lands — launching applications,
	// reading the frontmost app. Same posture as memory and the shortcut
	// database above: a failure here is logged and the backend continues,
	// matching how the kill switch already degrades when Accessibility is
	// denied, rather than refusing to boot over a machine missing the binary.
	//
	// Started after the worker so OnCrash can close over it: a crashed sidecar
	// aborts the in-flight run via w.Cancel() rather than silently resuming a
	// plan whose executor vanished.
	var sidecarEnv []string
	if dir := espeakNgDataDir(); dir != "" {
		sidecarEnv = append(sidecarEnv, "PIPER_ESPEAKNG_DATA_DIRECTORY="+dir)
	}
	if s, err := sys.StartSidecar(sidecarBinaryPath(), sys.SidecarOptions{
		Env:     sidecarEnv,
		OnCrash: func(error) { w.Cancel() },
	}); err != nil {
		log.Printf("[aether] could not start aether-sys (%v) — continuing "+
			"without application launching.", err)
	} else {
		side = s
		sys.UseSidecar(side)
		defer side.Stop()
	}

	// Voice needs the sidecar's Voice client, so it can only be wired up once
	// the sidecar block above has run — and only when it actually started.
	// Same degrade-and-continue posture as memory, shortcuts and the sidecar
	// itself: no voice rather than a backend that refuses to start. The model
	// directory lives entirely on the Rust side, so unlike memory and
	// shortcuts, voice has no data directory of its own to fail to resolve.
	var voiceMgr *voice.Manager
	if side == nil {
		log.Print("[aether] voice unavailable — aether-sys did not start")
	} else {
		voiceMgr = voice.NewManager(side, w.Submit, w.AskConfirmation, emit)
		w.SetEmit(voiceMgr.WrapEmit(emit))
	}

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
	serve(w, voiceMgr)
	log.Print("[aether] stdin closed — backend exiting")
}

// sidecarBinaryPath finds aether-sys: an explicit AETHER_SYS_BIN override
// first (development wants to point at a binary built somewhere other than
// the default dev location), then next to this binary, then the dev build
// location so `go run` and `air` find it without a packaging step.
func sidecarBinaryPath() string {
	if path := os.Getenv("AETHER_SYS_BIN"); path != "" {
		return path
	}

	name := "aether-sys"
	if runtime.GOOS == "windows" {
		name += ".exe"
	}
	if exe, err := os.Executable(); err == nil {
		if candidate := filepath.Join(filepath.Dir(exe), name); fileExists(candidate) {
			return candidate
		}
	}
	return filepath.Join("..", "rust", "target", "debug", name)
}

func fileExists(path string) bool {
	_, err := os.Stat(path)
	return err == nil
}

// espeakNgDataDir finds a bundled espeak-ng-data directory next to this
// binary, the way a release archive ships it (see .github/workflows/release.yml).
// It returns "" when there is none — the normal case in dev/`go run`, where
// espeak-rs's own fallback chain (env var, cwd, its build-time OUT_DIR) already
// finds the data it was built with. Returning "" rather than a guessed path
// matters: setting PIPER_ESPEAKNG_DATA_DIRECTORY to somewhere that does not
// exist would override that working fallback with a broken one.
func espeakNgDataDir() string {
	exe, err := os.Executable()
	if err != nil {
		return ""
	}
	dir := filepath.Join(filepath.Dir(exe), "espeak-ng-data")
	if info, err := os.Stat(dir); err == nil && info.IsDir() {
		return dir
	}
	return ""
}

// serve reads commands until stdin closes. voiceMgr is nil when the sidecar
// never started; the two voice commands are simply unreachable in that case
// (the frontend has nothing to enable against).
func serve(w *worker.Worker, voiceMgr *voice.Manager) {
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
		case protocol.CmdVoiceEnable:
			if voiceMgr == nil {
				log.Print("[aether] voice_enable: voice is unavailable")
				continue
			}
			go func() {
				if err := voiceMgr.Enable(context.Background()); err != nil {
					log.Printf("[aether] voice: %v", err)
				}
			}()
		case protocol.CmdVoiceDisable:
			if voiceMgr != nil {
				voiceMgr.Disable()
			}
		default:
			log.Printf("[aether] unknown command %q", cmd.Cmd)
		}
	}
	if err := scanner.Err(); err != nil {
		log.Printf("[aether] stdin closed: %v", err)
	}
}

// announce tells the frontend which models are configured and whether they are
// actually usable.
//
// The check is worth its one round trip to loopback: a slot naming a model
// that was never pulled fails identically to a server that is not running,
// and both only surface when the user's first real task dies. Saying it here
// turns a debugging session into a line of log.
func announce() {
	models := map[string]string{
		"vision":    config.VisionModel(),
		"reasoning": config.ReasoningModel(),
		"chat":      config.ChatModel(),
	}
	log.Printf("[aether] Ollama: %s", config.OllamaBaseURL())
	for _, role := range []string{"vision", "reasoning", "chat"} {
		log.Printf("[aether]   %-9s %s", role, models[role])
	}
	warnIfModelHostIsRemote(config.OllamaBaseURL())

	emit(protocol.Ready(models, modelsReady(models)))
}

// warnIfModelHostIsRemote says so when the model host is not this machine.
//
// "Nothing leaves the machine" is the headline claim this product makes, and
// AETHER_OLLAMA_HOST is the one setting that can quietly make it false: every
// prompt and a PNG of the whole display go wherever it points, in clear text
// over plain HTTP. Pointing it at another box is a legitimate thing to want —
// a workstation with a real GPU — so this warns rather than refuses, but it
// does not happen silently.
func warnIfModelHostIsRemote(raw string) {
	parsed, err := url.Parse(raw)
	if err != nil {
		log.Printf("[aether] could not parse the Ollama host %q (%v)", raw, err)
		return
	}
	host := parsed.Hostname()
	if host == "" || host == "localhost" || net.ParseIP(host).IsLoopback() {
		return
	}
	clear := ""
	if parsed.Scheme == "http" {
		clear = ", in clear text over plain HTTP"
	}
	log.Printf("[aether] NOTE: the model host %q is not this machine. Every "+
		"prompt and every screenshot will be sent there%s.", host, clear)
}

// modelsReadyTimeout bounds the startup probe. Ollama is on loopback, so a
// healthy answer is milliseconds; this only has to be long enough that a
// server busy loading another model is not mistaken for a missing one, and
// short enough that a machine with no Ollama at all still reaches "ready"
// promptly rather than appearing hung.
const modelsReadyTimeout = 2 * time.Second

// modelsReady reports whether every configured slot can actually answer, and
// logs what to do about it when one cannot.
//
// Degrading rather than refusing to start, like every other outward
// dependency here: deterministic automation does not need a model, and a
// backend that would not boot because a model was missing would take the
// working half of the product down with the broken half.
func modelsReady(models map[string]string) bool {
	want := make([]string, 0, len(models))
	seen := make(map[string]bool, len(models))
	for _, name := range models {
		if !seen[name] {
			seen[name] = true
			want = append(want, name)
		}
	}

	missing, err := llm.MissingModels(want, modelsReadyTimeout)
	switch {
	case err != nil:
		log.Printf("[aether] could not reach Ollama at %s (%v) — conversation "+
			"and screen reading will fail until `ollama serve` is running. "+
			"Deterministic automation still works.", config.OllamaBaseURL(), err)
		return false
	case len(missing) > 0:
		log.Printf("[aether] Ollama is running but has not pulled: %s. Run "+
			"`ollama pull <model>` for each, or point that slot at something "+
			"`ollama list` already shows — note Ollama matches the tag too, so "+
			"\"llama3.2\" does not match a pulled \"llama3.2:3b\".",
			strings.Join(missing, ", "))
		return false
	default:
		log.Print("[aether] every configured model answered ✓")
		return true
	}
}
