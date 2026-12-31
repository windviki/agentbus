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
	"sort"
	"strconv"
	"strings"
)

const (
	DefaultWebHost            = "127.0.0.1"
	DefaultWebPort            = 8787
	DefaultIdleTTL            = 24 * 3600
	DefaultSubagentIdleTTL    = 1800
	DefaultBusyTTL            = 1200
	DefaultAutoStart          = true
	DefaultControlAllowPeer   = false
	DefaultControlMaxSpawnDep = 1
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
	IdleTTLSeconds         int64 `json:"idle_ttl"`
	SubagentIdleTTLSeconds int64 `json:"subagent_idle_ttl"`
	BusyTTLSeconds         int64 `json:"busy_ttl"`
}

// ServiceConfig controls platform background auto-start service behavior.
type ServiceConfig struct {
	// AutoStart controls whether agentbus registers/uses the OS login
	// auto-start service (systemd --user on Linux, launchd LaunchAgent on
	// macOS, HKCU Run on Windows). When false, passive hooks will not spawn
	// the daemon automatically; agents start it on demand or via
	// `agentbus serve --detach`.
	AutoStart bool `json:"autostart"`
}

// ControlConfig guards session lifecycle orchestration (halt/pause/resume/spawn).
type ControlConfig struct {
	// AllowPeer allows agent sessions (not only human callers) to issue
	// control and spawn operations. Defaults to false (human-only).
	AllowPeer bool `json:"allow_peer"`
	// MaxSpawnDepth bounds nested peer-initiated spawns when AllowPeer is true.
	MaxSpawnDepth int `json:"max_spawn_depth"`
}

// Config is the resolved effective runtime configuration.
type Config struct {
	Path    string        `json:"path"`
	Exists  bool          `json:"exists"`
	Web     WebConfig     `json:"web"`
	Bus     BusConfig     `json:"bus"`
	Service ServiceConfig `json:"service"`
	Control ControlConfig `json:"control"`
}

// InitOptions customizes starter config.toml generation.
type InitOptions struct {
	WebEnabled bool
	WebUI      bool
	WebHost    string
	WebPort    int
	AutoStart  bool
}

// Entry describes one resolved configuration item, its source, and metadata.
type Entry struct {
	Key             string `json:"key"`
	Section         string `json:"section"`
	Field           string `json:"field"`
	Type            string `json:"type"`
	Value           any    `json:"value,omitempty"`
	DisplayValue    string `json:"display_value"`
	DefaultValue    any    `json:"default_value"`
	Origin          string `json:"origin"`
	OriginKind      string `json:"origin_kind"`
	EnvVar          string `json:"env_var"`
	EnvOverride     bool   `json:"env_override"`
	InFile          bool   `json:"in_file"`
	Secret          bool   `json:"secret,omitempty"`
	TokenSet        bool   `json:"token_set,omitempty"`
	RestartRequired bool   `json:"restart_required"`
	Description     string `json:"description"`
}

type keySpec struct {
	key             string
	section         string
	field           string
	typ             string
	defaultVal      any
	envVar          string
	secret          bool
	restartRequired bool
	description     string
}

