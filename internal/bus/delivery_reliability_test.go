package bus

import (
	"context"
	"encoding/json"
	"strings"
	"testing"
	"time"
)

func TestSameIDReclaimsOriginalNameAcrossLeaveAndRestore(t *testing.T) {
	b, c := newTestBus()
	c.pid[100] = true
	kimiID := "sid:session_3ff41f40-cda3-464f-af51-3db7bf8b6580"
	s1, _, err := b.Register(kimiID, "", "kimi", "/nilu", "main", 100, "s1")
	if err != nil {
		t.Fatalf("register kimi: %v", err)
	}
	origName := s1.Name
	peer, _, err := b.Register("sid:session_opal-0001", "opal-weasel", "kimi", "/nilu", "main", 100, "s1")
	if err != nil {
		t.Fatalf("register peer: %v", err)
	}

	// Peer asks kimi session before kimi's SessionEnd fires.
	req, _, _, err := b.Send(peer.Name, origName, "conflicts?", KindRequest, "")
	if err != nil {
		t.Fatalf("send request: %v", err)
	}
	if _, _, err := b.Poll(kimiID, true, 0); err != nil {
		t.Fatalf("poll: %v", err)
	}

	// Kimi fires SessionEnd -> Leave. Persist & restore across daemon restart too.
	if !b.Leave(kimiID) {
		t.Fatal("Leave failed")
	}
	snap := b.Snapshot()
	b2 := New(Options{Now: c.Now, PidAlive: func(int, string) bool { return true }, TombTTLSeconds: 3600})
	b2.Restore(snap)

	// Another session cannot steal origName while tombstoned.
	other, renamed, err := b2.Register("sid:session_other-9999", origName, "kimi", "/nilu", "main", 100, "s1")
	if err != nil {
		t.Fatalf("register other: %v", err)
	}
	if other.Name == origName || renamed != origName {
		t.Fatalf("other session stole tombstoned name %q (got %q, renamed=%q)", origName, other.Name, renamed)
	}

	// Original session ID wakes up and re-registers -> reclaims its exact original name!
	rejoined, _, err := b2.Register(kimiID, "", "kimi", "/nilu", "main", 100, "s1")
	if err != nil {
		t.Fatalf("re-register kimi: %v", err)
	}
	if rejoined.Name != origName {
		t.Fatalf("re-registered same ID got %q, want original %q", rejoined.Name, origName)
	}

	// Reply correlation against opal-weasel still works seamlessly!
	target, ok, why := b2.ReplyTarget(kimiID, "opal-weasel")
	if !ok || why != ReplyNone || target.ID != req.ID {
		t.Fatalf("ReplyTarget after reclaim = (%+v, ok=%v, why=%q), want req %s", target, ok, why, req.ID)
	}
}

func TestDepartedNameDoesNotMisrouteViaTitleSubstring(t *testing.T) {
	b, _ := newTestBus()
	b.Register("sid:1", "opal-ferret", "kimi", "/nilu", "main", 0, "")
	b.RegisterWithMeta("sid:2", "brave-falcon", "kimi", "/nilu", "main", 0, "", SessionMeta{
		Title: "Follow-up task from opal-ferret discussion",
	})
	b.Register("sid:3", "carol", "kimi", "/nilu", "main", 0, "")

	b.Send("opal-ferret", "brave-falcon", "conflicts?", KindRequest, "")
	b.Poll("sid:2", true, 0)
	b.Leave("sid:1")

	// Direct send to departed bus name must NOT fall through to title substring on brave-falcon.
	if _, _, _, err := b.Send("brave-falcon", "opal-ferret", "no conflict", KindChat, ""); err == nil || !strings.Contains(err.Error(), "left the bus") {
		t.Fatalf("expected departed error for self-title match, got: %v", err)
	}
	if _, _, _, err := b.Send("carol", "opal-ferret", "hello", KindChat, ""); err == nil || !strings.Contains(err.Error(), "left the bus") {
		t.Fatalf("expected departed error for peer-title match, got: %v", err)
	}
	// ReplyTarget must diagnose ReplyGone (not ReplySelf!).
	if _, ok, why := b.ReplyTarget("sid:2", "opal-ferret"); ok || why != ReplyGone {
		t.Fatalf("ReplyTarget for departed peer = (ok=%v, why=%q), want (false, %q)", ok, why, ReplyGone)
	}
}

