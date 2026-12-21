package main

import (
	"bytes"
	"encoding/json"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func captureStdout(t *testing.T, fn func() int) (int, string) {
	t.Helper()
	old := os.Stdout
	r, w, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	os.Stdout = w
	code := fn()
	_ = w.Close()
	os.Stdout = old
	var buf bytes.Buffer
	_, _ = io.Copy(&buf, r)
	_ = r.Close()
	return code, buf.String()
}

func TestCmdConfigInitAndInspect(t *testing.T) {
	home := t.TempDir()
	t.Setenv("AGENTBUS_HOME", home)
	for _, k := range []string{"AGENTBUS_CONFIG", "AGENTBUS_WEB", "AGENTBUS_WEB_UI", "AGENTBUS_WEB_HOST", "AGENTBUS_WEB_PORT", "AGENTBUS_WEB_TOKEN"} {
		t.Setenv(k, "")
	}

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
	}
	if err := json.Unmarshal([]byte(out), &payload); err != nil {
		t.Fatalf("unmarshal config --json: %v\n%s", err, out)
	}
	if !payload.ConfigExists || payload.Web.Enabled || !payload.Web.UI || payload.Web.Port != 9090 || !payload.Web.TokenSet {
		t.Fatalf("unexpected config --json payload: %+v", payload)
	}

	// --init --no-web-ui --force updates the file cleanly.
	code, _ = captureStdout(t, func() int { return cmdConfig([]string{"--init", "--no-web-ui", "--force"}) })
	if code != 0 {
		t.Fatalf("config --init --no-web-ui --force exited %d", code)
	}
	code, out = captureStdout(t, func() int { return cmdConfig([]string{"--json"}) })
	if code != 0 {
		t.Fatalf("config --json after force exited %d", code)
	}
	if err := json.Unmarshal([]byte(out), &payload); err != nil {
		t.Fatal(err)
	}
	if !payload.Web.Enabled || payload.Web.UI {
		t.Fatalf("expected enabled=true, ui=false after --no-web-ui: %+v", payload.Web)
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
