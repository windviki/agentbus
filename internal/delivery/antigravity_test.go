package delivery

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/windviki/agentbus/internal/bus"
)

func TestAntigravityShouldPushOnlyOutOfTurnAndValidatesLoopback(t *testing.T) {
	base := bus.Session{
		Name:    "bob",
		Agent:   "antigravity",
		Working: false,
		Waiting: true,
		Delivery: &bus.Delivery{
			Driver:   "antigravity",
			Address:  "127.0.0.1:5387",
			NativeID: "sid:conv-1234",
			Token:    "csrf-secret",
		},
	}
	if !CanPush(base) || !ShouldPush(base) {
		t.Fatalf("expected out-of-turn Antigravity session to be pushable")
	}
	working := base
	working.Working = true
	if !CanPush(working) || ShouldPush(working) {
		t.Fatalf("working Antigravity session should defer to PreInvocation instead of native push")
	}
	remote := base
	d := *base.Delivery
	d.Address = "192.168.1.50:5387"
	remote.Delivery = &d
	if CanPush(remote) {
		t.Fatalf("non-loopback Antigravity address must be rejected")
	}
	noTok := base
	d2 := *base.Delivery
	d2.Token = ""
	noTok.Delivery = &d2
	if CanPush(noTok) {
		t.Fatalf("Antigravity session without CSRF token must not be pushable")
	}
}

func TestAntigravityPushUsesAgentAPIWithoutAsUserAndStripsProxy(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("shell script mock uses POSIX sh")
	}
	dir := t.TempDir()
	outFile := filepath.Join(dir, "capture.txt")
	mockBin := filepath.Join(dir, "mock-agentapi")
	script := `#!/bin/sh
{
  printf 'ARGS:%s\n' "$*"
  printf 'LS=%s\n' "$ANTIGRAVITY_LS_ADDRESS"
  printf 'CSRF=%s\n' "$ANTIGRAVITY_CSRF_TOKEN"
  printf 'CONV=%s\n' "$ANTIGRAVITY_CONVERSATION_ID"
  printf 'HTTP_PROXY=%s\n' "$HTTP_PROXY"
  printf 'http_proxy=%s\n' "$http_proxy"
} > "` + outFile + `"
printf '{"response":{"sendMessage":{"recipientId":"ok"}}}\n'
`
	if err := os.WriteFile(mockBin, []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("AGENTBUS_AGENTAPI_BIN", mockBin)
	t.Setenv("HTTP_PROXY", "http://127.0.0.1:9999")
	t.Setenv("http_proxy", "http://127.0.0.1:9999")
	t.Setenv("ANTIGRAVITY_CONVERSATION_ID", "leaked-sender-conv")

	s := bus.Session{
		Name:    "bob",
		Agent:   "antigravity",
		Working: false,
		Waiting: true,
		Delivery: &bus.Delivery{
			Driver:   "antigravity",
			Address:  "127.0.0.1:5387",
			NativeID: "sid:target-conv-99",
			Token:    "csrf-test-tok",
		},
	}
	msgs := []bus.Msg{{
		ID: "m-agy-1", From: "alice", To: "bob", Kind: bus.KindRequest, Body: "please check timer", Ts: time.Now().Unix(),
	}}
	if err := Push(context.Background(), s, msgs); err != nil {
		t.Fatalf("pushAntigravity failed: %v", err)
	}
	raw, err := os.ReadFile(outFile)
	if err != nil {
		t.Fatal(err)
	}
	got := string(raw)
	for _, want := range []string{
		"send-message",
		"target-conv-99",
		"NOT your timer firing",
		"TimerCondition='any'",
		"please check timer",
		"LS=127.0.0.1:5387",
		"CSRF=csrf-test-tok",
		"CONV=\n",
		"HTTP_PROXY=\n",
		"http_proxy=\n",
	} {
		if !strings.Contains(got, want) {
			t.Errorf("capture missing %q:\n%s", want, got)
		}
	}
	if strings.Contains(got, "--as-user") {
		t.Fatalf("peer wakeup must never pass --as-user:\n%s", got)
	}
}

