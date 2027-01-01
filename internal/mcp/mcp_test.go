package mcp

import (
	"bufio"
	"bytes"
	"encoding/json"
	"fmt"
	"net"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/windviki/agentbus/internal/bus"
	"github.com/windviki/agentbus/internal/localconn"
	"github.com/windviki/agentbus/internal/procinfo"
	"github.com/windviki/agentbus/internal/proto"
)

func envLookup(m map[string]string) func(string) string {
	return func(k string) string { return m[k] }
}

func TestResolveIdentityPrecedence(t *testing.T) {
	noProc := func() procinfo.Agent { return procinfo.Agent{} }
	agyMislabeledProc := func() procinfo.Agent { return procinfo.Agent{Pid: 4242, Start: "999", Label: "dsh"} }
	pidFn := func() int { return 7777 }

	cases := []struct {
		name      string
		env       map[string]string
		detect    func() procinfo.Agent
		wantKey   string
		wantLabel string
		wantPid   int
	}{
		{
			name: "AGENTBUS_SESSION_ID wins over everything and avoids double sid prefix",
			env: map[string]string{
				"AGENTBUS_SESSION_ID":         "sid:explicit-1",
				"ANTIGRAVITY_AGENT":           "1",
				"ANTIGRAVITY_CONVERSATION_ID": "agy-1",
				"CLAUDE_CODE_SESSION_ID":      "cc-1",
			},
			detect:    noProc,
			wantKey:   "sid:explicit-1",
			wantLabel: "mcp",
			wantPid:   0,
		},
		{
			name: "Antigravity with ANTIGRAVITY_AGENT=1 beats inherited CLAUDE_* and mislabeled procinfo",
			env: map[string]string{
				"ANTIGRAVITY_AGENT":           "1",
				"ANTIGRAVITY_CONVERSATION_ID": "conv-abc",
				"CLAUDE_CODE_SESSION_ID":      "stale-cc",
				"CLAUDE_SESSION_ID":           "stale-claude",
			},
			detect:    agyMislabeledProc,
			wantKey:   "sid:conv-abc",
			wantLabel: "antigravity",
			wantPid:   4242,
		},
		{
			name: "Antigravity with ANTIGRAVITY_LS_ADDRESS beats inherited CLAUDE_SESSION_ID",
			env: map[string]string{
				"ANTIGRAVITY_LS_ADDRESS":      "127.0.0.1:41234",
				"ANTIGRAVITY_CONVERSATION_ID": "conv-ls",
				"CLAUDE_SESSION_ID":           "stale-claude",
			},
			detect:    noProc,
			wantKey:   "sid:conv-ls",
			wantLabel: "antigravity",
			wantPid:   0,
		},
		{
			name: "Inactive ANTIGRAVITY_CONVERSATION_ID yields to CLAUDE_CODE_SESSION_ID",
			env: map[string]string{
				"ANTIGRAVITY_CONVERSATION_ID": "stale-agy",
				"CLAUDE_CODE_SESSION_ID":      "cc-active",
				"CLAUDE_SESSION_ID":           "claude-older",
			},
			detect:    noProc,
			wantKey:   "sid:cc-active",
			wantLabel: "claude-code",
			wantPid:   0,
		},
		{
			name: "CLAUDE_SESSION_ID beats ZCODE_SESSION_ID and KIMI_SESSION_ID",
			env: map[string]string{
				"CLAUDE_SESSION_ID": "claude-1",
				"ZCODE_SESSION_ID":  "zcode-1",
				"KIMI_SESSION_ID":   "kimi-1",
			},
			detect:    noProc,
			wantKey:   "sid:claude-1",
			wantLabel: "claude-code",
			wantPid:   0,
		},
		{
			name: "ZCODE_SESSION_ID beats KIMI_SESSION_ID",
			env: map[string]string{
				"ZCODE_SESSION_ID": "zcode-1",
				"KIMI_SESSION_ID":  "kimi-1",
			},
			detect:    noProc,
			wantKey:   "sid:zcode-1",
			wantLabel: "zcode",
			wantPid:   0,
		},
		{
			name: "KIMI_SESSION_ID resolves kimi",
			env: map[string]string{
				"KIMI_SESSION_ID": "kimi-1",
			},
			detect:    noProc,
			wantKey:   "sid:kimi-1",
			wantLabel: "kimi",
			wantPid:   0,
		},
		{
			name:      "procinfo fallback when no env vars set",
			env:       map[string]string{},
			detect:    func() procinfo.Agent { return procinfo.Agent{Pid: 1234, Start: "5678", Label: "codex"} },
			wantKey:   "pid:1234:5678",
			wantLabel: "codex",
			wantPid:   1234,
		},
		{
			name:      "non-Linux/standalone fallback uses sid:mcp-<pid> with Pid=0",
			env:       map[string]string{},
			detect:    noProc,
			wantKey:   "sid:mcp-7777",
			wantLabel: "mcp",
			wantPid:   0,
		},
		{
			name: "AGENTBUS_AGENT overrides detected label",
			env: map[string]string{
				"AGENTBUS_AGENT": "custom-harness",
			},
			detect:    noProc,
			wantKey:   "sid:mcp-7777",
			wantLabel: "custom-harness",
			wantPid:   0,
		},
		{
			name: "Detected harness variable beats inherited foreign variable",
			env: map[string]string{
				"ZCODE_SESSION_ID": "stale-zcode",
				"KIMI_SESSION_ID":  "live-kimi",
			},
			detect:    func() procinfo.Agent { return procinfo.Agent{Pid: 88, Start: "880", Label: "kimi"} },
			wantKey:   "sid:live-kimi",
			wantLabel: "kimi",
			wantPid:   88,
		},
		{
			name: "ZCode detected harness keeps zcode label when CLAUDE_CODE_SESSION_ID is also set",
			env: map[string]string{
				"CLAUDE_CODE_SESSION_ID": "same-1",
				"ZCODE_SESSION_ID":       "same-1",
			},
			detect:    func() procinfo.Agent { return procinfo.Agent{Pid: 99, Start: "990", Label: "zcode"} },
			wantKey:   "sid:same-1",
			wantLabel: "zcode",
			wantPid:   99,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got := resolveIdentity(envLookup(tc.env), tc.detect, pidFn)
			if got.key != tc.wantKey || got.label != tc.wantLabel || got.pid != tc.wantPid {
				t.Fatalf("resolveIdentity = %+v, want key=%q label=%q pid=%d", got, tc.wantKey, tc.wantLabel, tc.wantPid)
			}
		})
	}
}

