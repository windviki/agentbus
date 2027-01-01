package server

import (
	"encoding/json"
	"fmt"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/windviki/agentbus/internal/bus"
	"github.com/windviki/agentbus/internal/client"
	"github.com/windviki/agentbus/internal/localconn"
	"github.com/windviki/agentbus/internal/proto"
	"github.com/windviki/agentbus/internal/sessionmeta"
	"github.com/windviki/agentbus/internal/web"
)

// newTestServer builds the dispatch surface without a socket or state file
// reader; statePath lives in a temp dir so the debounced save is harmless.
func newTestServer(t *testing.T) *Server {
	t.Helper()
	dir := t.TempDir()
	return &Server{
		home:      dir,
		started:   time.Now(),
		statePath: filepath.Join(dir, "state.json"),
		b:         bus.New(bus.DefaultOptions()),
		retryAt:   map[string]nativeRetry{},
	}
}

func TestDispatchCarriesTurnState(t *testing.T) {
	s := newTestServer(t)

	// SessionStart: registered as idle, not "in progress".
	resp, shutdown := s.dispatch(&proto.Request{
		Op: "register", ID: "sid:test", Agent: "dsh", Cwd: "/w", Repo: "/w/.git", State: bus.StateIdle,
	})
	if !resp.Ok || shutdown {
		t.Fatalf("register: ok=%v shutdown=%v err=%s", resp.Ok, shutdown, resp.Error)
	}
	who, _ := s.dispatch(&proto.Request{Op: "who"})
	if len(who.Sessions) != 1 {
		t.Fatalf("want 1 session, got %d", len(who.Sessions))
	}
	if who.Sessions[0].Working || who.Sessions[0].State != bus.StateIdle {
		t.Fatalf("a fresh session must start idle: %+v", who.Sessions[0])
	}

	// A prompt/tool hook piggybacks working on the poll.
	if resp, _ = s.dispatch(&proto.Request{Op: "poll", ID: "sid:test", State: bus.StateWorking}); !resp.Ok {
		t.Fatalf("poll working: %s", resp.Error)
	}
	who, _ = s.dispatch(&proto.Request{Op: "who"})
	if !who.Sessions[0].Working {
		t.Fatal("working state set through poll must be reflected by who")
	}

	// The Stop hook piggybacks idle on its peek.
	ack := false
	if resp, _ = s.dispatch(&proto.Request{Op: "poll", ID: "sid:test", Ack: &ack, State: bus.StateIdle}); !resp.Ok {
		t.Fatalf("poll idle: %s", resp.Error)
	}
	who, _ = s.dispatch(&proto.Request{Op: "who"})
	if who.Sessions[0].Working {
		t.Fatal("idle state set through poll must be reflected by who")
	}

	// A harness without hooks can report explicitly.
	if resp, _ = s.dispatch(&proto.Request{Op: "state", ID: "sid:test", State: bus.StateWorking}); !resp.Ok {
		t.Fatalf("state op: %s", resp.Error)
	}
	who, _ = s.dispatch(&proto.Request{Op: "who"})
	if !who.Sessions[0].Working {
		t.Fatal("state op must mark the session working")
	}

	// Invalid state and unknown session fail loudly.
	if resp, _ = s.dispatch(&proto.Request{Op: "state", ID: "sid:test", State: "busy"}); resp.Ok {
		t.Fatal("invalid state must be rejected")
	}
	if resp, _ = s.dispatch(&proto.Request{Op: "state", ID: "sid:missing", State: bus.StateIdle}); resp.Ok {
		t.Fatal("unknown session must be rejected")
	}
}