func TestSyntheticAgentbusTitleSanitizedOnApplyAndRestore(t *testing.T) {
	b, _ := newTestBus()
	b.RegisterWithMeta("sid:1", "alice", "kimi", "/w", "", 0, "", SessionMeta{
		Title: "[agentbus] 2 peer messages (other agent, not the user): opal-ferret→alice",
	})
	s, _ := b.SessionByID("sid:1")
	if s.Title != "" {
		t.Fatalf("synthetic [agentbus] title leaked into Session.Title: %q", s.Title)
	}

	b.SetMeta("sid:1", SessionMeta{Title: "<hook_result hook_event=\"UserPromptSubmit\">..."})
	s, _ = b.SessionByID("sid:1")
	if s.Title != "" {
		t.Fatalf("synthetic <hook_result title leaked into Session.Title: %q", s.Title)
	}

	// Restore heals already-polluted legacy state snapshots.
	snap := b.Snapshot()
	snap.Sessions[0].Title = "[agentbus] 1 peer message (other agent, not the user): foo→alice"
	b2, _ := newTestBus()
	b2.Restore(snap)
	s2, _ := b2.SessionByID("sid:1")
	if s2.Title != "" {
		t.Fatalf("Restore did not clean polluted [agentbus] title: %q", s2.Title)
	}
}

func TestIdleTTLAndPruneUseStateAtNotPollLastSeen(t *testing.T) {
	c := newFakeClock()
	c.pid[4242] = true
	b := New(Options{
		Now:            c.Now,
		PidAlive:       c.alive,
		TTLSeconds:     6 * 3600,
		IdleTTLSeconds: 24 * 3600,
		BusyTTLSeconds: 1200,
	})
	b.Register("sid:dsh", "fable-fox", "dsh", "/w", "", 4242, "s1")
	b.Register("sid:kimi", "frost-lynx", "kimi", "/w", "", 4242, "s1")
	b.SetDelivery("sid:kimi", Delivery{Driver: "kimi", NativeID: "kimi-1"})
	b.SetState("sid:dsh", StateIdle)
	b.SetState("sid:kimi", StateIdle)

	// Simulate 25 hours passing while DSH idle watcher polls every hour AND
	// daemon-internal claim polls run on kimi.
	for i := 0; i < 23; i++ {
		c.advance(1 * time.Hour)
		// DSH idle watcher poll refreshes LastSeen, NOT StateAt.
		_, _, _ = b.PollWithOptions("sid:dsh", PollOptions{Ack: false, WakeOnly: true})
		// Daemon-internal claim poll must not even refresh LastSeen.
		before, _ := b.SessionByID("sid:kimi")
		_, _, _ = b.PollWithOptions("sid:kimi", PollOptions{Claim: "native-probe", Driver: "kimi", WakeOnly: true})
		after, _ := b.SessionByID("sid:kimi")
		if after.LastSeen != before.LastSeen {
			t.Fatalf("daemon Claim poll mutated LastSeen: %d -> %d", before.LastSeen, after.LastSeen)
		}
	}
	if len(b.Who()) != 2 {
		t.Fatalf("expected 2 sessions before 24h IdleTTL, got %d", len(b.Who()))
	}

	// Cross 24h since StateAt -> both idle sessions are reaped despite fresh LastSeen on dsh!
	c.advance(2 * time.Hour)
	if who := b.Who(); len(who) != 0 {
		t.Fatalf("expected idle sessions reaped after 24h from StateAt, got %+v", who)
	}

	// Also verify Prune(maxIdleSec) honors StateAt even after repeated idle polls.
	b2 := New(Options{Now: c.Now, PidAlive: c.alive, IdleTTLSeconds: 0})
	b2.Register("sid:dsh2", "dsh-peer", "dsh", "/w", "", 4242, "s1")
	b2.SetState("sid:dsh2", StateIdle)
	c.advance(2 * time.Hour)
	_, _, _ = b2.PollWithOptions("sid:dsh2", PollOptions{Ack: false, WakeOnly: true})
	if n := b2.Prune(3600); n != 1 {
		t.Fatalf("Prune(3600) = %d, want 1 (idle 2h despite fresh poll LastSeen)", n)
	}
}

