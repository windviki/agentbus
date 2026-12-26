package sessionmeta

import (
	"bytes"
	"encoding/json"
	"io"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"
)

const (
	agyMaxPbtxtBytes   = 64 * 1024
	agyMaxJSONBytes    = 512 * 1024
	agyMaxHTTPBytes    = 256 * 1024
	agyHTTPTimeout     = 150 * time.Millisecond
	agyMaxBrainScanDir = 30
)

type agySwarmMember struct {
	ConversationID string `json:"conversation_id"`
	Role           string `json:"role"`
	Phase          string `json:"phase"`
	Killed         bool   `json:"killed"`
}

type agySwarmFile struct {
	Title   string                    `json:"title"`
	Members map[string]agySwarmMember `json:"members"`
}

type agySubagentFile struct {
	ConversationID     string `json:"conversationId"`
	SubagentDescriptor struct {
		TypeName string `json:"typeName"`
		Role     string `json:"role"`
	} `json:"subagentDescriptor"`
	State string `json:"state"`
}

type agyConvPayload struct {
	ID       string `json:"id"`
	Metadata struct {
		ParentConversationID string `json:"parentConversationId"`
		RootConversationID   string `json:"rootConversationId"`
	} `json:"metadata"`
	Annotations struct {
		Title string `json:"title"`
	} `json:"annotations"`
	Conversation *agyConvPayload `json:"conversation"`
}

type agyConvInfo struct {
	Title    string
	ParentID string
	RootID   string
}