func startTestBusServer(t *testing.T) (home string, b *bus.Bus) {
	t.Helper()
	home = t.TempDir()
	b = bus.New(bus.Options{
		Now:      time.Now,
		PidAlive: func(int, string) bool { return true },
	})
	ln, err := localconn.Listen(home)
	if err != nil {
		t.Fatalf("listen unix: %v", err)
	}
	t.Cleanup(func() {
		_ = ln.Close()
		_ = localconn.Cleanup(home)
	})

	go func() {
		for {
			conn, err := ln.Accept()
			if err != nil {
				return
			}
			go handleTestConn(conn, b)
		}
	}()
	return home, b
}

func handleTestConn(conn net.Conn, b *bus.Bus) {
	defer conn.Close()
	sc := bufio.NewScanner(conn)
	sc.Buffer(make([]byte, 0, 64*1024), 256*1024)
	for sc.Scan() {
		line := strings.TrimSpace(sc.Text())
		if line == "" {
			continue
		}
		var req proto.Request
		if err := json.Unmarshal([]byte(line), &req); err != nil {
			writeTestResp(conn, proto.Response{Error: err.Error()})
			continue
		}
		writeTestResp(conn, dispatchTestBus(b, &req))
	}
}

func writeTestResp(conn net.Conn, resp proto.Response) {
	data, _ := json.Marshal(resp)
	_, _ = conn.Write(append(data, '\n'))
}

func dispatchTestBus(b *bus.Bus, r *proto.Request) proto.Response {
	resp := proto.Response{Ok: true}
	switch r.Op {
	case "ping":
		resp.Version = "test"
	case "register":
		sess, renamed, err := b.RegisterWithMeta(r.ID, r.Want, r.Agent, r.Cwd, r.Branch, r.Pid, r.PidStart, r.SessionMeta())
		if err != nil {
			return proto.Response{Error: err.Error()}
		}
		b.SetRepo(r.ID, r.Repo)
		if r.State != "" {
			if _, err := b.SetState(r.ID, r.State); err != nil {
				return proto.Response{Error: err.Error()}
			}
		}
		resp.Name, resp.RenamedFrom, resp.Agent = sess.Name, renamed, sess.Agent
	case "announce":
		sess, err := b.Announce(r.ID, r.Status)
		if err != nil {
			return proto.Response{Error: err.Error()}
		}
		resp.Name = sess.Name
	case "state":
		sess, err := b.SetState(r.ID, r.State)
		if err != nil {
			return proto.Response{Error: err.Error()}
		}
		resp.Name = sess.Name
	case "who":
		resp.Sessions = b.Who()
	case "send":
		from := r.From
		if r.ID != "" {
			if name, ok := b.NameOf(r.ID); ok {
				from = name
			}
		}
		if from == "" {
			from = "user"
		}
		sr, err := b.SendWithOptions(from, r.To, r.Body, r.Kind, r.ReplyTo, bus.SendOptions{
			Repo:        r.Repo,
			Global:      r.Global,
			WorkingOnly: r.WorkingOnly,
		})
		if err != nil {
			return proto.Response{Error: err.Error()}
		}
		resp.MsgID, resp.Recipients, resp.Skipped, resp.Dup = sr.Msg.ID, sr.Recipients, sr.Skipped, sr.Dup
		resp.WorkingRecipients, resp.IdleRecipients = sr.WorkingRecipients, sr.IdleRecipients
		if sr.Msg.To != "" && sr.Msg.To != "all" {
			resp.Peer = sr.Msg.To
		}
		if sr.Resolved != nil && sr.Resolved.Relayed {
			resp.RelayedVia = sr.Resolved.Session.Name
			resp.RelayedTarget = sr.Resolved.RelayTarget
			resp.RelayedNativeID = sr.Resolved.RelayNativeID
		}
		if sr.Target != nil && sr.Target.State == bus.StateIdle && sr.Target.Delivery == nil {
			resp.DeliveryWarning = fmt.Sprintf("'%s' is idle (%s, no native wake)", sr.Target.Name, sr.Target.Agent)
		}
	case "ask":
		name, ok := b.NameOf(r.ID)
		if !ok {
			return proto.Response{Error: "unknown session"}
		}
		askKind := r.Kind
		if askKind == "" {
			askKind = bus.KindRequest
		}
		sr, err := b.SendWithOptions(name, r.To, r.Body, askKind, "", bus.SendOptions{})
		if err != nil {
			return proto.Response{Error: err.Error()}
		}
		resp.MsgID, resp.Dup = sr.Msg.ID, sr.Dup
		if sr.Msg.To != "" && sr.Msg.To != "all" {
			resp.Peer = sr.Msg.To
		}
		if sr.Resolved != nil && sr.Resolved.Relayed {
			resp.RelayedVia = sr.Resolved.Session.Name
			resp.RelayedTarget = sr.Resolved.RelayTarget
			resp.RelayedNativeID = sr.Resolved.RelayNativeID
		}
		if sr.Target != nil && sr.Target.State == bus.StateIdle && sr.Target.Delivery == nil {
			resp.DeliveryWarning = fmt.Sprintf("'%s' is idle (%s, no native wake)", sr.Target.Name, sr.Target.Agent)
		}
		if r.WaitMs > 0 {
			reply, got, gone, _ := b.TakeReplyOrGone(nil, r.ID, sr.Msg.To, sr.Msg.ID, sr.Msg.Ts, time.Duration(r.WaitMs)*time.Millisecond)
			if got {
				resp.Messages = []bus.Msg{reply}
			} else if gone {
				resp.TargetGone = true
			}
		}
	case "reply":
		name, ok := b.NameOf(r.ID)
		if !ok {
			return proto.Response{Error: "unknown session"}
		}
		last, ok := b.LastPeer(r.ID, r.To)
		if !ok {
			return proto.Response{Error: "no recent peer message to reply to"}
		}
		m, _, _, err := b.Send(name, last.From, r.Body, bus.KindReply, last.ID)
		if err != nil {
			return proto.Response{Error: err.Error()}
		}
		resp.MsgID, resp.Peer = m.ID, last.From
	case "poll":
		ack := true
		if r.Ack != nil {
			ack = *r.Ack
		}
		msgs, name, err := b.PollWithOptions(r.ID, bus.PollOptions{Ack: ack, Wait: time.Duration(r.WaitMs) * time.Millisecond})
		if err != nil {
			return proto.Response{Error: err.Error()}
		}
		resp.Messages, resp.Name = msgs, name
	case "receipt":
		resp.Receipts = b.Receipts(r.MsgID)
	case "mine":
		mine, name, err := b.Mine(r.ID)
		if err != nil {
			return proto.Response{Error: err.Error()}
		}
		resp.Mine, resp.Name = mine, name
	case "log":
		resp.Recent = b.Log(r.N)
	case "leave":
		if !b.Leave(r.ID) {
			return proto.Response{Error: "unknown session"}
		}
	default:
		return proto.Response{Error: "unknown op " + r.Op}
	}
	return resp
}

