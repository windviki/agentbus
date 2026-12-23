//go:build linux

package service

import (
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"time"

	"github.com/windviki/agentbus/internal/client"
)

const linuxBackend = "systemd-user"

func linuxUnitPaths(ro resolvedOpts) (unitPath, wantsLink string) {
	cfgRoot := filepath.Join(ro.UserHome, ".config")
	if !ro.Sandboxed {
		if xdg := strings.TrimSpace(os.Getenv("XDG_CONFIG_HOME")); xdg != "" {
			cfgRoot = xdg
		}
	}
	dir := filepath.Join(cfgRoot, "systemd", "user")
	return filepath.Join(dir, LinuxUnitName), filepath.Join(dir, "default.target.wants", LinuxUnitName)
}

func systemdUserActive() bool {
	if _, err := exec.LookPath("systemctl"); err != nil {
		return false
	}
	_, err := runTimed(3*time.Second, "systemctl", "--user", "show-environment")
	return err == nil
}

// TargetPath returns the systemd user unit path for opts.
func TargetPath(opts Options) string {
	ro := resolveOptions(opts)
	u, _ := linuxUnitPaths(ro)
	return u
}

// Install writes the systemd --user unit and enables it for login auto-start.
func Install(opts Options) (Result, error) {
	ro := resolveOptions(opts)
	unitPath, wantsLink := linuxUnitPaths(ro)
	res := Result{Backend: linuxBackend, Target: unitPath}

	content := RenderSystemdUnit(ro.BinaryPath, ro.BusHome, ro.ConfigPath, ro.CustomBusHome, ro.CustomConfigPath)
	changed, err := writeFileIfDifferent(unitPath, []byte(content), 0o644)
	if err != nil {
		return res, fmt.Errorf("write systemd unit %s: %w", unitPath, err)
	}
	res.Changed = changed

	// Ensure default.target.wants symlink exists (works even without active D-Bus).
	linkChanged, err := ensureSymlink(wantsLink, "../"+LinuxUnitName)
	if err != nil {
		return res, fmt.Errorf("enable systemd wants symlink %s: %w", wantsLink, err)
	}
	if linkChanged {
		res.Changed = true
	}

	if ro.Sandboxed {
		res.Note = "unit installed (sandboxed)"
		return res, nil
	}

	if !systemdUserActive() {
		res.Note = "unit installed (systemd --user inactive in this environment; daemon starts on demand)"
		return res, nil
	}

	if out, err := runTimed(5*time.Second, "systemctl", "--user", "daemon-reload"); err != nil {
		res.Warning = fmt.Sprintf("systemctl --user daemon-reload: %s (%v)", out, err)
		return res, nil
	}
	if out, err := runTimed(5*time.Second, "systemctl", "--user", "enable", LinuxUnitName); err != nil {
		res.Warning = fmt.Sprintf("systemctl --user enable: %s (%v)", out, err)
		return res, nil
	}

	if ro.StartNow {
		if client.Alive(ro.BusHome) {
			res.Note = "enabled via systemd --user (daemon already running)"
		} else if out, err := runTimed(8*time.Second, "systemctl", "--user", "start", LinuxUnitName); err != nil {
			res.Warning = fmt.Sprintf("systemctl --user start: %s (%v)", out, err)
		} else {
			res.Note = "enabled and started via systemd --user"
		}
	} else {
		res.Note = "enabled via systemd --user"
	}
	return res, nil
}

// Uninstall disables and removes the systemd --user unit.
func Uninstall(opts Options) (Result, error) {
	ro := resolveOptions(opts)
	unitPath, wantsLink := linuxUnitPaths(ro)
	res := Result{Backend: linuxBackend, Target: unitPath}

	activeMgr := !ro.Sandboxed && systemdUserActive()
	if activeMgr {
		if ro.StopNow {
			_, _ = runTimed(5*time.Second, "systemctl", "--user", "stop", LinuxUnitName)
		}
		_, _ = runTimed(5*time.Second, "systemctl", "--user", "disable", LinuxUnitName)
	}

	if err := os.Remove(wantsLink); err == nil {
		res.Changed = true
		_ = os.Remove(filepath.Dir(wantsLink))
	} else if !os.IsNotExist(err) {
		return res, fmt.Errorf("remove wants symlink %s: %w", wantsLink, err)
	}

	if err := os.Remove(unitPath); err == nil {
		res.Changed = true
	} else if !os.IsNotExist(err) {
		return res, fmt.Errorf("remove systemd unit %s: %w", unitPath, err)
	}

	if activeMgr && res.Changed {
		_, _ = runTimed(5*time.Second, "systemctl", "--user", "daemon-reload")
	}

	if res.Changed {
		if ro.Sandboxed {
			res.Note = "unit removed (sandboxed)"
		} else {
			res.Note = "autostart disabled (systemd --user unit removed)"
		}
	} else {
		res.Note = "not installed"
	}
	return res, nil
}

