// Package sessionmeta discovers native session metadata (titles, roles,
// parent-child lineage, swarm groups, and delegate rosters) across supported AI
// coding agents using pure Go stdlib with bounded, fail-open I/O.
package sessionmeta

import (
	"io"
	"os"
	"strings"
)

// Delegate describes an unregistered child/swarm worker managed by a session
// (for example, an Antigravity swarm coordinator's worker roster).
type Delegate struct {
	Name     string
	NativeID string
	Role     string
	State    string
}

// Info holds resolved native metadata for a single agent session.
type Info struct {
	Want         string     // Preferred bus handle ONLY when a native agent/role/subagent/custom-ASCII name exists; "" keeps adj-noun fallback
	Title        string     // Full UTF-8 native session title (Chinese/English/spaces preserved)
	NativeName   string     // Native agent/role/member name (e.g. "aurora-auditor", "G2 Blind Judge ch092-A", "patcher")
	ParentID     string     // Canonical "sid:<parent>" if child session
	RootID       string     // Canonical "sid:<root>" if known
	Depth        int        // 0 for root, >=1 for child/subagent
	Group        string     // Swarm title / Claude teamName / etc.
	Delegates    []Delegate // Unregistered swarm workers (for Antigravity coordinators)
	HasDelegates bool       // True when delegate discovery ran authoritatively (even if list is empty)
}

// Input configures native metadata resolution for one hook or CLI call.
type Input struct {
	Agent          string // "antigravity", "claude-code", "kimi", "dsh", "zcode", "codex", etc.
	SessionID      string // Raw session/conversation ID (strip "sid:" prefix if caller passes it)
	Cwd            string
	TranscriptPath string              // Optional transcript path from hook JSON (e.g. Claude Code)
	HookTitle      string              // Direct title from hook JSON (e.g. DSH plugin)
	HookNativeName string              // Direct agent_name / agent_type / role from hook JSON
	HookParentID   string              // Direct parent_id from hook JSON
	HookGroup      string              // Direct group / team_name from hook JSON
	Env            func(string) string // Defaults to os.Getenv
	UserHome       string              // Defaults to os.UserHomeDir
	DisableHTTP    bool                // For tests or offline mode
}

const (
	maxTitleRunes      = 160
	maxCustomWantBytes = 48
	maxCustomWantWords = 6
)

// Resolve discovers native session metadata for the given agent and session.
// It is strictly fail-open: missing files, malformed data, or unreachable local
// services never return an error and degrade gracefully to partial/empty Info.
func Resolve(in Input) Info {
	env := in.Env
	if env == nil {
		env = os.Getenv
	}
	userHome := strings.TrimSpace(in.UserHome)
	if userHome == "" {
		if h, err := os.UserHomeDir(); err == nil {
			userHome = h
		}
	}

	sid := stripSID(in.SessionID)
	agent := strings.ToLower(strings.TrimSpace(in.Agent))
	if agent == "" {
		switch {
		case strings.TrimSpace(in.TranscriptPath) != "":
			agent = "claude-code"
		case sid != "" && stripSID(env("ANTIGRAVITY_CONVERSATION_ID")) == sid:
			agent = "antigravity"
		}
	}

	var info Info
	switch agent {
	case "antigravity", "agy":
		info = resolveAntigravity(in, sid, userHome, env)
	case "claude-code", "claude":
		info = resolveClaude(in, sid, userHome)
	case "kimi", "kimi-code", "kimi_code_cli":
		info = resolveKimi(in, sid, userHome)
	default:
		// dsh, zcode, codex, or unknown agents: rely on hook fields below.
	}

	// Hook-supplied fields act as authoritative overrides when present, while
	// preserving any additional metadata discovered on disk/HTTP.
	applyHookOverrides(&info, in, sid)
	normalizeInfo(&info, sid)
	return info
}

func applyHookOverrides(info *Info, in Input, sid string) {
	if t := cleanTitle(in.HookTitle); t != "" {
		info.Title = t
	}
	if n := cleanSingleLine(in.HookNativeName); n != "" {
		info.NativeName = n
		if hasASCIIAlnum(n) {
			info.Want = n
		} else {
			info.Want = ""
		}
	}
	if g := cleanSingleLine(in.HookGroup); g != "" {
		info.Group = g
	}
	if p := stripSID(in.HookParentID); p != "" && p != sid {
		info.ParentID = canonicalSID(p)
		if info.Depth < 1 {
			info.Depth = 1
		}
	}
}

