//go:build windows

package procinfo

import (
	"os"
	"os/exec"
	"strconv"
	"strings"
	"testing"
	"time"
)

func TestDetectWindowsNodeAgentAndWrapper(t *testing.T) {
	processes := map[int]winProcess{
		100: {pid: 100, ppid: 90, comm: "agentbus.exe"},
		90:  {pid: 90, ppid: 80, comm: "node.exe"},
		80:  {pid: 80, ppid: 70, comm: "powershell.exe"},
		70:  {pid: 70, ppid: 0, comm: "KIMI.EXE"},
	}
	commands := map[int]string{
		100: `C:\agentbus\agentbus.exe hook`,
		90:  `node C:\agentbus\bin\agentbus.js hook`,
	}
	starts := func(pid int) string { return strconv.Itoa(pid * 10) }
	got := detectWindows(100, "", processes, starts, func(pid int) string { return commands[pid] })
	if got.Pid != 70 || got.Start != "700" || got.Label != "kimi" {
		t.Fatalf("detectWindows = %+v", got)
	}
}

func TestDetectWindowsFindsNodeScript(t *testing.T) {
	processes := map[int]winProcess{
		20: {pid: 20, ppid: 10, comm: "node.exe"},
		10: {pid: 10, ppid: 0, comm: "cmd.exe"},
	}
	starts := func(pid int) string { return strconv.Itoa(pid * 10) }
	got := detectWindows(20, "", processes, starts, func(int) string {
		return `node "C:\Users\test\AppData\Roaming\npm\node_modules\@anthropic-ai\claude-code\cli.js"`
	})
	if got.Pid != 20 || got.Label != "claude-code" {
		t.Fatalf("detectWindows = %+v", got)
	}
}

func TestDetectWindowsFindsAntigravityNativeBinaryAndGuardsCycles(t *testing.T) {
	processes := map[int]winProcess{
		300: {pid: 300, ppid: 200, comm: "cmd.exe"},
		200: {pid: 200, ppid: 100, comm: "language_server_windows_x64.exe"},
		100: {pid: 100, ppid: 0, comm: "explorer.exe"},
	}
	commands := map[int]string{
		200: `"C:\Users\test\AppData\Local\Programs\bin\language_server_windows_x64.exe" --standalone --override_ide_name antigravity`,
	}
	starts := func(pid int) string { return strconv.Itoa(pid * 10) }
	got := detectWindows(300, "", processes, starts, func(pid int) string { return commands[pid] })
	if got.Pid != 200 || got.Label != "antigravity" {
		t.Fatalf("antigravity detectWindows = %+v", got)
	}

	cyclic := map[int]winProcess{
		10: {pid: 10, ppid: 20, comm: "custom.exe"},
		20: {pid: 20, ppid: 10, comm: "parent.exe"},
	}
	calls := 0
	got = detectWindows(10, "", cyclic, starts, func(pid int) string {
		calls++
		return cyclic[pid].comm
	})
	if got.Pid != 0 || calls != 2 {
		t.Fatalf("cycle guard failed: got=%+v calls=%d", got, calls)
	}
}

func TestFallbackWindowsSkipsWrappersAndShells(t *testing.T) {
	processes := map[int]winProcess{
		400: {pid: 400, ppid: 300, comm: "node.exe"},
		300: {pid: 300, ppid: 200, comm: "cmd.exe"},
		200: {pid: 200, ppid: 0, comm: "Cursor.exe"},
	}
	commands := map[int]string{
		400: `node "C:\Users\test\AppData\Roaming\npm\node_modules\@aixyzstudio\agentbus-cli\bin\agentbus.js" mcp`,
		300: `cmd.exe /c agentbus mcp`,
		200: `"C:\Program Files\Cursor\Cursor.exe"`,
	}
	starts := func(pid int) string { return strconv.Itoa(pid * 10) }
	got := fallbackWindows(400, "", processes, starts, func(pid int) string { return commands[pid] })
	if got.Pid != 200 || got.Start != "2000" || got.Label != "unknown" {
		t.Fatalf("fallbackWindows = %+v, want pid=200 unknown", got)
	}
}

func TestWindowsCommandLineDirectNTQuery(t *testing.T) {
	selfCmd := windowsCommandLine(os.Getpid())
	if selfCmd == "" || !strings.Contains(strings.ToLower(selfCmd), "procinfo") {
		t.Fatalf("windowsCommandLine(self) = %q", selfCmd)
	}
	cmd := exec.Command("cmd.exe", "/c", "ping", "-n", "6", "127.0.0.1")
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	defer func() {
		_ = cmd.Process.Kill()
		_ = cmd.Wait()
	}()
	childCmd := windowsCommandLine(cmd.Process.Pid)
	if !strings.Contains(strings.ToLower(childCmd), "127.0.0.1") {
		t.Fatalf("windowsCommandLine(child) = %q", childCmd)
	}
}

func TestWindowsProcessLivenessAndStartTime(t *testing.T) {
	selfStart := processStart(os.Getpid())
	if selfStart == "" || !Alive(os.Getpid(), selfStart) {
		t.Fatalf("current process start %q is not alive", selfStart)
	}
	if Alive(os.Getpid(), "1") {
		t.Fatal("PID reuse guard accepted a different start time")
	}
	cmd := exec.Command("cmd.exe", "/c", "ping", "-n", "6", "127.0.0.1")
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	pid := cmd.Process.Pid
	start := processStart(pid)
	if start == "" || !Alive(pid, start) {
		t.Fatalf("child %d start %q is not alive", pid, start)
	}
	_ = cmd.Process.Kill()
	_ = cmd.Wait()
	deadline := time.Now().Add(2 * time.Second)
	for Alive(pid, start) && time.Now().Before(deadline) {
		time.Sleep(20 * time.Millisecond)
	}
	if Alive(pid, start) {
		t.Fatal("terminated process is still alive")
	}
	if _, err := strconv.ParseInt(start, 10, 64); err != nil {
		t.Fatalf("start time %q is not numeric: %v", start, err)
	}
}
