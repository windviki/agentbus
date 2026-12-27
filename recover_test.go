package main

import (
	"bytes"
	"encoding/json"
	"net"
	"os"
	"path/filepath"
	"reflect"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/windviki/agentbus/internal/bus"
	"github.com/windviki/agentbus/internal/localconn"
	"github.com/windviki/agentbus/internal/pathutil"
	"github.com/windviki/agentbus/internal/proto"
	"github.com/windviki/agentbus/internal/server"
)

func TestAgySessionMatchesOwnConversationID(t *testing.T) {
	t.Setenv("ANTIGRAVITY_CONVERSATION_ID", "conv-1")
	if !agySession("sid:conv-1") {
		t.Fatal("an identity taken from ANTIGRAVITY_CONVERSATION_ID is an agy session")
	}
	// anything else (another conversation, a pid identity, an explicit
	// --session) is left to fail the way it always did
	for _, key := range []string{"", "sid:conv-2", "pid:12:34", "conv-1"} {
		if agySession(key) {
			t.Fatalf("agySession(%q) = true", key)
		}
	}
	t.Setenv("ANTIGRAVITY_CONVERSATION_ID", "")
	if agySession("sid:conv-1") {
		t.Fatal("outside Antigravity nothing is recovered")
	}
}

func TestFormatHookOutputDoesNotDoubleWrapJoinSummary(t *testing.T) {
	t.Setenv("AGENTBUS_PRIMER", "1")
	joined := joinSummary(proto.Response{Name: "late-joiner", Agent: "antigravity"}, "/tmp/proj", "")
	out := formatHookOutput(joined, nil, "")
	if !strings.Contains(out, "You are 'late-joiner' [antigravity] in /tmp/proj") {
		t.Fatalf("join summary lost the session line: %q", out)
	}
	if strings.Contains(out, "peer message") {
		t.Fatalf("join summary must not be wrapped as a peer message: %q", out)
	}
	// When real peer mail arrives alongside recovery, both appear cleanly.
	withMail := formatHookOutput(joined, []bus.Msg{{From: "bob", To: "late-joiner", Kind: bus.KindChat, Body: "hi"}}, "")
	if !strings.Contains(withMail, "You are 'late-joiner'") || !strings.Contains(withMail, "bob→late-joiner: hi") {
		t.Fatalf("combined output missing join summary or mail: %q", withMail)
	}
}

func clearSessionEnvs(t *testing.T) {
	t.Helper()
	for _, k := range []string{
		"AGENTBUS_SESSION_ID",
		"AGENTBUS_AGENT",
		"ANTIGRAVITY_CONVERSATION_ID",
		"ANTIGRAVITY_ROOT_CONVERSATION_ID",
		"ANTIGRAVITY_PARENT_CONVERSATION_ID",
		"ANTIGRAVITY_AGENT",
		"ANTIGRAVITY_LS_ADDRESS",
		"ANTIGRAVITY_CSRF_TOKEN",
		"ANTIGRAVITY_APP_DATA_DIR",
		"CLAUDE_CODE_SESSION_ID",
		"CLAUDE_SESSION_ID",
		"ZCODE_SESSION_ID",
		"KIMI_SESSION_ID",
	} {
		t.Setenv(k, "")
	}
}

