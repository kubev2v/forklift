//go:build !linux

package main

import "os/exec"

// setPdeathsig is a no-op: Pdeathsig is Linux-only. nbd-orchestrator ships
// in a Linux appliance; on other platforms the child is not tied to the
// parent's lifetime.
func setPdeathsig(cmd *exec.Cmd) {}