func TestVersionAndParseBuildVersion(t *testing.T) {
	if Version != defaultVersion {
		t.Fatalf("Version = %q, want %s", Version, defaultVersion)
	}
	if defaultVersion != "0.4.1" {
		t.Fatalf("defaultVersion = %q, want 0.4.1", defaultVersion)
	}
	cases := map[string]string{
		"v0.4.0":                               "0.4.0",
		"v1.2.3-rc.1":                          "1.2.3-rc.1",
		"0.5.1":                                "0.5.1",
		"(devel)":                              "",
		"":                                     "",
		"v0.0.0-20261212160000-abcdef123456":   "",
		"v0.3.3-0.20261212172109-5d8196013268": "",
		"v0.3.3-0.20261212172109-5d8196013268+dirty": "",
		"v1.2.3-rc.1.0.20261212172109-5d8196013268":  "",
		"v0.4.0+dirty": "",
		"invalid":      "",
	}
	for in, want := range cases {
		if got := parseBuildVersion(in); got != want {
			t.Errorf("parseBuildVersion(%q) = %q, want %q", in, got, want)
		}
	}
}

func TestSendUnknownSessionDoesNotImpersonateUser(t *testing.T) {
	s := newTestServer(t)
	s.dispatch(&proto.Request{Op: "register", ID: "sid:b", Want: "bob", State: bus.StateWorking})

	resp, _ := s.dispatch(&proto.Request{Op: "send", ID: "sid:forgotten", To: "bob", Body: "who am I?"})
	if resp.Ok || !strings.Contains(resp.Error, bus.ErrUnknownSession.Error()) {
		t.Fatalf("expected ErrUnknownSession for unknown ID, got ok=%v err=%q", resp.Ok, resp.Error)
	}
	// Inbox must still be empty.
	polled, _ := s.dispatch(&proto.Request{Op: "poll", ID: "sid:b"})
	if len(polled.Messages) != 0 {
		t.Fatalf("unknown sender message leaked into bob's inbox: %+v", polled.Messages)
	}

	// Human send with empty ID still defaults to "user".
	resp, _ = s.dispatch(&proto.Request{Op: "send", To: "bob", Body: "hello from human"})
	if !resp.Ok {
		t.Fatalf("human send failed: %s", resp.Error)
	}
	polled, _ = s.dispatch(&proto.Request{Op: "poll", ID: "sid:b"})
	if len(polled.Messages) != 1 || polled.Messages[0].From != "user" {
		t.Fatalf("expected human message from user, got %+v", polled.Messages)
	}
}

func TestDispatchScopedBroadcastPruneAndTouch(t *testing.T) {
	s := newTestServer(t)
	s.dispatch(&proto.Request{Op: "register", ID: "sid:a", Want: "alice", Agent: "antigravity", Repo: "/r1/.git", State: bus.StateWorking})
	s.dispatch(&proto.Request{Op: "register", ID: "sid:b", Want: "bob", Agent: "claude-code", Repo: "/r1/.git", State: bus.StateWorking})
	s.dispatch(&proto.Request{Op: "register", ID: "sid:c", Want: "carol", Agent: "kimi", Repo: "/r2/.git", State: bus.StateIdle})

	// Scoped broadcast skips carol (different repo).
	resp, _ := s.dispatch(&proto.Request{Op: "send", ID: "sid:a", To: "all", Body: "r1 heads up", Kind: bus.KindNotice})
	if !resp.Ok || resp.Recipients != 1 || resp.Skipped != 1 {
		t.Fatalf("scoped send: ok=%v recipients=%d skipped=%d err=%s", resp.Ok, resp.Recipients, resp.Skipped, resp.Error)
	}

	// Global broadcast reaches both bob and carol.
	resp, _ = s.dispatch(&proto.Request{Op: "send", ID: "sid:a", To: "all", Body: "r1 heads up", Kind: bus.KindNotice, Global: true})
	if !resp.Ok || resp.Recipients != 2 || resp.Skipped != 0 {
		t.Fatalf("global send: ok=%v recipients=%d skipped=%d err=%s", resp.Ok, resp.Recipients, resp.Skipped, resp.Error)
	}

	// Touch overlap detection via RPC.
	resp, _ = s.dispatch(&proto.Request{Op: "touch", ID: "sid:a", Repo: "/r1/.git", Path: "/r1/server.go"})
	if !resp.Ok || len(resp.Overlaps) != 0 {
		t.Fatalf("first touch: ok=%v overlaps=%+v", resp.Ok, resp.Overlaps)
	}
	resp, _ = s.dispatch(&proto.Request{Op: "touch", ID: "sid:b", Repo: "/r1/.git", Path: "/r1/server.go"})
	if !resp.Ok || len(resp.Overlaps) != 1 || resp.Overlaps[0].Session != "alice" {
		t.Fatalf("second touch overlap: ok=%v overlaps=%+v", resp.Ok, resp.Overlaps)
	}
	if resp, _ = s.dispatch(&proto.Request{Op: "touch", ID: "sid:missing", Path: "/r1/server.go"}); resp.Ok {
		t.Fatal("touch with unknown session must fail")
	}

	// Prune evicts idle carol, keeps working alice and bob.
	resp, _ = s.dispatch(&proto.Request{Op: "prune", MaxIdleSec: 0})
	if !resp.Ok || resp.Pruned != 1 {
		t.Fatalf("prune: ok=%v pruned=%d err=%s", resp.Ok, resp.Pruned, resp.Error)
	}
	who, _ := s.dispatch(&proto.Request{Op: "who"})
	if len(who.Sessions) != 2 {
		t.Fatalf("expected 2 working sessions after prune, got %d", len(who.Sessions))
	}
}

