package main

import (
	"bytes"
	"encoding/json"
	"io"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"github.com/windviki/agentbus/internal/client"
	"github.com/windviki/agentbus/internal/service"
)

func captureStdout(t *testing.T, fn func() int) (int, string) {
	t.Helper()
	old := os.Stdout
	r, w, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	var buf bytes.Buffer
	done := make(chan struct{})
	go func() {
		defer close(done)
		_, _ = io.Copy(&buf, r)
	}()
	os.Stdout = w
	code := fn()
	_ = w.Close()
	os.Stdout = old
	<-done
	_ = r.Close()
	return code, buf.String()
}

func captureStdinStdout(t *testing.T, stdin string, fn func() int) (int, string) {
	t.Helper()
	oldIn := os.Stdin
	inR, inW, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	writeDone := make(chan struct{})
	go func() {
		defer close(writeDone)
		_, _ = io.WriteString(inW, stdin)
		_ = inW.Close()
	}()
	os.Stdin = inR
	code, out := captureStdout(t, fn)
	os.Stdin = oldIn
	_ = inR.Close()
	<-writeDone
	return code, out
}

func clearConfigCLIEnv(t *testing.T) {
	t.Helper()
	for _, k := range []string{
		"AGENTBUS_CONFIG",
		"AGENTBUS_WEB",
		"AGENTBUS_WEB_UI",
		"AGENTBUS_WEB_HOST",
		"AGENTBUS_WEB_PORT",
		"AGENTBUS_WEB_TOKEN",
		"AGENTBUS_IDLE_TTL",
		"AGENTBUS_BUSY_TTL",
		"AGENTBUS_AUTOSTART",
		"AGENTBUS_SERVICE_SYNC",
	} {
		t.Setenv(k, "")
	}
}

func TestCmdConfigInitAndInspect(t *testing.T) {
	clearConfigCLIEnv(t)
	home := t.TempDir()
	t.Setenv("AGENTBUS_HOME", home)
	t.Setenv("AGENTBUS_NO_SERVICE_CONTROL", "1")

	// --path prints default config.toml inside AGENTBUS_HOME.
	code, out := captureStdout(t, func() int { return cmdConfig([]string{"--path"}) })
	if code != 0 || strings.TrimSpace(out) != filepath.Join(home, "config.toml") {
		t.Fatalf("config --path: code=%d out=%q", code, out)
	}

	// --init --no-web creates config.toml with enabled = false.
	code, _ = captureStdout(t, func() int { return cmdConfig([]string{"--init", "--no-web", "--web-port", "9090"}) })
	if code != 0 {
		t.Fatalf("config --init --no-web exited %d", code)
	}

	// Refuses to overwrite without --force.
	if c := cmdConfig([]string{"--init"}); c == 0 {
		t.Fatal("expected config --init without --force to fail on existing file")
	}

	// --json reflects the written file and never exposes raw token.
	t.Setenv("AGENTBUS_WEB_TOKEN", "super-secret-token")
	code, out = captureStdout(t, func() int { return cmdConfig([]string{"--json"}) })
	if code != 0 {
		t.Fatalf("config --json exited %d", code)
	}
	if strings.Contains(out, "super-secret-token") {
		t.Fatalf("config --json leaked secret token: %s", out)
	}
	var payload struct {
		ConfigPath   string `json:"config_path"`
		ConfigExists bool   `json:"config_exists"`
		Web          struct {
			Enabled  bool   `json:"enabled"`
			UI       bool   `json:"ui"`
			Host     string `json:"host"`
			Port     int    `json:"port"`
			TokenSet bool   `json:"token_set"`
		} `json:"web"`
		Service struct {
			AutoStart bool `json:"autostart"`
		} `json:"service"`
	}
	if err := json.Unmarshal([]byte(out), &payload); err != nil {
		t.Fatalf("unmarshal config --json: %v\n%s", err, out)
	}
	if !payload.ConfigExists || payload.Web.Enabled || !payload.Web.UI || payload.Web.Port != 9090 || !payload.Web.TokenSet || !payload.Service.AutoStart {
		t.Fatalf("unexpected config --json payload: %+v", payload)
	}

	// --init --no-web-ui --no-autostart --force updates the file cleanly.
	code, _ = captureStdout(t, func() int { return cmdConfig([]string{"--init", "--no-web-ui", "--no-autostart", "--force"}) })
	if code != 0 {
		t.Fatalf("config --init --no-web-ui --no-autostart --force exited %d", code)
	}
	code, out = captureStdout(t, func() int { return cmdConfig([]string{"--json"}) })
	if code != 0 {
		t.Fatalf("config --json after force exited %d", code)
	}
	if err := json.Unmarshal([]byte(out), &payload); err != nil {
		t.Fatal(err)
	}
	if !payload.Web.Enabled || payload.Web.UI || payload.Service.AutoStart {
		t.Fatalf("expected enabled=true, ui=false, autostart=false after force: %+v", payload)
	}
}

