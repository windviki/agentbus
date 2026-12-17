//go:build !unix && !windows

package localconn

import (
	"context"
	"fmt"
	"net"
	"strings"
	"time"
)

func Path(home string) string { return home + "/bus.sock" }

func ValidAddress(address string) bool {
	return strings.HasPrefix(address, "/")
}

func Listen(string) (net.Listener, error) {
	return nil, fmt.Errorf("local socket transport is unsupported on this platform")
}

func Dial(string, time.Duration) (net.Conn, error) {
	return nil, fmt.Errorf("local socket transport is unsupported on this platform")
}

func DialAddress(context.Context, string) (net.Conn, error) {
	return nil, fmt.Errorf("local socket transport is unsupported on this platform")
}

func Cleanup(string) error { return nil }
