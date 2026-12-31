package main

import (
	"bytes"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"
)

func testHome(t *testing.T) string {
	t.Helper()
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("USERPROFILE", home)
	t.Setenv("DSH_HOME", filepath.Join(home, ".dsh"))
	t.Setenv("KIMI_CODE_HOME", "")
	t.Setenv("CLAUDE_CONFIG_DIR", "")
	t.Setenv("CODEX_HOME", "")
	t.Setenv("PATH", "") // deterministic detection: only config dirs count
	return home
}

func TestParseAgentSelection(t *testing.T) {
	cases := []struct {
		in      string
		want    int
		wantErr bool
	}{
		{"", 0, false},
		{"all", 6, false},
		{"none", 0, false},
		{"claude,zcode", 2, false},
		{" claude , KIMI ", 2, false},
		{"agy,antigravity", 1, false},
		{"chatgpt", 0, true},
	}
	for _, c := range cases {
		got, err := parseAgentSelection(c.in)
		if c.in == "" {
			if err != nil || got != nil {
				t.Fatalf("%q: want nil,nil got %v,%v", c.in, got, err)
			}
			continue
		}
		if c.wantErr {
			if err == nil {
				t.Fatalf("%q: want error", c.in)
			}
			continue
		}
		if err != nil {
			t.Fatalf("%q: %v", c.in, err)
		}
		if len(got) != c.want {
			t.Fatalf("%q: got %d entries, want %d", c.in, len(got), c.want)
		}
	}
}

