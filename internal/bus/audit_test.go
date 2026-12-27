package bus

import (
	"context"
	"errors"
	"fmt"
	"testing"
	"time"
)

// Usage-audit regressions (docs/usage-audit.md F2, F4, F6).

func TestSendRefusesSelfAddress(t *testing.T) {
	b, _ := newTestBus()
	b.Register("sid:a", "alice", "", "", "", 0, "")
	if _, _, _, err := b.Send("alice", "alice", "note to self", KindChat, ""); !errors.Is(err, ErrBadInput) {
		t.Fatalf("self-addressed send must fail with ErrBadInput, got %v", err)
	}
	if _, _, _, err := b.Send("alice", "sid:a", "by id", KindChat, ""); !errors.Is(err, ErrBadInput) {
		t.Fatalf("self-addressed send by session id must fail, got %v", err)
	}
	// A broadcast never includes the sender and stays allowed.
	if _, n, _, err := b.Send("alice", "all", "fyi", KindNotice, ""); err != nil || n != 0 {
		t.Fatalf("broadcast from a lone session: n=%d err=%v", n, err)
	}
	if msgs, _ := b.inbox["alice"]; len(msgs) != 0 {
		t.Fatalf("nothing may be queued for the sender itself, got %d", len(msgs))
	}
}

func TestAskIgnoresOlderUncorrelatedReply(t *testing.T) {
	// Real clock: the wait paths below rely on time passing.
	b := New(Options{TTLSeconds: 3600, MsgTTLSeconds: 3600, TombTTLSeconds: 600})
	b.Register("sid:a", "alice", "", "", "", 0, "")
	b.Register("sid:b", "bob", "", "", "", 0, "")
	// An older reply-kind note without reply_to (agentbus send --kind reply).
	if _, _, _, err := b.Send("bob", "alice", "older note, not an answer", KindReply, ""); err != nil {
		t.Fatal(err)
	}
	req, _, _, err := b.Send("alice", "bob", "which files?", KindRequest, "")
	if err != nil {
		t.Fatal(err)
	}
	if _, got, _ := b.TakeReplyAfter(context.Background(), "sid:a", "bob", req.ID, req.Ts, 30*time.Millisecond); got {
		t.Fatal("an older uncorrelated reply must not be returned as the answer")
	}
	// The note is still pending for its natural delivery; a correlated reply answers.
	if _, _, _, err := b.Send("bob", "alice", "you take files", KindReply, req.ID); err != nil {
		t.Fatal(err)
	}
	if m, got, _ := b.TakeReplyAfter(context.Background(), "sid:a", "bob", req.ID, req.Ts, 0); !got || m.Body != "you take files" {
		t.Fatalf("correlated reply not taken: got=%v m=%+v", got, m)
	}
	// A reply without reply_to still counts when it postdates the request
	// (the ids carry nanosecond timestamps, so same-second ordering holds).
	req2, _, _, _ := b.Send("alice", "bob", "and tests?", KindRequest, "")
	if _, _, _, err := b.Send("bob", "alice", "I take tests", KindReply, ""); err != nil {
		t.Fatal(err)
	}
	if m, got, _ := b.TakeReplyAfter(context.Background(), "sid:a", "bob", req2.ID, req2.Ts, 0); !got || m.Body != "I take tests" {
		t.Fatalf("a newer uncorrelated reply should answer: got=%v m=%+v", got, m)
	}
}

func TestReplyTargetDiagnosesMisses(t *testing.T) {
	b, c := newTestBus()
	b.Register("sid:a", "alice", "", "", "", 0, "")
	b.Register("sid:b", "bob", "", "", "", 0, "")
	b.Register("sid:c", "carol", "", "", "", 0, "")
	if _, ok, why := b.ReplyTarget("sid:a", ""); ok || why != ReplyNone {
		t.Fatalf("no mail yet: ok=%v why=%q", ok, why)
	}
	// A request that reached alice under her own name — the shared-PID
	// collision seen in the audit (vivid-walrus→vivid-walrus). Direct sends
	// to self are refused now, so queue it the way a colliding CLI would.
	b.mu.Lock()
	b.inbox["alice"] = append(b.inbox["alice"], Msg{ID: "m-self", From: "alice", To: "alice", Kind: KindRequest, Body: "collision", Ts: b.now()})
	b.mu.Unlock()
	if _, ok, why := b.ReplyTarget("sid:a", "alice"); ok || why != ReplySelf {
		t.Fatalf("own message: ok=%v why=%q", ok, why)
	}
	c.advance(time.Second)
	b.Send("bob", "alice", "split files?", KindRequest, "")
	if m, ok, why := b.ReplyTarget("sid:a", "bob"); !ok || why != ReplyNone || m.From != "bob" {
		t.Fatalf("live sender: ok=%v why=%q m=%+v", ok, why, m)
	}
	c.advance(time.Second)
	b.Send("carol", "alice", "mine still stands", KindRequest, "")
	// bob leaves: its message can no longer be answered, and the reason says so.
	b.Leave("sid:b")
	if _, ok, why := b.ReplyTarget("sid:a", "bob"); ok || why != ReplyGone {
		t.Fatalf("departed sender: ok=%v why=%q", ok, why)
	}
	// Without --to the newest message from a sender still online is answered.
	if m, ok, why := b.ReplyTarget("sid:a", ""); !ok || why != ReplyNone || m.From != "carol" {
		t.Fatalf("fallback to a live sender: ok=%v why=%q m=%+v", ok, why, m)
	}
}

func TestCapIdleRowsKeepsFreshestIdle(t *testing.T) {
	mk := func(name string, working bool, at int64) Session {
		return Session{Name: name, Working: working, StateAt: at, LastSeen: at}
	}
	var in []Session
	in = append(in, mk("w1", true, 1), mk("w2", true, 2))
	for i := 0; i < 40; i++ {
		in = append(in, mk(fmtName(i), false, int64(100+i))) // idle, newer as i grows
	}
	out, dropped := CapIdleRows(in, 25)
	if dropped != 15 {
		t.Fatalf("dropped %d idle rows, want 15", dropped)
	}
	working, idle := CountWorking(out)
	if working != 2 || idle != 25 {
		t.Fatalf("kept working=%d idle=%d, want 2/25", working, idle)
	}
	// the newest 25 idle (i = 15..39) survive, the oldest 15 do not
	for _, s := range out {
		if !s.Working && s.StateAt < 115 {
			t.Fatalf("stale idle session %s survived", s.Name)
		}
	}
	same, dropped := CapIdleRows(in[:10], 25)
	if dropped != 0 || len(same) != 10 {
		t.Fatalf("under the cap nothing is dropped: len=%d dropped=%d", len(same), dropped)
	}
}

func fmtName(i int) string { return fmt.Sprintf("idle-%02d", i) }

func TestDefaultAskWaitSeconds(t *testing.T) {
	t.Setenv("AGENTBUS_ASK_WAIT", "")
	if DefaultAskWaitSeconds() != 60 {
		t.Fatal("default ask wait should be 60s")
	}
	t.Setenv("AGENTBUS_ASK_WAIT", "45")
	if DefaultAskWaitSeconds() != 45 {
		t.Fatal("AGENTBUS_ASK_WAIT should override the default")
	}
	t.Setenv("AGENTBUS_ASK_WAIT", "garbage")
	if DefaultAskWaitSeconds() != 60 {
		t.Fatal("an invalid AGENTBUS_ASK_WAIT falls back to the default")
	}
}
