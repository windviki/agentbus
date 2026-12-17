//go:build windows

package procinfo

import (
	"os"
	"os/exec"
	"strconv"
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
	got := detectWindows(100, "", processes, func(pid int) string { return commands[pid] })
	if got.Pid != 70 || got.Label != "kimi" {
		t.Fatalf("detectWindows = %+v", got)
	}
}

func TestDetectWindowsFindsNodeScript(t *testing.T) {
	processes := map[int]winProcess{
		20: {pid: 20, ppid: 10, comm: "node.exe"},
		10: {pid: 10, ppid: 0, comm: "cmd.exe"},
	}
	got := detectWindows(20, "", processes, func(int) string {
		return `node "C:\Users\test\AppData\Roaming\npm\node_modules\@anthropic-ai\claude-code\cli.js"`
	})
	if got.Pid != 20 || got.Label != "claude-code" {
		t.Fatalf("detectWindows = %+v", got)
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
