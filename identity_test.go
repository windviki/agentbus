package main

import (
	"bytes"
	"encoding/json"
	"errors"
	"strings"
	"testing"
	"time"
	"unicode/utf8"

	"github.com/windviki/agentbus/internal/bus"
	"github.com/windviki/agentbus/internal/client"
	"github.com/windviki/agentbus/internal/procinfo"
	"github.com/windviki/agentbus/internal/proto"
)

// Usage-audit regressions for identity (docs/usage-audit.md F4) and the CLI
// ergonomics of F5.

func TestPendingCommandCorrelatesSessionToItsOwnCommand(t *testing.T) {
	clearSessionEnvs(t)
	home := t.TempDir()
	host := procinfo.Agent{Pid: 77, Start: "700"}
	recordPendingCommand(home, "sid:session-a", hookInput{ToolInput: json.RawMessage(`{"command":"cd ~/vvis && agentbus announce \"doing A in ~/vvis\" && ls"}`)}, host)
	recordPendingCommand(home, "sid:session-b", hookInput{ToolInput: json.RawMessage(`{"command":"agentbus announce 'doing B' && agentbus inbox --peek 2>/dev/null"}`)}, host)
	// B hooked last, so the cwd-scoped pidmap would say B for every CLI call.
	recordPidMapFor(home, "sid:session-b", 77, "700", "/tmp/vvis")

	if got := lookupPendingCommand(home, 77, "700", []string{"announce", "doing A in ~/vvis"}); got != "sid:session-a" {
		t.Fatalf("A's command resolved %q, want sid:session-a", got)
	}
	if got := lookupPendingCommand(home, 77, "700", []string{"announce", "doing B"}); got != "sid:session-b" {
		t.Fatalf("B's command resolved %q, want sid:session-b", got)
	}
	// An invocation must end at a command boundary: `inbox` is not `inbox --peek`.
	if got := lookupPendingCommand(home, 77, "700", []string{"inbox"}); got != "" {
		t.Fatalf("bare inbox must not match `inbox --peek`, got %q", got)
	}
	if got := lookupPendingCommand(home, 77, "700", []string{"inbox", "--peek"}); got != "sid:session-b" {
		t.Fatalf("inbox --peek resolved %q, want sid:session-b", got)
	}
	if got := lookupPendingCommand(home, 77, "700", []string{"send", "bob", "unrelated"}); got != "" {
		t.Fatalf("an unrecorded command must fall back, got %q", got)
	}
	if got := lookupPendingCommand(home, 78, "700", []string{"announce", "doing A in ~/vvis"}); got != "" {
		t.Fatalf("another host process must see nothing, got %q", got)
	}
}

func TestPendingCommandSameLineWithinWindowIsAmbiguous(t *testing.T) {
	clearSessionEnvs(t)
	home := t.TempDir()
	host := procinfo.Agent{Pid: 9, Start: "90"}
	line := json.RawMessage(`{"command":"agentbus peers"}`)
	recordPendingCommand(home, "sid:one", hookInput{ToolInput: line}, host)
	recordPendingCommand(home, "sid:two", hookInput{ToolInput: line}, host)
	if got := lookupPendingCommand(home, 9, "90", []string{"peers"}); got != "" {
		t.Fatalf("two sessions running one line within 5s are ambiguous, got %q", got)
	}
}

