// Package config loads agentbus runtime configuration from an optional TOML
// file ($AGENTBUS_HOME/config.toml by default, override via AGENTBUS_CONFIG)
// and applies environment variable overrides.
//
// Precedence:
//
//	CLI flags > AGENTBUS_* environment variables > config.toml > defaults
package config

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"
)

const (
	DefaultWebHost = "127.0.0.1"
	DefaultWebPort = 8787
	DefaultIdleTTL = 24 * 3600
	DefaultBusyTTL = 1200
)

// WebConfig controls the optional local HTTP dashboard and A2A server.
type WebConfig struct {
	// Enabled controls whether the local HTTP server binds at all.
	Enabled bool `json:"enabled"`
	// UI controls whether the frontend dashboard HTML page is hosted at /.
	// When Enabled is true and UI is false, /api/* and /a2a/* stay active while
	// GET / returns 404.
	UI    bool   `json:"ui"`
	Host  string `json:"host"`
	Port  int    `json:"port"`
	Token string `json:"-"`
}

// BusConfig holds daemon session-liveness tuning knobs.
type BusConfig struct {
	IdleTTLSeconds int64 `json:"idle_ttl"`
	BusyTTLSeconds int64 `json:"busy_ttl"`
}

// Config is the resolved effective runtime configuration.
type Config struct {
	Path   string    `json:"path"`
	Exists bool      `json:"exists"`
	Web    WebConfig `json:"web"`
	Bus    BusConfig `json:"bus"`
}

// InitOptions customizes starter config.toml generation.
type InitOptions struct {
	WebEnabled bool
	WebUI      bool
	WebHost    string
	WebPort    int
}

// DefaultInitOptions returns starter defaults matching runtime defaults.
func DefaultInitOptions() InitOptions {
	return InitOptions{
		WebEnabled: true,
		WebUI:      true,
		WebHost:    DefaultWebHost,
		WebPort:    DefaultWebPort,
	}
}

// DefaultConfig returns the built-in default configuration for home.
func DefaultConfig(home string) Config {
	return Config{
		Path: DefaultPath(home),
		Web: WebConfig{
			Enabled: true,
			UI:      true,
			Host:    DefaultWebHost,
			Port:    DefaultWebPort,
		},
		Bus: BusConfig{
			IdleTTLSeconds: DefaultIdleTTL,
			BusyTTLSeconds: DefaultBusyTTL,
		},
	}
}

// DefaultPath returns the config file path for home, honoring AGENTBUS_CONFIG
// when set.
func DefaultPath(home string) string {
	if p := strings.TrimSpace(os.Getenv("AGENTBUS_CONFIG")); p != "" {
		return expandHome(p)
	}
	if home == "" {
		h, err := os.UserHomeDir()
		if err != nil {
			h = "."
		}
		home = filepath.Join(h, ".agentbus")
	}
	return filepath.Join(home, "config.toml")
}

