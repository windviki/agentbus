package main

import (
	"bytes"
	"encoding/json"
	"os"
	"path/filepath"
	"reflect"
	"runtime"
	"strings"
	"testing"

	"github.com/windviki/agentbus/internal/bus"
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
		"ANTIGRAVITY_AGENT",
		"ANTIGRAVITY_LS_ADDRESS",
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
		t.Setenv("ANTIGRAVITY_LS_ADDRESS", "127.0.0.1:42424")
		t.Setenv("ANTIGRAVITY_CONVERSATION_ID", "conv-agy-2")
		t.Setenv("CLAUDE_SESSION_ID", "stale-claude")
		if got := hookSessionKey(""); got != "sid:conv-agy-2" {
			t.Fatalf("got %q, want sid:conv-agy-2", got)
		}
	})

	t.Run("CLAUDE_CODE_SESSION_ID beats CLAUDE_SESSION_ID and standalone ANTIGRAVITY_CONVERSATION_ID", func(t *testing.T) {
		clearSessionEnvs(t)
		t.Setenv("CLAUDE_CODE_SESSION_ID", "cc-1")
		t.Setenv("CLAUDE_SESSION_ID", "cl-1")
		t.Setenv("ANTIGRAVITY_CONVERSATION_ID", "agy-stale")
		if got := hookSessionKey(""); got != "sid:cc-1" {
			t.Fatalf("got %q, want sid:cc-1", got)
		}
	})

	t.Run("ZCODE_SESSION_ID and KIMI_SESSION_ID and fallback ANTIGRAVITY_CONVERSATION_ID", func(t *testing.T) {
		clearSessionEnvs(t)
		t.Setenv("ZCODE_SESSION_ID", "zc-1")
		t.Setenv("KIMI_SESSION_ID", "km-1")
		t.Setenv("ANTIGRAVITY_CONVERSATION_ID", "agy-fb")
		if got := hookSessionKey(""); got != "sid:zc-1" {
			t.Fatalf("got %q, want sid:zc-1", got)
		}
		t.Setenv("ZCODE_SESSION_ID", "")
		if got := hookSessionKey(""); got != "sid:km-1" {
			t.Fatalf("got %q, want sid:km-1", got)
		}
		t.Setenv("KIMI_SESSION_ID", "")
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
		args := reorderFlags(fs, []string{"done", "--to", "bob"})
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
		args := reorderFlags(fs, []string{"bob", "hi?", "--wait", "60"})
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
		args := reorderFlags(fs, []string{"all", "hi", "--global", "--kind=notice"})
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
		args := reorderFlags(fs, []string{"bob", "--", "hello", "--global"})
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