func TestPendingCommandIgnoresExplicitEnvHostsAndForeignTools(t *testing.T) {
	clearSessionEnvs(t)
	t.Setenv("ANTIGRAVITY_CONVERSATION_ID", "conv-1")
	home := t.TempDir()
	host := procinfo.Agent{Pid: 5, Start: "50"}
	// When the explicit env variable names THIS session, pending is unnecessary.
	recordPendingCommand(home, "sid:conv-1", hookInput{ToolInput: json.RawMessage(`{"command":"agentbus who"}`)}, host)
	if entries := readPendingEntries(pidMapPendingPath(home, 5, "50")); len(entries) != 0 {
		t.Fatal("hosts whose explicit session variable names this session do not need the pending log")
	}
	// When the explicit env variable was inherited from ANOTHER harness/session,
	// pending MUST still be recorded so this session's Bash calls resolve to itself.
	recordPendingCommand(home, "sid:kimi-child", hookInput{ToolInput: json.RawMessage(`{"command":"agentbus who"}`)}, host)
	if entries := readPendingEntries(pidMapPendingPath(home, 5, "50")); len(entries) != 1 || entries[0].key != "sid:kimi-child" {
		t.Fatalf("inherited foreign session env must not suppress pending log: %+v", entries)
	}
	t.Setenv("ANTIGRAVITY_CONVERSATION_ID", "")
	home2 := t.TempDir()
	recordPendingCommand(home2, "sid:x", hookInput{ToolInput: json.RawMessage(`{"file_path":"/x","new_string":"agentbus is a bus"}`)}, host)
	if entries := readPendingEntries(pidMapPendingPath(home2, 5, "50")); len(entries) != 0 {
		t.Fatal("edits that merely mention agentbus are not recorded")
	}
	recordPendingCommand(home2, "sid:x", hookInput{ToolInput: json.RawMessage(`{"command":"agentbus who"}`)}, host)
	if entries := readPendingEntries(pidMapPendingPath(home2, 5, "50")); len(entries) != 1 || entries[0].key != "sid:x" {
		t.Fatalf("a command invoking agentbus is recorded once: %+v", entries)
	}
}

func TestHookToolCommandShapes(t *testing.T) {
	cases := map[string]json.RawMessage{
		"bash":     json.RawMessage(`{"command":"agentbus who"}`),
		"agy blob": json.RawMessage(`{"CommandLine":"agentbus who && ls","WaitMsBeforeAsync":5000,"toolSummary":"look"}`),
		"nested":   json.RawMessage(`{"command":"{\"CommandLine\":\"agentbus who\"}"}`),
	}
	for name, raw := range cases {
		if got := hookToolCommand(hookInput{ToolInput: raw}); !strings.HasPrefix(got, "agentbus who") {
			t.Errorf("%s: got %q", name, got)
		}
	}
	if got := hookToolCommand(hookInput{ToolInput: json.RawMessage(`{"file_path":"/x"}`)}); got != "" {
		t.Fatalf("non-command tool input yielded %q", got)
	}
}

func TestNormalizeCommandAndContainsInvocation(t *testing.T) {
	cmd := normalizeCommand("cd ~/vvis && agentbus announce \"doing X in ~/vvis\" && ls")
	for _, argv := range []string{"announce doing X in ~/vvis", "announce 'doing X in ~/vvis'"} {
		if !containsInvocation(cmd, normalizeCommand(argv)) {
			t.Fatalf("%q should match %q", argv, cmd)
		}
	}
	for _, argv := range []string{"announce doing X in ~/other", "ann", "announce doing X in ~/viss"} {
		if containsInvocation(cmd, normalizeCommand(argv)) {
			t.Fatalf("%q must not match %q", argv, cmd)
		}
	}
	// redirect and pipe end the invocation; a longer flag does not
	if !containsInvocation("agentbus inbox 2>/dev/null", "inbox") || !containsInvocation("agentbus who|head", "who") {
		t.Fatal("a boundary after the invocation must count as a match")
	}
	if containsInvocation("agentbus inbox --peek", "inbox") || containsInvocation("agentbus whoami", "who") {
		t.Fatal("a longer token after the invocation is not a boundary")
	}
	// the word inside another token is not an invocation
	if containsInvocation("cat docs/agentbus who.md", "who") {
		t.Fatal("agentbus must be a command word")
	}
	if containsInvocation(`echo see /tmp/agentbus who`, "who") {
		t.Fatal("a path argument to echo is not an agentbus invocation")
	}
	// multiline Bash scripts preserve newline command boundaries
	multi := normalizeCommand("cd ~/proj\nagentbus peers\ngit status")
	if !containsInvocation(multi, "peers") {
		t.Fatalf("multiline script should match peers, got %q", multi)
	}
	// line continuations fold into whitespace
	cont := normalizeCommand("agentbus peers \\\n --all")
	if !containsInvocation(cont, "peers --all") {
		t.Fatalf("line continuation should match peers --all, got %q", cont)
	}
	// path-qualified and Windows .exe invocations at command position match
	for _, raw := range []string{
		`/home/coder/.local/bin/agentbus announce "doing X"`,
		`cd ~/proj && ~/.local/bin/agentbus announce "doing X"`,
		`AGENTBUS_NAME=bob /usr/local/bin/agentbus announce "doing X"`,
		`./agentbus announce "doing X"`,
		`C:\Users\dev\agentbus.exe announce "doing X"`,
	} {
		n := normalizeCommand(raw)
		if !containsInvocation(n, "announce doing X") {
			t.Errorf("%q normalized to %q, should match announce doing X", raw, n)
		}
	}
	// long prefix before agentbus + multibyte Chinese text never drops agentbus or splits UTF-8
	longCmd := strings.Repeat("echo padding && ", 140) + `agentbus announce "在中文工作区修复身份漂移问题"`
	clipped := clipPendingCommand(normalizeCommand(longCmd))
	if !utf8.ValidString(clipped) {
		t.Fatalf("clipped command is not valid UTF-8: %q", clipped)
	}
	if !containsInvocation(clipped, normalizeCommand(`announce "在中文工作区修复身份漂移问题"`)) {
		t.Fatalf("clipped command lost agentbus invocation: %q", clipped)
	}
	longUTF8 := clipPendingCommand(normalizeCommand(`agentbus announce "` + strings.Repeat("中", 900) + `"`))
	if !utf8.ValidString(longUTF8) {
		t.Fatal("clipPendingCommand split a multi-byte UTF-8 rune")
	}
}

