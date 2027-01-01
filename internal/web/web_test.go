package web

import (
	"bytes"
	"encoding/json"
	"net"
	"net/http"
	"net/http/httptest"
	"regexp"
	"strconv"
	"strings"
	"testing"
	"time"
	"unicode"

	"github.com/windviki/agentbus/internal/bus"
	"github.com/windviki/agentbus/internal/service"
)

func newTestServer(t *testing.T, token string) (*server, *bus.Bus, *int) {
	t.Helper()
	b := bus.New(bus.Options{
		Now:      func() time.Time { return time.Unix(1700000000, 0) },
		PidAlive: func(int, string) bool { return true },
	})
	changes := 0
	s := &server{
		b:        b,
		version:  "0.4.0-test",
		started:  time.Now().Add(-5 * time.Second),
		token:    token,
		baseURL:  "http://127.0.0.1:8787",
		onChange: func() { changes++ },
	}
	return s, b, &changes
}

// The dashboard fetches ./api/… relative to its own address so it works behind
// reverse proxies like code-server's /proxy/<port>/ or /absproxy/<port>/.
// Opened without a trailing slash, relative calls resolve against the parent
// path, so the page moves itself to the slashed address before its first fetch.
func TestIndexMovesProxiedAddressToTrailingSlash(t *testing.T) {
	const filePattern = `\.[^/]+$`
	const guard = `if(!location.pathname.endsWith("/")&&!/` + filePattern + `/.test(location.pathname))location.replace(location.pathname+"/"+location.search+location.hash)`

	rec := httptest.NewRecorder()
	(&server{}).handleIndex(rec, httptest.NewRequest(http.MethodGet, "/", nil))
	if rec.Code != http.StatusOK {
		t.Fatalf("GET / = %d, want 200", rec.Code)
	}
	page := rec.Body.String()

	title := strings.Index(page, "<title>agentbus</title>")
	if title < 0 {
		t.Fatal("dashboard title missing")
	}
	afterTitle := strings.TrimLeftFunc(page[title+len("<title>agentbus</title>"):], unicode.IsSpace)
	script, ok := strings.CutPrefix(afterTitle, "<script>")
	if !ok {
		t.Fatal("the first element after <title> is not the address guard")
	}
	code, _, _ := strings.Cut(script, "</script>")
	if !strings.Contains(code, guard) {
		t.Fatalf("address guard missing right after <title>:\n%s", code)
	}
	api := strings.Index(page, `"./api/"`)
	if api < 0 {
		t.Fatal("relative api path missing from the page")
	}
	if strings.Index(page, guard) > api {
		t.Fatal("an api call appears before the address guard")
	}

	fileRe := regexp.MustCompile(filePattern)
	shouldRedirect := func(p string) bool {
		return !strings.HasSuffix(p, "/") && !fileRe.MatchString(p)
	}
	for _, path := range []string{"/proxy/8787", "/proxy/18787", "/absproxy/8787", "/agentbus", "/v1.2/bus"} {
		if !shouldRedirect(path) {
			t.Errorf("%s should move to its slashed address", path)
		}
	}
	for _, path := range []string{"/", "/proxy/8787/", "/absproxy/8787/", "/index.html", "/proxy/8787/index.html"} {
		if shouldRedirect(path) {
			t.Errorf("%s must stay put", path)
		}
	}
}

func TestIndexIsServedOnlyAtRoot(t *testing.T) {
	for _, path := range []string{"/index.html", "/a2a"} {
		rec := httptest.NewRecorder()
		(&server{}).handleIndex(rec, httptest.NewRequest(http.MethodGet, path, nil))
		if rec.Code != http.StatusNotFound {
			t.Errorf("GET %s = %d, want 404", path, rec.Code)
		}
	}
}

func TestIndexDashboardFixes(t *testing.T) {
	page := string(indexHTML)
	if !strings.Contains(page, "function deleteMessage(") {
		t.Fatal("index.html is missing function deleteMessage")
	}
	if strings.Contains(page, "function compose(") {
		t.Fatal("dead code function compose should be removed from index.html")
	}
	if !strings.Contains(page, "antigravity:") {
		t.Fatal("antigravity missing from AGENT_HUES")
	}
	if !strings.Contains(page, "Antigravity") {
		t.Fatal("Antigravity missing from empty-state harness list")
	}
	if !strings.Contains(page, `id="workingOnly"`) {
		t.Fatal("working-only sidebar filter toggle missing")
	}
	start := strings.Index(page, "function renderComposer()")
	if start < 0 {
		t.Fatal("renderComposer missing from index.html")
	}
	composerEnd := strings.Index(page[start:], "\n}")
	if composerEnd < 0 {
		t.Fatal("renderComposer end not found")
	}
	composerFn := page[start : start+composerEnd]
	if strings.Contains(composerFn, `=== "reply"`) {
		t.Fatal("renderComposer must not reset user-selected reply kind on 2s poll")
	}
}

