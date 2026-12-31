package delivery

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/windviki/agentbus/internal/bus"
)

const kimiCacheTTL = 30 * time.Second

var (
	kimiTransport  = &http.Transport{Proxy: nil} // never let HTTP_PROXY hijack loopback
	kimiPushClient = &http.Client{Timeout: 5 * time.Second, Transport: kimiTransport}
	kimiMetaClient = &http.Client{Timeout: 700 * time.Millisecond, Transport: kimiTransport}

	kimiCacheMu sync.Mutex
	kimiCache   struct {
		home      string
		base      string
		token     string
		expiresAt time.Time
	}
)

type kimiInstance struct {
	Product   string `json:"product"`
	PID       int    `json:"pid"`
	Host      string `json:"host"`
	Port      int    `json:"port"`
	StartedAt int64  `json:"started_at"`
}

func pushKimi(ctx context.Context, s bus.Session, msgs []bus.Msg) error {
	base, token, err := kimiServer(ctx, s.Delivery.Token, s.Delivery.Address)
	if err != nil {
		return err
	}
	ids := make([]string, 0, len(msgs))
	for _, m := range msgs {
		ids = append(ids, m.ID)
	}
	promptID := kimiPromptID(ids)
	body := map[string]any{
		"content":   []map[string]string{{"type": "text", "text": IncomingText(msgs)}},
		"prompt_id": promptID,
		"metadata":  map[string]any{"agentbus": true, "message_ids": ids},
	}
	payload, _ := json.Marshal(body)
	nativeID := strings.TrimPrefix(s.Delivery.NativeID, "sid:")

	action := "prompts"
	if s.Working {
		action = "steer"
	}
	status, code, apiMsg, err := postKimi(ctx, base, token, nativeID, action, promptID, payload)
	if err == nil {
		return nil
	}
	// If steer failed because Kimi already finished the turn and is now idle,
	// fall back cleanly to /prompts on the same request.
	if action == "steer" && isKimiIdleError(status, code, apiMsg) {
		status, _, _, err = postKimi(ctx, base, token, nativeID, "prompts", promptID, payload)
		if err == nil {
			return nil
		}
	}
	if status == 0 || status >= 500 {
		invalidateKimiCache(base)
	}
	return err
}

func postKimi(ctx context.Context, base, token, nativeID, action, promptID string, payload []byte) (status int, code int, apiMsg string, err error) {
	endpoint := fmt.Sprintf("%s/api/v1/sessions/%s/%s", strings.TrimRight(base, "/"), url.PathEscape(nativeID), action)
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, endpoint, bytes.NewReader(payload))
	if err != nil {
		return 0, 0, "", err
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("X-Request-Id", promptID)
	if token != "" {
		req.Header.Set("Authorization", "Bearer "+token)
	}
	resp, err := kimiPushClient.Do(req)
	if err != nil {
		return 0, 0, "", fmt.Errorf("Kimi %s: %w", action, err)
	}
	defer resp.Body.Close()
	data, err := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	if err != nil {
		return resp.StatusCode, 0, "", fmt.Errorf("Kimi %s response: %w", action, err)
	}
	var envelope struct {
		Code int    `json:"code"`
		Msg  string `json:"msg"`
	}
	_ = json.Unmarshal(data, &envelope)
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		msg := envelope.Msg
		if msg == "" {
			msg = strings.TrimSpace(string(data))
		}
		return resp.StatusCode, envelope.Code, msg, fmt.Errorf("Kimi %s: HTTP %s", action, resp.Status)
	}
	if err := json.Unmarshal(data, &envelope); err != nil {
		return resp.StatusCode, 0, "", fmt.Errorf("Kimi %s: invalid response", action)
	}
	if envelope.Code != 0 {
		return resp.StatusCode, envelope.Code, envelope.Msg, fmt.Errorf("Kimi %s: code %d: %s", action, envelope.Code, envelope.Msg)
	}
	return resp.StatusCode, 0, "", nil
}

