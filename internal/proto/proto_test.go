package proto

import (
	"encoding/json"
	"strings"
	"testing"

	"github.com/windviki/agentbus/internal/bus"
)

func TestRequestRoundTripAndOmitEmpty(t *testing.T) {
	// Legacy minimal request omits all new fields.
	minReq := Request{Op: "ping"}
	raw, err := json.Marshal(minReq)
	if err != nil {
		t.Fatal(err)
	}
	s := string(raw)
	for _, absent := range []string{"repo", "global", "path", "max_idle_sec"} {
		if strings.Contains(s, absent) {
			t.Fatalf("minimal request unexpectedly serialized %q: %s", absent, s)
		}
	}

	// New v0.4 fields round-trip cleanly.
	full := Request{
		Op:         "send",
		ID:         "sid:1",
		To:         "all",
		Body:       "hello",
		Kind:       bus.KindNotice,
		Repo:       "/home/coder/proj/.git",
		Global:     true,
		Path:       "/home/coder/proj/main.go",
		MaxIdleSec: 3600,
	}
	data, err := json.Marshal(full)
	if err != nil {
		t.Fatal(err)
	}
	var decoded Request
	if err := json.Unmarshal(data, &decoded); err != nil {
		t.Fatal(err)
	}
	if decoded.Repo != full.Repo || decoded.Global != full.Global || decoded.Path != full.Path || decoded.MaxIdleSec != full.MaxIdleSec {
		t.Fatalf("round-trip mismatch: got %+v, want %+v", decoded, full)
	}

	// Legacy JSON payload without new fields still unmarshals with zero defaults.
	legacyJSON := `{"op":"send","id":"sid:1","to":"bob","body":"hi"}`
	var legacy Request
	if err := json.Unmarshal([]byte(legacyJSON), &legacy); err != nil {
		t.Fatal(err)
	}
	if legacy.Global || legacy.Repo != "" || legacy.Path != "" || legacy.MaxIdleSec != 0 {
		t.Fatalf("legacy decode had unexpected non-zero fields: %+v", legacy)
	}
}

func TestResponseRoundTripAndOmitEmpty(t *testing.T) {
	// Minimal response omits new zero fields.
	minResp := Response{Ok: true}
	raw, err := json.Marshal(minResp)
	if err != nil {
		t.Fatal(err)
	}
	s := string(raw)
	for _, absent := range []string{"pruned", "skipped", "overlaps"} {
		if strings.Contains(s, absent) {
			t.Fatalf("minimal response unexpectedly serialized %q: %s", absent, s)
		}
	}

	// Full response with v0.4 fields round-trips cleanly.
	full := Response{
		Ok:         true,
		MsgID:      "m1",
		Recipients: 2,
		Skipped:    3,
		Pruned:     15,
		Overlaps: []FileOverlap{
			{Session: "alice", Agent: "antigravity", Path: "/work/app.go", AgeSec: 42},
		},
	}
	data, err := json.Marshal(full)
	if err != nil {
		t.Fatal(err)
	}
	var decoded Response
	if err := json.Unmarshal(data, &decoded); err != nil {
		t.Fatal(err)
	}
	if decoded.Pruned != 15 || decoded.Skipped != 3 || len(decoded.Overlaps) != 1 {
		t.Fatalf("round-trip mismatch: %+v", decoded)
	}
	got := decoded.Overlaps[0]
	if got.Session != "alice" || got.Agent != "antigravity" || got.Path != "/work/app.go" || got.AgeSec != 42 {
		t.Fatalf("overlap mismatch: %+v", got)
	}
}

func TestDeliveryBusConversion(t *testing.T) {
	d := Delivery{Driver: "claude", Address: "/tmp/s.sock", NativeID: "sid:1", Wake: "urgent", Token: "tok"}
	bd := d.Bus()
	if bd.Driver != d.Driver || bd.Address != d.Address || bd.NativeID != d.NativeID || bd.Wake != d.Wake || bd.Token != d.Token {
		t.Fatalf("Delivery.Bus mismatch: %+v", bd)
	}
}
