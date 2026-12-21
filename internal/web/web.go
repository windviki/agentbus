// Package web serves the agentbus dashboard and the A2A-compatible HTTP
// boundary on loopback. Everything under the page uses relative URLs so it
// works behind code-server's /proxy/<port>/ path unchanged.
package web

import (
	"crypto/subtle"
	_ "embed"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"mime"
	"net"
	"net/http"
	"net/url"
	"os"
	"strconv"
	"strings"
	"time"

	"github.com/windviki/agentbus/internal/bus"
	"github.com/windviki/agentbus/internal/config"
)

const maxPostBodyBytes = 1 << 20 // 1 MiB

//go:embed index.html
var indexHTML []byte

// Options configures the local HTTP dashboard and A2A listener.
type Options struct {
	Enabled bool
	UI      bool
	Host    string
	Port    int
	Token   string
}

// OptionsFromConfig maps config.WebConfig into web.Options.
func OptionsFromConfig(c config.WebConfig) Options {
	return Options{
		Enabled: c.Enabled,
		UI:      c.UI,
		Host:    c.Host,
		Port:    c.Port,
		Token:   c.Token,
	}
}

// OptionsFromEnv reads web options from AGENTBUS_WEB* environment variables.
func OptionsFromEnv() Options {
	opts := Options{
		Enabled: true,
		UI:      true,
		Host:    config.DefaultWebHost,
		Port:    config.DefaultWebPort,
		Token:   strings.TrimSpace(os.Getenv("AGENTBUS_WEB_TOKEN")),
	}
	if raw := strings.TrimSpace(os.Getenv("AGENTBUS_WEB")); raw != "" {
		if b, err := config.ParseBool(raw); err == nil {
			opts.Enabled = b
		}
	}
	if raw := strings.TrimSpace(os.Getenv("AGENTBUS_WEB_UI")); raw != "" {
		if b, err := config.ParseBool(raw); err == nil {
			opts.UI = b
		}
	}
	if raw := strings.TrimSpace(os.Getenv("AGENTBUS_WEB_HOST")); raw != "" {
		opts.Host = raw
	}
	if raw := strings.TrimSpace(os.Getenv("AGENTBUS_WEB_PORT")); raw != "" {
		if p, err := strconv.Atoi(raw); err == nil && p >= 1 && p <= 65535 {
			opts.Port = p
		}
	}
	return opts
}

func normalizeOptions(opts Options) Options {
	opts.Host = strings.TrimSpace(opts.Host)
	if opts.Host == "" {
		opts.Host = config.DefaultWebHost
	}
	if opts.Port < 1 || opts.Port > 65535 {
		opts.Port = config.DefaultWebPort
	}
	return opts
}

func isLoopbackHost(host string) bool {
	h := strings.ToLower(strings.Trim(strings.TrimSpace(host), "[]"))
	if h == "localhost" {
		return true
	}
	ip := net.ParseIP(h)
	return ip != nil && ip.IsLoopback()
}

type server struct {
	b          *bus.Bus
	version    string
	started    time.Time
	token      string
	baseURL    string
	uiDisabled bool
	onChange   func()
}

// Start launches the dashboard/A2A listener using environment variables. It
// never blocks and never fails the daemon: on bind error it logs and returns "".
func Start(b *bus.Bus, version string, started time.Time, onChange func()) string {
	addr, _ := StartWithShutdown(b, version, started, onChange)
	return addr
}

// StartWithShutdown launches the dashboard/A2A listener using environment
// variables and returns its bound address along with a shutdown function.
func StartWithShutdown(b *bus.Bus, version string, started time.Time, onChange func()) (string, func()) {
	return StartWithOptions(b, version, started, OptionsFromEnv(), onChange)
}