func TestSpawnAntigravityCallsCreateConversation(t *testing.T) {
	var gotPath, gotCSRF, gotProto string
	var gotBody map[string]any
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotPath = r.URL.Path
		gotCSRF = r.Header.Get("x-antigravity-csrf-token")
		gotProto = r.Header.Get("Connect-Protocol-Version")
		_ = json.NewDecoder(r.Body).Decode(&gotBody)
		_ = json.NewEncoder(w).Encode(map[string]any{
			"conversation": map[string]any{
				"id":          "conv-new-42",
				"metadata":    map[string]any{"projectId": "proj-1"},
				"annotations": map[string]any{"title": "Triage tests"},
				"state":       map[string]any{"runState": "RUN_STATE_RUNNING"},
			},
		})
	}))
	defer srv.Close()

	addr := strings.TrimPrefix(srv.URL, "http://")
	out, err := SpawnAntigravity(context.Background(), addr, "csrf-xyz", SpawnRequest{
		ProjectID: "proj-1",
		Title:     "Triage tests",
		Model:     "flash_lite",
		Tags:      []string{"ci"},
		Prompt:    "Run tests and summarize",
	})
	if err != nil {
		t.Fatalf("SpawnAntigravity failed: %v", err)
	}
	if gotPath != "/product.v1.ConversationService/CreateConversation" {
		t.Fatalf("path = %q", gotPath)
	}
	if gotCSRF != "csrf-xyz" || gotProto != "1" {
		t.Fatalf("headers csrf=%q proto=%q", gotCSRF, gotProto)
	}
	if out.NativeID != "conv-new-42" || out.ProjectID != "proj-1" || out.RunState != "RUN_STATE_RUNNING" {
		t.Fatalf("unexpected output: %+v", out)
	}
	if gotBody["model"] != "flash_lite" || gotBody["projectId"] != "proj-1" {
		t.Fatalf("unexpected request body: %+v", gotBody)
	}
}

func TestKimiCancelAndSpawn(t *testing.T) {
	var paths []string
	var createBody map[string]any
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer kimi-tok" {
			t.Errorf("missing bearer token on %s", r.URL.Path)
		}
		paths = append(paths, r.URL.Path)
		switch r.URL.Path {
		case "/api/v1/sessions/kimi-9:cancel":
			_ = json.NewEncoder(w).Encode(map[string]any{"code": 0, "msg": "ok", "data": map[string]any{"cancelled": true}})
		case "/api/v1/sessions":
			_ = json.NewDecoder(r.Body).Decode(&createBody)
			_ = json.NewEncoder(w).Encode(map[string]any{
				"code": 0, "msg": "ok",
				"data": map[string]any{"id": "kimi-new-7", "title": "Fix lint", "workspace_root": "/tmp/repo", "activity": "idle"},
			})
		case "/api/v1/sessions/kimi-new-7/prompts":
			_ = json.NewEncoder(w).Encode(map[string]any{"code": 0, "msg": "ok", "data": map[string]any{}})
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer srv.Close()

	s := bus.Session{
		Name: "k1", Working: true,
		Delivery: &bus.Delivery{Driver: "kimi", Address: srv.URL, NativeID: "sid:kimi-9", Token: "kimi-tok"},
	}
	if !CanCancel(s) {
		t.Fatal("expected Kimi session to support native cancel")
	}
	if err := Cancel(context.Background(), s); err != nil {
		t.Fatalf("Cancel failed: %v", err)
	}
	out, err := SpawnKimi(context.Background(), "kimi-tok", srv.URL, SpawnRequest{
		Cwd:    "/tmp/repo",
		Title:  "Fix lint",
		Model:  "k2",
		Prompt: "Run linter",
	})
	if err != nil {
		t.Fatalf("SpawnKimi failed: %v", err)
	}
	if out.NativeID != "kimi-new-7" || out.Cwd != "/tmp/repo" {
		t.Fatalf("unexpected spawn output: %+v", out)
	}
	if createBody["workspace_root"] != "/tmp/repo" {
		t.Fatalf("createBody = %+v", createBody)
	}
	wantPaths := []string{
		"/api/v1/sessions/kimi-9:cancel",
		"/api/v1/sessions",
		"/api/v1/sessions/kimi-new-7/prompts",
	}
	if strings.Join(paths, ",") != strings.Join(wantPaths, ",") {
		t.Fatalf("paths = %v, want %v", paths, wantPaths)
	}
}