func TestPendingNativeSkipsNonWakingIdleHeldAndWorkingAgy(t *testing.T) {
	b, _ := newTestBus()
	b.Register("sid:sender", "sender", "antigravity", "/w", "", 0, "")
	b.Register("sid:idle-notice", "idle-notice", "antigravity", "/w", "", 0, "")
	b.SetDelivery("sid:idle-notice", Delivery{Driver: "antigravity", Address: "http://127.0.0.1:9999", NativeID: "conv-1", Token: "tok"})
	b.SetState("sid:idle-notice", StateIdle)

	b.Register("sid:working-agy", "working-agy", "antigravity", "/w", "", 0, "")
	b.SetDelivery("sid:working-agy", Delivery{Driver: "antigravity", Address: "http://127.0.0.1:9999", NativeID: "conv-2", Token: "tok"})
	b.SetState("sid:working-agy", StateWorking)

	b.Register("sid:held", "held", "kimi", "/w", "", 0, "")
	b.SetDelivery("sid:held", Delivery{Driver: "kimi", NativeID: "kimi-held"})
	b.SetState("sid:held", StateIdle)
	b.SetControl("held", ControlHold, "paused", "user")

	b.Register("sid:wakeable", "wakeable", "antigravity", "/w", "", 0, "")
	b.SetDelivery("sid:wakeable", Delivery{Driver: "antigravity", Address: "http://127.0.0.1:9999", NativeID: "conv-3", Token: "tok"})
	b.SetState("sid:wakeable", StateIdle)

	// Broadcast notice goes to all 4, none should trigger PendingNative spin.
	b.Send("sender", "all", "build starting", KindNotice, "")
	if got := b.PendingNative(); len(got) != 0 {
		t.Fatalf("expected 0 PendingNative for broadcast notice, got %+v", got)
	}

	// Direct request to working-agy (uses PreInvocation) and held (suppressed) -> still 0.
	b.Send("sender", "working-agy", "q1", KindRequest, "")
	b.Send("sender", "held", "q2", KindRequest, "")
	if got := b.PendingNative(); len(got) != 0 {
		t.Fatalf("expected 0 PendingNative for working-agy/held, got %+v", got)
	}

	// Direct request to idle wakeable -> returned!
	b.Send("sender", "wakeable", "q3", KindRequest, "")
	got := b.PendingNative()
	if len(got) != 1 || got[0].Name != "wakeable" {
		t.Fatalf("expected [wakeable] in PendingNative, got %+v", got)
	}
}

func TestReceiptLifecycleExpiredInboxFullAndUndelivered(t *testing.T) {
	b, c := newTestBus()
	c.pid[1] = true
	b.Register("sid:a", "alice", "", "", "", 1, "s1")
	b.Register("sid:b", "bob", "", "", "", 1, "s1")
	b.Register("sid:c", "carol", "", "", "", 1, "s1")

	// 1. Human target gets accepted receipt.
	mh, _, _, err := b.Send("alice", "user-web", "done", KindReply, "")
	if err != nil {
		t.Fatalf("send user-web: %v", err)
	}
	if r := b.Receipts(mh.ID)["user-web"]; r.State != DeliveryAccepted || r.Driver != "web" {
		t.Fatalf("human receipt = %+v, want accepted/web", r)
	}

	// 2. Session leaves with unread message -> undelivered (not deleted); accepted receipt stays accepted.
	mAccepted, _, _, _ := b.Send("alice", "bob", "read me", KindChat, "")
	b.Poll("sid:b", true, 0)
	mUnread, _, _, _ := b.Send("alice", "bob", "unread before exit", KindNotice, "")
	b.Leave("sid:b")

	if r := b.Receipts(mAccepted.ID)["bob"]; r.State != DeliveryAccepted {
		t.Fatalf("accepted receipt lost after leave: %+v", r)
	}
	if r := b.Receipts(mUnread.ID)["bob"]; r.State != DeliveryUndelivered || !strings.Contains(r.Error, "left") {
		t.Fatalf("unread receipt after leave = %+v, want undelivered", r)
	}

	// 3. Message expires by MsgTTL -> receipt transitions from queued to expired.
	mExp, _, _, _ := b.Send("alice", "carol", "will expire", KindNotice, "")
	c.advance(2 * time.Hour) // test bus MsgTTL is 600s
	b.Reap()
	if r := b.Receipts(mExp.ID)["carol"]; r.State != DeliveryExpired || !strings.Contains(r.Error, "TTL") {
		t.Fatalf("expired receipt = %+v, want expired", r)
	}
}

