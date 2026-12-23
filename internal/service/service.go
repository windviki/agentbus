// Package service manages optional OS-level login auto-start registration for
// the agentbus daemon across Linux (systemd --user), macOS (launchd
// LaunchAgent), and Windows (HKCU Run registry key).
package service

import (
	"bytes"
	"context"
	"encoding/xml"
	"fmt"
	"os"
	"os/exec"
	"os/user"
	"path/filepath"
	"runtime"
	"strings"
	"time"

	"github.com/windviki/agentbus/internal/client"
	"github.com/windviki/agentbus/internal/pathutil"
)

const (
	// Label is the reverse-DNS launchd label on macOS.
	Label = "com.agentbus.daemon"
	// LinuxUnitName is the systemd --user service unit filename.
	LinuxUnitName = "agentbus.service"
	// WindowsRunKey is the per-user Windows Run registry path.
	WindowsRunKey = `Software\Microsoft\Windows\CurrentVersion\Run`
	// WindowsRunValue is the registry value name under WindowsRunKey.
	WindowsRunValue = "AgentBus"
)

// Options configures service install, uninstall, start, and status inspection.
type Options struct {
	UserHome   string
	BusHome    string
	ConfigPath string
	BinaryPath string
	StartNow   bool
	StopNow    bool
	// NoControl skips live OS service control (systemctl / launchctl / real
	// HKCU registry) and runs in sandboxed file mode. Auto-enabled whenever
	// UserHome differs from the real OS user's home directory or when
	// AGENTBUS_NO_SERVICE_CONTROL=1.
	NoControl bool
}

// Status describes the current platform auto-start service state.
type Status struct {
	Platform  string `json:"platform"`
	Backend   string `json:"backend"`
	Supported bool   `json:"supported"`
	Installed bool   `json:"installed"`
	Enabled   bool   `json:"enabled"`
	Active    bool   `json:"active"`
	Target    string `json:"target,omitempty"`
	Binary    string `json:"binary,omitempty"`
	Detail    string `json:"detail,omitempty"`
	Sandboxed bool   `json:"sandboxed,omitempty"`
}

// Result reports what Install or Uninstall changed.
type Result struct {
	Backend string `json:"backend"`
	Target  string `json:"target,omitempty"`
	Changed bool   `json:"changed"`
	Note    string `json:"note,omitempty"`
	Warning string `json:"warning,omitempty"`
}

type resolvedOpts struct {
	UserHome         string
	BusHome          string
	ConfigPath       string
	BinaryPath       string
	StartNow         bool
	StopNow          bool
	Sandboxed        bool
	CustomBusHome    bool
	CustomConfigPath bool
}

func resolveOptions(opts Options) resolvedOpts {
	uh := strings.TrimSpace(opts.UserHome)
	if uh == "" {
		var err error
		uh, err = os.UserHomeDir()
		if err != nil || uh == "" {
			uh = "."
		}
	}
	uh = filepath.Clean(uh)

	defaultBus := filepath.Join(uh, ".agentbus")
	bh := strings.TrimSpace(opts.BusHome)
	if bh == "" {
		if env := strings.TrimSpace(os.Getenv("AGENTBUS_HOME")); env != "" {
			bh = env
		} else {
			bh = defaultBus
		}
	}
	bh = filepath.Clean(bh)

	bin := strings.TrimSpace(opts.BinaryPath)
	if bin == "" {
		if exe, err := os.Executable(); err == nil && exe != "" {
			bin = exe
		} else {
			bin = "agentbus"
		}
	}
	bin = filepath.Clean(bin)

	cfgPath := strings.TrimSpace(opts.ConfigPath)
	if cfgPath != "" {
		cfgPath = filepath.Clean(cfgPath)
	}
	defaultCfg := filepath.Join(bh, "config.toml")

	sandboxed := opts.NoControl || IsSandboxedHome(uh)

	return resolvedOpts{
		UserHome:         uh,
		BusHome:          bh,
		ConfigPath:       cfgPath,
		BinaryPath:       bin,
		StartNow:         opts.StartNow,
		StopNow:          opts.StopNow,
		Sandboxed:        sandboxed,
		CustomBusHome:    !pathutil.Equal(bh, defaultBus),
		CustomConfigPath: cfgPath != "" && !pathutil.Equal(cfgPath, defaultCfg),
	}
}

