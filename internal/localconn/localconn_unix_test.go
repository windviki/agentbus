//go:build unix

package localconn

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestUnixShortAndLongHomePaths(t *testing.T) {
	// Short path stays directly inside home.
	shortHome := "/tmp/ab-short"
	if got := Path(shortHome); got != filepath.Join(shortHome, "bus.sock") {
		t.Fatalf("short Path(%q) = %q, want direct bus.sock", shortHome, got)
	}

	// Long path exceeding sockaddr_un.sun_path limit automatically uses a
	// short per-user fallback under /tmp and cleans up its fallback directory.
	base := t.TempDir()
	longHome := filepath.Join(base, strings.Repeat("segment-", 16), "agentbus-home")
	if err := os.MkdirAll(longHome, 0o700); err != nil {
		t.Fatal(err)
	}
	if len(directPath(longHome)) <= maxUnixSocketPath {
		t.Fatalf("test setup error: directPath length %d <= %d", len(directPath(longHome)), maxUnixSocketPath)
	}

	sock := Path(longHome)
	if len(sock) > maxUnixSocketPath {
		t.Fatalf("fallback Path(%q) length %d exceeds limit %d: %q", longHome, len(sock), maxUnixSocketPath, sock)
	}
	if !isFallbackPath(longHome, sock) {
		t.Fatalf("expected fallback socket path for %q, got %q", longHome, sock)
	}

	// A symlink pointing at the same long home must map to the exact same socket.
	linkHome := filepath.Join(base, strings.Repeat("alias-", 18), "link")
	if err := os.MkdirAll(filepath.Dir(linkHome), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(longHome, linkHome); err != nil {
		t.Fatal(err)
	}
	if got := Path(linkHome); got != sock {
		t.Fatalf("symlink Path(%q) = %q, want %q", linkHome, got, sock)
	}

	// Listen / Dial / DialAddress round-trip over the fallback socket.
	ln, err := Listen(longHome)
	if err != nil {
		t.Fatalf("Listen(longHome): %v", err)
	}
	defer func() {
		_ = ln.Close()
		_ = Cleanup(longHome)
	}()

	go func() {
		conn, err := ln.Accept()
		if err != nil {
			return
		}
		defer conn.Close()
		var req map[string]string
		if json.NewDecoder(conn).Decode(&req) == nil {
			_ = json.NewEncoder(conn).Encode(map[string]string{"ok": req["msg"]})
		}
	}()

	conn, err := Dial(linkHome, 2*time.Second)
	if err != nil {
		t.Fatalf("Dial(linkHome): %v", err)
	}
	if err := json.NewEncoder(conn).Encode(map[string]string{"msg": "long-path-ok"}); err != nil {
		_ = conn.Close()
		t.Fatal(err)
	}
	var resp map[string]string
	if err := json.NewDecoder(conn).Decode(&resp); err != nil {
		_ = conn.Close()
		t.Fatal(err)
	}
	_ = conn.Close()
	if resp["ok"] != "long-path-ok" {
		t.Fatalf("resp = %+v", resp)
	}

	// DialAddress accepts Path(longHome).
	go func() {
		conn, err := ln.Accept()
		if err == nil {
			_ = conn.Close()
		}
	}()
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	c2, err := DialAddress(ctx, sock)
	if err != nil {
		t.Fatalf("DialAddress(%q): %v", sock, err)
	}
	_ = c2.Close()

	// Closing and cleaning up removes both the socket and the fallback dir.
	_ = ln.Close()
	if err := Cleanup(longHome); err != nil {
		t.Fatalf("Cleanup(longHome): %v", err)
	}
	if _, err := os.Stat(filepath.Dir(sock)); !os.IsNotExist(err) {
		t.Fatalf("fallback socket dir %s still exists after Cleanup: err=%v", filepath.Dir(sock), err)
	}
}

func TestUnixBoundarySymlinkAndPrivateDirSecurity(t *testing.T) {
	// A short symlink pointing to a long canonical target (> maxUnixSocketPath)
	// must agree with the canonical target on the fallback socket path.
	base := t.TempDir()
	longTarget := filepath.Join(base, strings.Repeat("deep-", 22), "bus-home")
	if err := os.MkdirAll(longTarget, 0o700); err != nil {
		t.Fatal(err)
	}
	shortAliasDir, err := os.MkdirTemp("/tmp", "ab-a-")
	if err != nil {
		t.Fatal(err)
	}
	defer os.RemoveAll(shortAliasDir)
	shortAlias := filepath.Join(shortAliasDir, "h")
	if err := os.Symlink(longTarget, shortAlias); err != nil {
		t.Fatal(err)
	}
	if len(directPath(shortAlias)) > maxUnixSocketPath {
		t.Fatalf("shortAlias direct path unexpectedly long: %q", directPath(shortAlias))
	}
	if got, want := Path(shortAlias), Path(longTarget); got != want {
		t.Fatalf("boundary symlink Path(%q) = %q, want %q", shortAlias, got, want)
	}

	// ensurePrivateDir must reject symlinks instead of following them.
	targetDir := filepath.Join(base, "real-dir")
	if err := os.MkdirAll(targetDir, 0o700); err != nil {
		t.Fatal(err)
	}
	symlinkDir := filepath.Join(base, "sym-dir")
	if err := os.Symlink(targetDir, symlinkDir); err != nil {
		t.Fatal(err)
	}
	if err := ensurePrivateDir(symlinkDir); err == nil {
		t.Fatal("ensurePrivateDir accepted a symlink")
	}
}
