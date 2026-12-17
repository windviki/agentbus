//go:build linux

// Package procinfo discovers which CLI agent process (if any) owns the
// current process, by walking the /proc ancestor chain. This powers two
// things: a stable per-session identity key ("pid:<pid>:<start>") and free
// liveness checks for the bus (a session is alive while its agent process
// lives, even when the agent is idle and fires no hooks).
package procinfo

import (
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"
)

// Agent describes the detected owning agent process.
type Agent struct {
	Pid   int
	Start string // /proc starttime field, guards against PID reuse
	Label string // claude-code, zcode, kimi, dsh, ...
}

// Skip processes that merely wrap the command we care about.
var skipComms = map[string]bool{
	"bash": true, "sh": true, "zsh": true, "fish": true, "dash": true,
	"ksh": true, "ash": true, "csh": true, "tcsh": true, "nu": true,
	"env": true, "timeout": true, "nice": true, "nohup": true,
	"setsid": true, "sudo": true, "doas": true, "stdbuf": true,
	"watch": true, "xargs": true, "script": true,
}

// Markers are matched (case-insensitively) against the ancestor's cmdline.
// Order matters: more specific labels first (e.g. antigravity before gemini
// and dsh). Short markers set exact=true so they only match a complete
// executable basename, path segment, or standalone argument token — never an
// arbitrary substring like "dsh-projects" or "example"/"sample".
var markers = []struct {
	needle string
	label  string
	exact  bool
}{
	{"antigravity", "antigravity", false},
	{"zcode", "zcode", false},
	{"kimi", "kimi", false},
	{"opencode", "opencode", false},
	{"codex", "codex", false},
	{"gemini", "gemini", false},
	{"qoder", "qoder", false},
	{"aider", "aider", false},
	{"claude", "claude-code", false},
	{"dsh", "dsh", true},
	{"amp", "amp", true},
}

var scriptExts = []string{".js", ".cjs", ".mjs", ".ts", ".py", ".sh", ".bin", ".exe"}

type stat struct {
	comm  string
	ppid  int
	start string
}

// Detect walks the ancestor chain and returns the first process that looks
// like a known CLI agent. AGENTBUS_AGENT, when set, overrides the detected
// label while still walking to the real agent ancestor PID (falling back to
// the first non-shell ancestor only when no known agent exists). Returns a
// zero Agent when run from a plain shell (which means: human user, identity
// falls back to "user").
func Detect() Agent {
	return detectWith(os.Getppid(), os.Getenv("AGENTBUS_AGENT"), readStat, readCmdline)
}

func detectWith(startPid int, envLabel string, statFn func(int) (stat, error), cmdFn func(int) string) Agent {
	envLabel = strings.TrimSpace(envLabel)
	var fallback Agent
	pid := startPid
	for depth := 0; depth < 16 && pid > 1; depth++ {
		st, err := statFn(pid)
		if err != nil {
			break
		}
		if !skipComms[st.comm] {
			cmdline := cmdFn(pid)
			if agentbusWrapper(cmdline) {
				pid = st.ppid
				continue
			}
			if fallback.Pid == 0 {
				fallback = Agent{Pid: pid, Start: st.start}
			}
			var label string
			if strings.EqualFold(st.comm, "agy") {
				label = "antigravity"
			} else {
				label = matchLabel(cmdline)
			}
			if label != "" {
				if envLabel != "" {
					label = envLabel
				}
				return Agent{Pid: pid, Start: st.start, Label: label}
			}
		}
		pid = st.ppid
	}
	if envLabel != "" && fallback.Pid > 0 {
		return Agent{Pid: fallback.Pid, Start: fallback.Start, Label: envLabel}
	}
	return Agent{}
}

// Alive reports whether pid is still the same process (starttime match).
func Alive(pid int, start string) bool {
	if pid <= 0 {
		return false
	}
	st, err := readStat(pid)
	if err != nil {
		return false
	}
	return start == "" || st.start == start
}

// Supported reports whether this platform can resolve agent ancestry via /proc.
func Supported() bool { return true }

func agentbusWrapper(cmdline string) bool {
	for _, arg := range strings.Fields(cmdline) {
		arg = strings.Trim(arg, "\"'")
		if arg == "agentbus" || strings.HasSuffix(arg, "/agentbus") || strings.HasSuffix(arg, "/agentbus.js") {
			return true
		}
	}
	return false
}

func matchLabel(cmdline string) string {
	cl := strings.ToLower(cmdline)
	fields := strings.Fields(cl)
	if len(fields) == 0 {
		return ""
	}

	// Pass 1: executable basename wins over directory paths and arguments.
	bin := filepath.Base(strings.Trim(fields[0], "\"'"))
	if bin == "agy" || stripScriptExt(bin) == "agy" {
		return "antigravity"
	}
	for _, m := range markers {
		if m.exact {
			if bin == m.needle || stripScriptExt(bin) == m.needle {
				return m.label
			}
		} else if strings.Contains(bin, m.needle) {
			return m.label
		}
	}

	// Pass 2: exact path segments and argument tokens across cmdline in marker
	// priority order (matches /opt/dsh/cli.js, --override_ide_name=antigravity,
	// amp.js, etc. without matching "dsh-projects" or "example"/"sample").
	tokens := cmdlineTokens(fields)
	for _, m := range markers {
		for _, tok := range tokens {
			if tok == m.needle || stripScriptExt(tok) == m.needle {
				return m.label
			}
		}
	}

	// Pass 3: substring scan for longer, unambiguous markers (never exact-only
	// short markers like "dsh" or "amp").
	for _, m := range markers {
		if !m.exact && strings.Contains(cl, m.needle) {
			return m.label
		}
	}
	return ""
}

func cmdlineTokens(fields []string) []string {
	var tokens []string
	for _, f := range fields {
		f = strings.Trim(f, "\"'")
		for _, part := range strings.Split(f, "=") {
			part = strings.Trim(part, "\"'")
			for _, seg := range strings.Split(part, "/") {
				if seg != "" {
					tokens = append(tokens, seg)
				}
			}
		}
	}
	return tokens
}

func stripScriptExt(name string) string {
	for _, ext := range scriptExts {
		if strings.HasSuffix(name, ext) {
			return strings.TrimSuffix(name, ext)
		}
	}
	return name
}

func readStat(pid int) (stat, error) {
	data, err := os.ReadFile(fmt.Sprintf("/proc/%d/stat", pid))
	if err != nil {
		return stat{}, err
	}
	s := string(data)
	open := strings.IndexByte(s, '(')
	closeIdx := strings.LastIndexByte(s, ')')
	if open < 0 || closeIdx < open {
		return stat{}, fmt.Errorf("bad stat line for %d", pid)
	}
	fields := strings.Fields(s[closeIdx+1:])
	if len(fields) < 20 {
		return stat{}, fmt.Errorf("short stat line for %d", pid)
	}
	ppid, _ := strconv.Atoi(fields[1])
	return stat{comm: s[open+1 : closeIdx], ppid: ppid, start: fields[19]}, nil
}

func readCmdline(pid int) string {
	data, err := os.ReadFile(fmt.Sprintf("/proc/%d/cmdline", pid))
	if err != nil {
		return ""
	}
	return strings.ReplaceAll(string(data), "\x00", " ")
}
