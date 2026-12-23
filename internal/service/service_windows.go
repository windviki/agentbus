//go:build windows

package service

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"golang.org/x/sys/windows/registry"

	"github.com/windviki/agentbus/internal/client"
)

const windowsBackend = "windows-registry"

func windowsTarget(ro resolvedOpts) string {
	if ro.Sandboxed {
		return filepath.Join(ro.UserHome, "AppData", "Roaming", "agentbus", "autostart-run.txt")
	}
	return `HKCU\` + WindowsRunKey + `\` + WindowsRunValue
}

// TargetPath returns the Windows Run registry entry path (or sandbox file path).
func TargetPath(opts Options) string {
	return windowsTarget(resolveOptions(opts))
}

// Install registers agentbus in HKCU\Software\Microsoft\Windows\CurrentVersion\Run.
func Install(opts Options) (Result, error) {
	ro := resolveOptions(opts)
	target := windowsTarget(ro)
	res := Result{Backend: windowsBackend, Target: target}
	cmdLine := FormatWindowsRunCommand(ro.BinaryPath, ro.BusHome, ro.ConfigPath, ro.CustomBusHome, ro.CustomConfigPath)

	if ro.Sandboxed {
		changed, err := writeFileIfDifferent(target, []byte(cmdLine+"\n"), 0o600)
		if err != nil {
			return res, fmt.Errorf("write sandboxed Windows autostart %s: %w", target, err)
		}
		res.Changed = changed
		res.Note = "autostart entry written (sandboxed)"
		return res, nil
	}

	k, _, err := registry.CreateKey(registry.CURRENT_USER, WindowsRunKey, registry.QUERY_VALUE|registry.SET_VALUE)
	if err != nil {
		return res, fmt.Errorf("open HKCU\\%s: %w", WindowsRunKey, err)
	}
	defer k.Close()

	existing, _, err := k.GetStringValue(WindowsRunValue)
	if err != nil || existing != cmdLine {
		if err := k.SetStringValue(WindowsRunValue, cmdLine); err != nil {
			return res, fmt.Errorf("set HKCU\\%s\\%s: %w", WindowsRunKey, WindowsRunValue, err)
		}
		res.Changed = true
	}

	if ro.StartNow {
		if client.Alive(ro.BusHome) {
			res.Note = "registered in HKCU Run (daemon already running)"
		} else if err := client.EnsureRunning(ro.BusHome); err != nil {
			res.Warning = fmt.Sprintf("registered in HKCU Run, but failed to start daemon: %v", err)
		} else {
			res.Note = "registered in HKCU Run and daemon started"
		}
	} else {
		res.Note = "registered in HKCU Run"
	}
	return res, nil
}

// Uninstall removes the agentbus entry from HKCU\...\Run.
func Uninstall(opts Options) (Result, error) {
	ro := resolveOptions(opts)
	target := windowsTarget(ro)
	res := Result{Backend: windowsBackend, Target: target}

	if ro.Sandboxed {
		if err := os.Remove(target); err == nil {
			res.Changed = true
			res.Note = "autostart entry removed (sandboxed)"
		} else if !os.IsNotExist(err) {
			return res, fmt.Errorf("remove sandboxed Windows autostart %s: %w", target, err)
		} else {
			res.Note = "not installed"
		}
		return res, nil
	}

	k, err := registry.OpenKey(registry.CURRENT_USER, WindowsRunKey, registry.QUERY_VALUE|registry.SET_VALUE)
	if err != nil {
		if errors.Is(err, registry.ErrNotExist) {
			res.Note = "not installed"
			return res, nil
		}
		return res, fmt.Errorf("open HKCU\\%s: %w", WindowsRunKey, err)
	}
	defer k.Close()

	if _, _, err := k.GetStringValue(WindowsRunValue); err != nil {
		if errors.Is(err, registry.ErrNotExist) {
			res.Note = "not installed"
			return res, nil
		}
		return res, fmt.Errorf("read HKCU\\%s\\%s: %w", WindowsRunKey, WindowsRunValue, err)
	}
	if err := k.DeleteValue(WindowsRunValue); err != nil && !errors.Is(err, registry.ErrNotExist) {
		return res, fmt.Errorf("delete HKCU\\%s\\%s: %w", WindowsRunKey, WindowsRunValue, err)
	}
	res.Changed = true
	res.Note = "autostart disabled (removed from HKCU Run)"
	return res, nil
}

// Inspect returns the current Windows HKCU Run auto-start status.
func Inspect(opts Options) Status {
	ro := resolveOptions(opts)
	target := windowsTarget(ro)
	st := Status{
		Platform:  "windows",
		Backend:   windowsBackend,
		Supported: true,
		Target:    target,
		Active:    client.Alive(ro.BusHome),
		Sandboxed: ro.Sandboxed,
	}

	if ro.Sandboxed {
		if data, err := os.ReadFile(target); err == nil {
			cmd := strings.TrimSpace(string(data))
			if cmd != "" {
				st.Installed = true
				st.Enabled = true
				st.Binary = extractWindowsBinary(cmd)
				st.Detail = "registered (sandboxed)"
				return st
			}
		}
		st.Detail = "not installed"
		return st
	}

	k, err := registry.OpenKey(registry.CURRENT_USER, WindowsRunKey, registry.QUERY_VALUE)
	if err != nil {
		st.Detail = "not installed"
		return st
	}
	defer k.Close()

	val, _, err := k.GetStringValue(WindowsRunValue)
	if err != nil || strings.TrimSpace(val) == "" {
		st.Detail = "not installed"
		return st
	}
	st.Installed = true
	st.Enabled = true
	st.Binary = extractWindowsBinary(val)
	st.Detail = "HKCU Run entry registered"
	return st
}

func tryStartManaged(ro resolvedOpts) (string, bool) {
	// Windows HKCU Run only runs at logon; starting right now uses EnsureRunning.
	return "", false
}

func extractWindowsBinary(cmd string) string {
	cmd = strings.TrimSpace(cmd)
	if strings.HasPrefix(cmd, `"`) {
		if end := strings.IndexByte(cmd[1:], '"'); end >= 0 {
			return cmd[1 : end+1]
		}
	}
	fields := strings.Fields(cmd)
	if len(fields) > 0 {
		return fields[0]
	}
	return ""
}
