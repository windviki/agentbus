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
	kimiPushClient = &http.Client{Timeout: 5 * time.Second}
	kimiMetaClient = &http.Client{Timeout: 700 * time.Millisecond}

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