func isKimiIdleError(status, code int, msg string) bool {
	if status != 0 && status != http.StatusOK && status != http.StatusBadRequest && status != http.StatusConflict && status != http.StatusUnprocessableEntity {
		return false
	}
	if status == http.StatusOK && code == 0 {
		return false
	}
	low := strings.ToLower(msg)
	for _, needle := range []string{"idle", "not running", "not active", "no active", "no turn", "not busy", "cannot steer"} {
		if strings.Contains(low, needle) {
			return true
		}
	}
	return false
}

func invalidateKimiCache(base string) {
	kimiCacheMu.Lock()
	defer kimiCacheMu.Unlock()
	if base == "" || kimiCache.base == base {
		kimiCache.base = ""
		kimiCache.token = ""
		kimiCache.home = ""
		kimiCache.expiresAt = time.Time{}
	}
}

func kimiPromptID(ids []string) string {
	sum := sha256.Sum256([]byte(strings.Join(ids, "\x00")))
	return fmt.Sprintf("agentbus-%x", sum[:12])
}

func kimiServer(ctx context.Context, explicitToken, explicitURL string) (string, string, error) {
	token := explicitToken
	if token == "" {
		token = strings.TrimSpace(os.Getenv("AGENTBUS_KIMI_TOKEN"))
	}
	base := strings.TrimSpace(explicitURL)
	if base == "" {
		base = strings.TrimSpace(os.Getenv("AGENTBUS_KIMI_URL"))
	}
	if base != "" {
		if err := loopbackURL(base); err != nil {
			return "", "", err
		}
		return strings.TrimRight(base, "/"), token, nil
	}
	home := strings.TrimSpace(os.Getenv("KIMI_CODE_HOME"))
	if home == "" {
		userHome, err := os.UserHomeDir()
		if err != nil {
			return "", "", fmt.Errorf("Kimi server: home directory unavailable")
		}
		home = filepath.Join(userHome, ".kimi-code")
	}

	kimiCacheMu.Lock()
	if kimiCache.home == home && kimiCache.base != "" && time.Now().Before(kimiCache.expiresAt) {
		cachedBase := kimiCache.base
		cachedToken := token
		if cachedToken == "" {
			cachedToken = kimiCache.token
		}
		kimiCacheMu.Unlock()
		return cachedBase, cachedToken, nil
	}
	kimiCacheMu.Unlock()

	diskToken := token
	if diskToken == "" {
		if data, err := os.ReadFile(filepath.Join(home, "server.token")); err == nil {
			diskToken = strings.TrimSpace(string(data))
		}
	}
	entries, err := os.ReadDir(filepath.Join(home, "server", "instances"))
	if err != nil {
		return "", "", fmt.Errorf("Kimi server unavailable (start kimi web or set AGENTBUS_KIMI_URL): %w", err)
	}
	var instances []kimiInstance
	for _, entry := range entries {
		if entry.IsDir() || filepath.Ext(entry.Name()) != ".json" {
			continue
		}
		data, err := os.ReadFile(filepath.Join(home, "server", "instances", entry.Name()))
		if err != nil {
			continue
		}
		var instance kimiInstance
		if json.Unmarshal(data, &instance) == nil && instance.Port > 0 {
			instances = append(instances, instance)
		}
	}
	sort.SliceStable(instances, func(i, j int) bool {
		iDesktop := instances[i].Product == "kimi-code-desktop"
		jDesktop := instances[j].Product == "kimi-code-desktop"
		if iDesktop != jDesktop {
			return iDesktop
		}
		return instances[i].StartedAt > instances[j].StartedAt
	})
	for _, instance := range instances {
		base := instanceURL(instance)
		if base == "" {
			continue
		}
		if kimiMetaReachable(ctx, base, diskToken) {
			kimiCacheMu.Lock()
			kimiCache.home = home
			kimiCache.base = base
			kimiCache.token = diskToken
			kimiCache.expiresAt = time.Now().Add(kimiCacheTTL)
			kimiCacheMu.Unlock()
			return base, diskToken, nil
		}
	}
	return "", "", fmt.Errorf("no reachable Kimi server instance")
}

