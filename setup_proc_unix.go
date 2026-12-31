//go:build unix

package main

import (
	"os/exec"
	"syscall"
)

// configureCommandGroup places the child in its own process group so a timeout
// terminates grandchild processes (such as pnpm spawned by `dsh plugin add`)
// instead of leaving them holding stdout/stderr pipes open.
func configureCommandGroup(cmd *exec.Cmd) {
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	cmd.Cancel = func() error {
		if cmd.Process == nil {
			return nil
		}
		if err := syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL); err != nil {
			return cmd.Process.Kill()
		}
		return nil
	}
}