func TestHookSessionKeyEnvPrecedence(t *testing.T) {
	t.Run("stdinSid beats AGENTBUS_SESSION_ID", func(t *testing.T) {
		clearSessionEnvs(t)
		t.Setenv("AGENTBUS_SESSION_ID", "env-1")
		if got := hookSessionKey("stdin-1"); got != "sid:stdin-1" {
			t.Fatalf("got %q, want sid:stdin-1", got)
		}
	})

	t.Run("AGENTBUS_SESSION_ID beats active Antigravity and Claude", func(t *testing.T) {
		clearSessionEnvs(t)
		t.Setenv("AGENTBUS_SESSION_ID", "explicit-1")
		t.Setenv("ANTIGRAVITY_AGENT", "1")
		t.Setenv("ANTIGRAVITY_CONVERSATION_ID", "agy-1")
		t.Setenv("CLAUDE_SESSION_ID", "claude-1")
		if got := hookSessionKey(""); got != "sid:explicit-1" {
			t.Fatalf("got %q, want sid:explicit-1", got)
		}
	})

	t.Run("active Antigravity via ANTIGRAVITY_AGENT beats inherited CLAUDE env", func(t *testing.T) {
		clearSessionEnvs(t)
		t.Setenv("AGENTBUS_HOME", t.TempDir())
		t.Setenv("AGENTBUS_AGENT", "antigravity")
		t.Setenv("ANTIGRAVITY_AGENT", "1")
		t.Setenv("ANTIGRAVITY_CONVERSATION_ID", "conv-agy-1")
		t.Setenv("CLAUDE_SESSION_ID", "stale-claude")
		t.Setenv("CLAUDE_CODE_SESSION_ID", "stale-claude-code")
		got := hookSessionKey("")
		if got != "sid:conv-agy-1" {
			t.Fatalf("got %q, want sid:conv-agy-1", got)
		}
		if !agySession(got) {
			t.Fatalf("agySession(%q) = false, want true", got)
		}
	})

	t.Run("active Antigravity via ANTIGRAVITY_LS_ADDRESS beats inherited CLAUDE env", func(t *testing.T) {
		clearSessionEnvs(t)
		t.Setenv("AGENTBUS_HOME", t.TempDir())
		t.Setenv("AGENTBUS_AGENT", "antigravity")
		t.Setenv("ANTIGRAVITY_LS_ADDRESS", "127.0.0.1:42424")
		t.Setenv("ANTIGRAVITY_CONVERSATION_ID", "conv-agy-2")
		t.Setenv("CLAUDE_SESSION_ID", "stale-claude")
		if got := hookSessionKey(""); got != "sid:conv-agy-2" {
			t.Fatalf("got %q, want sid:conv-agy-2", got)
		}
	})

	// From here on the process is pinned to a harness with AGENTBUS_AGENT, so
	// the result does not depend on which harness runs `go test`; the daemon
	// (a throwaway home, so none) gets no say either.
	t.Run("CLAUDE_CODE_SESSION_ID beats CLAUDE_SESSION_ID and standalone ANTIGRAVITY_CONVERSATION_ID", func(t *testing.T) {
		clearSessionEnvs(t)
		t.Setenv("AGENTBUS_HOME", t.TempDir())
		t.Setenv("AGENTBUS_AGENT", "claude-code")
		t.Setenv("CLAUDE_CODE_SESSION_ID", "cc-1")
		t.Setenv("CLAUDE_SESSION_ID", "cl-1")
		t.Setenv("ANTIGRAVITY_CONVERSATION_ID", "agy-stale")
		if got := hookSessionKey(""); got != "sid:cc-1" {
			t.Fatalf("got %q, want sid:cc-1", got)
		}
	})

	t.Run("the variable of this process's harness wins, whatever else was inherited", func(t *testing.T) {
		clearSessionEnvs(t)
		t.Setenv("AGENTBUS_HOME", t.TempDir())
		t.Setenv("ZCODE_SESSION_ID", "zc-1")
		t.Setenv("KIMI_SESSION_ID", "km-1")
		t.Setenv("ANTIGRAVITY_CONVERSATION_ID", "agy-fb")
		t.Setenv("AGENTBUS_AGENT", "zcode")
		if got := hookSessionKey(""); got != "sid:zc-1" {
			t.Fatalf("got %q, want sid:zc-1", got)
		}
		t.Setenv("ZCODE_SESSION_ID", "")
		t.Setenv("AGENTBUS_AGENT", "kimi")
		if got := hookSessionKey(""); got != "sid:km-1" {
			t.Fatalf("got %q, want sid:km-1", got)
		}
		t.Setenv("KIMI_SESSION_ID", "")
		t.Setenv("AGENTBUS_AGENT", "antigravity")
		if got := hookSessionKey(""); got != "sid:agy-fb" {
			t.Fatalf("got %q, want sid:agy-fb", got)
		}
	})
}

