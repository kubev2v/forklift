//go:build linux

package main

import (
	"os/exec"
	"syscall"
)

// setPdeathsig makes the child die with its parent so nbdkit exports don't
// outlive the orchestrator. Pdeathsig only exists on Linux.
func setPdeathsig(cmd *exec.Cmd) {
	cmd.SysProcAttr = &syscall.SysProcAttr{Pdeathsig: syscall.SIGKILL}
}
