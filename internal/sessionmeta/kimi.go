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
	kimiMaxIndexTailBytes = 4 * 1024 * 1024
	kimiMaxStateBytes     = 512 * 1024
)

type kimiIndexEntry struct {
	SessionID  string `json:"sessionId"`
	SessionDir string `json:"sessionDir"`
}

type kimiStateFile struct {
	ID            string `json:"id"`
	Title         string `json:"title"`
	TitleKind     string `json:"titleKind"`
	IsCustomTitle bool   `json:"isCustomTitle"`
}

func resolveKimi(_ Input, sid, userHome string) Info {
	var info Info
	if !isSafeID(sid) || userHome == "" {
		return info
	}

	indexPath := filepath.Join(userHome, ".kimi-code", "session_index.jsonl")
	sessionDir := findKimiSessionDir(indexPath, sid)
	if sessionDir == "" {
		return info
	}

	statePath := filepath.Join(sessionDir, "state.json")
	data, err := boundedReadFile(statePath, kimiMaxStateBytes)
	if err != nil {
		return info
	}
	var st kimiStateFile
	if err := json.Unmarshal(data, &st); err != nil {
		return info
	}

	title := cleanTitle(st.Title)
	if title == "" {
		return info
	}
	info.Title = title

	isCustom := strings.EqualFold(st.TitleKind, "custom") ||
		strings.EqualFold(st.TitleKind, "user") ||
		st.IsCustomTitle
	if isCustom && isConciseASCIITitle(title) {
		info.Want = title
	}
	return info
}

func findKimiSessionDir(indexPath, sid string) string {
	data, err := readTailFile(indexPath, kimiMaxIndexTailBytes)
	if err != nil || len(data) == 0 {
		return ""
	}
	needle := []byte(sid)
	// Scan from the end so the latest index entry for sid wins.
	for len(data) > 0 {
		var line []byte
		if nl := bytes.LastIndexByte(data, '\n'); nl >= 0 {
			line = data[nl+1:]
			data = data[:nl]
		} else {
			line = data
			data = nil
		}
		line = bytes.TrimSpace(line)
		if len(line) < 2 || line[0] != '{' || !bytes.Contains(line, needle) {
			continue
		}
		var entry kimiIndexEntry
		if err := json.Unmarshal(line, &entry); err != nil {
			continue
		}
		if stripSID(entry.SessionID) == sid && strings.TrimSpace(entry.SessionDir) != "" {
			return strings.TrimSpace(entry.SessionDir)
		}
	}
	return ""
}

func readTailFile(path string, maxBytes int64) ([]byte, error) {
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
	truncated := sz > maxBytes
	if truncated {
		if _, err := f.Seek(sz-maxBytes, io.SeekStart); err != nil {
			return nil, err
		}
	}
	data, err := io.ReadAll(io.LimitReader(f, maxBytes))
	if err != nil {
		return nil, err
	}
	if truncated {
		if idx := bytes.IndexByte(data, '\n'); idx >= 0 {
			data = data[idx+1:]
		} else {
			return nil, nil
		}
	}
	return data, nil
}
