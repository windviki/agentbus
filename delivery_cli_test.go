package main

import (
	"encoding/json"
	"strings"
	"testing"
	"time"

	"github.com/windviki/agentbus/internal/client"
	"github.com/windviki/agentbus/internal/proto"
)

func TestCLIDeliveryDiagnosticsFanOutWhoamiListAndInboxHistory(t *testing.T) {
	home := startRealTestDaemon(t)
	clearSessionEnvs(t)
	t.Setenv("AGENTBUS_HOME", home)
	t.Setenv("AGENTBUS_PUSH", "0")
	t.Setenv("AGENTBUS_NO_BACKFILL", "1")

	// Register three sessions: alice (working), bob (working), carol (zcode idle, no wake).
	if code, out := captureStdout(t, func() int {
		return run([]string{"register", "--session", "sid:session_aaaa1111-0000", "--name", "alice", "--agent", "antigravity", "--cwd", "/tmp"})
	}); code != 0 {
		t.Fatalf("register alice failed (%d): %s", code, out)
	}
	if code, _ := captureStdout(t, func() int {
		return run([]string{"state", "--session", "sid:session_aaaa1111-0000", "working"})
	}); code != 0 {
		t.Fatalf("state alice failed")
	}
	if code, out := captureStdout(t, func() int {
		return run([]string{"register", "--session", "sid:session_bbbb2222-0000", "--name", "bob", "--agent", "kimi", "--cwd", "/tmp"})
	}); code != 0 {
		t.Fatalf("register bob failed (%d): %s", code, out)
	}
	if code, _ := captureStdout(t, func() int {
		return run([]string{"state", "--session", "sid:session_bbbb2222-0000", "working"})
	}); code != 0 {
		t.Fatalf("state bob failed")
	}
	if code, out := captureStdout(t, func() int {
		return run([]string{"register", "--session", "sid:sess_cccc3333-0000", "--name", "carol", "--agent", "zcode", "--cwd", "/tmp"})
	}); code != 0 {
		t.Fatalf("register carol failed (%d): %s", code, out)
	}
	if code, _ := captureStdout(t, func() int {
		return run([]string{"state", "--session", "sid:sess_cccc3333-0000", "idle"})
	}); code != 0 {
		t.Fatalf("state carol failed")
	}

	// 1. whoami reports resolved identity, short SID (without session_ prefix), and capabilities.
	code, out := captureStdout(t, func() int {
		return run([]string{"whoami", "--session", "sid:session_aaaa1111-0000"})
	})
	if code != 0 || !strings.Contains(out, "you are 'alice' (aaaa1111)") {
		t.Fatalf("whoami unexpected (%d):\n%s", code, out)
	}

	// 2. list alias works identically to who and displays stripped short SIDs.
	code, out = captureStdout(t, func() int {
		return run([]string{"list", "--all"})
	})
	if code != 0 || !strings.Contains(out, "aaaa1111") || !strings.Contains(out, "bbbb2222") || !strings.Contains(out, "cccc3333") {
		t.Fatalf("list --all unexpected (%d):\n%s", code, out)
	}
	if strings.Contains(out, "session_") || strings.Contains(out, "sess_") {
		t.Fatalf("list --all should strip session_/sess_ prefixes from SID column:\n%s", out)
	}

	// 3. Direct request to idle ZCode peer prints immediate non-wakeable warning.
	code, out = captureStdout(t, func() int {
		return run([]string{"send", "--session", "sid:session_aaaa1111-0000", "--kind", "request", "carol", "are you free?"})
	})
	if code != 0 || !strings.Contains(out, "no native wake") {
		t.Fatalf("send to idle zcode should warn (%d):\n%s", code, out)
	}

	// 4. ask --urgent --wait 0 works (no bad-flag error!) and prints diagnostic note.
	code, out = captureStdout(t, func() int {
		return run([]string{"ask", "--session", "sid:session_aaaa1111-0000", "--urgent", "--wait", "0", "carol", "urgent check"})
	})
	if code != 0 || !strings.Contains(out, "queued for 'carol'") || !strings.Contains(out, "no native wake") {
		t.Fatalf("ask --urgent --wait 0 unexpected (%d):\n%s", code, out)
	}

	// 5. ask --kind urgent --wait 0 also works (matches real agent call pattern).
	code, out = captureStdout(t, func() int {
		return run([]string{"ask", "--session", "sid:session_aaaa1111-0000", "--kind", "urgent", "--wait", "0", "bob", "urgent question"})
	})
	if code != 0 || !strings.Contains(out, "queued for 'bob'") {
		t.Fatalf("ask --kind urgent --wait 0 unexpected (%d):\n%s", code, out)
	}

	// 6. Fan-out notify with comma-separated targets AND repeatable --to both work.
	code, out = captureStdout(t, func() int {
		return run([]string{"notify", "--session", "sid:session_aaaa1111-0000", "bob,carol", "fanout hello"})
	})
	if code != 0 || !strings.Contains(out, "'bob'") || !strings.Contains(out, "'carol'") || !strings.Contains(out, "no native wake") {
		t.Fatalf("notify comma fanout unexpected (%d):\n%s", code, out)
	}
	code, out = captureStdout(t, func() int {
		return run([]string{"send", "--session", "sid:session_aaaa1111-0000", "--to", "bob", "--to", "carol", "repeatable to hello"})
	})
	if code != 0 || !strings.Contains(out, "'bob'") || !strings.Contains(out, "'carol'") {
		t.Fatalf("send repeatable --to unexpected (%d):\n%s", code, out)
	}

	// 7. Broadcast --working all reaches only bob (working), skipping idle carol.
	code, out = captureStdout(t, func() int {
		return run([]string{"notify", "--session", "sid:session_aaaa1111-0000", "--global", "--working", "all", "working only broadcast"})
	})
	if code != 0 || !strings.Contains(out, "queued for 1 session(s)") {
		t.Fatalf("notify --working all unexpected (%d):\n%s", code, out)
	}

	// 8. inbox delivers unread messages, then inbox --all / --history shows recently delivered history.
	code, _ = captureStdout(t, func() int {
		return run([]string{"inbox", "--session", "sid:session_bbbb2222-0000"})
	})
	if code != 0 {
		t.Fatalf("inbox bob failed: %d", code)
	}
	code, out = captureStdout(t, func() int {
		return run([]string{"inbox", "--session", "sid:session_bbbb2222-0000", "--all"})
	})
	if code != 0 || !strings.Contains(out, "recently delivered") || !strings.Contains(out, "working only broadcast") {
		t.Fatalf("inbox --all unexpected (%d):\n%s", code, out)
	}

	// 9. whoami --json returns structured session details.
	code, out = captureStdout(t, func() int {
		return run([]string{"whoami", "--session", "sid:session_aaaa1111-0000", "--json"})
	})
	if code != 0 {
		t.Fatalf("whoami --json failed (%d): %s", code, out)
	}
	var wj struct {
		OK         bool   `json:"ok"`
		Registered bool   `json:"registered"`
		SessionID  string `json:"session_id"`
	}
	if err := json.Unmarshal([]byte(out), &wj); err != nil || !wj.OK || !wj.Registered || wj.SessionID != "sid:session_aaaa1111-0000" {
		t.Fatalf("whoami --json mismatch: %+v raw=%s", wj, out)
	}

	// 10. ask exits promptly with status 1 when target leaves the bus mid-wait.
	go func() {
		time.Sleep(100 * time.Millisecond)
		_, _ = client.Call(home, false, proto.Request{Op: "leave", ID: "sid:session_bbbb2222-0000"})
	}()
	start := time.Now()
	code, out = captureStdout(t, func() int {
		return run([]string{"ask", "--session", "sid:session_aaaa1111-0000", "--wait", "5", "bob", "still there?"})
	})
	if code != 1 || !strings.Contains(out, "left the bus") {
		t.Fatalf("ask target-gone unexpected (%d):\n%s", code, out)
	}
	if time.Since(start) > 2*time.Second {
		t.Fatalf("ask did not fast-exit on target leave (%s)", time.Since(start))
	}
}