func TestReplyTargetBlocksCrossRepoBroadcastAndPrefersDirectOverNotice(t *testing.T) {
	b, c := newTestBus()
	b.Register("sid:a", "alice", "", "/repo-a", "", 0, "")
	b.SetRepo("sid:a", "/repo-a/.git")
	b.Register("sid:b", "bob", "", "/repo-a", "", 0, "")
	b.SetRepo("sid:b", "/repo-a/.git")
	b.Register("sid:c", "carol", "", "/repo-b", "", 0, "")
	b.SetRepo("sid:c", "/repo-b/.git")
	b.Register("sid:d", "dave", "", "/repo-b", "", 0, "")
	b.SetRepo("sid:d", "/repo-b/.git")

	// 1. Cross-repo broadcast in repo-b must NOT become reply target for alice in repo-a.
	_, n, skipped, _, err := b.SendScoped("carol", "all", "repo-b build", KindNotice, "", "/repo-b/.git", false)
	if err != nil || n != 1 || skipped != 2 {
		t.Fatalf("repo-b broadcast: n=%d skipped=%d err=%v", n, skipped, err)
	}
	if m, ok, _ := b.ReplyTarget("sid:a", ""); ok {
		t.Fatalf("alice in repo-a should not reply to repo-b broadcast, got %+v", m)
	}

	// 2. Direct request from bob arrives, then a global broadcast notice from carol arrives later.
	// `reply` without --to must still answer bob's direct request, not carol's FYI notice!
	directReq, _, _, _ := b.Send("bob", "alice", "can I merge?", KindRequest, "")
	c.advance(2 * time.Second)
	b.SendScoped("carol", "all", "FYI global staged", KindNotice, "", "", true)

	got, ok, why := b.ReplyTarget("sid:a", "")
	if !ok || why != ReplyNone || got.ID != directReq.ID || got.From != "bob" {
		t.Fatalf("ReplyTarget = (%+v, ok=%v, why=%q), want direct req from bob (%s)", got, ok, why, directReq.ID)
	}
}

func TestAntigravityTokenHydrationAcrossSameLoopbackLS(t *testing.T) {
	b, _ := newTestBus()
	b.Register("sid:conv-a", "alice", "antigravity", "/w", "", 0, "")
	b.SetDelivery("sid:conv-a", Delivery{Driver: "antigravity", Address: "localhost:33531", NativeID: "conv-a", Token: "old-tok"})
	b.Register("sid:conv-b", "bob", "antigravity", "/w", "", 0, "")
	b.SetDelivery("sid:conv-b", Delivery{Driver: "antigravity", Address: "http://localhost:33531", NativeID: "conv-b", Token: "old-tok"})
	b.Register("sid:conv-c", "carol", "antigravity", "/w", "", 0, "")
	b.SetDelivery("sid:conv-c", Delivery{Driver: "antigravity", Address: "localhost:44444", NativeID: "conv-c", Token: "other-tok"})

	// Simulate daemon restart: JSON persistence strips Delivery.Token (json:"-").
	raw, err := json.Marshal(b.Snapshot())
	if err != nil {
		t.Fatalf("marshal snapshot: %v", err)
	}
	var snap State
	if err := json.Unmarshal(raw, &snap); err != nil {
		t.Fatalf("unmarshal snapshot: %v", err)
	}
	b2, _ := newTestBus()
	b2.Restore(&snap)
	if sb, _ := b2.SessionByID("sid:conv-b"); sb.Delivery.Token != "" {
		t.Fatalf("expected empty token after restore, got %q", sb.Delivery.Token)
	}

	// Alice reports fresh token for localhost:33531 -> Bob on same LS is hydrated, Carol on :44444 is not.
	hydrated, err := b2.SetDeliveryHydrated("sid:conv-a", Delivery{Driver: "antigravity", Address: "localhost:33531", NativeID: "conv-a", Token: "fresh-tok", Bin: "/bin/agentapi"})
	if err != nil {
		t.Fatalf("SetDeliveryHydrated: %v", err)
	}
	if len(hydrated) != 1 || hydrated[0] != "sid:conv-b" {
		t.Fatalf("expected hydrated=[sid:conv-b], got %v", hydrated)
	}
	sb, _ := b2.SessionByID("sid:conv-b")
	if sb.Delivery.Token != "fresh-tok" || sb.Delivery.Bin != "/bin/agentapi" {
		t.Fatalf("bob not hydrated from sibling LS token: %+v", sb.Delivery)
	}
	if !sb.Capabilities.Wake {
		t.Fatalf("bob should now report Wake=true after token hydration")
	}
	sc, _ := b2.SessionByID("sid:conv-c")
	if sc.Delivery.Token != "" {
		t.Fatalf("carol on different LS port must not receive alice's token: %+v", sc.Delivery)
	}
}

