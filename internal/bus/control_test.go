package bus

import (
	"testing"
	"time"
)

func TestWaitingStateAndWakesIdlePolicyNone(t *testing.T) {
	b := New(Options{Now: func() time.Time { return time.Unix(1000, 0) }})
	_, _, err := b.Register("sid:agy1", "bob", "antigravity", "/repo", "main", 0, "")
	if err != nil {
		t.Fatal(err)
	}
	s, err := b.SetStateWithWaiting("sid:agy1", StateIdle, true)
	if err != nil {
		t.Fatal(err)
	}
	if s.Working || !s.Waiting {
		t.Fatalf("expected idle+waiting, got working=%v waiting=%v", s.Working, s.Waiting)
	}
	s, err = b.SetState("sid:agy1", StateWorking)
	if err != nil {
		t.Fatal(err)
	}
	if !s.Working || s.Waiting {
		t.Fatalf("working transition should clear waiting, got working=%v waiting=%v", s.Working, s.Waiting)
	}

	msgs := []Msg{{From: "alice", To: "bob", Kind: KindUrgent, Body: "wake up"}}
	for _, policy := range []string{"none", "never", "off"} {
		if WakesIdlePolicy(msgs, "bob", policy) {
			t.Fatalf("policy %q must suppress even urgent wakeups", policy)
		}
	}
	if !WakesIdlePolicy(msgs, "bob", "request") {
		t.Fatalf("default policy must wake on urgent")
	}
}

func TestControlStopAutoClearsAndHoldPersistsAndSuppressesWake(t *testing.T) {
	b := New(Options{Now: func() time.Time { return time.Unix(2000, 0) }})
	_, _, _ = b.Register("sid:a", "alice", "antigravity", "/repo", "main", 0, "")
	_, _, _ = b.Register("sid:b", "bob", "antigravity", "/repo", "main", 0, "")
	_, _ = b.SetState("sid:b", StateWorking)

	// One-shot stop auto-clears once the session becomes idle.
	s, err := b.SetControl("bob", "halt", "stop now", "user")
	if err != nil {
		t.Fatal(err)
	}
	if s.Control == nil || s.Control.Action != ControlStop || s.Control.Reason != "stop now" {
		t.Fatalf("unexpected control: %+v", s.Control)
	}
	s, err = b.SetState("sid:b", StateIdle)
	if err != nil {
		t.Fatal(err)
	}
	if s.Control != nil {
		t.Fatalf("stop directive should auto-clear on idle, got %+v", s.Control)
	}

	// Hold persists across idle and suppresses WakeOnly polls.
	s, err = b.SetControl("bob", "pause", "reviewing", "user-web")
	if err != nil {
		t.Fatal(err)
	}
	if s.Control == nil || s.Control.Action != ControlHold {
		t.Fatalf("expected hold, got %+v", s.Control)
	}
	_, _ = b.SetState("sid:b", StateIdle)
	if ctrl := b.ControlOf("sid:b"); ctrl == nil || ctrl.Action != ControlHold {
		t.Fatalf("hold must persist across idle, got %+v", ctrl)
	}
	_, _, _, err = b.Send("alice", "bob", "urgent wake", KindUrgent, "")
	if err != nil {
		t.Fatal(err)
	}
	msgs, _, err := b.PollWithOptions("sid:b", PollOptions{Ack: true, WakeOnly: true})
	if err != nil {
		t.Fatal(err)
	}
	if len(msgs) != 0 {
		t.Fatalf("held session must not wake on WakeOnly poll, got %+v", msgs)
	}

	// Resume clears hold and allows WakeOnly poll to succeed.
	_, prev, err := b.ClearControl("bob")
	if err != nil || prev == nil || prev.Action != ControlHold {
		t.Fatalf("ClearControl prev=%+v err=%v", prev, err)
	}
	msgs, _, err = b.PollWithOptions("sid:b", PollOptions{Ack: true, WakeOnly: true})
	if err != nil || len(msgs) != 1 {
		t.Fatalf("after resume expected 1 wake message, got len=%d err=%v", len(msgs), err)
	}
}

func TestSetDeliveryPreservesCredentialsAndCapabilitiesNotPersisted(t *testing.T) {
	b := New(Options{Now: func() time.Time { return time.Unix(3000, 0) }})
	_, _, _ = b.Register("sid:agy1", "bob", "antigravity", "/repo", "main", 0, "")
	_ = b.SetDelivery("sid:agy1", Delivery{
		Driver: "antigravity", Address: "127.0.0.1:5387", NativeID: "sid:agy1",
		ProjectID: "proj-1", Bin: "/bin/ls", Token: "secret-csrf",
	})
	// Subsequent hook refresh without Token/ProjectID on the same address preserves them.
	_ = b.SetDelivery("sid:agy1", Delivery{
		Driver: "antigravity", Address: "127.0.0.1:5387", NativeID: "sid:agy1", Wake: "urgent",
	})
	sess, ok := b.SessionByID("sid:agy1")
	if !ok || sess.Delivery == nil || sess.Delivery.Token != "secret-csrf" || sess.Delivery.ProjectID != "proj-1" {
		t.Fatalf("expected preserved token/projectID, got %+v", sess)
	}
	if sess.Capabilities == nil || !sess.Capabilities.Wake || !sess.Capabilities.Spawn || !sess.Capabilities.SoftStop {
		t.Fatalf("unexpected capabilities: %+v", sess.Capabilities)
	}
	// Address change must NOT carry over an old token.
	_ = b.SetDelivery("sid:agy1", Delivery{
		Driver: "antigravity", Address: "127.0.0.1:5999", NativeID: "sid:agy1",
	})
	sess, _ = b.SessionByID("sid:agy1")
	if sess.Delivery.Token != "" {
		t.Fatalf("address change must drop stale token, got %q", sess.Delivery.Token)
	}
	snap := b.Snapshot()
	if len(snap.Sessions) != 1 || snap.Sessions[0].Capabilities != nil {
		t.Fatalf("Capabilities must not be persisted in snapshot: %+v", snap.Sessions[0].Capabilities)
	}
}