func TestIndexThemeAndEnhancements(t *testing.T) {
	page := string(indexHTML)
	for _, want := range []string{
		`[data-theme="light"]`,
		`[data-theme="dark"]`,
		`id="themeLight"`,
		`id="themeDark"`,
		`localStorage.getItem("ab-theme")`,
		`id="rosterSearch"`,
		`id="feedSearch"`,
		`id="sessionStrip"`,
		`function formatBody(`,
		`id="settingsBtn"`,
		`id="settingsModal"`,
		`id="cfgAutoStart"`,
		`api("config"`,
	} {
		if !strings.Contains(page, want) {
			t.Errorf("index.html missing expected token %q", want)
		}
	}
	if strings.Contains(page, "radial-gradient(") {
		t.Error("index.html should avoid decorative radial-gradient background glows")
	}
}

func TestHandleState(t *testing.T) {
	s, b, _ := newTestServer(t, "")
	if _, _, err := b.Register("sid:a", "alice", "antigravity", "/repo", "main", 0, ""); err != nil {
		t.Fatal(err)
	}
	if _, _, _, err := b.Send("user-web", "alice", "hello", bus.KindChat, ""); err != nil {
		t.Fatal(err)
	}

	h := s.handler()
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest(http.MethodPost, "/api/state", nil))
	if rec.Code != http.StatusMethodNotAllowed {
		t.Fatalf("POST /api/state = %d, want 405", rec.Code)
	}

	rec = httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/api/state", nil))
	if rec.Code != http.StatusOK {
		t.Fatalf("GET /api/state = %d, want 200", rec.Code)
	}
	var got stateDTO
	if err := json.Unmarshal(rec.Body.Bytes(), &got); err != nil {
		t.Fatalf("unmarshal state: %v", err)
	}
	if !got.OK || got.Version != "0.4.0-test" || len(got.Sessions) != 1 || len(got.Messages) != 1 {
		t.Fatalf("unexpected state: %+v", got)
	}
	if len(got.Unread) != 1 {
		t.Fatalf("expected 1 unread entry, got %+v", got.Unread)
	}
}

