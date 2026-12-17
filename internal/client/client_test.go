package client

import (
	"encoding/json"
	"net"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/windviki/agentbus/internal/localconn"
	"github.com/windviki/agentbus/internal/proto"
)

func TestAliveAndCallRoundTrip(t *testing.T) {
	home := t.TempDir()
	if Alive(home) {
		t.Fatal("Alive should be false before socket exists")
	}

	ln, err := localconn.Listen(home)
	if err != nil {
		t.Fatal(err)
	}
	defer ln.Close()

	go func() {
		for {
			c, err := ln.Accept()
			if err != nil {
				return
			}
			go func(conn net.Conn) {
				defer conn.Close()
				var req proto.Request
				if err := json.NewDecoder(conn).Decode(&req); err != nil {
					return
				}
				_ = json.NewEncoder(conn).Encode(proto.Response{
					Ok:      true,
					Version: "0.4.0",
					Name:    req.Op,
				})
			}(c)
		}
	}()

	if !Alive(home) {
		t.Fatal("Alive should be true when daemon socket is listening")
	}
	resp, err := Call(home, false, proto.Request{Op: "ping"})
	if err != nil {
		t.Fatalf("Call: %v", err)
	}
	if !resp.Ok || resp.Version != "0.4.0" || resp.Name != "ping" {
		t.Fatalf("unexpected response: %+v", resp)
	}
}

func TestCallWithoutAutoStartErrorsWhenDown(t *testing.T) {
	home := t.TempDir()
	_, err := Call(home, false, proto.Request{Op: "ping"})
	if err == nil || !strings.Contains(err.Error(), "daemon not running") {
		t.Fatalf("expected daemon not running error, got %v", err)
	}
}

func TestCallPreservesEnsureRunningError(t *testing.T) {
	// Make home a regular file so os.MkdirAll inside EnsureRunning fails with
	// a distinct "not a directory" / file-exists error instead of ENOENT from dial.
	dir := t.TempDir()
	homeFile := filepath.Join(dir, "not-a-dir")
	if err := os.WriteFile(homeFile, []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
	_, err := Call(homeFile, true, proto.Request{Op: "ping"})
	if err == nil {
		t.Fatal("expected error when home is a regular file")
	}
	if !strings.Contains(err.Error(), "daemon unreachable") {
		t.Fatalf("expected daemon unreachable wrapper, got %v", err)
	}
	// Must preserve EnsureRunning's mkdir error (not the initial dial error).
	if strings.Contains(err.Error(), "connect: ") {
		t.Fatalf("Call returned stale initial dial error instead of EnsureRunning error: %v", err)
	}
}