func TestCmdConfigGitStyleReadWriteListUnset(t *testing.T) {
	clearConfigCLIEnv(t)
	userHome := t.TempDir()
	t.Setenv("HOME", userHome)
	t.Setenv("USERPROFILE", userHome)
	t.Setenv("AGENTBUS_HOME", filepath.Join(userHome, ".agentbus"))
	t.Setenv("AGENTBUS_NO_SERVICE_CONTROL", "1")

	// Default list prints all keys in key=value format.
	code, out := captureStdout(t, func() int { return cmdConfig([]string{"--list"}) })
	if code != 0 {
		t.Fatalf("config --list exited %d", code)
	}
	for _, want := range []string{
		"web.enabled=true",
		"web.ui=true",
		"web.host=127.0.0.1",
		"web.port=8787",
		"web.token=(not set)",
		"bus.idle_ttl=86400",
		"bus.subagent_idle_ttl=1800",
		"bus.busy_ttl=1200",
		"service.autostart=true",
	} {
		if !strings.Contains(out, want) {
			t.Fatalf("config --list missing %q:\n%s", want, out)
		}
	}

	// Default config overview prints subagent_idle_ttl under [bus].
	code, overview := captureStdout(t, func() int { return cmdConfig(nil) })
	if code != 0 || !strings.Contains(overview, "subagent_idle_ttl = 1800") {
		t.Fatalf("config overview missing subagent_idle_ttl: code=%d\n%s", code, overview)
	}

	// Positional single-key write: agentbus config web.port 9091
	code, out = captureStdout(t, func() int { return cmdConfig([]string{"web.port", "9091"}) })
	if code != 0 || !strings.Contains(out, "set web.port = 9091") {
		t.Fatalf("config web.port 9091: code=%d out=%q", code, out)
	}

	// Positional single-key read: agentbus config web.port
	code, out = captureStdout(t, func() int { return cmdConfig([]string{"web.port"}) })
	if code != 0 || strings.TrimSpace(out) != "9091" {
		t.Fatalf("config web.port: code=%d out=%q", code, out)
	}

	// --get with --show-origin reports file:<path>
	code, out = captureStdout(t, func() int { return cmdConfig([]string{"--get", "--show-origin", "web.port"}) })
	if code != 0 || !strings.Contains(out, "file:") || !strings.HasSuffix(strings.TrimSpace(out), "\t9091") {
		t.Fatalf("config --get --show-origin web.port: code=%d out=%q", code, out)
	}

	// Subcommand style: set / get / list / unset
	code, _ = captureStdout(t, func() int { return cmdConfig([]string{"set", "web.token", "top-secret"}) })
	if code != 0 {
		t.Fatalf("config set web.token exited %d", code)
	}
	code, out = captureStdout(t, func() int { return cmdConfig([]string{"get", "web.token"}) })
	if code != 0 || strings.TrimSpace(out) != "(set)" {
		t.Fatalf("config get web.token (masked): code=%d out=%q", code, out)
	}
	code, out = captureStdout(t, func() int { return cmdConfig([]string{"get", "--reveal", "web.token"}) })
	if code != 0 || strings.TrimSpace(out) != "top-secret" {
		t.Fatalf("config get --reveal web.token: code=%d out=%q", code, out)
	}
	code, out = captureStdout(t, func() int { return cmdConfig([]string{"list", "--show-origin"}) })
	if code != 0 || strings.Contains(out, "top-secret") || !strings.Contains(out, "web.token=(set)") {
		t.Fatalf("config list leaked or wrong:\n%s", out)
	}

	// Setting service.autostart syncs the sandboxed OS service automatically on default busHome.
	if runtime.GOOS == "linux" || runtime.GOOS == "darwin" || runtime.GOOS == "windows" {
		code, _ = captureStdout(t, func() int { return cmdConfig([]string{"service.autostart", "true"}) })
		if code != 0 {
			t.Fatalf("config service.autostart true exited %d", code)
		}
		st := service.Inspect(service.Options{UserHome: userHome, BusHome: filepath.Join(userHome, ".agentbus"), NoControl: true})
		if !st.Installed {
			t.Fatalf("expected OS service installed after config service.autostart true: %+v", st)
		}
		code, _ = captureStdout(t, func() int { return cmdConfig([]string{"service.autostart", "false"}) })
		if code != 0 {
			t.Fatalf("config service.autostart false exited %d", code)
		}
		st = service.Inspect(service.Options{UserHome: userHome, BusHome: filepath.Join(userHome, ".agentbus"), NoControl: true})
		if st.Installed {
			t.Fatalf("expected OS service removed after config service.autostart false: %+v", st)
		}
	}

	// Unset restores default value.
	code, out = captureStdout(t, func() int { return cmdConfig([]string{"--unset", "web.port"}) })
	if code != 0 || !strings.Contains(out, "unset web.port") {
		t.Fatalf("config --unset web.port: code=%d out=%q", code, out)
	}
	code, out = captureStdout(t, func() int { return cmdConfig([]string{"web.port"}) })
	if code != 0 || strings.TrimSpace(out) != "8787" {
		t.Fatalf("config web.port after unset: code=%d out=%q", code, out)
	}

	// Validation and flag conflict errors.
	if c := cmdConfig([]string{"web.port", "70000"}); c == 0 {
		t.Fatal("expected invalid port write to fail")
	}
	if c := cmdConfig([]string{"unknown.key"}); c == 0 {
		t.Fatal("expected unknown key read to fail")
	}
	if c := cmdConfig([]string{"--list", "--init"}); c == 0 {
		t.Fatal("expected conflicting --list --init to fail")
	}
}

