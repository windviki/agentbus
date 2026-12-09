//go:build !linux

// Package procinfo: non-Linux fallback (macOS/Windows without /proc).
// Sessions fall back to TTL-based liveness and a best-effort identity from
// the parent process. The label is derived from the process command line via
// `ps`, so MCP clients on macOS still attribute tool calls to the right
// agent CLI (opencode, claude, codex, ...). AGENTBUS_AGENT overrides it.
package procinfo

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"time"
)

// markers mirrors the Linux list: matched (case-insensitively, as substrings)
// against the parent command line; more specific first.
var markers = []struct{ needle, label string }{
	{"zcode", "zcode"},
	{"kimi", "kimi"},
	{"dsh", "dsh"},
	{"opencode", "opencode"},
	{"codex", "codex"},
	{"antigravity", "antigravity"},
	{"gemini", "gemini"},
	{"qoder", "qoder"},
	{"aider", "aider"},
	{"amp", "amp"},
	{"claude", "claude-code"},
}

// skipComms mirrors the Linux list: wrapper processes that merely run the
// command we care about are not the agent itself.
var skipComms = map[string]bool{
	"bash": true, "sh": true, "zsh": true, "fish": true, "dash": true,
	"ksh": true, "ash": true, "csh": true, "tcsh": true, "nu": true,
	"env": true, "timeout": true, "nice": true, "nohup": true,
	"setsid": true, "sudo": true, "doas": true, "stdbuf": true,
	"watch": true, "xargs": true, "script": true,
}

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
	cur := psField(pid, "lstart=")
	if cur == "" {
		return false // ps knows no such process
	}
	return start == "" || cur == start
}

// Supported reports whether this platform can resolve agent ancestry via /proc.
func Supported() bool { return false }

// FallbackAgent builds a best-effort identity for the given pid (the MCP
// server's parent, i.e. the agent CLI) using `ps` to read its command line
// and lstart. Label detection honors AGENTBUS_AGENT.
func FallbackAgent(pid int) Agent {
	if pid <= 1 {
		return Agent{}
	}
	envLabel := os.Getenv("AGENTBUS_AGENT")
	comm := psField(pid, "comm=")
	start := psField(pid, "lstart=")
	if envLabel != "" {
		return Agent{Pid: pid, Start: start, Label: envLabel}
	}
	if skipComms[strings.TrimSpace(comm)] {
		return Agent{}
	}
	cmdline := psField(pid, "command=")
	label := "unknown"
	if cmdline != "" {
		label = matchLabel(cmdline)
	}
	return Agent{Pid: pid, Start: start, Label: label}
}

// psField reads one field of `ps -p <pid> -o field`; empty on any failure.
// The environment is rebuilt with a pinned C locale so the lstart value
// stays a stable comparison key regardless of the invoking process's locale
// (a VS Code-spawned MCP server may inherit zh-CN while the daemon runs
// under en-US; both must produce the same string).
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
		case "LC_ALL", "LC_TIME", "LANG", "LC_COLLATE", "LC_CTYPE", "LC_MESSAGES", "LC_NUMERIC", "LC_MONETARY":
			continue // replaced below
		}
		env = append(env, kv)
	}
	env = append(env, "LC_ALL=C", "LANG=C")
	cmd := exec.CommandContext(ctx, "ps", "-p", strconv.Itoa(pid), "-o", field)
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

func matchLabel(cmdline string) string {
	cl := strings.ToLower(cmdline)
	for _, m := range markers {
		if strings.Contains(cl, m.needle) {
			return m.label
		}
	}
	// The Antigravity CLI is invoked as `agy` on Linux; match the binary
	// name the same way the /proc implementation does.
	if fields := strings.Fields(cl); len(fields) > 0 {
		bin := filepath.Base(strings.Trim(fields[0], "\"'"))
		if bin == "agy" {
			return "antigravity"
		}
	}
	return "unknown"
}
