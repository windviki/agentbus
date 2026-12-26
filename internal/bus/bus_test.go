package bus

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"path/filepath"
	"regexp"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
	"unicode/utf8"
)

type fakeClock struct {
	mu  sync.Mutex
	t   time.Time
	pid map[int]bool // pid -> alive
}

func newFakeClock() *fakeClock {
	return &fakeClock{t: time.Unix(1730000000, 0), pid: map[int]bool{}}
}

func (c *fakeClock) Now() time.Time { c.mu.Lock(); defer c.mu.Unlock(); return c.t }
func (c *fakeClock) advance(d time.Duration) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.t = c.t.Add(d)
}
func (c *fakeClock) alive(pid int, _ string) bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	if pid == 1 {
		return true
	}
	return c.pid[pid]
}

func newTestBus() (*Bus, *fakeClock) {
	c := newFakeClock()
	b := New(Options{
		Now:            c.Now,
		PidAlive:       c.alive,
		TTLSeconds:     3600,
		MsgTTLSeconds:  3600,
		TombTTLSeconds: 600,
		RatePerMinute:  5,
	})
	return b, c
}

var nameRe = regexp.MustCompile(`^[a-z][a-z0-9-]{1,31}$`)

func TestRegisterAutoNames(t *testing.T) {
	b, _ := newTestBus()
	seen := map[string]bool{}
	for i := 0; i < 5; i++ {
		s, _, err := b.Register(idOf(i), "", "zcode", "/w", "", 0, "")
		if err != nil {
			t.Fatalf("register %d: %v", i, err)
		}
		if !nameRe.MatchString(s.Name) {
			t.Fatalf("bad auto name %q", s.Name)
		}
		if seen[s.Name] {
			t.Fatalf("duplicate auto name %q", s.Name)
		}
		seen[s.Name] = true
	}
}

func idOf(i int) string { return []string{"a", "b", "c", "d", "e", "f", "g", "h"}[i] }

func TestRegisterExplicitCollisionRenames(t *testing.T) {
	b, _ := newTestBus()
	s1, _, err := b.Register("sid:1", "bob", "", "", "", 0, "")
	if err != nil || s1.Name != "bob" {
		t.Fatalf("first bob: %v %q", err, s1.Name)
	}
	s2, renamed, err := b.Register("sid:2", "bob", "", "", "", 0, "")
	if err != nil {
		t.Fatalf("second bob: %v", err)
	}
	if s2.Name != "bob-2" || renamed != "bob" {
		t.Fatalf("expected bob-2/bob, got %q/%q", s2.Name, renamed)
	}
	s3, renamed, err := b.Register("sid:3", "Bob The Builder!", "", "", "", 0, "")
	if err != nil || s3.Name != "bob-the-builder" || renamed != "" {
		t.Fatalf("normalization: %v %q %q", err, s3.Name, renamed)
	}
}

func TestRegisterIdempotent(t *testing.T) {
	b, _ := newTestBus()
	s1, _, _ := b.Register("sid:1", "bob", "claude-code", "/x", "", 0, "")
	s2, _, err := b.Register("sid:1", "bob", "", "", "", 0, "")
	if err != nil {
		t.Fatal(err)
	}
	if s1.Name != s2.Name || len(b.Who()) != 1 {
		t.Fatalf("re-register not idempotent: %q vs %q", s1.Name, s2.Name)
	}
}

func TestSendDirectPollAck(t *testing.T) {
	b, _ := newTestBus()
	b.Register("sid:a", "alice", "", "", "", 0, "")
	b.Register("sid:b", "bob", "", "", "", 0, "")

	if _, _, _, err := b.Send("alice", "bob", "you there?", "", ""); err != nil {
		t.Fatal(err)
	}
	// peek keeps the message
	msgs, _, err := b.Poll("sid:b", false, 0)
	if err != nil || len(msgs) != 1 || msgs[0].Body != "you there?" {
		t.Fatalf("peek: %v %d", err, len(msgs))
	}
	msgs, _, _ = b.Poll("sid:b", false, 0)
	if len(msgs) != 1 {
		t.Fatalf("peek should not ack, got %d", len(msgs))
	}
	// ack removes it
	msgs, _, _ = b.Poll("sid:b", true, 0)
	if len(msgs) != 1 {
		t.Fatal("ack poll should return the message")
	}
	msgs, _, _ = b.Poll("sid:b", true, 0)
	if len(msgs) != 0 {
		t.Fatalf("inbox should be empty after ack, got %d", len(msgs))
	}
	// recent-mine remembers it
	mine, _, _ := b.Mine("sid:b")
	if len(mine) != 1 {
		t.Fatalf("recent-mine should keep 1, got %d", len(mine))
	}
}

func TestBroadcastExcludesSender(t *testing.T) {
	b, _ := newTestBus()
	b.Register("sid:a", "alice", "", "", "", 0, "")
	b.Register("sid:b", "bob", "", "", "", 0, "")
	b.Register("sid:c", "carol", "", "", "", 0, "")
	_, n, _, err := b.Send("alice", "all", "rebuilding main", "", "")
	if err != nil || n != 2 {
		t.Fatalf("broadcast: %v recipients=%d", err, n)
	}
	for _, id := range []string{"sid:a", "sid:b", "sid:c"} {
		msgs, _, _ := b.Poll(id, true, 0)
		want := 0
		if id != "sid:a" {
			want = 1
		}
		if len(msgs) != want {
			t.Fatalf("%s: got %d msgs, want %d", id, len(msgs), want)
		}
	}
}

func TestSendUnknownSuggests(t *testing.T) {
	b, _ := newTestBus()
	b.Register("sid:a", "bob", "", "", "", 0, "")
	_, _, _, err := b.Send("user", "bo", "hi", "", "")
	if err == nil || !strings.Contains(err.Error(), "bob") {
		t.Fatalf("expected suggestion containing bob, got %v", err)
	}
}

func TestRateLimitAndDedupe(t *testing.T) {
	b, _ := newTestBus()
	b.Register("sid:a", "alice", "", "", "", 0, "")
	b.Register("sid:b", "bob", "", "", "", 0, "")
	for i := 0; i < 5; i++ {
		if _, _, _, err := b.Send("alice", "bob", strings.Repeat("m", i+1), "", ""); err != nil {
			t.Fatalf("send %d: %v", i, err)
		}
	}
	if _, _, _, err := b.Send("alice", "bob", "sixth", "", ""); err == nil || !strings.Contains(err.Error(), "rate") {
		t.Fatalf("expected rate limit, got %v", err)
	}
	// identical resend is deduped even under the limit
	b2, _ := newTestBus()
	b2.Register("x", "alice", "", "", "", 0, "")
	b2.Register("y", "bob", "", "", "", 0, "")
	m1, _, _, _ := b2.Send("alice", "bob", "same", "", "")
	m2, _, dup2, _ := b2.Send("alice", "bob", "same", "", "")
	if !dup2 || m1.ID != m2.ID {
		t.Fatalf("dedupe failed: dup=%v %s vs %s", dup2, m1.ID, m2.ID)
	}
	msgs, _, _ := b2.Poll("y", true, 0)
	if len(msgs) != 1 {
		t.Fatalf("dedupe should queue once, got %d", len(msgs))
	}
}

func TestPollWaitsForMessage(t *testing.T) {
	b, _ := newTestBus()
	b.Register("sid:a", "alice", "", "", "", 0, "")
	b.Register("sid:b", "bob", "", "", "", 0, "")
	go func() {
		time.Sleep(80 * time.Millisecond)
		b.Send("alice", "bob", "late", "", "")
	}()
	start := time.Now()
	msgs, _, err := b.Poll("sid:b", true, 3*time.Second)
	if err != nil || len(msgs) != 1 || msgs[0].Body != "late" {
		t.Fatalf("long poll: %v %d", err, len(msgs))
	}
	if time.Since(start) < 50*time.Millisecond {
		t.Fatal("poll returned before message arrived")
	}
}

func TestReapByPid(t *testing.T) {
	b, c := newTestBus()
	c.pid[4242] = true
	b.Register("sid:a", "bob", "", "", "", 4242, "s1")
	if len(b.Who()) != 1 {
		t.Fatal("bob should be live")
	}
	c.pid[4242] = false // process died
	b.Reap()
	if len(b.Who()) != 0 {
		t.Fatal("bob should be reaped")
	}
	// name tombstoned briefly
	s, renamed, err := b.Register("sid:b", "bob", "", "", "", 0, "")
	if err != nil || s.Name != "bob-2" || renamed != "bob" {
		t.Fatalf("tombstone: %v %q %q", err, s.Name, renamed)
	}
}

func TestReapByTTL(t *testing.T) {
	b, c := newTestBus()
	b.Register("sid:a", "bob", "", "", "", 0, "")
	c.advance(2 * time.Hour)
	b.Reap()
	if len(b.Who()) != 0 {
		t.Fatal("idle session should expire by TTL")
	}
}

func TestTombstoneExpiry(t *testing.T) {
	b, c := newTestBus()
	b.Register("sid:a", "bob", "", "", "", 0, "")
	b.Leave("sid:a")
	c.advance(20 * time.Minute) // > TombTTLSeconds=600
	s, _, err := b.Register("sid:b", "bob", "", "", "", 0, "")
	if err != nil || s.Name != "bob" {
		t.Fatalf("tomb should expire: %v %q", err, s.Name)
	}
}

func TestSnapshotRestore(t *testing.T) {
	b, _ := newTestBus()
	b.Register("sid:a", "alice", "zcode", "/w", "main", 0, "")
	b.Register("sid:b", "bob", "claude-code", "/w2", "", 0, "")
	b.Send("alice", "bob", "ping", "", "")
	b.Send("alice", "all", "broadcast", "", "")
	st := b.Snapshot()

	c2 := newFakeClock()
	b2 := New(Options{Now: c2.Now, PidAlive: c2.alive, TTLSeconds: 3600, MsgTTLSeconds: 3600, TombTTLSeconds: 600, RatePerMinute: 5})
	b2.Restore(st)
	if len(b2.Who()) != 2 {
		t.Fatalf("sessions lost: %d", len(b2.Who()))
	}
	msgs, name, err := b2.Poll("sid:b", true, 0)
	if err != nil || name != "bob" || len(msgs) != 2 {
		t.Fatalf("inbox lost: %v %q %d", err, name, len(msgs))
	}
}

