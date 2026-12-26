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
		"AGENTBUS_SUBAGENT_IDLE_TTL",
		"AGENTBUS_BUSY_TTL",
		"AGENTBUS_AUTOSTART",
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
	if cfg.Bus.IdleTTLSeconds != DefaultIdleTTL || cfg.Bus.SubagentIdleTTLSeconds != DefaultSubagentIdleTTL || cfg.Bus.BusyTTLSeconds != DefaultBusyTTL {
		t.Fatalf("unexpected default Bus config: %+v", cfg.Bus)
	}
	if !cfg.Service.AutoStart {
		t.Fatalf("expected default Service.AutoStart=true, got %+v", cfg.Service)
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
subagent_idle_ttl = 900
busy_ttl = 600

[service]
autostart = false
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
	if cfg.Bus.IdleTTLSeconds != 3600 || cfg.Bus.SubagentIdleTTLSeconds != 900 || cfg.Bus.BusyTTLSeconds != 600 {
		t.Fatalf("unexpected TOML Bus config: %+v", cfg.Bus)
	}
	if cfg.Service.AutoStart {
		t.Fatalf("expected TOML Service.AutoStart=false: %+v", cfg.Service)
	}

	// Environment variables override config.toml.
	t.Setenv("AGENTBUS_WEB", "true")
	t.Setenv("AGENTBUS_WEB_UI", "1")
	t.Setenv("AGENTBUS_WEB_HOST", "::1")
	t.Setenv("AGENTBUS_WEB_PORT", "18787")
	t.Setenv("AGENTBUS_WEB_TOKEN", "env-token")
	t.Setenv("AGENTBUS_IDLE_TTL", "0")
	t.Setenv("AGENTBUS_SUBAGENT_IDLE_TTL", "0")
	t.Setenv("AGENTBUS_BUSY_TTL", "900")
	t.Setenv("AGENTBUS_AUTOSTART", "1")

	cfg2, err := Load(home)
	if err != nil {
		t.Fatalf("Load with env: %v", err)
	}
	if !cfg2.Web.Enabled || !cfg2.Web.UI || cfg2.Web.Host != "::1" || cfg2.Web.Port != 18787 || cfg2.Web.Token != "env-token" {
		t.Fatalf("env did not override Web config: %+v", cfg2.Web)
	}
	if cfg2.Bus.IdleTTLSeconds != 0 || cfg2.Bus.SubagentIdleTTLSeconds != 0 || cfg2.Bus.BusyTTLSeconds != 900 {
		t.Fatalf("env did not override Bus config: %+v", cfg2.Bus)
	}
	if !cfg2.Service.AutoStart {
		t.Fatalf("env did not override Service.AutoStart: %+v", cfg2.Service)
	}
}