func TestCmdServeAutostartDisabledExitsCleanly(t *testing.T) {
	clearConfigCLIEnv(t)
	home := t.TempDir()
	t.Setenv("AGENTBUS_HOME", home)
	t.Setenv("AGENTBUS_AUTOSTART", "0")

	if c := cmdServe([]string{"--autostart"}); c != 0 {
		t.Fatalf("serve --autostart with AGENTBUS_AUTOSTART=0 exited %d, want 0", c)
	}
	if client.Alive(home) {
		t.Fatal("serve --autostart should not have started daemon when autostart is disabled")
	}
}

func TestCmdHookWhenAutostartDisabledAndDaemonDown(t *testing.T) {
	clearConfigCLIEnv(t)
	home := t.TempDir()
	t.Setenv("AGENTBUS_HOME", home)
	t.Setenv("AGENTBUS_AUTOSTART", "0")
	t.Setenv("AGENTBUS_SESSION_ID", "sid:test-off")

	// Claude / ZCode SessionStart injects actionable startup hint without spawning daemon.
	code, out := captureStdinStdout(t, `{"hook_event_name":"SessionStart","session_id":"test-off","cwd":"/tmp"}`, func() int {
		return cmdHook(nil)
	})
	if code != 0 {
		t.Fatalf("SessionStart exited %d", code)
	}
	if !strings.Contains(out, "agentbus serve --detach") || !strings.Contains(out, "autostart disabled") {
		t.Fatalf("SessionStart missing startup hint:\n%s", out)
	}
	if client.Alive(home) {
		t.Fatal("SessionStart should not spawn daemon when autostart is disabled")
	}

	// Antigravity SessionStart injects startup hint via injectSteps.
	code, out = captureStdinStdout(t, `{"hookEventName":"SessionStart","conversationId":"agy-off","workspacePaths":["/tmp"]}`, func() int {
		return cmdHook(nil)
	})
	if code != 0 || !strings.Contains(out, "injectSteps") || !strings.Contains(out, "agentbus serve --detach") {
		t.Fatalf("Antigravity SessionStart unexpected: code=%d out=%q", code, out)
	}

	// Kimi UserPromptSubmit prints startup hint once without spawning daemon.
	code, out = captureStdinStdout(t, `{"hook_event_name":"UserPromptSubmit","session_id":"kimi-off","cwd":"/tmp","client_type":"kimi_code_cli"}`, func() int {
		return cmdHook(nil)
	})
	if code != 0 || !strings.Contains(out, "agentbus serve --detach") {
		t.Fatalf("Kimi first prompt missing startup hint: code=%d out=%q", code, out)
	}
	code, out = captureStdinStdout(t, `{"hook_event_name":"UserPromptSubmit","session_id":"kimi-off","cwd":"/tmp","client_type":"kimi_code_cli"}`, func() int {
		return cmdHook(nil)
	})
	if code != 0 || strings.TrimSpace(out) != "" {
		t.Fatalf("Kimi second prompt should stay silent: code=%d out=%q", code, out)
	}

	// Passive hooks (PostToolUse / Stop / SessionEnd) stay silent and never spawn daemon.
	for _, ev := range []string{"UserPromptSubmit", "PostToolUse", "Stop", "SessionEnd"} {
		code, out = captureStdinStdout(t, `{"hook_event_name":"`+ev+`","session_id":"test-off","cwd":"/tmp"}`, func() int {
			return cmdHook(nil)
		})
		if code != 0 || strings.TrimSpace(out) != "" {
			t.Fatalf("%s should be silent when autostart disabled: code=%d out=%q", ev, code, out)
		}
	}
	if client.Alive(home) {
		t.Fatal("passive hooks must not spawn daemon when autostart is disabled")
	}
}

