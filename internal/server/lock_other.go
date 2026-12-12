//go:build !unix

package server

import "os"

func acquireDaemonLock(string) (*os.File, error) {
	return nil, nil
}
