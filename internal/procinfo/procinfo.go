package procinfo

import (
	"path/filepath"
	"strings"
)

// Skip processes that merely wrap the command we care about.
var skipComms = map[string]bool{
	"bash": true, "sh": true, "zsh": true, "fish": true, "dash": true,
	"ksh": true, "ash": true, "csh": true, "tcsh": true, "nu": true,
	"env": true, "timeout": true, "nice": true, "nohup": true,
	"setsid": true, "sudo": true, "doas": true, "stdbuf": true,
	"watch": true, "xargs": true, "script": true,
	"cmd": true, "powershell": true, "pwsh": true, "conhost": true,
	"openconsole": true, "windowsterminal": true,
}

// Markers are matched (case-insensitively) against the ancestor's cmdline.
// Order matters: more specific labels first (e.g. antigravity before gemini
// and dsh). Short markers set exact=true so they only match a complete
// executable basename, path segment, or standalone argument token — never an
// arbitrary substring like "dsh-projects" or "example"/"sample".
var markers = []struct {
	needle string
	label  string
	exact  bool
}{
	{"antigravity", "antigravity", false},
	{"zcode", "zcode", false},
	{"kimi", "kimi", false},
	{"opencode", "opencode", false},
	{"codex", "codex", false},
	{"gemini", "gemini", false},
	{"qoder", "qoder", false},
	{"aider", "aider", false},
	{"claude", "claude-code", false},
	{"dsh", "dsh", true},
	{"amp", "amp", true},
}

var scriptExts = []string{".js", ".cjs", ".mjs", ".ts", ".py", ".sh", ".bin", ".exe", ".cmd", ".bat", ".ps1"}

func matchLabel(cmdline string) string {
	cl := strings.ToLower(cmdline)
	fields := strings.Fields(cl)
	if len(fields) == 0 {
		return ""
	}

	// Pass 1: executable basename wins over directory paths and arguments.
	bin := executableBase(strings.Trim(fields[0], "\"'"))
	if bin == "agy" || stripScriptExt(bin) == "agy" {
		return "antigravity"
	}
	for _, m := range markers {
		if m.exact {
			if bin == m.needle || stripScriptExt(bin) == m.needle {
				return m.label
			}
		} else if strings.Contains(bin, m.needle) {
			return m.label
		}
	}

	// Pass 2: exact path segments and argument tokens across cmdline in marker
	// priority order (matches /opt/dsh/cli.js, --override_ide_name=antigravity,
	// amp.js, etc. without matching "dsh-projects" or "example"/"sample").
	tokens := cmdlineTokens(fields)
	for _, m := range markers {
		for _, tok := range tokens {
			if tok == m.needle || stripScriptExt(tok) == m.needle {
				return m.label
			}
		}
	}

	// Pass 3: substring scan for longer, unambiguous markers (never exact-only
	// short markers like "dsh" or "amp").
	for _, m := range markers {
		if !m.exact && strings.Contains(cl, m.needle) {
			return m.label
		}
	}
	return ""
}

func cmdlineTokens(fields []string) []string {
	var tokens []string
	for _, f := range fields {
		f = strings.Trim(f, "\"'")
		for _, part := range strings.Split(f, "=") {
			part = strings.Trim(part, "\"'")
			for _, seg := range strings.FieldsFunc(part, func(r rune) bool { return r == '/' || r == '\\' }) {
				if seg != "" {
					tokens = append(tokens, seg)
				}
			}
		}
	}
	return tokens
}

func executableBase(name string) string {
	name = strings.ReplaceAll(name, "\\", "/")
	return filepath.Base(name)
}

func agentbusWrapper(cmdline string) bool {
	for _, arg := range strings.Fields(cmdline) {
		arg = strings.ToLower(strings.Trim(arg, "\"'"))
		arg = strings.ReplaceAll(arg, "\\", "/")
		for _, suffix := range []string{"agentbus", "agentbus.exe", "agentbus.js", "agentbus.cmd"} {
			if arg == suffix || strings.HasSuffix(arg, "/"+suffix) {
				return true
			}
		}
	}
	return false
}

func stripScriptExt(name string) string {
	for _, ext := range scriptExts {
		if strings.HasSuffix(name, ext) {
			return strings.TrimSuffix(name, ext)
		}
	}
	return name
}