func envOf(m map[string]string) func(string) string {
	return func(k string) string { return m[k] }
}

func fakeIdentity(env map[string]string, label string, pending, pidmap string, known map[string]bus.Session) identityInputs {
	return identityInputs{
		getenv:  envOf(env),
		detect:  func() procinfo.Agent { return procinfo.Agent{Pid: 42, Start: "4200", Label: label} },
		argv:    []string{"announce", "x"},
		known:   func(string) map[string]bus.Session { return known },
		pending: func(string, int, string, []string) string { return pending },
		pidmap:  func(string, int, string) string { return pidmap },
	}
}

func TestResolveSessionKeyPrefersHarnessOfThisProcess(t *testing.T) {
	// antigravity launched from a zcode shell: a stale ZCODE_SESSION_ID sits
	// next to the live conversation id (26 recorded "unknown session" errors).
	info := fakeIdentity(map[string]string{"ZCODE_SESSION_ID": "sess-stale", "ANTIGRAVITY_CONVERSATION_ID": "conv-1"}, "antigravity", "", "", nil).resolve("")
	if info.key != "sid:conv-1" || !info.trusted {
		t.Fatalf("got %+v", info)
	}

	// dsh host with an inherited ZCODE_SESSION_ID and a hook that preceded
	// this very command: the hook-correlated key wins and may re-register.
	info = fakeIdentity(map[string]string{"ZCODE_SESSION_ID": "sess-stale"}, "dsh", "sid:dsh-real", "sid:dsh-other", nil).resolve("")
	if info.key != "sid:dsh-real" || !info.trusted {
		t.Fatalf("got %+v", info)
	}

	// Same, but only the last-writer pidmap disagrees: the variable is not
	// ours either — kept for diagnostics, refused, and the note says why.
	info = fakeIdentity(map[string]string{"ZCODE_SESSION_ID": "sess-stale"}, "dsh", "", "sid:dsh-other", nil).resolve("")
	if info.key != "sid:sess-stale" || info.trusted || !info.refused() || !strings.Contains(info.note, "ZCODE_SESSION_ID") {
		t.Fatalf("got %+v", info)
	}

	// A zcode shell whose own hook mapping agrees: no daemon round trip needed.
	info = fakeIdentity(map[string]string{"ZCODE_SESSION_ID": "sess-1"}, "zcode", "", "sid:sess-1", nil).resolve("")
	if info.key != "sid:sess-1" || !info.trusted {
		t.Fatalf("got %+v", info)
	}

	// Shared-PID host (e.g. Antigravity): a late-joining session with its own
	// matching env var must NOT be hijacked by a live sibling's pidmap entry.
	info = fakeIdentity(map[string]string{"ANTIGRAVITY_CONVERSATION_ID": "conv-new"}, "antigravity", "", "sid:conv-sibling",
		map[string]bus.Session{"sid:conv-sibling": {ID: "sid:conv-sibling"}}).resolve("")
	if info.key != "sid:conv-new" || !info.trusted {
		t.Fatalf("sibling pidmap must not override matching env var, got %+v", info)
	}

	// Two plausible variables and no process label: the daemon decides.
	info = fakeIdentity(map[string]string{"ZCODE_SESSION_ID": "sess-1", "KIMI_SESSION_ID": "kim-1"}, "", "", "",
		map[string]bus.Session{"sid:kim-1": {ID: "sid:kim-1"}}).resolve("")
	if info.key != "sid:kim-1" || !info.trusted {
		t.Fatalf("got %+v", info)
	}
	// ... and keeps the documented precedence when it knows neither.
	info = fakeIdentity(map[string]string{"ZCODE_SESSION_ID": "sess-1", "KIMI_SESSION_ID": "kim-1"}, "", "", "", nil).resolve("")
	if info.key != "sid:sess-1" || !info.trusted {
		t.Fatalf("got %+v", info)
	}

	// No session variable (kimi): hook-correlated key first, trusted; the
	// last-writer pidmap alone is not re-registered.
	info = fakeIdentity(nil, "kimi", "sid:kim-a", "sid:kim-b", nil).resolve("")
	if info.key != "sid:kim-a" || !info.trusted {
		t.Fatalf("got %+v", info)
	}
	info = fakeIdentity(nil, "kimi", "", "sid:kim-b", nil).resolve("")
	if info.key != "sid:kim-b" || info.trusted {
		t.Fatalf("got %+v", info)
	}

	// Hook payload and explicit override always win.
	info = fakeIdentity(map[string]string{"AGENTBUS_SESSION_ID": "explicit-1"}, "zcode", "sid:other", "", nil).resolve("stdin-1")
	if info.key != "sid:stdin-1" || !info.trusted {
		t.Fatalf("got %+v", info)
	}
	if got := sessionKey("raw-key"); got != "raw-key" {
		t.Fatalf("an explicit --session is used verbatim, got %q", got)
	}
}