func TestNormName(t *testing.T) {
	cases := map[string]string{
		"  Bob The Builder ": "bob-the-builder",
		"__weird__name__":    "weird-name",
		"A/B\\C":             "a-b-c",
		"--lead--and--trail": "lead-and-trail",
		"UPPER_case 123":     "upper-case-123",
		"!!!":                "",
		"":                   "",
	}
	for in, want := range cases {
		if got := NormName(in); got != want {
			t.Errorf("NormName(%q) = %q, want %q", in, got, want)
		}
	}
}

func TestKinds(t *testing.T) {
	b, _ := newTestBus()
	b.Register("sid:a", "alice", "", "", "", 0, "")
	b.Register("sid:b", "bob", "", "", "", 0, "")
	if _, _, _, err := b.Send("alice", "bob", "bad", "yell", ""); err == nil {
		t.Fatal("invalid kind should be rejected")
	}
	m, _, _, err := b.Send("alice", "bob", "heads up", KindNotice, "")
	if err != nil || m.Kind != KindNotice {
		t.Fatalf("notice: %v %v", err, m.Kind)
	}
	m, _, _, err = b.Send("alice", "bob", "stop now", KindUrgent, "")
	if err != nil || !HasUrgent([]Msg{m}) {
		t.Fatal("HasUrgent should detect urgent")
	}
	if HasUrgent([]Msg{{Kind: KindChat}}) {
		t.Fatal("chat must not count as urgent")
	}
}

func TestWakesIdle(t *testing.T) {
	direct := Msg{From: "alice", To: "bob", Kind: KindRequest}
	broadcast := Msg{From: "alice", To: "all", Kind: KindRequest}
	chat := Msg{From: "alice", To: "bob", Kind: KindChat}
	reply := Msg{From: "alice", To: "bob", Kind: KindReply}
	urgent := Msg{From: "alice", To: "all", Kind: KindUrgent}

	cases := []struct {
		name string
		msgs []Msg
		want bool
	}{
		{"direct request wakes", []Msg{direct}, true},
		{"uppercase To still wakes", []Msg{{From: "alice", To: "BOB", Kind: KindRequest}}, true},
		{"broadcast request does not wake", []Msg{broadcast}, false},
		{"chat does not wake", []Msg{chat}, false},
		{"reply does not wake", []Msg{reply}, false},
		{"urgent broadcast wakes", []Msg{urgent}, true},
		{"request for someone else does not wake bob", []Msg{{From: "alice", To: "carol", Kind: KindRequest}}, false},
		{"one qualifying message in a batch is enough", []Msg{chat, direct}, true},
		{"empty batch", nil, false},
	}
	for _, tc := range cases {
		if got := WakesIdle(tc.msgs, "bob"); got != tc.want {
			t.Errorf("%s: WakesIdle = %v, want %v", tc.name, got, tc.want)
		}
	}
	if WakesIdle([]Msg{direct}, "") {
		t.Error("empty recipient name must not match a direct request")
	}
}

func TestSendRecipients(t *testing.T) {
	b, _ := newTestBus()
	b.Register("sid:a", "alice", "", "", "", 0, "")
	b.Register("sid:b", "bob", "", "", "", 0, "")
	b.Register("sid:c", "carol", "", "", "", 0, "")

	direct, _, _, err := b.Send("alice", "bob", "one to one", KindRequest, "")
	if err != nil || direct.Recipients != 1 {
		t.Fatalf("direct recipients: %v %d", err, direct.Recipients)
	}
	broadcast, _, _, err := b.Send("alice", "all", "everyone", KindChat, "")
	if err != nil || broadcast.Recipients != 2 {
		t.Fatalf("broadcast recipients: %v %d", err, broadcast.Recipients)
	}
	human, n, _, err := b.Send("alice", "user", "for the human", KindReply, "")
	if err != nil || human.Recipients != 1 || n != 1 {
		t.Fatalf("human recipients: %v %d n=%d", err, human.Recipients, n)
	}
	// The same audience is visible in the global log the dashboard reads.
	log := b.Log(3)
	if len(log) != 3 || log[0].Recipients != 1 || log[1].Recipients != 2 || log[2].Recipients != 1 {
		t.Fatalf("log recipients mismatch: %+v", log)
	}
}

func TestDeleteUnreadMessage(t *testing.T) {
	b, _ := newTestBus()
	b.Register("sid:a", "alice", "", "", "", 0, "")
	b.Register("sid:b", "bob", "", "", "", 0, "")
	b.Register("sid:c", "carol", "", "", "", 0, "")

	req, _, _, err := b.Send("alice", "bob", "delete me", KindRequest, "")
	if err != nil {
		t.Fatal(err)
	}
	// A peek is not delivery: the message is still unread.
	if _, _, err := b.Poll("sid:b", false, 0); err != nil {
		t.Fatal(err)
	}
	unread := b.UnreadByMessage()
	if len(unread[req.ID]) != 1 || unread[req.ID][0] != "bob" {
		t.Fatalf("unread map: %+v", unread)
	}
	n, err := b.DeleteMessage(req.ID)
	if err != nil || n != 1 {
		t.Fatalf("delete unread: n=%d err=%v", n, err)
	}
	if msgs, _, _ := b.Poll("sid:b", true, 0); len(msgs) != 0 {
		t.Fatalf("deleted message reappeared: %+v", msgs)
	}
	if log := b.Log(5); len(log) != 0 {
		t.Fatalf("deleted message stayed in history: %+v", log)
	}
	if len(b.UnreadByMessage()) != 0 {
		t.Fatal("unread map should be empty after delete")
	}

	// Once accepted, the message is history and must not be deleted.
	read, _, _, err := b.Send("alice", "bob", "read once", KindRequest, "")
	if err != nil {
		t.Fatal(err)
	}
	if _, _, err := b.Poll("sid:b", true, 0); err != nil {
		t.Fatal(err)
	}
	if _, err := b.DeleteMessage(read.ID); !errors.Is(err, ErrNotUnread) {
		t.Fatalf("read message delete should be refused, got %v", err)
	}
	if _, err := b.DeleteMessage("missing"); !errors.Is(err, ErrNotUnread) {
		t.Fatalf("unknown message delete should be refused, got %v", err)
	}
}

func TestDeleteUnreadBroadcast(t *testing.T) {
	b, _ := newTestBus()
	b.Register("sid:a", "alice", "", "", "", 0, "")
	b.Register("sid:b", "bob", "", "", "", 0, "")
	b.Register("sid:c", "carol", "", "", "", 0, "")
	msg, _, _, err := b.Send("alice", "all", "broadcast delete", KindNotice, "")
	if err != nil {
		t.Fatal(err)
	}
	// Bob reads his copy; Carol leaves hers unread.
	if _, _, err := b.Poll("sid:b", true, 0); err != nil {
		t.Fatal(err)
	}
	unread := b.UnreadByMessage()
	if len(unread[msg.ID]) != 1 || unread[msg.ID][0] != "carol" {
		t.Fatalf("broadcast unread map: %+v", unread)
	}
	n, err := b.DeleteMessage(msg.ID)
	if err != nil || n != 1 {
		t.Fatalf("delete broadcast: n=%d err=%v", n, err)
	}
	if msgs, _, _ := b.Poll("sid:c", true, 0); len(msgs) != 0 {
		t.Fatalf("carol still has deleted broadcast: %+v", msgs)
	}
	if mine, _, _ := b.Mine("sid:b"); len(mine) != 0 {
		t.Fatalf("bob's delivered copy should be dropped too: %+v", mine)
	}
	if log := b.Log(5); len(log) != 0 {
		t.Fatalf("deleted broadcast stayed in history: %+v", log)
	}
}

func TestAskTakeFrom(t *testing.T) {
	b, c := newTestBus()
	b.Register("sid:a", "alice", "", "", "", 0, "")
	b.Register("sid:b", "bob", "", "", "", 0, "")
	// alice asks bob; a broadcast from carol must not be taken
	b.Register("sid:c", "carol", "", "", "", 0, "")
	req, _, _, err := b.Send("alice", "bob", "split files or tests?", KindRequest, "")
	if err != nil {
		t.Fatal(err)
	}
	b.Send("carol", "all", "noise broadcast", KindNotice, "")

	go func() {
		time.Sleep(60 * time.Millisecond)
		b.Send("bob", "alice", "you take files", KindReply, req.ID)
	}()
	m, got, name := b.TakeFrom("sid:a", "bob", 3*time.Second)
	if !got || name != "alice" || m.From != "bob" || m.ReplyTo != req.ID {
		t.Fatalf("TakeFrom: got=%v name=%q m=%+v", got, name, m)
	}
	// the broadcast noise stayed queued for alice
	msgs, _, _ := b.Poll("sid:a", true, 0)
	if len(msgs) != 1 || msgs[0].From != "carol" {
		t.Fatalf("broadcast should remain queued, got %+v", msgs)
	}
	// timeout path (advance the fake clock so the deadline actually passes)
	go func() {
		time.Sleep(80 * time.Millisecond)
		c.advance(2 * time.Second)
	}()
	if _, got, _ := b.TakeFrom("sid:a", "bob", 50*time.Millisecond); got {
		t.Fatal("TakeFrom should time out with no reply pending")
	}
}

