//go:build !linux && !windows

package mcp

import (
	"os"

	"github.com/windviki/agentbus/internal/procinfo"
)

// defaultDetect falls back to inspecting the parent process via ps so MCP
// tool calls still map to the right agent CLI session on platforms without /proc.
func defaultDetect() procinfo.Agent {
	a := procinfo.Detect()
	if a.Pid <= 0 {
		a = procinfo.FallbackAgent(os.Getppid())
	}
	return a
}
