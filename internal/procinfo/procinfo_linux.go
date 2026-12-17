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
	"strconv"
	"strings"
)

// Agent describes the detected owning agent process.
type Agent struct {
	Pid   int
	Start string // /proc starttime field, guards against PID reuse
	Label string // claude-code, zcode, kimi, dsh, ...
}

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

func agentbusWrapper(cmdline string) bool {
	for _, arg := range strings.Fields(cmdline) {
		arg = strings.Trim(arg, "\"'")
		if arg == "agentbus" || strings.HasSuffix(arg, "/agentbus") || strings.HasSuffix(arg, "/agentbus.js") {
			return true
		}
	}
	return false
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