func TestCmdServiceLifecycleSandboxed(t *testing.T) {
	if runtime.GOOS != "linux" && runtime.GOOS != "darwin" && runtime.GOOS != "windows" {
		t.Skip("unsupported OS")
	}
	clearConfigCLIEnv(t)
	userHome := t.TempDir()
	busHomeDir := filepath.Join(userHome, ".agentbus")
	t.Setenv("HOME", userHome)
	t.Setenv("USERPROFILE", userHome)
	t.Setenv("AGENTBUS_HOME", busHomeDir)
	t.Setenv("AGENTBUS_NO_SERVICE_CONTROL", "1")

	code, out := captureStdout(t, func() int { return cmdService([]string{"install", "--no-start", "--json"}) })
	if code != 0 {
		t.Fatalf("service install exited %d: %s", code, out)
	}
	code, out = captureStdout(t, func() int { return cmdService([]string{"status", "--json"}) })
	if code != 0 {
		t.Fatalf("service status exited %d: %s", code, out)
	}
	var st struct {
		AutostartConfig bool           `json:"autostart_config"`
		Service         service.Status `json:"service"`
	}
	if err := json.Unmarshal([]byte(out), &st); err != nil {
		t.Fatalf("unmarshal service status: %v\n%s", err, out)
	}
	if !st.AutostartConfig || !st.Service.Installed {
		t.Fatalf("expected installed after service install: %+v", st)
	}

	code, out = captureStdout(t, func() int { return cmdService([]string{"uninstall", "--json"}) })
	if code != 0 {
		t.Fatalf("service uninstall exited %d: %s", code, out)
	}
	code, out = captureStdout(t, func() int { return cmdService([]string{"status", "--json"}) })
	if code != 0 {
		t.Fatalf("service status after uninstall exited %d: %s", code, out)
	}
	if err := json.Unmarshal([]byte(out), &st); err != nil {
		t.Fatal(err)
	}
	if st.AutostartConfig || st.Service.Installed {
		t.Fatalf("expected disabled & uninstalled after service uninstall: %+v", st)
	}
}

func TestCmdServeFlagValidation(t *testing.T) {
	if c := cmdServe([]string{"--web", "--no-web"}); c == 0 {
		t.Fatal("expected --web + --no-web to fail")
	}
	if c := cmdServe([]string{"--web-ui", "--no-web-ui"}); c == 0 {
		t.Fatal("expected --web-ui + --no-web-ui to fail")
	}
	if c := cmdServe([]string{"--web-port", "70000"}); c == 0 {
		t.Fatal("expected --web-port 70000 to fail")
	}
}