func TestLastPeerReplyTarget(t *testing.T) {
	b, _ := newTestBus()
	b.Register("sid:a", "alice", "", "", "", 0, "")
	b.Register("sid:b", "bob", "", "", "", 0, "")
	b.Register("sid:c", "carol", "", "", "", 0, "")
	if _, ok := b.LastPeer("sid:a", ""); ok {
		t.Fatal("no message delivered yet")
	}
	// a human message and two peer messages, all delivered in one poll
	b.Send("user", "alice", "human note", KindChat, "")
	first, _, _, _ := b.Send("bob", "alice", "first", KindRequest, "")
	b.Send("carol", "alice", "second", KindChat, "")
	if _, _, err := b.Poll("sid:a", true, 0); err != nil {
		t.Fatal(err)
	}
	last, ok := b.LastPeer("sid:a", "")
	if !ok || last.From != "carol" {
		t.Fatalf("newest peer should be carol, got %+v ok=%v", last, ok)
	}
	last, ok = b.LastPeer("sid:a", "bob")
	if !ok || last.ID != first.ID {
		t.Fatalf("filtered peer should be bob's request, got %+v", last)
	}
	// a peer that left is not a valid reply target anymore
	b.Leave("sid:b")
	if _, ok := b.LastPeer("sid:a", "bob"); ok {
		t.Fatal("departed peer must not be a reply target")
	}
	// ... but the remaining live peer still is
	if last, ok := b.LastPeer("sid:a", ""); !ok || last.From != "carol" {
		t.Fatalf("carol should still be reachable, got %+v", last)
	}
}

func TestHumanRecipientAndReplyTarget(t *testing.T) {
	b, _ := newTestBus()
	b.Register("sid:a", "alice", "", "", "", 0, "")
	m, n, dup, err := b.Send("alice", "user", "ack for the human", KindReply, "")
	if err != nil || n != 1 || dup || m.To != "user" {
		t.Fatalf("send to human: %v n=%d dup=%v m=%+v", err, n, dup, m)
	}
	if len(b.Who()) != 1 {
		t.Fatalf("human target must not create a session")
	}
	if log := b.Log(1); len(log) != 1 || log[0].ID != m.ID {
		t.Fatalf("human message must be in the global log: %+v", log)
	}
	// a human message delivered to alice is a valid reply target
	if _, _, _, err := b.Send("user", "alice", "please stop", KindUrgent, ""); err != nil {
		t.Fatal(err)
	}
	if _, _, err := b.Poll("sid:a", true, 0); err != nil {
		t.Fatal(err)
	}
	last, ok := b.LastPeer("sid:a", "user")
	if !ok || last.Body != "please stop" {
		t.Fatalf("human message should be addressable, got %+v ok=%v", last, ok)
	}
	// the dashboard identity is addressable too
	if _, _, _, err := b.Send("user-web", "alice", "status?", KindChat, ""); err != nil {
		t.Fatal(err)
	}
	if _, _, err := b.Poll("sid:a", true, 0); err != nil {
		t.Fatal(err)
	}
	if last, ok := b.LastPeer("sid:a", "user-web"); !ok || last.From != "user-web" {
		t.Fatalf("user-web should be addressable, got %+v ok=%v", last, ok)
	}
	if _, n, _, err := b.Send("alice", "user-web", "running", KindReply, ""); err != nil || n != 1 {
		t.Fatalf("reply to user-web: %v n=%d", err, n)
	}
}

func TestLastPeerSeesPeekedAndPersistedHistory(t *testing.T) {
	b, _ := newTestBus()
	b.Register("sid:a", "alice", "", "", "", 0, "")
	b.Register("sid:b", "bob", "", "", "", 0, "")
	m, _, _, err := b.Send("bob", "alice", "peeked request", KindRequest, "")
	if err != nil {
		t.Fatal(err)
	}
	// inbox --peek: ack=false leaves the message out of "mine"
	if _, _, err := b.Poll("sid:a", false, 0); err != nil {
		t.Fatal(err)
	}
	if msg, ok := b.LastPeer("sid:a", ""); !ok || msg.ID != m.ID {
		t.Fatalf("peeked message should be a reply target, got %+v ok=%v", msg, ok)
	}
	// daemon restart: snapshot/restore must keep the target reachable
	b2 := New(Options{TTLSeconds: 3600, MsgTTLSeconds: 3600, TombTTLSeconds: 600, RatePerMinute: 5})
	b2.Restore(b.Snapshot())
	if msg, ok := b2.LastPeer("sid:a", "bob"); !ok || msg.ID != m.ID {
		t.Fatalf("history must survive restart, got %+v ok=%v", msg, ok)
	}
	// a message addressed to someone else is not a target
	b.Send("bob", "carol", "not for alice", KindChat, "")
	if msg, ok := b.LastPeer("sid:a", ""); !ok || msg.ID != m.ID {
		t.Fatalf("other recipient leaked into reply target: %+v", msg)
	}
}

func TestActivityStateWorkingVsIdle(t *testing.T) {
	b, c := newTestBus()
	if _, _, err := b.Register("sid:a", "alice", "dsh", "/w", "", 1, "start"); err != nil {
		t.Fatal(err)
	}
	who := func() Session {
		t.Helper()
		ss := b.Who()
		if len(ss) != 1 {
			t.Fatalf("want 1 session, got %d", len(ss))
		}
		return ss[0]
	}
	// No state reported yet: fresh presence is the fallback signal.
	if !who().Working {
		t.Fatal("a just-registered session without state should count as working")
	}
	// Prompt / tool hook: working.
	if _, err := b.SetState("sid:a", StateWorking); err != nil {
		t.Fatal(err)
	}
	s := who()
	if !s.Working || s.State != StateWorking {
		t.Fatalf("want working, got %+v", s)
	}
	workStart := s.StateAt
	// Re-asserting the same state refreshes presence, not "since".
	c.advance(2 * time.Minute)
	if _, err := b.SetState("sid:a", StateWorking); err != nil {
		t.Fatal(err)
	}
	if got := who().StateAt; got != workStart {
		t.Fatalf("state_at moved on a repeated working assertion: %d != %d", got, workStart)
	}
	// A tool hook keeps a long turn credible.
	c.advance(30 * time.Minute)
	if _, err := b.SetState("sid:a", StateWorking); err != nil {
		t.Fatal(err)
	}
	if !who().Working {
		t.Fatal("a fresh working assertion must still be working")
	}
	// Stop hook: idle, anchored at the transition.
	c.advance(time.Minute)
	if _, err := b.SetState("sid:a", StateIdle); err != nil {
		t.Fatal(err)
	}
	s = who()
	if s.Working || s.State != StateIdle {
		t.Fatalf("want idle, got %+v", s)
	}
	idleAt := s.StateAt
	// The DSH idle poller re-asserts idle every 5s: "idle since" must not move.
	c.advance(5 * time.Second)
	b.SetState("sid:a", StateIdle)
	c.advance(5 * time.Second)
	b.SetState("sid:a", StateIdle)
	if got := who().StateAt; got != idleAt {
		t.Fatalf("idle poller moved state_at: %d != %d", got, idleAt)
	}
	if who().Working {
		t.Fatal("an idle session must not be shown as working")
	}
	// A new prompt starts a new turn.
	if _, err := b.SetState("sid:a", StateWorking); err != nil {
		t.Fatal(err)
	}
	if !who().Working {
		t.Fatal("new prompt must mark the session working again")
	}
}

func TestStaleWorkingAssertionBecomesIdle(t *testing.T) {
	b, c := newTestBus()
	b.Register("sid:a", "alice", "dsh", "/w", "", 1, "start")
	b.SetState("sid:a", StateWorking)
	c.advance(3 * time.Hour) // > BusyTTLSeconds (2h): abandoned/hung turn
	s := b.Who()[0]
	if s.Working {
		t.Fatal("a 3h-old working assertion must not look like parallel work")
	}
	if s.State != StateWorking {
		t.Fatalf("the raw assertion should be kept for diagnostics, got %q", s.State)
	}
}

func TestUnknownStateFallsBackToPresence(t *testing.T) {
	b, c := newTestBus()
	// A client that reports no state (manual register, older binary).
	b.Register("sid:a", "alice", "manual", "/w", "", 1, "start")
	if !b.Who()[0].Working {
		t.Fatal("recent presence without state should count as working")
	}
	c.advance(11 * time.Minute) // > UnknownActiveSeconds (10m)
	if b.Who()[0].Working {
		t.Fatal("an old presence without state should count as idle")
	}
	c.advance(30 * time.Second)
	if _, _, err := b.Poll("sid:a", false, 0); err != nil { // any op refreshes presence
		t.Fatal(err)
	}
	if !b.Who()[0].Working {
		t.Fatal("a fresh bus call should count as working again")
	}
}

func TestSetStateValidation(t *testing.T) {
	b, _ := newTestBus()
	b.Register("sid:a", "alice", "", "", "", 1, "start")
	if _, err := b.SetState("sid:a", "busy"); !errors.Is(err, ErrBadInput) {
		t.Fatalf("want ErrBadInput, got %v", err)
	}
	if _, err := b.SetState("sid:nope", StateIdle); !errors.Is(err, ErrUnknownSession) {
		t.Fatalf("want ErrUnknownSession, got %v", err)
	}
}

func TestWorkingOnlyAndSnapshotDoNotPersistDerivedState(t *testing.T) {
	b, c := newTestBus()
	b.Register("sid:a", "alice", "", "", "", 1, "s")
	b.Register("sid:b", "bob", "", "", "", 1, "s")
	if _, err := b.SetState("sid:a", StateWorking); err != nil {
		t.Fatal(err)
	}
	if _, err := b.SetState("sid:b", StateIdle); err != nil {
		t.Fatal(err)
	}
	all := b.Who()
	if working, idle := CountWorking(all); working != 1 || idle != 1 {
		t.Fatalf("counts: %d working %d idle", working, idle)
	}
	got := WorkingOnly(all)
	if len(got) != 1 || got[0].Name != "alice" {
		t.Fatalf("working-only: %+v", got)
	}
	st := b.Snapshot()
	for _, s := range st.Sessions {
		if s.Working {
			t.Fatalf("derived working flag must not be persisted: %+v", s)
		}
	}
	b2 := New(Options{Now: c.Now, PidAlive: c.alive, TTLSeconds: 3600,
		MsgTTLSeconds: 3600, TombTTLSeconds: 600, RatePerMinute: 5})
	b2.Restore(st)
	restored := b2.Who()
	if working, idle := CountWorking(restored); working != 1 || idle != 1 {
		t.Fatalf("restored counts: %d working %d idle", working, idle)
	}
	for _, s := range restored {
		if s.Name == "alice" && !s.Working {
			t.Fatal("alice should be working after restore")
		}
		if s.Name == "bob" && s.Working {
			t.Fatal("bob should be idle after restore")
		}
	}
}

