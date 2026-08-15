//go:build !windows

package dispatch

import (
	"os/exec"
	"syscall"
)

// Process-group handling, which is the only part of running a shell command
// that differs by platform.
//
// The Python original expressed the same split as a try/except around
// os.killpg: on a system without process groups it fell back to killing the
// leader alone. Here the fallback is a separate file, so neither branch can
// silently compile into the wrong platform.

func shellCommand(command string) *exec.Cmd {
	return exec.Command("/bin/sh", "-c", command)
}

func setProcessGroup(cmd *exec.Cmd) {
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
}

func killProcessGroup(cmd *exec.Cmd) {
	// The negative pid signals the whole group — the reason Setpgid is set.
	// Killing only the leader leaves its children running and holding pipes.
	if err := syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL); err != nil {
		// It exited between the check and the signal, which is not a failure.
		_ = cmd.Process.Kill()
	}
}