func TestSplitTargetSpecsPreservesTitleCommas(t *testing.T) {
	got := splitTargetSpecs([]string{"alice,bob", "title:foo, bar", "repo:org,app", "carol, dave"})
	want := []string{"alice", "bob", "title:foo, bar", "repo:org,app", "carol", "dave"}
	if len(got) != len(want) {
		t.Fatalf("splitTargetSpecs = %#v, want %#v", got, want)
	}
	for i := range want {
		if got[i] != want[i] {
			t.Fatalf("splitTargetSpecs[%d] = %q, want %q (all=%#v)", i, got[i], want[i], got)
		}
	}
}

func TestHookRecoversForgottenSessionOnPreToolUseAndStop(t *testing.T) {
	home := startRealTestDaemon(t)
	clearSessionEnvs(t)
	t.Setenv("AGENTBUS_HOME", home)
	t.Setenv("AGENTBUS_PUSH", "0")
	t.Setenv("AGENTBUS_NO_BACKFILL", "1")

	// Register a kimi session via SessionStart, then simulate it leaving (SessionEnd)
	// and later receiving a PreToolUse without a preceding UserPromptSubmit.
	runHook := func(payload map[string]any) string {
		raw, _ := json.Marshal(payload)
		code, out := captureStdinStdout(t, string(raw), func() int { return cmdHook(nil) })
		if code != 0 {
			t.Fatalf("hook %v failed (%d): %s", payload["hook_event_name"], code, out)
		}
		return out
	}

	sid := "session_deadbeef-1234-5678-90ab-cdef01234567"
	t.Setenv("KIMI_SESSION_ID", sid)
	runHook(map[string]any{"hook_event_name": "SessionStart", "session_id": sid, "cwd": "/tmp"})

	// Find assigned name.
	_, who1 := captureStdout(t, func() int { return run([]string{"whoami", "--session", "sid:" + sid}) })
	if !strings.Contains(who1, "deadbeef") {
		t.Fatalf("expected registered kimi session, got: %s", who1)
	}
	// Extract name between single quotes.
	firstName := ""
	if i := strings.Index(who1, "'"); i >= 0 {
		if j := strings.Index(who1[i+1:], "'"); j >= 0 {
			firstName = who1[i+1 : i+1+j]
		}
	}
	if firstName == "" {
		t.Fatalf("could not parse session name from %q", who1)
	}

	// SessionEnd removes it, then PreToolUse auto-recovers it with the SAME bus name!
	runHook(map[string]any{"hook_event_name": "SessionEnd", "session_id": sid, "cwd": "/tmp"})
	runHook(map[string]any{"hook_event_name": "PreToolUse", "session_id": sid, "cwd": "/tmp"})

	_, who2 := captureStdout(t, func() int { return run([]string{"whoami", "--session", "sid:" + sid}) })
	if !strings.Contains(who2, "'"+firstName+"'") {
		t.Fatalf("PreToolUse recovery did not reclaim name %q: %s", firstName, who2)
	}

	// Same check for Stop after SessionEnd: re-registers and sets idle cleanly!
	runHook(map[string]any{"hook_event_name": "SessionEnd", "session_id": sid, "cwd": "/tmp"})
	runHook(map[string]any{"hook_event_name": "Stop", "session_id": sid, "cwd": "/tmp"})

	_, who3 := captureStdout(t, func() int { return run([]string{"whoami", "--session", "sid:" + sid}) })
	if !strings.Contains(who3, "'"+firstName+"'") || !strings.Contains(who3, "idle") {
		t.Fatalf("Stop recovery did not reclaim name %q as idle: %s", firstName, who3)
	}
}