// StartWithOptions launches the HTTP dashboard/A2A listener according to opts
// and returns its bound address along with a shutdown function. When
// opts.Enabled is false, no TCP port is opened and ("", noop) is returned.
func StartWithOptions(b *bus.Bus, version string, started time.Time, opts Options, onChange func()) (string, func()) {
	if !opts.Enabled {
		return "", func() {}
	}
	opts = normalizeOptions(opts)
	addr := net.JoinHostPort(opts.Host, strconv.Itoa(opts.Port))
	if !isLoopbackHost(opts.Host) && opts.Token == "" {
		log.Printf("[agentbus] warning: web server bound to non-loopback %s without web.token", addr)
	}
	ln, err := net.Listen("tcp", addr)
	if err != nil {
		log.Printf("[agentbus] web disabled: %v", err)
		return "", func() {}
	}
	s := &server{
		b:          b,
		version:    version,
		started:    started,
		token:      opts.Token,
		baseURL:    "http://" + addr,
		uiDisabled: !opts.UI,
		onChange:   onChange,
	}
	httpSrv := &http.Server{
		Handler:           s.handler(),
		ReadHeaderTimeout: 5 * time.Second,
		ReadTimeout:       15 * time.Second,
		WriteTimeout:      15 * time.Second,
		IdleTimeout:       60 * time.Second,
	}
	go func() { _ = httpSrv.Serve(ln) }()
	return addr, func() { _ = httpSrv.Close() }
}

func (s *server) handler() http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("/", s.handleIndex)
	mux.HandleFunc("/api/state", s.guard(s.handleState))
	mux.HandleFunc("/api/send", s.guard(s.handleSend))
	mux.HandleFunc("/api/delete", s.guard(s.handleDelete))
	mux.HandleFunc("/a2a/", s.guard(s.handleA2A))
	mux.HandleFunc("/.well-known/agent-card.json", s.guard(s.handleRootCard))
	return mux
}

// AddrFor returns the resolved bind address for opts ("" when disabled).
func AddrFor(opts Options) string {
	if !opts.Enabled {
		return ""
	}
	opts = normalizeOptions(opts)
	return net.JoinHostPort(opts.Host, strconv.Itoa(opts.Port))
}

// Addr returns the bind address derived from environment variables ("" when disabled).
func Addr() string {
	return AddrFor(OptionsFromEnv())
}

func tokenMatch(got, want string) bool {
	if len(got) != len(want) {
		return false
	}
	return subtle.ConstantTimeCompare([]byte(got), []byte(want)) == 1
}

func (s *server) guard(h http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if s.token != "" &&
			!tokenMatch(r.Header.Get("X-Agentbus-Token"), s.token) &&
			!tokenMatch(r.URL.Query().Get("token"), s.token) &&
			!tokenMatch(r.Header.Get("Authorization"), "Bearer "+s.token) {
			writeJSON(w, http.StatusUnauthorized, map[string]any{"ok": false, "error": "unauthorized"})
			return
		}
		h(w, r)
	}
}

func normalizeHostPort(hostPort, scheme string) string {
	hostPort = strings.ToLower(strings.TrimSpace(hostPort))
	if hostPort == "" {
		return ""
	}
	h, p, err := net.SplitHostPort(hostPort)
	if err != nil {
		return strings.Trim(hostPort, "[]")
	}
	if (scheme == "http" && p == "80") || (scheme == "https" && p == "443") || p == "" {
		return h
	}
	if strings.Contains(h, ":") {
		return "[" + h + "]:" + p
	}
	return h + ":" + p
}

func validOrigin(r *http.Request) bool {
	// Sec-Fetch-Site is a browser-forbidden header; "same-origin" proves the
	// request originated from the dashboard itself even behind reverse proxies
	// (e.g. code-server /proxy/<port>/, nginx, Caddy) that rewrite Host.
	if strings.EqualFold(strings.TrimSpace(r.Header.Get("Sec-Fetch-Site")), "same-origin") {
		return true
	}
	origin := strings.TrimSpace(r.Header.Get("Origin"))
	if origin == "" {
		return true
	}
	u, err := url.Parse(origin)
	if err != nil || u.Host == "" || (u.Scheme != "http" && u.Scheme != "https") {
		return false
	}
	host := u.Hostname()
	if host == "127.0.0.1" || host == "localhost" || host == "::1" {
		return true
	}
	originHost := normalizeHostPort(u.Host, u.Scheme)
	if r.Host != "" && originHost == normalizeHostPort(r.Host, u.Scheme) {
		return true
	}
	if xfh := r.Header.Get("X-Forwarded-Host"); xfh != "" {
		first := strings.TrimSpace(strings.Split(xfh, ",")[0])
		if first != "" && originHost == normalizeHostPort(first, u.Scheme) {
			return true
		}
	}
	return false
}