func TestConcurrentSaveNowIntegrity(t *testing.T) {
	s := newTestServer(t)
	s.dispatch(&proto.Request{Op: "register", ID: "sid:a", Want: "alice", State: bus.StateWorking})

	var wg sync.WaitGroup
	for i := 0; i < 20; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			s.saveNow()
		}()
	}
	wg.Wait()

	data, err := os.ReadFile(s.statePath)
	if err != nil {
		t.Fatalf("read state.json: %v", err)
	}
	var st bus.State
	if err := json.Unmarshal(data, &st); err != nil {
		t.Fatalf("corrupted state.json: %v", err)
	}
	if len(st.Sessions) != 1 || st.Sessions[0].Name != "alice" {
		t.Fatalf("unexpected state sessions: %+v", st.Sessions)
	}
}

func TestHandleCancelsLongPollOnDisconnectWithoutLosingMessages(t *testing.T) {
	s := newTestServer(t)
	s.dispatch(&proto.Request{Op: "register", ID: "sid:a", Want: "alice", State: bus.StateWorking})
	s.dispatch(&proto.Request{Op: "register", ID: "sid:b", Want: "bob", State: bus.StateWorking})

	transportHome := t.TempDir()
	ln, err := localconn.Listen(transportHome)
	if err != nil {
		t.Fatal(err)
	}
	defer ln.Close()

	handled := make(chan struct{}, 2)
	go func() {
		for {
			c, err := ln.Accept()
			if err != nil {
				return
			}
			go func(conn net.Conn) {
				s.handle(conn)
				handled <- struct{}{}
			}(c)
		}
	}()

	// Client starts a 5s long-poll, then disconnects after 30ms.
	c, err := localconn.Dial(transportHome, 2*time.Second)
	if err != nil {
		t.Fatal(err)
	}
	ack := true
	if err := json.NewEncoder(c).Encode(proto.Request{Op: "poll", ID: "sid:b", Ack: &ack, WaitMs: 5000}); err != nil {
		t.Fatal(err)
	}
	time.Sleep(30 * time.Millisecond)
	_ = c.Close()

	select {
	case <-handled:
	case <-time.After(1 * time.Second):
		t.Fatal("server handle did not abort promptly after client disconnect")
	}

	// Send a message after disconnect: it must NOT be consumed or lost.
	if resp, _ := s.dispatch(&proto.Request{Op: "send", ID: "sid:a", To: "bob", Body: "still here"}); !resp.Ok {
		t.Fatal(resp.Error)
	}
	polled, _ := s.dispatch(&proto.Request{Op: "poll", ID: "sid:b", Ack: &ack})
	if len(polled.Messages) != 1 || polled.Messages[0].Body != "still here" {
		t.Fatalf("message lost after client disconnect: %+v", polled.Messages)
	}

	// Verify normal delivery over socket commits the claim cleanly.
	if resp, _ := s.dispatch(&proto.Request{Op: "send", ID: "sid:a", To: "bob", Body: "over socket"}); !resp.Ok {
		t.Fatal(resp.Error)
	}
	c2, err := localconn.Dial(transportHome, 2*time.Second)
	if err != nil {
		t.Fatal(err)
	}
	defer c2.Close()
	if err := json.NewEncoder(c2).Encode(proto.Request{Op: "poll", ID: "sid:b", Ack: &ack}); err != nil {
		t.Fatal(err)
	}
	var resp proto.Response
	if err := json.NewDecoder(c2).Decode(&resp); err != nil {
		t.Fatal(err)
	}
	if !resp.Ok || len(resp.Messages) != 1 || resp.Messages[0].Body != "over socket" {
		t.Fatalf("socket poll response = %+v", resp)
	}
	// Close c2 and wait for handle to commit before verifying inbox is empty.
	_ = c2.Close()
	<-handled
	polled, _ = s.dispatch(&proto.Request{Op: "poll", ID: "sid:b", Ack: &ack})
	if len(polled.Messages) != 0 {
		t.Fatalf("delivered message remained in inbox: %+v", polled.Messages)
	}
}