func TestResolveAgentLabel(t *testing.T) {
	clearSessionEnvs(t)
	if got := resolveAgentLabel("dsh", true, false); got != "antigravity" {
		t.Fatalf("agy hook override: got %q, want antigravity", got)
	}
	if got := resolveAgentLabel("dsh", false, true); got != "kimi" {
		t.Fatalf("kimi hook override: got %q, want kimi", got)
	}
	t.Setenv("ANTIGRAVITY_CONVERSATION_ID", "conv-only")
	if got := resolveAgentLabel("kimi", false, false); got != "kimi" {
		t.Fatalf("inherited ANTIGRAVITY_CONVERSATION_ID must not overwrite detected kimi: got %q", got)
	}
	if got := resolveAgentLabel("", false, false); got != "antigravity" {
		t.Fatalf("standalone ANTIGRAVITY_CONVERSATION_ID with unknown proc: got %q, want antigravity", got)
	}
	t.Setenv("ANTIGRAVITY_AGENT", "1")
	if got := resolveAgentLabel("dsh", false, false); got != "antigravity" {
		t.Fatalf("ANTIGRAVITY_AGENT override: got %q, want antigravity", got)
	}
	t.Setenv("AGENTBUS_AGENT", "custom-harness")
	if got := resolveAgentLabel("dsh", true, false); got != "custom-harness" {
		t.Fatalf("AGENTBUS_AGENT explicit override: got %q, want custom-harness", got)
	}
}

func TestReorderFlags(t *testing.T) {
	t.Run("reply trailing --to", func(t *testing.T) {
		fs := newFlagSet("reply")
		to := fs.String("to", "", "")
		args := reorderFlags(fs.FlagSet, []string{"done", "--to", "bob"})
		if err := fs.Parse(args); err != nil {
			t.Fatal(err)
		}
		if *to != "bob" || !reflect.DeepEqual(fs.Args(), []string{"done"}) {
			t.Fatalf("to=%q args=%v", *to, fs.Args())
		}
	})

	t.Run("ask trailing --wait", func(t *testing.T) {
		fs := newFlagSet("ask")
		wait := fs.Int("wait", 120, "")
		args := reorderFlags(fs.FlagSet, []string{"bob", "hi?", "--wait", "60"})
		if err := fs.Parse(args); err != nil {
			t.Fatal(err)
		}
		if *wait != 60 || !reflect.DeepEqual(fs.Args(), []string{"bob", "hi?"}) {
			t.Fatalf("wait=%d args=%v", *wait, fs.Args())
		}
	})

	t.Run("send trailing --global and --kind=notice", func(t *testing.T) {
		fs := newFlagSet("send")
		kind := fs.String("kind", "chat", "")
		global := fs.Bool("global", false, "")
		args := reorderFlags(fs.FlagSet, []string{"all", "hi", "--global", "--kind=notice"})
		if err := fs.Parse(args); err != nil {
			t.Fatal(err)
		}
		if !*global || *kind != "notice" || !reflect.DeepEqual(fs.Args(), []string{"all", "hi"}) {
			t.Fatalf("global=%v kind=%q args=%v", *global, *kind, fs.Args())
		}
	})

	t.Run("stops at double dash", func(t *testing.T) {
		fs := newFlagSet("send")
		global := fs.Bool("global", false, "")
		args := reorderFlags(fs.FlagSet, []string{"bob", "--", "hello", "--global"})
		if err := fs.Parse(args); err != nil {
			t.Fatal(err)
		}
		if *global || !reflect.DeepEqual(fs.Args(), []string{"bob", "hello", "--global"}) {
			t.Fatalf("global=%v args=%v", *global, fs.Args())
		}
	})
}

func TestIsAgyNonContinuableStop(t *testing.T) {
	for _, r := range []string{
		"USER_CANCELED", "ERROR", "MAX_INVOCATIONS", "MAX_FORCED_INVOCATIONS",
		"MAX_TOKEN_BUDGET_EXCEEDED", "TERMINAL_STEP_TYPE", "TERMINAL_CUSTOM_HOOK", "INJECTED_RESPONSE",
	} {
		if !isAgyNonContinuableStop(r) {
			t.Errorf("expected %q to be non-continuable", r)
		}
	}
	if isAgyNonContinuableStop("NO_TOOL_CALL") {
		t.Errorf("NO_TOOL_CALL should be continuable")
	}
}

func TestExtractToolFilePath(t *testing.T) {
	cases := []struct {
		tool, input, cwd, want string
	}{
		{"Edit", `{"file_path":"/repo/auth.go"}`, "/repo", "/repo/auth.go"},
		{"Write", `{"file_path":"src/app.ts"}`, "/repo", "/repo/src/app.ts"},
		{"replace_file_content", `{"TargetFile":"/repo/main.go"}`, "/repo", "/repo/main.go"},
		{"StrReplaceFile", `{"path":"pkg/x.go"}`, "/repo", "/repo/pkg/x.go"},
		{"NotebookEdit", `{"notebook_path":"/repo/nb.ipynb"}`, "/repo", "/repo/nb.ipynb"},
		{"apply_patch", `{"patch":"*** Begin Patch\n*** Update File: internal/bus/bus.go\n@@"}`, "/repo", "/repo/internal/bus/bus.go"},
		{"Read", `{"file_path":"/repo/auth.go"}`, "/repo", ""},
		{"Bash", `{"command":"ls"}`, "/repo", ""},
	}
	for _, tc := range cases {
		want := tc.want
		if want != "" {
			want = filepath.Clean(want)
		}
		if got := extractToolFilePath(tc.tool, json.RawMessage(tc.input), tc.cwd); got != want {
			t.Errorf("%s: got %q, want %q", tc.tool, got, want)
		}
	}
}

