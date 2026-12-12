//go:build linux

package procinfo

import (
	"fmt"
	"testing"
)

func TestAgentbusWrapper(t *testing.T) {
	cases := map[string]bool{
		"node /tmp/prefix/bin/agentbus register --session sid:a":                           true,
		"node /tmp/prefix/lib/node_modules/@aixyzstudio/agentbus-cli/bin/agentbus.js hook": true,
		"/home/coder/.local/bin/agentbus hook":                                             true,
		"node /home/coder/agentbus/test/native-push.mjs":                                   false,
		"/opt/zcode/zcode.cjs --session abc":                                               false,
		"kimi --prompt test":                                                               false,
	}
	for cmdline, want := range cases {
		if got := agentbusWrapper(cmdline); got != want {
			t.Errorf("agentbusWrapper(%q) = %v, want %v", cmdline, got, want)
		}
	}
}

func TestMatchLabel(t *testing.T) {
	cases := map[string]string{
		"agy --conversation=1a9101c0-ee7b-4ff2-8d7d-9aa3aed80c67":                                                     "antigravity",
		"/home/coder/.local/bin/agy --conversation=abc":                                                               "antigravity",
		"/home/coder/.gemini/antigravity-cli/bin/language_server":                                                     "antigravity",
		"/home/coder/dsh-projects/antigravity-webui/bin/language_server --standalone --override_ide_name antigravity": "antigravity",
		"/home/coder/dsh-projects/antigravity-webui/bin/language_server --standalone":                                 "antigravity",
		"python3 /home/coder/dsh-projects/my-app/main.py":                                                             "",
		"/usr/local/bin/dsh --interactive":                                                                            "dsh",
		"node /opt/dsh/dist/cli.js --session 1":                                                                       "dsh",
		"node /home/coder/example/sample.js --timestamp=123":                                                          "",
		"python3 /tmp/sample_example_timestamp.py":                                                                    "",
		"node /home/coder/example/claude.js":                                                                          "claude-code",
		"/usr/local/bin/amp --prompt hi":                                                                              "amp",
		"node /usr/lib/node_modules/@sourcegraph/amp/bin/amp.js":                                                      "amp",
		"claude --cwd /home/coder/kimi-project":                                                                       "claude-code",
		"/opt/zcode/zcode.cjs --session abc":                                                                          "zcode",
		"python3 /tmp/strategy.py":                                                                                    "",
		"gemini --prompt hi":                                                                                          "gemini",
		"":                                                                                                            "",
	}
	for cmdline, want := range cases {
		if got := matchLabel(cmdline); got != want {
			t.Errorf("matchLabel(%q) = %q, want %q", cmdline, got, want)
		}
	}
}

func TestDetectAgentbusAgentOverrideWalksToRealAncestor(t *testing.T) {
	// Process tree:
	//   100 (antigravity language_server in dsh-projects)
	//     -> 200 (bash, skipped)
	//       -> 300 (make test)
	//         -> 400 (python3 runner.py)
	//           -> 500 (node .../bin/agentbus.js, wrapper skipped)
	procs := map[int]struct {
		st  stat
		cmd string
	}{
		500: {stat{comm: "node", ppid: 400, start: "s500"}, "node /usr/bin/agentbus.js announce"},
		400: {stat{comm: "python3", ppid: 300, start: "s400"}, "python3 /home/coder/example/runner.py"},
		300: {stat{comm: "make", ppid: 200, start: "s300"}, "make test"},
		200: {stat{comm: "bash", ppid: 100, start: "s200"}, "bash -c make test"},
		100: {stat{comm: "language_server", ppid: 1, start: "s100"}, "/home/coder/dsh-projects/antigravity-webui/bin/language_server --standalone"},
	}
	statFn := func(pid int) (stat, error) {
		p, ok := procs[pid]
		if !ok {
			return stat{}, fmt.Errorf("missing %d", pid)
		}
		return p.st, nil
	}
	cmdFn := func(pid int) string { return procs[pid].cmd }

	// Without AGENTBUS_AGENT: detects real antigravity ancestor (pid 100), not dsh or python3/make.
	got := detectWith(500, "", statFn, cmdFn)
	if got.Pid != 100 || got.Start != "s100" || got.Label != "antigravity" {
		t.Fatalf("without override: got %+v, want pid=100 start=s100 label=antigravity", got)
	}

	// With AGENTBUS_AGENT: STILL walks to pid 100 (not transient python3 pid 400 or make pid 300),
	// and only overrides the returned Label.
	got = detectWith(500, "custom-harness", statFn, cmdFn)
	if got.Pid != 100 || got.Start != "s100" || got.Label != "custom-harness" {
		t.Fatalf("with override: got %+v, want pid=100 start=s100 label=custom-harness", got)
	}

	// When no known agent exists anywhere in the chain, AGENTBUS_AGENT falls back to the first
	// non-shell/non-wrapper ancestor, while empty env returns zero Agent.
	unknownProcs := map[int]struct {
		st  stat
		cmd string
	}{
		300: {stat{comm: "bash", ppid: 200, start: "s300"}, "bash -c agentbus register"},
		200: {stat{comm: "mybot", ppid: 1, start: "s200"}, "/opt/mybot/server"},
	}
	uStat := func(pid int) (stat, error) {
		p, ok := unknownProcs[pid]
		if !ok {
			return stat{}, fmt.Errorf("missing %d", pid)
		}
		return p.st, nil
	}
	uCmd := func(pid int) string { return unknownProcs[pid].cmd }

	if got := detectWith(300, "", uStat, uCmd); got.Pid != 0 || got.Label != "" {
		t.Fatalf("plain unknown without env: got %+v, want zero", got)
	}
	if got := detectWith(300, "mybot", uStat, uCmd); got.Pid != 200 || got.Label != "mybot" {
		t.Fatalf("unknown with env override: got %+v, want pid=200 label=mybot", got)
	}
}