func instanceURL(instance kimiInstance) string {
	host := strings.TrimSpace(instance.Host)
	switch host {
	case "", "0.0.0.0":
		host = "127.0.0.1"
	case "::", "::1":
		host = "::1"
	}
	ip := net.ParseIP(strings.Trim(host, "[]"))
	if ip == nil || !ip.IsLoopback() {
		return ""
	}
	return "http://" + net.JoinHostPort(strings.Trim(host, "[]"), strconv.Itoa(instance.Port))
}

func loopbackURL(raw string) error {
	u, err := url.Parse(raw)
	if err != nil || u.Scheme != "http" || u.Hostname() == "" {
		return fmt.Errorf("AGENTBUS_KIMI_URL must be a loopback HTTP URL")
	}
	ip := net.ParseIP(u.Hostname())
	if ip == nil || !ip.IsLoopback() {
		return fmt.Errorf("AGENTBUS_KIMI_URL must stay on loopback")
	}
	return nil
}

func kimiMetaReachable(ctx context.Context, base, token string) bool {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, base+"/api/v1/meta", nil)
	if err != nil {
		return false
	}
	if token != "" {
		req.Header.Set("Authorization", "Bearer "+token)
	}
	resp, err := kimiMetaClient.Do(req)
	if err != nil {
		return false
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return false
	}
	var envelope struct {
		Code int `json:"code"`
	}
	return json.NewDecoder(io.LimitReader(resp.Body, 1<<20)).Decode(&envelope) == nil && envelope.Code == 0
}

// KimiServerAvailable reports whether a local Kimi Code server instance is
// currently discoverable and healthy on loopback.
func KimiServerAvailable(ctx context.Context) bool {
	_, _, err := kimiServer(ctx, "", "")
	return err == nil
}

// CancelKimi requests native cancellation of an active Kimi turn via
// POST /api/v1/sessions/{session_id}:cancel.
func CancelKimi(ctx context.Context, s bus.Session) error {
	if s.Delivery == nil || strings.TrimSpace(s.Delivery.NativeID) == "" {
		return fmt.Errorf("Kimi cancel unavailable: missing session id")
	}
	base, token, err := kimiServer(ctx, s.Delivery.Token, s.Delivery.Address)
	if err != nil {
		return err
	}
	nativeID := strings.TrimPrefix(strings.TrimSpace(s.Delivery.NativeID), "sid:")
	endpoint := fmt.Sprintf("%s/api/v1/sessions/%s:cancel", strings.TrimRight(base, "/"), url.PathEscape(nativeID))
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, endpoint, bytes.NewReader([]byte(`{}`)))
	if err != nil {
		return err
	}
	req.Header.Set("Content-Type", "application/json")
	if token != "" {
		req.Header.Set("Authorization", "Bearer "+token)
	}
	resp, err := kimiPushClient.Do(req)
	if err != nil {
		invalidateKimiCache(base)
		return fmt.Errorf("Kimi cancel: %w", err)
	}
	defer resp.Body.Close()
	data, err := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	if err != nil {
		return fmt.Errorf("Kimi cancel response: %w", err)
	}
	var envelope struct {
		Code int    `json:"code"`
		Msg  string `json:"msg"`
	}
	_ = json.Unmarshal(data, &envelope)
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		if resp.StatusCode >= 500 {
			invalidateKimiCache(base)
		}
		if envelope.Msg != "" {
			return fmt.Errorf("Kimi cancel: HTTP %s: %s", resp.Status, envelope.Msg)
		}
		return fmt.Errorf("Kimi cancel: HTTP %s", resp.Status)
	}
	if envelope.Code != 0 {
		return fmt.Errorf("Kimi cancel: code %d: %s", envelope.Code, envelope.Msg)
	}
	return nil
}