func TestSessionCopyRaceSafety(t *testing.T) {
	b, _ := newTestBus()
	s1, _, err := b.Register("sid:a", "alice", "antigravity", "/w", "main", 1, "st")
	if err != nil {
		t.Fatal(err)
	}
	// Mutating returned pointer must not affect internal bus state or race with concurrent updates.
	s1.Name = "mutated"
	s1.Status = "mutated"
	if name, ok := b.NameOf("sid:a"); !ok || name != "alice" {
		t.Fatalf("internal session mutated via returned pointer: name=%q ok=%v", name, ok)
	}

	var wg sync.WaitGroup
	wg.Add(3)
	go func() {
		defer wg.Done()
		for i := 0; i < 100; i++ {
			s, _, _ := b.Register("sid:a", "alice", "antigravity", "/w", "main", 1, "st")
			_ = s.LastSeen
			_ = s.Status
		}
	}()
	go func() {
		defer wg.Done()
		for i := 0; i < 100; i++ {
			s, _ := b.SetState("sid:a", StateWorking)
			_ = s.StateAt
			s, _ = b.SetState("sid:a", StateIdle)
			_ = s.LastSeen
		}
	}()
	go func() {
		defer wg.Done()
		for i := 0; i < 100; i++ {
			s, _ := b.Announce("sid:a", "working on step")
			_ = s.Status
		}
	}()
	wg.Wait()
}

func TestSharedPidIdleTTLAndPrune(t *testing.T) {
	c := newFakeClock()
	c.pid[867463] = true // live shared language_server PID
	b := New(Options{
		Now:            c.Now,
		PidAlive:       c.alive,
		TTLSeconds:     3600,
		IdleTTLSeconds: 24 * 3600,
		BusyTTLSeconds: 1200,
	})
	b.Register("sid:1", "alice", "antigravity", "/w", "", 867463, "s1")
	b.Register("sid:2", "bob", "antigravity", "/w", "", 867463, "s1")
	b.SetState("sid:1", StateWorking)
	b.SetState("sid:2", StateIdle)

	// After 23h, idle bob is still present; working alice gets refreshed.
	c.advance(23 * time.Hour)
	b.SetState("sid:1", StateWorking)
	if len(b.Who()) != 2 {
		t.Fatalf("expected 2 sessions before IdleTTL, got %d", len(b.Who()))
	}

	// After 24h total, idle bob reaps even though shared PID 867463 is still alive!
	c.advance(1 * time.Hour)
	b.SetState("sid:1", StateWorking)
	who := b.Who()
	if len(who) != 1 || who[0].Name != "alice" {
		t.Fatalf("expected only alice after bob exceeded IdleTTL, got %+v", who)
	}

	// IdleTTLSeconds=0 disables automatic idle reaping for live PIDs.
	bNoIdle := New(Options{
		Now:            c.Now,
		PidAlive:       c.alive,
		TTLSeconds:     3600,
		IdleTTLSeconds: 0,
	})
	bNoIdle.Register("sid:x", "carol", "antigravity", "/w", "", 867463, "s1")
	bNoIdle.SetState("sid:x", StateIdle)
	c.advance(48 * time.Hour)
	if len(bNoIdle.Who()) != 1 {
		t.Fatal("IdleTTLSeconds=0 must disable automatic idle reaping")
	}

	// Prune on demand: selective by maxIdleSec, then evict all idle with 0.
	bNoIdle.Register("sid:y", "dave", "antigravity", "/w", "", 867463, "s1")
	bNoIdle.SetState("sid:y", StateIdle)
	bNoIdle.Register("sid:z", "eve", "antigravity", "/w", "", 867463, "s1")
	bNoIdle.SetState("sid:z", StateWorking)

	c.advance(10 * time.Minute)
	bNoIdle.SetState("sid:z", StateWorking) // eve stays actively working
	// carol idle ~48h10m, dave idle 10m
	if n := bNoIdle.Prune(3600); n != 1 {
		t.Fatalf("Prune(3600) = %d, want 1 (carol only)", n)
	}
	if len(bNoIdle.Who()) != 2 {
		t.Fatalf("expected dave + eve remaining, got %+v", bNoIdle.Who())
	}
	// Prune(0) evicts remaining idle dave, leaves working eve untouched.
	if n := bNoIdle.Prune(0); n != 1 {
		t.Fatalf("Prune(0) = %d, want 1 (dave only)", n)
	}
	rem := bNoIdle.Who()
	if len(rem) != 1 || rem[0].Name != "eve" {
		t.Fatalf("expected only working eve remaining, got %+v", rem)
	}
}

func TestBusyTTLUsesLastSeenNotStateAt(t *testing.T) {
	b, c := newTestBus() // default BusyTTLSeconds = 1200 (20m)
	b.Register("sid:a", "alice", "claude-code", "/w", "", 1, "s1")
	s0, _ := b.SetState("sid:a", StateWorking)
	startAt := s0.StateAt

	// Long active turn: refresh every 15m for 1 hour -> stays working with original StateAt.
	for i := 0; i < 4; i++ {
		c.advance(15 * time.Minute)
		b.SetState("sid:a", StateWorking)
		who := b.Who()[0]
		if !who.Working {
			t.Fatalf("iteration %d: active turn refreshing LastSeen must stay working", i)
		}
		if who.StateAt != startAt {
			t.Fatalf("iteration %d: StateAt changed (%d != %d)", i, who.StateAt, startAt)
		}
	}

	// Go silent for 21 minutes (> BusyTTLSeconds=20m) -> becomes idle even though State==working.
	c.advance(21 * time.Minute)
	who := b.Who()[0]
	if who.Working {
		t.Fatal("silent working session past 20m BusyTTL must become non-working")
	}
	if who.State != StateWorking || who.StateAt != startAt {
		t.Fatalf("raw State/StateAt should be preserved: %+v", who)
	}
}

func TestDefaultOptionsEnvOverrides(t *testing.T) {
	t.Setenv("AGENTBUS_IDLE_TTL", "0")
	t.Setenv("AGENTBUS_BUSY_TTL", "900")
	opt := DefaultOptions()
	if opt.IdleTTLSeconds != 0 {
		t.Fatalf("IdleTTLSeconds = %d, want 0", opt.IdleTTLSeconds)
	}
	if opt.BusyTTLSeconds != 900 {
		t.Fatalf("BusyTTLSeconds = %d, want 900", opt.BusyTTLSeconds)
	}
	if opt.ReapInterval != 5*time.Second {
		t.Fatalf("ReapInterval = %v, want 5s", opt.ReapInterval)
	}

	t.Setenv("AGENTBUS_IDLE_TTL", "7200")
	t.Setenv("AGENTBUS_BUSY_TTL", "bad")
	opt = DefaultOptions()
	if opt.IdleTTLSeconds != 7200 {
		t.Fatalf("IdleTTLSeconds = %d, want 7200", opt.IdleTTLSeconds)
	}
	if opt.BusyTTLSeconds != 1200 {
		t.Fatalf("BusyTTLSeconds = %d, want default 1200 on invalid env", opt.BusyTTLSeconds)
	}
}

func TestPollAndTakeReplyContextCancelNeverLosesMessages(t *testing.T) {
	b := New(Options{TTLSeconds: 3600, MsgTTLSeconds: 3600, TombTTLSeconds: 600, RatePerMinute: 20})
	b.Register("sid:a", "alice", "", "", "", 0, "")
	b.Register("sid:b", "bob", "", "", "", 0, "")

	// Cancel PollWithContext mid-wait.
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() {
		_, _, err := b.PollWithContext(ctx, "sid:b", PollOptions{Ack: true, Wait: 5 * time.Second})
		done <- err
	}()
	time.Sleep(20 * time.Millisecond)
	cancel()
	select {
	case err := <-done:
		if !errors.Is(err, context.Canceled) {
			t.Fatalf("expected context.Canceled, got %v", err)
		}
	case <-time.After(500 * time.Millisecond):
		t.Fatal("PollWithContext did not exit promptly on cancel")
	}

	// Send after cancel: message must still be unread.
	b.Send("alice", "bob", "must not be lost", KindRequest, "")
	msgs, _, err := b.Poll("sid:b", false, 0)
	if err != nil || len(msgs) != 1 || msgs[0].Body != "must not be lost" {
		t.Fatalf("message lost after cancelled poll: %+v err=%v", msgs, err)
	}

	// Cancel TakeReplyWithContext mid-wait.
	ctx2, cancel2 := context.WithCancel(context.Background())
	done2 := make(chan bool, 1)
	go func() {
		_, got, _ := b.TakeReplyWithContext(ctx2, "sid:a", "bob", msgs[0].ID, 5*time.Second)
		done2 <- got
	}()
	time.Sleep(20 * time.Millisecond)
	cancel2()
	select {
	case got := <-done2:
		if got {
			t.Fatal("cancelled TakeReplyWithContext should not return got=true")
		}
	case <-time.After(500 * time.Millisecond):
		t.Fatal("TakeReplyWithContext did not exit promptly on cancel")
	}

	// Reply sent afterwards remains intact in alice's inbox.
	b.Send("bob", "alice", "late reply", KindReply, msgs[0].ID)
	reply, got, _ := b.TakeReply("sid:a", "bob", msgs[0].ID, 0)
	if !got || reply.Body != "late reply" {
		t.Fatalf("late reply lost: got=%v reply=%+v", got, reply)
	}
}

