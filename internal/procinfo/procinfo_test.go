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
		`C:\tools\dsh.cmd --interactive`:                                                                              "dsh",
		"":                                                                                                            "",
	}
	for cmdline, want := range cases {
		if got := matchLabel(cmdline); got != want {
			t.Errorf("matchLabel(%q) = %q, want %q", cmdline, got, want)
		}
	}
}
