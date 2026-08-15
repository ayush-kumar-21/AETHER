//go:build windows

package dispatch

import "os/exec"

// Windows has no process groups in the POSIX sense, so a timed-out command's
// children outlive it. Killing the leader is the best available, which is
// exactly what the Python original fell back to.

func shellCommand(command string) *exec.Cmd {
	return exec.Command("cmd", "/C", command)
}

func setProcessGroup(*exec.Cmd) {}

func killProcessGroup(cmd *exec.Cmd) {
	_ = cmd.Process.Kill()
}