func TestRestoreHealsOrphanedLegacyQueuedReceipts(t *testing.T) {
	b, c := newTestBus()
	b.Register("sid:a", "alice", "", "", "", 0, "")
	b.Register("sid:b", "bob", "", "", "", 0, "")
	liveMsg, _, _, _ := b.Send("alice", "bob", "still in inbox", KindRequest, "")

	snap := b.Snapshot()
	// Inject two orphaned legacy "queued" receipts (as found in pre-v0.10.0 state.json):
	// one for a live session whose inbox no longer holds it (expired),
	// one for a departed session (undelivered).
	snap.Receipts["m-old-expired"] = map[string]Receipt{
		"bob": {State: DeliveryQueued, UpdatedAt: c.Now().Unix() - 36000},
	}
	snap.Receipts["m-old-gone"] = map[string]Receipt{
		"ghost-peer": {State: DeliveryQueued, UpdatedAt: c.Now().Unix() - 7200},
	}

	b2, _ := newTestBus()
	b2.Restore(snap)

	if got := b2.Receipts(liveMsg.ID)["bob"].State; got != DeliveryQueued {
		t.Fatalf("still-in-inbox receipt should remain queued, got %q", got)
	}
	if got := b2.Receipts("m-old-expired")["bob"].State; got != DeliveryExpired {
		t.Fatalf("orphaned receipt for live session should heal to expired, got %q", got)
	}
	if got := b2.Receipts("m-old-gone")["ghost-peer"].State; got != DeliveryUndelivered {
		t.Fatalf("orphaned receipt for departed session should heal to undelivered, got %q", got)
	}
}

func TestShortSIDAndMatchIDQueryStripsHarnessPrefix(t *testing.T) {
	if got := ShortSID("sid:session_3ff41f40-cda3-464f-af51-3db7bf8b6580"); got != "3ff41f40" {
		t.Fatalf("ShortSID(kimi) = %q, want 3ff41f40", got)
	}
	if got := ShortSID("sid:sess_53777f71-aaaa-bbbb"); got != "53777f71" {
		t.Fatalf("ShortSID(zcode) = %q, want 53777f71", got)
	}
	if got := ShortSID("sid:2cf568b7-8b1b-4713"); got != "2cf568b7" {
		t.Fatalf("ShortSID(agy) = %q, want 2cf568b7", got)
	}

	b, _ := newTestBus()
	b.Register("sid:session_3ff41f40-cda3-464f-af51-3db7bf8b6580", "azure-gibbon", "kimi", "/nilu", "", 0, "")
	for _, target := range []string{"sid:3ff41f40", "3ff41f40", "sid:session_3ff41f40"} {
		res, err := b.ResolveTarget(target)
		if err != nil || res.Session == nil || res.Session.Name != "azure-gibbon" {
			t.Fatalf("ResolveTarget(%q) = (%+v, %v), want azure-gibbon", target, res, err)
		}
	}
}

func TestTakeReplyOrGoneExitsImmediatelyWhenPeerLeaves(t *testing.T) {
	b, _ := newTestBus()
	b.Register("sid:a", "alice", "", "", "", 0, "")
	b.Register("sid:b", "bob", "", "", "", 0, "")
	req, _, _, _ := b.Send("alice", "bob", "you there?", KindRequest, "")

	go func() {
		time.Sleep(30 * time.Millisecond)
		b.Leave("sid:b")
	}()

	start := time.Now()
	_, ok, gone, _ := b.TakeReplyOrGone(context.Background(), "sid:a", "bob", req.ID, req.Ts, 5*time.Second)
	elapsed := time.Since(start)
	if ok || !gone {
		t.Fatalf("TakeReplyOrGone = (ok=%v, gone=%v), want (false, true)", ok, gone)
	}
	if elapsed > time.Second {
		t.Fatalf("TakeReplyOrGone took %v, expected immediate exit on peer leave", elapsed)
	}
}

func TestSendWithOptionsWorkingOnlyBroadcast(t *testing.T) {
	b, _ := newTestBus()
	b.Register("sid:a", "alice", "", "/w", "", 0, "")
	b.SetState("sid:a", StateWorking)
	b.Register("sid:b", "bob", "", "/w", "", 0, "")
	b.SetState("sid:b", StateWorking)
	b.Register("sid:c", "carol", "", "/w", "", 0, "")
	b.SetState("sid:c", StateIdle)

	sr, err := b.SendWithOptions("alice", "all", "running tests", KindNotice, "", SendOptions{Global: true, WorkingOnly: true})
	if err != nil {
		t.Fatalf("SendWithOptions: %v", err)
	}
	if sr.Recipients != 1 || sr.WorkingRecipients != 1 || sr.IdleRecipients != 0 {
		t.Fatalf("WorkingOnly counts mismatch: %+v", sr)
	}
	msgsB, _, _ := b.Poll("sid:b", true, 0)
	msgsC, _, _ := b.Poll("sid:c", true, 0)
	if len(msgsB) != 1 || len(msgsC) != 0 {
		t.Fatalf("expected bob=1, carol=0; got bob=%d carol=%d", len(msgsB), len(msgsC))
	}
}
