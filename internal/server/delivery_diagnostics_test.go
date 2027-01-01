package server

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/windviki/agentbus/internal/bus"
	"github.com/windviki/agentbus/internal/proto"
)

func TestSendAndAskDeliveryDiagnostics(t *testing.T) {
	s := newTestServer(t)

	// Sender (working)
	s.dispatch(&proto.Request{Op: "register", ID: "sid:sender", Want: "alice", Agent: "antigravity", Cwd: "/repo", Repo: "/repo/.git", State: bus.StateWorking})
	// Idle ZCode session (no native wake)
	s.dispatch(&proto.Request{Op: "register", ID: "sid:zcode", Want: "zcode-peer", Agent: "zcode", Cwd: "/repo", Repo: "/repo/.git", State: bus.StateIdle})
	// Idle held session
	s.dispatch(&proto.Request{Op: "register", ID: "sid:held", Want: "held-peer", Agent: "kimi", Cwd: "/repo", Repo: "/repo/.git", State: bus.StateIdle, Delivery: &proto.Delivery{Driver: "kimi", NativeID: "k-held"}})
	s.dispatch(&proto.Request{Op: "control", To: "held-peer", Action: "pause", Reason: "reviewing"})
	// Idle session with AGENTBUS_WAKE=urgent
	s.dispatch(&proto.Request{Op: "register", ID: "sid:urg", Want: "urgent-only", Agent: "antigravity", Cwd: "/repo", Repo: "/repo/.git", State: bus.StateIdle, Delivery: &proto.Delivery{Driver: "antigravity", Address: "http://127.0.0.1:9999", NativeID: "conv-urg", Wake: "urgent", Token: "tok"}})

	// 1. Direct request to idle non-wakeable ZCode peer warns immediately.
	r1, _ := s.dispatch(&proto.Request{Op: "send", ID: "sid:sender", To: "zcode-peer", Body: "can I merge?", Kind: bus.KindRequest})
	if !r1.Ok || r1.TargetState != "idle" || r1.TargetCanWake || !strings.Contains(r1.DeliveryWarning, "no native wake") {
		t.Fatalf("expected non-wakeable warning, got: %+v", r1)
	}

	// 2. Direct notice to idle wake=urgent peer warns accurately (mentions --urgent),
	//    direct notice to idle non-wakeable ZCode peer warns "no native wake" (not "use ask"),
	//    and direct chat to idle wake=all wakeable peer produces NO false warning.
	r2, _ := s.dispatch(&proto.Request{Op: "send", ID: "sid:sender", To: "urgent-only", Body: "fyi done", Kind: bus.KindNotice})
	if !r2.Ok || !strings.Contains(r2.DeliveryWarning, "will not wake") || !strings.Contains(r2.DeliveryWarning, "--urgent") {
		t.Fatalf("expected idle urgent-only notice warning, got: %+v", r2)
	}
	r2z, _ := s.dispatch(&proto.Request{Op: "send", ID: "sid:sender", To: "zcode-peer", Body: "fyi zcode", Kind: bus.KindNotice})
	if !r2z.Ok || !strings.Contains(r2z.DeliveryWarning, "no native wake") || strings.Contains(r2z.DeliveryWarning, "use ask") {
		t.Fatalf("idle non-wakeable notice must not suggest ask to wake: %+v", r2z)
	}
	s.dispatch(&proto.Request{Op: "register", ID: "sid:wakeall", Want: "wake-all", Agent: "antigravity", Cwd: "/repo", Repo: "/repo/.git", State: bus.StateIdle, Delivery: &proto.Delivery{Driver: "antigravity", Address: "http://127.0.0.1:9999", NativeID: "conv-all", Wake: "all", Token: "tok"}})
	r2a, _ := s.dispatch(&proto.Request{Op: "send", ID: "sid:sender", To: "wake-all", Body: "chat wake", Kind: bus.KindChat})
	if !r2a.Ok || r2a.DeliveryWarning != "" {
		t.Fatalf("wake=all idle wakeable target should not emit false warning, got: %+v", r2a)
	}
	s.dispatch(&proto.Request{Op: "leave", ID: "sid:wakeall"})

	// 3. Direct request to AGENTBUS_WAKE=urgent peer tells caller to use --urgent.
	r3, _ := s.dispatch(&proto.Request{Op: "send", ID: "sid:sender", To: "urgent-only", Body: "hello?", Kind: bus.KindRequest})
	if !r3.Ok || !strings.Contains(r3.DeliveryWarning, "--urgent") {
		t.Fatalf("expected urgent-only wake warning, got: %+v", r3)
	}

	// 4. Direct urgent to AGENTBUS_WAKE=urgent wakeable peer produces NO warning!
	r4, _ := s.dispatch(&proto.Request{Op: "send", ID: "sid:sender", To: "urgent-only", Body: "stop now", Kind: bus.KindUrgent})
	if !r4.Ok || r4.DeliveryWarning != "" || !r4.TargetCanWake {
		t.Fatalf("expected clean wakeable urgent send, got: %+v", r4)
	}

	// 5. Direct request to HOLD peer warns about HOLD.
	r5, _ := s.dispatch(&proto.Request{Op: "send", ID: "sid:sender", To: "held-peer", Body: "hello?", Kind: bus.KindRequest})
	if !r5.Ok || r5.TargetControl != bus.ControlHold || !strings.Contains(r5.DeliveryWarning, "HOLD") {
		t.Fatalf("expected HOLD warning, got: %+v", r5)
	}

	// 6. Broadcast when all peers are idle warns and reports breakdown.
	r6, _ := s.dispatch(&proto.Request{Op: "send", ID: "sid:sender", To: "all", Body: "building", Kind: bus.KindNotice})
	if !r6.Ok || r6.WorkingRecipients != 0 || r6.IdleRecipients != 3 || !strings.Contains(r6.DeliveryWarning, "all 3 recipient(s) are idle") {
		t.Fatalf("expected all-idle broadcast warning, got: %+v", r6)
	}
}