// IsSandboxedHome reports whether userHome differs from the OS user's real home
// directory (e.g. throwaway temp HOME in tests) or AGENTBUS_NO_SERVICE_CONTROL=1.
func IsSandboxedHome(userHome string) bool {
	if os.Getenv("AGENTBUS_NO_SERVICE_CONTROL") == "1" {
		return true
	}
	u, err := user.Current()
	if err != nil || strings.TrimSpace(u.HomeDir) == "" {
		return false
	}
	return !pathutil.Equal(userHome, u.HomeDir)
}

// IsDefaultBusHome reports whether busHome matches <userHome>/.agentbus.
func IsDefaultBusHome(userHome, busHome string) bool {
	if strings.TrimSpace(userHome) == "" {
		var err error
		userHome, err = os.UserHomeDir()
		if err != nil || userHome == "" {
			return false
		}
	}
	return pathutil.Equal(busHome, filepath.Join(userHome, ".agentbus"))
}

// Sync reconciles the OS auto-start service with autostartEnabled.
func Sync(opts Options, autostartEnabled bool) (Result, error) {
	if autostartEnabled {
		return Install(opts)
	}
	return Uninstall(opts)
}

// Start ensures the daemon is running, preferring the OS service manager when
// autostartEnabled is true and the service is installed and active, and falling
// back to on-demand detached spawning via client.EnsureRunning.
func Start(opts Options, autostartEnabled bool) (string, error) {
	ro := resolveOptions(opts)
	if client.Alive(ro.BusHome) {
		return "daemon already running", nil
	}
	if autostartEnabled && !ro.Sandboxed {
		if note, ok := tryStartManaged(ro); ok {
			return note, nil
		}
	}
	if err := client.EnsureRunning(ro.BusHome); err != nil {
		return "", err
	}
	return "daemon started (detached)", nil
}

// --- cross-platform template renderers (testable on every OS) ---------------

// RenderSystemdUnit renders the Linux systemd --user unit file content.
func RenderSystemdUnit(binaryPath, busHome, configPath string, customBusHome, customConfigPath bool) string {
	var b strings.Builder
	b.WriteString("# Managed by agentbus — disable with `agentbus config service.autostart false`\n")
	b.WriteString("[Unit]\n")
	b.WriteString("Description=AgentBus local message bus daemon\n")
	b.WriteString("After=network.target\n\n")
	b.WriteString("[Service]\n")
	b.WriteString("Type=simple\n")
	fmt.Fprintf(&b, "ExecStart=%s serve --autostart\n", quoteSystemdArg(binaryPath))
	b.WriteString("Restart=on-failure\n")
	b.WriteString("RestartSec=3\n")
	if customBusHome && strings.TrimSpace(busHome) != "" {
		fmt.Fprintf(&b, "Environment=%s\n", quoteSystemdEnv("AGENTBUS_HOME", busHome))
	}
	if customConfigPath && strings.TrimSpace(configPath) != "" {
		fmt.Fprintf(&b, "Environment=%s\n", quoteSystemdEnv("AGENTBUS_CONFIG", configPath))
	}
	b.WriteString("\n[Install]\n")
	b.WriteString("WantedBy=default.target\n")
	return b.String()
}

