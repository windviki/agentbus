package delivery

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"time"

	"github.com/windviki/agentbus/internal/bus"
)

const agyMaxHTTPBytes = 512 * 1024

func canPushAntigravity(s bus.Session) bool {
	if s.Delivery == nil || s.Delivery.Driver != "antigravity" {
		return false
	}
	if strings.TrimSpace(s.Delivery.Token) == "" {
		return false
	}
	if !validAntigravityConvID(s.Delivery.NativeID) {
		return false
	}
	_, ok := antigravityLoopbackEndpoint(s.Delivery.Address, "")
	return ok
}

func validAntigravityConvID(raw string) bool {
	id := strings.TrimSpace(strings.TrimPrefix(strings.TrimSpace(raw), "sid:"))
	if id == "" || len(id) > 128 || id[0] == '-' {
		return false
	}
	for i := 0; i < len(id); i++ {
		c := id[i]
		ok := (c >= 'a' && c <= 'z') || (c >= 'A' && c <= 'Z') ||
			(c >= '0' && c <= '9') || c == '-' || c == '_'
		if !ok {
			return false
		}
	}
	return true
}

// AntigravityAddrKey returns a canonical loopback origin key (scheme://host:port)
// for matching sessions hosted by the same local Antigravity Language Server.
func AntigravityAddrKey(addr string) string {
	u, ok := antigravityLoopbackEndpoint(addr, "")
	if !ok {
		return ""
	}
	return strings.ToLower(strings.TrimRight(u, "/"))
}

func antigravityLoopbackEndpoint(addr, path string) (string, bool) {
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
	host := strings.ToLower(strings.Trim(u.Hostname(), "[]"))
	if host == "" {
		return "", false
	}
	if host != "localhost" {
		ip := net.ParseIP(host)
		if ip == nil || !ip.IsLoopback() {
			return "", false
		}
	}
	u.Path = path
	u.RawQuery = ""
	u.Fragment = ""
	return u.String(), true
}

// resolveAntigravityAgentAPI returns the executable and leading arguments to
// invoke Antigravity's `agentapi` CLI. Direct execution of ANTIGRAVITY_AGENTAPI_EXE
// (the language_server multicall binary) requires the leading "agentapi" subcommand,
// whereas the `agentapi` shim script on PATH already supplies it.
func resolveAntigravityAgentAPI(hintBin string) (string, []string, error) {
	if override := strings.TrimSpace(os.Getenv("AGENTBUS_AGENTAPI_BIN")); override != "" {
		return override, nil, nil
	}
	if p, err := exec.LookPath("agentapi"); err == nil && p != "" {
		return p, nil, nil
	}
	binName := "agentapi"
	if runtime.GOOS == "windows" {
		binName = "agentapi.exe"
	}
	if appData := strings.TrimSpace(os.Getenv("ANTIGRAVITY_APP_DATA_DIR")); appData != "" {
		cand := filepath.Join(appData, "bin", binName)
		if st, err := os.Stat(cand); err == nil && !st.IsDir() {
			return cand, nil, nil
		}
	}
	if home, err := os.UserHomeDir(); err == nil && home != "" {
		cand := filepath.Join(home, ".gemini", "antigravity", "bin", binName)
		if st, err := os.Stat(cand); err == nil && !st.IsDir() {
			return cand, nil, nil
		}
	}
	if hint := strings.TrimSpace(hintBin); hint != "" {
		if st, err := os.Stat(hint); err == nil && !st.IsDir() {
			base := strings.ToLower(filepath.Base(hint))
			if strings.HasPrefix(base, "agentapi") {
				return hint, nil, nil
			}
			return hint, []string{"agentapi"}, nil
		}
	}
	return "", nil, fmt.Errorf("Antigravity agentapi binary not found on PATH or ~/.gemini/antigravity/bin")
}

func antigravityCleanEnv(addr, token string) []string {
	drop := map[string]bool{
		"http_proxy":                       true,
		"https_proxy":                      true,
		"all_proxy":                        true,
		"antigravity_conversation_id":      true,
		"antigravity_root_conversation_id": true,
		"antigravity_trajectory_id":        true,
		"antigravity_ls_address":           true,
		"antigravity_csrf_token":           true,
	}
	base := os.Environ()
	out := make([]string, 0, len(base)+2)
	for _, kv := range base {
		k, _, ok := strings.Cut(kv, "=")
		if !ok {
			continue
		}
		if drop[strings.ToLower(k)] {
			continue
		}
		out = append(out, kv)
	}
	out = append(out,
		"ANTIGRAVITY_LS_ADDRESS="+addr,
		"ANTIGRAVITY_CSRF_TOKEN="+token,
	)
	return out
}

