//go:build darwin

package procinfo

import (
	"bytes"
	"encoding/binary"
	"fmt"
	"os"
	"os/exec"
	"strings"
	"testing"
)

func buildProcArgs2(execPath string, argv, envp []string) []byte {
	var buf bytes.Buffer
	_ = binary.Write(&buf, binary.LittleEndian, int32(len(argv)))
	buf.WriteString(execPath)
	buf.WriteByte(0)
	// Pad to 8-byte alignment like Darwin's KERN_PROCARGS2.
	for buf.Len()%8 != 0 {
		buf.WriteByte(0)
	}
	for _, a := range argv {
		buf.WriteString(a)
		buf.WriteByte(0)
	}
	for _, e := range envp {
		buf.WriteString(e)
		buf.WriteByte(0)
	}
	return buf.Bytes()
}

func TestParseProcArgs2(t *testing.T) {
	// Standard invocation; envp containing CLAUDE_SESSION_ID must NOT leak into cmdline.
	raw := buildProcArgs2(
		"/opt/homebrew/bin/node",
		[]string{"node", "/opt/dsh/dist/cli.js", "--session", "1"},
		[]string{"CLAUDE_SESSION_ID=leaked", "ANTIGRAVITY_AGENT=1"},
	)
	execPath, cmdline := parseProcArgs2(raw)
	if execPath != "/opt/homebrew/bin/node" {
		t.Fatalf("execPath = %q", execPath)
	}
	if cmdline != "node /opt/dsh/dist/cli.js --session 1" {
		t.Fatalf("cmdline = %q", cmdline)
	}
	if strings.Contains(cmdline, "CLAUDE_SESSION_ID") || strings.Contains(cmdline, "ANTIGRAVITY") {
		t.Fatalf("envp leaked into cmdline: %q", cmdline)
	}
	if got := matchLabel(cmdline); got != "dsh" {
		t.Fatalf("matchLabel(%q) = %q, want dsh", cmdline, got)
	}

	// macOS paths with spaces must stay quoted so Pass 1 executable basename wins.
	spaced := buildProcArgs2(
		"/Users/alice/Library/Application Support/My Tools/agy",
		[]string{"/Users/alice/Library/Application Support/My Tools/agy", "--cwd", "/tmp/claude-project"},
		nil,
	)
	_, spacedCmd := parseProcArgs2(spaced)
	if got := matchLabel(spacedCmd); got != "antigravity" {
		t.Fatalf("matchLabel(%q) = %q, want antigravity", spacedCmd, got)
	}

	// Empty argv entries must still count toward argc so envp never leaks.
	withEmpty := buildProcArgs2(
		"/opt/homebrew/bin/node",
		[]string{"node", "", "/opt/dsh/dist/cli.js"},
		[]string{"ANTIGRAVITY_AGENT=1", "CLAUDE_SESSION_ID=secret"},
	)
	_, withEmptyCmd := parseProcArgs2(withEmpty)
	if strings.Contains(withEmptyCmd, "ANTIGRAVITY") || strings.Contains(withEmptyCmd, "CLAUDE") {
		t.Fatalf("empty argv caused envp leak: %q", withEmptyCmd)
	}
	if got := matchLabel(withEmptyCmd); got != "dsh" {
		t.Fatalf("matchLabel(%q) = %q, want dsh", withEmptyCmd, got)
	}

	// Argument containing both spaces and double quotes stays single-quoted.
	if got := formatDarwinArg(`say "hi" now`); got != `'say "hi" now'` {
		t.Fatalf("formatDarwinArg = %q", got)
	}

	// Truncated/corrupt buffers fail safely.
	for _, bad := range [][]byte{nil, {}, {1, 2}, {0, 0, 0, 0}} {
		if ep, cl := parseProcArgs2(bad); ep != "" || cl != "" {
			t.Errorf("parseProcArgs2(%v) = (%q, %q), want empty", bad, ep, cl)
		}
	}
}