func TestReapDeduplicatesPidProbesAndThrottles(t *testing.T) {
	c := newFakeClock()
	var probes atomic.Int64
	alive := true
	b := New(Options{
		Now: c.Now,
		PidAlive: func(pid int, start string) bool {
			probes.Add(1)
			return alive
		},
		TTLSeconds:   3600,
		ReapInterval: 5 * time.Second,
	})
	// 5 sessions sharing the same (pid, start).
	for i := 0; i < 5; i++ {
		b.Register(idOf(i), "", "antigravity", "/w", "", 867463, "same-start")
	}
	probes.Store(0)
	b.Reap() // forced pass: 5 sessions share 1 (pid, start) -> only 1 probe!
	if got := probes.Load(); got != 1 {
		t.Fatalf("deduplicated pid probes = %d, want 1", got)
	}

	// Within ReapInterval (5s), lazy Who() calls do NOT probe again.
	c.advance(2 * time.Second)
	b.Who()
	b.Who()
	if got := probes.Load(); got != 1 {
		t.Fatalf("throttled Who() should not re-probe, got %d probes", got)
	}

	// Past ReapInterval (5s), Who() probes once more and sees dead PID.
	alive = false
	c.advance(4 * time.Second)
	if len(b.Who()) != 0 {
		t.Fatal("sessions should be reaped after ReapInterval elapsed")
	}
	if got := probes.Load(); got != 2 {
		t.Fatalf("expected 1 additional probe after ReapInterval, got total %d", got)
	}
}

func TestDedupeIncludesKind(t *testing.T) {
	b, _ := newTestBus()
	b.Register("sid:a", "alice", "", "", "", 0, "")
	b.Register("sid:b", "bob", "", "", "", 0, "")

	m1, _, dup1, err := b.Send("alice", "bob", "please check PR", KindChat, "")
	if err != nil || dup1 {
		t.Fatalf("first chat: err=%v dup=%v", err, dup1)
	}
	// Exact same kind + body is deduped.
	_, _, dup2, _ := b.Send("alice", "bob", "please check PR", KindChat, "")
	if !dup2 {
		t.Fatal("identical chat resend should be deduped")
	}
	// Upgrading to request or urgent with the same body must NOT be suppressed.
	m3, _, dup3, err := b.Send("alice", "bob", "please check PR", KindRequest, "")
	if err != nil || dup3 || m3.ID == m1.ID {
		t.Fatalf("upgrading chat to request was wrongly deduped: dup=%v id=%s err=%v", dup3, m3.ID, err)
	}
	m4, _, dup4, err := b.Send("alice", "bob", "please check PR", KindUrgent, "")
	if err != nil || dup4 || m4.ID == m3.ID {
		t.Fatalf("upgrading request to urgent was wrongly deduped: dup=%v id=%s err=%v", dup4, m4.ID, err)
	}
}

func TestTruncUTF8(t *testing.T) {
	cases := []struct {
		in   string
		n    int
		want string
	}{
		{"hello", 10, "hello"},
		{"hello", 5, "hello"},
		{"hello", 3, "hel"},
		{"hello", 0, ""},
		{"hello", -5, ""},
		{"你好世界", 6, "你好"},  // 2 * 3 bytes = 6
		{"你好世界", 7, "你好"},  // 7 bytes fits 2 runes (6 bytes), never splits 3rd rune
		{"你好世界", 2, ""},    // first rune is 3 bytes
		{"ab你c", 4, "ab"},  // a(1)+b(1)=2, +你(3)=5 > 4
		{"ab你c", 5, "ab你"}, // exact 5 bytes
		{"a😀b", 5, "a😀"},   // a(1)+😀(4)=5
		{"a😀b", 4, "a"},    // a(1), 😀 needs 4 more
		{strings.Repeat("中", 17), 50, strings.Repeat("中", 16)}, // 17*3=51 > 50 -> 16*3=48 bytes
	}
	for _, tc := range cases {
		got := Trunc(tc.in, tc.n)
		if got != tc.want {
			t.Errorf("Trunc(%q, %d) = %q (len=%d), want %q", tc.in, tc.n, got, len(got), tc.want)
		}
		if !utf8.ValidString(got) {
			t.Errorf("Trunc(%q, %d) produced invalid UTF-8: %q", tc.in, tc.n, got)
		}
		if tc.n >= 0 && len(got) > tc.n {
			t.Errorf("Trunc(%q, %d) exceeded byte cap: len=%d", tc.in, tc.n, len(got))
		}
	}
}

func TestSendScopedBroadcast(t *testing.T) {
	b, _ := newTestBus()
	b.Register("sid:a", "alice", "", "/repoA", "", 0, "")
	b.Register("sid:b", "bob", "", "/repoA/wt", "", 0, "")
	b.Register("sid:c", "carol", "", "/repoB", "", 0, "")
	b.Register("sid:d", "dave", "", "/tmp", "", 0, "")
	b.SetRepo("sid:a", "/repoA/.git")
	b.SetRepo("sid:b", "/repoA/.git")
	b.SetRepo("sid:c", "/repoB/.git")

	// Repo-scoped broadcast from alice (global=false) reaches bob only, skips carol & dave.
	_, n, skipped, dup, err := b.SendScoped("alice", "all", "api freeze", KindNotice, "", "", false)
	if err != nil || dup || n != 1 || skipped != 2 {
		t.Fatalf("scoped broadcast: n=%d skipped=%d dup=%v err=%v", n, skipped, dup, err)
	}
	if msgs, _, _ := b.Poll("sid:b", true, 0); len(msgs) != 1 {
		t.Fatalf("bob (same repo) should receive scoped broadcast, got %d", len(msgs))
	}
	if msgs, _, _ := b.Poll("sid:c", true, 0); len(msgs) != 0 {
		t.Fatalf("carol (other repo) must be skipped, got %d", len(msgs))
	}
	if msgs, _, _ := b.Poll("sid:d", true, 0); len(msgs) != 0 {
		t.Fatalf("dave (no repo) must be skipped, got %d", len(msgs))
	}

	// Same text with global=true reaches all 3 peers and is NOT deduped against scoped send.
	_, n, skipped, dup, err = b.SendScoped("alice", "all", "api freeze", KindNotice, "", "", true)
	if err != nil || dup || n != 3 || skipped != 0 {
		t.Fatalf("global broadcast: n=%d skipped=%d dup=%v err=%v", n, skipped, dup, err)
	}
	for _, id := range []string{"sid:b", "sid:c", "sid:d"} {
		if msgs, _, _ := b.Poll(id, true, 0); len(msgs) != 1 {
			t.Fatalf("%s did not receive global broadcast", id)
		}
	}

	// Sender with no repo and empty repo param broadcasts to all peers.
	_, n, skipped, _, err = b.SendScoped("dave", "all", "no repo sender", KindNotice, "", "", false)
	if err != nil || n != 3 || skipped != 0 {
		t.Fatalf("no-repo broadcast: n=%d skipped=%d err=%v", n, skipped, err)
	}

	// Non-canonical equivalent repo paths (e.g. /repoA/./.git vs /repoA/.git) must still match.
	b.SetRepo("sid:b", "/repoA/./.git")
	_, n, skipped, dup, err = b.SendScoped("alice", "all", "clean path check", KindNotice, "", "/repoA/.git/", false)
	if err != nil || dup || n != 1 || skipped != 2 {
		t.Fatalf("normalized repo scoped broadcast: n=%d skipped=%d dup=%v err=%v", n, skipped, dup, err)
	}
	// Identical message via differently-formatted equivalent repo path is deduped.
	_, _, _, dup, err = b.SendScoped("alice", "all", "clean path check", KindNotice, "", "/repoA/./.git", false)
	if err != nil || !dup {
		t.Fatalf("equivalent repo path should dedupe: dup=%v err=%v", dup, err)
	}
}

func TestTouchFileOverlapTracking(t *testing.T) {
	b, c := newTestBus()
	b.Register("sid:a", "alice", "antigravity", "/repo", "", 1, "s1")
	b.Register("sid:b", "bob", "claude-code", "/repo", "", 1, "s1")
	b.Register("sid:c", "carol", "kimi", "/repo", "", 1, "s1")
	b.SetState("sid:a", StateWorking)
	b.SetState("sid:b", StateWorking)
	b.SetState("sid:c", StateWorking)

	// First touch: no overlap.
	if ov := b.TouchFile("sid:a", "/repo/.git", "/repo/main.go"); len(ov) != 0 {
		t.Fatalf("expected no overlap for first touch, got %+v", ov)
	}

	// Second working session touches same file 30s later -> reports alice.
	c.advance(30 * time.Second)
	ov := b.TouchFile("sid:b", "/repo/.git", "/repo/./main.go")
	if len(ov) != 1 || ov[0].Session != "alice" || ov[0].Agent != "antigravity" || ov[0].Path != filepath.Clean("/repo/main.go") || ov[0].AgeSec != 30 {
		t.Fatalf("unexpected overlap: %+v", ov)
	}

	// When alice goes idle, her touches are cleared.
	b.SetState("sid:a", StateIdle)
	ov = b.TouchFile("sid:c", "/repo/.git", "/repo/main.go")
	if len(ov) != 1 || ov[0].Session != "bob" {
		t.Fatalf("idle alice should be cleared from overlaps, got %+v", ov)
	}

	// Snapshot/Restore does not persist ephemeral touches.
	b2 := New(Options{Now: c.Now, PidAlive: c.alive, TTLSeconds: 3600})
	b2.Restore(b.Snapshot())
	if ov := b2.TouchFile("sid:c", "/repo/.git", "/repo/main.go"); len(ov) != 0 {
		t.Fatalf("touches must not persist across snapshot/restore, got %+v", ov)
	}

	// Touch TTL expires after 10 minutes.
	c.advance(11 * time.Minute)
	b.SetState("sid:b", StateWorking)
	b.SetState("sid:c", StateWorking)
	if ov := b.TouchFile("sid:c", "/repo/.git", "/repo/main.go"); len(ov) != 0 {
		t.Fatalf("expired touch should not overlap, got %+v", ov)
	}

	// Leave clears touches.
	b.TouchFile("sid:b", "/repo/.git", "/repo/other.go")
	b.Leave("sid:b")
	if ov := b.TouchFile("sid:c", "/repo/.git", "/repo/other.go"); len(ov) != 0 {
		t.Fatalf("left session should not overlap, got %+v", ov)
	}
}