func TestInheritedVariableOfAnotherHarnessIsRefused(t *testing.T) {
	clearSessionEnvs(t)
	// A dsh host with a zcode variable inherited from the terminal that
	// launched it, and nothing of its own.
	in := fakeIdentity(map[string]string{"ZCODE_SESSION_ID": "sess-stale"}, "dsh", "", "", nil)
	info := in.resolve("")
	if !info.refused() || !strings.Contains(info.note, "does not know that session") {
		t.Fatalf("got %+v", info)
	}
	// ... and the zcode session is still live: it must be named, not acted as
	// (its mailbox, name and state belong to that session).
	in.known = func(string) map[string]bus.Session {
		return map[string]bus.Session{"sid:sess-stale": {ID: "sid:sess-stale"}}
	}
	info = in.resolve("")
	if !info.refused() || !strings.Contains(info.note, "a live zcode session") {
		t.Fatalf("got %+v", info)
	}

	// Symmetric: a zcode or kimi shell that inherited ANTIGRAVITY_CONVERSATION_ID
	// (even when that antigravity session is live) must refuse it too — never
	// hijack Antigravity's mailbox or status.
	in = fakeIdentity(map[string]string{"ANTIGRAVITY_CONVERSATION_ID": "conv-live"}, "zcode", "", "",
		map[string]bus.Session{"sid:conv-live": {ID: "sid:conv-live"}})
	if info = in.resolve(""); !info.refused() || !strings.Contains(info.note, "a live antigravity session") {
		t.Fatalf("inherited ANTIGRAVITY_CONVERSATION_ID under zcode must be refused, got %+v", info)
	}
	if !(sessionKeyInfo{key: "sid:conv-1", note: "inherited"}).refused() {
		t.Fatal("any untrusted noted identity is refused")
	}

	// Ambiguous with a live foreign session on the bus: the daemon does not
	// get to pick that one; the variable matching this harness is used — even
	// when the foreign variable is ANTIGRAVITY_CONVERSATION_ID.
	in = fakeIdentity(map[string]string{"ZCODE_SESSION_ID": "sess-mine", "ANTIGRAVITY_CONVERSATION_ID": "conv-x"}, "zcode", "sid:other", "", nil)
	in.known = func(string) map[string]bus.Session {
		return map[string]bus.Session{"sid:conv-x": {ID: "sid:conv-x"}}
	}
	if info = in.resolve(""); info.key != "sid:sess-mine" || !info.trusted {
		t.Fatalf("got %+v", info)
	}
	// Under antigravity itself (or a plain shell with no detected harness),
	// ANTIGRAVITY_CONVERSATION_ID is matching and trusted.
	for _, label := range []string{"antigravity", ""} {
		in = fakeIdentity(map[string]string{"ANTIGRAVITY_CONVERSATION_ID": "conv-x"}, label, "", "", nil)
		if info = in.resolve(""); info.key != "sid:conv-x" || !info.trusted || info.refused() {
			t.Fatalf("label=%q: got %+v", label, info)
		}
	}
}