func TestDiscoverAgentsFromConfigDirs(t *testing.T) {
	home := testHome(t)
	for _, d := range []string{".claude", ".zcode", ".kimi-code", ".dsh", ".codex", ".gemini/antigravity-cli"} {
		if err := os.MkdirAll(filepath.Join(home, d), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	specs := discoverAgents(home)
	if len(specs) != 6 {
		t.Fatalf("got %d specs", len(specs))
	}
	for _, s := range specs {
		if !s.Detected {
			t.Errorf("%s not detected from its config dir", s.ID)
		}
	}
	if got := len(detectedAgents(specs)); got != 6 {
		t.Fatalf("detectedAgents = %d", got)
	}
}

func TestClaudeHooksIdempotentAndReversible(t *testing.T) {
	home := testHome(t)
	if err := os.MkdirAll(filepath.Join(home, ".claude"), 0o755); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(home, ".claude", "settings.json")
	original := `{"env":{"KEEP":"1"},"hooks":{"Stop":[{"hooks":[{"type":"command","command":"echo custom"}]}]}}`
	if err := os.WriteFile(path, []byte(original), 0o600); err != nil {
		t.Fatal(err)
	}
	spec := discoverAgents(home)[0]
	for i := 0; i < 2; i++ {
		a := wireClaude(spec, true)
		if a.Warning != "" {
			t.Fatalf("run %d: %s", i, a.Warning)
		}
	}
	data, _ := os.ReadFile(path)
	if n := strings.Count(string(data), agentbusMarker); n != 9 {
		t.Fatalf("agentbus hooks = %d, want 9\n%s", n, data)
	}
	if !strings.Contains(string(data), `"PreCompact"`) {
		t.Fatalf("PreCompact hook was not wired:\n%s", data)
	}
	if !strings.Contains(string(data), "echo custom") {
		t.Fatal("custom hook was removed")
	}
	if !strings.Contains(string(data), `"KEEP": "1"`) && !strings.Contains(string(data), `"KEEP":"1"`) {
		// JSON may or may not be re-indented on the first write; the key must survive.
		t.Fatalf("unrelated config was lost: %s", data)
	}
	wireClaude(spec, false)
	data, _ = os.ReadFile(path)
	if strings.Contains(string(data), agentbusMarker) {
		t.Fatalf("uninstall left agentbus hooks: %s", data)
	}
	if !strings.Contains(string(data), "echo custom") {
		t.Fatalf("uninstall removed the custom hook: %s", data)
	}
	if fileExists(path + ".agentbus-bak") {
		backup, _ := os.ReadFile(path + ".agentbus-bak")
		if string(backup) != original {
			t.Fatalf("backup is not the original file: %s", backup)
		}
	}
}

func TestZCodeHooks(t *testing.T) {
	home := testHome(t)
	if err := os.MkdirAll(filepath.Join(home, ".zcode", "cli"), 0o755); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(home, ".zcode", "cli", "config.json")
	if err := os.WriteFile(path, []byte(`{"hooks":{"enabled":false,"events":{}}}`), 0o600); err != nil {
		t.Fatal(err)
	}
	spec := discoverAgents(home)[1]
	if a := wireZcode(spec, true); a.Warning != "" {
		t.Fatal(a.Warning)
	}
	var cfg map[string]any
	data, _ := os.ReadFile(path)
	if err := json.Unmarshal(data, &cfg); err != nil {
		t.Fatal(err)
	}
	hooks := cfg["hooks"].(map[string]any)
	if hooks["enabled"] != true {
		t.Fatal("hooks.enabled was not set")
	}
	events := hooks["events"].(map[string]any)
	for _, ev := range []string{"SessionStart", "UserPromptSubmit", "PreToolUse", "PostToolUse", "PostToolUseFailure", "Stop"} {
		if _, ok := events[ev]; !ok {
			t.Errorf("missing event %s", ev)
		}
	}
	wireZcode(spec, true)
	data, _ = os.ReadFile(path)
	if n := strings.Count(string(data), agentbusMarker); n != 6 {
		t.Fatalf("agentbus hooks = %d, want 6", n)
	}
	wireZcode(spec, false)
	data, _ = os.ReadFile(path)
	if strings.Contains(string(data), agentbusMarker) {
		t.Fatalf("uninstall left hooks: %s", data)
	}
}

func TestCodexHooksAsyncWatchIdempotentAndReversible(t *testing.T) {
	home := testHome(t)
	if err := os.MkdirAll(filepath.Join(home, ".codex"), 0o755); err != nil {
		t.Fatal(err)
	}
	spec := discoverAgents(home)[4]
	path := filepath.Join(home, ".codex", "hooks.json")
	if err := os.WriteFile(path, []byte(`{"description":"custom","hooks":{"Stop":[{"hooks":[{"type":"command","command":"echo custom"}]}]}}`), 0o600); err != nil {
		t.Fatal(err)
	}
	for i := 0; i < 2; i++ {
		a := wireCodex(spec, true)
		if a.Warning != "" {
			t.Fatal(a.Warning)
		}
		if !strings.Contains(a.Note, "/hooks") {
			t.Fatalf("missing hook trust guidance: %+v", a)
		}
	}
	data, _ := os.ReadFile(path)
	if n := strings.Count(string(data), agentbusMarker); n != 8 {
		t.Fatalf("agentbus hooks = %d, want 8\n%s", n, data)
	}
	if n := strings.Count(string(data), `"async": true`); n != 1 {
		t.Fatalf("async watchers = %d, want 1\n%s", n, data)
	}
	if !strings.Contains(string(data), "agentbus hook --async-watch") || !strings.Contains(string(data), "echo custom") {
		t.Fatalf("async watcher or custom hook missing: %s", data)
	}
	wireCodex(spec, false)
	data, _ = os.ReadFile(path)
	if strings.Contains(string(data), agentbusMarker) {
		t.Fatalf("uninstall left agentbus hooks: %s", data)
	}
	if !strings.Contains(string(data), "echo custom") {
		t.Fatalf("uninstall removed custom hook: %s", data)
	}
}

func TestKimiLegacyBlockReplaced(t *testing.T) {
	home := testHome(t)
	dir := filepath.Join(home, ".kimi-code")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	cfg := filepath.Join(dir, "config.toml")
	legacy := "model = \"x\"\n# agentbus hooks (managed by agentbus; remove this block to uninstall)\n[[hooks]]\nevent = \"Stop\"\ncommand = \"/old/agentbus hook\"\ntimeout = 5\n"
	if err := os.WriteFile(cfg, []byte(legacy), 0o600); err != nil {
		t.Fatal(err)
	}
	spec := discoverAgents(home)[2]
	if a := wireKimi(spec, home, true); a.Warning != "" {
		t.Fatal(a.Warning)
	}
	data, _ := os.ReadFile(cfg)
	if strings.Contains(string(data), "/old/agentbus") {
		t.Fatalf("legacy block survived:\n%s", data)
	}
	if n := strings.Count(string(data), "# >>> agentbus"); n != 1 {
		t.Fatalf("managed blocks = %d\n%s", n, data)
	}
	if !strings.Contains(string(data), `model = "x"`) {
		t.Fatalf("unrelated config lost:\n%s", data)
	}
	agentsMD, _ := os.ReadFile(filepath.Join(dir, "AGENTS.md"))
	if !strings.Contains(string(agentsMD), "<!-- agentbus:begin -->") || !strings.Contains(string(agentsMD), "AgentBus") {
		t.Fatalf("AGENTS.md contract missing:\n%s", agentsMD)
	}
	// Idempotent.
	before, _ := os.ReadFile(cfg)
	if a := wireKimi(spec, home, true); a.Changed {
		t.Fatalf("second run rewrote the config: %s", a.Action)
	}
	after, _ := os.ReadFile(cfg)
	if string(before) != string(after) {
		t.Fatal("second run changed config content")
	}
	// Reverse.
	if a := wireKimi(spec, home, false); a.Warning != "" {
		t.Fatal(a.Warning)
	}
	data, _ = os.ReadFile(cfg)
	if strings.Contains(string(data), agentbusMarker) || strings.Contains(string(data), "# >>> agentbus") {
		t.Fatalf("uninstall left a block:\n%s", data)
	}
	if strings.TrimSpace(string(data)) != `model = "x"` {
		t.Fatalf("uninstall damaged config:\n%s", data)
	}
	if _, err := os.Stat(filepath.Join(dir, "AGENTS.md")); !os.IsNotExist(err) {
		t.Fatalf("uninstall left AGENTS.md: %v", err)
	}
}

// Hooks wired by hand carry no marker: setup reports the agent as wired, so
// it must adopt them instead of adding a second copy of every hook.
func TestKimiLooseHooksAreNotDuplicated(t *testing.T) {
	home := testHome(t)
	dir := filepath.Join(home, ".kimi-code")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	cfg := filepath.Join(dir, "config.toml")
	loose := `model = "x"

[[hooks]]
event = "Stop"
command = "agentbus hook"
timeout = 5

[[hooks]]
event = "Stop"
command = "echo custom"
timeout = 5

# a note of the user's own
[[hooks]]
event = "PreToolUse"
command = '/opt/agentbus hook'
timeout = 3

[[other]]
k = "v"
`
	if err := os.WriteFile(cfg, []byte(loose), 0o600); err != nil {
		t.Fatal(err)
	}
	spec := discoverAgents(home)[2]
	if a := wireKimi(spec, home, true); a.Warning != "" || !a.Changed {
		t.Fatalf("wire: %+v", a)
	}
	data, _ := os.ReadFile(cfg)
	got := string(data)
	if n := strings.Count(got, "[[hooks]]"); n != 11 { // 10 managed + the user's own
		t.Fatalf("hook tables = %d:\n%s", n, got)
	}
	if n := strings.Count(got, "# >>> agentbus"); n != 1 {
		t.Fatalf("managed blocks = %d:\n%s", n, got)
	}
	for _, keep := range []string{`command = "echo custom"`, "# a note of the user's own", "[[other]]", `k = "v"`, `model = "x"`} {
		if !strings.Contains(got, keep) {
			t.Fatalf("lost %q:\n%s", keep, got)
		}
	}
	// Still idempotent, and the uninstall leaves only what the user owns.
	if a := wireKimi(spec, home, true); a.Changed {
		t.Fatal("second run rewrote the config")
	}
	if a := wireKimi(spec, home, false); a.Warning != "" {
		t.Fatal(a.Warning)
	}
	data, _ = os.ReadFile(cfg)
	if strings.Contains(string(data), agentbusMarker) {
		t.Fatalf("uninstall left agentbus hooks:\n%s", data)
	}
	if !strings.Contains(string(data), `command = "echo custom"`) {
		t.Fatalf("uninstall removed the user's hook:\n%s", data)
	}
}

func TestKimiQuotedWindowsExeHooksDetectedAndAdopted(t *testing.T) {
	home := testHome(t)
	dir := filepath.Join(home, ".kimi-code")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	cfg := filepath.Join(dir, "config.toml")
	loose := `model = "x"

[[hooks]]
event = "Stop"
command = "\"C:\\Program Files\\agentbus\\agentbus.exe\" hook"
timeout = 5

[[hooks]]
event = "Stop"
command = "echo custom"
timeout = 5
`
	if err := os.WriteFile(cfg, []byte(loose), 0o600); err != nil {
		t.Fatal(err)
	}
	spec := discoverAgents(home)[2]
	if !spec.Configured {
		t.Fatal("quoted Windows exe hook should be detected as configured")
	}
	if a := wireKimi(spec, home, true); a.Warning != "" || !a.Changed {
		t.Fatalf("wire: %+v", a)
	}
	data, _ := os.ReadFile(cfg)
	got := string(data)
	if n := strings.Count(got, "[[hooks]]"); n != 11 { // 10 managed + 1 user custom
		t.Fatalf("quoted Windows loose hook was not adopted (tables=%d):\n%s", n, got)
	}
}

func TestKimiUninstallRemovesCreatedFiles(t *testing.T) {
	home := testHome(t)
	if err := os.MkdirAll(filepath.Join(home, ".kimi-code"), 0o755); err != nil {
		t.Fatal(err)
	}
	spec := discoverAgents(home)[2]
	if a := wireKimi(spec, home, true); a.Warning != "" {
		t.Fatal(a.Warning)
	}
	wireKimi(spec, home, false)
	if fileExists(filepath.Join(home, ".kimi-code", "config.toml")) {
		t.Fatal("uninstall left an empty config.toml")
	}
	if fileExists(filepath.Join(home, ".kimi-code", "AGENTS.md")) {
		t.Fatal("uninstall left an empty AGENTS.md")
	}
}

func TestQuoteHookExeAndFreshKimiConfig(t *testing.T) {
	if runtime.GOOS == "windows" {
		exe := `C:\Program Files\agentbus\agentbus.exe`
		want := `"C:\Program Files\agentbus\agentbus.exe"`
		if got := quoteHookExe(exe); got != want {
			t.Fatalf("quoteHookExe(%q) = %q, want %q", exe, got, want)
		}
	} else {
		exe := `/opt/my "tools"\agentbus`
		want := `"/opt/my \"tools\"\\agentbus"`
		if got := quoteHookExe(exe); got != want {
			t.Fatalf("quoteHookExe(%q) = %q, want %q", exe, got, want)
		}
	}

	home := testHome(t)
	dir := filepath.Join(home, ".kimi-code")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	spec := discoverAgents(home)[2]
	if a := wireKimi(spec, home, true); a.Warning != "" || !a.Changed {
		t.Fatalf("wireKimi fresh failed: %+v", a)
	}
	cfgPath := filepath.Join(dir, "config.toml")
	data, err := os.ReadFile(cfgPath)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.HasPrefix(string(data), "# >>> agentbus") {
		t.Fatalf("fresh config.toml should start immediately with managed header, got:\n%q", string(data))
	}
	if a := wireKimi(spec, home, true); a.Changed {
		t.Fatalf("second wireKimi on fresh config should be idempotent: %+v", a)
	}
}

func TestDSHPluginExtracted(t *testing.T) {
	home := testHome(t)
	if err := os.MkdirAll(filepath.Join(home, ".dsh"), 0o755); err != nil {
		t.Fatal(err)
	}
	spec := discoverAgents(home)[3]
	a := wireDSH(spec, home, true)
	dest := filepath.Join(home, dshPluginDest)
	if !fileExists(filepath.Join(dest, "package.json")) || !fileExists(filepath.Join(dest, "lib", "index.js")) {
		t.Fatalf("plugin not extracted: %+v", a)
	}
	if a.Warning == "" {
		t.Fatal("expected a warning because dsh is not on PATH")
	}
	if agentConfigured(spec, home) {
		t.Fatal("an extracted plugin alone must not count as wired")
	}
	// A profile that references the package does count.
	profilePkg := filepath.Join(home, ".dsh", "profiles", "web", "package.json")
	if err := os.MkdirAll(filepath.Dir(profilePkg), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(profilePkg, []byte(`{"dependencies":{"dsh-agentbus":"file:..."}}`), 0o644); err != nil {
		t.Fatal(err)
	}
	if !agentConfigured(spec, home) {
		t.Fatal("configured check should see the profile dependency")
	}
	wireDSH(spec, home, false)
	if fileExists(filepath.Join(dest, "package.json")) {
		t.Fatal("uninstall left the plugin")
	}
	// Second uninstall when nothing is installed must be a clean no-op.
	if a2 := wireDSH(spec, home, false); a2.Changed || a2.Warning != "" {
		t.Fatalf("second DSH uninstall should be a no-op: %+v", a2)
	}
}

func TestDSHPluginAlreadyLinkedSkipsDshAdd(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("symlink test requires Unix")
	}
	home := testHome(t)
	dest := filepath.Join(home, dshPluginDest)
	profileDir := filepath.Join(home, ".dsh", "profiles", "web")
	if err := os.MkdirAll(filepath.Join(profileDir, "node_modules"), 0o755); err != nil {
		t.Fatal(err)
	}
	// Put a failing `dsh` shim on PATH; wireDSH must NOT invoke it once linked.
	binDir := t.TempDir()
	fakeDsh := filepath.Join(binDir, "dsh")
	if err := os.WriteFile(fakeDsh, []byte("#!/bin/sh\necho SHOULD_NOT_RUN >&2\nexit 99\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", binDir)

	if _, err := syncFS(dshPluginFS, dshPluginRel, dest); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(dest, filepath.Join(profileDir, "node_modules", "dsh-agentbus")); err != nil {
		t.Fatal(err)
	}
	pkgJSON := `{"name":"dsh-profile-web","dependencies":{"dsh-agentbus":"link:` + dest + `"},"dsh":{"profile":{"bundles":["dsh-agentbus"]}}}`
	if err := os.WriteFile(filepath.Join(profileDir, "package.json"), []byte(pkgJSON), 0o644); err != nil {
		t.Fatal(err)
	}
	spec := discoverAgents(home)[3]
	a := wireDSH(spec, home, true)
	if a.Warning != "" {
		t.Fatalf("expected linked DSH setup to skip `dsh plugin add` without warnings, got: %+v", a)
	}
	if a.Changed {
		t.Fatalf("expected unchanged already-linked DSH setup, got: %+v", a)
	}
}

func TestRunCommandKillsGrandchildOnTimeout(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("POSIX shell process-group test")
	}
	start := time.Now()
	_, err := runCommand(150*time.Millisecond, "sh", "-c", "sleep 30 & wait")
	elapsed := time.Since(start)
	if err == nil || !strings.Contains(err.Error(), "timed out") {
		t.Fatalf("expected timeout error, got err=%v", err)
	}
	if elapsed > 4*time.Second {
		t.Fatalf("runCommand hung waiting on grandchild pipe: elapsed=%s", elapsed)
	}
}

func TestInstallSkills(t *testing.T) {
	home := testHome(t)
	if err := os.MkdirAll(filepath.Join(home, ".claude"), 0o755); err != nil {
		t.Fatal(err)
	}
	actions := installSkills(home)
	if len(actions) != 2 { // shared + claude
		t.Fatalf("got %d skill actions: %+v", len(actions), actions)
	}
	shared := filepath.Join(home, ".agents", "skills", "agentbus", "SKILL.md")
	data, err := os.ReadFile(shared)
	if err != nil {
		t.Fatal(err)
	}
	if len(data) < 1000 || !strings.Contains(string(data), "agentbus") {
		t.Fatalf("embedded skill looks wrong (%d bytes)", len(data))
	}
	skillFrontmatter(t, shared, data)
	for _, a := range installSkills(home) {
		if a.Changed {
			t.Fatalf("second install reported a change: %+v", a)
		}
	}
}

func TestAntigravityPluginIdempotentAndReversible(t *testing.T) {
	home := testHome(t)
	if err := os.MkdirAll(filepath.Join(home, ".gemini", "antigravity-cli"), 0o755); err != nil {
		t.Fatal(err)
	}
	spec := discoverAgents(home)[5]
	if spec.ID != "antigravity" || !spec.Detected {
		t.Fatalf("antigravity not detected: %+v", spec)
	}
	a := wireAntigravity(spec, home, true)
	if a.Warning != "" || !a.Changed {
		t.Fatalf("first install unexpected: %+v", a)
	}
	if !agentConfigured(spec, home) {
		t.Fatal("antigravity should report configured after install")
	}
	dest := filepath.Join(home, agyPluginDest)
	for _, rel := range []string{"plugin.json", "hooks.json", "skills/agentbus/SKILL.md"} {
		if !fileExists(filepath.Join(dest, rel)) {
			t.Fatalf("missing installed plugin file: %s", rel)
		}
	}
	// agy drops a skill whose frontmatter does not parse, hooks or not
	installedSkill := filepath.Join(dest, "skills/agentbus/SKILL.md")
	installed, _ := os.ReadFile(installedSkill)
	skillFrontmatter(t, installedSkill, installed)
	// Idempotent second run.
	if a2 := wireAntigravity(spec, home, true); a2.Changed || a2.Warning != "" {
		t.Fatalf("second install should be a no-op: %+v", a2)
	}
	// Reversible uninstall.
	if au := wireAntigravity(spec, home, false); !au.Changed || au.Warning != "" {
		t.Fatalf("uninstall failed: %+v", au)
	}
	if agentConfigured(spec, home) {
		t.Fatal("antigravity should not report configured after uninstall")
	}
	if fileExists(filepath.Join(dest, "hooks.json")) {
		t.Fatal("uninstall left hooks.json")
	}
}

func TestAntigravityDisabledPluginDetection(t *testing.T) {
	home := testHome(t)
	if err := os.MkdirAll(filepath.Join(home, ".gemini", "antigravity-cli"), 0o755); err != nil {
		t.Fatal(err)
	}
	spec := discoverAgents(home)[5]
	if a := wireAntigravity(spec, home, true); a.Warning != "" {
		t.Fatal(a.Warning)
	}
	if !agentConfigured(spec, home) {
		t.Fatal("expected configured before config.json disables it")
	}
	cfgPath := filepath.Join(home, ".gemini", "config", "config.json")
	if err := os.WriteFile(cfgPath, []byte(`{"plugins":{"agentbus":{"enabled":false}}}`), 0o644); err != nil {
		t.Fatal(err)
	}
	if agentConfigured(spec, home) {
		t.Fatal("disabled antigravity plugin must not report configured")
	}
	if a := wireAntigravity(spec, home, true); !strings.Contains(a.Note, "disabled") {
		t.Fatalf("expected disabled note on re-run, got: %+v", a)
	}
	if err := os.WriteFile(cfgPath, []byte(`{"plugins":{"agentbus":{"enabled":true}}}`), 0o644); err != nil {
		t.Fatal(err)
	}
	if !agentConfigured(spec, home) {
		t.Fatal("re-enabled antigravity plugin should report configured")
	}
}

func TestPartialUninstallPreservesSharedAndOtherSkills(t *testing.T) {
	home := testHome(t)
	for _, d := range []string{".claude", ".kimi-code", ".gemini/antigravity-cli"} {
		if err := os.MkdirAll(filepath.Join(home, d), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	specs := discoverAgents(home)
	installSkills(home)
	wireClaude(specs[0], true)
	wireKimi(specs[2], home, true)
	wireAntigravity(specs[5], home, true)

	sharedSkill := filepath.Join(home, ".agents", "skills", "agentbus", "SKILL.md")
	claudeSkill := filepath.Join(home, ".claude", "skills", "agentbus", "SKILL.md")
	kimiSkill := filepath.Join(home, ".kimi-code", "skills", "agentbus", "SKILL.md")

	// Uninstalling only antigravity leaves shared + claude + kimi skills intact.
	specs = discoverAgents(home)
	uninstallSkills(home, specs, []agentSpec{specs[5]})
	uninstallAgent(specs[5], home)
	for _, p := range []string{sharedSkill, claudeSkill, kimiSkill} {
		if !fileExists(p) {
			t.Fatalf("partial uninstall of antigravity deleted %s", p)
		}
	}

	// Uninstalling claude removes only claude's private skill; shared + kimi stay.
	specs = discoverAgents(home)
	uninstallSkills(home, specs, []agentSpec{specs[0]})
	uninstallAgent(specs[0], home)
	if fileExists(claudeSkill) {
		t.Fatal("claude skill should have been removed")
	}
	for _, p := range []string{sharedSkill, kimiSkill} {
		if !fileExists(p) {
			t.Fatalf("partial uninstall of claude deleted %s", p)
		}
	}

	// Uninstalling the last remaining configured agent (kimi) removes both kimi and shared skills.
	specs = discoverAgents(home)
	uninstallSkills(home, specs, []agentSpec{specs[2]})
	uninstallAgent(specs[2], home)
	for _, p := range []string{sharedSkill, kimiSkill} {
		if fileExists(p) {
			t.Fatalf("final uninstall left %s behind", p)
		}
	}
}

func TestUninstallSkillsIdempotent(t *testing.T) {
	home := testHome(t)
	if err := os.MkdirAll(filepath.Join(home, ".claude"), 0o755); err != nil {
		t.Fatal(err)
	}
	installSkills(home)
	specs := discoverAgents(home)
	first := uninstallSkills(home, specs, specs)
	if len(first) != 2 {
		t.Fatalf("first uninstall got %d actions: %+v", len(first), first)
	}
	for _, a := range first {
		if !a.Changed {
			t.Fatalf("first uninstall should report Changed=true: %+v", a)
		}
	}
	second := uninstallSkills(home, specs, specs)
	for _, a := range second {
		if a.Changed {
			t.Fatalf("second uninstall must report Changed=false: %+v", a)
		}
	}
}

// parseSkillFrontmatter reads the frontmatter of a SKILL.md as the harnesses'
// simpler loaders do: every line between the dashes is one `key: value`. A
// plain scalar continued on an unindented line is invalid YAML — agy skips the
// whole skill, zcode keeps only that first line — and the description is where
// the triggers live, so block scalars are refused here too and the value is
// always read as one string.
func parseSkillFrontmatter(data []byte) (map[string]string, error) {
	lines := strings.Split(string(data), "\n")
	if len(lines) == 0 || lines[0] != "---" {
		return nil, fmt.Errorf("does not start with ---")
	}
	out := map[string]string{}
	for i, line := range lines[1:] {
		if line == "---" {
			if out["name"] == "" || out["description"] == "" {
				return nil, fmt.Errorf("line %d: name or description is missing", i+2)
			}
			return out, nil
		}
		key, value, ok := strings.Cut(line, ":")
		key = strings.TrimSpace(key)
		if !ok || key == "" || strings.ContainsAny(key, " \t") {
			return nil, fmt.Errorf("line %d: not a `key: value` line (a wrapped value?): %q", i+2, line)
		}
		value = strings.TrimSpace(value)
		if strings.HasPrefix(value, ">") || strings.HasPrefix(value, "|") {
			return nil, fmt.Errorf("line %d: %s must stay on one line", i+2, key)
		}
		out[key] = value
	}
	return nil, fmt.Errorf("never closed with ---")
}

func skillFrontmatter(t *testing.T, path string, data []byte) map[string]string {
	t.Helper()
	fm, err := parseSkillFrontmatter(data)
	if err != nil {
		t.Fatalf("%s: invalid frontmatter: %v", path, err)
	}
	return fm
}

func TestSkillFrontmatterIsReadableLineByLine(t *testing.T) {
	skill, err := skillFS.ReadFile(skillRelPath)
	if err != nil {
		t.Fatal(err)
	}
	fm := skillFrontmatter(t, skillRelPath+" (embedded)", skill)
	if fm["name"] != "agentbus" {
		t.Fatalf("name = %q", fm["name"])
	}
	// harnesses pick the skill by its description: all of it has to survive
	for _, want := range []string{"claude-code", "zcode", "kimi", "dsh", "codex", "antigravity", "Use when", "[agentbus] message"} {
		if !strings.Contains(fm["description"], want) {
			t.Fatalf("description lost %q: %q", want, fm["description"])
		}
	}
	// the plugin bundles shipped outside `setup` carry the same file
	for _, copy := range []string{
		"integrations/antigravity/plugin/skills/agentbus/SKILL.md",
		"integrations/zcode/plugin/skills/agentbus/SKILL.md",
		"integrations/claude-code/plugin/skills/agentbus/SKILL.md",
	} {
		data, err := os.ReadFile(copy)
		if err != nil {
			t.Fatal(err)
		}
		if !bytes.Equal(data, skill) {
			t.Fatalf("%s differs from %s", copy, skillRelPath)
		}
	}
}

func TestSkillFrontmatterRejectsWrappedDescription(t *testing.T) {
	for name, text := range map[string]string{
		// what v0.3.1 shipped: a plain scalar continued without indentation
		"unindented continuation": "---\nname: agentbus\ndescription: one / two /\nthree / ...). Use when x\n---\n# body\n",
		"indented continuation":   "---\nname: agentbus\ndescription: one / two\n  three\n---\n",
		"folded scalar":           "---\nname: agentbus\ndescription: >-\n  one\n  two\n---\n",
		"no description":          "---\nname: agentbus\n---\n",
		"unclosed":                "---\nname: agentbus\ndescription: x\n",
	} {
		if _, err := parseSkillFrontmatter([]byte(text)); err == nil {
			t.Errorf("%s: accepted", name)
		}
	}
}