var schema = []keySpec{
	{
		key:             "web.enabled",
		section:         "web",
		field:           "enabled",
		typ:             "bool",
		defaultVal:      true,
		envVar:          "AGENTBUS_WEB",
		restartRequired: true,
		description:     "Enable local HTTP server (dashboard + /api + /a2a)",
	},
	{
		key:             "web.ui",
		section:         "web",
		field:           "ui",
		typ:             "bool",
		defaultVal:      true,
		envVar:          "AGENTBUS_WEB_UI",
		restartRequired: true,
		description:     "Host frontend dashboard HTML page at /",
	},
	{
		key:             "web.host",
		section:         "web",
		field:           "host",
		typ:             "string",
		defaultVal:      DefaultWebHost,
		envVar:          "AGENTBUS_WEB_HOST",
		restartRequired: true,
		description:     "Bind host for the local HTTP server",
	},
	{
		key:             "web.port",
		section:         "web",
		field:           "port",
		typ:             "int",
		defaultVal:      DefaultWebPort,
		envVar:          "AGENTBUS_WEB_PORT",
		restartRequired: true,
		description:     "Bind port for the local HTTP server (1-65535)",
	},
	{
		key:             "web.token",
		section:         "web",
		field:           "token",
		typ:             "string",
		defaultVal:      "",
		envVar:          "AGENTBUS_WEB_TOKEN",
		secret:          true,
		restartRequired: true,
		description:     "Optional bearer token for dashboard, /api/*, and /a2a/*",
	},
	{
		key:             "bus.idle_ttl",
		section:         "bus",
		field:           "idle_ttl",
		typ:             "int",
		defaultVal:      int64(DefaultIdleTTL),
		envVar:          "AGENTBUS_IDLE_TTL",
		restartRequired: true,
		description:     "Seconds before idle sessions expire (0 disables)",
	},
	{
		key:             "bus.subagent_idle_ttl",
		section:         "bus",
		field:           "subagent_idle_ttl",
		typ:             "int",
		defaultVal:      int64(DefaultSubagentIdleTTL),
		envVar:          "AGENTBUS_SUBAGENT_IDLE_TTL",
		restartRequired: true,
		description:     "Seconds before idle subagent sessions expire (0 disables)",
	},
	{
		key:             "bus.busy_ttl",
		section:         "bus",
		field:           "busy_ttl",
		typ:             "int",
		defaultVal:      int64(DefaultBusyTTL),
		envVar:          "AGENTBUS_BUSY_TTL",
		restartRequired: true,
		description:     "Seconds a working state stays valid without activity (> 0)",
	},
	{
		key:             "service.autostart",
		section:         "service",
		field:           "autostart",
		typ:             "bool",
		defaultVal:      DefaultAutoStart,
		envVar:          "AGENTBUS_AUTOSTART",
		restartRequired: false,
		description:     "Enable platform login auto-start service (systemd / launchd / Windows Run)",
	},
	{
		key:             "control.allow_peer",
		section:         "control",
		field:           "allow_peer",
		typ:             "bool",
		defaultVal:      DefaultControlAllowPeer,
		envVar:          "AGENTBUS_ALLOW_PEER_CONTROL",
		restartRequired: false,
		description:     "Allow agent sessions (in addition to humans) to run halt/pause/resume/spawn",
	},
	{
		key:             "control.max_spawn_depth",
		section:         "control",
		field:           "max_spawn_depth",
		typ:             "int",
		defaultVal:      DefaultControlMaxSpawnDep,
		envVar:          "AGENTBUS_MAX_SPAWN_DEPTH",
		restartRequired: false,
		description:     "Maximum nesting depth allowed for peer-initiated spawns when control.allow_peer is true",
	},
}

var schemaByKey = func() map[string]keySpec {
	m := make(map[string]keySpec, len(schema))
	for _, s := range schema {
		m[s.key] = s
	}
	return m
}()

// Keys returns all supported configuration keys in canonical display order.
func Keys() []string {
	out := make([]string, len(schema))
	for i, s := range schema {
		out[i] = s.key
	}
	return out
}

// NormalizeKey resolves a configuration key (case-insensitively) to its
// canonical dotted form.
func NormalizeKey(raw string) (string, bool) {
	k := strings.ToLower(strings.TrimSpace(raw))
	if spec, ok := schemaByKey[k]; ok {
		return spec.key, true
	}
	return "", false
}

// UnknownKeyError formats a helpful error for an unrecognized config key.
func UnknownKeyError(raw string) error {
	return fmt.Errorf("unknown config key %q (valid keys: %s)", raw, strings.Join(Keys(), ", "))
}