func TestHandleSendAndDelete(t *testing.T) {
	s, b, changes := newTestServer(t, "")
	if _, _, err := b.Register("sid:a", "alice", "claude-code", "/repo", "main", 0, ""); err != nil {
		t.Fatal(err)
	}
	h := s.handler()

	// Send a message.
	req := httptest.NewRequest(http.MethodPost, "/api/send", strings.NewReader(`{"to":"alice","body":"ping","kind":"request"}`))
	req.Header.Set("Content-Type", "application/json")
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("POST /api/send = %d (%s), want 200", rec.Code, rec.Body.String())
	}
	var sendResp struct {
		OK         bool   `json:"ok"`
		MessageID  string `json:"messageId"`
		Recipients int    `json:"recipients"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &sendResp); err != nil {
		t.Fatal(err)
	}
	if !sendResp.OK || sendResp.MessageID == "" || sendResp.Recipients != 1 {
		t.Fatalf("unexpected send response: %+v", sendResp)
	}
	if *changes != 1 {
		t.Fatalf("onChange = %d, want 1", *changes)
	}

	// Delete the still-unread message.
	delReq := httptest.NewRequest(http.MethodPost, "/api/delete", strings.NewReader(`{"messageId":"`+sendResp.MessageID+`"}`))
	delReq.Header.Set("Content-Type", "application/json")
	delRec := httptest.NewRecorder()
	h.ServeHTTP(delRec, delReq)
	if delRec.Code != http.StatusOK {
		t.Fatalf("POST /api/delete = %d (%s), want 200", delRec.Code, delRec.Body.String())
	}
	var delResp struct {
		OK      bool `json:"ok"`
		Deleted int  `json:"deleted"`
	}
	if err := json.Unmarshal(delRec.Body.Bytes(), &delResp); err != nil {
		t.Fatal(err)
	}
	if !delResp.OK || delResp.Deleted != 1 {
		t.Fatalf("unexpected delete response: %+v", delResp)
	}
	if *changes != 2 {
		t.Fatalf("onChange = %d, want 2", *changes)
	}

	// Deleting again (no longer unread) must return 409 Conflict.
	delReq2 := httptest.NewRequest(http.MethodPost, "/api/delete", strings.NewReader(`{"messageId":"`+sendResp.MessageID+`"}`))
	delReq2.Header.Set("Content-Type", "application/json")
	delRec2 := httptest.NewRecorder()
	h.ServeHTTP(delRec2, delReq2)
	if delRec2.Code != http.StatusConflict {
		t.Fatalf("second POST /api/delete = %d (%s), want 409", delRec2.Code, delRec2.Body.String())
	}
}

func TestMutatingPostHardening(t *testing.T) {
	s, b, _ := newTestServer(t, "")
	if _, _, err := b.Register("sid:a", "alice", "claude-code", "/repo", "main", 0, ""); err != nil {
		t.Fatal(err)
	}
	h := s.handler()

	a2aBody := `{"jsonrpc":"2.0","id":1,"method":"message/send","params":{"message":{"parts":[{"kind":"text","text":"hi"}]}}}`
	endpoints := []struct {
		path string
		body string
	}{
		{"/api/send", `{"to":"alice","body":"msg1"}`},
		{"/api/delete", `{"messageId":"m-999"}`},
		{"/a2a/alice", a2aBody},
	}

	for _, ep := range endpoints {
		// Cross-origin request rejected with 403.
		req := httptest.NewRequest(http.MethodPost, ep.path, strings.NewReader(ep.body))
		req.Host = "127.0.0.1:8787"
		req.Header.Set("Origin", "https://evil.example")
		req.Header.Set("Content-Type", "application/json")
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, req)
		if rec.Code != http.StatusForbidden {
			t.Errorf("POST %s with evil Origin = %d, want 403", ep.path, rec.Code)
		}

		// Null origin rejected with 403.
		req = httptest.NewRequest(http.MethodPost, ep.path, strings.NewReader(ep.body))
		req.Header.Set("Origin", "null")
		req.Header.Set("Content-Type", "application/json")
		rec = httptest.NewRecorder()
		h.ServeHTTP(rec, req)
		if rec.Code != http.StatusForbidden {
			t.Errorf("POST %s with null Origin = %d, want 403", ep.path, rec.Code)
		}

		// Form/text no-cors Content-Type rejected with 415.
		for _, ct := range []string{"", "text/plain", "application/x-www-form-urlencoded"} {
			req = httptest.NewRequest(http.MethodPost, ep.path, strings.NewReader(ep.body))
			if ct != "" {
				req.Header.Set("Content-Type", ct)
			}
			rec = httptest.NewRecorder()
			h.ServeHTTP(rec, req)
			if rec.Code != http.StatusUnsupportedMediaType {
				t.Errorf("POST %s with Content-Type %q = %d, want 415", ep.path, ct, rec.Code)
			}
		}

		// Oversized valid JSON body (> 1 MiB) rejected with 413.
		big := append([]byte(`{"body":"`), bytes.Repeat([]byte("a"), maxPostBodyBytes+64)...)
		big = append(big, []byte(`"}`)...)
		req = httptest.NewRequest(http.MethodPost, ep.path, bytes.NewReader(big))
		req.Header.Set("Content-Type", "application/json")
		rec = httptest.NewRecorder()
		h.ServeHTTP(rec, req)
		if rec.Code != http.StatusRequestEntityTooLarge {
			t.Errorf("POST %s with oversized body = %d, want 413", ep.path, rec.Code)
		}
	}

	// Cross-site Sec-Fetch-Site with evil Origin is still rejected with 403.
	reqCross := httptest.NewRequest(http.MethodPost, "/api/send", strings.NewReader(`{"to":"alice","body":"evil-cross-site"}`))
	reqCross.Host = "127.0.0.1:8787"
	reqCross.Header.Set("Origin", "https://evil.example")
	reqCross.Header.Set("Sec-Fetch-Site", "cross-site")
	reqCross.Header.Set("Content-Type", "application/json")
	recCross := httptest.NewRecorder()
	h.ServeHTTP(recCross, reqCross)
	if recCross.Code != http.StatusForbidden {
		t.Errorf("cross-site evil Origin = %d, want 403", recCross.Code)
	}

	// Valid origins: localhost, same-host, X-Forwarded-Host (incl. default port),
	// and reverse-proxy same-origin (Sec-Fetch-Site: same-origin without X-Forwarded-Host).
	validCases := []struct {
		name      string
		origin    string
		host      string
		xfh       string
		fetchSite string
		body      string
	}{
		{"localhost", "http://localhost:8787", "127.0.0.1:8787", "", "", `{"to":"alice","body":"from-localhost"}`},
		{"same-host", "https://ide.example.com", "ide.example.com", "", "", `{"to":"alice","body":"from-same-host"}`},
		{"forwarded-host", "https://proxy.example.com", "127.0.0.1:8787", "proxy.example.com, internal", "", `{"to":"alice","body":"from-proxy"}`},
		{"forwarded-default-port-443", "https://dev.example.com", "127.0.0.1:8787", "dev.example.com:443", "", `{"to":"alice","body":"from-proxy-443"}`},
		{"forwarded-default-port-80", "http://dev.example.com:80", "127.0.0.1:8787", "dev.example.com", "", `{"to":"alice","body":"from-proxy-80"}`},
		{"same-origin-proxy-no-xfh", "https://ide.example.com", "127.0.0.1:8787", "", "same-origin", `{"to":"alice","body":"from-code-server"}`},
	}
	for _, tc := range validCases {
		req := httptest.NewRequest(http.MethodPost, "/api/send", strings.NewReader(tc.body))
		req.Host = tc.host
		req.Header.Set("Origin", tc.origin)
		if tc.xfh != "" {
			req.Header.Set("X-Forwarded-Host", tc.xfh)
		}
		if tc.fetchSite != "" {
			req.Header.Set("Sec-Fetch-Site", tc.fetchSite)
		}
		req.Header.Set("Content-Type", "application/json; charset=utf-8")
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, req)
		if rec.Code != http.StatusOK {
			t.Errorf("%s: POST /api/send = %d (%s), want 200", tc.name, rec.Code, rec.Body.String())
		}
	}
}

