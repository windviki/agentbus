//go:build darwin

// Package procinfo discovers which CLI agent process (if any) owns the
// current process on macOS using native Darwin sysctl queries
// (kern.proc.pid and kern.procargs2), without spawning external shells.
// This powers stable per-session identity ("pid:<pid>:<start>"), pid→sid
// recovery for Bash tool subprocesses, and immediate PID + start-time
// liveness checks.
package procinfo

import (
	"bytes"
	"encoding/binary"
	"fmt"
	"os"
	"strings"

	"golang.org/x/sys/unix"
)

// Agent describes the detected owning agent process.
type Agent struct {
	Pid   int
	Start string // microsecond-precision p_starttime ("<sec>.<usec>"), guards against PID reuse
	Label string // claude-code, zcode, kimi, dsh, antigravity, ...
}

// darwinSZOMB matches SZOMB in Darwin <sys/proc.h>.
const darwinSZOMB = 5

type darwinProc struct {
	pid    int
	ppid   int
	comm   string
	start  string
	zombie bool
}

// Detect walks the ancestor chain via Darwin sysctl and returns the first
// process that looks like a known CLI agent. AGENTBUS_AGENT, when set,
// overrides the detected label while still walking to the real agent ancestor
// PID (falling back to the first non-shell/non-wrapper ancestor only when no
// known agent exists).
func Detect() Agent {
	return detectDarwin(os.Getppid(), strings.TrimSpace(os.Getenv("AGENTBUS_AGENT")), readDarwinProc, readDarwinProcArgs)
}

func detectDarwin(startPid int, envLabel string, procFn func(int) (darwinProc, error), argsFn func(int) (string, string)) Agent {
	var fallback Agent
	pid := startPid
	seen := map[int]bool{}
	for depth := 0; depth < 16 && pid > 1; depth++ {
		if seen[pid] {
			break
		}
		seen[pid] = true
		proc, err := procFn(pid)
		if err != nil {
			break
		}
		comm := normalizeUnixComm(proc.comm)
		if proc.zombie || skipComms[comm] {
			pid = proc.ppid
			continue
		}
		execPath, cmdline := argsFn(pid)
		if cmdline == "" {
			cmdline = execPath
		}
		if cmdline == "" {
			cmdline = proc.comm
		}
		if comm == "agentbus" || agentbusWrapper(cmdline) {
			pid = proc.ppid
			continue
		}
		if fallback.Pid == 0 {
			fallback = Agent{Pid: pid, Start: proc.start}
		}
		label := darwinAgentLabel(comm, cmdline, execPath)
		if label != "" {
			if envLabel != "" {
				label = envLabel
			}
			return Agent{Pid: pid, Start: proc.start, Label: label}
		}
		pid = proc.ppid
	}
	if envLabel != "" && fallback.Pid > 0 {
		fallback.Label = envLabel
		return fallback
	}
	return Agent{}
}

// FallbackAgent builds a best-effort identity starting at pid (the MCP
// server's parent), walking past shells and agentbus wrappers.
func FallbackAgent(pid int) Agent {
	return fallbackDarwin(pid, strings.TrimSpace(os.Getenv("AGENTBUS_AGENT")), readDarwinProc, readDarwinProcArgs)
}

func fallbackDarwin(startPid int, envLabel string, procFn func(int) (darwinProc, error), argsFn func(int) (string, string)) Agent {
	pid := startPid
	seen := map[int]bool{}
	for depth := 0; depth < 16 && pid > 1; depth++ {
		if seen[pid] {
			break
		}
		seen[pid] = true
		proc, err := procFn(pid)
		if err != nil {
			break
		}
		comm := normalizeUnixComm(proc.comm)
		if proc.zombie || skipComms[comm] {
			pid = proc.ppid
			continue
		}
		execPath, cmdline := argsFn(pid)
		if cmdline == "" {
			cmdline = execPath
		}
		if cmdline == "" {
			cmdline = proc.comm
		}
		if comm == "agentbus" || agentbusWrapper(cmdline) {
			pid = proc.ppid
			continue
		}
		if envLabel != "" {
			return Agent{Pid: pid, Start: proc.start, Label: envLabel}
		}
		label := darwinAgentLabel(comm, cmdline, execPath)
		if label == "" {
			label = "unknown"
		}
		return Agent{Pid: pid, Start: proc.start, Label: label}
	}
	return Agent{}
}