// DefaultInitOptions returns starter defaults matching runtime defaults.
func DefaultInitOptions() InitOptions {
	return InitOptions{
		WebEnabled: true,
		WebUI:      true,
		WebHost:    DefaultWebHost,
		WebPort:    DefaultWebPort,
		AutoStart:  DefaultAutoStart,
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
			IdleTTLSeconds:         DefaultIdleTTL,
			SubagentIdleTTLSeconds: DefaultSubagentIdleTTL,
			BusyTTLSeconds:         DefaultBusyTTL,
		},
		Service: ServiceConfig{
			AutoStart: DefaultAutoStart,
		},
		Control: ControlConfig{
			AllowPeer:     DefaultControlAllowPeer,
			MaxSpawnDepth: DefaultControlMaxSpawnDep,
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

// ResolvePath returns explicitPath (expanded) when non-empty, or DefaultPath(home).
func ResolvePath(home, explicitPath string) string {
	if p := strings.TrimSpace(explicitPath); p != "" {
		return expandHome(p)
	}
	return DefaultPath(home)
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
	cfg, _, _, err := loadDetailed(home, explicitPath)
	return cfg, err
}

func loadDetailed(home, explicitPath string) (Config, map[string]bool, map[string]bool, error) {
	cfg := DefaultConfig(home)
	cfg.Path = ResolvePath(home, explicitPath)
	inFile := map[string]bool{}
	fromEnv := map[string]bool{}

	data, err := os.ReadFile(cfg.Path)
	if err != nil {
		if !errors.Is(err, os.ErrNotExist) {
			return Config{}, nil, nil, fmt.Errorf("read config file %s: %w", cfg.Path, err)
		}
	} else {
		cfg.Exists = true
		parsed, err := parseTOML(string(data))
		if err != nil {
			return Config{}, nil, nil, fmt.Errorf("failed to parse config file %s: %w", cfg.Path, err)
		}
		if err := applyTOML(&cfg, parsed, inFile); err != nil {
			return Config{}, nil, nil, fmt.Errorf("invalid config file %s: %w", cfg.Path, err)
		}
	}

	if err := applyEnv(&cfg, fromEnv); err != nil {
		return Config{}, nil, nil, err
	}
	return cfg, inFile, fromEnv, nil
}

// Entries resolves configuration and returns per-key entries with origins and
// metadata. When revealSecrets is false, secret keys omit raw values.
func Entries(home, explicitPath string, revealSecrets bool) (Config, []Entry, error) {
	cfg, inFile, fromEnv, err := loadDetailed(home, explicitPath)
	if err != nil {
		return Config{}, nil, err
	}
	entries := make([]Entry, 0, len(schema))
	for _, spec := range schema {
		entries = append(entries, buildEntry(cfg, spec, inFile[spec.key], fromEnv[spec.key], revealSecrets))
	}
	return cfg, entries, nil
}

// Get resolves one configuration key and returns its Entry.
func Get(home, explicitPath, key string, revealSecrets bool) (Entry, error) {
	canon, ok := NormalizeKey(key)
	if !ok {
		return Entry{}, UnknownKeyError(key)
	}
	cfg, inFile, fromEnv, err := loadDetailed(home, explicitPath)
	if err != nil {
		return Entry{}, err
	}
	return buildEntry(cfg, schemaByKey[canon], inFile[canon], fromEnv[canon], revealSecrets), nil
}

func buildEntry(cfg Config, spec keySpec, inFile, envOverride, revealSecrets bool) Entry {
	originKind := "default"
	origin := "default"
	if inFile {
		originKind = "file"
		origin = "file:" + cfg.Path
	}
	if envOverride {
		originKind = "env"
		origin = "env:" + spec.envVar
	}

	e := Entry{
		Key:             spec.key,
		Section:         spec.section,
		Field:           spec.field,
		Type:            spec.typ,
		DefaultValue:    spec.defaultVal,
		Origin:          origin,
		OriginKind:      originKind,
		EnvVar:          spec.envVar,
		EnvOverride:     envOverride,
		InFile:          inFile,
		Secret:          spec.secret,
		RestartRequired: spec.restartRequired,
		Description:     spec.description,
	}

	switch spec.key {
	case "web.enabled":
		e.Value = cfg.Web.Enabled
		e.DisplayValue = strconv.FormatBool(cfg.Web.Enabled)
	case "web.ui":
		e.Value = cfg.Web.UI
		e.DisplayValue = strconv.FormatBool(cfg.Web.UI)
	case "web.host":
		e.Value = cfg.Web.Host
		e.DisplayValue = cfg.Web.Host
	case "web.port":
		e.Value = cfg.Web.Port
		e.DisplayValue = strconv.Itoa(cfg.Web.Port)
	case "web.token":
		e.TokenSet = cfg.Web.Token != ""
		if revealSecrets {
			e.Value = cfg.Web.Token
			e.DisplayValue = cfg.Web.Token
		} else {
			if e.TokenSet {
				e.DisplayValue = "(set)"
			} else {
				e.DisplayValue = "(not set)"
			}
		}
	case "bus.idle_ttl":
		e.Value = cfg.Bus.IdleTTLSeconds
		e.DisplayValue = strconv.FormatInt(cfg.Bus.IdleTTLSeconds, 10)
	case "bus.subagent_idle_ttl":
		e.Value = cfg.Bus.SubagentIdleTTLSeconds
		e.DisplayValue = strconv.FormatInt(cfg.Bus.SubagentIdleTTLSeconds, 10)
	case "bus.busy_ttl":
		e.Value = cfg.Bus.BusyTTLSeconds
		e.DisplayValue = strconv.FormatInt(cfg.Bus.BusyTTLSeconds, 10)
	case "service.autostart":
		e.Value = cfg.Service.AutoStart
		e.DisplayValue = strconv.FormatBool(cfg.Service.AutoStart)
	case "control.allow_peer":
		e.Value = cfg.Control.AllowPeer
		e.DisplayValue = strconv.FormatBool(cfg.Control.AllowPeer)
	case "control.max_spawn_depth":
		e.Value = cfg.Control.MaxSpawnDepth
		e.DisplayValue = strconv.Itoa(cfg.Control.MaxSpawnDepth)
	}
	return e
}

// ValidateValue validates a raw string value for key and returns its typed Go
// value, formatted TOML literal, and normalized display value.
func ValidateValue(key, raw string) (typed any, tomlLiteral string, display string, err error) {
	canon, ok := NormalizeKey(key)
	if !ok {
		return nil, "", "", UnknownKeyError(key)
	}
	switch canon {
	case "web.enabled", "web.ui", "service.autostart", "control.allow_peer":
		b, err := ParseBool(raw)
		if err != nil {
			return nil, "", "", fmt.Errorf("%s: %w", canon, err)
		}
		s := strconv.FormatBool(b)
		return b, s, s, nil
	case "web.host":
		h := strings.TrimSpace(raw)
		if h == "" {
			return nil, "", "", fmt.Errorf("%s must not be empty", canon)
		}
		if strings.ContainsAny(h, " \t\r\n") {
			return nil, "", "", fmt.Errorf("%s must not contain whitespace", canon)
		}
		return h, formatTOMLString(h), h, nil
	case "web.port":
		p, err := toPort(strings.TrimSpace(raw))
		if err != nil {
			return nil, "", "", fmt.Errorf("%s: %w", canon, err)
		}
		s := strconv.Itoa(p)
		return p, s, s, nil
	case "web.token":
		tok := strings.TrimSpace(raw)
		if strings.ContainsAny(tok, "\r\n") {
			return nil, "", "", fmt.Errorf("%s must be a single line", canon)
		}
		disp := "(not set)"
		if tok != "" {
			disp = "(set)"
		}
		return tok, formatTOMLString(tok), disp, nil
	case "bus.idle_ttl", "bus.subagent_idle_ttl":
		n, err := toInt64(strings.TrimSpace(raw))
		if err != nil || n < 0 {
			return nil, "", "", fmt.Errorf("%s must be an integer >= 0", canon)
		}
		s := strconv.FormatInt(n, 10)
		return n, s, s, nil
	case "bus.busy_ttl":
		n, err := toInt64(strings.TrimSpace(raw))
		if err != nil || n <= 0 {
			return nil, "", "", fmt.Errorf("%s must be an integer > 0", canon)
		}
		s := strconv.FormatInt(n, 10)
		return n, s, s, nil
	case "control.max_spawn_depth":
		n, err := toInt64(strings.TrimSpace(raw))
		if err != nil || n < 0 || n > 16 {
			return nil, "", "", fmt.Errorf("%s must be an integer between 0 and 16", canon)
		}
		s := strconv.FormatInt(n, 10)
		return int(n), s, s, nil
	default:
		return nil, "", "", UnknownKeyError(key)
	}
}

// SetKey validates and writes a single key into config.toml atomically,
// preserving existing comments and unrelated entries.
func SetKey(home, explicitPath, key, rawVal string) (string, Entry, error) {
	canon, ok := NormalizeKey(key)
	if !ok {
		return "", Entry{}, UnknownKeyError(key)
	}
	target, _, err := SetKeys(home, explicitPath, map[string]string{canon: rawVal}, nil)
	if err != nil {
		return "", Entry{}, err
	}
	entry, err := Get(home, explicitPath, canon, false)
	if err != nil {
		return "", Entry{}, err
	}
	return target, entry, nil
}

// UnsetKey removes a single key from config.toml (falling back to default).
// If the file or key does not exist, removed is false and err is nil.
func UnsetKey(home, explicitPath, key string) (string, bool, Entry, error) {
	canon, ok := NormalizeKey(key)
	if !ok {
		return "", false, Entry{}, UnknownKeyError(key)
	}
	target := ResolvePath(home, explicitPath)
	rawBytes, err := os.ReadFile(target)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			entry, getErr := Get(home, explicitPath, canon, false)
			return target, false, entry, getErr
		}
		return "", false, Entry{}, fmt.Errorf("read config file %s: %w", target, err)
	}
	if _, err := parseTOML(string(rawBytes)); err != nil {
		return "", false, Entry{}, fmt.Errorf("failed to parse config file %s: %w", target, err)
	}

	spec := schemaByKey[canon]
	updated, removed := editTOMLRemove(string(rawBytes), spec.section, spec.field)
	if removed {
		if err := validateAndWriteTOML(target, updated); err != nil {
			return "", false, Entry{}, err
		}
	}
	entry, err := Get(home, explicitPath, canon, false)
	if err != nil {
		return "", removed, Entry{}, err
	}
	return target, removed, entry, nil
}

