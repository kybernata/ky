//go:build !unix

package extension

import "os/exec"

// Only direct-child cleanup is supported on non-Unix source-build targets.
func setProcessGroup(*exec.Cmd) {}

func signalProcessGroup(command *exec.Cmd, _ bool) {
	_ = command.Process.Kill()
}
