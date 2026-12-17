//go:build windows

// Package localconn provides the daemon's local JSON-lines transport.
package localconn

import (
	"context"
	"crypto/sha256"
	"fmt"
	"net"
	"os/user"
	"path/filepath"
	"strings"
	"time"

	"github.com/Microsoft/go-winio"
)

func Path(home string) string {
	abs, err := filepath.Abs(home)
	if err != nil {
		abs = filepath.Clean(home)
	}
	key := strings.ToLower(abs)
	sum := sha256.Sum256([]byte(key))
	return fmt.Sprintf(`\\.\pipe\agentbus-%x`, sum[:16])
}

func Listen(home string) (net.Listener, error) {
	current, err := user.Current()
	if err != nil || current.Uid == "" {
		return nil, fmt.Errorf("determine Windows user SID for named pipe ACL: %w", err)
	}
	config := &winio.PipeConfig{
		SecurityDescriptor: "D:P(A;;GA;;;" + current.Uid + ")",
		InputBufferSize:    256 * 1024,
		OutputBufferSize:   256 * 1024,
	}
	return winio.ListenPipe(Path(home), config)
}

func Dial(home string, timeout time.Duration) (net.Conn, error) {
	ctx, cancel := context.WithTimeout(context.Background(), timeout)
	defer cancel()
	return winio.DialPipeContext(ctx, Path(home))
}

func DialAddress(ctx context.Context, address string) (net.Conn, error) {
	lower := strings.ToLower(address)
	if strings.HasPrefix(lower, `\\.\pipe\`) || strings.HasPrefix(lower, `\\?\pipe\`) {
		return winio.DialPipeContext(ctx, address)
	}
	return (&net.Dialer{}).DialContext(ctx, "unix", address)
}

func Cleanup(string) error { return nil }
