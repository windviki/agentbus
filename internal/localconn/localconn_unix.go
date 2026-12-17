//go:build unix

// Package localconn provides the daemon's local JSON-lines transport.
package localconn

import (
	"context"
	"net"
	"os"
	"path/filepath"
	"strings"
	"time"
)

func Path(home string) string { return filepath.Join(home, "bus.sock") }

func ValidAddress(address string) bool {
	return strings.HasPrefix(address, "/")
}

func Listen(home string) (net.Listener, error) {
	return net.Listen("unix", Path(home))
}

func Dial(home string, timeout time.Duration) (net.Conn, error) {
	return net.DialTimeout("unix", Path(home), timeout)
}

func DialAddress(ctx context.Context, address string) (net.Conn, error) {
	return (&net.Dialer{}).DialContext(ctx, "unix", address)
}

func Cleanup(home string) error {
	err := os.Remove(Path(home))
	if os.IsNotExist(err) {
		return nil
	}
	return err
}
