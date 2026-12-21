//go:build !linux && !windows && !darwin

// Package procinfo: fallback for Unix/BSD platforms without /proc or Darwin
// sysctl helpers. Uses `ps` for best-effort ancestor inspection and liveness.
package procinfo

import (
	"context"
	"os"
	"os/exec"
	"strconv"
	"strings"
	"time"
)

type Agent struct {
	Pid   int
	Start string // ps lstart, guards against PID reuse
	Label string // claude-code, zcode, kimi, opencode, codex, ...
}

func Detect() Agent { return Agent{} }

// Alive reports whether pid is still the same process. The lstart match
// guards against PID reuse; both sides come from the same `ps` output
// format, so the comparison is stable across calls.
func Alive(pid int, start string) bool {
	if pid <= 0 {
		return false
	}
	if strings.HasPrefix(psField(pid, "stat="), "Z") {
		return false
	}
	cur := psField(pid, "lstart=")
	if cur == "" {
		return false // ps knows no such process
	}
	return start == "" || cur == start
}

// FallbackAgent builds a best-effort identity starting at pid (the MCP
// server's parent, i.e. the agent CLI) using `ps` to walk past shells and
// agentbus wrappers. Label detection honors AGENTBUS_AGENT.
func FallbackAgent(pid int) Agent {
	envLabel := strings.TrimSpace(os.Getenv("AGENTBUS_AGENT"))
	seen := map[int]bool{}
	for depth := 0; depth < 16 && pid > 1; depth++ {
		if seen[pid] {
			break
		}
		seen[pid] = true
		comm := normalizeUnixComm(psField(pid, "comm="))
		ppid, _ := strconv.Atoi(strings.TrimSpace(psField(pid, "ppid=")))
		if comm == "" && ppid <= 0 {
			break
		}
		if skipComms[comm] {
			pid = ppid
			continue
		}
		cmdline := psField(pid, "command=")
		if comm == "agentbus" || agentbusWrapper(cmdline) {
			pid = ppid
			continue
		}
		start := psField(pid, "lstart=")
		if envLabel != "" {
			return Agent{Pid: pid, Start: start, Label: envLabel}
		}
		label := "unknown"
		if comm == "agy" {
			label = "antigravity"
		} else if detected := matchLabel(cmdline); detected != "" {
			label = detected
		} else if detected := matchLabel(comm); detected != "" {
			label = detected
		}
		return Agent{Pid: pid, Start: start, Label: label}
	}
	return Agent{}
}

// psField reads one field of `ps -ww -p <pid> -o field`; empty on any failure.
// The environment is rebuilt with pinned C locale and UTC timezone so lstart
// stays a stable comparison key across processes with different locales or TZ.
func psField(pid int, field string) string {
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	env := []string{}
	for _, kv := range os.Environ() {
		k := kv
		if i := strings.IndexByte(kv, '='); i >= 0 {
			k = kv[:i]
		}
		switch k {
		case "LC_ALL", "LC_TIME", "LANG", "LC_COLLATE", "LC_CTYPE", "LC_MESSAGES", "LC_NUMERIC", "LC_MONETARY", "TZ":
			continue // replaced below
		}
		env = append(env, kv)
	}
	env = append(env, "LC_ALL=C", "LANG=C", "TZ=UTC")
	cmd := exec.CommandContext(ctx, "ps", "-ww", "-p", strconv.Itoa(pid), "-o", field)
	cmd.Env = env
	out, err := cmd.Output()
	if err != nil {
		return ""
	}
	lines := strings.Split(strings.TrimSpace(string(out)), "\n")
	for i := len(lines) - 1; i >= 0; i-- {
		if v := strings.TrimSpace(lines[i]); v != "" {
			return v
		}
	}
	return ""
}
