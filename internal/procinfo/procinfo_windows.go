//go:build windows

package procinfo

import (
	"os"
	"runtime"
	"strconv"
	"strings"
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
	return detectWindows(os.Getppid(), strings.TrimSpace(os.Getenv("AGENTBUS_AGENT")), processSnapshot(), processStart, windowsCommandLine)
}

func detectWindows(startPid int, envLabel string, processes map[int]winProcess, startFn func(int) string, cmdFn func(int) string) Agent {
	var fallback Agent
	pid := startPid
	seen := map[int]bool{}
	for depth := 0; depth < 16 && pid > 0; depth++ {
		if seen[pid] {
			break
		}
		seen[pid] = true
		proc, ok := processes[pid]
		if !ok {
			break
		}
		comm := normalizedComm(proc.comm)
		if skipComms[comm] {
			pid = proc.ppid
			continue
		}
		cmdline := strings.TrimSpace(cmdFn(pid))
		if cmdline == "" {
			cmdline = proc.comm
		}
		if comm == "agentbus" || agentbusWrapper(cmdline) {
			pid = proc.ppid
			continue
		}
		start := startFn(pid)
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
	return fallbackWindows(pid, strings.TrimSpace(os.Getenv("AGENTBUS_AGENT")), processSnapshot(), processStart, windowsCommandLine)
}

func fallbackWindows(startPid int, envLabel string, processes map[int]winProcess, startFn func(int) string, cmdFn func(int) string) Agent {
	pid := startPid
	seen := map[int]bool{}
	for depth := 0; depth < 16 && pid > 0; depth++ {
		if seen[pid] {
			break
		}
		seen[pid] = true
		proc, ok := processes[pid]
		if !ok {
			break
		}
		comm := normalizedComm(proc.comm)
		if skipComms[comm] {
			pid = proc.ppid
			continue
		}
		cmdline := strings.TrimSpace(cmdFn(pid))
		if cmdline == "" {
			cmdline = proc.comm
		}
		if comm == "agentbus" || agentbusWrapper(cmdline) {
			pid = proc.ppid
			continue
		}
		start := startFn(pid)
		if envLabel != "" {
			return Agent{Pid: pid, Start: start, Label: envLabel}
		}
		label := matchLabel(cmdline)
		if label == "" {
			label = matchLabel(proc.comm)
		}
		if comm == "agy" {
			label = "antigravity"
		}
		if label == "" {
			label = "unknown"
		}
		return Agent{Pid: pid, Start: start, Label: label}
	}
	return Agent{}
}

// windowsCommandLine reads a process's command line directly via Win32
// NtQueryInformationProcess(ProcessCommandLineInformation) without spawning
// external shells or flashing console windows.
func windowsCommandLine(pid int) string {
	if pid <= 0 {
		return ""
	}
	handle, err := windows.OpenProcess(windows.PROCESS_QUERY_LIMITED_INFORMATION, false, uint32(pid))
	if err != nil {
		return ""
	}
	defer windows.CloseHandle(handle)

	wordSize := uint32(unsafe.Sizeof(uintptr(0)))
	size := uint32(1024)
	for attempt := 0; attempt < 4; attempt++ {
		words := make([]uintptr, (size+wordSize-1)/wordSize)
		bufBytes := uint32(len(words)) * wordSize
		var retLen uint32
		err := windows.NtQueryInformationProcess(
			handle,
			windows.ProcessCommandLineInformation,
			unsafe.Pointer(&words[0]),
			bufBytes,
			&retLen,
		)
		if err == nil {
			us := (*windows.NTUnicodeString)(unsafe.Pointer(&words[0]))
			if us.Buffer == nil || us.Length == 0 {
				runtime.KeepAlive(words)
				return ""
			}
			// us.Length is in bytes; decode strictly within the allocated buffer.
			n := int(us.Length / 2)
			base := uintptr(unsafe.Pointer(&words[0]))
			bufPtr := uintptr(unsafe.Pointer(us.Buffer))
			end := base + uintptr(bufBytes)
			if bufPtr < base || bufPtr >= end {
				runtime.KeepAlive(words)
				return ""
			}
			maxUnits := int((end - bufPtr) / 2)
			if n > maxUnits {
				n = maxUnits
			}
			if n <= 0 {
				runtime.KeepAlive(words)
				return ""
			}
			out := strings.TrimSpace(windows.UTF16ToString(unsafe.Slice(us.Buffer, n)))
			runtime.KeepAlive(words)
			return out
		}
		if err == windows.STATUS_INFO_LENGTH_MISMATCH || err == windows.STATUS_BUFFER_TOO_SMALL || err == windows.STATUS_BUFFER_OVERFLOW {
			if retLen > size {
				size = retLen
			} else {
				size *= 2
			}
			if size > 1<<20 {
				return ""
			}
			continue
		}
		return ""
	}
	return ""
}