func normalizeInfo(info *Info, sid string) {
	info.Title = cleanTitle(info.Title)
	info.NativeName = cleanSingleLine(info.NativeName)
	info.Group = cleanSingleLine(info.Group)
	info.Want = cleanSingleLine(info.Want)

	if stripSID(info.ParentID) == sid {
		info.ParentID = ""
	}
	if stripSID(info.RootID) == sid {
		info.RootID = ""
	}
	if info.ParentID != "" {
		info.ParentID = canonicalSID(info.ParentID)
	}
	if info.RootID != "" {
		info.RootID = canonicalSID(info.RootID)
	}
	if info.RootID != "" && info.ParentID == "" {
		info.ParentID = info.RootID
	}

	if info.ParentID != "" || info.RootID != "" {
		if info.ParentID != "" && info.RootID != "" && info.ParentID != info.RootID {
			if info.Depth < 2 {
				info.Depth = 2
			}
		} else if info.Depth < 1 {
			info.Depth = 1
		}
	} else if info.Depth < 0 {
		info.Depth = 0
	}

	if info.Want != "" && !hasASCIIAlnum(info.Want) {
		info.Want = ""
	}
}

func stripSID(s string) string {
	s = strings.TrimSpace(s)
	return strings.TrimPrefix(s, "sid:")
}

func canonicalSID(s string) string {
	raw := stripSID(s)
	if raw == "" {
		return ""
	}
	return "sid:" + raw
}

// isSafeID reports whether s can safely be interpolated as a single filename or
// directory component without path traversal.
func isSafeID(s string) bool {
	if s == "" || s == "." || s == ".." {
		return false
	}
	return !strings.ContainsAny(s, "/\\\x00")
}

func cleanSingleLine(s string) string {
	s = strings.TrimSpace(s)
	if s == "" {
		return ""
	}
	fields := strings.Fields(s)
	if len(fields) == 0 {
		return ""
	}
	return strings.Join(fields, " ")
}

func isSyntheticBusTitle(s string) bool {
	low := strings.ToLower(strings.TrimSpace(s))
	return strings.HasPrefix(low, "[agentbus]") ||
		strings.HasPrefix(low, "[agentbus ") ||
		strings.HasPrefix(low, "<hook_result")
}

func cleanTitle(s string) string {
	s = cleanSingleLine(s)
	if s == "" || isSyntheticBusTitle(s) {
		return ""
	}
	return truncRunes(s, maxTitleRunes)
}

func truncRunes(s string, maxRunes int) string {
	if maxRunes <= 0 {
		return ""
	}
	count := 0
	for i := range s {
		if count == maxRunes {
			return strings.TrimSpace(s[:i])
		}
		count++
	}
	return s
}

func hasASCIIAlnum(s string) bool {
	for i := 0; i < len(s); i++ {
		c := s[i]
		if (c >= 'a' && c <= 'z') || (c >= 'A' && c <= 'Z') || (c >= '0' && c <= '9') {
			return true
		}
	}
	return false
}

// isConciseASCIITitle reports whether a user-authored custom title is suitable
// to adopt as a bus handle (Want): printable ASCII only, concise, and bearing
// at least one ASCII letter/digit so bus.NormName produces a meaningful handle.
func isConciseASCIITitle(s string) bool {
	s = cleanSingleLine(s)
	if s == "" || len(s) > maxCustomWantBytes {
		return false
	}
	hasLetterOrDigit := false
	for i := 0; i < len(s); i++ {
		c := s[i]
		if c < 0x20 || c > 0x7e {
			return false
		}
		if (c >= 'a' && c <= 'z') || (c >= 'A' && c <= 'Z') || (c >= '0' && c <= '9') {
			hasLetterOrDigit = true
		}
	}
	if !hasLetterOrDigit {
		return false
	}
	if len(strings.Fields(s)) > maxCustomWantWords {
		return false
	}
	return true
}

func firstNonEmpty(vals ...string) string {
	for _, v := range vals {
		if v = strings.TrimSpace(v); v != "" {
			return v
		}
	}
	return ""
}

func boundedReadFile(path string, maxBytes int64) ([]byte, error) {
	f, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	return io.ReadAll(io.LimitReader(f, maxBytes))
}