func TestResolveCLISessionKeepsExplicitVerbatim(t *testing.T) {
	clearSessionEnvs(t)
	for _, raw := range []string{"pid:123:456", "raw-key", "sid:abc-1"} {
		info := resolveCLISession("", raw)
		if info.key != raw || !info.trusted || info.refused() {
			t.Fatalf("resolveCLISession(%q) = %+v, want verbatim trusted key", raw, info)
		}
	}
}

func TestAgentLabelCanBeForcedForIdentity(t *testing.T) {
	clearSessionEnvs(t)
	// AGENTBUS_AGENT forces the label, so it is also the harness identity is
	// judged against — the escape hatch when process detection lags behind a
	// new harness build, and how a probe imitates a harness shell.
	in := fakeIdentity(map[string]string{"AGENTBUS_AGENT": "kimi", "KIMI_SESSION_ID": "kim-1"}, "zcode", "", "", nil)
	if info := in.resolve(""); info.key != "sid:kim-1" || !info.trusted {
		t.Fatalf("got %+v", info)
	}
	in = fakeIdentity(map[string]string{"AGENTBUS_AGENT": "dsh", "KIMI_SESSION_ID": "kim-1"}, "zcode", "", "", nil)
	if info := in.resolve(""); !info.refused() || !strings.Contains(info.note, "under a dsh process") {
		t.Fatalf("got %+v", info)
	}
	// `register --agent X` asserts the same for that command.
	in = fakeIdentity(map[string]string{"CLAUDE_CODE_SESSION_ID": "cc-1"}, "zcode", "", "", nil)
	in.harness = "claude-code"
	if info := in.resolve(""); info.key != "sid:cc-1" || !info.trusted {
		t.Fatalf("got %+v", info)
	}
}

func TestOneKeyUnderSeveralVariablesIsNotForeign(t *testing.T) {
	clearSessionEnvs(t)
	// ZCode exports its session id as ZCODE_SESSION_ID, CLAUDE_SESSION_ID and
	// CLAUDE_CODE_SESSION_ID at once. Without a hook-correlated key (a script
	// that calls agentbus, an expired pending entry) the variables alone must
	// still name this zcode session — not "a claude-code session inherited".
	env := map[string]string{"CLAUDE_CODE_SESSION_ID": "sess-1", "CLAUDE_SESSION_ID": "sess-1", "ZCODE_SESSION_ID": "sess-1"}
	if info := fakeIdentity(env, "zcode", "", "", nil).resolve(""); info.key != "sid:sess-1" || !info.trusted {
		t.Fatalf("got %+v", info)
	}
	// From another harness all three are foreign, and the note lists them all.
	info := fakeIdentity(env, "kimi", "", "", nil).resolve("")
	if !info.refused() || !strings.Contains(info.note, "$CLAUDE_CODE_SESSION_ID, $CLAUDE_SESSION_ID, $ZCODE_SESSION_ID name session sid:sess-1 (harness claude-code/zcode)") {
		t.Fatalf("got %+v", info)
	}
	// So are two different keys of two other harnesses.
	env["ZCODE_SESSION_ID"] = "sess-2"
	if info = fakeIdentity(env, "dsh", "", "", nil).resolve(""); !info.refused() ||
		!strings.Contains(info.note, "name sessions of other harnesses (claude-code, zcode) but this shell runs under a dsh process and the bus knows none of them") {
		t.Fatalf("got %+v", info)
	}
}

func TestTargetAndBody(t *testing.T) {
	if to, body, ok := targetAndBody([]string{"bob", "hi", "there"}, ""); !ok || to != "bob" || body != "hi there" {
		t.Fatalf("positional: %q %q %v", to, body, ok)
	}
	if to, body, ok := targetAndBody([]string{"hi"}, "bob"); !ok || to != "bob" || body != "hi" {
		t.Fatalf("--to: %q %q %v", to, body, ok)
	}
	if to, body, ok := targetAndBody([]string{"bob", "hi"}, "bob"); ok {
		t.Fatalf("target given twice must be rejected: %q %q", to, body)
	}
	if _, _, ok := targetAndBody([]string{"hi"}, ""); ok {
		t.Fatal("a lone positional is not target + body")
	}
	if _, _, ok := targetAndBody(nil, "bob"); ok {
		t.Fatal("--to without a body is not enough")
	}
}