func TestGuardAuth(t *testing.T) {
	s, _, _ := newTestServer(t, "secret-token")
	h := s.handler()

	// Unauthenticated and wrong token must get 401.
	for _, req := range []*http.Request{
		httptest.NewRequest(http.MethodGet, "/api/state", nil),
		func() *http.Request {
			r := httptest.NewRequest(http.MethodGet, "/api/state", nil)
			r.Header.Set("Authorization", "Bearer wrong")
			return r
		}(),
	} {
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, req)
		if rec.Code != http.StatusUnauthorized {
			t.Fatalf("unauthorized request got %d, want 401", rec.Code)
		}
	}

	// All three supported token transports succeed.
	authReqs := []*http.Request{
		func() *http.Request {
			r := httptest.NewRequest(http.MethodGet, "/api/state", nil)
			r.Header.Set("Authorization", "Bearer secret-token")
			return r
		}(),
		func() *http.Request {
			r := httptest.NewRequest(http.MethodGet, "/api/state", nil)
			r.Header.Set("X-Agentbus-Token", "secret-token")
			return r
		}(),
		httptest.NewRequest(http.MethodGet, "/api/state?token=secret-token", nil),
	}
	for i, req := range authReqs {
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, req)
		if rec.Code != http.StatusOK {
			t.Errorf("auth case %d: got %d, want 200", i, rec.Code)
		}
	}
}

func TestA2AEndpoints(t *testing.T) {
	s, b, _ := newTestServer(t, "")
	if _, _, err := b.Register("sid:b", "bob", "kimi", "/repo", "main", 0, ""); err != nil {
		t.Fatal(err)
	}
	h := s.handler()

	// Root agent card.
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/.well-known/agent-card.json", nil))
	if rec.Code != http.StatusOK {
		t.Fatalf("root agent card = %d, want 200", rec.Code)
	}

	// Per-session agent card.
	rec = httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/a2a/bob/.well-known/agent-card.json", nil))
	if rec.Code != http.StatusOK {
		t.Fatalf("bob agent card = %d, want 200", rec.Code)
	}

	// Unknown session returns 404.
	rec = httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/a2a/ghost/.well-known/agent-card.json", nil))
	if rec.Code != http.StatusNotFound {
		t.Fatalf("unknown session card = %d, want 404", rec.Code)
	}

	// JSON-RPC message/send returns result.messageId and no duplicate result.jsonrpc.
	rpcReq := httptest.NewRequest(http.MethodPost, "/a2a/bob", strings.NewReader(`{
		"jsonrpc":"2.0",
		"id":"req-1",
		"method":"message/send",
		"params":{"message":{"parts":[{"kind":"text","text":"hello via a2a"}]}}
	}`))
	rpcReq.Header.Set("Content-Type", "application/json")
	rec = httptest.NewRecorder()
	h.ServeHTTP(rec, rpcReq)
	if rec.Code != http.StatusOK {
		t.Fatalf("POST /a2a/bob = %d (%s), want 200", rec.Code, rec.Body.String())
	}
	var rpcResp struct {
		JSONRPC string         `json:"jsonrpc"`
		ID      string         `json:"id"`
		Result  map[string]any `json:"result"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &rpcResp); err != nil {
		t.Fatal(err)
	}
	if rpcResp.JSONRPC != "2.0" || rpcResp.ID != "req-1" {
		t.Fatalf("unexpected rpc envelope: %+v", rpcResp)
	}
	if _, hasDup := rpcResp.Result["jsonrpc"]; hasDup {
		t.Fatalf("result must not contain duplicate jsonrpc key: %+v", rpcResp.Result)
	}
	if _, hasOldID := rpcResp.Result["id"]; hasOldID {
		t.Fatalf("result must use messageId instead of id: %+v", rpcResp.Result)
	}
	if msgID, ok := rpcResp.Result["messageId"].(string); !ok || msgID == "" {
		t.Fatalf("result.messageId missing: %+v", rpcResp.Result)
	}

	// Unsupported method returns JSON-RPC error -32601.
	badMethod := httptest.NewRequest(http.MethodPost, "/a2a/bob", strings.NewReader(`{"jsonrpc":"2.0","id":2,"method":"tasks/get"}`))
	badMethod.Header.Set("Content-Type", "application/json")
	rec = httptest.NewRecorder()
	h.ServeHTTP(rec, badMethod)
	if rec.Code != http.StatusOK {
		t.Fatalf("unsupported method status = %d, want 200", rec.Code)
	}
	var errOut struct {
		Error struct {
			Code int `json:"code"`
		} `json:"error"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &errOut); err != nil {
		t.Fatal(err)
	}
	if errOut.Error.Code != -32601 {
		t.Fatalf("error code = %d, want -32601", errOut.Error.Code)
	}
}

func startTestHTTPServer(t *testing.T, token string) (port string) {
	t.Helper()
	s, _, _ := newTestServer(t, token)
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	srv := &http.Server{Handler: s.handler()}
	go func() { _ = srv.Serve(ln) }()
	t.Cleanup(func() { _ = srv.Close() })
	_, p, err := net.SplitHostPort(ln.Addr().String())
	if err != nil {
		t.Fatal(err)
	}
	return p
}

