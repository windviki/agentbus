//go:build linux

package mcp

import "github.com/windviki/agentbus/internal/procinfo"

func defaultDetect() procinfo.Agent {
	return procinfo.Detect()
}
