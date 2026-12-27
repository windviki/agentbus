package server

import (
	"strings"
	"testing"
	"time"

	"github.com/windviki/agentbus/internal/proto"
)

// Usage-audit regressions (docs/usage-audit.md F2, F4).

func TestReplyMissNamesADepartedSender(t *testing.T) {
	s := newTestServer(t)
	must := func(r *proto.Request) proto.Response {
		t.Helper()
		resp, _ := s.dispatch(r)
		if !resp.Ok {
			t.Fatalf("%s: %s", r.Op, resp.Error)
		}
		return resp
	}
	must(&proto.Request{Op: "register", ID: "sid:a", Want: "alice", Agent: "zcode", Cwd: "/w"})
	must(&proto.Request{Op: "register", ID: "sid:b", Want: "bob", Agent: "kimi", Cwd: "/w"})
	must(&proto.Request{Op: "send", ID: "sid:b", To: "alice", Body: "overlap?", Kind: "request"})
	must(&proto.Request{Op: "leave", ID: "sid:b"})
	resp, _ := s.dispatch(&proto.Request{Op: "reply", ID: "sid:a", To: "bob", Body: "no"})
	if resp.Ok || !strings.Contains(resp.Error, "'bob' has left the bus") {
		t.Fatalf("a departed sender must be named: %+v", resp)
	}
	resp, _ = s.dispatch(&proto.Request{Op: "reply", ID: "sid:a", To: "carol", Body: "no"})
	if resp.Ok || !strings.Contains(resp.Error, "agentbus send <name>") {
		t.Fatalf("an unknown recipient keeps the generic hint: %+v", resp)
	}
}

func TestAskOnlyReturnsAReplyThatPostdatesTheRequest(t *testing.T) {
	s := newTestServer(t)
	must := func(r *proto.Request) proto.Response {
		t.Helper()
		resp, _ := s.dispatch(r)
		if !resp.Ok {
			t.Fatalf("%s: %s", r.Op, resp.Error)
		}
		return resp
	}
	must(&proto.Request{Op: "register", ID: "sid:a", Want: "alice", Agent: "zcode", Cwd: "/w"})
	must(&proto.Request{Op: "register", ID: "sid:b", Want: "bob", Agent: "kimi", Cwd: "/w"})
	// An older reply-kind note sits in bob's inbox when bob asks.
	must(&proto.Request{Op: "send", ID: "sid:a", To: "bob", Body: "older note", Kind: "reply"})
	go func() {
		time.Sleep(50 * time.Millisecond)
		s.dispatch(&proto.Request{Op: "reply", ID: "sid:a", To: "bob", Body: "the real answer"})
	}()
	resp := must(&proto.Request{Op: "ask", ID: "sid:b", To: "alice", Body: "question?", WaitMs: 3000})
	if len(resp.Messages) != 1 || resp.Messages[0].Body != "the real answer" {
		t.Fatalf("ask returned %+v, want the correlated reply only", resp.Messages)
	}
}