func TestServeHTTPCheck(t *testing.T) {
	// Without token.
	portNoTok := startTestHTTPServer(t, "")
	t.Setenv("AGENTBUS_WEB", "")
	t.Setenv("AGENTBUS_WEB_PORT", portNoTok)
	t.Setenv("AGENTBUS_WEB_TOKEN", "")
	if !ServeHTTPCheck() {
		t.Fatal("ServeHTTPCheck() without token = false, want true")
	}

	// With token configured on server and in env.
	portTok := startTestHTTPServer(t, "tok-123")
	t.Setenv("AGENTBUS_WEB_PORT", portTok)
	t.Setenv("AGENTBUS_WEB_TOKEN", "tok-123")
	if !ServeHTTPCheck() {
		t.Fatal("ServeHTTPCheck() with matching AGENTBUS_WEB_TOKEN = false, want true")
	}

	// With mismatched token.
	t.Setenv("AGENTBUS_WEB_TOKEN", "wrong-tok")
	if ServeHTTPCheck() {
		t.Fatal("ServeHTTPCheck() with wrong AGENTBUS_WEB_TOKEN = true, want false")
	}

	// Disabled web server.
	t.Setenv("AGENTBUS_WEB", "0")
	t.Setenv("AGENTBUS_WEB_PORT", strconv.Itoa(8787))
	if ServeHTTPCheck() {
		t.Fatal("ServeHTTPCheck() with AGENTBUS_WEB=0 = true, want false")
	}
}

func TestWebUIDisabledKeepsAPIAndA2A(t *testing.T) {
	s, _, _ := newTestServer(t, "")
	s.uiDisabled = true
	h := s.handler()

	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/", nil))
	if rec.Code != http.StatusNotFound {
		t.Fatalf("GET / with uiDisabled=true = %d, want 404", rec.Code)
	}

	rec = httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/api/state", nil))
	if rec.Code != http.StatusOK {
		t.Fatalf("GET /api/state with uiDisabled=true = %d, want 200", rec.Code)
	}
	var got stateDTO
	if err := json.Unmarshal(rec.Body.Bytes(), &got); err != nil {
		t.Fatal(err)
	}
	if !got.OK || got.UIEnabled {
		t.Fatalf("unexpected stateDTO when uiDisabled=true: %+v", got)
	}

	rec = httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/.well-known/agent-card.json", nil))
	if rec.Code != http.StatusOK {
		t.Fatalf("GET /.well-known/agent-card.json with uiDisabled=true = %d, want 200", rec.Code)
	}
}

func TestStartWithOptionsDisabledAndUIOptOut(t *testing.T) {
	b := bus.New(bus.Options{
		Now:      func() time.Time { return time.Unix(1700000000, 0) },
		PidAlive: func(int, string) bool { return true },
	})

	addr, stop := StartWithOptions(b, "0.5.0-test", time.Now(), Options{Enabled: false, UI: true, Host: "127.0.0.1", Port: 18999}, nil)
	defer stop()
	if addr != "" {
		t.Fatalf("StartWithOptions(Enabled=false) addr = %q, want empty", addr)
	}
	if CheckHTTP(Options{Enabled: false, Host: "127.0.0.1", Port: 18999}) {
		t.Fatal("CheckHTTP(Enabled=false) = true, want false")
	}

	// Pick an ephemeral port, then bind with UI=false.
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	port := ln.Addr().(*net.TCPAddr).Port
	_ = ln.Close()

	opts := Options{Enabled: true, UI: false, Host: "127.0.0.1", Port: port}
	addr, stop2 := StartWithOptions(b, "0.5.0-test", time.Now(), opts, nil)
	defer stop2()
	if addr != "127.0.0.1:"+strconv.Itoa(port) {
		t.Fatalf("addr = %q, want 127.0.0.1:%d", addr, port)
	}
	if !CheckHTTP(opts) {
		t.Fatal("CheckHTTP(Enabled=true, UI=false) = false, want true")
	}
	resp, err := http.Get("http://" + addr + "/")
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if resp.StatusCode != http.StatusNotFound {
		t.Fatalf("GET / on UI-disabled listener = %d, want 404", resp.StatusCode)
	}
}