func resolveAntigravity(in Input, sid, userHome string, env func(string) string) Info {
	var info Info
	if !isSafeID(sid) {
		return info
	}

	appData := antigravityAppDataDir(userHome, env)

	// 1) Root/own annotation title from <appData>/annotations/<sid>.pbtxt.
	var pbtxtTitle string
	if appData != "" {
		annPath := filepath.Join(appData, "annotations", sid+".pbtxt")
		if data, err := boundedReadFile(annPath, agyMaxPbtxtBytes); err == nil {
			pbtxtTitle = cleanTitle(parsePbtxtTitle(string(data)))
			if pbtxtTitle != "" {
				info.Title = pbtxtTitle
			}
		}
	}

	// 2) Swarm coordinator roster from <appData>/brain/<sid>/.system_generated/swarm/members.json.
	if appData != "" {
		swarmPath := filepath.Join(appData, "brain", sid, ".system_generated", "swarm", "members.json")
		if swarm, err := readAgySwarm(swarmPath); err == nil && swarm != nil {
			if g := cleanSingleLine(swarm.Title); g != "" {
				info.Group = g
			}
			info.Delegates = extractAgyDelegates(swarm)
			info.HasDelegates = true
		}
	}

	// 3) Parent / Root discovery via env, optional loopback HTTP, or bounded brain scan.
	rootRaw := stripSID(env("ANTIGRAVITY_ROOT_CONVERSATION_ID"))
	if rootRaw == sid {
		rootRaw = ""
	}
	parentRaw := stripSID(env("ANTIGRAVITY_PARENT_CONVERSATION_ID"))
	if parentRaw == sid {
		parentRaw = ""
	}
	if hookParent := stripSID(in.HookParentID); hookParent != "" && hookParent != sid && parentRaw == "" {
		parentRaw = hookParent
	}

	if rootRaw != "" {
		info.RootID = canonicalSID(rootRaw)
		if parentRaw != "" {
			info.ParentID = canonicalSID(parentRaw)
		} else {
			info.ParentID = canonicalSID(rootRaw)
		}
		info.Depth = 1
	} else if parentRaw != "" {
		info.ParentID = canonicalSID(parentRaw)
		info.Depth = 1
	}

	// 3a) Optional fast loopback HTTP GetConversation when RootID was not in env
	// and we don't already have local root evidence (pbtxt title or swarm roster).
	if rootRaw == "" && !info.HasDelegates && pbtxtTitle == "" && !in.DisableHTTP {
		addr := strings.TrimSpace(env("ANTIGRAVITY_LS_ADDRESS"))
		token := strings.TrimSpace(env("ANTIGRAVITY_CSRF_TOKEN"))
		if addr != "" && token != "" {
			if conv, err := fetchAntigravityConversation(addr, token, sid); err == nil && conv != nil {
				if conv.Title != "" && info.Title == "" {
					info.Title = cleanTitle(conv.Title)
				}
				if p := stripSID(conv.ParentID); p != "" && p != sid {
					parentRaw = p
					info.ParentID = canonicalSID(p)
				}
				if r := stripSID(conv.RootID); r != "" && r != sid {
					rootRaw = r
					info.RootID = canonicalSID(r)
				}
				if info.ParentID != "" || info.RootID != "" {
					if info.ParentID == "" {
						info.ParentID = info.RootID
					}
					info.Depth = 1
				}
			}
		}
	}

	// 3b) Fallback bounded scan when still missing parent and Title == "".
	var sub *agySubagentFile
	if appData != "" && rootRaw == "" && parentRaw == "" && info.Title == "" && !info.HasDelegates {
		if foundParent, foundSub := scanBrainForSubagent(appData, sid, agyMaxBrainScanDir); foundParent != "" {
			rootRaw = foundParent
			parentRaw = foundParent
			info.RootID = canonicalSID(foundParent)
			info.ParentID = canonicalSID(foundParent)
			info.Depth = 1
			sub = foundSub
		}
	}

	// 4) Child / subagent role & swarm worker reverse-lookup.
	lookupDir := rootRaw
	if lookupDir == "" {
		lookupDir = parentRaw
	}
	if appData != "" && isSafeID(lookupDir) {
		var swarmMemberKey string
		var swarmGroup string

		// Check swarm/members.json under root (and parent if distinct).
		for _, candidate := range uniqueSafeIDs(rootRaw, parentRaw) {
			swarmPath := filepath.Join(appData, "brain", candidate, ".system_generated", "swarm", "members.json")
			if swarm, err := readAgySwarm(swarmPath); err == nil && swarm != nil {
				if key, ok := findSwarmMemberByConvID(swarm, sid); ok {
					swarmMemberKey = key
					swarmGroup = cleanSingleLine(swarm.Title)
					break
				}
				if swarmGroup == "" {
					swarmGroup = cleanSingleLine(swarm.Title)
				}
			}
		}

		// Read subagents/<sid>.json if not already loaded by the bounded scan.
		if sub == nil {
			for _, candidate := range uniqueSafeIDs(parentRaw, rootRaw) {
				subPath := filepath.Join(appData, "brain", candidate, ".system_generated", "subagents", sid+".json")
				if loaded, err := readAgySubagent(subPath); err == nil && loaded != nil {
					sub = loaded
					break
				}
			}
		}

		if swarmGroup != "" && info.Group == "" {
			info.Group = swarmGroup
		}

		// Assign NativeName and Want for child conversations only.
		var role, typeName string
		if sub != nil {
			role = cleanSingleLine(sub.SubagentDescriptor.Role)
			typeName = cleanSingleLine(sub.SubagentDescriptor.TypeName)
		}

		switch {
		case swarmMemberKey != "":
			info.NativeName = swarmMemberKey
			info.Want = swarmMemberKey
		case role != "":
			if extracted, ok := extractSwarmWorkerRole(role); ok {
				info.NativeName = extracted
				if hasASCIIAlnum(extracted) {
					info.Want = extracted
				} else if hasASCIIAlnum(typeName) {
					info.Want = typeName
				}
			} else {
				info.NativeName = role
				if hasASCIIAlnum(role) {
					info.Want = role
				} else if hasASCIIAlnum(typeName) {
					info.Want = typeName
				}
			}
		case typeName != "":
			info.NativeName = typeName
			if hasASCIIAlnum(typeName) {
				info.Want = typeName
			}
		}
	}

	// Root Antigravity conversations (Depth == 0) never adopt auto-titles as Want.
	if info.Depth == 0 {
		info.Want = ""
	}

	return info
}

func antigravityAppDataDir(userHome string, env func(string) string) string {
	if d := strings.TrimSpace(env("ANTIGRAVITY_APP_DATA_DIR")); d != "" {
		return d
	}
	if userHome == "" {
		return ""
	}
	return filepath.Join(userHome, ".gemini", "antigravity")
}

