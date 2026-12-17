//go:build windows

package procinfo

import (
	"context"
	"os"
	"os/exec"
	"strconv"
	"strings"
	"time"
	"unsafe"

	"golang.org/x/sys/windows"
)

type Agent struct {
	Pid   int
	Start string
	Label string
}

type winProcess struct {
	pid  int
	ppid int
	comm string
}

func Detect() Agent {
	return detectWindows(os.Getppid(), strings.TrimSpace(os.Getenv("AGENTBUS_AGENT")), processSnapshot(), windowsCommandLine)
}

func detectWindows(startPid int, envLabel string, processes map[int]winProcess, cmdFn func(int) string) Agent {
	var fallback Agent
	pid := startPid
	for depth := 0; depth < 16 && pid > 0; depth++ {
		proc, ok := processes[pid]
		if !ok {
			break
		}
		comm := normalizedComm(proc.comm)
		if skipComms[comm] {
			pid = proc.ppid
			continue
		}
		cmdline := proc.comm
		if commandLineRuntimes[comm] {
			cmdline = cmdFn(pid)
		}
		if comm == "agentbus" || agentbusWrapper(cmdline) {
			pid = proc.ppid
			continue
		}
		start := processStart(pid)
		if fallback.Pid == 0 {
			fallback = Agent{Pid: pid, Start: start}
		}
		label := matchLabel(cmdline)
		if label == "" {
			label = matchLabel(proc.comm)
		}
		if comm == "agy" {
			label = "antigravity"
		}
		if label != "" {
			if envLabel != "" {
				label = envLabel
			}
			return Agent{Pid: pid, Start: start, Label: label}
		}
		pid = proc.ppid
	}
	if envLabel != "" && fallback.Pid > 0 {
		fallback.Label = envLabel
		return fallback
	}
	return Agent{}
}

var commandLineRuntimes = map[string]bool{
	"node": true, "nodejs": true, "bun": true, "deno": true,
	"python": true, "python3": true, "pythonw": true,
}

func normalizedComm(comm string) string {
	comm = strings.ToLower(strings.TrimSpace(comm))
	for _, ext := range []string{".exe", ".cmd", ".bat", ".com"} {
		comm = strings.TrimSuffix(comm, ext)
	}
	return comm
}

func processSnapshot() map[int]winProcess {
	handle, err := windows.CreateToolhelp32Snapshot(windows.TH32CS_SNAPPROCESS, 0)
	if err != nil {
		return nil
	}
	defer windows.CloseHandle(handle)
	processes := map[int]winProcess{}
	entry := windows.ProcessEntry32{Size: uint32(unsafe.Sizeof(windows.ProcessEntry32{}))}
	if err := windows.Process32First(handle, &entry); err != nil {
		return processes
	}
	for {
		pid := int(entry.ProcessID)
		processes[pid] = winProcess{
			pid: pid, ppid: int(entry.ParentProcessID),
			comm: windows.UTF16ToString(entry.ExeFile[:]),
		}
		if err := windows.Process32Next(handle, &entry); err != nil {
			break
		}
	}
	return processes
}

func processStart(pid int) string {
	if pid <= 0 {
		return ""
	}
	handle, err := windows.OpenProcess(windows.PROCESS_QUERY_LIMITED_INFORMATION, false, uint32(pid))
	if err != nil {
		return ""
	}
	defer windows.CloseHandle(handle)
	var creation, exit, kernel, user windows.Filetime
	if err := windows.GetProcessTimes(handle, &creation, &exit, &kernel, &user); err != nil {
		return ""
	}
	return strconv.FormatInt(creation.Nanoseconds(), 10)
}

func Alive(pid int, start string) bool {
	if pid <= 0 {
		return false
	}
	handle, err := windows.OpenProcess(windows.PROCESS_QUERY_LIMITED_INFORMATION, false, uint32(pid))
	if err != nil {
		return false
	}
	defer windows.CloseHandle(handle)
	var exitCode uint32
	if err := windows.GetExitCodeProcess(handle, &exitCode); err != nil || exitCode != uint32(259) {
		return false
	}
	if start == "" {
		return true
	}
	var creation, exit, kernel, user windows.Filetime
	if err := windows.GetProcessTimes(handle, &creation, &exit, &kernel, &user); err != nil {
		return false
	}
	return strconv.FormatInt(creation.Nanoseconds(), 10) == start
}

func FallbackAgent(pid int) Agent {
	if pid <= 0 {
		return Agent{}
	}
	proc, ok := processSnapshot()[pid]
	if !ok || skipComms[normalizedComm(proc.comm)] {
		return Agent{}
	}
	envLabel := strings.TrimSpace(os.Getenv("AGENTBUS_AGENT"))
	start := processStart(pid)
	if envLabel != "" {
		return Agent{Pid: pid, Start: start, Label: envLabel}
	}
	label := matchLabel(proc.comm)
	if commandLineRuntimes[normalizedComm(proc.comm)] {
		if detected := matchLabel(windowsCommandLine(pid)); detected != "" {
			label = detected
		}
	}
	if label == "" {
		label = "unknown"
	}
	return Agent{Pid: pid, Start: start, Label: label}
}

func windowsCommandLine(pid int) string {
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	script := "[Console]::OutputEncoding=[System.Text.Encoding]::UTF8; " +
		"Get-CimInstance Win32_Process -Filter 'ProcessId = " + strconv.Itoa(pid) +
		"' | Select-Object -ExpandProperty CommandLine"
	out, err := exec.CommandContext(ctx, "powershell.exe", "-NoProfile", "-NonInteractive", "-Command", script).Output()
	if err != nil {
		return ""
	}
	return strings.TrimSpace(strings.TrimPrefix(string(out), "\ufeff"))
}