// SetKeys validates and applies a batch of key assignments and unsets to
// config.toml in one atomic write.
func SetKeys(home, explicitPath string, updates map[string]string, unsets []string) (string, Config, error) {
	target := ResolvePath(home, explicitPath)

	// Validate all requested keys and values up front before touching disk.
	type plannedUpdate struct {
		spec    keySpec
		literal string
	}
	var toSet []plannedUpdate
	setKeys := map[string]bool{}
	if len(updates) > 0 {
		keys := make([]string, 0, len(updates))
		for k := range updates {
			keys = append(keys, k)
		}
		sort.Strings(keys)
		for _, k := range keys {
			canon, ok := NormalizeKey(k)
			if !ok {
				return "", Config{}, UnknownKeyError(k)
			}
			_, lit, _, err := ValidateValue(canon, updates[k])
			if err != nil {
				return "", Config{}, err
			}
			toSet = append(toSet, plannedUpdate{spec: schemaByKey[canon], literal: lit})
			setKeys[canon] = true
		}
	}
	var toUnset []keySpec
	for _, k := range unsets {
		canon, ok := NormalizeKey(k)
		if !ok {
			return "", Config{}, UnknownKeyError(k)
		}
		if setKeys[canon] {
			continue
		}
		toUnset = append(toUnset, schemaByKey[canon])
	}

	var src string
	existed := false
	data, err := os.ReadFile(target)
	if err != nil {
		if !errors.Is(err, os.ErrNotExist) {
			return "", Config{}, fmt.Errorf("read config file %s: %w", target, err)
		}
	} else {
		existed = true
		src = string(data)
		if _, err := parseTOML(src); err != nil {
			return "", Config{}, fmt.Errorf("failed to parse config file %s: %w", target, err)
		}
	}

	if !existed {
		if len(toSet) == 0 {
			cfg, err := LoadPath(home, explicitPath)
			return target, cfg, err
		}
		src = "# agentbus configuration\n# Precedence: CLI flags > AGENTBUS_* environment variables > this file > defaults\n"
	}

	changed := !existed && len(toSet) > 0
	for _, u := range toUnset {
		next, removed := editTOMLRemove(src, u.section, u.field)
		if removed {
			src = next
			changed = true
		}
	}
	// Preserve canonical schema ordering when adding new keys.
	sort.Slice(toSet, func(i, j int) bool {
		return schemaOrder(toSet[i].spec.key) < schemaOrder(toSet[j].spec.key)
	})
	for _, u := range toSet {
		next := editTOMLUpsert(src, u.spec.section, u.spec.field, u.literal)
		if next != src {
			src = next
			changed = true
		}
	}

	if changed {
		if err := validateAndWriteTOML(target, src); err != nil {
			return "", Config{}, err
		}
	}
	cfg, err := LoadPath(home, explicitPath)
	return target, cfg, err
}