type rpcResponse struct {
	JSONRPC string          `json:"jsonrpc"`
	ID      json.RawMessage `json:"id"`
	Result  json.RawMessage `json:"result"`
	Error   *struct {
		Code    int    `json:"code"`
		Message string `json:"message"`
	} `json:"error"`
}

func runRPC(t *testing.T, r *runner, reqs ...string) []rpcResponse {
	t.Helper()
	var in bytes.Buffer
	for _, line := range reqs {
		in.WriteString(line)
		in.WriteByte('\n')
	}
	var out bytes.Buffer
	if err := r.run(&in, &out); err != nil {
		t.Fatalf("runner.run error: %v", err)
	}
	var resps []rpcResponse
	sc := bufio.NewScanner(&out)
	for sc.Scan() {
		line := strings.TrimSpace(sc.Text())
		if line == "" {
			continue
		}
		var rr rpcResponse
		if err := json.Unmarshal([]byte(line), &rr); err != nil {
			t.Fatalf("unmarshal response %q: %v", line, err)
		}
		resps = append(resps, rr)
	}
	return resps
}

func toolCallJSON(id int, name string, args map[string]any) string {
	b, _ := json.Marshal(map[string]any{
		"jsonrpc": "2.0",
		"id":      id,
		"method":  "tools/call",
		"params": map[string]any{
			"name":      name,
			"arguments": args,
		},
	})
	return string(b)
}

func decodeToolResult(t *testing.T, rr rpcResponse) (text string, isErr bool) {
	t.Helper()
	if rr.Error != nil {
		t.Fatalf("unexpected JSON-RPC error: %+v", rr.Error)
	}
	var res struct {
		Content []struct {
			Type string `json:"type"`
			Text string `json:"text"`
		} `json:"content"`
		IsError bool `json:"isError"`
	}
	if err := json.Unmarshal(rr.Result, &res); err != nil {
		t.Fatalf("unmarshal tool result: %v", err)
	}
	if len(res.Content) == 0 {
		t.Fatalf("empty tool content: %s", string(rr.Result))
	}
	return res.Content[0].Text, res.IsError
}