func TestHandleConfigGetPostAndSecurity(t *testing.T) {
	for _, k := range []string{
		"AGENTBUS_CONFIG", "AGENTBUS_WEB", "AGENTBUS_WEB_UI", "AGENTBUS_WEB_HOST",
		"AGENTBUS_WEB_PORT", "AGENTBUS_WEB_TOKEN", "AGENTBUS_IDLE_TTL", "AGENTBUS_SUBAGENT_IDLE_TTL", "AGENTBUS_BUSY_TTL",
		"AGENTBUS_AUTOSTART",
	} {
		t.Setenv(k, "")
	}

	s, _, _ := newTestServer(t, "api-secret")
	s.home = t.TempDir()
	var synced []bool
	s.serviceSync = func(enabled bool) (service.Result, error) {
		synced = append(synced, enabled)
		return service.Result{Backend: "mock", Changed: true, Note: "synced"}, nil
	}
	s.serviceInfo = func() service.Status {
		return service.Status{
			Platform: "linux", Backend: "mock", Supported: true,
			Installed: len(synced) > 0 && synced[len(synced)-1],
			Enabled:   len(synced) > 0 && synced[len(synced)-1],
			Active:    true, Detail: "mock detail",
		}
	}
	h := s.handler()

	// Unauthenticated GET /api/config must fail with 401.
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/api/config", nil))
	if rec.Code != http.StatusUnauthorized {
		t.Fatalf("unauth GET /api/config = %d, want 401", rec.Code)
	}

	// Authenticated GET /api/config returns defaults and never leaks raw token.
	t.Setenv("AGENTBUS_WEB_TOKEN", "env-super-secret")
	req := httptest.NewRequest(http.MethodGet, "/api/config", nil)
	req.Header.Set("Authorization", "Bearer api-secret")
	rec = httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("GET /api/config = %d (%s), want 200", rec.Code, rec.Body.String())
	}
	if strings.Contains(rec.Body.String(), "env-super-secret") {
		t.Fatalf("GET /api/config leaked secret token: %s", rec.Body.String())
	}
	var got struct {
		OK  bool `json:"ok"`
		Web struct {
			Enabled  bool   `json:"enabled"`
			UI       bool   `json:"ui"`
			Host     string `json:"host"`
			Port     int    `json:"port"`
			TokenSet bool   `json:"token_set"`
		} `json:"web"`
		Service struct {
			AutoStart bool   `json:"autostart"`
			Backend   string `json:"backend"`
		} `json:"service"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &got); err != nil {
		t.Fatal(err)
	}
	if !got.OK || !got.Web.Enabled || got.Web.Port != 8787 || !got.Web.TokenSet || !got.Service.AutoStart || got.Service.Backend != "mock" {
		t.Fatalf("unexpected GET /api/config payload: %+v", got)
	}
	t.Setenv("AGENTBUS_WEB_TOKEN", "")

	// Cross-origin POST /api/config must fail with 403.
	badOrigin := httptest.NewRequest(http.MethodPost, "/api/config", strings.NewReader(`{"updates":{"service.autostart":false}}`))
	badOrigin.Header.Set("Authorization", "Bearer api-secret")
	badOrigin.Header.Set("Content-Type", "application/json")
	badOrigin.Header.Set("Origin", "https://evil.example")
	rec = httptest.NewRecorder()
	h.ServeHTTP(rec, badOrigin)
	if rec.Code != http.StatusForbidden {
		t.Fatalf("evil origin POST /api/config = %d, want 403", rec.Code)
	}

	// Valid POST updating service.autostart=false and web.port=9095 triggers serviceSync and restart_required.
	post := httptest.NewRequest(http.MethodPost, "/api/config", strings.NewReader(`{"updates":{"service.autostart":false,"web.port":9095,"web.token":"new-tok"}}`))
	post.Header.Set("Authorization", "Bearer api-secret")
	post.Header.Set("Content-Type", "application/json")
	rec = httptest.NewRecorder()
	h.ServeHTTP(rec, post)
	if rec.Code != http.StatusOK {
		t.Fatalf("POST /api/config = %d (%s), want 200", rec.Code, rec.Body.String())
	}
	if strings.Contains(rec.Body.String(), "new-tok") {
		t.Fatalf("POST /api/config leaked new token: %s", rec.Body.String())
	}
	var postResp struct {
		OK              bool   `json:"ok"`
		RestartRequired bool   `json:"restart_required"`
		ServiceNote     string `json:"service_note"`
		Web             struct {
			Port     int  `json:"port"`
			TokenSet bool `json:"token_set"`
		} `json:"web"`
		Service struct {
			AutoStart bool `json:"autostart"`
		} `json:"service"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &postResp); err != nil {
		t.Fatal(err)
	}
	if !postResp.OK || !postResp.RestartRequired || postResp.Web.Port != 9095 || !postResp.Web.TokenSet || postResp.Service.AutoStart || postResp.ServiceNote != "synced" {
		t.Fatalf("unexpected POST /api/config response: %+v", postResp)
	}
	if len(synced) != 1 || synced[0] != false {
		t.Fatalf("expected serviceSync(false), got %v", synced)
	}

	// Unsetting web.token clears it cleanly.
	unsetReq := httptest.NewRequest(http.MethodPost, "/api/config", strings.NewReader(`{"unsets":["web.token"]}`))
	unsetReq.Header.Set("Authorization", "Bearer api-secret")
	unsetReq.Header.Set("Content-Type", "application/json")
	rec = httptest.NewRecorder()
	h.ServeHTTP(rec, unsetReq)
	if rec.Code != http.StatusOK {
		t.Fatalf("POST unset /api/config = %d (%s), want 200", rec.Code, rec.Body.String())
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &postResp); err != nil {
		t.Fatal(err)
	}
	if postResp.Web.TokenSet {
		t.Fatal("expected web.token cleared after unset")
	}

	// Invalid key returns 400.
	badKey := httptest.NewRequest(http.MethodPost, "/api/config", strings.NewReader(`{"updates":{"bad.key":"x"}}`))
	badKey.Header.Set("Authorization", "Bearer api-secret")
	badKey.Header.Set("Content-Type", "application/json")
	rec = httptest.NewRecorder()
	h.ServeHTTP(rec, badKey)
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("POST invalid key = %d, want 400", rec.Code)
	}
}