func expandHome(p string) string {
	if p == "~" || strings.HasPrefix(p, "~/") || strings.HasPrefix(p, `~\`) {
		h, err := os.UserHomeDir()
		if err != nil {
			return p
		}
		if len(p) == 1 {
			return h
		}
		return filepath.Join(h, p[2:])
	}
	return p
}

// Load resolves configuration from home's default config path (or AGENTBUS_CONFIG)
// and overlays AGENTBUS_* environment variables.
func Load(home string) (Config, error) {
	return LoadPath(home, "")
}

// LoadPath resolves configuration from an explicit path (when non-empty) or the
// default path for home, then overlays AGENTBUS_* environment variables.
func LoadPath(home, explicitPath string) (Config, error) {
	cfg := DefaultConfig(home)
	cfgPath := cfg.Path
	if p := strings.TrimSpace(explicitPath); p != "" {
		cfgPath = expandHome(p)
	}
	cfg.Path = cfgPath

	data, err := os.ReadFile(cfgPath)
	if err != nil {
		if !errors.Is(err, os.ErrNotExist) {
			return Config{}, fmt.Errorf("read config file %s: %w", cfgPath, err)
		}
	} else {
		cfg.Exists = true
		parsed, err := parseTOML(string(data))
		if err != nil {
			return Config{}, fmt.Errorf("failed to parse config file %s: %w", cfgPath, err)
		}
		if err := applyTOML(&cfg, parsed); err != nil {
			return Config{}, fmt.Errorf("invalid config file %s: %w", cfgPath, err)
		}
	}

	if err := applyEnv(&cfg); err != nil {
		return Config{}, err
	}
	return cfg, nil
}

// ParseBool parses common boolean literals ("0"/"1", "true"/"false", "yes"/"no",
// "on"/"off", "enable"/"disable", "enabled"/"disabled").
func ParseBool(raw string) (bool, error) {
	switch strings.ToLower(strings.TrimSpace(raw)) {
	case "1", "true", "yes", "on", "enable", "enabled":
		return true, nil
	case "0", "false", "no", "off", "disable", "disabled":
		return false, nil
	default:
		return false, fmt.Errorf("invalid boolean value %q", raw)
	}
}

func applyTOML(cfg *Config, sections map[string]map[string]any) error {
	if webSec, ok := sections["web"]; ok {
		if v, exists := webSec["enabled"]; exists {
			b, err := toBool(v)
			if err != nil {
				return fmt.Errorf("web.enabled: %w", err)
			}
			cfg.Web.Enabled = b
		}
		if v, exists := webSec["ui"]; exists {
			b, err := toBool(v)
			if err != nil {
				return fmt.Errorf("web.ui: %w", err)
			}
			cfg.Web.UI = b
		}
		if v, exists := webSec["host"]; exists {
			s, ok := v.(string)
			if !ok {
				return fmt.Errorf("web.host must be a string")
			}
			if s = strings.TrimSpace(s); s != "" {
				cfg.Web.Host = s
			}
		}
		if v, exists := webSec["port"]; exists {
			p, err := toPort(v)
			if err != nil {
				return fmt.Errorf("web.port: %w", err)
			}
			cfg.Web.Port = p
		}
		if v, exists := webSec["token"]; exists {
			s, ok := v.(string)
			if !ok {
				return fmt.Errorf("web.token must be a string")
			}
			cfg.Web.Token = strings.TrimSpace(s)
		}
	}

	if busSec, ok := sections["bus"]; ok {
		if v, exists := busSec["idle_ttl"]; exists {
			n, err := toInt64(v)
			if err != nil || n < 0 {
				return fmt.Errorf("bus.idle_ttl must be an integer >= 0")
			}
			cfg.Bus.IdleTTLSeconds = n
		}
		if v, exists := busSec["busy_ttl"]; exists {
			n, err := toInt64(v)
			if err != nil || n <= 0 {
				return fmt.Errorf("bus.busy_ttl must be an integer > 0")
			}
			cfg.Bus.BusyTTLSeconds = n
		}
	}
	return nil
}

func applyEnv(cfg *Config) error {
	if raw := strings.TrimSpace(os.Getenv("AGENTBUS_WEB")); raw != "" {
		b, err := ParseBool(raw)
		if err != nil {
			return fmt.Errorf("AGENTBUS_WEB: %w", err)
		}
		cfg.Web.Enabled = b
	}
	if raw := strings.TrimSpace(os.Getenv("AGENTBUS_WEB_UI")); raw != "" {
		b, err := ParseBool(raw)
		if err != nil {
			return fmt.Errorf("AGENTBUS_WEB_UI: %w", err)
		}
		cfg.Web.UI = b
	}
	if raw := strings.TrimSpace(os.Getenv("AGENTBUS_WEB_HOST")); raw != "" {
		cfg.Web.Host = raw
	}
	if raw := strings.TrimSpace(os.Getenv("AGENTBUS_WEB_PORT")); raw != "" {
		p, err := strconv.Atoi(raw)
		if err != nil || p < 1 || p > 65535 {
			return fmt.Errorf("AGENTBUS_WEB_PORT: invalid port %q (expected 1-65535)", raw)
		}
		cfg.Web.Port = p
	}
	if raw := strings.TrimSpace(os.Getenv("AGENTBUS_WEB_TOKEN")); raw != "" {
		cfg.Web.Token = raw
	}
	if raw := strings.TrimSpace(os.Getenv("AGENTBUS_IDLE_TTL")); raw != "" {
		if n, err := strconv.ParseInt(raw, 10, 64); err == nil && n >= 0 {
			cfg.Bus.IdleTTLSeconds = n
		}
	}
	if raw := strings.TrimSpace(os.Getenv("AGENTBUS_BUSY_TTL")); raw != "" {
		if n, err := strconv.ParseInt(raw, 10, 64); err == nil && n > 0 {
			cfg.Bus.BusyTTLSeconds = n
		}
	}
	return nil
}

func toBool(v any) (bool, error) {
	switch x := v.(type) {
	case bool:
		return x, nil
	case int64:
		return x != 0, nil
	case string:
		return ParseBool(x)
	default:
		return false, fmt.Errorf("expected boolean")
	}
}

func toInt64(v any) (int64, error) {
	switch x := v.(type) {
	case int64:
		return x, nil
	case string:
		return strconv.ParseInt(strings.TrimSpace(x), 10, 64)
	default:
		return 0, fmt.Errorf("expected integer")
	}
}

func toPort(v any) (int, error) {
	n, err := toInt64(v)
	if err != nil || n < 1 || n > 65535 {
		return 0, fmt.Errorf("must be an integer between 1 and 65535")
	}
	return int(n), nil
}

// RenderDefault returns a documented starter config.toml.
func RenderDefault(opts InitOptions) string {
	host := strings.TrimSpace(opts.WebHost)
	if host == "" {
		host = DefaultWebHost
	}
	port := opts.WebPort
	if port < 1 || port > 65535 {
		port = DefaultWebPort
	}
	return fmt.Sprintf(`# agentbus configuration
# Precedence: CLI flags > AGENTBUS_* environment variables > this file > defaults

[web]
# Set enabled = false to disable the local HTTP server (dashboard + /api + /a2a) completely.
enabled = %t
# Set ui = false to disable hosting the frontend dashboard page at / while keeping /api and /a2a.
ui = %t
host = %q
port = %d
# token = ""  # optional bearer token for dashboard, /api/*, and /a2a/*

[bus]
# idle_ttl = %d  # seconds before idle sessions expire (0 disables)
# busy_ttl = %d   # seconds a working state stays valid without activity
`, opts.WebEnabled, opts.WebUI, host, port, DefaultIdleTTL, DefaultBusyTTL)
}

// WriteDefault creates a starter config.toml at targetPath (or the default
// path for home when targetPath is empty). Permissions are 0600 because the
// file may contain web.token.
func WriteDefault(home, targetPath string, opts InitOptions, overwrite bool) (string, error) {
	target := strings.TrimSpace(targetPath)
	if target == "" {
		target = DefaultPath(home)
	} else {
		target = expandHome(target)
	}
	if !overwrite {
		if _, err := os.Stat(target); err == nil {
			return "", fmt.Errorf("config file already exists: %s (pass --force to overwrite)", target)
		}
	}
	if err := os.MkdirAll(filepath.Dir(target), 0o700); err != nil {
		return "", err
	}
	if err := os.WriteFile(target, []byte(RenderDefault(opts)), 0o600); err != nil {
		return "", err
	}
	return target, nil
}

// parseTOML parses the practical TOML subset used by agentbus config files:
// [section] tables, string/bool/int key = value entries, and # comments.
func parseTOML(src string) (map[string]map[string]any, error) {
	src = strings.TrimPrefix(src, "\uFEFF")
	sections := map[string]map[string]any{"": {}}
	cur := ""

	lines := strings.Split(src, "\n")
	for i, rawLine := range lines {
		lineno := i + 1
		line := strings.TrimSpace(strings.TrimSuffix(rawLine, "\r"))
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		if strings.HasPrefix(line, "[") {
			closeIdx := strings.IndexByte(line, ']')
			if closeIdx < 0 {
				return nil, fmt.Errorf("line %d: unclosed section header", lineno)
			}
			rest := strings.TrimSpace(line[closeIdx+1:])
			if rest != "" && !strings.HasPrefix(rest, "#") {
				return nil, fmt.Errorf("line %d: unexpected trailing characters after section header", lineno)
			}
			sec := strings.TrimSpace(line[1:closeIdx])
			if sec == "" {
				return nil, fmt.Errorf("line %d: empty section name", lineno)
			}
			if _, ok := sections[sec]; !ok {
				sections[sec] = map[string]any{}
			}
			cur = sec
			continue
		}
		eq := strings.IndexByte(line, '=')
		if eq < 0 {
			return nil, fmt.Errorf("line %d: expected key = value", lineno)
		}
		key := strings.TrimSpace(line[:eq])
		key = strings.Trim(key, `"'`)
		if key == "" {
			return nil, fmt.Errorf("line %d: empty key", lineno)
		}
		valRaw := strings.TrimSpace(line[eq+1:])
		if valRaw == "" {
			return nil, fmt.Errorf("line %d: missing value for %q", lineno, key)
		}
		val, err := parseTOMLValue(valRaw)
		if err != nil {
			return nil, fmt.Errorf("line %d (%s): %w", lineno, key, err)
		}
		sections[cur][key] = val
	}
	return sections, nil
}