func TestToolsListAndJSONRPC(t *testing.T) {
	r := newRunner(t.TempDir())
	resps := runRPC(t, r,
		`{"jsonrpc":"2.0","id":1,"method":"initialize","params":{"protocolVersion":"2025-06-18"}}`,
		`{"jsonrpc":"2.0","method":"notifications/initialized"}`,
		`{"jsonrpc":"2.0","id":2,"method":"ping"}`,
		`{"jsonrpc":"2.0","id":3,"method":"tools/list"}`,
		`{"jsonrpc":"2.0","id":4,"method":"nonexistent/method"}`,
	)
	if len(resps) != 4 {
		t.Fatalf("got %d responses, want 4 (notification must not emit response)", len(resps))
	}
	if resps[3].Error == nil || resps[3].Error.Code != -32601 {
		t.Fatalf("unknown method error = %+v, want -32601", resps[3].Error)
	}

	var list struct {
		Tools []toolDef `json:"tools"`
	}
	if err := json.Unmarshal(resps[2].Result, &list); err != nil {
		t.Fatalf("unmarshal tools/list: %v", err)
	}
	byName := map[string]toolDef{}
	for _, td := range list.Tools {
		byName[td.Name] = td
	}
	wantTools := []string{
		"agentbus_who", "agentbus_peers", "agentbus_announce",
		"agentbus_send", "agentbus_ask", "agentbus_reply",
		"agentbus_inbox", "agentbus_receipt", "agentbus_state",
	}
	for _, name := range wantTools {
		if _, ok := byName[name]; !ok {
			t.Errorf("tools/list missing %q", name)
		}
	}
	sendProps, _ := byName["agentbus_send"].InputSchema["properties"].(map[string]any)
	if _, ok := sendProps["reply_to"]; !ok {
		t.Errorf("agentbus_send schema missing reply_to property: %+v", sendProps)
	}
	if _, ok := sendProps["global"]; !ok {
		t.Errorf("agentbus_send schema missing global property: %+v", sendProps)
	}
	whoProps, _ := byName["agentbus_who"].InputSchema["properties"].(map[string]any)
	for _, prop := range []string{"query", "sid", "repo", "title"} {
		if _, ok := whoProps[prop]; !ok {
			t.Errorf("agentbus_who schema missing %q property: %+v", prop, whoProps)
		}
	}
}

