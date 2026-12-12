//go:build unix

package server

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"syscall"
)

// acquireDaemonLock takes a non-blocking exclusive flock on daemon.lock to
// serialize Run() startup (manual serve vs auto-spawn) without interfering
// with client.EnsureRunning()'s spawn.lock.
func acquireDaemonLock(home string) (*os.File, error) {
	lockPath := filepath.Join(home, "daemon.lock")
	f, err := os.OpenFile(lockPath, os.O_CREATE|os.O_RDWR, 0o600)
	if err != nil {
		return nil, err
	}
	if err := syscall.Flock(int(f.Fd()), syscall.LOCK_EX|syscall.LOCK_NB); err != nil {
		_ = f.Close()
		if errors.Is(err, syscall.EWOULDBLOCK) || errors.Is(err, syscall.EAGAIN) {
			return nil, fmt.Errorf("agentbus daemon already running")
		}
		return nil, err
	}
	return f, nil
}