func TestParseIdleDuration(t *testing.T) {
	if got, err := parseIdleDuration("24h"); err != nil || got != 86400 {
		t.Fatalf("24h: got %d, %v", got, err)
	}
	if got, err := parseIdleDuration("30m"); err != nil || got != 1800 {
		t.Fatalf("30m: got %d, %v", got, err)
	}
	if got, err := parseIdleDuration("3600"); err != nil || got != 3600 {
		t.Fatalf("3600: got %d, %v", got, err)
	}
	if _, err := parseIdleDuration("-5m"); err == nil {
		t.Fatal("negative duration should fail")
	}
	if _, err := parseIdleDuration("bogus"); err == nil {
		t.Fatal("invalid duration should fail")
	}
}

func TestNpmShadowCheck(t *testing.T) {
	home := t.TempDir()
	npmBin := filepath.Join(home, "nvm", "agentbus")
	localBin := filepath.Join(home, ".local", "bin", agentbusBinaryName())
	for _, d := range []string{filepath.Dir(npmBin), filepath.Dir(localBin)} {
		if err := os.MkdirAll(d, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.WriteFile(npmBin, []byte("#!/usr/bin/env node\nconsole.log('hi')\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(localBin, []byte("\x7fELFnative"), 0o755); err != nil {
		t.Fatal(err)
	}
	var out bytes.Buffer
	npmShadowCheck(&out, npmBin, home)
	if !strings.Contains(out.String(), "npm JS wrapper") {
		t.Fatalf("expected npm shadow warning, got: %q", out.String())
	}
	out.Reset()
	npmShadowCheck(&out, localBin, home)
	if out.Len() != 0 {
		t.Fatalf("native binary should not warn: %q", out.String())
	}
	if runtime.GOOS == "windows" {
		localAppData := t.TempDir()
		t.Setenv("LOCALAPPDATA", localAppData)
		winNative := filepath.Join(localAppData, "Programs", "agentbus", "bin", "agentbus.exe")
		if err := os.MkdirAll(filepath.Dir(winNative), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(winNative, []byte("MZnative"), 0o755); err != nil {
			t.Fatal(err)
		}
		winCmd := filepath.Join(t.TempDir(), "agentbus.cmd")
		if err := os.WriteFile(winCmd, []byte("@echo off\r\nnode \"%~dp0\\node_modules\\@aixyzstudio\\agentbus-cli\\bin\\agentbus.js\" %*\r\n"), 0o755); err != nil {
			t.Fatal(err)
		}
		out.Reset()
		npmShadowCheck(&out, winCmd, t.TempDir())
		if !strings.Contains(out.String(), "npm JS wrapper") {
			t.Fatalf("expected Windows LOCALAPPDATA npm shadow warning, got: %q", out.String())
		}
	}
}

// fakeBuild writes a stand-in agentbus that only answers `version`.
func fakeBuild(t *testing.T, dir, version string) string {
	t.Helper()
	name := "agentbus"
	script := "#!/bin/sh\ncase \"$1\" in version) echo " + version + ";; esac\n"
	if runtime.GOOS == "windows" {
		name += ".cmd"
		script = "@echo off\r\nif /I \"%1\"==\"version\" echo " + version + "\r\n"
	}
	path := filepath.Join(dir, name)
	if err := os.WriteFile(path, []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	return path
}

func TestLookPathAgentbusUsesExplicitPathOverCurrentDirectory(t *testing.T) {
	current := t.TempDir()
	pathDir := t.TempDir()
	fakeBuild(t, current, "9.9.9")
	want := fakeBuild(t, pathDir, server.Version)
	oldWD, err := os.Getwd()
	if err != nil {
		t.Fatal(err)
	}
	if err := os.Chdir(current); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chdir(oldWD) })
	t.Setenv("PATH", pathDir)
	got, err := lookPathAgentbus()
	if err != nil || !pathutil.Equal(got, want) {
		t.Fatalf("lookPathAgentbus = %q, %v; want %q", got, err, want)
	}
}

func TestShadowCheckReportsOnlyStaleBuilds(t *testing.T) {
	base := t.TempDir()
	staleDir, sameDir, deadDir := filepath.Join(base, "stale"), filepath.Join(base, "same"), filepath.Join(base, "dead")
	for _, d := range []string{staleDir, sameDir, deadDir} {
		if err := os.MkdirAll(d, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	stale := fakeBuild(t, staleDir, "0.0.1")
	fakeBuild(t, sameDir, server.Version) // another copy of this build: fine
	if err := os.WriteFile(filepath.Join(deadDir, agentbusCommandNames()[0]), []byte("not runnable\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", strings.Join([]string{staleDir, sameDir, deadDir, staleDir}, string(os.PathListSeparator)))
	self := filepath.Join(base, "self", agentbusBinaryName())

	beside := staleBuilds(self, self)
	if len(beside) != 1 || !strings.Contains(beside[0], "agentbus v0.0.1 at "+tilde(stale)+" (also on PATH)") {
		t.Fatalf("only the stale build should be reported once: %q", beside)
	}
	ahead := staleBuilds(stale, self)
	if len(ahead) != 1 || !strings.Contains(ahead[0], "(first on PATH here)") {
		t.Fatalf("the build PATH resolves to should be marked as first: %q", ahead)
	}

	var out bytes.Buffer
	shadowCheck(&out, self, self)
	if strings.Count(out.String(), "[warn] PATH: agentbus v0.0.1") != 1 {
		t.Fatalf("doctor output: %q", out.String())
	}
}

func startLocalTestDaemon(t *testing.T) (string, *bus.Bus) {
	t.Helper()
	home := t.TempDir()
	b := bus.New(bus.Options{
		Now:      time.Now,
		PidAlive: func(int, string) bool { return true },
	})
	ln, err := localconn.Listen(home)
	if err != nil {
		t.Fatalf("listen: %v", err)
	}
	t.Cleanup(func() {
		_ = ln.Close()
		_ = localconn.Cleanup(home)
	})
	go func() {
		for {
			c, err := ln.Accept()
			if err != nil {
				return
			}
			go serveLocalTestConn(c, b)
		}
	}()
	return home, b
}

func serveLocalTestConn(conn net.Conn, b *bus.Bus) {
	defer conn.Close()
	dec := json.NewDecoder(conn)
	enc := json.NewEncoder(conn)
	for {
		var r proto.Request
		if err := dec.Decode(&r); err != nil {
			return
		}
		resp := proto.Response{Ok: true}
		switch r.Op {
		case "ping":
			resp.Version = server.Version
		case "register":
			sess, renamed, err := b.RegisterWithMeta(r.ID, r.Want, r.Agent, r.Cwd, r.Branch, r.Pid, r.PidStart, r.SessionMeta())
			if err != nil {
				resp = proto.Response{Error: err.Error()}
				break
			}
			b.SetRepo(r.ID, r.Repo)
			if r.State != "" {
				_, _ = b.SetState(r.ID, r.State)
			}
			resp.Name, resp.RenamedFrom, resp.Agent = sess.Name, renamed, sess.Agent
			resp.Sessions = b.Who()
		case "poll":
			if r.HasMeta() {
				b.SetMeta(r.ID, r.SessionMeta())
			}
			if r.State != "" {
				_, _ = b.SetState(r.ID, r.State)
			}
			ack := true
			if r.Ack != nil {
				ack = *r.Ack
			}
			msgs, name, err := b.PollWithOptions(r.ID, bus.PollOptions{Ack: ack, Wait: time.Duration(r.WaitMs) * time.Millisecond})
			if err != nil {
				resp = proto.Response{Error: err.Error()}
				break
			}
			resp.Messages, resp.Name = msgs, name
		case "who":
			resp.Sessions = b.Who()
		case "mine":
			mine, name, err := b.Mine(r.ID)
			if err != nil {
				resp = proto.Response{Error: err.Error()}
				break
			}
			resp.Mine, resp.Name = mine, name
		case "send":
			from := r.From
			if r.ID != "" {
				if n, ok := b.NameOf(r.ID); ok {
					from = n
				}
			}
			if from == "" {
				from = "user"
			}
			m, n, skipped, dup, res, err := b.SendScopedDetailed(from, r.To, r.Body, r.Kind, r.ReplyTo, r.Repo, r.Global)
			if err != nil {
				resp = proto.Response{Error: err.Error()}
				break
			}
			resp.MsgID, resp.Recipients, resp.Skipped, resp.Dup = m.ID, n, skipped, dup
			if m.To != "" && m.To != "all" {
				resp.Peer = m.To
			}
			if res != nil && res.Relayed {
				resp.RelayedVia = res.Session.Name
				resp.RelayedTarget = res.RelayTarget
				resp.RelayedNativeID = res.RelayNativeID
			}
		case "ask":
			from, ok := b.NameOf(r.ID)
			if !ok {
				resp = proto.Response{Error: "unknown session"}
				break
			}
			m, _, _, res, err := b.SendDetailed(from, r.To, r.Body, bus.KindRequest, "")
			if err != nil {
				resp = proto.Response{Error: err.Error()}
				break
			}
			resp.MsgID = m.ID
			if m.To != "" && m.To != "all" {
				resp.Peer = m.To
			}
			if res != nil && res.Relayed {
				resp.RelayedVia = res.Session.Name
				resp.RelayedTarget = res.RelayTarget
				resp.RelayedNativeID = res.RelayNativeID
			}
			if r.WaitMs > 0 {
				if reply, got, _ := b.TakeReply(r.ID, m.To, m.ID, time.Duration(r.WaitMs)*time.Millisecond); got {
					resp.Messages = []bus.Msg{reply}
				}
			}
		default:
			resp = proto.Response{Error: "unknown op " + r.Op}
		}
		_ = enc.Encode(resp)
	}
}

func TestHookMetaWiringWhoSearchAndRelayCLI(t *testing.T) {
	clearSessionEnvs(t)
	home, b := startLocalTestDaemon(t)
	t.Setenv("AGENTBUS_HOME", home)
	t.Setenv("AGENTBUS_AUTOSTART", "1")
	t.Setenv("AGENTBUS_NAME", "")

	// Create an Antigravity appData fixture with a coordinator pbtxt + swarm members.json.
	appData := t.TempDir()
	coordCID := "bb8e1f2c-e1d8-4f3e-926c-45bc7fe7bd6a"
	t.Setenv("ANTIGRAVITY_APP_DATA_DIR", appData)
	if err := os.MkdirAll(filepath.Join(appData, "annotations"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(appData, "annotations", coordCID+".pbtxt"),
		[]byte(`title:"Aurora Theme And Read Later Feedback"`), 0o644); err != nil {
		t.Fatal(err)
	}
	swarmDir := filepath.Join(appData, "brain", coordCID, ".system_generated", "swarm")
	if err := os.MkdirAll(swarmDir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(swarmDir, "members.json"), []byte(`{
		"title": "Aurora Swarm",
		"members": {
			"coordinator": {"conversation_id": "`+coordCID+`", "role": "coordinator", "phase": "RUNNING", "killed": false},
			"aurora-auditor": {"conversation_id": "cd3da4e3-aaaa-bbbb-cccc-111122223333", "role": "worker", "phase": "RUNNING", "killed": false}
		}
	}`), 0o644); err != nil {
		t.Fatal(err)
	}

	// 1) Antigravity SessionStart registers with title, group, delegates, and keeps adj-noun fallback (not title).
	code, _ := captureStdinStdout(t, `{"hookEventName":"SessionStart","conversationId":"`+coordCID+`","workspacePaths":["/tmp/vBookmarksPro"]}`, func() int {
		return cmdHook(nil)
	})
	if code != 0 {
		t.Fatalf("agy SessionStart exited %d", code)
	}
	coordName, ok := b.NameOf("sid:" + coordCID)
	if !ok {
		t.Fatal("coordinator not registered")
	}

	// 2) DSH SessionStart forwards hook title, agent_name, and parent_session_id.
	code, _ = captureStdinStdout(t, `{"hook_event_name":"SessionStart","session_id":"dsh-sub-1","cwd":"/tmp/vBookmarksPro","title":"Subagent Task","agent_name":"patcher","parent_session_id":"`+coordCID+`"}`, func() int {
		t.Setenv("AGENTBUS_AGENT", "dsh")
		return cmdHook(nil)
	})
	if code != 0 {
		t.Fatalf("dsh SessionStart exited %d", code)
	}
	t.Setenv("AGENTBUS_AGENT", "")
	subName, ok := b.NameOf("sid:dsh-sub-1")
	if !ok || subName != "patcher" {
		t.Fatalf("dsh subagent name=%q (ok=%v), want patcher", subName, ok)
	}

	// 3) PreInvocation refreshes updated pbtxt title without changing session handle.
	if err := os.WriteFile(filepath.Join(appData, "annotations", coordCID+".pbtxt"),
		[]byte(`title:"Aurora Updated Title"`), 0o644); err != nil {
		t.Fatal(err)
	}
	code, _ = captureStdinStdout(t, `{"hookEventName":"PreInvocation","conversationId":"`+coordCID+`","workspacePaths":["/tmp/vBookmarksPro"]}`, func() int {
		return cmdHook(nil)
	})
	if code != 0 {
		t.Fatalf("agy PreInvocation exited %d", code)
	}
	// Mark coordinator idle via Stop so we test search auto-including idle sessions.
	code, _ = captureStdinStdout(t, `{"hookEventName":"Stop","conversationId":"`+coordCID+`"}`, func() int {
		return cmdHook(nil)
	})
	if code != 0 {
		t.Fatalf("agy Stop exited %d", code)
	}
	if afterName, _ := b.NameOf("sid:" + coordCID); afterName != coordName {
		t.Fatalf("session name mutated across poll: %q -> %q", coordName, afterName)
	}

	// 4) `who --sid`, `who --title`, `who --repo`, `who --find` auto-include idle sessions & display delegate row.
	code, out := captureStdout(t, func() int { return cmdWho([]string{"--sid", "cd3da4e3"}) })
	if code != 0 || !strings.Contains(out, coordName) || !strings.Contains(out, "@aurora-auditor") {
		t.Fatalf("who --sid cd3da4e3: code=%d\n%s", code, out)
	}
	code, out = captureStdout(t, func() int { return cmdWho([]string{"--title", "Aurora Updated"}) })
	if code != 0 || !strings.Contains(out, coordName) || !strings.Contains(out, "bb8e1f2c") {
		t.Fatalf("who --title: code=%d\n%s", code, out)
	}
	code, out = captureStdout(t, func() int { return cmdWho([]string{"--repo", "vbookmarkspro", "--working"}) })
	if code != 0 || !strings.Contains(out, "no matching working session") {
		t.Fatalf("who --repo --working should exclude idle sessions: code=%d\n%s", code, out)
	}

	// 5) `send` to <parent-sid8>/<delegate> relays cleanly in both text and --json modes.
	code, out = captureStdout(t, func() int {
		return cmdSend([]string{"--from", "user", "bb8e1f2c/aurora-auditor", "check contrast ratio"})
	})
	if code != 0 || !strings.Contains(out, "relayed to @aurora-auditor via "+coordName) {
		t.Fatalf("cmdSend relay: code=%d\n%s", code, out)
	}
	code, out = captureStdout(t, func() int {
		return cmdSend([]string{"--from", "user", "--json", "bb8e1f2c/aurora-auditor", "check hover state"})
	})
	if code != 0 || !strings.Contains(out, `"relayed_via": "`+coordName+`"`) || !strings.Contains(out, `"relayed_target": "aurora-auditor"`) {
		t.Fatalf("cmdSend --json relay: code=%d\n%s", code, out)
	}

	// Drain coordinator inbox before testing blocking `ask` across relay.
	_, _, _ = b.Poll("sid:"+coordCID, true, 0)
	go func() {
		for i := 0; i < 40; i++ {
			msgs, _, _ := b.Poll("sid:"+coordCID, true, 0)
			if len(msgs) > 0 {
				_, _, _, _ = b.Send(coordName, msgs[0].From, "auditor reply ok", bus.KindReply, msgs[0].ID)
				return
			}
			time.Sleep(25 * time.Millisecond)
		}
	}()
	code, out = captureStdout(t, func() int {
		return cmdAsk([]string{"--session", "sid:dsh-sub-1", "--wait", "3", "bb8e1f2c/aurora-auditor", "ready?"})
	})
	if code != 0 || !strings.Contains(out, "auditor reply ok") || !strings.Contains(out, "relayed to @aurora-auditor") {
		t.Fatalf("cmdAsk relay: code=%d\n%s", code, out)
	}
}