func schemaOrder(key string) int {
	for i, s := range schema {
		if s.key == key {
			return i
		}
	}
	return len(schema)
}

func validateAndWriteTOML(target, content string) error {
	parsed, err := parseTOML(content)
	if err != nil {
		return fmt.Errorf("internal error validating config: %w", err)
	}
	checkCfg := DefaultConfig(filepath.Dir(target))
	if err := applyTOML(&checkCfg, parsed, nil); err != nil {
		return fmt.Errorf("invalid config: %w", err)
	}
	if err := os.MkdirAll(filepath.Dir(target), 0o700); err != nil {
		return err
	}
	return writeFileAtomic(target, []byte(content), 0o600)
}

func writeFileAtomic(path string, data []byte, perm os.FileMode) error {
	dir := filepath.Dir(path)
	f, err := os.CreateTemp(dir, ".config-*.tmp")
	if err != nil {
		return err
	}
	tmp := f.Name()
	if _, err := f.Write(data); err != nil {
		_ = f.Close()
		_ = os.Remove(tmp)
		return err
	}
	if err := f.Chmod(perm); err != nil {
		_ = f.Close()
		_ = os.Remove(tmp)
		return err
	}
	if err := f.Close(); err != nil {
		_ = os.Remove(tmp)
		return err
	}
	if err := os.Rename(tmp, path); err != nil {
		_ = os.Remove(tmp)
		return err
	}
	return nil
}