func parseTOMLValue(raw string) (any, error) {
	if raw[0] == '"' {
		var b strings.Builder
		escaped := false
		for i := 1; i < len(raw); i++ {
			ch := raw[i]
			if escaped {
				switch ch {
				case '"', '\\':
					b.WriteByte(ch)
				case 'n':
					b.WriteByte('\n')
				case 'r':
					b.WriteByte('\r')
				case 't':
					b.WriteByte('\t')
				default:
					return nil, fmt.Errorf("invalid escape sequence \\%c", ch)
				}
				escaped = false
				continue
			}
			if ch == '\\' {
				escaped = true
				continue
			}
			if ch == '"' {
				rest := strings.TrimSpace(raw[i+1:])
				if rest != "" && !strings.HasPrefix(rest, "#") {
					return nil, fmt.Errorf("unexpected trailing characters after string")
				}
				return b.String(), nil
			}
			b.WriteByte(ch)
		}
		return nil, fmt.Errorf("unterminated double-quoted string")
	}

	if raw[0] == '\'' {
		end := strings.IndexByte(raw[1:], '\'')
		if end < 0 {
			return nil, fmt.Errorf("unterminated single-quoted string")
		}
		rest := strings.TrimSpace(raw[end+2:])
		if rest != "" && !strings.HasPrefix(rest, "#") {
			return nil, fmt.Errorf("unexpected trailing characters after string")
		}
		return raw[1 : end+1], nil
	}

	if hash := strings.IndexByte(raw, '#'); hash >= 0 {
		raw = strings.TrimSpace(raw[:hash])
	}
	if raw == "" {
		return nil, fmt.Errorf("empty value")
	}
	switch strings.ToLower(raw) {
	case "true":
		return true, nil
	case "false":
		return false, nil
	}
	cleaned := strings.ReplaceAll(raw, "_", "")
	if n, err := strconv.ParseInt(cleaned, 10, 64); err == nil {
		return n, nil
	}
	return nil, fmt.Errorf("invalid value %q (wrap strings in quotes)", raw)
}