func TestPendingNativeFastPath(t *testing.T) {
	b, _ := newTestBus()
	b.Register("sid:a", "alice", "", "", "", 0, "")
	b.Register("sid:b", "bob", "", "", "", 0, "")
	b.SetDelivery("sid:b", Delivery{Driver: "claude", Address: "/tmp/c.sock", NativeID: "sid:b", Token: "t"})

	if pending := b.PendingNative(); len(pending) != 0 {
		t.Fatalf("expected 0 pending native, got %+v", pending)
	}
	b.Send("alice", "bob", "hi", KindRequest, "")
	pending := b.PendingNative()
	if len(pending) != 1 || pending[0].Name != "bob" {
		t.Fatalf("expected bob in pending native, got %+v", pending)
	}
}

func TestNamingMax48AndHighFanoutCollisionDisambiguation(t *testing.T) {
	b, _ := newTestBus()

	// 48-char explicit name is adopted cleanly without truncation to 32.
	long48 := "aurora-auditor-subagent-worker-name-forty-eight1"
	if len(long48) != NameMax {
		t.Fatalf("test fixture length = %d, want %d", len(long48), NameMax)
	}
	sLong, renamed, err := b.Register("sid:long0001", long48, "antigravity", "/w", "", 0, "")
	if err != nil || sLong.Name != long48 || renamed != "" {
		t.Fatalf("48-char name: err=%v name=%q renamed=%q", err, sLong.Name, renamed)
	}
	// Colliding 48-char name stays within NameMax even with suffix.
	sLong2, renamed2, err := b.RegisterWithMeta("sid:long0002", long48, "antigravity", "/w", "", 0, "", SessionMeta{
		ParentID: "sid:bb8e1f2c-0000",
		Depth:    1,
	})
	if err != nil {
		t.Fatalf("colliding 48-char name failed: %v", err)
	}
	if len(sLong2.Name) > NameMax || !strings.HasSuffix(sLong2.Name, "-bb8e") || renamed2 != long48 {
		t.Fatalf("colliding 48-char name = %q (len=%d) renamed=%q", sLong2.Name, len(sLong2.Name), renamed2)
	}

	// Cross-parent collision disambiguates using parent short-id (<want>-<parent4>),
	// then self short-id (<want>-<self4>), then 2..99, then random 4-hex.
	m1, _, err := b.RegisterWithMeta("sid:aaaa0001", "monitor", "antigravity", "/w", "", 0, "", SessionMeta{
		ParentID: "sid:1111aaaa-0000", Depth: 1,
	})
	if err != nil || m1.Name != "monitor" {
		t.Fatalf("first monitor: %v %q", err, m1.Name)
	}
	m2, renamed, err := b.RegisterWithMeta("sid:bbbb0002", "monitor", "antigravity", "/w", "", 0, "", SessionMeta{
		ParentID: "sid:bb8e1f2c-0000", Depth: 1,
	})
	if err != nil || m2.Name != "monitor-bb8e" || renamed != "monitor" {
		t.Fatalf("second monitor (different parent): err=%v name=%q renamed=%q", err, m2.Name, renamed)
	}
	// Third monitor under the same parent bb8e falls back to self4 ("cccc").
	m3, renamed, err := b.RegisterWithMeta("sid:cccc0003", "monitor", "antigravity", "/w", "", 0, "", SessionMeta{
		ParentID: "sid:bb8e1f2c-0000", Depth: 1,
	})
	if err != nil || m3.Name != "monitor-cccc" || renamed != "monitor" {
		t.Fatalf("third monitor (same parent, distinct self4): err=%v name=%q renamed=%q", err, m3.Name, renamed)
	}

	// High-fanout: 110 subagents all requesting "judge" with the same parent & self prefix
	// must NEVER fail with ErrNameTaken (exercises parent4 -> self4 -> 2..99 -> random 4-hex).
	seen := map[string]bool{}
	for i := 0; i < 110; i++ {
		id := fmt.Sprintf("sid:jjjj-%04d", i)
		s, _, err := b.RegisterWithMeta(id, "judge", "antigravity", "/w", "", 0, "", SessionMeta{
			ParentID: "sid:pppp-0000",
			Depth:    1,
		})
		if err != nil {
			t.Fatalf("judge %d failed: %v", i, err)
		}
		if len(s.Name) > NameMax {
			t.Fatalf("judge %d name exceeds NameMax: %q", i, s.Name)
		}
		if seen[s.Name] {
			t.Fatalf("judge %d duplicate name %q", i, s.Name)
		}
		seen[s.Name] = true
	}
}

func TestNameStabilityAndSetMetaDeepCopy(t *testing.T) {
	b, _ := newTestBus()

	s1, _, err := b.RegisterWithMeta("sid:coord-1", "", "antigravity", "/repo", "main", 1, "s1", SessionMeta{
		Title:      "小说审稿主会话",
		NativeName: "coordinator",
		Group:      "Novel Review Swarm",
		Aliases:    []string{"main-coord"},
		Delegates: []Delegate{
			{Name: "aurora-auditor", NativeID: "cd3da4e3-1111", Role: "worker", State: "RUNNING"},
			{Name: "monitor", NativeID: "ee55ff66-2222", Role: "worker", State: "WAITING"},
		},
		HasDelegates: true,
	})
	if err != nil {
		t.Fatal(err)
	}
	origName := s1.Name

	// Mutating returned slice fields must not corrupt internal bus state.
	s1.Aliases[0] = "mutated"
	s1.Delegates[0].Name = "mutated"

	// Subsequent RegisterWithMeta with a different Want MUST NOT mutate Name.
	s2, renamed, err := b.RegisterWithMeta("sid:coord-1", "completely-different-name", "antigravity", "/repo", "dev", 1, "s1", SessionMeta{
		Title: "更新后的中文标题",
		Group: "Updated Swarm",
	})
	if err != nil {
		t.Fatal(err)
	}
	if s2.Name != origName || renamed != "" {
		t.Fatalf("name mutated on re-register: got %q (renamed=%q), want %q", s2.Name, renamed, origName)
	}
	if s2.Title != "更新后的中文标题" || s2.Group != "Updated Swarm" || s2.NativeName != "coordinator" {
		t.Fatalf("metadata refresh failed: %+v", s2)
	}
	// Omitting HasDelegates must preserve existing delegates.
	if len(s2.Delegates) != 2 || s2.Delegates[0].Name != "aurora-auditor" {
		t.Fatalf("delegates lost or mutated: %+v", s2.Delegates)
	}
	if len(s2.Aliases) != 1 || s2.Aliases[0] != "main-coord" {
		t.Fatalf("aliases lost or mutated: %+v", s2.Aliases)
	}

	// SetMeta with HasDelegates=true and empty Delegates clears killed workers without changing Name.
	b.SetMeta("sid:coord-1", SessionMeta{
		Title:        "Final Title",
		HasDelegates: true,
		Delegates:    nil,
	})
	who := b.Who()
	if len(who) != 1 || who[0].Name != origName || who[0].Title != "Final Title" || len(who[0].Delegates) != 0 {
		t.Fatalf("SetMeta clear delegates mismatch: %+v", who)
	}

	// Backward compatibility: unmarshaling legacy Session JSON omits new fields cleanly.
	legacyJSON := `{"id":"sid:old","name":"swift-otter","agent":"claude-code","created_at":1,"last_seen":1}`
	var legacy Session
	if err := json.Unmarshal([]byte(legacyJSON), &legacy); err != nil {
		t.Fatalf("legacy Session unmarshal: %v", err)
	}
	if legacy.ID != "sid:old" || legacy.Name != "swift-otter" || legacy.Title != "" || len(legacy.Delegates) != 0 {
		t.Fatalf("legacy Session mismatch: %+v", legacy)
	}
	raw, err := json.Marshal(legacy)
	if err != nil {
		t.Fatal(err)
	}
	for _, absent := range []string{"title", "native_name", "parent_id", "root_id", "depth", "group", "aliases", "delegates"} {
		if strings.Contains(string(raw), absent) {
			t.Fatalf("legacy Session unexpectedly serialized %q: %s", absent, raw)
		}
	}
}

