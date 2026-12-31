package main

import (
	"encoding/json"
	"strings"
	"testing"
	"time"

	"github.com/windviki/agentbus/internal/bus"
	"github.com/windviki/agentbus/internal/client"
	"github.com/windviki/agentbus/internal/procinfo"
	"github.com/windviki/agentbus/internal/proto"
	"github.com/windviki/agentbus/internal/server"
)

func startRealTestDaemon(t *testing.T) string {
	t.Helper()
	home := t.TempDir()
	noWeb := false
	errCh := make(chan error, 1)
	go func() {
		errCh <- server.RunWithOptions(home, server.RunOptions{WebEnabled: &noWeb})
	}()
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		if client.Alive(home) {
			break
		}
		time.Sleep(15 * time.Millisecond)
	}
	if !client.Alive(home) {
		t.Fatalf("test daemon failed to start at %s", home)
	}
	t.Cleanup(func() {
		_, _ = client.Call(home, false, proto.Request{Op: "shutdown"})
		select {
		case <-errCh:
		case <-time.After(3 * time.Second):
		}
	})
	return home
}

func TestAntigravityHookWaitingAndControlTerminationAndClaudeDeny(t *testing.T) {
	home := startRealTestDaemon(t)
	clearSessionEnvs(t)
	prevDetect := controlDetectFn
	controlDetectFn = func() procinfo.Agent { return procinfo.Agent{} }
	t.Cleanup(func() { controlDetectFn = prevDetect })
	t.Setenv("AGENTBUS_HOME", home)
	t.Setenv("AGENTBUS_PUSH", "0")
	t.Setenv("AGENTBUS_NO_BACKFILL", "1")

	runHook := func(payload map[string]any) string {
		raw, err := json.Marshal(payload)
		if err != nil {
			t.Fatal(err)
		}
		code, out := captureStdinStdout(t, string(raw), func() int { return cmdHook(nil) })
		if code != 0 {
			t.Fatalf("cmdHook exited %d for %s: %s", code, string(raw), out)
		}
		return out
	}

	// 1. Register an Antigravity session via SessionStart hook.
	out := runHook(map[string]any{
		"hookEventName":  "SessionStart",
		"conversationId": "agy-ctrl-1",
		"workspacePaths": []string{home},
	})
	if !strings.Contains(out, `"injectSteps"`) {
		t.Fatalf("expected SessionStart injectSteps, got: %s", out)
	}

	// 2. Stop hook with fullyIdle=false marks the session waiting on timer/bg task.
	out = runHook(map[string]any{
		"hookEventName":     "Stop",
		"conversationId":    "agy-ctrl-1",
		"terminationReason": "NO_TOOL_CALL",
		"fullyIdle":         false,
	})
	if strings.TrimSpace(out) != "{}" {
		t.Fatalf("expected empty Stop output, got: %s", out)
	}
	who, err := client.Call(home, false, proto.Request{Op: "who"})
	if err != nil || !who.Ok || len(who.Sessions) != 1 {
		t.Fatalf("who failed: %+v err=%v", who, err)
	}
	if who.Sessions[0].Working || !who.Sessions[0].Waiting {
		t.Fatalf("expected waiting=true after fullyIdle=false Stop, got %+v", who.Sessions[0])
	}
	name := who.Sessions[0].Name

	// 3. Human arms HOLD via CLI `pause`; PreInvocation returns terminationBehavior=terminate.
	code, pauseOut := captureStdout(t, func() int { return cmdPause([]string{name, "--reason", "pause edits"}) })
	if code != 0 || !strings.Contains(pauseOut, "HOLD") {
		t.Fatalf("cmdPause failed code=%d out=%s", code, pauseOut)
	}
	out = runHook(map[string]any{
		"hookEventName":  "PreInvocation",
		"conversationId": "agy-ctrl-1",
		"invocationNum":  0,
		"workspacePaths": []string{home},
	})
	var agyOut map[string]any
	if err := json.Unmarshal([]byte(out), &agyOut); err != nil {
		t.Fatalf("invalid PreInvocation JSON %q: %v", out, err)
	}
	if agyOut["terminationBehavior"] != "terminate" {
		t.Fatalf("expected terminationBehavior=terminate when held, got: %s", out)
	}
	if !strings.Contains(out, "pause edits") {
		t.Fatalf("expected hold reason in terminate output: %s", out)
	}

	// 4. Urgent message while held must NOT cause Stop to continue.
	_, _ = client.Call(home, false, proto.Request{Op: "send", From: "user", To: name, Body: "urgent test", Kind: bus.KindUrgent})
	out = runHook(map[string]any{
		"hookEventName":     "Stop",
		"conversationId":    "agy-ctrl-1",
		"terminationReason": "NO_TOOL_CALL",
		"fullyIdle":         true,
	})
	if strings.TrimSpace(out) != "{}" {
		t.Fatalf("held Stop hook must not continue, got: %s", out)
	}

	// 5. After resume, AGENTBUS_WAKE=none still prevents Stop continuation.
	code, resumeOut := captureStdout(t, func() int { return cmdResume([]string{name}) })
	if code != 0 || !strings.Contains(resumeOut, "resumed") {
		t.Fatalf("cmdResume failed code=%d out=%s", code, resumeOut)
	}
	t.Setenv("AGENTBUS_WAKE", "none")
	out = runHook(map[string]any{
		"hookEventName":     "Stop",
		"conversationId":    "agy-ctrl-1",
		"terminationReason": "NO_TOOL_CALL",
		"fullyIdle":         true,
	})
	if strings.TrimSpace(out) != "{}" {
		t.Fatalf("AGENTBUS_WAKE=none must suppress Stop wake, got: %s", out)
	}

	// 6. Claude Code PreToolUse hook emits permissionDecision=deny when halted via `halt`.
	t.Setenv("AGENTBUS_WAKE", "")
	runHook(map[string]any{
		"hook_event_name": "SessionStart",
		"session_id":      "cc-ctrl-1",
		"cwd":             home,
	})
	who, _ = client.Call(home, false, proto.Request{Op: "who"})
	ccName := ""
	for _, s := range who.Sessions {
		if s.ID == "sid:cc-ctrl-1" {
			ccName = s.Name
		}
	}
	if ccName == "" {
		t.Fatal("claude session not registered")
	}
	code, haltOut := captureStdout(t, func() int { return cmdHalt([]string{ccName, "--reason", "stop tool"}) })
	if code != 0 || !strings.Contains(haltOut, "halt") {
		t.Fatalf("cmdHalt failed code=%d out=%s", code, haltOut)
	}
	out = runHook(map[string]any{
		"hook_event_name": "PreToolUse",
		"session_id":      "cc-ctrl-1",
		"cwd":             home,
		"tool_name":       "Bash",
		"tool_input":      map[string]any{"command": "echo hi"},
	})
	if !strings.Contains(out, `"permissionDecision":"deny"`) || !strings.Contains(out, "stop tool") {
		t.Fatalf("expected Claude PreToolUse deny JSON, got: %s", out)
	}

	// 7. Peer agent session attempting `halt` is refused by default (human authority guard).
	t.Setenv("AGENTBUS_SESSION_ID", "agy-ctrl-1")
	code, _ = captureStdout(t, func() int { return cmdHalt([]string{ccName}) })
	if code == 0 {
		t.Fatalf("peer session must be refused when control.allow_peer is false")
	}

	// 8. `spawn --list` prints host capabilities cleanly.
	t.Setenv("AGENTBUS_SESSION_ID", "")
	code, listOut := captureStdout(t, func() int { return cmdSpawn([]string{"--list"}) })
	if code != 0 || !strings.Contains(listOut, "antigravity") || !strings.Contains(listOut, "kimi") {
		t.Fatalf("cmdSpawn --list failed code=%d out=%s", code, listOut)
	}
}