func TestMCPToolDispatchAndLeaveOnEOF(t *testing.T) {
	home, b := startTestBusServer(t)

	// Use the current repo working directory so gitRepo and gitBranch return real values.
	cwd, err := os.Getwd()
	if err != nil {
		t.Fatal(err)
	}
	repo := gitRepo(cwd)
	branch := gitBranch(cwd)

	// Register three peer sessions on the bus.
	alice, _, err := b.Register("sid:peer-alice", "alice", "claude-code", cwd, branch, 0, "")
	if err != nil {
		t.Fatal(err)
	}
	b.SetRepo(alice.ID, repo)
	_, _ = b.SetState(alice.ID, bus.StateWorking)

	bob, _, err := b.Register("sid:peer-bob", "bob", "kimi", filepath.Join(filepath.Dir(cwd), "other-wt"), "feat-bob", 0, "")
	if err != nil {
		t.Fatal(err)
	}
	b.SetRepo(bob.ID, repo)
	_, _ = b.SetState(bob.ID, bus.StateIdle)

	charlie, _, err := b.Register("sid:peer-charlie", "charlie", "codex", "/tmp/unrelated-repo", "main", 0, "")
	if err != nil {
		t.Fatal(err)
	}
	b.SetRepo(charlie.ID, "/tmp/unrelated-repo/.git")
	_, _ = b.SetState(charlie.ID, bus.StateWorking)

	r := &runner{
		home: home,
		getenv: envLookup(map[string]string{
			"ANTIGRAVITY_AGENT":           "1",
			"ANTIGRAVITY_CONVERSATION_ID": "mcp-agy-conv",
			"CLAUDE_SESSION_ID":           "inherited-stale-claude",
		}),
		detect: func() procinfo.Agent { return procinfo.Agent{} },
		getpid: func() int { return 9999 },
		getwd:  func() (string, error) { return cwd, nil },
	}

	// Step 1: Register via announce and verify Cwd/Repo/Branch populated.
	text, isErr := r.callTool(mustMarshal(t, map[string]any{
		"name":      "agentbus_announce",
		"arguments": map[string]any{"status": "implementing mcp tools"},
	}))
	if isErr || !strings.Contains(text, "published") {
		t.Fatalf("agentbus_announce = (%q, %v)", text, isErr)
	}
	mcpName, ok := b.NameOf("sid:mcp-agy-conv")
	if !ok {
		t.Fatal("MCP session not registered under sid:mcp-agy-conv")
	}
	var mcpSess bus.Session
	for _, s := range b.Who() {
		if s.ID == "sid:mcp-agy-conv" {
			mcpSess = s
		}
	}
	if mcpSess.Agent != "antigravity" || mcpSess.Cwd != cwd || mcpSess.Repo != repo || mcpSess.Branch != branch {
		t.Fatalf("registered MCP session metadata mismatch: got %+v (want agent=antigravity cwd=%q repo=%q branch=%q)",
			mcpSess, cwd, repo, branch)
	}

	// Step 2: agentbus_state switches idle/working and rejects invalid state.
	text, isErr = r.callTool(mustMarshal(t, map[string]any{
		"name":      "agentbus_state",
		"arguments": map[string]any{"state": "idle"},
	}))
	if isErr || !strings.Contains(text, "idle") {
		t.Fatalf("agentbus_state idle = (%q, %v)", text, isErr)
	}
	for _, s := range b.Who() {
		if s.ID == "sid:mcp-agy-conv" && s.Working {
			t.Fatal("MCP session should be idle after agentbus_state(idle)")
		}
	}
	text, isErr = r.callTool(mustMarshal(t, map[string]any{
		"name":      "agentbus_state",
		"arguments": map[string]any{"state": "working"},
	}))
	if isErr || !strings.Contains(text, "working") {
		t.Fatalf("agentbus_state working = (%q, %v)", text, isErr)
	}
	_, isErr = r.callTool(mustMarshal(t, map[string]any{
		"name":      "agentbus_state",
		"arguments": map[string]any{"state": "bogus"},
	}))
	if !isErr {
		t.Fatal("agentbus_state bogus should fail")
	}

	// Step 3: agentbus_peers excludes self, groups same worktree / same repo / other, and respects all=false vs all=true.
	text, isErr = r.callTool(mustMarshal(t, map[string]any{
		"name":      "agentbus_peers",
		"arguments": map[string]any{},
	}))
	if isErr {
		t.Fatalf("agentbus_peers error: %s", text)
	}
	if !strings.Contains(text, "SAME WORKTREE") || !strings.Contains(text, "alice") {
		t.Fatalf("agentbus_peers should list alice in SAME WORKTREE:\n%s", text)
	}
	// The caller is named in the header (so agentbus_who is not needed to learn
	// one's own name) but never listed as a peer row.
	if strings.Contains(text, "\n- "+mcpName) {
		t.Fatalf("agentbus_peers must exclude self (%s) from the peer rows:\n%s", mcpName, text)
	}
	if !strings.Contains(text, "you are '"+mcpName+"'") {
		t.Fatalf("agentbus_peers should name the caller first:\n%s", text)
	}
	if strings.Contains(text, "bob") {
		t.Fatalf("agentbus_peers(all=false) must hide idle bob:\n%s", text)
	}
	if !strings.Contains(text, "1 idle session(s)") {
		t.Fatalf("agentbus_peers(all=false) should mention hidden idle bob:\n%s", text)
	}

	text, isErr = r.callTool(mustMarshal(t, map[string]any{
		"name":      "agentbus_peers",
		"arguments": map[string]any{"all": true},
	}))
	if isErr || !strings.Contains(text, "SAME REPO, OTHER WORKTREE") || !strings.Contains(text, "bob") {
		t.Fatalf("agentbus_peers(all=true) should list bob under SAME REPO, OTHER WORKTREE:\n%s", text)
	}

	// Step 4: agentbus_send with reply_to + agentbus_receipt.
	text, isErr = r.callTool(mustMarshal(t, map[string]any{
		"name": "agentbus_send",
		"arguments": map[string]any{
			"to":       "alice",
			"body":     "here is the schema",
			"kind":     "reply",
			"reply_to": "m-orig",
		},
	}))
	if isErr || !strings.Contains(text, "queued for 'alice'") {
		t.Fatalf("agentbus_send = (%q, %v)", text, isErr)
	}
	aliceMsgs, _, err := b.Poll(alice.ID, true, 0)
	if err != nil || len(aliceMsgs) != 1 {
		t.Fatalf("alice poll = (%+v, %v)", aliceMsgs, err)
	}
	if aliceMsgs[0].ReplyTo != "m-orig" || aliceMsgs[0].Kind != bus.KindReply {
		t.Fatalf("alice msg lost reply_to/kind: %+v", aliceMsgs[0])
	}
	text, isErr = r.callTool(mustMarshal(t, map[string]any{
		"name":      "agentbus_receipt",
		"arguments": map[string]any{"message_id": aliceMsgs[0].ID},
	}))
	if isErr || !strings.Contains(text, "alice: accepted") {
		t.Fatalf("agentbus_receipt = (%q, %v)", text, isErr)
	}

	// Step 5: alice sends a request -> MCP reads via agentbus_inbox -> replies via agentbus_reply (both auto and explicit reply_to).
	reqMsg, _, _, err := b.Send("alice", mcpName, "can I edit api.go?", bus.KindRequest, "")
	if err != nil {
		t.Fatal(err)
	}
	text, isErr = r.callTool(mustMarshal(t, map[string]any{
		"name":      "agentbus_inbox",
		"arguments": map[string]any{},
	}))
	if isErr || !strings.Contains(text, "can I edit api.go?") || !strings.Contains(text, reqMsg.ID) {
		t.Fatalf("agentbus_inbox = (%q, %v)", text, isErr)
	}

	// Auto reply to latest peer (alice).
	text, isErr = r.callTool(mustMarshal(t, map[string]any{
		"name":      "agentbus_reply",
		"arguments": map[string]any{"body": "go ahead"},
	}))
	if isErr || !strings.Contains(text, "sent to 'alice'") {
		t.Fatalf("agentbus_reply auto = (%q, %v)", text, isErr)
	}
	aliceMsgs, _, err = b.Poll(alice.ID, true, 0)
	if err != nil || len(aliceMsgs) != 1 || aliceMsgs[0].Kind != bus.KindReply || aliceMsgs[0].ReplyTo != reqMsg.ID {
		t.Fatalf("alice did not receive correlated auto reply: %+v (err=%v)", aliceMsgs, err)
	}

	// Explicit reply_to without 'to' resolves sender from mine/log.
	text, isErr = r.callTool(mustMarshal(t, map[string]any{
		"name":      "agentbus_reply",
		"arguments": map[string]any{"body": "follow-up answer", "reply_to": reqMsg.ID},
	}))
	if isErr || !strings.Contains(text, "sent to 'alice'") {
		t.Fatalf("agentbus_reply by reply_to = (%q, %v)", text, isErr)
	}
	aliceMsgs, _, err = b.Poll(alice.ID, true, 0)
	if err != nil || len(aliceMsgs) != 1 || aliceMsgs[0].ReplyTo != reqMsg.ID {
		t.Fatalf("alice did not receive reply_to-correlated reply: %+v", aliceMsgs)
	}

	// Step 6: Full stdio run sends leave automatically on stdin EOF.
	r2 := &runner{
		home:   home,
		getenv: envLookup(map[string]string{"AGENTBUS_SESSION_ID": "eof-session"}),
		detect: func() procinfo.Agent { return procinfo.Agent{} },
		getpid: func() int { return 8888 },
		getwd:  func() (string, error) { return cwd, nil },
	}
	resps := runRPC(t, r2,
		toolCallJSON(1, "agentbus_announce", map[string]any{"status": "temporary session"}),
		toolCallJSON(2, "agentbus_who", map[string]any{"all": true}),
	)
	if len(resps) != 2 {
		t.Fatalf("expected 2 responses, got %d", len(resps))
	}
	whoText, isErr := decodeToolResult(t, resps[1])
	if isErr || !strings.Contains(whoText, "temporary session") {
		t.Fatalf("agentbus_who inside session did not see temporary session:\n%s", whoText)
	}
	// After runRPC returns (stdin EOF), eof-session must have left the bus.
	if _, stillAlive := b.NameOf("sid:eof-session"); stillAlive {
		t.Fatal("session sid:eof-session should have left the bus on stdin EOF")
	}

	// Clean up r's session as well and verify leave works.
	r.leaveIfRegistered()
	if _, stillAlive := b.NameOf("sid:mcp-agy-conv"); stillAlive {
		t.Fatal("session sid:mcp-agy-conv should have left the bus")
	}
	_ = fmt.Sprint(charlie.Name)
}

