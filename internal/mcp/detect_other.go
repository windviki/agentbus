//go:build !linux && !windows

package mcp

import (
	"os"

	"github.com/windviki/agentbus/internal/procinfo"
)

// defaultDetect walks native process ancestry (Darwin sysctl on macOS) and
// falls back to inspecting the parent chain so MCP tool calls still map to
// the right agent CLI session on platforms without /proc.
func defaultDetect() procinfo.Agent {
	a := procinfo.Detect()
	if a.Pid <= 0 {
		a = procinfo.FallbackAgent(os.Getppid())
	}
	return a
}