// Inspect returns the current systemd --user auto-start status.
func Inspect(opts Options) Status {
	ro := resolveOptions(opts)
	unitPath, wantsLink := linuxUnitPaths(ro)
	st := Status{
		Platform:  "linux",
		Backend:   linuxBackend,
		Supported: true,
		Target:    unitPath,
		Active:    client.Alive(ro.BusHome),
		Sandboxed: ro.Sandboxed,
	}

	if data, err := os.ReadFile(unitPath); err == nil {
		st.Installed = true
		st.Binary = extractSystemdExec(string(data))
	}
	if _, err := os.Lstat(wantsLink); err == nil {
		st.Enabled = true
	}

	if ro.Sandboxed {
		if st.Installed {
			st.Detail = "unit installed (sandboxed)"
		} else {
			st.Detail = "not installed"
		}
		return st
	}

	if !systemdUserActive() {
		if st.Installed {
			st.Detail = "unit installed; systemd --user inactive in this environment"
		} else {
			st.Detail = "not installed (systemd --user inactive in this environment)"
		}
		return st
	}

	if out, err := runTimed(3*time.Second, "systemctl", "--user", "is-enabled", LinuxUnitName); err == nil && strings.TrimSpace(out) == "enabled" {
		st.Enabled = true
	}
	if out, err := runTimed(3*time.Second, "systemctl", "--user", "is-active", LinuxUnitName); err == nil && strings.TrimSpace(out) == "active" {
		st.Active = true
		st.Detail = "systemd --user active"
	} else if st.Installed && st.Enabled {
		st.Detail = "systemd --user enabled"
	} else if st.Installed {
		st.Detail = "systemd --user unit present (disabled)"
	} else {
		st.Detail = "not installed"
	}
	return st
}

func tryStartManaged(ro resolvedOpts) (string, bool) {
	unitPath, _ := linuxUnitPaths(ro)
	if _, err := os.Stat(unitPath); err != nil {
		return "", false
	}
	if !systemdUserActive() {
		return "", false
	}
	if _, err := runTimed(8*time.Second, "systemctl", "--user", "start", LinuxUnitName); err != nil {
		return "", false
	}
	if waitUntilAlive(ro.BusHome, 4*time.Second) {
		return "daemon started via systemd --user", true
	}
	return "", false
}

func ensureSymlink(linkPath, target string) (bool, error) {
	if cur, err := os.Readlink(linkPath); err == nil {
		if cur == target {
			return false, nil
		}
		_ = os.Remove(linkPath)
	} else if _, statErr := os.Lstat(linkPath); statErr == nil {
		_ = os.Remove(linkPath)
	}
	if err := os.MkdirAll(filepath.Dir(linkPath), 0o755); err != nil {
		return false, err
	}
	if err := os.Symlink(target, linkPath); err != nil {
		return false, err
	}
	return true, nil
}

func extractSystemdExec(unit string) string {
	for _, line := range strings.Split(unit, "\n") {
		line = strings.TrimSpace(line)
		if !strings.HasPrefix(line, "ExecStart=") {
			continue
		}
		rest := strings.TrimSpace(strings.TrimPrefix(line, "ExecStart="))
		if strings.HasPrefix(rest, `"`) {
			if end := strings.IndexByte(rest[1:], '"'); end >= 0 {
				return rest[1 : end+1]
			}
		}
		fields := strings.Fields(rest)
		if len(fields) > 0 {
			return fields[0]
		}
	}
	return ""
}