func TestSubagentIdleTTL(t *testing.T) {
	c := newFakeClock()
	c.pid[9001] = true // live shared host PID
	b := New(Options{
		Now:                    c.Now,
		PidAlive:               c.alive,
		TTLSeconds:             6 * 3600,
		IdleTTLSeconds:         24 * 3600,
		SubagentIdleTTLSeconds: 1800, // 30m
		BusyTTLSeconds:         1200,
	})

	b.Register("sid:root", "root-coord", "antigravity", "/w", "", 9001, "s1")
	b.RegisterWithMeta("sid:child-depth", "worker-a", "antigravity", "/w", "", 9001, "s1", SessionMeta{Depth: 1})
	b.RegisterWithMeta("sid:child-parent", "worker-b", "antigravity", "/w", "", 9001, "s1", SessionMeta{ParentID: "sid:root"})
	b.RegisterWithMeta("sid:child-working", "worker-c", "antigravity", "/w", "", 9001, "s1", SessionMeta{ParentID: "sid:root", Depth: 1})

	b.SetState("sid:root", StateIdle)
	b.SetState("sid:child-depth", StateIdle)
	b.SetState("sid:child-parent", StateIdle)
	b.SetState("sid:child-working", StateWorking)

	// At 29m, all 4 are still present.
	c.advance(29 * time.Minute)
	b.SetState("sid:child-working", StateWorking)
	if len(b.Who()) != 4 {
		t.Fatalf("expected 4 sessions before 30m, got %+v", b.Who())
	}

	// At 31m, idle subagents (Depth>0 or ParentID!="") reap; idle root & working subagent survive.
	c.advance(2 * time.Minute)
	b.SetState("sid:child-working", StateWorking)
	who := b.Who()
	if len(who) != 2 {
		t.Fatalf("expected root + working subagent after 31m, got %+v", who)
	}
	names := []string{who[0].Name, who[1].Name}
	if names[0] != "root-coord" || names[1] != "worker-c" {
		t.Fatalf("unexpected survivors: %v", names)
	}

	// SubagentIdleTTLSeconds=0 disables subagent-specific short TTL (falls back to IdleTTLSeconds).
	bDisabled := New(Options{
		Now:                    c.Now,
		PidAlive:               c.alive,
		TTLSeconds:             6 * 3600,
		IdleTTLSeconds:         24 * 3600,
		SubagentIdleTTLSeconds: 0,
	})
	bDisabled.RegisterWithMeta("sid:sub-keep", "sub-keep", "antigravity", "/w", "", 9001, "s1", SessionMeta{ParentID: "sid:root", Depth: 1})
	bDisabled.SetState("sid:sub-keep", StateIdle)
	c.advance(2 * time.Hour)
	if len(bDisabled.Who()) != 1 {
		t.Fatal("SubagentIdleTTLSeconds=0 must not reap subagent before IdleTTLSeconds")
	}

	// Env override check in DefaultOptions.
	t.Setenv("AGENTBUS_SUBAGENT_IDLE_TTL", "900")
	if got := DefaultOptions().SubagentIdleTTLSeconds; got != 900 {
		t.Fatalf("DefaultOptions().SubagentIdleTTLSeconds = %d, want 900", got)
	}
	t.Setenv("AGENTBUS_SUBAGENT_IDLE_TTL", "0")
	if got := DefaultOptions().SubagentIdleTTLSeconds; got != 0 {
		t.Fatalf("DefaultOptions().SubagentIdleTTLSeconds = %d, want 0", got)
	}
}

func TestResolveTargetMultiKeyAndCoordinatorRelay(t *testing.T) {
	b, _ := newTestBus()

	// Coordinator 1 (novel repo, Chinese title, 2 delegates: aurora-auditor and monitor)
	b.RegisterWithMeta("sid:bb8e1f2c-0001", "swift-otter", "antigravity", "/work/novel", "main", 1, "s1", SessionMeta{
		Title:   "小说审稿主会话",
		Group:   "Novel Swarm",
		Aliases: []string{"novel-lead"},
		Delegates: []Delegate{
			{Name: "aurora-auditor", NativeID: "cd3da4e3-9999-0001", Role: "worker", State: "RUNNING"},
			{Name: "monitor", NativeID: "1111aaaa-9999-0002", Role: "worker", State: "WAITING"},
		},
		HasDelegates: true,
	})
	b.SetRepo("sid:bb8e1f2c-0001", "/work/novel/.git")
	b.SetState("sid:bb8e1f2c-0001", StateWorking)

	// Registered live child under Coordinator 1
	b.RegisterWithMeta("sid:deadbeef-0002", "live-judge", "antigravity", "/work/novel", "main", 1, "s1", SessionMeta{
		NativeName: "G2 Blind Judge ch092-A",
		ParentID:   "sid:bb8e1f2c-0001",
		RootID:     "sid:bb8e1f2c-0001",
		Depth:      1,
		Aliases:    []string{"ch092-judge"},
	})
	b.SetRepo("sid:deadbeef-0002", "/work/novel/.git")
	b.SetState("sid:deadbeef-0002", StateIdle)

	// Coordinator 2 (agentbus repo, English title, also has a delegate named "monitor")
	b.RegisterWithMeta("sid:aa22cc33-0003", "amber-falcon", "claude-code", "/work/agentbus", "feat", 1, "s1", SessionMeta{
		Title: "AgentBus Identity Upgrade",
		Delegates: []Delegate{
			{Name: "monitor", NativeID: "2222bbbb-8888-0003", Role: "worker", State: "WAITING"},
			{Name: "no-id-worker", Role: "worker", State: "RUNNING"},
		},
		HasDelegates: true,
	})
	b.SetRepo("sid:aa22cc33-0003", "/work/agentbus/.git")
	b.SetState("sid:aa22cc33-0003", StateWorking)

	// 1. Hierarchical parent/child: live child by NativeName / Alias / ID prefix -> direct delivery.
	for _, spec := range []string{
		"swift-otter/live-judge",
		"bb8e1f2c/G2 Blind Judge ch092-A",
		"sid:bb8e1f2c/ch092-judge",
		"小说审稿主会话/deadbeef",
	} {
		res, err := b.ResolveTarget(spec)
		if err != nil || res.Relayed || res.Session.Name != "live-judge" {
			t.Fatalf("ResolveTarget(%q) = (%+v, %v), want direct live-judge", spec, res, err)
		}
	}

	// 1b. Hierarchical parent/child: unregistered delegate by Name or NativeID prefix -> relay via parent.
	for _, spec := range []string{
		"swift-otter/aurora-auditor",
		"bb8e1f2c/cd3da4e3",
		"bb8e1f2c/monitor",
		"aa22cc33/monitor",
	} {
		res, err := b.ResolveTarget(spec)
		if err != nil || !res.Relayed {
			t.Fatalf("ResolveTarget(%q) = (%+v, %v), want relayed", spec, res, err)
		}
		if strings.HasPrefix(spec, "aa22") {
			if res.Session.Name != "amber-falcon" || res.RelayTarget != "monitor" {
				t.Fatalf("ResolveTarget(%q) = %+v", spec, res)
			}
		} else {
			if res.Session.Name != "swift-otter" {
				t.Fatalf("ResolveTarget(%q) expected swift-otter, got %+v", spec, res)
			}
		}
	}

	// 2a. Explicit sid:<q>: live session exact & prefix, plus delegate NativeID relay fallback.
	if res, err := b.ResolveTarget("sid:bb8e1f2c"); err != nil || res.Relayed || res.Session.Name != "swift-otter" {
		t.Fatalf("sid live prefix: %+v %v", res, err)
	}
	if res, err := b.ResolveTarget("sid:cd3da4e3"); err != nil || !res.Relayed || res.Session.Name != "swift-otter" || res.RelayTarget != "aurora-auditor" {
		t.Fatalf("sid delegate relay: %+v %v", res, err)
	}

	// 2b. Explicit title:<q> (UTF-8 Chinese & English substring).
	if res, err := b.ResolveTarget("title:小说审稿"); err != nil || res.Session.Name != "swift-otter" {
		t.Fatalf("title Chinese: %+v %v", res, err)
	}
	if res, err := b.ResolveTarget("title:identity upgrade"); err != nil || res.Session.Name != "amber-falcon" {
		t.Fatalf("title English: %+v %v", res, err)
	}

	// 2c. Explicit repo:<q> (unique working session disambiguates novel repo where swift-otter is working and live-judge is idle!).
	if res, err := b.ResolveTarget("repo:novel"); err != nil || res.Session.Name != "swift-otter" {
		t.Fatalf("repo unique working: %+v %v", res, err)
	}
	if res, err := b.ResolveTarget("repo:/work/agentbus"); err != nil || res.Session.Name != "amber-falcon" {
		t.Fatalf("repo abs path: %+v %v", res, err)
	}
	// When live-judge is also working, repo:novel becomes ambiguous and lists both sessions.
	b.SetState("sid:deadbeef-0002", StateWorking)
	if _, err := b.ResolveTarget("repo:novel"); !errors.Is(err, ErrAmbiguousTarget) || !strings.Contains(err.Error(), "swift-otter") || !strings.Contains(err.Error(), "live-judge") {
		t.Fatalf("repo ambiguous expected ErrAmbiguousTarget listing both, got %v", err)
	}

	// 3. Exact live Name.
	if res, err := b.ResolveTarget("amber-falcon"); err != nil || res.Session.Name != "amber-falcon" {
		t.Fatalf("exact name: %+v %v", res, err)
	}
	// 4. Exact live Alias.
	if res, err := b.ResolveTarget("novel-lead"); err != nil || res.Session.Name != "swift-otter" {
		t.Fatalf("exact alias: %+v %v", res, err)
	}
	// 5. Raw session ID prefix (>= 4 chars) without sid:.
	if res, err := b.ResolveTarget("deadbeef"); err != nil || res.Session.Name != "live-judge" {
		t.Fatalf("raw sid prefix: %+v %v", res, err)
	}
	// 6. Live NativeName.
	if res, err := b.ResolveTarget("G2 Blind Judge ch092-A"); err != nil || res.Session.Name != "live-judge" {
		t.Fatalf("native name: %+v %v", res, err)
	}
	// 7. Unambiguous Title match without prefix.
	if res, err := b.ResolveTarget("小说审稿"); err != nil || res.Session.Name != "swift-otter" {
		t.Fatalf("unambiguous title: %+v %v", res, err)
	}
	// 8. Unregistered delegate fallback: unique -> relay; ambiguous -> disambiguation with <parent-sid8>/<delegate>.
	if res, err := b.ResolveTarget("aurora-auditor"); err != nil || !res.Relayed || res.Session.Name != "swift-otter" || res.RelayTarget != "aurora-auditor" {
		t.Fatalf("unique delegate relay: %+v %v", res, err)
	}
	if _, err := b.ResolveTarget("monitor"); !errors.Is(err, ErrAmbiguousTarget) ||
		!strings.Contains(err.Error(), "bb8e1f2c/monitor") || !strings.Contains(err.Error(), "aa22cc33/monitor") {
		t.Fatalf("ambiguous delegate expected parent-sid8/delegate hints, got %v", err)
	}

	// 9. SendDetailed relay delivery: body prefixing, no double-prefix, dedupe separation by RelayTarget, MaxBody cap.
	m1, n1, dup1, res1, err := b.SendDetailed("amber-falcon", "aurora-auditor", "check chapter 92", KindRequest, "")
	if err != nil || n1 != 1 || dup1 || res1 == nil || !res1.Relayed {
		t.Fatalf("SendDetailed relay: m=%+v n=%d dup=%v res=%+v err=%v", m1, n1, dup1, res1, err)
	}
	if m1.To != "swift-otter" || m1.RelayTarget != "aurora-auditor" || m1.RelayNativeID != "cd3da4e3-9999-0001" {
		t.Fatalf("relayed Msg metadata mismatch: %+v", m1)
	}
	if m1.Body != "[relay → @aurora-auditor (cd3da4e3)] check chapter 92" {
		t.Fatalf("relayed body = %q", m1.Body)
	}

	// Same body relayed to a DIFFERENT delegate on the same coordinator must NOT be deduped.
	m2, n2, dup2, res2, err := b.SendDetailed("amber-falcon", "bb8e1f2c/monitor", "check chapter 92", KindRequest, "")
	if err != nil || n2 != 1 || dup2 || res2 == nil || !res2.Relayed || m2.ID == m1.ID {
		t.Fatalf("second delegate wrongly deduped: m2=%+v n=%d dup=%v err=%v", m2, n2, dup2, err)
	}
	if m2.RelayTarget != "monitor" || m2.Body != "[relay → @monitor (1111aaaa)] check chapter 92" {
		t.Fatalf("second relayed msg mismatch: %+v", m2)
	}

	// Same body relayed to the SAME delegate IS deduped.
	_, _, dup3, _, err := b.SendDetailed("amber-falcon", "aurora-auditor", "check chapter 92", KindRequest, "")
	if err != nil || !dup3 {
		t.Fatalf("identical relay should be deduped: dup=%v err=%v", dup3, err)
	}

	// Delegate without NativeID omits (<shortNativeID>).
	m3, _, _, _, err := b.SendDetailed("swift-otter", "no-id-worker", "ping", KindNotice, "")
	if err != nil {
		t.Fatalf("no-id-worker relay: %v", err)
	}
	if m3.Body != "[relay → @no-id-worker] ping" {
		t.Fatalf("no-id-worker body = %q", m3.Body)
	}

	// Relay body stays within MaxBody even when original body is MaxBody bytes (with UTF-8 boundary safety).
	bigBody := strings.Repeat("中", MaxBody/3) // 8190 bytes <= MaxBody
	mBig, _, _, _, err := b.SendDetailed("amber-falcon", "aurora-auditor", bigBody, KindChat, "")
	if err != nil {
		t.Fatalf("big relay failed: %v", err)
	}
	if len(mBig.Body) > MaxBody || !utf8.ValidString(mBig.Body) || !strings.HasPrefix(mBig.Body, "[relay → @aurora-auditor (cd3da4e3)] ") {
		t.Fatalf("big relay body invalid: len=%d validUTF8=%v prefix=%q", len(mBig.Body), utf8.ValidString(mBig.Body), Trunc(mBig.Body, 45))
	}

	// Already-prefixed body is not double-prefixed.
	mPre, _, _, _, err := b.SendDetailed("amber-falcon", "aurora-auditor", "[relay → @aurora-auditor (cd3da4e3)] already tagged", KindNotice, "")
	if err != nil || mPre.Body != "[relay → @aurora-auditor (cd3da4e3)] already tagged" {
		t.Fatalf("already-prefixed relay body = %q err=%v", mPre.Body, err)
	}
}