func uniqueSafeIDs(ids ...string) []string {
	out := make([]string, 0, len(ids))
	for _, id := range ids {
		if !isSafeID(id) {
			continue
		}
		dup := false
		for _, prev := range out {
			if prev == id {
				dup = true
				break
			}
		}
		if !dup {
			out = append(out, id)
		}
	}
	return out
}

func readAgySwarm(path string) (*agySwarmFile, error) {
	data, err := boundedReadFile(path, agyMaxJSONBytes)
	if err != nil {
		return nil, err
	}
	var swarm agySwarmFile
	if err := json.Unmarshal(data, &swarm); err != nil {
		return nil, err
	}
	return &swarm, nil
}

func extractAgyDelegates(swarm *agySwarmFile) []Delegate {
	if swarm == nil || len(swarm.Members) == 0 {
		return nil
	}
	out := make([]Delegate, 0, len(swarm.Members))
	for key, m := range swarm.Members {
		if key == "coordinator" || strings.EqualFold(m.Role, "coordinator") {
			continue
		}
		if m.Killed || strings.EqualFold(m.Phase, "KILLED") {
			continue
		}
		out = append(out, Delegate{
			Name:     key,
			NativeID: stripSID(m.ConversationID),
			Role:     strings.TrimSpace(m.Role),
			State:    strings.TrimSpace(m.Phase),
		})
	}
	sort.Slice(out, func(i, j int) bool {
		return out[i].Name < out[j].Name
	})
	return out
}

func findSwarmMemberByConvID(swarm *agySwarmFile, sid string) (string, bool) {
	if swarm == nil || sid == "" {
		return "", false
	}
	for key, m := range swarm.Members {
		if stripSID(m.ConversationID) == sid {
			if key == "coordinator" || strings.EqualFold(m.Role, "coordinator") {
				return "", false
			}
			return key, true
		}
	}
	return "", false
}

func readAgySubagent(path string) (*agySubagentFile, error) {
	data, err := boundedReadFile(path, agyMaxJSONBytes)
	if err != nil {
		return nil, err
	}
	var sub agySubagentFile
	if err := json.Unmarshal(data, &sub); err != nil {
		return nil, err
	}
	return &sub, nil
}

func extractSwarmWorkerRole(role string) (string, bool) {
	const prefix = "Swarm Worker ("
	if strings.HasPrefix(role, prefix) && strings.HasSuffix(role, ")") {
		inner := strings.TrimSpace(role[len(prefix) : len(role)-1])
		if inner != "" {
			return inner, true
		}
	}
	return "", false
}

func scanBrainForSubagent(appData, sid string, maxDirs int) (string, *agySubagentFile) {
	brainDir := filepath.Join(appData, "brain")
	type candMod struct {
		name    string
		modTime time.Time
	}
	sortAndCap := func(list []candMod) []candMod {
		sort.Slice(list, func(i, j int) bool {
			if !list[i].modTime.Equal(list[j].modTime) {
				return list[i].modTime.After(list[j].modTime)
			}
			return list[i].name < list[j].name
		})
		if maxDirs > 0 && len(list) > maxDirs {
			return list[:maxDirs]
		}
		return list
	}

	checked := make(map[string]bool)

	// Stage 1: Probe root conversations from <appData>/annotations/*.pbtxt
	// sorted by mtime desc. Annotations contain only root conversations (no
	// leaf subagent clutter), so this avoids scanning thousands of brain/ dirs.
	if annEntries, err := os.ReadDir(filepath.Join(appData, "annotations")); err == nil && len(annEntries) > 0 {
		cands := make([]candMod, 0, len(annEntries))
		for _, e := range annEntries {
			if e.IsDir() {
				continue
			}
			name := e.Name()
			if !strings.HasSuffix(name, ".pbtxt") {
				continue
			}
			parentID := strings.TrimSuffix(name, ".pbtxt")
			if parentID == sid || !isSafeID(parentID) {
				continue
			}
			info, err := e.Info()
			if err != nil {
				continue
			}
			cands = append(cands, candMod{name: parentID, modTime: info.ModTime()})
		}
		for _, c := range sortAndCap(cands) {
			checked[c.name] = true
			subPath := filepath.Join(brainDir, c.name, ".system_generated", "subagents", sid+".json")
			if _, err := os.Stat(subPath); err != nil {
				continue
			}
			sub, _ := readAgySubagent(subPath)
			return c.name, sub
		}
	}

	// Stage 2: Fallback for roots without .pbtxt annotations — inspect only
	// brain/ directories that actually contain .system_generated/subagents/,
	// sorted by the subagents/ directory's mtime desc (which reflects recent
	// subagent spawns, unlike brain/<parent>'s mtime).
	entries, err := os.ReadDir(brainDir)
	if err != nil || len(entries) == 0 {
		return "", nil
	}
	dirs := make([]candMod, 0, 32)
	for _, e := range entries {
		if !e.IsDir() {
			continue
		}
		name := e.Name()
		if name == sid || checked[name] || !isSafeID(name) {
			continue
		}
		subDir := filepath.Join(brainDir, name, ".system_generated", "subagents")
		st, err := os.Stat(subDir)
		if err != nil || !st.IsDir() {
			continue
		}
		dirs = append(dirs, candMod{name: name, modTime: st.ModTime()})
	}
	for _, d := range sortAndCap(dirs) {
		subPath := filepath.Join(brainDir, d.name, ".system_generated", "subagents", sid+".json")
		if _, err := os.Stat(subPath); err != nil {
			continue
		}
		sub, _ := readAgySubagent(subPath)
		return d.name, sub
	}
	return "", nil
}