func TestHandleStateSendRelayAndConfigSubagentTTL(t *testing.T) {
	for _, k := range []string{
		"AGENTBUS_CONFIG", "AGENTBUS_IDLE_TTL", "AGENTBUS_SUBAGENT_IDLE_TTL", "AGENTBUS_BUSY_TTL",
	} {
		t.Setenv(k, "")
	}
	s, b, _ := newTestServer(t, "")
	s.home = t.TempDir()

	// Coordinator with rich metadata + unregistered delegate + live child.
	if _, _, err := b.RegisterWithMeta("sid:bb8e1f2c-0001", "kindle-marten", "antigravity", "/work/novel", "main", 0, "", bus.SessionMeta{
		Title:   "小说审稿主会话",
		Group:   "Novel Swarm",
		Aliases: []string{"novel-coord"},
		Delegates: []bus.Delegate{
			{Name: "aurora-auditor", NativeID: "cd3da4e3-1111", Role: "worker", State: "RUNNING"},
		},
		HasDelegates: true,
	}); err != nil {
		t.Fatal(err)
	}
	b.SetRepo("sid:bb8e1f2c-0001", "/work/novel/.git")
	b.SetState("sid:bb8e1f2c-0001", bus.StateWorking)

	if _, _, err := b.RegisterWithMeta("sid:deadbeef-0002", "live-judge", "antigravity", "/work/novel", "main", 0, "", bus.SessionMeta{
		NativeName: "G2 Blind Judge",
		ParentID:   "sid:bb8e1f2c-0001",
		RootID:     "sid:bb8e1f2c-0001",
		Depth:      1,
	}); err != nil {
		t.Fatal(err)
	}
	b.SetRepo("sid:deadbeef-0002", "/work/novel/.git")
	b.SetState("sid:deadbeef-0002", bus.StateIdle)

	h := s.handler()

	// 1. /api/send supports sid:, title:, repo: direct resolution returning canonical "to".
	for _, tc := range []struct {
		target string
		body   string
		wantTo string
	}{
		{"sid:bb8e1f2c", "by sid", "kindle-marten"},
		{"title:小说审稿", "by title", "kindle-marten"},
		{"repo:novel", "by repo", "kindle-marten"},
	} {
		req := httptest.NewRequest(http.MethodPost, "/api/send", strings.NewReader(`{"to":"`+tc.target+`","body":"`+tc.body+`","kind":"notice"}`))
		req.Header.Set("Content-Type", "application/json")
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, req)
		if rec.Code != http.StatusOK {
			t.Fatalf("POST /api/send %s = %d (%s)", tc.target, rec.Code, rec.Body.String())
		}
		var out struct {
			OK         bool   `json:"ok"`
			To         string `json:"to"`
			RelayedVia string `json:"relayedVia"`
		}
		if err := json.Unmarshal(rec.Body.Bytes(), &out); err != nil {
			t.Fatal(err)
		}
		if !out.OK || out.To != tc.wantTo || out.RelayedVia != "" {
			t.Fatalf("POST /api/send %s = %+v, want to=%s direct", tc.target, out, tc.wantTo)
		}
	}

	// 2. /api/send relays parent/delegate and returns relayedVia / relayedTarget / relayedNativeId.
	relayReq := httptest.NewRequest(http.MethodPost, "/api/send", strings.NewReader(`{"to":"bb8e1f2c/aurora-auditor","body":"audit chapter 92","kind":"request"}`))
	relayReq.Header.Set("Content-Type", "application/json")
	relayRec := httptest.NewRecorder()
	h.ServeHTTP(relayRec, relayReq)
	if relayRec.Code != http.StatusOK {
		t.Fatalf("POST /api/send relay = %d (%s)", relayRec.Code, relayRec.Body.String())
	}
	var relayResp struct {
		OK              bool   `json:"ok"`
		MessageID       string `json:"messageId"`
		To              string `json:"to"`
		Recipients      int    `json:"recipients"`
		RelayedVia      string `json:"relayedVia"`
		RelayedTarget   string `json:"relayedTarget"`
		RelayedNativeID string `json:"relayedNativeId"`
	}
	if err := json.Unmarshal(relayRec.Body.Bytes(), &relayResp); err != nil {
		t.Fatal(err)
	}
	if !relayResp.OK || relayResp.To != "kindle-marten" || relayResp.Recipients != 1 ||
		relayResp.RelayedVia != "kindle-marten" || relayResp.RelayedTarget != "aurora-auditor" || relayResp.RelayedNativeID != "cd3da4e3-1111" {
		t.Fatalf("unexpected relay send response: %+v", relayResp)
	}

	// 3. /api/state serializes native session metadata, delegates, and relayed message fields cleanly.
	stateRec := httptest.NewRecorder()
	h.ServeHTTP(stateRec, httptest.NewRequest(http.MethodGet, "/api/state", nil))
	if stateRec.Code != http.StatusOK {
		t.Fatalf("GET /api/state = %d", stateRec.Code)
	}
	var st stateDTO
	if err := json.Unmarshal(stateRec.Body.Bytes(), &st); err != nil {
		t.Fatal(err)
	}
	var gotCoord, gotChild *bus.Session
	for i := range st.Sessions {
		if st.Sessions[i].Name == "kindle-marten" {
			gotCoord = &st.Sessions[i]
		} else if st.Sessions[i].Name == "live-judge" {
			gotChild = &st.Sessions[i]
		}
	}
	if gotCoord == nil || gotCoord.Title != "小说审稿主会话" || gotCoord.Group != "Novel Swarm" || len(gotCoord.Delegates) != 1 || gotCoord.Delegates[0].Name != "aurora-auditor" {
		t.Fatalf("state coordinator metadata mismatch: %+v", gotCoord)
	}
	if gotChild == nil || gotChild.NativeName != "G2 Blind Judge" || gotChild.ParentID != "sid:bb8e1f2c-0001" || gotChild.Depth != 1 {
		t.Fatalf("state child metadata mismatch: %+v", gotChild)
	}
	var foundRelayMsg bool
	for _, m := range st.Messages {
		if m.ID == relayResp.MessageID && m.RelayTarget == "aurora-auditor" && m.RelayNativeID == "cd3da4e3-1111" {
			foundRelayMsg = true
		}
	}
	if !foundRelayMsg {
		t.Fatalf("relayed message metadata missing from /api/state: %+v", st.Messages)
	}

	// 4. /a2a/{sid8} resolves canonical session and includes title in agent card.
	cardRec := httptest.NewRecorder()
	h.ServeHTTP(cardRec, httptest.NewRequest(http.MethodGet, "/a2a/bb8e1f2c/.well-known/agent-card.json", nil))
	if cardRec.Code != http.StatusOK || !strings.Contains(cardRec.Body.String(), "kindle-marten") || !strings.Contains(cardRec.Body.String(), "小说审稿主会话") {
		t.Fatalf("GET /a2a/bb8e1f2c agent card = %d %s", cardRec.Code, cardRec.Body.String())
	}

	// 5. /api/config GET & POST supports bus.subagent_idle_ttl.
	cfgRec := httptest.NewRecorder()
	h.ServeHTTP(cfgRec, httptest.NewRequest(http.MethodGet, "/api/config", nil))
	if cfgRec.Code != http.StatusOK {
		t.Fatalf("GET /api/config = %d (%s)", cfgRec.Code, cfgRec.Body.String())
	}
	var cfgGet struct {
		OK  bool `json:"ok"`
		Bus struct {
			IdleTTL         int64 `json:"idle_ttl"`
			SubagentIdleTTL int64 `json:"subagent_idle_ttl"`
			BusyTTL         int64 `json:"busy_ttl"`
		} `json:"bus"`
	}
	if err := json.Unmarshal(cfgRec.Body.Bytes(), &cfgGet); err != nil {
		t.Fatal(err)
	}
	if !cfgGet.OK || cfgGet.Bus.SubagentIdleTTL != 1800 {
		t.Fatalf("default GET /api/config bus = %+v, want subagent_idle_ttl=1800", cfgGet.Bus)
	}

	postCfg := httptest.NewRequest(http.MethodPost, "/api/config", strings.NewReader(`{"updates":{"bus.subagent_idle_ttl":600}}`))
	postCfg.Header.Set("Content-Type", "application/json")
	postRec := httptest.NewRecorder()
	h.ServeHTTP(postRec, postCfg)
	if postRec.Code != http.StatusOK {
		t.Fatalf("POST /api/config subagent_idle_ttl = %d (%s)", postRec.Code, postRec.Body.String())
	}
	var cfgPost struct {
		OK              bool `json:"ok"`
		RestartRequired bool `json:"restart_required"`
		Bus             struct {
			SubagentIdleTTL int64 `json:"subagent_idle_ttl"`
		} `json:"bus"`
	}
	if err := json.Unmarshal(postRec.Body.Bytes(), &cfgPost); err != nil {
		t.Fatal(err)
	}
	if !cfgPost.OK || !cfgPost.RestartRequired || cfgPost.Bus.SubagentIdleTTL != 600 {
		t.Fatalf("POST /api/config subagent_idle_ttl response = %+v", cfgPost)
	}
}

