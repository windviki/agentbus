package procinfo

import "testing"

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
		`node "C:\Users\test\AppData\Roaming\npm\node_modules\@anthropic-ai\claude-code\cli.js"`:                      "claude-code",
		`C:\Program Files\Kimi\kimi.exe --cwd C:\work`:                                                                "kimi",
		`"C:\Program Files\My Tools\agy.exe" --cwd C:\work\claude`:                                                    "antigravity",
		`C:\Program Files\My Tools\agy.exe --cwd C:\work\claude`:                                                      "antigravity",
		`C:\Program Files\Antigravity\language_server_windows_x64.exe --standalone --override_ide_name antigravity`:   "antigravity",
		`C:\tools\dsh.cmd --interactive`:                                                                              "dsh",
		"":                                                                                                            "",
	}
	for cmdline, want := range cases {
		if got := matchLabel(cmdline); got != want {
			t.Errorf("matchLabel(%q) = %q, want %q", cmdline, got, want)
		}
	}
}

func TestAgentbusWrapperWindowsVariants(t *testing.T) {
	cases := map[string]bool{
		`node "C:\Users\John Doe\AppData\Roaming\npm\node_modules\@aixyzstudio\agentbus-cli\bin\agentbus.js" hook`: true,
		`"C:\Users\Alice\AppData\Local\Programs\agentbus\bin\agentbus.exe" hook`:                                   true,
		`C:\Users\Alice\AppData\Roaming\npm\agentbus.cmd hook`:                                                     true,
		`C:\Users\Alice\AppData\Roaming\npm\agentbus.bat hook`:                                                     true,
		`pwsh -File C:\Users\Alice\AppData\Roaming\npm\agentbus.ps1 hook`:                                          true,
		`pwsh -ExecutionPolicy Bypass -File "C:\Program Files\agentbus\agentbus.ps1" hook`:                         true,
		`cmd.exe /d /c agentbus mcp`: true,
		`cmd.exe /d /c "C:\Users\Alice\AppData\Local\Programs\agentbus\bin\agentbus.exe" hook`: true,
		`env FOO=bar /tmp/prefix/bin/agentbus register --session sid:a`:                        true,
		`arch -arm64 /opt/homebrew/bin/agentbus hook`:                                          true,
		`arch -arch x86_64 node "/Users/alice/Library/Application Support/agentbus.js" hook`:   true,
		`"/Users/alice/Library/Application Support/agentbus" hook`:                             true,
		`node /opt/dsh/cli.js --cwd G:\projects\agentbus`:                                      false,
		`claude --cwd G:\projects\agentbus`:                                                    false,
		`codex -C /home/user/agentbus`:                                                         false,
		`language_server_windows_x64.exe --workspace G:\projects\agentbus`:                     false,
		`node "C:\Users\Alice\project\agentbus-test.js"`:                                       false,
	}
	for cmdline, want := range cases {
		if got := agentbusWrapper(cmdline); got != want {
			t.Errorf("agentbusWrapper(%q) = %v, want %v", cmdline, got, want)
		}
	}
}