func fetchAntigravityConversation(addr, token, sid string) (*agyConvInfo, error) {
	endpoint, ok := loopbackEndpoint(addr, "/product.v1.ConversationService/GetConversation")
	if !ok {
		return nil, nil
	}
	bodyBytes, err := json.Marshal(struct {
		ConversationID string `json:"conversationId"`
	}{ConversationID: sid})
	if err != nil {
		return nil, err
	}

	req, err := http.NewRequest(http.MethodPost, endpoint, bytes.NewReader(bodyBytes))
	if err != nil {
		return nil, err
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Connect-Protocol-Version", "1")
	req.Header.Set("x-antigravity-csrf-token", token)

	tr := &http.Transport{
		Proxy:             nil, // Never allow HTTP_PROXY / ALL_PROXY to hijack loopback
		DisableKeepAlives: true,
	}
	defer tr.CloseIdleConnections()
	client := &http.Client{
		Timeout:   agyHTTPTimeout,
		Transport: tr,
	}

	resp, err := client.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return nil, nil
	}

	raw, err := io.ReadAll(io.LimitReader(resp.Body, agyMaxHTTPBytes))
	if err != nil {
		return nil, err
	}
	var payload agyConvPayload
	if err := json.Unmarshal(raw, &payload); err != nil {
		return nil, err
	}
	if payload.Conversation != nil {
		payload = *payload.Conversation
	}
	return &agyConvInfo{
		Title:    strings.TrimSpace(payload.Annotations.Title),
		ParentID: strings.TrimSpace(payload.Metadata.ParentConversationID),
		RootID:   strings.TrimSpace(payload.Metadata.RootConversationID),
	}, nil
}

func loopbackEndpoint(addr, path string) (string, bool) {
	addr = strings.TrimSpace(addr)
	if addr == "" {
		return "", false
	}
	rawURL := addr
	if !strings.Contains(rawURL, "://") {
		rawURL = "http://" + rawURL
	}
	u, err := url.Parse(rawURL)
	if err != nil {
		return "", false
	}
	if u.Scheme != "http" && u.Scheme != "https" {
		return "", false
	}
	host := strings.ToLower(u.Hostname())
	if host != "127.0.0.1" && host != "localhost" && host != "::1" {
		return "", false
	}
	u.Path = path
	u.RawQuery = ""
	u.Fragment = ""
	return u.String(), true
}