func TestIndexIdentityHierarchyRelayAndSubagentTTL(t *testing.T) {
	page := string(indexHTML)
	for _, want := range []string{
		`id="cfgSubagentIdleTTL"`,
		`bus.subagent_idle_ttl`,
		`id="relaybar"`,
		`function renderSessionTree(`,
		`function unregisteredDelegates(`,
		`function parseRelayTarget(`,
		`function delegateRow(`,
		`data-toggle-idle-children`,
		`data-copy-sid`,
		`data-open-session`,
		`r.relayedVia`,
		`m.relayTarget`,
		`搜索名称、标题、sid、repo、子会话`,
	} {
		if !strings.Contains(page, want) {
			t.Errorf("index.html missing expected token %q", want)
		}
	}
	if strings.Contains(page, "radial-gradient(") {
		t.Error("index.html must not contain radial-gradient(")
	}
}

func TestIndexMobilePortraitLayout(t *testing.T) {
	page := string(indexHTML)
	for _, want := range []string{
		`viewport-fit=cover`,
		`interactive-widget=resizes-content`,
		`.shell { grid-template-columns: minmax(0, 1fr); }`,
		`.hidden { display: none !important; }`,
		`id="drawerClose"`,
		`id="sidebarFoot"`,
		`id="identMobile"`,
		`id="stripToggle"`,
		`id="feedSearchToggle"`,
		`class="composer-entry"`,
		`class="strip-summary-bar`,
		`data-toggle-strip`,
		`function isMobileLayout`,
		`function isMobileTouch`,
		`env(safe-area-inset-bottom)`,
	} {
		// Accept arrow function declarations for isMobileLayout / isMobileTouch.
		if strings.HasPrefix(want, "function isMobile") {
			name := strings.TrimPrefix(want, "function ")
			if !strings.Contains(page, "const "+name+" =") && !strings.Contains(page, want) {
				t.Errorf("index.html missing mobile helper %q", name)
			}
			continue
		}
		if !strings.Contains(page, want) {
			t.Errorf("index.html missing expected mobile portrait token %q", want)
		}
	}
}