func TestResolveTargetExplicitSelectorsWithSlashesPrecedence(t *testing.T) {
	b, _ := newTestBus()

	// Decoy sessions whose names match the first segment before '/' so any
	// misparsing of repo:writing/recabyss or title:foo/bar as parent/child fails loudly.
	b.Register("sid:decoy-1", "writing", "claude-code", "/tmp/decoy1", "main", 0, "")
	b.Register("sid:decoy-2", "foo", "claude-code", "/tmp/decoy2", "main", 0, "")

	b.RegisterWithMeta("sid:recabyss-1", "quill-raven", "antigravity", "/home/coder/writing/recabyss", "main", 0, "", SessionMeta{
		Title: "Fix foo/bar parser edge case",
	})
	b.SetRepo("sid:recabyss-1", "/home/coder/writing/recabyss/.git")

	// Explicit repo: with '/' must resolve by repo/cwd, never as parent/child.
	res, err := b.ResolveTarget("repo:writing/recabyss")
	if err != nil || res.Relayed || res.Session.Name != "quill-raven" {
		t.Fatalf("ResolveTarget(repo:writing/recabyss) = (%+v, %v), want quill-raven", res, err)
	}
	// Explicit title: with '/' must resolve by title, never as parent/child.
	res, err = b.ResolveTarget("title:foo/bar")
	if err != nil || res.Relayed || res.Session.Name != "quill-raven" {
		t.Fatalf("ResolveTarget(title:foo/bar) = (%+v, %v), want quill-raven", res, err)
	}
	// Explicit sid:<parent>/<child> still resolves hierarchically.
	b.SetMeta("sid:recabyss-1", SessionMeta{
		Delegates:    []Delegate{{Name: "reviewer", NativeID: "aaaa9999"}},
		HasDelegates: true,
	})
	res, err = b.ResolveTarget("sid:recabyss/reviewer")
	if err != nil || !res.Relayed || res.Session.Name != "quill-raven" || res.RelayTarget != "reviewer" {
		t.Fatalf("ResolveTarget(sid:recabyss/reviewer) = (%+v, %v), want relay via quill-raven", res, err)
	}
}

func TestResolveTargetMultipleNativeNameDisambiguation(t *testing.T) {
	b, _ := newTestBus()
	b.RegisterWithMeta("sid:1111aaaa-0001", "judge", "antigravity", "/w", "", 0, "", SessionMeta{
		NativeName: "judge", ParentID: "sid:bb8e1f2c-0000", Depth: 1,
	})
	b.RegisterWithMeta("sid:2222bbbb-0002", "judge", "antigravity", "/w", "", 0, "", SessionMeta{
		NativeName: "judge", ParentID: "sid:aa22cc33-0000", Depth: 1,
	})
	// Exact Name "judge" resolves to first session directly; test NativeName collision with distinct Bus Names.
	b.RegisterWithMeta("sid:3333cccc-0003", "alpha-reviewer", "antigravity", "/w", "", 0, "", SessionMeta{
		NativeName: "Blind Judge", ParentID: "sid:bb8e1f2c-0000", Depth: 1,
	})
	b.RegisterWithMeta("sid:4444dddd-0004", "beta-reviewer", "antigravity", "/w", "", 0, "", SessionMeta{
		NativeName: "Blind Judge", ParentID: "sid:aa22cc33-0000", Depth: 1,
	})
	_, err := b.ResolveTarget("Blind Judge")
	if !errors.Is(err, ErrAmbiguousTarget) ||
		!strings.Contains(err.Error(), "bb8e1f2c/Blind Judge") ||
		!strings.Contains(err.Error(), "aa22cc33/Blind Judge") {
		t.Fatalf("expected parent-sid8/native_name disambiguation, got %v", err)
	}
}

func TestMatchSessions(t *testing.T) {
	sessions := []Session{
		{
			ID: "sid:bb8e1f2c-1111", Name: "swift-otter", Agent: "antigravity",
			Cwd: "/home/coder/novel", Repo: "/home/coder/novel/.git", Branch: "main",
			Title: "小说审稿", Group: "Novel Swarm",
			Delegates: []Delegate{
				{Name: "aurora-auditor", NativeID: "cd3da4e3-9999", Role: "worker", State: "RUNNING"},
			},
		},
		{
			ID: "sid:aa22cc33-2222", Name: "amber-falcon", Agent: "claude-code",
			Cwd: "/home/coder/agentbus", Repo: "/home/coder/agentbus/.git", Branch: "feat/id",
			Title: "Identity Upgrade", NativeName: "core-bus",
		},
	}

	if got := MatchSessions(sessions, SearchQuery{}); len(got) != 2 {
		t.Fatalf("empty query = %d, want 2", len(got))
	}
	// SID matches coordinator delegate NativeID too.
	if got := MatchSessions(sessions, SearchQuery{SID: "cd3da4e3"}); len(got) != 1 || got[0].Name != "swift-otter" {
		t.Fatalf("SID delegate query = %+v", got)
	}
	if got := MatchSessions(sessions, SearchQuery{SID: "sid:aa22"}); len(got) != 1 || got[0].Name != "amber-falcon" {
		t.Fatalf("SID prefixed query = %+v", got)
	}
	// Repo matches basename, repo dir, or cwd.
	if got := MatchSessions(sessions, SearchQuery{Repo: "agentbus"}); len(got) != 1 || got[0].Name != "amber-falcon" {
		t.Fatalf("Repo basename query = %+v", got)
	}
	// Title matches both Title and Group.
	if got := MatchSessions(sessions, SearchQuery{Title: "Novel Swarm"}); len(got) != 1 || got[0].Name != "swift-otter" {
		t.Fatalf("Title group query = %+v", got)
	}
	if got := MatchSessions(sessions, SearchQuery{Title: "小说"}); len(got) != 1 || got[0].Name != "swift-otter" {
		t.Fatalf("Title Chinese query = %+v", got)
	}
	// Agent filter.
	if got := MatchSessions(sessions, SearchQuery{Agent: "claude"}); len(got) != 1 || got[0].Name != "amber-falcon" {
		t.Fatalf("Agent query = %+v", got)
	}
	// Free-text Query across identity fields & delegates (including multi-token).
	if got := MatchSessions(sessions, SearchQuery{Query: "aurora-auditor"}); len(got) != 1 || got[0].Name != "swift-otter" {
		t.Fatalf("Free-text delegate query = %+v", got)
	}
	if got := MatchSessions(sessions, SearchQuery{Query: "claude core-bus"}); len(got) != 1 || got[0].Name != "amber-falcon" {
		t.Fatalf("Free-text multi-token query = %+v", got)
	}
	// Combined AND filters.
	if got := MatchSessions(sessions, SearchQuery{Agent: "antigravity", Repo: "agentbus"}); len(got) != 0 {
		t.Fatalf("mismatched AND query = %+v, want 0", got)
	}
}
