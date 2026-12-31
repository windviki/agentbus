package server

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"github.com/windviki/agentbus/internal/bus"
	"github.com/windviki/agentbus/internal/config"
	"github.com/windviki/agentbus/internal/proto"
)

func TestAntigravityNativePushWakesTimerWaitingOnlyForRequestOrUrgent(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("shell script mock uses POSIX sh")
	}
	dir := t.TempDir()
	logFile := filepath.Join(dir, "pushed.log")
	mockBin := filepath.Join(dir, "mock-agentapi")
	script := `#!/bin/sh
printf '%s\n' "$*" >> "` + logFile + `"
printf '{"response":{"sendMessage":{"recipientId":"ok"}}}\n'
`
	if err := os.WriteFile(mockBin, []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("AGENTBUS_AGENTAPI_BIN", mockBin)

	s := newTestServer(t)
	s.dispatch(&proto.Request{Op: "register", ID: "sid:a", Want: "alice", Agent: "antigravity", State: bus.StateWorking})
	s.dispatch(&proto.Request{
		Op: "register", ID: "sid:b", Want: "bob", Agent: "antigravity", State: bus.StateWorking,
		Delivery: &proto.Delivery{
			Driver: "antigravity", Address: "127.0.0.1:5387", NativeID: "sid:b",
			ProjectID: "proj-abc", Token: "csrf-tok",
		},
	})

	// 1. While bob is working, native push stays quiet (PreInvocation handles active turns).
	s.dispatch(&proto.Request{Op: "send", ID: "sid:a", To: "bob", Body: "active-turn msg", Kind: bus.KindRequest})
	s.flushNative()
	if _, err := os.Stat(logFile); err == nil {
		t.Fatal("working Antigravity session should not trigger native push")
	}
	// Consume active-turn message as PreInvocation would.
	ack := true
	polled, _ := s.dispatch(&proto.Request{Op: "poll", ID: "sid:b", Ack: &ack, State: bus.StateWorking})
	if len(polled.Messages) != 1 {
		t.Fatalf("expected active-turn poll to receive 1 message, got %d", len(polled.Messages))
	}

	// 2. Bob sets a timer and leaves its turn (Stop with fullyIdle=false -> StateIdle + Waiting:true).
	peek := false
	s.dispatch(&proto.Request{Op: "poll", ID: "sid:b", Ack: &peek, State: bus.StateIdle, Waiting: true})

	// 3. Ordinary chat does NOT wake bob.
	s.dispatch(&proto.Request{Op: "send", ID: "sid:a", To: "bob", Body: "fyi chat", Kind: bus.KindChat})
	s.flushNative()
	if _, err := os.Stat(logFile); err == nil {
		t.Fatal("ordinary chat must not wake timer-waiting Antigravity session")
	}

	// 4. Directed request wakes bob immediately with timer-safe framing.
	resp, _ := s.dispatch(&proto.Request{Op: "send", ID: "sid:a", To: "bob", Body: "need quick answer", Kind: bus.KindRequest})
	s.flushNative()
	raw, err := os.ReadFile(logFile)
	if err != nil {
		t.Fatalf("expected native wake invocation: %v", err)
	}
	pushed := string(raw)
	if !strings.Contains(pushed, "NOT your timer firing") || !strings.Contains(pushed, "need quick answer") {
		t.Fatalf("unexpected pushed wake content:\n%s", pushed)
	}
	if rcpt := s.b.Receipts(resp.MsgID)["bob"]; rcpt.State != bus.DeliveryAccepted || rcpt.Driver != "antigravity" {
		t.Fatalf("receipt = %+v", rcpt)
	}

	// 5. While held (paused), even urgent mail must NOT push/wake bob.
	beforeLen := len(raw)
	s.dispatch(&proto.Request{Op: "control", To: "bob", Action: "hold", Reason: "paused by human"})
	s.dispatch(&proto.Request{Op: "send", ID: "sid:a", To: "bob", Body: "urgent while held", Kind: bus.KindUrgent})
	s.flushNative()
	afterRaw, _ := os.ReadFile(logFile)
	if len(afterRaw) != beforeLen {
		t.Fatalf("held session must not be woken by native push")
	}
}