func isJSONContentType(r *http.Request) bool {
	ct := r.Header.Get("Content-Type")
	if ct == "" {
		return false
	}
	mt, _, err := mime.ParseMediaType(ct)
	return err == nil && strings.EqualFold(mt, "application/json")
}

// checkMutatingPost defends mutating endpoints against cross-origin browser
// form / no-cors injection (especially when AGENTBUS_WEB_TOKEN is unset) and
// caps request body size.
func checkMutatingPost(w http.ResponseWriter, r *http.Request) bool {
	if !validOrigin(r) {
		writeJSON(w, http.StatusForbidden, map[string]any{"ok": false, "error": "cross-origin request rejected"})
		return false
	}
	if !isJSONContentType(r) {
		writeJSON(w, http.StatusUnsupportedMediaType, map[string]any{"ok": false, "error": "Content-Type must be application/json"})
		return false
	}
	r.Body = http.MaxBytesReader(w, r.Body, maxPostBodyBytes)
	return true
}

func isBodyTooLarge(err error) bool {
	var maxErr *http.MaxBytesError
	return errors.As(err, &maxErr)
}

func writeJSON(w http.ResponseWriter, code int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(code)
	_ = json.NewEncoder(w).Encode(v)
}

func (s *server) handleIndex(w http.ResponseWriter, r *http.Request) {
	if r.URL.Path != "/" {
		http.NotFound(w, r)
		return
	}
	if s.uiDisabled {
		http.Error(w, "web dashboard UI disabled", http.StatusNotFound)
		return
	}
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	_, _ = w.Write(indexHTML)
}

type stateDTO struct {
	OK        bool                              `json:"ok"`
	Version   string                            `json:"version"`
	Uptime    int64                             `json:"uptime"`
	Now       int64                             `json:"now"`
	WebIdent  string                            `json:"web_identity"`
	UIEnabled bool                              `json:"ui_enabled"`
	Sessions  []bus.Session                     `json:"sessions"`
	Messages  []bus.Msg                         `json:"messages"`
	Unread    map[string][]string               `json:"unread,omitempty"`
	Receipts  map[string]map[string]bus.Receipt `json:"receipts,omitempty"`
}

func (s *server) handleState(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		http.Error(w, "GET only", http.StatusMethodNotAllowed)
		return
	}
	writeJSON(w, http.StatusOK, stateDTO{
		OK:        true,
		Version:   s.version,
		Uptime:    int64(time.Since(s.started) / time.Second),
		Now:       time.Now().Unix(),
		WebIdent:  "user-web",
		UIEnabled: !s.uiDisabled,
		Sessions:  s.b.Who(),
		Messages:  s.b.Log(100),
		Unread:    s.b.UnreadByMessage(),
		Receipts:  s.b.ReceiptsByMessage(),
	})
}

type sendDTO struct {
	To      string `json:"to"`
	Body    string `json:"body"`
	Kind    string `json:"kind"`
	From    string `json:"from"`
	ReplyTo string `json:"replyTo,omitempty"`
}

func (s *server) handleSend(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		http.Error(w, "POST only", http.StatusMethodNotAllowed)
		return
	}
	if !checkMutatingPost(w, r) {
		return
	}
	var in sendDTO
	if err := json.NewDecoder(r.Body).Decode(&in); err != nil {
		if isBodyTooLarge(err) {
			writeJSON(w, http.StatusRequestEntityTooLarge, map[string]any{"ok": false, "error": "request body too large"})
			return
		}
		writeJSON(w, http.StatusBadRequest, map[string]any{"ok": false, "error": "bad json: " + err.Error()})
		return
	}
	from := in.From
	if bus.NormName(from) == "" {
		from = "user-web"
	}
	m, n, dup, err := s.b.Send(from, in.To, in.Body, in.Kind, in.ReplyTo)
	if err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]any{"ok": false, "error": err.Error()})
		return
	}
	if s.onChange != nil {
		s.onChange()
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"ok": true, "messageId": m.ID, "recipients": n, "dup": dup,
	})
}

