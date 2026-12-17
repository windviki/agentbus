//go:build !unix && !windows

package server

import "os"

func acquireDaemonLock(string) (*os.File, error) {
	return nil, nil
}