func TestDetectDarwinAncestorWalk(t *testing.T) {
	// Process tree:
	//   100 (Antigravity.app language_server_macos_arm)
	//     -> 200 (-zsh login shell, skipped)
	//       -> 300 (arch -arm64, skipped)
	//         -> 400 (make test)
	//           -> 500 (node .../agentbus.js, npm wrapper skipped)
	procs := map[int]struct {
		p        darwinProc
		execPath string
		cmdline  string
	}{
		500: {
			p:        darwinProc{pid: 500, ppid: 400, comm: "node", start: "1766282248.000500"},
			execPath: "/opt/homebrew/bin/node",
			cmdline:  `"/opt/homebrew/bin/node" "/Users/alice/Library/Application Support/npm/agentbus.js" hook`,
		},
		400: {
			p:        darwinProc{pid: 400, ppid: 300, comm: "make", start: "1766282248.000400"},
			execPath: "/usr/bin/make",
			cmdline:  "make test",
		},
		300: {
			p:        darwinProc{pid: 300, ppid: 200, comm: "arch", start: "1766282248.000300"},
			execPath: "/usr/bin/arch",
			cmdline:  "arch -arm64 make test",
		},
		200: {
			p:        darwinProc{pid: 200, ppid: 100, comm: "-zsh", start: "1766282248.000200"},
			execPath: "/bin/zsh",
			cmdline:  "-zsh -c make test",
		},
		100: {
			p:        darwinProc{pid: 100, ppid: 1, comm: "language_server", start: "1766282248.000100"},
			execPath: "/Applications/Antigravity.app/Contents/Resources/app/extensions/antigravity/bin/language_server_macos_arm",
			cmdline:  `"/Applications/Antigravity.app/Contents/Resources/app/extensions/antigravity/bin/language_server_macos_arm" --standalone`,
		},
	}
	procFn := func(pid int) (darwinProc, error) {
		entry, ok := procs[pid]
		if !ok {
			return darwinProc{}, fmt.Errorf("missing %d", pid)
		}
		return entry.p, nil
	}
	argsFn := func(pid int) (string, string) {
		entry := procs[pid]
		return entry.execPath, entry.cmdline
	}

	got := detectDarwin(500, "", procFn, argsFn)
	if got.Pid != 100 || got.Start != "1766282248.000100" || got.Label != "antigravity" {
		t.Fatalf("without override: got %+v, want pid=100 start=1766282248.000100 label=antigravity", got)
	}

	// AGENTBUS_AGENT still walks to real agent ancestor (pid 100), overriding only Label.
	got = detectDarwin(500, "custom-harness", procFn, argsFn)
	if got.Pid != 100 || got.Start != "1766282248.000100" || got.Label != "custom-harness" {
		t.Fatalf("with override: got %+v, want pid=100 label=custom-harness", got)
	}

	// App bundle where argv[0] is generic ("Electron") but execPath identifies Claude.app.
	electronProcs := map[int]struct {
		p        darwinProc
		execPath string
		cmdline  string
	}{
		200: {
			p:        darwinProc{pid: 200, ppid: 1, comm: "Electron", start: "1766282248.000200"},
			execPath: "/Applications/Claude.app/Contents/MacOS/Electron",
			cmdline:  "Electron --helper",
		},
	}
	got = detectDarwin(200, "", func(pid int) (darwinProc, error) {
		e, ok := electronProcs[pid]
		if !ok {
			return darwinProc{}, fmt.Errorf("missing %d", pid)
		}
		return e.p, nil
	}, func(pid int) (string, string) {
		e := electronProcs[pid]
		return e.execPath, e.cmdline
	})
	if got.Pid != 200 || got.Label != "claude-code" {
		t.Fatalf("app bundle execPath detection: got %+v, want pid=200 label=claude-code", got)
	}

	// Unknown process tree: empty env returns zero Agent; AGENTBUS_AGENT returns first non-shell/non-wrapper ancestor.
	unknownProcs := map[int]struct {
		p        darwinProc
		execPath string
		cmdline  string
	}{
		300: {p: darwinProc{pid: 300, ppid: 200, comm: "/bin/zsh", start: "s300"}, cmdline: "/bin/zsh -c agentbus register"},
		200: {p: darwinProc{pid: 200, ppid: 1, comm: "mybot", start: "s200"}, cmdline: "/opt/mybot/server"},
	}
	uProc := func(pid int) (darwinProc, error) {
		e, ok := unknownProcs[pid]
		if !ok {
			return darwinProc{}, fmt.Errorf("missing %d", pid)
		}
		return e.p, nil
	}
	uArgs := func(pid int) (string, string) {
		e := unknownProcs[pid]
		return e.execPath, e.cmdline
	}
	if got := detectDarwin(300, "", uProc, uArgs); got.Pid != 0 || got.Label != "" {
		t.Fatalf("unknown without env: got %+v, want zero", got)
	}
	if got := detectDarwin(300, "mybot", uProc, uArgs); got.Pid != 200 || got.Label != "mybot" {
		t.Fatalf("unknown with env: got %+v, want pid=200 label=mybot", got)
	}
}

