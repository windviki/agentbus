//go:build darwin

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

const darwinBackend = "launchd"

func darwinPlistPath(ro resolvedOpts) string {
	return filepath.Join(ro.UserHome, "Library", "LaunchAgents", Label+".plist")
}

func launchdDomain() string {
	return fmt.Sprintf("gui/%d", os.Getuid())
}

// TargetPath returns the macOS LaunchAgent plist path for opts.
func TargetPath(opts Options) string {
	return darwinPlistPath(resolveOptions(opts))
}

// Install writes the LaunchAgent plist and registers it with launchd.
func Install(opts Options) (Result, error) {
	ro := resolveOptions(opts)
	plistPath := darwinPlistPath(ro)
	res := Result{Backend: darwinBackend, Target: plistPath}

	content := RenderLaunchdPlist(ro.BinaryPath, ro.BusHome, ro.ConfigPath, ro.CustomBusHome, ro.CustomConfigPath)
	changed, err := writeFileIfDifferent(plistPath, []byte(content), 0o644)
	if err != nil {
		return res, fmt.Errorf("write LaunchAgent plist %s: %w", plistPath, err)
	}
	res.Changed = changed

	if ro.Sandboxed {
		res.Note = "LaunchAgent written (sandboxed)"
		return res, nil
	}

	if _, err := exec.LookPath("launchctl"); err != nil {
		res.Note = "LaunchAgent written (launchctl not found)"
		return res, nil
	}

	domain := launchdDomain()
	target := domain + "/" + Label
	_, _ = runTimed(5*time.Second, "launchctl", "enable", target)

	if ro.StartNow {
		if client.Alive(ro.BusHome) {
			res.Note = "LaunchAgent installed (daemon already running; active on next login)"
			return res, nil
		}
		if _, err := runTimed(3*time.Second, "launchctl", "print", target); err == nil {
			_, _ = runTimed(5*time.Second, "launchctl", "bootout", target)
		}
		if out, err := runTimed(8*time.Second, "launchctl", "bootstrap", domain, plistPath); err != nil {
			if out2, err2 := runTimed(8*time.Second, "launchctl", "load", "-w", plistPath); err2 != nil {
				res.Note = "LaunchAgent installed (launchctl GUI session unavailable; activates at next login)"
				_ = out
				_ = out2
				return res, nil
			}
		}
		res.Note = "LaunchAgent installed and started"
		return res, nil
	}

	res.Note = "LaunchAgent installed"
	return res, nil
}

// Uninstall disables and removes the macOS LaunchAgent plist.
func Uninstall(opts Options) (Result, error) {
	ro := resolveOptions(opts)
	plistPath := darwinPlistPath(ro)
	res := Result{Backend: darwinBackend, Target: plistPath}

	if !ro.Sandboxed {
		if _, err := exec.LookPath("launchctl"); err == nil {
			domain := launchdDomain()
			target := domain + "/" + Label
			_, _ = runTimed(5*time.Second, "launchctl", "disable", target)
			if ro.StopNow || !client.Alive(ro.BusHome) {
				if _, err := runTimed(5*time.Second, "launchctl", "bootout", target); err != nil {
					_, _ = runTimed(5*time.Second, "launchctl", "unload", "-w", plistPath)
				}
			}
		}
	}

	if err := os.Remove(plistPath); err == nil {
		res.Changed = true
	} else if !os.IsNotExist(err) {
		return res, fmt.Errorf("remove LaunchAgent plist %s: %w", plistPath, err)
	}

	if res.Changed {
		if ro.Sandboxed {
			res.Note = "LaunchAgent removed (sandboxed)"
		} else {
			res.Note = "autostart disabled (LaunchAgent removed)"
		}
	} else {
		res.Note = "not installed"
	}
	return res, nil
}

// Inspect returns the current macOS LaunchAgent auto-start status.
func Inspect(opts Options) Status {
	ro := resolveOptions(opts)
	plistPath := darwinPlistPath(ro)
	st := Status{
		Platform:  "darwin",
		Backend:   darwinBackend,
		Supported: true,
		Target:    plistPath,
		Active:    client.Alive(ro.BusHome),
		Sandboxed: ro.Sandboxed,
	}

	if data, err := os.ReadFile(plistPath); err == nil {
		st.Installed = true
		st.Enabled = true
		st.Binary = extractPlistBinary(string(data))
	}

	if ro.Sandboxed {
		if st.Installed {
			st.Detail = "LaunchAgent installed (sandboxed)"
		} else {
			st.Detail = "not installed"
		}
		return st
	}

	if st.Installed {
		if _, err := exec.LookPath("launchctl"); err == nil {
			if _, err := runTimed(3*time.Second, "launchctl", "print", launchdDomain()+"/"+Label); err == nil {
				st.Detail = "LaunchAgent loaded"
				return st
			}
		}
		st.Detail = "LaunchAgent installed"
	} else {
		st.Detail = "not installed"
	}
	return st
}

func tryStartManaged(ro resolvedOpts) (string, bool) {
	plistPath := darwinPlistPath(ro)
	if _, err := os.Stat(plistPath); err != nil {
		return "", false
	}
	if _, err := exec.LookPath("launchctl"); err != nil {
		return "", false
	}
	domain := launchdDomain()
	target := domain + "/" + Label
	_, _ = runTimed(3*time.Second, "launchctl", "enable", target)
	if _, err := runTimed(3*time.Second, "launchctl", "print", target); err == nil {
		_, _ = runTimed(5*time.Second, "launchctl", "kickstart", "-k", target)
	} else if _, err := runTimed(8*time.Second, "launchctl", "bootstrap", domain, plistPath); err != nil {
		_, _ = runTimed(8*time.Second, "launchctl", "load", "-w", plistPath)
	}
	if waitUntilAlive(ro.BusHome, 4*time.Second) {
		return "daemon started via launchd", true
	}
	return "", false
}

func extractPlistBinary(plist string) string {
	idx := strings.Index(plist, "<key>ProgramArguments</key>")
	if idx < 0 {
		return ""
	}
	rest := plist[idx:]
	start := strings.Index(rest, "<string>")
	if start < 0 {
		return ""
	}
	rest = rest[start+len("<string>"):]
	end := strings.Index(rest, "</string>")
	if end < 0 {
		return ""
	}
	return strings.TrimSpace(rest[:end])
}
