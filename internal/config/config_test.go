package config

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func clearEnv(t *testing.T) {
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
	} {
		t.Setenv(k, "")
	}
}

func TestLoadDefaultsWhenMissing(t *testing.T) {
	clearEnv(t)
	home := t.TempDir()
	cfg, err := Load(home)
	if err != nil {
		t.Fatalf("Load: %v", err)
	}
	if cfg.Exists {
		t.Fatal("expected Exists=false when config.toml does not exist")
	}
	if cfg.Path != filepath.Join(home, "config.toml") {
		t.Fatalf("Path = %q", cfg.Path)
	}
	if !cfg.Web.Enabled || !cfg.Web.UI || cfg.Web.Host != "127.0.0.1" || cfg.Web.Port != 8787 || cfg.Web.Token != "" {
		t.Fatalf("unexpected default Web config: %+v", cfg.Web)
	}
	if cfg.Bus.IdleTTLSeconds != DefaultIdleTTL || cfg.Bus.BusyTTLSeconds != DefaultBusyTTL {
		t.Fatalf("unexpected default Bus config: %+v", cfg.Bus)
	}
}

func TestLoadTOMLAndEnvPrecedence(t *testing.T) {
	clearEnv(t)
	home := t.TempDir()
	cfgPath := filepath.Join(home, "config.toml")
	content := "\uFEFF" + `# comment
[web]
enabled = false # disable server
ui = false
host = '127.0.0.2'
port = 9123
token = "file-secret\nline2"

[bus]
idle_ttl = 3600
busy_ttl = 600
`
	if err := os.WriteFile(cfgPath, []byte(content), 0o600); err != nil {
		t.Fatal(err)
	}

	cfg, err := Load(home)
	if err != nil {
		t.Fatalf("Load: %v", err)
	}
	if !cfg.Exists || cfg.Path != cfgPath {
		t.Fatalf("Exists=%v Path=%q", cfg.Exists, cfg.Path)
	}
	if cfg.Web.Enabled || cfg.Web.UI || cfg.Web.Host != "127.0.0.2" || cfg.Web.Port != 9123 || cfg.Web.Token != "file-secret\nline2" {
		t.Fatalf("unexpected TOML Web config: %+v", cfg.Web)
	}
	if cfg.Bus.IdleTTLSeconds != 3600 || cfg.Bus.BusyTTLSeconds != 600 {
		t.Fatalf("unexpected TOML Bus config: %+v", cfg.Bus)
	}

	// Environment variables override config.toml.
	t.Setenv("AGENTBUS_WEB", "true")
	t.Setenv("AGENTBUS_WEB_UI", "1")
	t.Setenv("AGENTBUS_WEB_HOST", "::1")
	t.Setenv("AGENTBUS_WEB_PORT", "18787")
	t.Setenv("AGENTBUS_WEB_TOKEN", "env-token")
	t.Setenv("AGENTBUS_IDLE_TTL", "0")
	t.Setenv("AGENTBUS_BUSY_TTL", "900")

	cfg2, err := Load(home)
	if err != nil {
		t.Fatalf("Load with env: %v", err)
	}
	if !cfg2.Web.Enabled || !cfg2.Web.UI || cfg2.Web.Host != "::1" || cfg2.Web.Port != 18787 || cfg2.Web.Token != "env-token" {
		t.Fatalf("env did not override Web config: %+v", cfg2.Web)
	}
	if cfg2.Bus.IdleTTLSeconds != 0 || cfg2.Bus.BusyTTLSeconds != 900 {
		t.Fatalf("env did not override Bus config: %+v", cfg2.Bus)
	}
}

func TestAgentbusConfigEnvOverridesPath(t *testing.T) {
	clearEnv(t)
	home := t.TempDir()
	custom := filepath.Join(t.TempDir(), "custom.toml")
	if err := os.WriteFile(custom, []byte("[web]\nenabled = false\nui = false\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("AGENTBUS_CONFIG", custom)

	cfg, err := Load(home)
	if err != nil {
		t.Fatalf("Load: %v", err)
	}
	if cfg.Path != custom || !cfg.Exists || cfg.Web.Enabled || cfg.Web.UI {
		t.Fatalf("unexpected config from AGENTBUS_CONFIG: %+v", cfg)
	}
}

func TestWriteDefaultAndOverwriteGuard(t *testing.T) {
	clearEnv(t)
	home := t.TempDir()
	opts := DefaultInitOptions()
	opts.WebEnabled = false
	opts.WebUI = false
	opts.WebHost = "localhost"
	opts.WebPort = 9001

	written, err := WriteDefault(home, "", opts, false)
	if err != nil {
		t.Fatalf("WriteDefault: %v", err)
	}
	if written != filepath.Join(home, "config.toml") {
		t.Fatalf("written = %q", written)
	}
	if _, err := WriteDefault(home, "", opts, false); err == nil {
		t.Fatal("expected error when overwriting without --force")
	}

	cfg, err := Load(home)
	if err != nil {
		t.Fatalf("Load generated config: %v", err)
	}
	if cfg.Web.Enabled || cfg.Web.UI || cfg.Web.Host != "localhost" || cfg.Web.Port != 9001 {
		t.Fatalf("round-trip mismatch: %+v", cfg.Web)
	}

	opts.WebEnabled = true
	opts.WebUI = true
	if _, err := WriteDefault(home, "", opts, true); err != nil {
		t.Fatalf("WriteDefault overwrite: %v", err)
	}
	cfg2, err := Load(home)
	if err != nil {
		t.Fatalf("Load overwritten config: %v", err)
	}
	if !cfg2.Web.Enabled || !cfg2.Web.UI {
		t.Fatalf("expected enabled=true, ui=true after overwrite: %+v", cfg2.Web)
	}
}

func TestInvalidTOMLErrors(t *testing.T) {
	clearEnv(t)
	cases := []struct {
		name string
		body string
		want string
	}{
		{"unclosed section", "[web\nenabled = false\n", "unclosed section"},
		{"missing equals", "[web]\nenabled\n", "expected key = value"},
		{"unterminated quote", "[web]\nhost = \"127.0.0.1\n", "unterminated"},
		{"bad port range", "[web]\nport = 70000\n", "web.port"},
		{"bad bool", "[web]\nenabled = \"maybe\"\n", "web.enabled"},
		{"unquoted bare string", "[web]\nhost = localhost\n", "wrap strings in quotes"},
		{"negative idle_ttl", "[bus]\nidle_ttl = -5\n", "bus.idle_ttl"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			home := t.TempDir()
			if err := os.WriteFile(filepath.Join(home, "config.toml"), []byte(tc.body), 0o600); err != nil {
				t.Fatal(err)
			}
			_, err := Load(home)
			if err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("err = %v, want substring %q", err, tc.want)
			}
		})
	}
}
