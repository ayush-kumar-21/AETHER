// The client half of the Go↔Rust seam: spawn, supervise, and call.
//
// The sidecar is a child process rather than a linked library because the code
// it holds is the code that segfaults — unsafe FFI into CoreGraphics, Win32 and
// X11, holding Accessibility permissions and an event tap the OS can disable.
// Linked in, a fault there takes the memory store and any in-flight plan with
// it. As a child, it is an event this file observes and reports.
package sys

import (
	"bufio"
	"errors"
	"fmt"
	"io"
	"log"
	"os"
	"os/exec"
	"sync"
	"time"

	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	"github.com/azuredrive/aether/backend/config"
	"github.com/azuredrive/aether/backend/sys/pb"
)

// SidecarOptions are the supervision knobs. The zero value uses config's.
type SidecarOptions struct {
	StartTimeout   time.Duration
	RestartBackoff time.Duration
	MaxRestarts    int
	// HealthyResetAfter is how long a (re)started sidecar has to stay up
	// before its restart count is forgiven. Without this, restarts only ever
	// accumulates, and five crashes spread over hours of otherwise-healthy
	// runtime would permanently stop the supervisor from restarting.
	HealthyResetAfter time.Duration
	// Env is appended to the child's environment. Tests use it; production
	// leaves it nil.
	Env []string
	// OnCrash fires when the child dies unexpectedly. The worker uses it to
	// abort an in-flight run rather than resuming one whose executor vanished.
	OnCrash func(error)
}

func (o SidecarOptions) withDefaults() SidecarOptions {
	if o.StartTimeout == 0 {
		o.StartTimeout = config.SidecarStartTimeout
	}
	if o.RestartBackoff == 0 {
		o.RestartBackoff = config.SidecarRestartBackoff
	}
	if o.MaxRestarts == 0 {
		o.MaxRestarts = config.SidecarMaxRestarts
	}
	if o.HealthyResetAfter == 0 {
		o.HealthyResetAfter = 60 * time.Second
	}
	return o
}

// exitSignal is closed exactly once, by the one goroutine that calls
// cmd.Wait() for a given child. Both watch and Stop need to know when the
// child has actually been reaped; a channel that is closed rather than sent
// on lets both observe it without racing each other for the single value, and
// without either of them calling Wait() a second time.
type exitSignal struct {
	done chan struct{}
	err  error
}

// Sidecar is a running aether-sys child and the connection to it.
type Sidecar struct {
	binary  string
	opts    SidecarOptions
	socket  string
	runtime string // the directory holding the socket, removed on Stop

	mu       sync.Mutex
	cmd      *exec.Cmd
	exit     *exitSignal
	stdin    io.WriteCloser // held open for the child's parent-death watchdog; see spawn
	conn     *grpc.ClientConn
	apps     pb.AppsClient
	stopping bool
	running  bool
	restarts int
}

// StartSidecar spawns binary, waits for its readiness line, and dials.
func StartSidecar(binary string, opts SidecarOptions) (*Sidecar, error) {
	if _, err := os.Stat(binary); err != nil {
		// Naming the path is the difference between an actionable message and
		// a user staring at "failed to start".
		return nil, fmt.Errorf("aether-sys binary not found at %s: %w", binary, err)
	}

	runtime, err := os.MkdirTemp("", "aether-sys-")
	if err != nil {
		return nil, fmt.Errorf("create runtime dir: %w", err)
	}
	if err := os.Chmod(runtime, 0o700); err != nil {
		os.RemoveAll(runtime)
		return nil, fmt.Errorf("restrict runtime dir: %w", err)
	}

	s := &Sidecar{
		binary:  binary,
		opts:    opts.withDefaults(),
		runtime: runtime,
		socket:  sidecarAddr(runtime),
	}
	if err := s.spawn(); err != nil {
		os.RemoveAll(runtime)
		return nil, err
	}
	return s, nil
}

// SocketPath is the transport address this sidecar listens on — a Unix
// domain socket path on unix, a named pipe on Windows.
func (s *Sidecar) SocketPath() string { return s.socket }

// Apps is the application service client.
func (s *Sidecar) Apps() pb.AppsClient {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.apps
}

