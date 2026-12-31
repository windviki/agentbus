package web

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/windviki/agentbus/internal/bus"
	"github.com/windviki/agentbus/internal/proto"
)

func TestWebControlSpawnAndStateHosts(t *testing.T) {
	b := bus.New(bus.DefaultOptions())
	_, _, _ = b.Register("sid:b", "bob", "antigravity", "/repo", "main", 0, "")
	_, _ = b.SetStateWithWaiting("sid:b", bus.StateIdle, true)

	home := t.TempDir()
	var spawnedReq proto.Request
	s := &server{
		b:       b,
		version: "0.8.0-test",
		started: time.Now(),
		home:    home,
		hostsFn: func(context.Context) []proto.HostCapability {
			return []proto.HostCapability{{
				Agent: "antigravity", Driver: "antigravity", Available: true, CanSpawn: true, CanWake: true, CanSoftStop: true,
				Projects: []string{"proj-1"},
			}}
		},
		spawnFn: func(_ context.Context, req proto.Request) proto.Response {
			spawnedReq = req
			return proto.Response{
				Ok: true,
				Spawned: &proto.SpawnResult{
					Agent: req.Agent, Driver: "antigravity", NativeID: "conv-web-1", Title: req.Title, RunState: "RUN_STATE_RUNNING",
				},
			}
		},
	}
	h := s.handler()

	// 1. GET /api/state exposes hosts + waiting flag + capabilities.
	req := httptest.NewRequest(http.MethodGet, "/api/state", nil)
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("GET /api/state code=%d", rec.Code)
	}
	var st stateDTO
	if err := json.Unmarshal(rec.Body.Bytes(), &st); err != nil {
		t.Fatal(err)
	}
	if len(st.Hosts) != 1 || st.Hosts[0].Agent != "antigravity" || !st.Hosts[0].Available {
		t.Fatalf("unexpected hosts: %+v", st.Hosts)
	}
	if len(st.Sessions) != 1 || !st.Sessions[0].Waiting || st.Sessions[0].Capabilities == nil {
		t.Fatalf("expected waiting session with capabilities, got %+v", st.Sessions)
	}

	// 2. POST /api/control sets hold and resumes cleanly.
	postJSON := func(path string, body any) *httptest.ResponseRecorder {
		raw, _ := json.Marshal(body)
		r := httptest.NewRequest(http.MethodPost, path, bytes.NewReader(raw))
		r.Header.Set("Content-Type", "application/json")
		w := httptest.NewRecorder()
		h.ServeHTTP(w, r)
		return w
	}
	w := postJSON("/api/control", map[string]any{"target": "bob", "action": "hold", "reason": "checking diff"})
	if w.Code != http.StatusOK {
		t.Fatalf("POST /api/control hold failed: %d %s", w.Code, w.Body.String())
	}
	if ctrl := b.ControlOf("sid:b"); ctrl == nil || ctrl.Action != bus.ControlHold {
		t.Fatalf("expected hold set on bus, got %+v", ctrl)
	}
	w = postJSON("/api/control", map[string]any{"target": "bob", "action": "resume"})
	if w.Code != http.StatusOK {
		t.Fatalf("POST /api/control resume failed: %d %s", w.Code, w.Body.String())
	}
	if ctrl := b.ControlOf("sid:b"); ctrl != nil {
		t.Fatalf("expected control cleared after resume, got %+v", ctrl)
	}

	// 3. POST /api/spawn delegates cleanly and rejects cross-origin.
	badOrigin := httptest.NewRequest(http.MethodPost, "/api/spawn", bytes.NewReader([]byte(`{"agent":"antigravity"}`)))
	badOrigin.Header.Set("Content-Type", "application/json")
	badOrigin.Header.Set("Origin", "https://evil.example")
	badRec := httptest.NewRecorder()
	h.ServeHTTP(badRec, badOrigin)
	if badRec.Code != http.StatusForbidden {
		t.Fatalf("cross-origin /api/spawn must be rejected, got %d", badRec.Code)
	}

	w = postJSON("/api/spawn", map[string]any{"agent": "antigravity", "title": "Web Task", "prompt": "check tests"})
	if w.Code != http.StatusOK || spawnedReq.Prompt != "check tests" || spawnedReq.Title != "Web Task" {
		t.Fatalf("POST /api/spawn failed: %d %s req=%+v", w.Code, w.Body.String(), spawnedReq)
	}

	// 4. POST /api/config updates control.allow_peer without requiring daemon restart.
	w = postJSON("/api/config", map[string]any{"updates": map[string]any{"control.allow_peer": true}})
	if w.Code != http.StatusOK {
		t.Fatalf("POST /api/config control.allow_peer failed: %d %s", w.Code, w.Body.String())
	}
	var cfgResp map[string]any
	_ = json.Unmarshal(w.Body.Bytes(), &cfgResp)
	if cfgResp["restart_required"] != false {
		t.Fatalf("control.allow_peer should apply live without restart_required, got %+v", cfgResp)
	}
}