func darwinAgentLabel(comm, cmdline, execPath string) string {
	if comm == "agy" {
		return "antigravity"
	}
	if label := matchLabel(cmdline); label != "" {
		return label
	}
	if execPath != "" && execPath != cmdline {
		if label := matchLabel(formatDarwinArg(execPath)); label != "" {
			return label
		}
	}
	return matchLabel(comm)
}

// Alive reports whether pid is still the same live (non-zombie) process.
// Start-time comparison uses Darwin's UTC microsecond p_starttime, which is
// independent of locale and timezone.
func Alive(pid int, start string) bool {
	if pid <= 0 {
		return false
	}
	proc, err := readDarwinProc(pid)
	if err != nil || proc.zombie {
		return false
	}
	return start == "" || proc.start == start
}

func readDarwinProc(pid int) (darwinProc, error) {
	if pid <= 0 {
		return darwinProc{}, fmt.Errorf("invalid pid %d", pid)
	}
	kp, err := unix.SysctlKinfoProc("kern.proc.pid", pid)
	if err != nil {
		return darwinProc{}, err
	}
	if int(kp.Proc.P_pid) != pid {
		return darwinProc{}, fmt.Errorf("pid %d not found", pid)
	}
	return darwinProc{
		pid:    pid,
		ppid:   int(kp.Eproc.Ppid),
		comm:   unix.ByteSliceToString(kp.Proc.P_comm[:]),
		start:  fmt.Sprintf("%d.%06d", kp.Proc.P_starttime.Sec, kp.Proc.P_starttime.Usec),
		zombie: kp.Proc.P_stat == darwinSZOMB,
	}, nil
}

func readDarwinProcArgs(pid int) (execPath, cmdline string) {
	if pid <= 0 {
		return "", ""
	}
	buf, err := unix.SysctlRaw("kern.procargs2", pid)
	if err != nil || len(buf) == 0 {
		return "", ""
	}
	return parseProcArgs2(buf)
}

// parseProcArgs2 decodes Darwin's KERN_PROCARGS2 buffer:
//
//	[int32 argc][exec_path\0][\0 padding...][argv[0]\0]...[argv[argc-1]\0][envp...]
//
// Parsing stops strictly after argc arguments so environment variables never
// leak into agent label matching. Arguments containing whitespace are quoted
// so macOS paths like "/Users/u/Library/Application Support/..." remain intact.
func parseProcArgs2(buf []byte) (execPath, cmdline string) {
	if len(buf) < 4 {
		return "", ""
	}
	argc := int(int32(binary.LittleEndian.Uint32(buf[:4])))
	if argc <= 0 {
		return "", ""
	}
	rest := buf[4:]
	end := bytes.IndexByte(rest, 0)
	if end < 0 {
		execPath = strings.TrimSpace(string(rest))
		return execPath, formatDarwinArg(execPath)
	}
	execPath = strings.TrimSpace(string(rest[:end]))
	pos := end
	for pos < len(rest) && rest[pos] == 0 {
		pos++
	}
	var args []string
	for i := 0; i < argc && pos < len(rest); i++ {
		next := bytes.IndexByte(rest[pos:], 0)
		var tok string
		if next < 0 {
			tok = string(rest[pos:])
			pos = len(rest)
		} else {
			tok = string(rest[pos : pos+next])
			pos += next + 1
		}
		if tok != "" {
			args = append(args, formatDarwinArg(tok))
		}
	}
	if len(args) == 0 && execPath != "" {
		return execPath, formatDarwinArg(execPath)
	}
	return execPath, strings.Join(args, " ")
}

func formatDarwinArg(tok string) string {
	if !strings.ContainsAny(tok, " \t") {
		return tok
	}
	if len(tok) >= 2 && ((tok[0] == '"' && tok[len(tok)-1] == '"') || (tok[0] == '\'' && tok[len(tok)-1] == '\'')) {
		return tok
	}
	if !strings.ContainsRune(tok, '"') {
		return `"` + tok + `"`
	}
	if !strings.ContainsRune(tok, '\'') {
		return `'` + tok + `'`
	}
	return `"` + strings.ReplaceAll(tok, `"`, "") + `"`
}