// parsePbtxtTitle extracts the top-level protobuf text-format `title:"..."`
// field, unescaping standard C/protobuf string escapes including raw-byte octal
// UTF-8 sequences (\347\272\242...) and adjacent string literal concatenation.
func parsePbtxtTitle(data string) string {
	n := len(data)
	i := 0
	depth := 0

	skipWSAndComments := func() {
		for i < n {
			c := data[i]
			if c == ' ' || c == '\t' || c == '\r' || c == '\n' {
				i++
				continue
			}
			if c == '#' {
				for i < n && data[i] != '\n' {
					i++
				}
				continue
			}
			break
		}
	}

	for i < n {
		skipWSAndComments()
		if i >= n {
			break
		}
		c := data[i]
		switch {
		case c == '{' || c == '<':
			depth++
			i++
		case c == '}' || c == '>':
			if depth > 0 {
				depth--
			}
			i++
		case c == '"' || c == '\'':
			_, next, ok := readPbtxtStringLiteral(data, i)
			if !ok {
				return ""
			}
			i = next
		case isIdentStart(c):
			start := i
			i++
			for i < n && isIdentPart(data[i]) {
				i++
			}
			ident := data[start:i]
			if depth == 0 && ident == "title" {
				skipWSAndComments()
				if i < n && data[i] == ':' {
					i++
					skipWSAndComments()
					if i < n && (data[i] == '"' || data[i] == '\'') {
						var buf []byte
						for i < n && (data[i] == '"' || data[i] == '\'') {
							seg, next, ok := readPbtxtStringLiteral(data, i)
							if !ok {
								return ""
							}
							buf = append(buf, seg...)
							i = next
							skipWSAndComments()
						}
						return string(buf)
					}
				}
			}
		default:
			i++
		}
	}
	return ""
}

func isIdentStart(c byte) bool {
	return (c >= 'a' && c <= 'z') || (c >= 'A' && c <= 'Z') || c == '_'
}

func isIdentPart(c byte) bool {
	return isIdentStart(c) || (c >= '0' && c <= '9')
}

func readPbtxtStringLiteral(s string, start int) ([]byte, int, bool) {
	n := len(s)
	if start >= n || (s[start] != '"' && s[start] != '\'') {
		return nil, start, false
	}
	quote := s[start]
	i := start + 1
	out := make([]byte, 0, 32)
	for i < n {
		c := s[i]
		if c == quote {
			return out, i + 1, true
		}
		if c == '\n' {
			return nil, i, false
		}
		if c != '\\' {
			out = append(out, c)
			i++
			continue
		}
		// Backslash escape
		i++
		if i >= n {
			return nil, i, false
		}
		esc := s[i]
		switch esc {
		case '"', '\'', '\\', '?':
			out = append(out, esc)
			i++
		case 'n':
			out = append(out, '\n')
			i++
		case 'r':
			out = append(out, '\r')
			i++
		case 't':
			out = append(out, '\t')
			i++
		case 'a':
			out = append(out, '\a')
			i++
		case 'b':
			out = append(out, '\b')
			i++
		case 'f':
			out = append(out, '\f')
			i++
		case 'v':
			out = append(out, '\v')
			i++
		case '0', '1', '2', '3', '4', '5', '6', '7':
			// Up to 3 octal digits, emitting a single raw byte (preserves UTF-8 sequences).
			val := int(esc - '0')
			i++
			for digits := 1; digits < 3 && i < n && s[i] >= '0' && s[i] <= '7'; digits++ {
				val = val*8 + int(s[i]-'0')
				i++
			}
			out = append(out, byte(val&0xFF))
		case 'x', 'X':
			// 1 or 2 hex digits, emitting a single raw byte.
			i++
			hexStart := i
			for digits := 0; digits < 2 && i < n && isHexDigit(s[i]); digits++ {
				i++
			}
			if i == hexStart {
				return nil, i, false
			}
			val, err := strconv.ParseUint(s[hexStart:i], 16, 8)
			if err != nil {
				return nil, i, false
			}
			out = append(out, byte(val))
		case 'u':
			if i+5 > n {
				return nil, i, false
			}
			val, err := strconv.ParseUint(s[i+1:i+5], 16, 32)
			if err != nil {
				return nil, i, false
			}
			out = utf8.AppendRune(out, rune(val))
			i += 5
		case 'U':
			if i+9 > n {
				return nil, i, false
			}
			val, err := strconv.ParseUint(s[i+1:i+9], 16, 32)
			if err != nil {
				return nil, i, false
			}
			out = utf8.AppendRune(out, rune(val))
			i += 9
		default:
			// Unknown escape: fail-open by keeping escaped byte.
			out = append(out, esc)
			i++
		}
	}
	return nil, i, false
}

func isHexDigit(c byte) bool {
	return (c >= '0' && c <= '9') || (c >= 'a' && c <= 'f') || (c >= 'A' && c <= 'F')
}