func TestMCPSendScopedGlobalAndSortedReceipts(t *testing.T) {
	home, b := startTestBusServer(t)
	cwd, err := os.Getwd()
	if err != nil {
		t.Fatal(err)
	}
	repo := gitRepo(cwd)

	alice, _, err := b.Register("sid:alice", "alice", "claude-code", cwd, "main", 0, "")
	if err != nil {
		t.Fatal(err)
	}
	b.SetRepo(alice.ID, repo)

	zoe, _, err := b.Register("sid:zoe", "zoe", "codex", "/tmp/other-repo", "main", 0, "")
	if err != nil {
		t.Fatal(err)
	}
	b.SetRepo(zoe.ID, "/tmp/other-repo/.git")

	r := &runner{
		home:   home,
		getenv: envLookup(map[string]string{"AGENTBUS_SESSION_ID": "sender-1"}),
		detect: func() procinfo.Agent { return procinfo.Agent{} },
		getpid: func() int { return 5555 },
		getwd:  func() (string, error) { return cwd, nil },
	}

	// Default broadcast is repo-scoped: reaches alice, skips zoe.
	text, isErr := r.callTool(mustMarshal(t, map[string]any{
		"name":      "agentbus_send",
		"arguments": map[string]any{"to": "all", "body": "repo notice", "kind": "notice"},
	}))
	if isErr || !strings.Contains(text, "1 recipient(s)") || !strings.Contains(text, "1 in other repos skipped; pass global=true") {
		t.Fatalf("scoped broadcast = (%q, %v)", text, isErr)
	}

	// Global broadcast reaches both alice and zoe.
	text, isErr = r.callTool(mustMarshal(t, map[string]any{
		"name":      "agentbus_send",
		"arguments": map[string]any{"to": "all", "body": "global notice", "kind": "notice", "global": true},
	}))
	if isErr || !strings.Contains(text, "2 recipient(s)") || strings.Contains(text, "skipped") {
		t.Fatalf("global broadcast = (%q, %v)", text, isErr)
	}

	msgs, _, err := b.Poll(alice.ID, true, 0)
	if err != nil || len(msgs) != 2 {
		t.Fatalf("alice msgs = (%+v, %v)", msgs, err)
	}
	globalMsgID := msgs[1].ID

	// Receipt lines are sorted alphabetically (alice before zoe) and omit empty ().
	text, isErr = r.callTool(mustMarshal(t, map[string]any{
		"name":      "agentbus_receipt",
		"arguments": map[string]any{"message_id": globalMsgID},
	}))
	if isErr {
		t.Fatalf("agentbus_receipt error: %s", text)
	}
	aliceIdx := strings.Index(text, "alice: accepted (hook)")
	zoeIdx := strings.Index(text, "zoe: queued\n")
	if aliceIdx < 0 || zoeIdx < 0 || aliceIdx > zoeIdx {
		t.Fatalf("receipt output not sorted or formatted cleanly:\n%s", text)
	}
	if strings.Contains(text, "()") {
		t.Fatalf("receipt output must not contain empty (): %q", text)
	}
}