func TestFallbackDarwinSkipsShellAndWrapper(t *testing.T) {
	procs := map[int]struct {
		p        darwinProc
		execPath string
		cmdline  string
	}{
		300: {p: darwinProc{pid: 300, ppid: 200, comm: "node", start: "s300"}, cmdline: "node /opt/homebrew/bin/agentbus.js mcp"},
		200: {p: darwinProc{pid: 200, ppid: 100, comm: "zsh", start: "s200"}, cmdline: "/bin/zsh -c agentbus mcp"},
		100: {p: darwinProc{pid: 100, ppid: 1, comm: "opencode", start: "s100"}, cmdline: "/opt/homebrew/bin/opencode --workspace /tmp"},
	}
	got := fallbackDarwin(300, "", func(pid int) (darwinProc, error) {
		e, ok := procs[pid]
		if !ok {
			return darwinProc{}, fmt.Errorf("missing %d", pid)
		}
		return e.p, nil
	}, func(pid int) (string, string) {
		e := procs[pid]
		return e.execPath, e.cmdline
	})
	if got.Pid != 100 || got.Start != "s100" || got.Label != "opencode" {
		t.Fatalf("fallbackDarwin = %+v, want pid=100 start=s100 label=opencode", got)
	}
}

func TestDarwinLiveSysctlRoundTrip(t *testing.T) {
	// Self process must be readable via kern.proc.pid and kern.procargs2.
	selfPid := os.Getpid()
	p, err := readDarwinProc(selfPid)
	if err != nil {
		t.Fatalf("readDarwinProc(self): %v", err)
	}
	if p.pid != selfPid || p.start == "" || p.comm == "" || p.zombie {
		t.Fatalf("unexpected self darwinProc: %+v", p)
	}
	execPath, cmdline := readDarwinProcArgs(selfPid)
	if execPath == "" || cmdline == "" {
		t.Fatalf("readDarwinProcArgs(self) returned empty: execPath=%q cmdline=%q", execPath, cmdline)
	}
	if !Alive(selfPid, p.start) {
		t.Fatalf("Alive(self, %q) = false", p.start)
	}
	if Alive(selfPid, "0.000000") {
		t.Fatal("Alive(self, wrong-start) = true")
	}

	// Spawned child process round-trip: Alive true while running, false after exit.
	cmd := exec.Command("sleep", "5")
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	pid := cmd.Process.Pid
	a := FallbackAgent(pid)
	if a.Pid != pid || a.Start == "" {
		t.Fatalf("FallbackAgent(%d) = %+v", pid, a)
	}
	if !Alive(pid, a.Start) {
		t.Fatalf("Alive(%d, %q) = false for live child", pid, a.Start)
	}
	_ = cmd.Process.Kill()
	_ = cmd.Wait()
	if Alive(pid, a.Start) {
		t.Fatalf("Alive(%d, %q) = true for dead child", pid, a.Start)
	}
	if Alive(999999999, "") {
		t.Fatal("Alive(999999999) = true")
	}
}
