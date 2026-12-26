package sessionmeta

import (
	"bytes"
	"encoding/json"
	"io"
	"os"
	"path/filepath"
	"strings"
)

const (
	claudeHeadBytes      = 64 * 1024
	claudeTailBytes      = 256 * 1024
	claudeMaxProjectDirs = 128
)

type claudeLine struct {
	Type        string          `json:"type"`
	CustomTitle string          `json:"customTitle"`
	AITitle     string          `json:"aiTitle"`
	Title       string          `json:"title"`
	TeamName    string          `json:"teamName"`
	AgentName   string          `json:"agentName"`
	ForkedFrom  json.RawMessage `json:"forkedFrom"`
}

func resolveClaude(in Input, sid, userHome string) Info {
	var info Info

	path := strings.TrimSpace(in.TranscriptPath)
	if path == "" && isSafeID(sid) && userHome != "" {
		path = findClaudeTranscript(userHome, in.Cwd, sid)
	}
	if path == "" {
		return info
	}

	chunks, err := readHeadAndTail(path, claudeHeadBytes, claudeTailBytes)
	if err != nil {
		return info
	}

	var customTitle, aiTitle, teamName, agentName, forkedParent string
	for _, chunk := range chunks {
		scanClaudeChunk(chunk, sid, &customTitle, &aiTitle, &teamName, &agentName, &forkedParent)
	}

	switch {
	case customTitle != "":
		info.Title = customTitle
	case aiTitle != "":
		info.Title = aiTitle
	}
	if teamName != "" {
		info.Group = teamName
	}
	if agentName != "" {
		info.NativeName = agentName
		if hasASCIIAlnum(agentName) {
			info.Want = agentName
		}
	} else if customTitle != "" && isConciseASCIITitle(customTitle) {
		// Only user-set custom ASCII titles may serve as Want when no agentName exists.
		// Never promote ai-title to Want.
		info.Want = customTitle
	}
	if forkedParent != "" && forkedParent != sid {
		info.ParentID = canonicalSID(forkedParent)
		info.Depth = 1
	}
	return info
}

func findClaudeTranscript(userHome, cwd, sid string) string {
	projectsDir := filepath.Join(userHome, ".claude", "projects")
	fileName := sid + ".jsonl"

	// Fast O(1) path using Claude's cwd directory encoding.
	if cwd != "" {
		encoded := encodeClaudeCwd(cwd)
		if isSafeID(encoded) {
			candidate := filepath.Join(projectsDir, encoded, fileName)
			if st, err := os.Stat(candidate); err == nil && !st.IsDir() {
				return candidate
			}
		}
	}

	// Bounded fallback scan across project subdirectories.
	entries, err := os.ReadDir(projectsDir)
	if err != nil {
		return ""
	}
	checked := 0
	for _, e := range entries {
		if !e.IsDir() {
			continue
		}
		if checked >= claudeMaxProjectDirs {
			break
		}
		checked++
		candidate := filepath.Join(projectsDir, e.Name(), fileName)
		if st, err := os.Stat(candidate); err == nil && !st.IsDir() {
			return candidate
		}
	}
	return ""
}

func encodeClaudeCwd(cwd string) string {
	cwd = filepath.Clean(strings.TrimSpace(cwd))
	if cwd == "" || cwd == "." {
		return ""
	}
	var b strings.Builder
	b.Grow(len(cwd))
	for i := 0; i < len(cwd); i++ {
		c := cwd[i]
		if (c >= 'a' && c <= 'z') || (c >= 'A' && c <= 'Z') || (c >= '0' && c <= '9') || c == '-' {
			b.WriteByte(c)
		} else {
			b.WriteByte('-')
		}
	}
	return b.String()
}

// readHeadAndTail reads the entire file when size <= headBytes+tailBytes, or
// cleanly line-aligned head and tail slices for larger JSONL transcripts.
func readHeadAndTail(path string, headBytes, tailBytes int64) ([][]byte, error) {
	f, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer f.Close()

	st, err := f.Stat()
	if err != nil {
		return nil, err
	}
	sz := st.Size()
	if sz <= 0 {
		return nil, nil
	}
	if sz <= headBytes+tailBytes {
		data, err := io.ReadAll(io.LimitReader(f, headBytes+tailBytes))
		if err != nil {
			return nil, err
		}
		return [][]byte{data}, nil
	}

	head := make([]byte, headBytes)
	hn, err := io.ReadFull(f, head)
	if err != nil && err != io.EOF && err != io.ErrUnexpectedEOF {
		return nil, err
	}
	head = head[:hn]
	if idx := bytes.LastIndexByte(head, '\n'); idx >= 0 {
		head = head[:idx]
	}

	tailOff := sz - tailBytes
	if _, err := f.Seek(tailOff-1, io.SeekStart); err != nil {
		return [][]byte{head}, nil
	}
	tail, err := io.ReadAll(io.LimitReader(f, tailBytes+1))
	if err != nil || len(tail) == 0 {
		return [][]byte{head}, nil
	}
	if tail[0] == '\n' {
		tail = tail[1:]
	} else if idx := bytes.IndexByte(tail, '\n'); idx >= 0 {
		tail = tail[idx+1:]
	} else {
		tail = nil
	}

	return [][]byte{head, tail}, nil
}

func scanClaudeChunk(chunk []byte, sid string, customTitle, aiTitle, teamName, agentName, forkedParent *string) {
	for len(chunk) > 0 {
		var line []byte
		if nl := bytes.IndexByte(chunk, '\n'); nl >= 0 {
			line = chunk[:nl]
			chunk = chunk[nl+1:]
		} else {
			line = chunk
			chunk = nil
		}
		line = bytes.TrimSpace(line)
		if len(line) < 2 || line[0] != '{' {
			continue
		}
		if !claudeLineInteresting(line) {
			continue
		}
		var rec claudeLine
		if err := json.Unmarshal(line, &rec); err != nil {
			continue
		}
		switch rec.Type {
		case "custom-title":
			if t := cleanTitle(firstNonEmpty(rec.CustomTitle, rec.Title)); t != "" {
				*customTitle = t
			}
		case "ai-title":
			if t := cleanTitle(firstNonEmpty(rec.AITitle, rec.Title)); t != "" {
				*aiTitle = t
			}
		}
		if t := cleanSingleLine(rec.TeamName); t != "" {
			*teamName = t
		}
		if a := cleanSingleLine(rec.AgentName); a != "" {
			*agentName = a
		}
		if len(rec.ForkedFrom) > 0 && string(rec.ForkedFrom) != "null" {
			if pid := extractForkedSessionID(rec.ForkedFrom); pid != "" && pid != sid {
				*forkedParent = pid
			}
		}
	}
}

func claudeLineInteresting(line []byte) bool {
	return bytes.Contains(line, []byte("custom-title")) ||
		bytes.Contains(line, []byte("ai-title")) ||
		bytes.Contains(line, []byte("teamName")) ||
		bytes.Contains(line, []byte("agentName")) ||
		bytes.Contains(line, []byte("forkedFrom"))
}

func extractForkedSessionID(raw json.RawMessage) string {
	var obj struct {
		SessionID  string `json:"sessionId"`
		SessionID2 string `json:"session_id"`
	}
	if err := json.Unmarshal(raw, &obj); err == nil {
		if id := stripSID(firstNonEmpty(obj.SessionID, obj.SessionID2)); id != "" {
			return id
		}
	}
	var s string
	if err := json.Unmarshal(raw, &s); err == nil {
		return stripSID(s)
	}
	return ""
}