func TestAgentbusConfigEnvOverridesPath(t *testing.T) {
	clearEnv(t)
	home := t.TempDir()
	custom := filepath.Join(t.TempDir(), "custom.toml")
	if err := os.WriteFile(custom, []byte("[web]\nenabled = false\nui = false\n[service]\nautostart = false\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("AGENTBUS_CONFIG", custom)

	cfg, err := Load(home)
	if err != nil {
		t.Fatalf("Load: %v", err)
	}
	if cfg.Path != custom || !cfg.Exists || cfg.Web.Enabled || cfg.Web.UI || cfg.Service.AutoStart {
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
	opts.AutoStart = false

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
	if cfg.Web.Enabled || cfg.Web.UI || cfg.Web.Host != "localhost" || cfg.Web.Port != 9001 || cfg.Service.AutoStart {
		t.Fatalf("round-trip mismatch: %+v", cfg)
	}

	opts.WebEnabled = true
	opts.WebUI = true
	opts.AutoStart = true
	if _, err := WriteDefault(home, "", opts, true); err != nil {
		t.Fatalf("WriteDefault overwrite: %v", err)
	}
	cfg2, err := Load(home)
	if err != nil {
		t.Fatalf("Load overwritten config: %v", err)
	}
	if !cfg2.Web.Enabled || !cfg2.Web.UI || !cfg2.Service.AutoStart {
		t.Fatalf("expected enabled=true, ui=true, autostart=true after overwrite: %+v", cfg2)
	}
}

func TestSetGetUnsetPreservesCommentsAndOrigins(t *testing.T) {
	clearEnv(t)
	home := t.TempDir()

	// SetKey on missing file creates minimal config.toml with only that key.
	target, entry, err := SetKey(home, "", "web.port", "9090")
	if err != nil {
		t.Fatalf("SetKey web.port: %v", err)
	}
	if target != filepath.Join(home, "config.toml") {
		t.Fatalf("target = %q", target)
	}
	if entry.DisplayValue != "9090" || entry.OriginKind != "file" || !entry.InFile {
		t.Fatalf("unexpected entry: %+v", entry)
	}

	// Untouched keys still have origin=default.
	hostEntry, err := Get(home, "", "Web.Host", false)
	if err != nil {
		t.Fatalf("Get Web.Host: %v", err)
	}
	if hostEntry.Key != "web.host" || hostEntry.DisplayValue != DefaultWebHost || hostEntry.OriginKind != "default" {
		t.Fatalf("unexpected hostEntry: %+v", hostEntry)
	}

	// Add user comment and update/insert keys without destroying comments.
	raw, err := os.ReadFile(target)
	if err != nil {
		t.Fatal(err)
	}
	withComment := "# custom user note\n" + string(raw) + "# keep this web comment\n"
	if err := os.WriteFile(target, []byte(withComment), 0o600); err != nil {
		t.Fatal(err)
	}

	if _, _, err := SetKey(home, "", "web.enabled", "false"); err != nil {
		t.Fatalf("SetKey web.enabled: %v", err)
	}
	if _, _, err := SetKey(home, "", "service.autostart", "off"); err != nil {
		t.Fatalf("SetKey service.autostart: %v", err)
	}
	if _, _, err := SetKey(home, "", "web.port", "9191"); err != nil {
		t.Fatalf("update web.port: %v", err)
	}
	if _, _, err := SetKey(home, "", "web.token", "my-secret"); err != nil {
		t.Fatalf("SetKey web.token: %v", err)
	}

	after, err := os.ReadFile(target)
	if err != nil {
		t.Fatal(err)
	}
	text := string(after)
	for _, want := range []string{"# custom user note", "# keep this web comment", "port = 9191", "enabled = false", "[service]", "autostart = false"} {
		if !strings.Contains(text, want) {
			t.Fatalf("expected %q in config.toml:\n%s", want, text)
		}
	}
	if strings.Count(text, "port =") != 1 {
		t.Fatalf("duplicate port line in config.toml:\n%s", text)
	}

	// Secret masking vs reveal.
	tokMasked, err := Get(home, "", "web.token", false)
	if err != nil {
		t.Fatal(err)
	}
	if !tokMasked.TokenSet || tokMasked.DisplayValue != "(set)" || tokMasked.Value != nil {
		t.Fatalf("masked token entry leaked or wrong: %+v", tokMasked)
	}
	tokReveal, err := Get(home, "", "web.token", true)
	if err != nil {
		t.Fatal(err)
	}
	if tokReveal.DisplayValue != "my-secret" || tokReveal.Value != "my-secret" {
		t.Fatalf("revealed token wrong: %+v", tokReveal)
	}

	// Env override shows origin_kind=env while keeping in_file=true.
	t.Setenv("AGENTBUS_WEB_PORT", "19191")
	portEnv, err := Get(home, "", "web.port", false)
	if err != nil {
		t.Fatal(err)
	}
	if portEnv.DisplayValue != "19191" || portEnv.OriginKind != "env" || portEnv.Origin != "env:AGENTBUS_WEB_PORT" || !portEnv.InFile || !portEnv.EnvOverride {
		t.Fatalf("env override entry wrong: %+v", portEnv)
	}
	t.Setenv("AGENTBUS_WEB_PORT", "")

	// UnsetKey removes key from file and reverts to default.
	_, removed, reverted, err := UnsetKey(home, "", "web.port")
	if err != nil {
		t.Fatalf("UnsetKey: %v", err)
	}
	if !removed || reverted.DisplayValue != "8787" || reverted.OriginKind != "default" || reverted.InFile {
		t.Fatalf("unexpected unset result: removed=%v entry=%+v", removed, reverted)
	}
	// Second unset is idempotent no-op.
	_, removed2, _, err := UnsetKey(home, "", "web.port")
	if err != nil || removed2 {
		t.Fatalf("second unset: removed=%v err=%v", removed2, err)
	}
}

func TestSetKeysBatchAndValidation(t *testing.T) {
	clearEnv(t)
	home := t.TempDir()

	_, cfg, err := SetKeys(home, "", map[string]string{
		"web.host":              "localhost",
		"web.port":              "8899",
		"bus.idle_ttl":          "7200",
		"bus.subagent_idle_ttl": "600",
		"bus.busy_ttl":          "300",
		"service.autostart":     "false",
	}, nil)
	if err != nil {
		t.Fatalf("SetKeys: %v", err)
	}
	if cfg.Web.Host != "localhost" || cfg.Web.Port != 8899 || cfg.Bus.IdleTTLSeconds != 7200 || cfg.Bus.SubagentIdleTTLSeconds != 600 || cfg.Bus.BusyTTLSeconds != 300 || cfg.Service.AutoStart {
		t.Fatalf("unexpected batch config: %+v", cfg)
	}
	subEntry, err := Get(home, "", "bus.subagent_idle_ttl", false)
	if err != nil || subEntry.DisplayValue != "600" || !subEntry.RestartRequired || subEntry.EnvVar != "AGENTBUS_SUBAGENT_IDLE_TTL" {
		t.Fatalf("unexpected subagent_idle_ttl entry: %+v err=%v", subEntry, err)
	}

	// Validation failure must not modify file.
	if _, _, err := SetKeys(home, "", map[string]string{
		"web.port": "99999",
		"web.host": "0.0.0.0",
	}, nil); err == nil {
		t.Fatal("expected error for invalid port")
	}
	cfgAfter, err := Load(home)
	if err != nil {
		t.Fatal(err)
	}
	if cfgAfter.Web.Host != "localhost" || cfgAfter.Web.Port != 8899 {
		t.Fatalf("failed batch mutated config: %+v", cfgAfter.Web)
	}

	// Unknown key rejected cleanly.
	if _, _, err := SetKey(home, "", "foo.bar", "1"); err == nil || !strings.Contains(err.Error(), "unknown config key") {
		t.Fatalf("expected unknown config key error, got %v", err)
	}
	if _, err := Get(home, "", "foo.bar", false); err == nil || !strings.Contains(err.Error(), "unknown config key") {
		t.Fatalf("expected unknown config key error on Get, got %v", err)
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
		{"negative subagent_idle_ttl", "[bus]\nsubagent_idle_ttl = -1\n", "bus.subagent_idle_ttl"},
		{"bad autostart", "[service]\nautostart = \"nope\"\n", "service.autostart"},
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