type deleteDTO struct {
	MessageID string `json:"messageId"`
}

// handleDelete discards a message that is still unread in at least one
// inbox. Read history is intentionally immutable here: the dashboard offers
// deletion for stale pending mail, not for rewriting delivered messages.
func (s *server) handleDelete(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		http.Error(w, "POST only", http.StatusMethodNotAllowed)
		return
	}
	if !checkMutatingPost(w, r) {
		return
	}
	var in deleteDTO
	if err := json.NewDecoder(r.Body).Decode(&in); err != nil {
		if isBodyTooLarge(err) {
			writeJSON(w, http.StatusRequestEntityTooLarge, map[string]any{"ok": false, "error": "request body too large"})
			return
		}
		writeJSON(w, http.StatusBadRequest, map[string]any{"ok": false, "error": "bad json: " + err.Error()})
		return
	}
	n, err := s.b.DeleteMessage(in.MessageID)
	if err != nil {
		code := http.StatusBadRequest
		if errors.Is(err, bus.ErrNotUnread) {
			code = http.StatusConflict
		}
		writeJSON(w, code, map[string]any{"ok": false, "error": err.Error()})
		return
	}
	if s.onChange != nil {
		s.onChange()
	}
	writeJSON(w, http.StatusOK, map[string]any{"ok": true, "deleted": n})
}

// --- A2A boundary ------------------------------------------------------------
//
// agentbus speaks a pragmatic subset of A2A (agentprotocol spec): JSON-RPC 2.0
// over HTTP, `message/send` with text parts, one agent URL per session at
// /a2a/{name}, and an Agent Card at /.well-known/agent-card.json relative to
// that URL. Streaming/tasks/artifacts are not implemented (v1); see docs/design.md
// for the envelope mapping.

func (s *server) handleRootCard(w http.ResponseWriter, r *http.Request) {
	writeJSON(w, http.StatusOK, map[string]any{
		"name":               "agentbus",
		"description":        "Local message bus for concurrent AI coding-agent sessions; per-agent endpoints live at /a2a/{name}",
		"url":                s.baseURL + "/",
		"version":            s.version,
		"protocolVersion":    "0.3.0",
		"preferredTransport": "JSONRPC",
		"capabilities":       map[string]any{"streaming": false, "pushNotifications": false, "stateTransitionHistory": false},
		"defaultInputModes":  []string{"text/plain"},
		"defaultOutputModes": []string{"text/plain"},
		"skills":             []map[string]any{{"id": "agentbus-router", "name": "Route messages to local agent sessions"}},
	})
}

func (s *server) sessionByName(name string) (bus.Session, bool) {
	for _, sess := range s.b.Who() {
		if sess.Name == name {
			return sess, true
		}
	}
	return bus.Session{}, false
}