func TestCommandHelpIsAvailablePerCommand(t *testing.T) {
	fs := newFlagSet("reply")
	if err := parseFlags(fs, []string{"done", "--help"}); !errors.Is(err, errHelp) {
		t.Fatalf("--help after a positional should request help, got %v", err)
	}
	fs = newFlagSet("send")
	if err := parseFlags(fs, []string{"-h"}); !errors.Is(err, errHelp) {
		t.Fatalf("-h should request help, got %v", err)
	}
	var buf bytes.Buffer
	printCommandHelp(&buf, "send")
	if !strings.Contains(buf.String(), "agentbus send [--kind") || !strings.Contains(buf.String(), "Example:") {
		t.Fatalf("send help incomplete:\n%s", buf.String())
	}
	buf.Reset()
	printCommandHelp(&buf, "serve")
	if !strings.Contains(buf.String(), "agentbus serve [--detach]") {
		t.Fatal("commands without dedicated text fall back to the full usage")
	}
	for _, name := range []string{
		"who", "peers", "announce", "send", "notify", "ask", "reply", "inbox", "receipt", "state",
		"setup", "config", "service", "serve", "stop", "mcp", "hook", "primer",
	} {
		if _, ok := commandHelp[name]; !ok {
			t.Errorf("no help text for %s", name)
		}
	}
	if strings.Contains(commandHelp["announce"], "<where>>") {
		t.Fatal("announce help has stray '>' typo")
	}
	if code := failFlags(newFlagSet("who"), errHelp); code != 0 {
		t.Fatalf("help request must exit 0, got %d", code)
	}
	// Management commands must honor --help without executing side effects or blocking on stdin.
	for _, argv := range [][]string{
		{"setup", "--help"},
		{"stop", "--help"},
		{"primer", "--help"},
		{"mcp", "--help"},
		{"hook", "--help"},
		{"service", "--help"},
		{"service", "start", "--help"},
		{"service", "restart", "--help"},
		{"help", "send"},
	} {
		if code := run(argv); code != 0 {
			t.Fatalf("run(%v) = %d, want 0", argv, code)
		}
	}
}

func TestUnknownSelfErrorExplains(t *testing.T) {
	resp := unknownSelfError(sessionKeyInfo{key: "sid:x"})
	if resp.Ok || !strings.Contains(resp.Error, "agentbus register") {
		t.Fatalf("generic guidance missing: %+v", resp)
	}
	resp = unknownSelfError(sessionKeyInfo{key: "sid:x", note: "inherited"})
	if !strings.Contains(resp.Error, "inherited") {
		t.Fatalf("note should be used verbatim: %+v", resp)
	}
	if unknownSelf(proto.Response{Error: "unknown session: no live session \"bob\""}, "sid:x") {
		t.Fatal("a bad recipient is not an unknown self")
	}
	if !unknownSelf(proto.Response{Error: "unknown session: sid:x"}, "sid:x") {
		t.Fatal("exact own key should be recognised")
	}
}

func TestSelfHeaderNamesTheCaller(t *testing.T) {
	line := selfHeader(&bus.Session{Name: "alice", Agent: "kimi", Working: true, StateAt: 0, Status: "fixing auth"})
	if !strings.HasPrefix(line, "[agentbus] you are 'alice' [kimi] · ") || !strings.Contains(line, `"fixing auth"`) {
		t.Fatalf("header: %q", line)
	}
	if !strings.Contains(selfHeader(nil), "not registered") {
		t.Fatal("an unregistered caller is told so")
	}
}

