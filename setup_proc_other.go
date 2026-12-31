//go:build !unix

package main

import "os/exec"

func configureCommandGroup(cmd *exec.Cmd) {
	// Default exec.CommandContext cancellation kills the direct process;
	// cmd.WaitDelay still bounds pipe draining if a grandchild lingers.
}