func formatTOMLString(s string) string {
	var b strings.Builder
	b.Grow(len(s) + 2)
	b.WriteByte('"')
	for i := 0; i < len(s); i++ {
		switch s[i] {
		case '\\':
			b.WriteString(`\\`)
		case '"':
			b.WriteString(`\"`)
		case '\n':
			b.WriteString(`\n`)
		case '\r':
			b.WriteString(`\r`)
		case '\t':
			b.WriteString(`\t`)
		default:
			b.WriteByte(s[i])
		}
	}
	b.WriteByte('"')
	return b.String()
}

func parseSectionHeader(trimmed string) (string, bool) {
	if !strings.HasPrefix(trimmed, "[") {
		return "", false
	}
	closeIdx := strings.IndexByte(trimmed, ']')
	if closeIdx < 0 {
		return "", false
	}
	rest := strings.TrimSpace(trimmed[closeIdx+1:])
	if rest != "" && !strings.HasPrefix(rest, "#") {
		return "", false
	}
	sec := strings.TrimSpace(trimmed[1:closeIdx])
	return sec, sec != ""
}

func parseLineKey(trimmed string) (string, bool) {
	if trimmed == "" || strings.HasPrefix(trimmed, "#") || strings.HasPrefix(trimmed, "[") {
		return "", false
	}
	eq := strings.IndexByte(trimmed, '=')
	if eq < 0 {
		return "", false
	}
	k := strings.Trim(strings.TrimSpace(trimmed[:eq]), `"'`)
	return k, k != ""
}

func editTOMLUpsert(src, section, field, literal string) string {
	hadBOM := strings.HasPrefix(src, "\uFEFF")
	body := strings.TrimPrefix(src, "\uFEFF")
	body = strings.ReplaceAll(body, "\r\n", "\n")
	lines := strings.Split(body, "\n")
	if len(lines) > 0 && lines[len(lines)-1] == "" {
		lines = lines[:len(lines)-1]
	}

	assignLine := field + " = " + literal
	curSec := ""
	secFound := false
	secStart := -1
	secEnd := len(lines)
	replaced := false

	out := make([]string, 0, len(lines)+4)
	for i, line := range lines {
		trimmed := strings.TrimSpace(line)
		if sec, ok := parseSectionHeader(trimmed); ok {
			if curSec == section && secEnd == len(lines) {
				secEnd = len(out)
			}
			curSec = sec
			if sec == section && !secFound {
				secFound = true
				secStart = len(out)
			}
			out = append(out, line)
			continue
		}
		if curSec == section {
			if k, ok := parseLineKey(trimmed); ok && strings.EqualFold(k, field) {
				if !replaced {
					out = append(out, assignLine)
					replaced = true
				}
				// Drop duplicate assignments for the same key inside the section.
				continue
			}
		}
		_ = i
		out = append(out, line)
	}

	if !replaced {
		if secFound {
			// Insert right after the last non-blank line inside [section].
			insertAt := secEnd
			for insertAt > secStart+1 && strings.TrimSpace(out[insertAt-1]) == "" {
				insertAt--
			}
			tail := append([]string{assignLine}, out[insertAt:]...)
			out = append(out[:insertAt], tail...)
		} else {
			if len(out) > 0 && strings.TrimSpace(out[len(out)-1]) != "" {
				out = append(out, "")
			}
			out = append(out, "["+section+"]", assignLine)
		}
	}

	res := strings.Join(out, "\n") + "\n"
	if hadBOM {
		res = "\uFEFF" + res
	}
	return res
}