func TestDaemonLockAndRetryEviction(t *testing.T) {
	home := t.TempDir()
	f1, err := acquireDaemonLock(home)
	if err != nil {
		t.Fatalf("first lock failed: %v", err)
	}
	if f2, err := acquireDaemonLock(home); err == nil {
		if f2 != nil {
			_ = f2.Close()
		}
		t.Fatal("second concurrent daemon lock should fail")
	}
	_ = f1.Close()
	f3, err := acquireDaemonLock(home)
	if err != nil {
		t.Fatalf("lock after close failed: %v", err)
	}
	_ = f3.Close()

	// Retry map evicts departed sessions.
	s := newTestServer(t)
	s.dispatch(&proto.Request{Op: "register", ID: "sid:a", Want: "alice"})
	s.setNativeRetry("sid:a", os.ErrNotExist)
	s.setNativeRetry("sid:gone", os.ErrNotExist)
	s.pruneRetryAt()
	s.retryMu.Lock()
	_, hasA := s.retryAt["sid:a"]
	_, hasGone := s.retryAt["sid:gone"]
	s.retryMu.Unlock()
	if !hasA || hasGone {
		t.Fatalf("pruneRetryAt: hasA=%v hasGone=%v", hasA, hasGone)
	}
}

func TestServerRunShutdownReleasesWebListener(t *testing.T) {
	// Pick an ephemeral free port for the web listener.
	probeLn, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	port := probeLn.Addr().(*net.TCPAddr).Port
	_ = probeLn.Close()

	t.Setenv("AGENTBUS_WEB", "1")
	t.Setenv("AGENTBUS_WEB_PORT", fmt.Sprintf("%d", port))

	home := t.TempDir()
	errCh := make(chan error, 1)
	go func() {
		errCh <- Run(home)
	}()

	deadline := time.Now().Add(3 * time.Second)
	for !client.Alive(home) && time.Now().Before(deadline) {
		time.Sleep(20 * time.Millisecond)
	}
	if !client.Alive(home) {
		t.Fatal("server did not start listening")
	}
	if !web.ServeHTTPCheck() {
		t.Fatalf("web listener not reachable on port %d", port)
	}

	resp, err := client.Call(home, false, proto.Request{Op: "shutdown"})
	if err != nil || !resp.Ok {
		t.Fatalf("shutdown RPC failed: resp=%+v err=%v", resp, err)
	}

	select {
	case err := <-errCh:
		if err != nil {
			t.Fatalf("Run returned error on shutdown: %v", err)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("Run did not exit after shutdown")
	}

	// Port must be released immediately after Run returns.
	rebind, err := net.Listen("tcp", fmt.Sprintf("127.0.0.1:%d", port))
	if err != nil {
		t.Fatalf("web port %d was not released after shutdown: %v", port, err)
	}
	_ = rebind.Close()
}

func freeLocalPort(t *testing.T) int {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	port := ln.Addr().(*net.TCPAddr).Port
	_ = ln.Close()
	return port
}

func startServerForTest(t *testing.T, home string, opt RunOptions) {
	t.Helper()
	errCh := make(chan error, 1)
	go func() {
		errCh <- RunWithOptions(home, opt)
	}()
	deadline := time.Now().Add(3 * time.Second)
	for !client.Alive(home) && time.Now().Before(deadline) {
		time.Sleep(20 * time.Millisecond)
	}
	if !client.Alive(home) {
		select {
		case err := <-errCh:
			t.Fatalf("server exited early: %v", err)
		default:
			t.Fatal("server did not start listening")
		}
	}
	t.Cleanup(func() {
		_, _ = client.Call(home, false, proto.Request{Op: "shutdown"})
		select {
		case err := <-errCh:
			if err != nil {
				t.Errorf("server shutdown error: %v", err)
			}
		case <-time.After(3 * time.Second):
			t.Error("server did not exit after shutdown")
		}
	})
}

func TestServerConfigDisablesWebHost(t *testing.T) {
	for _, k := range []string{"AGENTBUS_CONFIG", "AGENTBUS_WEB", "AGENTBUS_WEB_UI", "AGENTBUS_WEB_HOST", "AGENTBUS_WEB_PORT", "AGENTBUS_WEB_TOKEN"} {
		t.Setenv(k, "")
	}
	home := t.TempDir()
	if err := os.WriteFile(filepath.Join(home, "config.toml"), []byte("[web]\nenabled = false\n"), 0o600); err != nil {
		t.Fatal(err)
	}

	startServerForTest(t, home, RunOptions{})

	st, err := client.Call(home, false, proto.Request{Op: "status"})
	if err != nil || !st.Ok {
		t.Fatalf("status RPC failed: st=%+v err=%v", st, err)
	}
	if st.WebAddr != "" {
		t.Fatalf("WebAddr = %q, want empty when [web] enabled = false", st.WebAddr)
	}
}

func TestServerConfigDisablesWebUIOnly(t *testing.T) {
	for _, k := range []string{"AGENTBUS_CONFIG", "AGENTBUS_WEB", "AGENTBUS_WEB_UI", "AGENTBUS_WEB_HOST", "AGENTBUS_WEB_PORT", "AGENTBUS_WEB_TOKEN"} {
		t.Setenv(k, "")
	}
	port := freeLocalPort(t)
	home := t.TempDir()
	cfgText := fmt.Sprintf("[web]\nenabled = true\nui = false\nhost = \"127.0.0.1\"\nport = %d\n", port)
	if err := os.WriteFile(filepath.Join(home, "config.toml"), []byte(cfgText), 0o600); err != nil {
		t.Fatal(err)
	}

	startServerForTest(t, home, RunOptions{})

	st, err := client.Call(home, false, proto.Request{Op: "status"})
	if err != nil || !st.Ok {
		t.Fatalf("status RPC failed: st=%+v err=%v", st, err)
	}
	wantAddr := fmt.Sprintf("127.0.0.1:%d", port)
	if st.WebAddr != wantAddr || !st.WebUIDisabled {
		t.Fatalf("status = (WebAddr=%q, WebUIDisabled=%v), want (%q, true)", st.WebAddr, st.WebUIDisabled, wantAddr)
	}

	respRoot, err := http.Get("http://" + wantAddr + "/")
	if err != nil {
		t.Fatal(err)
	}
	respRoot.Body.Close()
	if respRoot.StatusCode != http.StatusNotFound {
		t.Fatalf("GET / = %d, want 404 when [web] ui = false", respRoot.StatusCode)
	}

	respAPI, err := http.Get("http://" + wantAddr + "/api/state")
	if err != nil {
		t.Fatal(err)
	}
	respAPI.Body.Close()
	if respAPI.StatusCode != http.StatusOK {
		t.Fatalf("GET /api/state = %d, want 200 when [web] ui = false", respAPI.StatusCode)
	}
}

func TestServerRunOptionsOverrideConfig(t *testing.T) {
	for _, k := range []string{"AGENTBUS_CONFIG", "AGENTBUS_WEB", "AGENTBUS_WEB_UI", "AGENTBUS_WEB_HOST", "AGENTBUS_WEB_PORT", "AGENTBUS_WEB_TOKEN"} {
		t.Setenv(k, "")
	}
	port := freeLocalPort(t)
	home := t.TempDir()
	if err := os.WriteFile(filepath.Join(home, "config.toml"), []byte("[web]\nenabled = false\n"), 0o600); err != nil {
		t.Fatal(err)
	}

	enable := true
	startServerForTest(t, home, RunOptions{WebEnabled: &enable, WebPort: port})

	st, err := client.Call(home, false, proto.Request{Op: "status"})
	if err != nil || !st.Ok {
		t.Fatalf("status RPC failed: st=%+v err=%v", st, err)
	}
	wantAddr := fmt.Sprintf("127.0.0.1:%d", port)
	if st.WebAddr != wantAddr || st.WebUIDisabled {
		t.Fatalf("CLI override failed: WebAddr=%q WebUIDisabled=%v, want %q false", st.WebAddr, st.WebUIDisabled, wantAddr)
	}
}

func TestDispatchMetaNamingRelayAndStateRoundTrip(t *testing.T) {
	s := newTestServer(t)

	// Register two coordinators with delegates + UTF-8 titles.
	r1, _ := s.dispatch(&proto.Request{
		Op: "register", ID: "sid:bb8e1f2c-0001", Want: "swift-otter", Agent: "antigravity",
		Cwd: "/work/novel", Repo: "/work/novel/.git", State: bus.StateWorking,
		Title: "小说审稿主会话", Group: "Novel Swarm",
		Delegates: []proto.Delegate{
			{Name: "aurora-auditor", NativeID: "cd3da4e3-1111", Role: "worker", State: "RUNNING"},
		},
		HasDelegates: true,
	})
	if !r1.Ok || r1.Name != "swift-otter" {
		t.Fatalf("coord1 register: %+v", r1)
	}

	// Register two subagents wanting "monitor" under different parents -> parent-aware disambiguation.
	sub1, _ := s.dispatch(&proto.Request{
		Op: "register", ID: "sid:11110001", Want: "monitor", Agent: "antigravity",
		ParentID: "sid:bb8e1f2c-0001", Depth: 1, NativeName: "monitor", State: bus.StateWorking,
	})
	if !sub1.Ok || sub1.Name != "monitor" {
		t.Fatalf("sub1 register: %+v", sub1)
	}
	sub2, _ := s.dispatch(&proto.Request{
		Op: "register", ID: "sid:22220002", Want: "monitor", Agent: "antigravity",
		ParentID: "sid:aa22cc33-0002", Depth: 1, NativeName: "monitor", State: bus.StateWorking,
	})
	if !sub2.Ok || sub2.Name != "monitor-aa22" || sub2.RenamedFrom != "monitor" {
		t.Fatalf("sub2 parent disambiguation: %+v", sub2)
	}

	// Poll updates metadata (Title + Delegates) without mutating Name.
	ack := false
	pr, _ := s.dispatch(&proto.Request{
		Op: "poll", ID: "sid:bb8e1f2c-0001", Ack: &ack,
		Title: "小说审稿 v2",
		Delegates: []proto.Delegate{
			{Name: "aurora-auditor", NativeID: "cd3da4e3-1111", Role: "worker", State: "RUNNING"},
			{Name: "patcher", NativeID: "99887766-2222", Role: "worker", State: "WAITING"},
		},
		HasDelegates: true,
	})
	if !pr.Ok || pr.Name != "swift-otter" {
		t.Fatalf("poll meta update: %+v", pr)
	}

	// Send via coordinator relay returns RelayedVia / RelayedTarget / RelayedNativeID.
	sr, _ := s.dispatch(&proto.Request{
		Op: "send", ID: "sid:11110001", To: "aurora-auditor", Body: "check intro", Kind: bus.KindRequest,
	})
	if !sr.Ok || sr.Peer != "swift-otter" || sr.RelayedVia != "swift-otter" ||
		sr.RelayedTarget != "aurora-auditor" || sr.RelayedNativeID != "cd3da4e3-1111" {
		t.Fatalf("relayed send response mismatch: %+v", sr)
	}

	// Snapshot + Restore preserves all new Session and Msg fields cleanly.
	s.saveNow()
	s2 := &Server{
		home:      s.home,
		started:   time.Now(),
		statePath: s.statePath,
		b:         bus.New(bus.DefaultOptions()),
		retryAt:   map[string]nativeRetry{},
	}
	s2.loadState()

	who, _ := s2.dispatch(&proto.Request{Op: "who"})
	var foundCoord bool
	for _, sess := range who.Sessions {
		if sess.ID == "sid:bb8e1f2c-0001" {
			foundCoord = true
			if sess.Title != "小说审稿 v2" || sess.Group != "Novel Swarm" || len(sess.Delegates) != 2 {
				t.Fatalf("restored coord metadata mismatch: %+v", sess)
			}
		}
	}
	if !foundCoord {
		t.Fatal("coordinator missing after state restore")
	}
	polled, _ := s2.dispatch(&proto.Request{Op: "poll", ID: "sid:bb8e1f2c-0001"})
	if !polled.Ok || len(polled.Messages) != 1 ||
		polled.Messages[0].RelayTarget != "aurora-auditor" ||
		polled.Messages[0].RelayNativeID != "cd3da4e3-1111" ||
		!strings.HasPrefix(polled.Messages[0].Body, "[relay → @aurora-auditor (cd3da4e3)] ") {
		t.Fatalf("restored relayed inbox msg mismatch: %+v", polled.Messages)
	}

	// Poll with HasDelegates=true and empty Delegates clears killed workers.
	pr2, _ := s2.dispatch(&proto.Request{
		Op: "poll", ID: "sid:bb8e1f2c-0001", Ack: &ack, HasDelegates: true, Delegates: nil,
	})
	if !pr2.Ok {
		t.Fatalf("poll clear delegates: %+v", pr2)
	}
	if sr2, _ := s2.dispatch(&proto.Request{Op: "send", ID: "sid:11110001", To: "aurora-auditor", Body: "gone?"}); sr2.Ok {
		t.Fatalf("cleared delegate should no longer be addressable: %+v", sr2)
	}

	// Backward compatibility: loading legacy v0.4 state.json without new fields works cleanly.
	legacyState := `{"version":2,"seq":1,"sessions":[{"id":"sid:old","name":"legacy-peer","agent":"claude-code","created_at":1,"last_seen":9999999999}],"inboxes":{},"tomb":{}}`
	legacyPath := filepath.Join(t.TempDir(), "state.json")
	if err := os.WriteFile(legacyPath, []byte(legacyState), 0o600); err != nil {
		t.Fatal(err)
	}
	sLegacy := &Server{
		home:      filepath.Dir(legacyPath),
		started:   time.Now(),
		statePath: legacyPath,
		b:         bus.New(bus.DefaultOptions()),
		retryAt:   map[string]nativeRetry{},
	}
	sLegacy.loadState()
	whoLegacy, _ := sLegacy.dispatch(&proto.Request{Op: "who"})
	if len(whoLegacy.Sessions) != 1 || whoLegacy.Sessions[0].Name != "legacy-peer" {
		t.Fatalf("legacy state restore mismatch: %+v", whoLegacy.Sessions)
	}
}

func TestServerBackfillMetaStartupAndPeriodic(t *testing.T) {
	s := newTestServer(t)

	// Simulate restored legacy sessions without Title / ParentID / Delegates.
	s.b.Register("sid:bb8e1f2c-0001", "kindle-marten", "antigravity", "/work/vbookmarkspro", "main", 0, "")
	s.b.Register("sid:1111aaaa-0002", "swift-otter", "antigravity", "/work/vbookmarkspro", "main", 0, "")
	s.b.Register("sid:2222bbbb-0003", "amber-falcon", "claude-code", "/work/agentbus", "main", 0, "")
	s.b.Register("pid:9999:start", "pid-only", "antigravity", "/work", "", 0, "")

	swarmWorkers := []sessionmeta.Delegate{
		{Name: "aurora-auditor", NativeID: "cd3da4e3-9999", Role: "worker", State: "RUNNING"},
	}
	var sawDisableHTTP bool
	var sawLeakedRootEnv bool
	t.Setenv("ANTIGRAVITY_ROOT_CONVERSATION_ID", "should-not-leak")

	s.metaResolver = func(in sessionmeta.Input) sessionmeta.Info {
		if in.DisableHTTP {
			sawDisableHTTP = true
		}
		if in.Env != nil && in.Env("ANTIGRAVITY_ROOT_CONVERSATION_ID") != "" {
			sawLeakedRootEnv = true
		}
		switch in.SessionID {
		case "sid:bb8e1f2c-0001":
			return sessionmeta.Info{
				Want:         "ignored-name-must-not-change",
				Title:        "Aurora Theme And Read Later Feedback",
				Group:        "Aurora Swarm",
				Delegates:    swarmWorkers,
				HasDelegates: true,
			}
		case "sid:1111aaaa-0002":
			return sessionmeta.Info{
				Want:       "judge",
				NativeName: "G2 Blind Judge",
				ParentID:   "sid:bb8e1f2c-0001",
				RootID:     "sid:bb8e1f2c-0001",
				Depth:      1,
			}
		case "sid:2222bbbb-0003":
			return sessionmeta.Info{
				Title: "Claude Refactor",
			}
		default:
			return sessionmeta.Info{}
		}
	}

	// Startup backfill populates missing metadata & delegates without mutating session names.
	updated := s.backfillMeta(nil, false)
	if updated != 3 {
		t.Fatalf("startup backfill updated = %d, want 3", updated)
	}
	if !sawDisableHTTP {
		t.Fatal("backfillMeta must set DisableHTTP: true")
	}
	if sawLeakedRootEnv {
		t.Fatal("daemonMetaEnv leaked ANTIGRAVITY_ROOT_CONVERSATION_ID")
	}

	byID := map[string]bus.Session{}
	for _, sess := range s.b.Who() {
		byID[sess.ID] = sess
	}
	coord := byID["sid:bb8e1f2c-0001"]
	if coord.Name != "kindle-marten" || coord.Title != "Aurora Theme And Read Later Feedback" ||
		coord.Group != "Aurora Swarm" || len(coord.Delegates) != 1 || coord.Delegates[0].Name != "aurora-auditor" {
		t.Fatalf("coord after startup backfill: %+v", coord)
	}
	sub := byID["sid:1111aaaa-0002"]
	if sub.Name != "swift-otter" || sub.NativeName != "G2 Blind Judge" || sub.ParentID != "sid:bb8e1f2c-0001" || sub.Depth != 1 {
		t.Fatalf("subagent after startup backfill: %+v", sub)
	}
	claude := byID["sid:2222bbbb-0003"]
	if claude.Name != "amber-falcon" || claude.Title != "Claude Refactor" {
		t.Fatalf("claude after startup backfill: %+v", claude)
	}

	// Coordinator relay works immediately after startup backfill.
	sr, _ := s.dispatch(&proto.Request{Op: "send", To: "bb8e1f2c/aurora-auditor", Body: "backfilled relay"})
	if !sr.Ok || sr.RelayedVia != "kindle-marten" || sr.RelayedTarget != "aurora-auditor" {
		t.Fatalf("relay after startup backfill failed: %+v", sr)
	}

	// Periodic tick with no changes is a no-op (updated == 0).
	if n := s.backfillMeta(nil, true); n != 0 {
		t.Fatalf("unchanged periodic backfill updated = %d, want 0", n)
	}

	// When swarm workers are killed, periodic tick clears them cleanly.
	swarmWorkers = nil
	if n := s.backfillMeta(nil, true); n != 1 {
		t.Fatalf("periodic backfill after worker kill updated = %d, want 1", n)
	}
	for _, sess := range s.b.Who() {
		if sess.ID == "sid:bb8e1f2c-0001" && len(sess.Delegates) != 0 {
			t.Fatalf("killed delegates were not cleared: %+v", sess.Delegates)
		}
	}

	// Closed stopCh aborts backfill immediately.
	closedCh := make(chan struct{})
	close(closedCh)
	swarmWorkers = []sessionmeta.Delegate{{Name: "new-worker", NativeID: "eeee1111"}}
	if n := s.backfillMeta(closedCh, true); n != 0 {
		t.Fatalf("backfill on closed stopCh updated = %d, want 0", n)
	}
}
