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
	"watch": true, "xargs": true, "script": true, "arch": true,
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
	bin := executableBase(firstCommandArg(cl))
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

func firstCommandArg(cmdline string) string {
	s := strings.TrimSpace(cmdline)
	if s == "" {
		return ""
	}
	if s[0] == '"' || s[0] == '\'' {
		quote := s[0]
		if end := strings.IndexByte(s[1:], quote); end >= 0 {
			return s[1 : 1+end]
		}
		return strings.Trim(s, "\"'")
	}
	// Handle unquoted Windows paths with spaces (e.g. C:\Program Files\...\app.exe --flag).
	if len(s) >= 3 && s[0] >= 'a' && s[0] <= 'z' && s[1] == ':' && (s[2] == '\\' || s[2] == '/') {
		for _, ext := range []string{".exe", ".cmd", ".bat", ".com", ".ps1"} {
			search := s
			offset := 0
			for {
				idx := strings.Index(search, ext)
				if idx < 0 {
					break
				}
				end := offset + idx + len(ext)
				if end == len(s) || s[end] == ' ' || s[end] == '\t' {
					return s[:end]
				}
				offset = end
				search = s[offset:]
			}
		}
	}
	if fields := strings.Fields(s); len(fields) > 0 {
		return strings.Trim(fields[0], "\"'")
	}
	return s
}

func executableBase(name string) string {
	name = strings.ReplaceAll(name, "\\", "/")
	return filepath.Base(name)
}

var wrapperHosts = map[string]bool{
	"node": true, "nodejs": true, "bun": true, "deno": true,
	"pwsh": true, "powershell": true, "cmd": true,
	"sh": true, "bash": true, "zsh": true, "dash": true, "ksh": true,
	"env": true, "timeout": true, "nice": true, "nohup": true,
	"setsid": true, "sudo": true, "doas": true, "arch": true,
}

func isAgentbusExecutable(base string) bool {
	switch base {
	case "agentbus", "agentbus.exe", "agentbus.js", "agentbus.cmd", "agentbus.bat", "agentbus.ps1":
		return true
	}
	return false
}

func stripWrapperExt(base string) string {
	for _, ext := range []string{".exe", ".cmd", ".bat", ".com"} {
		base = strings.TrimSuffix(base, ext)
	}
	return base
}

func splitCommandTokens(s string) []string {
	var tokens []string
	i := 0
	for i < len(s) {
		for i < len(s) && (s[i] == ' ' || s[i] == '\t') {
			i++
		}
		if i >= len(s) {
			break
		}
		var b strings.Builder
		for i < len(s) && s[i] != ' ' && s[i] != '\t' {
			if s[i] == '"' || s[i] == '\'' {
				q := s[i]
				i++
				for i < len(s) && s[i] != q {
					b.WriteByte(s[i])
					i++
				}
				if i < len(s) {
					i++
				}
				continue
			}
			b.WriteByte(s[i])
			i++
		}
		if b.Len() > 0 {
			tokens = append(tokens, b.String())
		}
	}
	return tokens
}

func trimFirstCommandArg(cl, first string) string {
	s := strings.TrimSpace(cl)
	if s == "" || first == "" {
		return ""
	}
	if s[0] == '"' || s[0] == '\'' {
		quote := s[0]
		if end := strings.IndexByte(s[1:], quote); end >= 0 {
			return strings.TrimSpace(s[end+2:])
		}
		return ""
	}
	if strings.HasPrefix(s, first) {
		return strings.TrimSpace(s[len(first):])
	}
	return ""
}

func runtimeFlagTakesValue(host, flag string) bool {
	switch host {
	case "pwsh", "powershell":
		switch flag {
		case "-executionpolicy", "-ep", "-inputformat", "-outputformat", "-windowstyle", "-configurationname", "-workingdirectory":
			return true
		}
	case "node", "nodejs":
		switch flag {
		case "-r", "--require", "--import", "--conditions", "-c", "--loader", "--experimental-loader", "--env-file":
			return true
		}
	case "bash", "sh", "zsh", "dash", "ksh":
		switch flag {
		case "-o", "+o":
			return true
		}
	case "env":
		switch flag {
		case "-u", "--unset", "-c", "--chdir", "-s", "--split-string":
			return true
		}
	case "timeout":
		switch flag {
		case "-k", "--kill-after", "-s", "--signal":
			return true
		}
	case "nice":
		switch flag {
		case "-n", "--adjustment":
			return true
		}
	case "sudo":
		switch flag {
		case "-u", "-g", "-c", "-p", "-h", "-r", "-t":
			return true
		}
	case "doas":
		switch flag {
		case "-u", "-c":
			return true
		}
	case "arch":
		switch flag {
		case "-arch", "-e":
			return true
		}
	}
	return false
}

func normalizeUnixComm(comm string) string {
	comm = strings.TrimSpace(comm)
	if comm == "" {
		return ""
	}
	comm = executableBase(comm)
	comm = strings.TrimPrefix(comm, "-")
	return strings.ToLower(comm)
}

func agentbusWrapper(cmdline string) bool {
	cl := strings.ToLower(strings.TrimSpace(cmdline))
	if cl == "" {
		return false
	}
	first := firstCommandArg(cl)
	base := executableBase(first)
	if isAgentbusExecutable(base) {
		return true
	}
	host := stripWrapperExt(base)
	if !wrapperHosts[host] {
		return false
	}
	rest := trimFirstCommandArg(cl, first)
	if rest == "" {
		return false
	}
	return agentbusWrapperTokens(host, splitCommandTokens(rest))
}

func agentbusWrapperTokens(host string, tokens []string) bool {
	for i := 0; i < len(tokens); i++ {
		tok := tokens[i]
		if host == "env" && strings.Contains(tok, "=") && !strings.HasPrefix(tok, "-") {
			continue
		}
		if host == "cmd" && strings.HasPrefix(tok, "/") {
			continue
		}
		if host == "pwsh" || host == "powershell" {
			if tok == "-file" || tok == "-f" {
				if i+1 < len(tokens) {
					return isAgentbusExecutable(executableBase(tokens[i+1]))
				}
				return false
			}
			if tok == "-command" || tok == "-c" {
				if i+1 < len(tokens) {
					return agentbusWrapper(strings.Join(tokens[i+1:], " "))
				}
				return false
			}
		}
		if strings.HasPrefix(tok, "-") && tok != "-" {
			if runtimeFlagTakesValue(host, tok) && i+1 < len(tokens) {
				i++
			}
			continue
		}
		if host == "timeout" {
			// Skip the duration positional argument before the wrapped command.
			if isDurationToken(tok) {
				continue
			}
		}
		if nestedHost := stripWrapperExt(executableBase(tok)); wrapperHosts[nestedHost] && i+1 < len(tokens) {
			return agentbusWrapperTokens(nestedHost, tokens[i+1:])
		}
		return isAgentbusExecutable(executableBase(tok))
	}
	return false
}

func isDurationToken(tok string) bool {
	if tok == "" {
		return false
	}
	hasDigit := false
	for i := 0; i < len(tok); i++ {
		c := tok[i]
		if c >= '0' && c <= '9' || c == '.' {
			hasDigit = true
			continue
		}
		if (c == 's' || c == 'm' || c == 'h' || c == 'd') && i == len(tok)-1 && hasDigit {
			return true
		}
		return false
	}
	return hasDigit
}

func stripScriptExt(name string) string {
	for _, ext := range scriptExts {
		if strings.HasSuffix(name, ext) {
			return strings.TrimSuffix(name, ext)
		}
	}
	return name
}