// SpawnKimi creates a new session on the running Kimi local server
// (POST /api/v1/sessions) and, when Prompt is non-empty, submits the initial
// prompt via POST /api/v1/sessions/{id}/prompts.
func SpawnKimi(ctx context.Context, explicitToken, explicitURL string, req SpawnRequest) (*SpawnOutput, error) {
	base, token, err := kimiServer(ctx, explicitToken, explicitURL)
	if err != nil {
		return nil, err
	}
	body := map[string]any{}
	if title := strings.TrimSpace(req.Title); title != "" {
		body["title"] = title
	}
	if cwd := strings.TrimSpace(req.Cwd); cwd != "" {
		body["workspace_root"] = cwd
	}
	if model := strings.TrimSpace(req.Model); model != "" {
		body["agent_config"] = map[string]any{"model": model}
	}
	payload, err := json.Marshal(body)
	if err != nil {
		return nil, err
	}
	endpoint := strings.TrimRight(base, "/") + "/api/v1/sessions"
	httpReq, err := http.NewRequestWithContext(ctx, http.MethodPost, endpoint, bytes.NewReader(payload))
	if err != nil {
		return nil, err
	}
	httpReq.Header.Set("Content-Type", "application/json")
	if token != "" {
		httpReq.Header.Set("Authorization", "Bearer "+token)
	}
	resp, err := kimiPushClient.Do(httpReq)
	if err != nil {
		invalidateKimiCache(base)
		return nil, fmt.Errorf("Kimi create session: %w", err)
	}
	defer resp.Body.Close()
	data, err := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	if err != nil {
		return nil, fmt.Errorf("Kimi create session response: %w", err)
	}
	var env struct {
		Code int    `json:"code"`
		Msg  string `json:"msg"`
		Data struct {
			ID            string `json:"id"`
			Title         string `json:"title"`
			WorkspaceRoot string `json:"workspace_root"`
			Cwd           string `json:"cwd"`
			Activity      string `json:"activity"`
		} `json:"data"`
	}
	if err := json.Unmarshal(data, &env); err != nil {
		if resp.StatusCode < 200 || resp.StatusCode >= 300 {
			return nil, fmt.Errorf("Kimi create session: HTTP %s", resp.Status)
		}
		return nil, fmt.Errorf("Kimi create session: invalid response")
	}
	if resp.StatusCode < 200 || resp.StatusCode >= 300 || env.Code != 0 {
		if resp.StatusCode >= 500 {
			invalidateKimiCache(base)
		}
		if env.Msg != "" {
			return nil, fmt.Errorf("Kimi create session: %s (HTTP %s, code %d)", env.Msg, resp.Status, env.Code)
		}
		return nil, fmt.Errorf("Kimi create session: HTTP %s (code %d)", resp.Status, env.Code)
	}
	sessionID := strings.TrimSpace(env.Data.ID)
	if sessionID == "" {
		return nil, fmt.Errorf("Kimi create session: response missing session id")
	}
	if prompt := strings.TrimSpace(req.Prompt); prompt != "" {
		sum := sha256.Sum256([]byte(sessionID + "\x00" + prompt))
		promptID := fmt.Sprintf("agentbus-spawn-%x", sum[:8])
		promptBody, _ := json.Marshal(map[string]any{
			"content":   []map[string]string{{"type": "text", "text": prompt}},
			"prompt_id": promptID,
			"metadata":  map[string]any{"agentbus": true, "spawn": true},
		})
		if _, _, _, err := postKimi(ctx, base, token, sessionID, "prompts", promptID, promptBody); err != nil {
			return nil, fmt.Errorf("Kimi session %s created, but initial prompt failed: %w", sessionID, err)
		}
	}
	cwd := strings.TrimSpace(env.Data.WorkspaceRoot)
	if cwd == "" {
		cwd = strings.TrimSpace(env.Data.Cwd)
	}
	if cwd == "" {
		cwd = strings.TrimSpace(req.Cwd)
	}
	return &SpawnOutput{
		Agent:    "kimi",
		Driver:   "kimi",
		NativeID: sessionID,
		Title:    strings.TrimSpace(env.Data.Title),
		Cwd:      cwd,
		RunState: strings.TrimSpace(env.Data.Activity),
	}, nil
}