// Voice is the voice service client.
func (s *Sidecar) Voice() pb.VoiceClient {
	s.mu.Lock()
	defer s.mu.Unlock()
	return pb.NewVoiceClient(s.conn)
}

// Health is the health-check service client.
func (s *Sidecar) Health() pb.HealthClient {
	s.mu.Lock()
	defer s.mu.Unlock()
	return pb.NewHealthClient(s.conn)
}

// Running reports whether the child process is alive.
//
// Backed by a mutex-guarded bool rather than cmd.ProcessState: cmd.Wait() runs
// exactly once, in spawn's own reap goroutine, and both watch and Stop learn
// of that exit by observing exitSignal — never by reaping a second time. A
// second call to cmd.Process.Wait() races the first under -race and can
// observe ProcessState before it is set.
func (s *Sidecar) Running() bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.running
}

func (s *Sidecar) spawn() error {
	cmd := exec.Command(s.binary, "--socket", s.socket)
	cmd.Env = append(os.Environ(), s.opts.Env...)
	cmd.Stderr = os.Stderr

	stdout, err := cmd.StdoutPipe()
	if err != nil {
		return fmt.Errorf("pipe sidecar stdout: %w", err)
	}
	// The write end the sidecar's parent-death watchdog relies on: without an
	// explicit Stdin, exec.Cmd connects the child's stdin to /dev/null, which
	// reads as an immediate EOF and would make the watchdog fire the instant
	// the child starts. Held open (never closed except by Stop, or by this
	// process dying) so the read end only sees EOF when it is actually meant
	// to: this process is gone.
	stdin, err := cmd.StdinPipe()
	if err != nil {
		return fmt.Errorf("pipe sidecar stdin: %w", err)
	}
	if err := cmd.Start(); err != nil {
		return fmt.Errorf("start %s: %w", s.binary, err)
	}

	// The single reap: this goroutine is the only caller of cmd.Wait() for
	// this child, ever. watch and Stop both learn of the exit by waiting on
	// es.done instead.
	es := &exitSignal{done: make(chan struct{})}
	go func() {
		es.err = cmd.Wait()
		close(es.done)
	}()

	// Two things can happen while waiting: the line arrives, or the child dies.
	// Watching for both is what makes a death during launch immediate rather
	// than a full timeout — the distinction a dial-and-retry loop cannot draw.
	ready := make(chan error, 1)
	go func() {
		scanner := bufio.NewScanner(stdout)
		if scanner.Scan() {
			if line := scanner.Text(); line == "ready" {
				ready <- nil
				return
			} else {
				ready <- fmt.Errorf("expected \"ready\", got %q", line)
				return
			}
		}
		ready <- errors.New("sidecar closed stdout without announcing ready")
	}()

	select {
	case err := <-ready:
		if err != nil {
			_ = cmd.Process.Kill()
			return err
		}
	case <-es.done:
		return fmt.Errorf("sidecar exited during startup: %w", es.err)
	case <-time.After(s.opts.StartTimeout):
		_ = cmd.Process.Kill()
		return fmt.Errorf("sidecar did not announce ready within %s", s.opts.StartTimeout)
	}

	conn, err := dialSidecar(s.socket)
	if err != nil {
		_ = cmd.Process.Kill()
		return fmt.Errorf("dial sidecar: %w", err)
	}

	// spawn is the only place that actually knows whether the child it just
	// started should be kept: a Stop() that lands between watch()'s pre-check
	// and this point would otherwise see only the old, already-dead cmd, tear
	// down the runtime directory, and return — while this child goes on to be
	// registered as s.cmd with nobody left holding a reference to it. That is
	// an orphaned process holding Accessibility permission, the exact failure
	// this whole child-process design exists to prevent. So the check and the
	// commit happen under the same lock: if Stop() got there first, this child
	// is killed here rather than published.
	s.mu.Lock()
	if s.stopping {
		s.mu.Unlock()
		_ = conn.Close()
		_ = stdin.Close()
		_ = cmd.Process.Kill()
		<-es.done // still exactly one reap for this generation
		return errors.New("sidecar stopping; not restarting")
	}
	s.cmd = cmd
	s.exit = es
	s.stdin = stdin
	s.conn = conn
	s.apps = pb.NewAppsClient(conn)
	s.running = true
	s.mu.Unlock()

	go s.watch(cmd, es)
	go s.resetRestartsIfHealthy(cmd)
	return nil
}