func TestMCPWhoSearchFiltersAndSwarmRelay(t *testing.T) {
	home, b := startTestBusServer(t)
	cwd, err := os.Getwd()
	if err != nil {
		t.Fatal(err)
	}

	coord, _, err := b.RegisterWithMeta(
		"sid:bb8e1f2c-e1d8-4f3e-926c-45bc7fe7bd6a",
		"kindle-marten", "antigravity", "/home/coder/vBookmarksPro", "main", 0, "",
		bus.SessionMeta{
			Title:        "Aurora Theme And Read Later Feedback",
			Group:        "Aurora Swarm",
			HasDelegates: true,
			Delegates: []bus.Delegate{
				{Name: "aurora-auditor", NativeID: "cd3da4e3-1111-2222-3333-444455556666", Role: "worker", State: "RUNNING"},
				{Name: "other-worker", NativeID: "99887766-1111-2222-3333-444455556666", Role: "worker", State: "WAITING"},
			},
		},
	)
	if err != nil {
		t.Fatal(err)
	}
	b.SetRepo(coord.ID, "/home/coder/vBookmarksPro/.git")
	_, _ = b.SetState(coord.ID, bus.StateIdle) // idle to verify search auto-includes idle

	r := &runner{
		home:   home,
		getenv: envLookup(map[string]string{"AGENTBUS_SESSION_ID": "mcp-caller"}),
		detect: func() procinfo.Agent { return procinfo.Agent{} },
		getpid: func() int { return 4444 },
		getwd:  func() (string, error) { return cwd, nil },
	}

	// Search by sid (delegate native ID) finds idle coordinator + ONLY matching delegate row.
	text, isErr := r.callTool(mustMarshal(t, map[string]any{
		"name":      "agentbus_who",
		"arguments": map[string]any{"sid": "cd3da4e3"},
	}))
	if isErr || !strings.Contains(text, "kindle-marten") || !strings.Contains(text, "@aurora-auditor") || strings.Contains(text, "@other-worker") {
		t.Fatalf("agentbus_who(sid delegate) = (%q, %v)", text, isErr)
	}

	// Free-text query with sid: prefix + state matches delegate identically to bus.MatchSessions.
	text, isErr = r.callTool(mustMarshal(t, map[string]any{
		"name":      "agentbus_who",
		"arguments": map[string]any{"query": "sid:cd3da4e3 running"},
	}))
	if isErr || !strings.Contains(text, "@aurora-auditor") || strings.Contains(text, "@other-worker") {
		t.Fatalf("agentbus_who(query sid:+state) = (%q, %v)", text, isErr)
	}

	// Search by coordinator's own sid / title / repo shows ALL unregistered delegates.
	text, isErr = r.callTool(mustMarshal(t, map[string]any{
		"name":      "agentbus_who",
		"arguments": map[string]any{"title": "Aurora", "repo": "vbookmarkspro"},
	}))
	if isErr || !strings.Contains(text, "kindle-marten") || !strings.Contains(text, "bb8e1f2c") ||
		!strings.Contains(text, "@aurora-auditor") || !strings.Contains(text, "@other-worker") {
		t.Fatalf("agentbus_who(title+repo) = (%q, %v)", text, isErr)
	}

	// Send via <parent-sid8>/<delegate> relays through coordinator and reports relayed_via + relayed_target.
	text, isErr = r.callTool(mustMarshal(t, map[string]any{
		"name": "agentbus_send",
		"arguments": map[string]any{
			"to":   "bb8e1f2c/aurora-auditor",
			"body": "audit the dark mode CSS",
		},
	}))
	if isErr || !strings.Contains(text, "relayed_via=kindle-marten") || !strings.Contains(text, "relayed_target=aurora-auditor") {
		t.Fatalf("agentbus_send relay = (%q, %v)", text, isErr)
	}
	coordMsgs, _, err := b.Poll(coord.ID, true, 0)
	if err != nil || len(coordMsgs) != 1 || coordMsgs[0].RelayTarget != "aurora-auditor" {
		t.Fatalf("coordinator did not receive relayed msg: %+v (err=%v)", coordMsgs, err)
	}

	// Ask across coordinator relay (wait_seconds=0) reports relayed_via + relayed_target.
	text, isErr = r.callTool(mustMarshal(t, map[string]any{
		"name": "agentbus_ask",
		"arguments": map[string]any{
			"to":           "kindle-marten/aurora-auditor",
			"body":         "status check?",
			"wait_seconds": 0,
		},
	}))
	if isErr || !strings.Contains(text, "relayed_via=kindle-marten") || !strings.Contains(text, "relayed_target=aurora-auditor") {
		t.Fatalf("agentbus_ask relay(wait=0) = (%q, %v)", text, isErr)
	}
	_, _, _ = b.Poll(coord.ID, true, 0)

	// Blocking ask across coordinator relay receives coordinator's reply cleanly.
	go func() {
		for i := 0; i < 40; i++ {
			msgs, _, _ := b.Poll(coord.ID, true, 0)
			if len(msgs) > 0 {
				_, _, _, _ = b.Send(coord.Name, msgs[0].From, "auditor says LGTM", bus.KindReply, msgs[0].ID)
				return
			}
			time.Sleep(25 * time.Millisecond)
		}
	}()
	text, isErr = r.callTool(mustMarshal(t, map[string]any{
		"name": "agentbus_ask",
		"arguments": map[string]any{
			"to":           "bb8e1f2c/aurora-auditor",
			"body":         "blocking check?",
			"wait_seconds": 3,
		},
	}))
	if isErr || !strings.Contains(text, "auditor says LGTM") || !strings.Contains(text, "relayed_via=kindle-marten") || !strings.Contains(text, "relayed_target=aurora-auditor") {
		t.Fatalf("agentbus_ask relay(blocking) = (%q, %v)", text, isErr)
	}
}