func TestControlAuthorityAndKimiNativeCancelAndSpawn(t *testing.T) {
	var cancelled bool
	var spawnedKimi bool
	kimiSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/api/v1/sessions/k1:cancel":
			cancelled = true
			_ = json.NewEncoder(w).Encode(map[string]any{"code": 0, "msg": "ok", "data": map[string]any{"cancelled": true}})
		case "/api/v1/sessions":
			spawnedKimi = true
			_ = json.NewEncoder(w).Encode(map[string]any{"code": 0, "msg": "ok", "data": map[string]any{"id": "k-spawned-1", "title": "New Kimi", "workspace_root": "/repo"}})
		case "/api/v1/sessions/k-spawned-1/prompts":
			_ = json.NewEncoder(w).Encode(map[string]any{"code": 0, "msg": "ok", "data": map[string]any{}})
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer kimiSrv.Close()

	var spawnedAgy bool
	agySrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/product.v1.ConversationService/CreateConversation" {
			spawnedAgy = true
			_ = json.NewEncoder(w).Encode(map[string]any{
				"conversation": map[string]any{
					"id": "agy-spawned-1", "metadata": map[string]any{"projectId": "proj-live"},
					"annotations": map[string]any{"title": "New Agy"}, "state": map[string]any{"runState": "RUN_STATE_RUNNING"},
				},
			})
			return
		}
		w.WriteHeader(http.StatusNotFound)
	}))
	defer agySrv.Close()

	s := newTestServer(t)
	s.dispatch(&proto.Request{Op: "register", ID: "sid:peer", Want: "peer", Agent: "antigravity", State: bus.StateWorking})
	s.dispatch(&proto.Request{
		Op: "register", ID: "sid:agy", Want: "agy1", Agent: "antigravity", Cwd: "/repo", State: bus.StateWorking,
		Delivery: &proto.Delivery{
			Driver: "antigravity", Address: strings.TrimPrefix(agySrv.URL, "http://"),
			NativeID: "sid:agy", ProjectID: "proj-live", Token: "csrf-live",
		},
	})
	s.dispatch(&proto.Request{
		Op: "register", ID: "sid:k1", Want: "kimi1", Agent: "kimi", Cwd: "/repo", State: bus.StateWorking,
		Delivery: &proto.Delivery{Driver: "kimi", Address: kimiSrv.URL, NativeID: "sid:k1", Token: "ktok"},
	})

	// Peer control & spawn are refused by default.
	resp, _ := s.dispatch(&proto.Request{Op: "control", ID: "sid:peer", To: "kimi1", Action: "stop"})
	if resp.Ok || !strings.Contains(resp.Error, "human authority") {
		t.Fatalf("expected peer control refusal, got %+v", resp)
	}
	resp, _ = s.dispatch(&proto.Request{Op: "spawn", ID: "sid:peer", Agent: "antigravity", Prompt: "hi"})
	if resp.Ok || !strings.Contains(resp.Error, "human authority") {
		t.Fatalf("expected peer spawn refusal, got %+v", resp)
	}

	// Human (ID == "") triggers native Kimi cancel cleanly.
	resp, _ = s.dispatch(&proto.Request{Op: "control", To: "kimi1", Action: "stop", Reason: "abort"})
	if !resp.Ok || !cancelled || resp.EffectiveMode != "native_cancel" {
		t.Fatalf("expected native_cancel, got resp=%+v cancelled=%v", resp, cancelled)
	}

	// Human host-native spawns for Antigravity and Kimi reuse live host credentials.
	resp, _ = s.dispatch(&proto.Request{Op: "spawn", Agent: "antigravity", Cwd: "/repo", Title: "New Agy", Prompt: "work"})
	if !resp.Ok || !spawnedAgy || resp.Spawned == nil || resp.Spawned.NativeID != "agy-spawned-1" {
		t.Fatalf("expected Antigravity spawn success, got %+v", resp)
	}
	resp, _ = s.dispatch(&proto.Request{Op: "spawn", Agent: "kimi", Cwd: "/repo", Title: "New Kimi", Prompt: "work"})
	if !resp.Ok || !spawnedKimi || resp.Spawned == nil || resp.Spawned.NativeID != "k-spawned-1" {
		t.Fatalf("expected Kimi spawn success, got %+v", resp)
	}

	// Unsupported host returns clear explanation.
	resp, _ = s.dispatch(&proto.Request{Op: "spawn", Agent: "claude-code", Prompt: "work"})
	if resp.Ok || !strings.Contains(resp.Error, "not supported") {
		t.Fatalf("expected unsupported spawn error, got %+v", resp)
	}

	// Hosts discovery reports Antigravity live with its project ID.
	hostsResp, _ := s.dispatch(&proto.Request{Op: "hosts"})
	if !hostsResp.Ok || len(hostsResp.Hosts) < 2 {
		t.Fatalf("unexpected hosts response: %+v", hostsResp)
	}
	foundAgy := false
	for _, h := range hostsResp.Hosts {
		if h.Agent == "antigravity" && h.Available && h.CanSpawn && len(h.Projects) == 1 && h.Projects[0] == "proj-live" {
			foundAgy = true
		}
	}
	if !foundAgy {
		t.Fatalf("expected live Antigravity host with proj-live, got %+v", hostsResp.Hosts)
	}

	// Opting into control.allow_peer allows peer control, while max_spawn_depth blocks nested subagent spawn.
	if _, _, err := config.SetKey(s.home, "", "control.allow_peer", "true"); err != nil {
		t.Fatal(err)
	}
	resp, _ = s.dispatch(&proto.Request{Op: "control", ID: "sid:peer", To: "agy1", Action: "hold"})
	if !resp.Ok || resp.Control == nil || resp.Control.Action != bus.ControlHold {
		t.Fatalf("expected peer hold after opt-in, got %+v", resp)
	}
	s.dispatch(&proto.Request{Op: "register", ID: "sid:sub", Want: "sub", Agent: "antigravity", Depth: 1, State: bus.StateWorking})
	resp, _ = s.dispatch(&proto.Request{Op: "spawn", ID: "sid:sub", Agent: "antigravity", Prompt: "recurse"})
	if resp.Ok || !strings.Contains(resp.Error, "depth limit") {
		t.Fatalf("expected max_spawn_depth refusal, got %+v", resp)
	}
}
