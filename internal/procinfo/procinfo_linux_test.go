//go:build linux

package procinfo

import "testing"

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

func TestMatchLabelAntigravity(t *testing.T) {
	cases := map[string]string{
		"agy --conversation=1a9101c0-ee7b-4ff2-8d7d-9aa3aed80c67": "antigravity",
		"/home/coder/.local/bin/agy --conversation=abc":           "antigravity",
		"/home/coder/.gemini/antigravity-cli/bin/language_server": "antigravity",
		"python3 /tmp/strategy.py":                                "",
		"gemini --prompt hi":                                      "gemini",
	}
	for cmdline, want := range cases {
		if got := matchLabel(cmdline); got != want {
			t.Errorf("matchLabel(%q) = %q, want %q", cmdline, got, want)
		}
	}
}