func TestAskUrgentAndFastExitWhenTargetLeaves(t *testing.T) {
	s := newTestServer(t)
	s.dispatch(&proto.Request{Op: "register", ID: "sid:a", Want: "alice", Agent: "antigravity", Cwd: "/w", State: bus.StateWorking})
	s.dispatch(&proto.Request{Op: "register", ID: "sid:b", Want: "bob", Agent: "antigravity", Cwd: "/w", State: bus.StateWorking})

	// 1. ask with Kind=urgent sends an urgent message and receives reply.
	go func() {
		time.Sleep(25 * time.Millisecond)
		polled, _ := s.dispatch(&proto.Request{Op: "poll", ID: "sid:b"})
		if len(polled.Messages) == 1 && polled.Messages[0].Kind == bus.KindUrgent {
			s.dispatch(&proto.Request{Op: "reply", ID: "sid:b", To: "alice", Body: "urgent ack"})
		}
	}()
	resp, _, _ := s.dispatchCtx(context.Background(), &proto.Request{
		Op: "ask", ID: "sid:a", To: "bob", Body: "urgent q", Kind: bus.KindUrgent, WaitMs: 2000,
	}, false)
	if !resp.Ok || len(resp.Messages) != 1 || resp.Messages[0].Body != "urgent ack" {
		t.Fatalf("ask urgent failed: %+v", resp)
	}

	// 2. ask with invalid kind fails cleanly.
	bad, _ := s.dispatch(&proto.Request{Op: "ask", ID: "sid:a", To: "bob", Body: "hi", Kind: bus.KindNotice})
	if bad.Ok || !strings.Contains(bad.Error, "request or urgent") {
		t.Fatalf("expected invalid ask kind error, got: %+v", bad)
	}

	// 3. ask exits immediately when target leaves the bus while waiting.
	go func() {
		time.Sleep(30 * time.Millisecond)
		s.dispatch(&proto.Request{Op: "leave", ID: "sid:b"})
	}()
	start := time.Now()
	goneResp, _, _ := s.dispatchCtx(context.Background(), &proto.Request{
		Op: "ask", ID: "sid:a", To: "bob", Body: "still there?", WaitMs: 5000,
	}, false)
	if !goneResp.Ok || !goneResp.TargetGone || goneResp.TargetState != "gone" {
		t.Fatalf("expected TargetGone response, got: %+v", goneResp)
	}
	if time.Since(start) > time.Second {
		t.Fatalf("ask took %v after target left; expected immediate exit", time.Since(start))
	}
}

func TestNativeRetryExponentialBackoff(t *testing.T) {
	s := newTestServer(t)
	s.setNativeRetry("sid:x", context.DeadlineExceeded)
	d1 := time.Until(s.retryAt["sid:x"].next)
	s.setNativeRetry("sid:x", context.DeadlineExceeded)
	d2 := time.Until(s.retryAt["sid:x"].next)
	s.setNativeRetry("sid:x", context.DeadlineExceeded)
	d3 := time.Until(s.retryAt["sid:x"].next)
	if !(d2 > d1 && d3 > d2) {
		t.Fatalf("expected exponential backoff d1 < d2 < d3, got %v, %v, %v", d1, d2, d3)
	}
	// Cap at 60s.
	for i := 0; i < 10; i++ {
		s.setNativeRetry("sid:x", context.DeadlineExceeded)
	}
	if dCap := time.Until(s.retryAt["sid:x"].next); dCap > 61*time.Second || dCap < 55*time.Second {
		t.Fatalf("expected backoff capped at 60s, got %v", dCap)
	}
	// Success clears backoff.
	s.setNativeRetry("sid:x", nil)
	if s.nativeRetryBlocked("sid:x") {
		t.Fatal("expected retry cleared after success")
	}
}

func TestApplyDeliveryClearsHydratedSiblingRetryBackoff(t *testing.T) {
	s := newTestServer(t)
	s.dispatch(&proto.Request{
		Op: "register", ID: "sid:agy-1", Want: "alice", Agent: "antigravity", Cwd: "/w", State: bus.StateWorking,
		Delivery: &proto.Delivery{Driver: "antigravity", Address: "localhost:33531", NativeID: "agy-1"},
	})
	s.dispatch(&proto.Request{
		Op: "register", ID: "sid:agy-2", Want: "bob", Agent: "antigravity", Cwd: "/w", State: bus.StateIdle,
		Delivery: &proto.Delivery{Driver: "antigravity", Address: "http://localhost:33531", NativeID: "agy-2"},
	})
	// Simulate bob backing off after a post-restart missing-token failure.
	s.setNativeRetry("sid:agy-2", context.DeadlineExceeded)
	if !s.nativeRetryBlocked("sid:agy-2") {
		t.Fatal("expected bob to be retry-blocked")
	}
	// Alice reports a fresh CSRF token for localhost:33531 -> bob is hydrated and unblocked immediately.
	hydrated, err := s.applyDelivery("sid:agy-1", &proto.Delivery{
		Driver: "antigravity", Address: "localhost:33531", NativeID: "agy-1", Token: "fresh-csrf",
	})
	if err != nil || !hydrated {
		t.Fatalf("applyDelivery = (%v, %v), want (true, nil)", hydrated, err)
	}
	if s.nativeRetryBlocked("sid:agy-2") {
		t.Fatal("hydrated sibling retry backoff should have been cleared")
	}
}
