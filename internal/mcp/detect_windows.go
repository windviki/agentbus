//go:build windows

package mcp

import (
	"os"

	"github.com/windviki/agentbus/internal/procinfo"
)

func defaultDetect() procinfo.Agent {
	a := procinfo.Detect()
	if a.Pid <= 0 {
		a = procinfo.FallbackAgent(os.Getppid())
	}
	return a
}