func editTOMLRemove(src, section, field string) (string, bool) {
	hadBOM := strings.HasPrefix(src, "\uFEFF")
	body := strings.TrimPrefix(src, "\uFEFF")
	body = strings.ReplaceAll(body, "\r\n", "\n")
	lines := strings.Split(body, "\n")
	if len(lines) > 0 && lines[len(lines)-1] == "" {
		lines = lines[:len(lines)-1]
	}

	curSec := ""
	removed := false
	out := make([]string, 0, len(lines))
	for _, line := range lines {
		trimmed := strings.TrimSpace(line)
		if sec, ok := parseSectionHeader(trimmed); ok {
			curSec = sec
			out = append(out, line)
			continue
		}
		if curSec == section {
			if k, ok := parseLineKey(trimmed); ok && strings.EqualFold(k, field) {
				removed = true
				continue
			}
		}
		out = append(out, line)
	}
	if !removed {
		return src, false
	}
	res := strings.Join(out, "\n")
	if res != "" {
		res += "\n"
	}
	if hadBOM {
		res = "\uFEFF" + res
	}
	return res, true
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

func applyTOML(cfg *Config, sections map[string]map[string]any, inFile map[string]bool) error {
	mark := func(key string) {
		if inFile != nil {
			inFile[key] = true
		}
	}
	if webSec, ok := sections["web"]; ok {
		if v, exists := webSec["enabled"]; exists {
			b, err := toBool(v)
			if err != nil {
				return fmt.Errorf("web.enabled: %w", err)
			}
			cfg.Web.Enabled = b
			mark("web.enabled")
		}
		if v, exists := webSec["ui"]; exists {
			b, err := toBool(v)
			if err != nil {
				return fmt.Errorf("web.ui: %w", err)
			}
			cfg.Web.UI = b
			mark("web.ui")
		}
		if v, exists := webSec["host"]; exists {
			s, ok := v.(string)
			if !ok {
				return fmt.Errorf("web.host must be a string")
			}
			if s = strings.TrimSpace(s); s != "" {
				cfg.Web.Host = s
				mark("web.host")
			}
		}
		if v, exists := webSec["port"]; exists {
			p, err := toPort(v)
			if err != nil {
				return fmt.Errorf("web.port: %w", err)
			}
			cfg.Web.Port = p
			mark("web.port")
		}
		if v, exists := webSec["token"]; exists {
			s, ok := v.(string)
			if !ok {
				return fmt.Errorf("web.token must be a string")
			}
			cfg.Web.Token = strings.TrimSpace(s)
			mark("web.token")
		}
	}

	if busSec, ok := sections["bus"]; ok {
		if v, exists := busSec["idle_ttl"]; exists {
			n, err := toInt64(v)
			if err != nil || n < 0 {
				return fmt.Errorf("bus.idle_ttl must be an integer >= 0")
			}
			cfg.Bus.IdleTTLSeconds = n
			mark("bus.idle_ttl")
		}
		if v, exists := busSec["subagent_idle_ttl"]; exists {
			n, err := toInt64(v)
			if err != nil || n < 0 {
				return fmt.Errorf("bus.subagent_idle_ttl must be an integer >= 0")
			}
			cfg.Bus.SubagentIdleTTLSeconds = n
			mark("bus.subagent_idle_ttl")
		}
		if v, exists := busSec["busy_ttl"]; exists {
			n, err := toInt64(v)
			if err != nil || n <= 0 {
				return fmt.Errorf("bus.busy_ttl must be an integer > 0")
			}
			cfg.Bus.BusyTTLSeconds = n
			mark("bus.busy_ttl")
		}
	}

	if svcSec, ok := sections["service"]; ok {
		if v, exists := svcSec["autostart"]; exists {
			b, err := toBool(v)
			if err != nil {
				return fmt.Errorf("service.autostart: %w", err)
			}
			cfg.Service.AutoStart = b
			mark("service.autostart")
		}
	}

	if ctrlSec, ok := sections["control"]; ok {
		if v, exists := ctrlSec["allow_peer"]; exists {
			b, err := toBool(v)
			if err != nil {
				return fmt.Errorf("control.allow_peer: %w", err)
			}
			cfg.Control.AllowPeer = b
			mark("control.allow_peer")
		}
		if v, exists := ctrlSec["max_spawn_depth"]; exists {
			n, err := toInt64(v)
			if err != nil || n < 0 || n > 16 {
				return fmt.Errorf("control.max_spawn_depth must be an integer between 0 and 16")
			}
			cfg.Control.MaxSpawnDepth = int(n)
			mark("control.max_spawn_depth")
		}
	}
	return nil
}

func applyEnv(cfg *Config, fromEnv map[string]bool) error {
	mark := func(key string) {
		if fromEnv != nil {
			fromEnv[key] = true
		}
	}
	if raw := strings.TrimSpace(os.Getenv("AGENTBUS_WEB")); raw != "" {
		b, err := ParseBool(raw)
		if err != nil {
			return fmt.Errorf("AGENTBUS_WEB: %w", err)
		}
		cfg.Web.Enabled = b
		mark("web.enabled")
	}
	if raw := strings.TrimSpace(os.Getenv("AGENTBUS_WEB_UI")); raw != "" {
		b, err := ParseBool(raw)
		if err != nil {
			return fmt.Errorf("AGENTBUS_WEB_UI: %w", err)
		}
		cfg.Web.UI = b
		mark("web.ui")
	}
	if raw := strings.TrimSpace(os.Getenv("AGENTBUS_WEB_HOST")); raw != "" {
		cfg.Web.Host = raw
		mark("web.host")
	}
	if raw := strings.TrimSpace(os.Getenv("AGENTBUS_WEB_PORT")); raw != "" {
		p, err := strconv.Atoi(raw)
		if err != nil || p < 1 || p > 65535 {
			return fmt.Errorf("AGENTBUS_WEB_PORT: invalid port %q (expected 1-65535)", raw)
		}
		cfg.Web.Port = p
		mark("web.port")
	}
	if raw := strings.TrimSpace(os.Getenv("AGENTBUS_WEB_TOKEN")); raw != "" {
		cfg.Web.Token = raw
		mark("web.token")
	}
	if raw := strings.TrimSpace(os.Getenv("AGENTBUS_IDLE_TTL")); raw != "" {
		if n, err := strconv.ParseInt(raw, 10, 64); err == nil && n >= 0 {
			cfg.Bus.IdleTTLSeconds = n
			mark("bus.idle_ttl")
		}
	}
	if raw := strings.TrimSpace(os.Getenv("AGENTBUS_SUBAGENT_IDLE_TTL")); raw != "" {
		if n, err := strconv.ParseInt(raw, 10, 64); err == nil && n >= 0 {
			cfg.Bus.SubagentIdleTTLSeconds = n
			mark("bus.subagent_idle_ttl")
		}
	}
	if raw := strings.TrimSpace(os.Getenv("AGENTBUS_BUSY_TTL")); raw != "" {
		if n, err := strconv.ParseInt(raw, 10, 64); err == nil && n > 0 {
			cfg.Bus.BusyTTLSeconds = n
			mark("bus.busy_ttl")
		}
	}
	if raw := strings.TrimSpace(os.Getenv("AGENTBUS_AUTOSTART")); raw != "" {
		b, err := ParseBool(raw)
		if err != nil {
			return fmt.Errorf("AGENTBUS_AUTOSTART: %w", err)
		}
		cfg.Service.AutoStart = b
		mark("service.autostart")
	}
	if raw := strings.TrimSpace(os.Getenv("AGENTBUS_ALLOW_PEER_CONTROL")); raw != "" {
		b, err := ParseBool(raw)
		if err != nil {
			return fmt.Errorf("AGENTBUS_ALLOW_PEER_CONTROL: %w", err)
		}
		cfg.Control.AllowPeer = b
		mark("control.allow_peer")
	}
	if raw := strings.TrimSpace(os.Getenv("AGENTBUS_MAX_SPAWN_DEPTH")); raw != "" {
		if n, err := strconv.ParseInt(raw, 10, 64); err == nil && n >= 0 && n <= 16 {
			cfg.Control.MaxSpawnDepth = int(n)
			mark("control.max_spawn_depth")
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
host = %s
port = %d
# token = ""  # optional bearer token for dashboard, /api/*, and /a2a/*

[bus]
# idle_ttl = %d  # seconds before idle sessions expire (0 disables)
# subagent_idle_ttl = %d  # seconds before idle subagent sessions expire (0 disables)
# busy_ttl = %d   # seconds a working state stays valid without activity

[service]
# Set autostart = false to disable the platform auto-start service (systemd / launchd / Windows Run).
# When disabled, passive hooks stay quiet until an agent starts the daemon via 'agentbus serve --detach'
# or runs an explicit agentbus command.
autostart = %t

[control]
# By default only human callers (Web Dashboard or a non-agent shell) may halt/pause/resume/spawn sessions.
# allow_peer = %t
# max_spawn_depth = %d
`, opts.WebEnabled, opts.WebUI, formatTOMLString(host), port, DefaultIdleTTL, DefaultSubagentIdleTTL, DefaultBusyTTL, opts.AutoStart, DefaultControlAllowPeer, DefaultControlMaxSpawnDep)
}

// WriteDefault creates a starter config.toml at targetPath (or the default
// path for home when targetPath is empty). Permissions are 0600 because the
// file may contain web.token.
func WriteDefault(home, targetPath string, opts InitOptions, overwrite bool) (string, error) {
	target := ResolvePath(home, targetPath)
	if !overwrite {
		if _, err := os.Stat(target); err == nil {
			return "", fmt.Errorf("config file already exists: %s (pass --force to overwrite)", target)
		}
	}
	if err := os.MkdirAll(filepath.Dir(target), 0o700); err != nil {
		return "", err
	}
	if err := writeFileAtomic(target, []byte(RenderDefault(opts)), 0o600); err != nil {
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
