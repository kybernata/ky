//go:build !unix

package mcp

import "os/exec"

// The released Linux/macOS builds use owned process groups. Other source-build
// targets still close local pipes but can only guarantee direct-child cleanup.
func setProcessGroup(*exec.Cmd) {}

func signalProcessGroup(command *exec.Cmd, _ bool) {
	_ = command.Process.Kill()
}