func TestMCPPeersCapsSameWorkspaceIdleAndInboxAgoWords(t *testing.T) {
	home, b := startTestBusServer(t)
	cwd := t.TempDir()
	for i := 0; i < 35; i++ {
		id := fmt.Sprintf("sid:idle-%02d", i)
		s, _, err := b.Register(id, fmt.Sprintf("idle-%02d", i), "kimi", cwd, "main", 0, "")
		if err != nil {
			t.Fatal(err)
		}
		_, _ = b.SetState(s.ID, bus.StateIdle)
	}
	w, _, err := b.Register("sid:work-1", "worker-one", "zcode", cwd, "main", 0, "")
	if err != nil {
		t.Fatal(err)
	}
	_, _ = b.SetState(w.ID, bus.StateWorking)

	r := &runner{
		home:   home,
		getenv: envLookup(map[string]string{"AGENTBUS_SESSION_ID": "mcp-cap"}),
		detect: func() procinfo.Agent { return procinfo.Agent{} },
		getpid: func() int { return 5555 },
		getwd:  func() (string, error) { return cwd, nil },
	}
	// Before registering, agentbus_peers still prints the unregistered header and caps same-worktree idle rows.
	text, isErr := r.callTool(mustMarshal(t, map[string]any{
		"name":      "agentbus_peers",
		"arguments": map[string]any{"all": true},
	}))
	if isErr {
		t.Fatalf("agentbus_peers error: %s", text)
	}
	if !strings.Contains(text, "you are not registered") {
		t.Fatalf("unregistered caller header missing:\n%s", text)
	}
	if !strings.Contains(text, "worker-one") {
		t.Fatalf("working peer must never be dropped:\n%s", text)
	}
	if !strings.Contains(text, "+10 older idle session(s) not shown") {
		t.Fatalf("expected 35-25=10 dropped idle sessions in same worktree:\n%s", text)
	}

	// Register caller via inbox, deliver a message, then check empty inbox phrasing includes "ago".
	if _, err := r.sessionID(); err != nil {
		t.Fatal(err)
	}
	mcpName, _ := b.NameOf("sid:mcp-cap")
	if _, _, _, err := b.Send("worker-one", mcpName, "hello mcp", bus.KindChat, ""); err != nil {
		t.Fatal(err)
	}
	_, _ = r.callTool(mustMarshal(t, map[string]any{"name": "agentbus_inbox", "arguments": map[string]any{}}))
	emptyText, isErr := r.callTool(mustMarshal(t, map[string]any{"name": "agentbus_inbox", "arguments": map[string]any{}}))
	if isErr || !strings.Contains(emptyText, "last delivered ") || !strings.Contains(emptyText, "ago: [chat] worker-one→") {
		t.Fatalf("empty inbox missing readable ago phrasing:\n%s", emptyText)
	}
}

func TestMCPWorkingOnlyUrgentAskDiagnosticsAndShortSID(t *testing.T) {
	home, b := startTestBusServer(t)
	cwd := t.TempDir()

	w, _, err := b.Register("sid:session_11223344-5566", "kimi-work", "kimi", cwd, "main", 0, "")
	if err != nil {
		t.Fatal(err)
	}
	_, _ = b.SetState(w.ID, bus.StateWorking)

	z, _, err := b.Register("sid:sess_99887766-5544", "zcode-idle", "zcode", cwd, "main", 0, "")
	if err != nil {
		t.Fatal(err)
	}
	_, _ = b.SetState(z.ID, bus.StateIdle)

	r := &runner{
		home:   home,
		getenv: envLookup(map[string]string{"AGENTBUS_SESSION_ID": "mcp-diag"}),
		detect: func() procinfo.Agent { return procinfo.Agent{} },
		getpid: func() int { return 5556 },
		getwd:  func() (string, error) { return cwd, nil },
	}

	// agentbus_who strips session_/sess_ prefixes from SID display.
	whoText, isErr := r.callTool(mustMarshal(t, map[string]any{
		"name":      "agentbus_who",
		"arguments": map[string]any{"all": true},
	}))
	if isErr || !strings.Contains(whoText, "11223344") || !strings.Contains(whoText, "99887766") || strings.Contains(whoText, "session_") || strings.Contains(whoText, "sess_") {
		t.Fatalf("agentbus_who shortSID unexpected:\n%s", whoText)
	}

	// agentbus_send with working_only=true skips idle zcode-idle.
	text, isErr := r.callTool(mustMarshal(t, map[string]any{
		"name": "agentbus_send",
		"arguments": map[string]any{
			"to":           "all",
			"body":         "working only ping",
			"kind":         "notice",
			"global":       true,
			"working_only": true,
		},
	}))
	if isErr || !strings.Contains(text, "1 recipient(s)") {
		t.Fatalf("agentbus_send(working_only) = (%q, %v)", text, isErr)
	}

	// agentbus_ask with urgent=true sends kind=urgent and surfaces delivery warning.
	text, isErr = r.callTool(mustMarshal(t, map[string]any{
		"name": "agentbus_ask",
		"arguments": map[string]any{
			"to":           "zcode-idle",
			"body":         "urgent mcp check",
			"wait_seconds": 0,
			"urgent":       true,
		},
	}))
	if isErr || !strings.Contains(text, "no native wake") {
		t.Fatalf("agentbus_ask(urgent, wait=0) = (%q, %v)", text, isErr)
	}
	zMsgs, _, err := b.Poll(z.ID, true, 0)
	if err != nil || len(zMsgs) != 1 || zMsgs[0].Kind != bus.KindUrgent {
		t.Fatalf("expected kind=urgent for zcode-idle, got %+v (err=%v)", zMsgs, err)
	}

	// agentbus_ask returns TargetGone promptly when peer leaves while waiting.
	go func() {
		time.Sleep(80 * time.Millisecond)
		b.Leave(w.ID)
	}()
	start := time.Now()
	text, isErr = r.callTool(mustMarshal(t, map[string]any{
		"name": "agentbus_ask",
		"arguments": map[string]any{
			"to":           "kimi-work",
			"body":         "are you still there?",
			"wait_seconds": 5,
		},
	}))
	if isErr || !strings.Contains(text, "left the bus") {
		t.Fatalf("agentbus_ask(target gone) = (%q, %v)", text, isErr)
	}
	if time.Since(start) > 2*time.Second {
		t.Fatalf("agentbus_ask did not fast-exit on target leave (%s)", time.Since(start))
	}
}

func mustMarshal(t *testing.T, v any) json.RawMessage {
	t.Helper()
	b, err := json.Marshal(v)
	if err != nil {
		t.Fatal(err)
	}
	return b
}