// resetRestartsIfHealthy forgives past restarts once cmd has stayed up long
// enough to call it healthy (SidecarOptions.HealthyResetAfter), rather than
// letting failures from hours ago count against MaxRestarts forever. This
// doesn't need to be sophisticated — just not "never resets, ever".
func (s *Sidecar) resetRestartsIfHealthy(cmd *exec.Cmd) {
	time.Sleep(s.opts.HealthyResetAfter)
	s.mu.Lock()
	defer s.mu.Unlock()
	// cmd != s.cmd means this generation already exited (and possibly was
	// replaced) before reaching the healthy mark; nothing to forgive.
	if s.cmd == cmd && s.running {
		s.restarts = 0
	}
}

// watch reports an unexpected exit and restarts, up to MaxRestarts.
func (s *Sidecar) watch(cmd *exec.Cmd, es *exitSignal) {
	<-es.done
	err := es.err

	// stopping here is a best-effort early-out, not the guarantee: it can only
	// narrow the window before the restart below, never close it. spawn()'s own
	// stopping check, taken under the same lock as the commit of s.cmd, is what
	// actually prevents a restarted child from being orphaned by a concurrent
	// Stop().
	s.mu.Lock()
	if s.stopping || s.cmd != cmd {
		s.mu.Unlock()
		return
	}
	s.running = false
	s.restarts++
	attempt := s.restarts
	limit := s.opts.MaxRestarts
	if s.conn != nil {
		_ = s.conn.Close()
	}
	if s.stdin != nil {
		_ = s.stdin.Close()
	}
	s.mu.Unlock()

	crash := fmt.Errorf("aether-sys exited: %w", err)
	log.Printf("[aether] %v", crash)
	if s.opts.OnCrash != nil {
		// The worker aborts the in-flight run here. The steps already taken
		// happened; the ones remaining were computed against a screen state
		// that no longer holds.
		s.opts.OnCrash(crash)
	}

	if attempt > limit {
		log.Printf("[aether] aether-sys died %d times; not restarting", attempt)
		return
	}
	time.Sleep(s.opts.RestartBackoff)

	s.mu.Lock()
	stopping := s.stopping
	s.mu.Unlock()
	if stopping {
		return
	}
	if err := s.spawn(); err != nil {
		log.Printf("[aether] restarting aether-sys failed: %v", err)
	}
}

// Stop shuts the child down and removes the socket.
//
// The child must never outlive the parent: an orphaned process holding
// Accessibility permission is the failure users notice and remember.
//
// Stop never calls cmd.Process.Wait() or cmd.Wait() itself — that would be a
// second reap racing the one already running in spawn's goroutine. Instead it
// waits on the same exitSignal that watch waits on; closing a channel, unlike
// sending on it, can be observed by more than one receiver.
func (s *Sidecar) Stop() error {
	s.mu.Lock()
	s.stopping = true
	cmd, conn, es, stdin := s.cmd, s.conn, s.exit, s.stdin
	s.mu.Unlock()

	if conn != nil {
		_ = conn.Close()
	}
	if stdin != nil {
		_ = stdin.Close()
	}
	if cmd != nil && cmd.Process != nil {
		_ = cmd.Process.Signal(os.Interrupt)
		if es != nil {
			select {
			case <-es.done:
			case <-time.After(2 * time.Second):
				_ = cmd.Process.Kill()
				<-es.done
			}
		}
	}

	s.mu.Lock()
	s.running = false
	s.mu.Unlock()

	return os.RemoveAll(s.runtime)
}

// deniedByStatus reports whether err is a gRPC permission refusal.
//
// Denied() in applescript.go already answers this for the AppleScript path;
// this is the same question asked of the sidecar, so the permission messaging
// is identical whichever side refused.
func deniedByStatus(err error) bool {
	return status.Code(err) == codes.PermissionDenied
}
