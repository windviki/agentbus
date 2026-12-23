//go:build !linux && !darwin && !windows

package service

import (
	"runtime"

	"github.com/windviki/agentbus/internal/client"
)

const otherBackend = "unsupported"

// TargetPath returns empty string on unsupported platforms.
func TargetPath(opts Options) string { return "" }

// Install reports that OS auto-start is unsupported on this platform.
func Install(opts Options) (Result, error) {
	return Result{
		Backend: otherBackend,
		Note:    "platform auto-start is not supported on " + runtime.GOOS + "; start manually with `agentbus serve --detach`",
	}, nil
}

// Uninstall is a no-op on unsupported platforms.
func Uninstall(opts Options) (Result, error) {
	return Result{Backend: otherBackend, Note: "not supported on " + runtime.GOOS}, nil
}

// Inspect returns unsupported status on non-Linux/macOS/Windows platforms.
func Inspect(opts Options) Status {
	ro := resolveOptions(opts)
	return Status{
		Platform:  runtime.GOOS,
		Backend:   otherBackend,
		Supported: false,
		Active:    client.Alive(ro.BusHome),
		Detail:    "platform auto-start not supported; start with `agentbus serve --detach`",
	}
}

func tryStartManaged(ro resolvedOpts) (string, bool) { return "", false }
