package localconn

import (
	"context"
	"encoding/json"
	"testing"
	"time"
)

func TestListenDialRoundTrip(t *testing.T) {
	home := t.TempDir()
	ln, err := Listen(home)
	if err != nil {
		t.Fatal(err)
	}
	defer ln.Close()
	go func() {
		conn, err := ln.Accept()
		if err != nil {
			return
		}
		defer conn.Close()
		var request map[string]string
		if json.NewDecoder(conn).Decode(&request) == nil {
			_ = json.NewEncoder(conn).Encode(map[string]string{"echo": request["value"]})
		}
	}()
	conn, err := Dial(home, 2*time.Second)
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	if err := json.NewEncoder(conn).Encode(map[string]string{"value": "windows-and-unix"}); err != nil {
		t.Fatal(err)
	}
	var response map[string]string
	if err := json.NewDecoder(conn).Decode(&response); err != nil {
		t.Fatal(err)
	}
	if response["echo"] != "windows-and-unix" {
		t.Fatalf("response = %+v", response)
	}
}

func TestDialAddressUsesNativeTransport(t *testing.T) {
	home := t.TempDir()
	ln, err := Listen(home)
	if err != nil {
		t.Fatal(err)
	}
	defer ln.Close()
	go func() {
		conn, err := ln.Accept()
		if err == nil {
			_ = conn.Close()
		}
	}()
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	conn, err := DialAddress(ctx, Path(home))
	if err != nil {
		t.Fatal(err)
	}
	_ = conn.Close()
}

func TestValidAddress(t *testing.T) {
	if !ValidAddress(Path(t.TempDir())) {
		t.Fatal("ValidAddress rejected localconn.Path")
	}
	for _, bad := range []string{"", "bus.sock", "relative/path.sock"} {
		if ValidAddress(bad) {
			t.Errorf("ValidAddress(%q) = true, want false", bad)
		}
	}
}