func quoteSystemdArg(s string) string {
	// Escape systemd specifier '%' first, then backslash and quotes.
	escaped := strings.ReplaceAll(s, "%", "%%")
	escaped = strings.ReplaceAll(escaped, `\`, `\\`)
	escaped = strings.ReplaceAll(escaped, `"`, `\"`)
	return `"` + escaped + `"`
}

func quoteSystemdEnv(key, val string) string {
	return quoteSystemdArg(key + "=" + val)
}

// RenderLaunchdPlist renders the macOS LaunchAgent plist XML content.
func RenderLaunchdPlist(binaryPath, busHome, configPath string, customBusHome, customConfigPath bool) string {
	logPath := filepath.Join(busHome, "daemon.log")
	var b strings.Builder
	b.WriteString(`<?xml version="1.0" encoding="UTF-8"?>` + "\n")
	b.WriteString(`<!DOCTYPE plist PUBLIC "-//Apple//DTD PLIST 1.0//EN" "http://www.apple.com/DTDs/PropertyList-1.0.dtd">` + "\n")
	b.WriteString(`<plist version="1.0">` + "\n")
	b.WriteString("<dict>\n")
	b.WriteString("  <key>Label</key>\n")
	fmt.Fprintf(&b, "  <string>%s</string>\n", xmlEscape(Label))
	b.WriteString("  <key>ProgramArguments</key>\n")
	b.WriteString("  <array>\n")
	fmt.Fprintf(&b, "    <string>%s</string>\n", xmlEscape(binaryPath))
	b.WriteString("    <string>serve</string>\n")
	b.WriteString("    <string>--autostart</string>\n")
	b.WriteString("  </array>\n")
	b.WriteString("  <key>RunAtLoad</key>\n")
	b.WriteString("  <true/>\n")
	b.WriteString("  <key>KeepAlive</key>\n")
	b.WriteString("  <dict>\n")
	b.WriteString("    <key>SuccessfulExit</key>\n")
	b.WriteString("    <false/>\n")
	b.WriteString("  </dict>\n")
	if (customBusHome && strings.TrimSpace(busHome) != "") || (customConfigPath && strings.TrimSpace(configPath) != "") {
		b.WriteString("  <key>EnvironmentVariables</key>\n")
		b.WriteString("  <dict>\n")
		if customBusHome && strings.TrimSpace(busHome) != "" {
			b.WriteString("    <key>AGENTBUS_HOME</key>\n")
			fmt.Fprintf(&b, "    <string>%s</string>\n", xmlEscape(busHome))
		}
		if customConfigPath && strings.TrimSpace(configPath) != "" {
			b.WriteString("    <key>AGENTBUS_CONFIG</key>\n")
			fmt.Fprintf(&b, "    <string>%s</string>\n", xmlEscape(configPath))
		}
		b.WriteString("  </dict>\n")
	}
	b.WriteString("  <key>StandardOutPath</key>\n")
	fmt.Fprintf(&b, "  <string>%s</string>\n", xmlEscape(logPath))
	b.WriteString("  <key>StandardErrorPath</key>\n")
	fmt.Fprintf(&b, "  <string>%s</string>\n", xmlEscape(logPath))
	b.WriteString("</dict>\n")
	b.WriteString("</plist>\n")
	return b.String()
}

func xmlEscape(s string) string {
	var buf bytes.Buffer
	_ = xml.EscapeText(&buf, []byte(s))
	return buf.String()
}

// FormatWindowsRunCommand builds the Windows HKCU\...\Run command line.
func FormatWindowsRunCommand(binaryPath, busHome, configPath string, customBusHome, customConfigPath bool) string {
	parts := []string{
		quoteWindowsArg(binaryPath),
		"serve",
		"--detach",
		"--autostart",
	}
	if customBusHome && strings.TrimSpace(busHome) != "" {
		parts = append(parts, "--home", quoteWindowsArg(busHome))
	}
	if customConfigPath && strings.TrimSpace(configPath) != "" {
		parts = append(parts, "--config", quoteWindowsArg(configPath))
	}
	return strings.Join(parts, " ")
}

func quoteWindowsArg(s string) string {
	return `"` + strings.ReplaceAll(s, `"`, `\"`) + `"`
}

// --- helpers ----------------------------------------------------------------

func writeFileIfDifferent(path string, data []byte, perm os.FileMode) (bool, error) {
	if cur, err := os.ReadFile(path); err == nil && bytes.Equal(cur, data) {
		return false, nil
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return false, err
	}
	if err := os.WriteFile(path, data, perm); err != nil {
		return false, err
	}
	return true, nil
}

func runTimed(timeout time.Duration, name string, args ...string) (string, error) {
	ctx, cancel := context.WithTimeout(context.Background(), timeout)
	defer cancel()
	out, err := exec.CommandContext(ctx, name, args...).CombinedOutput()
	return strings.TrimSpace(string(out)), err
}

func waitUntilAlive(busHome string, timeout time.Duration) bool {
	deadline := time.Now().Add(timeout)
	for time.Now().Before(deadline) {
		if client.Alive(busHome) {
			return true
		}
		time.Sleep(50 * time.Millisecond)
	}
	return client.Alive(busHome)
}

// PlatformName returns runtime.GOOS for display.
func PlatformName() string {
	return runtime.GOOS
}
