//go:build windows

// Package localconn provides the daemon's local JSON-lines transport.
package localconn

import (
	"context"
	"crypto/sha256"
	"errors"
	"fmt"
	"net"
	"os"
	"os/user"
	"path/filepath"
	"strings"
	"time"

	"github.com/Microsoft/go-winio"
	"github.com/windviki/agentbus/internal/pathutil"
	"golang.org/x/sys/windows"
)

func Path(home string) string {
	abs, err := filepath.Abs(home)
	if err != nil {
		abs = filepath.Clean(home)
	}
	abs = canonicalWindowsPath(abs)
	key := strings.ToLower(abs)
	sum := sha256.Sum256([]byte(key))
	return fmt.Sprintf(`\\.\pipe\agentbus-%x`, sum[:16])
}

func canonicalWindowsPath(p string) string {
	p = filepath.Clean(p)
	cur := p
	var tail []string
	for {
		if _, err := os.Lstat(cur); err == nil {
			resolved := cur
			if eval, err := filepath.EvalSymlinks(cur); err == nil && eval != "" {
				resolved = eval
			} else if long := getLongPathName(cur); long != "" {
				resolved = long
			}
			for i := len(tail) - 1; i >= 0; i-- {
				resolved = filepath.Join(resolved, tail[i])
			}
			return filepath.Clean(resolved)
		}
		parent := filepath.Dir(cur)
		if parent == cur {
			return p
		}
		tail = append(tail, filepath.Base(cur))
		cur = parent
	}
}

func getLongPathName(p string) string {
	ptr, err := windows.UTF16PtrFromString(p)
	if err != nil {
		return ""
	}
	buf := make([]uint16, 260)
	for {
		n, err := windows.GetLongPathName(ptr, &buf[0], uint32(len(buf)))
		if err != nil || n == 0 {
			return ""
		}
		if int(n) < len(buf) {
			return windows.UTF16ToString(buf[:n])
		}
		buf = make([]uint16, n+1)
	}
}

func isNamedPipe(address string) bool {
	lower := strings.ToLower(address)
	return strings.HasPrefix(lower, `\\.\pipe\`) || strings.HasPrefix(lower, `\\?\pipe\`)
}

func ValidAddress(address string) bool {
	return address != "" && (isNamedPipe(address) || pathutil.IsAbs(address))
}

func Listen(home string) (net.Listener, error) {
	current, err := user.Current()
	if err != nil {
		return nil, fmt.Errorf("determine Windows user SID for named pipe ACL: %w", err)
	}
	if current.Uid == "" {
		return nil, errors.New("determine Windows user SID for named pipe ACL: empty user SID")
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
	if isNamedPipe(address) {
		return winio.DialPipeContext(ctx, address)
	}
	return (&net.Dialer{}).DialContext(ctx, "unix", address)
}

func Cleanup(string) error { return nil }
