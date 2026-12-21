//go:build unix

// Package localconn provides the daemon's local JSON-lines transport.
package localconn

import (
	"context"
	"crypto/sha256"
	"fmt"
	"net"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"time"
)

// maxUnixSocketPath is the maximum path length (excluding the trailing NUL)
// accepted by bind(2) / connect(2) in sockaddr_un.sun_path: 103 bytes on macOS
// / BSD and 107 bytes on Linux.
var maxUnixSocketPath = len(syscall.RawSockaddrUnix{}.Path) - 1

func directPath(home string) string { return filepath.Join(home, "bus.sock") }

// Path returns the Unix domain socket path for home. When both <home>/bus.sock
// and its canonicalized form fit within the OS sockaddr_un.sun_path limit,
// <home>/bus.sock is used directly; otherwise a deterministic short path in a
// private per-user directory under /tmp is used so long AGENTBUS_HOME or macOS
// $TMPDIR paths never fail bind(2) with EINVAL or split across symlink aliases
// such as /var vs /private/var.
func Path(home string) string {
	direct := directPath(home)
	abs, err := filepath.Abs(home)
	if err != nil {
		abs = filepath.Clean(home)
	}
	canonical := canonicalUnixPath(abs)
	if len(direct) <= maxUnixSocketPath && len(directPath(canonical)) <= maxUnixSocketPath {
		return direct
	}
	sum := sha256.Sum256([]byte(canonical))
	return filepath.Join("/tmp", fmt.Sprintf("ab-%d-%x", os.Getuid(), sum[:8]), "bus.sock")
}

func isFallbackPath(home, sock string) bool {
	return sock != directPath(home)
}

// canonicalUnixPath resolves symlinks along the longest existing prefix of p
// so equivalent paths like /tmp/... and /private/tmp/... map to the same
// fallback socket even before the leaf directory exists.
func canonicalUnixPath(p string) string {
	p = filepath.Clean(p)
	cur := p
	var tail []string
	for {
		if _, err := os.Lstat(cur); err == nil {
			resolved := cur
			if eval, err := filepath.EvalSymlinks(cur); err == nil && eval != "" {
				resolved = eval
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

func ensurePrivateDir(dir string) error {
	if err := os.Mkdir(dir, 0o700); err != nil && !os.IsExist(err) {
		return err
	}
	info, err := os.Lstat(dir)
	if err != nil {
		return err
	}
	if info.Mode()&os.ModeSymlink != 0 || !info.IsDir() {
		return fmt.Errorf("socket directory %s is not a real directory", dir)
	}
	if st, ok := info.Sys().(*syscall.Stat_t); ok && int(st.Uid) != os.Getuid() {
		return fmt.Errorf("socket directory %s is owned by uid %d, want %d", dir, st.Uid, os.Getuid())
	}
	return os.Chmod(dir, 0o700)
}

func ValidAddress(address string) bool {
	return strings.HasPrefix(address, "/")
}

func Listen(home string) (net.Listener, error) {
	sock := Path(home)
	if isFallbackPath(home, sock) {
		if err := ensurePrivateDir(filepath.Dir(sock)); err != nil {
			return nil, err
		}
	}
	return net.Listen("unix", sock)
}

func Dial(home string, timeout time.Duration) (net.Conn, error) {
	return net.DialTimeout("unix", Path(home), timeout)
}

func DialAddress(ctx context.Context, address string) (net.Conn, error) {
	return (&net.Dialer{}).DialContext(ctx, "unix", address)
}

func Cleanup(home string) error {
	sock := Path(home)
	err := os.Remove(sock)
	if isFallbackPath(home, sock) {
		_ = os.Remove(filepath.Dir(sock))
	}
	if os.IsNotExist(err) {
		return nil
	}
	return err
}