func TestCallAsSelfHealsOnlyTrustedIdentities(t *testing.T) {
	clearSessionEnvs(t)
	home, b := startLocalTestDaemon(t)
	t.Setenv("AGENTBUS_HOME", home)
	t.Setenv("ANTIGRAVITY_APP_DATA_DIR", t.TempDir())
	poll := func(key string) proto.Request { return proto.Request{Op: "poll", ID: key} }

	// A harness-trusted key the bus has never seen (SessionStart hook missed):
	// registered on the spot, then the request goes through.
	resp, err := callAs(sessionKeyInfo{key: "sid:kim-fresh", trusted: true}, poll("sid:kim-fresh"))
	if err != nil || !resp.Ok {
		t.Fatalf("a trusted identity must be healed: %+v %v", resp, err)
	}
	if _, ok := b.NameOf("sid:kim-fresh"); !ok {
		t.Fatal("the forgotten session was not re-registered")
	}

	// An inherited variable from another harness: explained, never registered.
	const note = "ZCODE_SESSION_ID names another harness"
	resp, err = callAs(sessionKeyInfo{key: "sid:stale", note: note}, poll("sid:stale"))
	if err != nil || resp.Ok || resp.Error != note {
		t.Fatalf("an untrusted identity must be explained: %+v %v", resp, err)
	}
	if _, ok := b.NameOf("sid:stale"); ok {
		t.Fatal("an untrusted identity must not be registered")
	}

	// Antigravity's own conversation id keeps its env-based recovery.
	t.Setenv("ANTIGRAVITY_CONVERSATION_ID", "conv-9")
	resp, err = callAs(sessionKeyInfo{key: "sid:conv-9"}, poll("sid:conv-9"))
	if err != nil || !resp.Ok {
		t.Fatalf("an antigravity identity must be healed: %+v %v", resp, err)
	}
	if _, ok := b.NameOf("sid:conv-9"); !ok {
		t.Fatal("the antigravity session was not re-registered")
	}

	// A bad recipient is not an unknown self: its error is kept as is and
	// nothing is registered.
	resp, err = callAs(sessionKeyInfo{key: "sid:kim-fresh", trusted: true},
		proto.Request{Op: "send", ID: "sid:kim-fresh", To: "nobody", Body: "x"})
	if err != nil || resp.Ok || !strings.Contains(resp.Error, `no live session "nobody"`) {
		t.Fatalf("a bad recipient keeps its own error: %+v %v", resp, err)
	}
	if n := len(b.Who()); n != 2 {
		t.Fatalf("roster has %d sessions, want the two healed ones", n)
	}
}

func TestInboxEmptyNamesLastDeliveredMessage(t *testing.T) {
	clearSessionEnvs(t)
	home, b := startLocalTestDaemon(t)
	t.Setenv("AGENTBUS_HOME", home)
	must := func(r proto.Request) {
		t.Helper()
		resp, err := client.Call(home, true, r)
		if err != nil || !resp.Ok {
			t.Fatalf("%s: %+v %v", r.Op, resp, err)
		}
	}
	must(proto.Request{Op: "register", ID: "sid:a", Want: "alice", Agent: "zcode"})
	must(proto.Request{Op: "register", ID: "sid:b", Want: "bob", Agent: "kimi"})
	if _, _, _, err := b.Send("bob", "alice", "which files?", bus.KindRequest, ""); err != nil {
		t.Fatal(err)
	}
	if text := inboxEmptyText(home, "sid:a", false); !strings.HasPrefix(text, "[agentbus] no new messages\n") {
		t.Fatalf("nothing delivered yet, so nothing to name: %q", text)
	}
	// The poll delivers (and acks) the request: the inbox is empty again, but
	// "did I miss it?" is answered on the same line.
	must(proto.Request{Op: "poll", ID: "sid:a"})
	text := inboxEmptyText(home, "sid:a", true)
	for _, want := range []string{"no new messages (waited)", "last delivered", "bob", "which files?", "no need to poll"} {
		if !strings.Contains(text, want) {
			t.Fatalf("empty inbox text lacks %q:\n%s", want, text)
		}
	}
	for d, want := range map[time.Duration]string{
		-2 * time.Second: "0s ago", 3 * time.Second: "3s ago", 4 * time.Minute: "4m ago", 3 * time.Hour: "3h ago",
	} {
		if got := agoWords(d); got != want {
			t.Errorf("agoWords(%v) = %q, want %q", d, got, want)
		}
	}
	// Long Chinese message body must truncate cleanly on a UTF-8 rune boundary.
	if _, _, _, err := b.Send("bob", "alice", strings.Repeat("中文消息测试内容", 60), bus.KindChat, ""); err != nil {
		t.Fatal(err)
	}
	must(proto.Request{Op: "poll", ID: "sid:a"})
	if text := inboxEmptyText(home, "sid:a", false); !utf8.ValidString(text) {
		t.Fatalf("inboxEmptyText produced invalid UTF-8: %q", text)
	}
}