func (s *server) handleA2A(w http.ResponseWriter, r *http.Request) {
	rest := strings.TrimPrefix(r.URL.Path, "/a2a/")
	parts := strings.Split(rest, "/")
	name := parts[0]
	sess, ok := s.sessionByName(name)
	if !ok {
		writeJSON(w, http.StatusNotFound, map[string]any{"ok": false, "error": "no live session " + name})
		return
	}
	// Agent Card: GET /a2a/{name}/.well-known/agent-card.json
	if len(parts) > 1 && strings.Join(parts[1:], "/") == ".well-known/agent-card.json" {
		desc := fmt.Sprintf("agentbus session '%s' (%s)", name, sess.Agent)
		if sess.Status != "" {
			desc += " — " + sess.Status
		}
		writeJSON(w, http.StatusOK, map[string]any{
			"name":               name,
			"description":        desc,
			"url":                s.baseURL + "/a2a/" + name,
			"version":            s.version,
			"protocolVersion":    "0.3.0",
			"preferredTransport": "JSONRPC",
			"capabilities":       map[string]any{"streaming": false, "pushNotifications": false, "stateTransitionHistory": false},
			"defaultInputModes":  []string{"text/plain"},
			"defaultOutputModes": []string{"text/plain"},
			"skills":             []map[string]any{{"id": "agentbus-session", "name": "Local parallel coding session"}},
		})
		return
	}
	if r.Method != http.MethodPost {
		http.Error(w, "POST JSON-RPC or GET agent card", http.StatusMethodNotAllowed)
		return
	}
	if !checkMutatingPost(w, r) {
		return
	}

	var req struct {
		JSONRPC string          `json:"jsonrpc"`
		ID      json.RawMessage `json:"id"`
		Method  string          `json:"method"`
		Params  struct {
			Message struct {
				MessageID string `json:"messageId"`
				Role      string `json:"role"`
				Parts     []struct {
					Kind string `json:"kind"`
					Text string `json:"text"`
				} `json:"parts"`
				Metadata struct {
					Agentbus struct {
						From    string `json:"from"`
						Kind    string `json:"kind"`
						ReplyTo string `json:"replyTo"`
					} `json:"agentbus"`
				} `json:"metadata"`
			} `json:"message"`
		} `json:"params"`
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		if isBodyTooLarge(err) {
			writeJSON(w, http.StatusRequestEntityTooLarge, map[string]any{"jsonrpc": "2.0", "id": nil, "error": map[string]any{"code": -32600, "message": "request body too large"}})
			return
		}
		writeJSON(w, http.StatusBadRequest, map[string]any{"jsonrpc": "2.0", "id": nil, "error": map[string]any{"code": -32700, "message": "parse error: " + err.Error()}})
		return
	}
	rpcErr := func(code int, msg string) {
		writeJSON(w, http.StatusOK, map[string]any{"jsonrpc": "2.0", "id": req.ID, "error": map[string]any{"code": code, "message": msg}})
	}
	if req.Method != "message/send" {
		rpcErr(-32601, "method not supported: agentbus implements the A2A subset 'message/send' (text parts) only")
		return
	}
	var text strings.Builder
	for _, p := range req.Params.Message.Parts {
		if p.Kind == "text" || p.Kind == "" {
			if text.Len() > 0 {
				text.WriteByte('\n')
			}
			text.WriteString(p.Text)
		}
	}
	md := req.Params.Message.Metadata.Agentbus
	from := md.From
	if bus.NormName(from) == "" {
		from = "a2a-client"
	}
	m, _, _, err := s.b.Send(from, name, text.String(), md.Kind, md.ReplyTo)
	if err != nil {
		rpcErr(-32000, err.Error())
		return
	}
	if s.onChange != nil {
		s.onChange()
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"jsonrpc": "2.0",
		"id":      req.ID,
		"result": map[string]any{
			"messageId": m.ID,
			"kind":      "message",
			"role":      "agent",
			"parts":     []map[string]any{{"kind": "text", "text": "queued for delivery to '" + name + "'"}},
			"contextId": name,
			"metadata":  map[string]any{"agentbus": map[string]any{"queued": true}},
		},
	})
}

// CheckHTTP pings the HTTP listener described by opts.
func CheckHTTP(opts Options) bool {
	if !opts.Enabled {
		return false
	}
	opts = normalizeOptions(opts)
	probeHost := opts.Host
	switch strings.Trim(probeHost, "[]") {
	case "0.0.0.0":
		probeHost = "127.0.0.1"
	case "::":
		probeHost = "::1"
	}
	addr := net.JoinHostPort(probeHost, strconv.Itoa(opts.Port))
	return checkHTTP("http://"+addr+"/api/state", opts.Token)
}

// ServeHTTPCheck pings the dashboard using environment variables (used by doctor/tests).
func ServeHTTPCheck() bool {
	return CheckHTTP(OptionsFromEnv())
}

func checkHTTP(targetURL, token string) bool {
	req, err := http.NewRequest(http.MethodGet, targetURL, nil)
	if err != nil {
		return false
	}
	if token != "" {
		req.Header.Set("Authorization", "Bearer "+token)
	}
	c := http.Client{Timeout: 2 * time.Second}
	resp, err := c.Do(req)
	if err != nil {
		return false
	}
	defer resp.Body.Close()
	return resp.StatusCode == http.StatusOK
}