func pushAntigravity(ctx context.Context, s bus.Session, msgs []bus.Msg) error {
	if !canPushAntigravity(s) {
		return fmt.Errorf("Antigravity native push unavailable (missing loopback LS address, CSRF token, or conversation id)")
	}
	convID := strings.TrimSpace(strings.TrimPrefix(strings.TrimSpace(s.Delivery.NativeID), "sid:"))
	addr := strings.TrimSpace(s.Delivery.Address)
	// Never pass --as-user: peer messages must preserve the peer != user trust boundary.
	exe, prefixArgs, err := resolveAntigravityAgentAPI(s.Delivery.Bin)
	if err != nil {
		return err
	}
	title := AntigravityWakeTitle(msgs)
	body := AntigravityWakeText(s, msgs)
	args := append(append([]string(nil), prefixArgs...),
		"send-message",
		"--title="+title,
		convID,
		body,
	)
	cmd := exec.CommandContext(ctx, exe, args...)
	cmd.Env = antigravityCleanEnv(addr, s.Delivery.Token)
	cmd.Stdin = nil
	out, err := cmd.CombinedOutput()
	if err != nil {
		detail := strings.TrimSpace(string(out))
		// Redact token if anything echoed it unexpectedly.
		if s.Delivery.Token != "" {
			detail = strings.ReplaceAll(detail, s.Delivery.Token, "[redacted]")
		}
		if len(detail) > 200 {
			detail = detail[:200]
		}
		if detail != "" {
			return fmt.Errorf("Antigravity agentapi send-message: %w: %s", err, detail)
		}
		return fmt.Errorf("Antigravity agentapi send-message: %w", err)
	}
	return nil
}

// SpawnAntigravity creates a new conversation on a running Antigravity Language
// Server via the documented ConversationService/CreateConversation RPC, reusing
// the live server's authentication without CLI re-login.
func SpawnAntigravity(ctx context.Context, addr, token string, req SpawnRequest) (*SpawnOutput, error) {
	endpoint, ok := antigravityLoopbackEndpoint(addr, "/product.v1.ConversationService/CreateConversation")
	if !ok {
		return nil, fmt.Errorf("Antigravity LS address must be loopback")
	}
	if strings.TrimSpace(token) == "" {
		return nil, fmt.Errorf("Antigravity CSRF token unavailable")
	}
	payload := map[string]any{}
	if pid := strings.TrimSpace(req.ProjectID); pid != "" {
		payload["projectId"] = pid
	}
	if title := strings.TrimSpace(req.Title); title != "" {
		payload["title"] = title
	}
	if model := strings.TrimSpace(req.Model); model != "" {
		payload["model"] = model
	}
	tags := make([]string, 0, len(req.Tags)+1)
	hasBusTag := false
	for _, t := range req.Tags {
		t = strings.TrimSpace(t)
		if t == "" {
			continue
		}
		if strings.EqualFold(t, "agentbus") {
			hasBusTag = true
		}
		tags = append(tags, t)
	}
	if !hasBusTag {
		tags = append(tags, "agentbus")
	}
	payload["tags"] = tags
	if prompt := strings.TrimSpace(req.Prompt); prompt != "" {
		payload["prompt"] = []map[string]string{{"text": prompt}}
	}
	bodyBytes, err := json.Marshal(payload)
	if err != nil {
		return nil, err
	}
	httpReq, err := http.NewRequestWithContext(ctx, http.MethodPost, endpoint, bytes.NewReader(bodyBytes))
	if err != nil {
		return nil, err
	}
	httpReq.Header.Set("Content-Type", "application/json")
	httpReq.Header.Set("Connect-Protocol-Version", "1")
	httpReq.Header.Set("x-antigravity-csrf-token", token)

	tr := &http.Transport{
		Proxy:             nil, // Never allow HTTP_PROXY / ALL_PROXY to hijack loopback
		DisableKeepAlives: true,
	}
	defer tr.CloseIdleConnections()
	client := &http.Client{
		Timeout:   10 * time.Second,
		Transport: tr,
	}
	resp, err := client.Do(httpReq)
	if err != nil {
		return nil, fmt.Errorf("Antigravity CreateConversation: %w", err)
	}
	defer resp.Body.Close()
	raw, err := io.ReadAll(io.LimitReader(resp.Body, agyMaxHTTPBytes))
	if err != nil {
		return nil, fmt.Errorf("Antigravity CreateConversation response: %w", err)
	}
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		msg := strings.TrimSpace(string(raw))
		if len(msg) > 200 {
			msg = msg[:200]
		}
		if msg != "" {
			return nil, fmt.Errorf("Antigravity CreateConversation: HTTP %s: %s", resp.Status, msg)
		}
		return nil, fmt.Errorf("Antigravity CreateConversation: HTTP %s", resp.Status)
	}
	type convShape struct {
		ID       string `json:"id"`
		Metadata struct {
			ProjectID string `json:"projectId"`
		} `json:"metadata"`
		Annotations struct {
			Title string `json:"title"`
		} `json:"annotations"`
		State struct {
			RunState string `json:"runState"`
		} `json:"state"`
		Conversation *convShape `json:"conversation"`
	}
	var parsed convShape
	if err := json.Unmarshal(raw, &parsed); err != nil {
		return nil, fmt.Errorf("Antigravity CreateConversation: invalid JSON response")
	}
	if parsed.Conversation != nil {
		parsed = *parsed.Conversation
	}
	if strings.TrimSpace(parsed.ID) == "" {
		return nil, fmt.Errorf("Antigravity CreateConversation: response missing conversation id")
	}
	return &SpawnOutput{
		Agent:     "antigravity",
		Driver:    "antigravity",
		NativeID:  strings.TrimSpace(parsed.ID),
		Title:     strings.TrimSpace(parsed.Annotations.Title),
		ProjectID: strings.TrimSpace(parsed.Metadata.ProjectID),
		Cwd:       strings.TrimSpace(req.Cwd),
		RunState:  strings.TrimSpace(parsed.State.RunState),
	}, nil
}
