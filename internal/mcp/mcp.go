// Package mcp implements a minimal stdio MCP server exposing agentbus tools.
// This is the fallback path for harnesses that support MCP tools but have no
// lifecycle hook system. Session identity prefers active harness session env
// vars, falls back to native process ancestry, and finally to a per-process
// sid:mcp-<pid> key so shared-PID hosts work cleanly.
package mcp

import (
	"bufio"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"sort"
	"strings"
	"time"

	"github.com/windviki/agentbus/internal/bus"
	"github.com/windviki/agentbus/internal/client"
	"github.com/windviki/agentbus/internal/pathutil"
	"github.com/windviki/agentbus/internal/procinfo"
	"github.com/windviki/agentbus/internal/proto"
	"github.com/windviki/agentbus/internal/server"
	"github.com/windviki/agentbus/internal/sessionmeta"
)

const protocolVersion = "2025-06-18"

type toolDef struct {
	Name        string         `json:"name"`
	Description string         `json:"description"`
	InputSchema map[string]any `json:"inputSchema"`
}

var tools = []toolDef{
	{
		Name: "agentbus_who",
		Description: "List AI agent sessions on the bus, working ones first (name, short SID, agent CLI, title/status, worktree, how long). " +
			"Run agentbus_peers instead at task start unless you need to search. " +
			"Finished/idle sessions are hidden by default; pass all=true or any search filter (query, sid, repo, title, agent) to search across working and idle sessions.",
		InputSchema: map[string]any{
			"type": "object",
			"properties": map[string]any{
				"all":     map[string]any{"type": "boolean", "description": "include idle sessions (alive but not inside a turn); the 25 most recently active are shown"},
				"query":   map[string]any{"type": "string", "description": "free-text search across name, title, native_name, sid, repo, status, and delegates"},
				"sid":     map[string]any{"type": "string", "description": "filter by session ID or prefix (including swarm delegate native ID)"},
				"repo":    map[string]any{"type": "string", "description": "filter by repo name or workspace path substring"},
				"title":   map[string]any{"type": "string", "description": "filter by native session title or group substring"},
				"agent":   map[string]any{"type": "string", "description": "filter by harness name (zcode, kimi, dsh, antigravity, claude-code, ...)"},
				"working": map[string]any{"type": "boolean", "description": "with a search filter: keep only working sessions (search includes idle by default)"},
			},
			"additionalProperties": false,
		},
	},
	{
		Name: "agentbus_peers",
		Description: "List the sessions that can conflict with you, grouped by workspace relevance: same worktree, same repo (other worktrees), other workspaces — " +
			"and start with who you are on the bus. Excludes this session and hides idle sessions by default; pass all=true to include idle sessions. " +
			"It also lists every other working session, so it replaces agentbus_who at task start.",
		InputSchema: map[string]any{
			"type": "object",
			"properties": map[string]any{
				"all":     map[string]any{"type": "boolean", "description": "include idle sessions (alive but not inside a turn)"},
				"cwd":     map[string]any{"type": "string", "description": "workspace directory to compare against (defaults to current working directory)"},
				"query":   map[string]any{"type": "string", "description": "free-text search across name, title, sid, repo, status, and delegates"},
				"sid":     map[string]any{"type": "string", "description": "filter by session ID or prefix (including swarm delegate native ID)"},
				"repo":    map[string]any{"type": "string", "description": "filter by repo name or workspace path substring"},
				"title":   map[string]any{"type": "string", "description": "filter by native session title or group substring"},
				"agent":   map[string]any{"type": "string", "description": "filter by harness name"},
				"working": map[string]any{"type": "boolean", "description": "with a search filter: keep only working sessions"},
			},
			"additionalProperties": false,
		},
	},
	{
		Name:        "agentbus_announce",
		Description: "Publish/update your session status so other parallel agents can see what you are doing, e.g. \"fixing auth flow in worktree wt-auth\".",
		InputSchema: map[string]any{
			"type": "object",
			"properties": map[string]any{
				"status": map[string]any{"type": "string", "description": "one line: verb + what + where"},
			},
			"required": []string{"status"},
		},
	},
	{
		Name: "agentbus_send",
		Description: "Send a message to another agent session by name, sid:<id>, title:<q>, repo:<q>, <parent>/<child> (including swarm worker relay), or broadcast with to=\"all\" (same repo unless global=true). " +
			"kind: chat (default) | notice (no reply needed, never wakes an idle peer; the FYI for heavy builds) | request (a reply is expected; use agentbus_ask to wait for it) | reply | urgent (real interruption; also wakes). You cannot message yourself.",
		InputSchema: map[string]any{
			"type": "object",
			"properties": map[string]any{
				"to":           map[string]any{"type": "string", "description": "session name, sid:<id>, title:<q>, repo:<q>, <parent>/<child>, or \"all\""},
				"body":         map[string]any{"type": "string", "description": "one line"},
				"kind":         map[string]any{"type": "string", "enum": []string{"chat", "request", "reply", "notice", "urgent"}},
				"reply_to":     map[string]any{"type": "string", "description": "optional messageId this message replies to"},
				"global":       map[string]any{"type": "boolean", "description": "broadcast across all repos (default for to=\"all\" is same repo)"},
				"working_only": map[string]any{"type": "boolean", "description": "with to=\"all\": send only to currently working sessions (skip idle)"},
			},
			"required": []string{"to", "body"},
		},
	},
	{
		Name: "agentbus_ask",
		Description: "Ask another agent session a question and wait for its reply (request-reply). Supports multi-key targets (<name>, sid:<id>, title:<q>, repo:<q>, <parent>/<child>). " +
			"The directed request wakes an idle peer, so use it for a decision that blocks you; the reply is returned directly. " +
			"wait_seconds=0 queues the request and returns now (the reply is injected into your context later; do not poll for it).",
		InputSchema: map[string]any{
			"type": "object",
			"properties": map[string]any{
				"to":           map[string]any{"type": "string", "description": "session name, sid:<id>, title:<q>, repo:<q>, or <parent>/<child>"},
				"body":         map[string]any{"type": "string", "description": "the question, one line"},
				"wait_seconds": map[string]any{"type": "number", "description": fmt.Sprintf("max seconds to wait (default %d; 0 = queue and return now)", bus.DefaultAskWait)},
				"urgent":       map[string]any{"type": "boolean", "description": "send as kind=urgent (real emergencies / human requests only; wakes peers under AGENTBUS_WAKE=urgent)"},
			},
			"required": []string{"to", "body"},
		},
	},
	{
		Name:        "agentbus_reply",
		Description: "Reply to the latest peer message (or a specified peer) with kind=reply and reply_to correlation.",
		InputSchema: map[string]any{
			"type": "object",
			"properties": map[string]any{
				"body":     map[string]any{"type": "string", "description": "reply message body"},
				"to":       map[string]any{"type": "string", "description": "optional peer name to reply to (default: most recent peer message)"},
				"reply_to": map[string]any{"type": "string", "description": "optional messageId being answered"},
			},
			"required":             []string{"body"},
			"additionalProperties": false,
		},
	},
	{
		Name:        "agentbus_inbox",
		Description: "Read messages addressed to this session. Peer mail is injected into your context automatically by hooks, so this is only for catching up after a restart or a missed hook; when empty it shows the last delivered message.",
		InputSchema: map[string]any{
			"type": "object",
			"properties": map[string]any{
				"peek":         map[string]any{"type": "boolean", "description": "read without marking delivered"},
				"wait_seconds": map[string]any{"type": "number"},
			},
		},
	},
	{
		Name:        "agentbus_receipt",
		Description: "Inspect per-recipient delivery receipts: queued, pushing, or accepted by the Harness. Accepted does not mean the model processed the message.",
		InputSchema: map[string]any{
			"type": "object",
			"properties": map[string]any{
				"message_id": map[string]any{"type": "string"},
			},
			"required": []string{"message_id"},
		},
	},
	{
		Name:        "agentbus_state",
		Description: "Report this session's turn state (\"working\" while executing a task, \"idle\" when waiting/finished).",
		InputSchema: map[string]any{
			"type": "object",
			"properties": map[string]any{
				"state": map[string]any{"type": "string", "enum": []string{"working", "idle"}, "description": "turn state: working or idle"},
			},
			"required":             []string{"state"},
			"additionalProperties": false,
		},
	},
}

type identity struct {
	key      string
	label    string
	pid      int
	pidStart string
}

type runner struct {
	home          string
	getenv        func(string) string
	detect        func() procinfo.Agent
	getpid        func() int
	getwd         func() (string, error)
	registeredKey string
	gitCachedCwd  string
	gitCachedRepo string
	gitCachedBr   string
}

func newRunner(home string) *runner {
	return &runner{
		home:   strings.TrimSpace(home),
		getenv: os.Getenv,
		detect: defaultDetect,
		getpid: os.Getpid,
		getwd:  os.Getwd,
	}
}

// Run reads JSON-RPC requests (newline-delimited) on stdin until EOF.
func Run() error {
	home := os.Getenv("AGENTBUS_HOME")
	if home == "" {
		h, err := os.UserHomeDir()
		if err != nil {
			h = "."
		}
		home = filepath.Join(h, ".agentbus")
	}
	return newRunner(home).run(os.Stdin, os.Stdout)
}

func (r *runner) run(in io.Reader, outW io.Writer) error {
	defer r.leaveIfRegistered()

	out := json.NewEncoder(outW)
	sc := bufio.NewScanner(in)
	sc.Buffer(make([]byte, 0, 64*1024), 4*1024*1024)
	for sc.Scan() {
		line := sc.Bytes()
		if len(strings.TrimSpace(string(line))) == 0 {
			continue
		}
		var req struct {
			JSONRPC string          `json:"jsonrpc"`
			ID      json.RawMessage `json:"id"`
			Method  string          `json:"method"`
			Params  json.RawMessage `json:"params"`
		}
		if err := json.Unmarshal(line, &req); err != nil {
			if req.ID != nil {
				_ = out.Encode(errResp(req.ID, -32700, "parse error"))
			}
			continue
		}
		if req.ID == nil || len(req.ID) == 0 {
			continue // notification (initialized/cancelled) — nothing to answer
		}
		switch req.Method {
		case "initialize":
			var p struct {
				ProtocolVersion string `json:"protocolVersion"`
			}
			_ = json.Unmarshal(req.Params, &p)
			pv := protocolVersion
			if p.ProtocolVersion != "" {
				pv = p.ProtocolVersion
			}
			_ = out.Encode(map[string]any{
				"jsonrpc": "2.0", "id": req.ID,
				"result": map[string]any{
					"protocolVersion": pv,
					"capabilities":    map[string]any{"tools": map[string]any{"listChanged": false}},
					"serverInfo":      map[string]any{"name": "agentbus", "version": server.Version},
				},
			})
		case "ping":
			_ = out.Encode(map[string]any{"jsonrpc": "2.0", "id": req.ID, "result": map[string]any{}})
		case "tools/list":
			_ = out.Encode(map[string]any{"jsonrpc": "2.0", "id": req.ID, "result": map[string]any{"tools": tools}})
		case "tools/call":
			result, isErr := r.callTool(req.Params)
			resp := map[string]any{
				"jsonrpc": "2.0", "id": req.ID,
				"result": map[string]any{
					"content": []map[string]any{{"type": "text", "text": result}},
					"isError": isErr,
				},
			}
			_ = out.Encode(resp)
		default:
			_ = out.Encode(errResp(req.ID, -32601, "method not found: "+req.Method))
		}
	}
	return sc.Err()
}

func (r *runner) leaveIfRegistered() {
	if r.registeredKey == "" {
		return
	}
	_, _ = client.Call(r.home, false, proto.Request{Op: "leave", ID: r.registeredKey})
	r.registeredKey = ""
}

func errResp(id json.RawMessage, code int, msg string) map[string]any {
	return map[string]any{"jsonrpc": "2.0", "id": id, "error": map[string]any{"code": code, "message": msg}}
}

func sidKey(v string) string {
	v = strings.TrimSpace(v)
	if v == "" {
		return ""
	}
	if strings.HasPrefix(v, "sid:") {
		return v
	}
	return "sid:" + v
}

// resolveIdentity determines the session key, agent label, and optional owning
// process PID/starttime without side effects. Active harness session env vars
// take precedence so shared-PID hosts (Antigravity, Kimi, etc.) and non-Linux
// platforms get a stable, collision-free session identity.
func resolveIdentity(getenv func(string) string, detect func() procinfo.Agent, getpid func() int) identity {
	agentOverride := strings.TrimSpace(getenv("AGENTBUS_AGENT"))
	finalize := func(id identity) identity {
		if agentOverride != "" {
			id.label = agentOverride
		}
		if id.label == "" {
			id.label = "mcp"
		}
		return id
	}

	var detected procinfo.Agent
	detectedOnce := false
	getDetected := func() procinfo.Agent {
		if !detectedOnce {
			detected = detect()
			detectedOnce = true
		}
		return detected
	}

	attachProc := func(id identity, allowProcLabel bool) identity {
		a := getDetected()
		if a.Pid > 0 {
			id.pid = a.Pid
			id.pidStart = a.Start
		}
		if allowProcLabel && id.label == "" && a.Label != "" {
			id.label = a.Label
		}
		return id
	}

	if v := sidKey(getenv("AGENTBUS_SESSION_ID")); v != "" {
		return finalize(attachProc(identity{key: v}, true))
	}

	// Active Antigravity runtime takes precedence over inherited CLAUDE_* env
	// vars that may leak from a parent shell launching antigravity-webui,
	// unless AGENTBUS_AGENT explicitly asserts a different harness.
	agyActive := getenv("ANTIGRAVITY_AGENT") == "1" || strings.TrimSpace(getenv("ANTIGRAVITY_LS_ADDRESS")) != ""
	if agyActive && (agentOverride == "" || agentOverride == "antigravity") {
		if v := sidKey(getenv("ANTIGRAVITY_CONVERSATION_ID")); v != "" {
			return finalize(attachProc(identity{key: v, label: "antigravity"}, false))
		}
	}

	// When the running harness is known (via AGENTBUS_AGENT or ancestor process),
	// prefer the session variable belonging to that harness ahead of variables
	// inherited from another harness's parent shell (usage audit F4).
	effectiveHarness := agentOverride
	if effectiveHarness == "" {
		effectiveHarness = getDetected().Label
	}
	envForHarness := func(harness string) (identity, bool) {
		switch harness {
		case "antigravity":
			if v := sidKey(getenv("ANTIGRAVITY_CONVERSATION_ID")); v != "" {
				return finalize(attachProc(identity{key: v, label: "antigravity"}, false)), true
			}
		case "claude-code":
			if v := sidKey(getenv("CLAUDE_CODE_SESSION_ID")); v != "" {
				return finalize(attachProc(identity{key: v, label: "claude-code"}, false)), true
			}
			if v := sidKey(getenv("CLAUDE_SESSION_ID")); v != "" {
				return finalize(attachProc(identity{key: v, label: "claude-code"}, false)), true
			}
		case "zcode":
			if v := sidKey(getenv("ZCODE_SESSION_ID")); v != "" {
				return finalize(attachProc(identity{key: v, label: "zcode"}, false)), true
			}
		case "kimi":
			if v := sidKey(getenv("KIMI_SESSION_ID")); v != "" {
				return finalize(attachProc(identity{key: v, label: "kimi"}, false)), true
			}
		}
		return identity{}, false
	}
	if effectiveHarness != "" {
		if id, ok := envForHarness(effectiveHarness); ok {
			return id
		}
	}

	if v := sidKey(getenv("CLAUDE_CODE_SESSION_ID")); v != "" {
		return finalize(attachProc(identity{key: v, label: "claude-code"}, false))
	}
	if v := sidKey(getenv("CLAUDE_SESSION_ID")); v != "" {
		id := attachProc(identity{key: v}, true)
		if id.label == "" {
			id.label = "claude-code"
		}
		return finalize(id)
	}
	if v := sidKey(getenv("ZCODE_SESSION_ID")); v != "" {
		return finalize(attachProc(identity{key: v, label: "zcode"}, false))
	}
	if v := sidKey(getenv("KIMI_SESSION_ID")); v != "" {
		return finalize(attachProc(identity{key: v, label: "kimi"}, false))
	}
	if v := sidKey(getenv("ANTIGRAVITY_CONVERSATION_ID")); v != "" {
		return finalize(attachProc(identity{key: v, label: "antigravity"}, false))
	}

	if a := getDetected(); a.Pid > 0 {
		label := a.Label
		if label == "" {
			label = "unknown"
		}
		return finalize(identity{
			key:      fmt.Sprintf("pid:%d:%s", a.Pid, a.Start),
			label:    label,
			pid:      a.Pid,
			pidStart: a.Start,
		})
	}

	// Non-Linux or standalone MCP invocation: fall back to a process-scoped
	// session ID with Pid=0 so the bus uses TTL liveness (and Run sends leave
	// cleanly on stdin EOF).
	return finalize(identity{
		key:   fmt.Sprintf("sid:mcp-%d", getpid()),
		label: "mcp",
	})
}

func (r *runner) workspaceMeta() (cwd, repo, branch string) {
	cwd, _ = r.getwd()
	if cwd == "" {
		return "", "", ""
	}
	if cwd == r.gitCachedCwd {
		return cwd, r.gitCachedRepo, r.gitCachedBr
	}
	repo = gitRepo(cwd)
	branch = gitBranch(cwd)
	r.gitCachedCwd = cwd
	r.gitCachedRepo = repo
	r.gitCachedBr = branch
	return cwd, repo, branch
}

// sessionID resolves (and lazily registers) this MCP server's agent session.
func sessionID(home string) (string, error) {
	return newRunner(home).sessionID()
}

func (r *runner) sessionID() (string, error) {
	id := resolveIdentity(r.getenv, r.detect, r.getpid)
	cwd, repo, branch := r.workspaceMeta()
	req := proto.Request{
		Op: "register", ID: id.key, Want: strings.TrimSpace(r.getenv("AGENTBUS_NAME")), Agent: id.label,
		Cwd: cwd, Repo: repo, Branch: branch,
		Pid: id.pid, PidStart: id.pidStart,
	}
	meta := sessionmeta.Resolve(sessionmeta.Input{
		Agent:     id.label,
		SessionID: id.key,
		Cwd:       cwd,
		Env:       r.getenv,
	})
	if req.Want == "" && meta.Want != "" {
		req.Want = meta.Want
	}
	req.Title = meta.Title
	req.NativeName = meta.NativeName
	req.ParentID = meta.ParentID
	req.RootID = meta.RootID
	req.Depth = meta.Depth
	req.Group = meta.Group
	if meta.HasDelegates {
		req.HasDelegates = true
		if len(meta.Delegates) > 0 {
			req.Delegates = make([]proto.Delegate, len(meta.Delegates))
			for i, d := range meta.Delegates {
				req.Delegates[i] = proto.Delegate{
					Name: d.Name, NativeID: d.NativeID, Role: d.Role, State: d.State,
				}
			}
		}
	}
	resp, err := client.Call(r.home, true, req)
	if err != nil {
		return "", err
	}
	if !resp.Ok {
		return "", fmt.Errorf("%s", resp.Error)
	}
	r.registeredKey = id.key
	return id.key, nil
}

func (r *runner) callTool(params json.RawMessage) (string, bool) {
	var p struct {
		Name      string          `json:"name"`
		Arguments json.RawMessage `json:"arguments"`
	}
	if err := json.Unmarshal(params, &p); err != nil {
		return "bad params: " + err.Error(), true
	}
	var args map[string]any
	_ = json.Unmarshal(p.Arguments, &args)
	str := func(k string) string {
		if v, ok := args[k].(string); ok {
			return v
		}
		return ""
	}
	num := func(k string, def float64) float64 {
		if v, ok := args[k].(float64); ok {
			return v
		}
		return def
	}

	switch p.Name {
	case "agentbus_who":
		resp, err := client.Call(r.home, true, proto.Request{Op: "who"})
		if err != nil {
			return err.Error(), true
		}
		if !resp.Ok {
			return resp.Error, true
		}
		all, _ := args["all"].(bool)
		q := searchQuery(args, str)
		filtering := q != (bus.SearchQuery{})
		if len(resp.Sessions) == 0 {
			return "no other live agent sessions", false
		}
		matched := resp.Sessions
		if filtering {
			matched = bus.MatchSessions(resp.Sessions, q)
		}
		_, idle := bus.CountWorking(matched)
		workingOnly, _ := args["working"].(bool)
		includeIdle := (all || filtering) && !workingOnly
		shown := matched
		if !includeIdle {
			shown = bus.WorkingOnly(matched)
		}
		hiddenIdle := 0
		if all {
			shown, hiddenIdle = bus.CapIdleRows(shown, bus.IdleRowCap)
		}
		var b strings.Builder
		if len(shown) == 0 {
			if filtering {
				return "no matching sessions", false
			}
			fmt.Fprintf(&b, "no session is working right now (%d idle, not a conflict)", idle)
			if !all {
				b.WriteString("; pass all=true to list them")
			}
			return b.String(), false
		}
		switch {
		case filtering:
			fmt.Fprintf(&b, "%d matching session(s):\n", len(shown))
		case all:
			fmt.Fprintf(&b, "%d session(s) alive:\n", len(shown))
		default:
			fmt.Fprintf(&b, "%d session(s) working right now:\n", len(shown))
		}
		liveRawIDs := make(map[string]bool, len(resp.Sessions))
		for _, s := range resp.Sessions {
			if raw := strings.TrimPrefix(strings.TrimSpace(s.ID), "sid:"); raw != "" {
				liveRawIDs[raw] = true
			}
		}
		for _, s := range shown {
			writeSessionLine(&b, s)
			if (all || filtering) && len(s.Delegates) > 0 {
				showAllDelegates := all || (filtering && mcpSessionMatchesSelf(s, q))
				for _, d := range s.Delegates {
					raw := strings.TrimPrefix(strings.TrimSpace(d.NativeID), "sid:")
					if raw != "" && liveRawIDs[raw] {
						continue
					}
					if !showAllDelegates && !mcpDelegateMatchesInSession(s, d, q) {
						continue
					}
					dSID := shortSID(d.NativeID)
					if dSID != "" {
						fmt.Fprintf(&b, "  ↳ @%s [swarm · via %s] (%s) · target=%s/%s\n", d.Name, s.Name, dSID, s.Name, d.Name)
					} else {
						fmt.Fprintf(&b, "  ↳ @%s [swarm · via %s] · target=%s/%s\n", d.Name, s.Name, s.Name, d.Name)
					}
				}
			}
		}
		if !includeIdle && idle > 0 {
			fmt.Fprintf(&b, "%d idle session(s) hidden (finished or waiting); pass all=true to list — a directed request wakes sessions with native push\n", idle)
		}
		if hiddenIdle > 0 {
			fmt.Fprintf(&b, "+%d older idle session(s) not shown — narrow with query / repo / sid / title / agent\n", hiddenIdle)
		}
		b.WriteString("message: agentbus_send(to=<target>, body=...) or agentbus_ask(to=<target>, body=...)")
		return b.String(), false

	case "agentbus_peers":
		resp, err := client.Call(r.home, true, proto.Request{Op: "who"})
		if err != nil {
			return err.Error(), true
		}
		if !resp.Ok {
			return resp.Error, true
		}
		all, _ := args["all"].(bool)
		cwd := strings.TrimSpace(str("cwd"))
		var repo string
		if cwd == "" {
			cwd, repo, _ = r.workspaceMeta()
		} else {
			repo = gitRepo(cwd)
		}
		selfKey := r.registeredKey
		if selfKey == "" {
			selfKey = resolveIdentity(r.getenv, r.detect, r.getpid).key
		}
		q := searchQuery(args, str)
		filtering := q != (bus.SearchQuery{})
		workingOnly, _ := args["working"].(bool)
		var self *bus.Session
		var peers []bus.Session
		for _, s := range resp.Sessions {
			if selfKey != "" && s.ID == selfKey {
				sc := s
				self = &sc
				continue
			}
			peers = append(peers, s)
		}
		if filtering {
			peers = bus.MatchSessions(peers, q)
		}
		same, sameRepo, other := classifyPeers(cwd, repo, peers)
		hidden := 0
		if !all && !(filtering && !workingOnly) {
			hidden = (len(same) - len(bus.WorkingOnly(same))) + (len(sameRepo) - len(bus.WorkingOnly(sameRepo)))
			same = bus.WorkingOnly(same)
			sameRepo = bus.WorkingOnly(sameRepo)
			other = bus.WorkingOnly(other)
		}
		hiddenIdle := 0
		if all {
			rem := bus.IdleRowCap
			var d1, d2, d3 int
			same, d1 = bus.CapIdleRows(same, rem)
			_, kept1 := bus.CountWorking(same)
			rem -= kept1
			sameRepo, d2 = bus.CapIdleRows(sameRepo, rem)
			_, kept2 := bus.CountWorking(sameRepo)
			rem -= kept2
			other, d3 = bus.CapIdleRows(other, rem)
			hiddenIdle = d1 + d2 + d3
		}
		var b strings.Builder
		if self != nil {
			line := fmt.Sprintf("you are '%s' [%s] · %s", self.Name, self.Agent, activityStr(*self))
			if self.Status != "" {
				line += fmt.Sprintf(" · %q", bus.Trunc(self.Status, 80))
			}
			b.WriteString(line + "\n")
		} else {
			b.WriteString("you are not registered on the bus yet (your first agentbus_announce joins you)\n")
		}
		fmt.Fprintf(&b, "workspace %s", cwd)
		if repo != "" {
			fmt.Fprintf(&b, " · repo %s", repo)
		}
		b.WriteByte('\n')
		if len(same) == 0 && len(sameRepo) == 0 {
			if hidden > 0 {
				fmt.Fprintf(&b, "no parallel session working in this workspace (%d idle hidden; pass all=true to list)\n", hidden)
			} else {
				b.WriteString("no parallel session working in this workspace\n")
			}
		} else {
			if len(same) > 0 {
				fmt.Fprintf(&b, "SAME WORKTREE (%d) — coordinate before editing shared files:\n", len(same))
				for _, s := range same {
					writeSessionLine(&b, s)
				}
			}
			if len(sameRepo) > 0 {
				fmt.Fprintf(&b, "SAME REPO, OTHER WORKTREE (%d):\n", len(sameRepo))
				for _, s := range sameRepo {
					writeSessionLine(&b, s)
				}
			}
		}
		if len(other) > 0 {
			fmt.Fprintf(&b, "OTHER SESSIONS (%d):\n", len(other))
			for _, s := range other {
				writeSessionLine(&b, s)
			}
		}
		if hidden > 0 && (len(same) > 0 || len(sameRepo) > 0) {
			if filtering && workingOnly {
				fmt.Fprintf(&b, "%d matching idle session(s) in this workspace hidden; omit working=true to include idle\n", hidden)
			} else {
				fmt.Fprintf(&b, "%d idle session(s) in this workspace hidden; pass all=true to list\n", hidden)
			}
		}
		if hiddenIdle > 0 {
			fmt.Fprintf(&b, "+%d older idle session(s) not shown — narrow with query / repo / sid / title / agent\n", hiddenIdle)
		}
		return strings.TrimRight(b.String(), "\n"), false

	case "agentbus_announce":
		key, err := r.sessionID()
		if err != nil {
			return err.Error(), true
		}
		resp, err := client.Call(r.home, true, proto.Request{Op: "announce", ID: key, Status: str("status")})
		if err != nil {
			return err.Error(), true
		}
		if !resp.Ok {
			return resp.Error, true
		}
		return "status of '" + resp.Name + "' published", false

	case "agentbus_state":
		key, err := r.sessionID()
		if err != nil {
			return err.Error(), true
		}
		st := strings.ToLower(strings.TrimSpace(str("state")))
		resp, err := client.Call(r.home, true, proto.Request{Op: "state", ID: key, State: st})
		if err != nil {
			return err.Error(), true
		}
		if !resp.Ok {
			return resp.Error, true
		}
		return fmt.Sprintf("'%s' is now %s", resp.Name, st), false

	case "agentbus_send":
		key, err := r.sessionID()
		if err != nil {
			return err.Error(), true
		}
		replyTo := str("reply_to")
		if replyTo == "" {
			replyTo = str("replyTo")
		}
		global, _ := args["global"].(bool)
		workingOnly, _ := args["working_only"].(bool)
		resp, err := client.Call(r.home, true, proto.Request{
			Op: "send", ID: key, To: str("to"), Body: str("body"), Kind: str("kind"), ReplyTo: replyTo, Global: global, WorkingOnly: workingOnly,
		})
		if err != nil {
			return err.Error(), true
		}
		if !resp.Ok {
			return resp.Error, true
		}
		if resp.Dup {
			return "duplicate suppressed (identical message sent moments ago)", false
		}
		skipNote := ""
		if resp.Skipped > 0 {
			skipNote = fmt.Sprintf(" (%d in other repos skipped; pass global=true to include)", resp.Skipped)
		}
		warnNote := ""
		if resp.DeliveryWarning != "" {
			warnNote = "; note: " + resp.DeliveryWarning
		}
		if resp.RelayedVia != "" {
			return fmt.Sprintf("message %s relayed to @%s via '%s' (relayed_via=%s, relayed_target=%s, %d recipient(s))%s%s; inspect acceptance with agentbus_receipt",
				resp.MsgID, resp.RelayedTarget, resp.RelayedVia, resp.RelayedVia, resp.RelayedTarget, resp.Recipients, skipNote, warnNote), false
		}
		target := resp.Peer
		if target == "" {
			target = str("to")
		}
		return fmt.Sprintf("message %s queued for '%s' (%d recipient(s))%s%s; inspect acceptance with agentbus_receipt", resp.MsgID, target, resp.Recipients, skipNote, warnNote), false

	case "agentbus_ask":
		key, err := r.sessionID()
		if err != nil {
			return err.Error(), true
		}
		wait := num("wait_seconds", float64(bus.DefaultAskWaitSeconds()))
		askKind := ""
		if u, _ := args["urgent"].(bool); u {
			askKind = bus.KindUrgent
		}
		resp, err := client.Call(r.home, true, proto.Request{
			Op: "ask", ID: key, To: str("to"), Body: str("body"), Kind: askKind,
			WaitMs: int(wait * 1000),
		})
		if err != nil {
			return err.Error(), true
		}
		if !resp.Ok {
			return resp.Error, true
		}
		target := resp.Peer
		if target == "" {
			target = str("to")
		}
		if len(resp.Messages) == 0 {
			if resp.TargetGone {
				return fmt.Sprintf("'%s' left the bus while waiting for a reply — proceed", target), false
			}
			diag := resp.DeliveryWarning
			if resp.PushError != "" {
				if diag != "" {
					diag += "; last push failed: " + resp.PushError
				} else {
					diag = "last push failed: " + resp.PushError
				}
			}
			warnNote := ""
			if diag != "" {
				warnNote = " (" + diag + ")"
			}
			if resp.RelayedVia != "" {
				if wait == 0 {
					return fmt.Sprintf("request %s relayed to @%s via '%s' (relayed_via=%s, relayed_target=%s); the reply will arrive in your context automatically%s",
						resp.MsgID, resp.RelayedTarget, resp.RelayedVia, resp.RelayedVia, resp.RelayedTarget, warnNote), false
				}
				return fmt.Sprintf("no reply from @%s (relayed_via=%s, relayed_target=%s) before timeout — the request stays queued and a late reply arrives automatically; proceed%s", resp.RelayedTarget, resp.RelayedVia, resp.RelayedTarget, warnNote), false
			}
			if wait == 0 {
				return fmt.Sprintf("request %s queued for '%s'; the reply will arrive in your context automatically — no need to poll%s", resp.MsgID, target, warnNote), false
			}
			if diag != "" {
				return fmt.Sprintf("no reply from '%s' before timeout — %s; the request stays queued and a late reply will arrive automatically, so proceed", target, diag), false
			}
			return fmt.Sprintf("no reply from '%s' before timeout — the request stays queued and a late reply will arrive in your context automatically, so proceed (the peer may be mid-task, or idle on a harness without native push)", target), false
		}
		m := resp.Messages[0]
		if resp.RelayedVia != "" {
			return fmt.Sprintf("reply from %s (relayed_via=%s, relayed_target=%s): %s", m.From, resp.RelayedVia, resp.RelayedTarget, m.Body), false
		}
		return "reply from " + m.From + ": " + m.Body, false

	case "agentbus_reply":
		key, err := r.sessionID()
		if err != nil {
			return err.Error(), true
		}
		body := str("body")
		if strings.TrimSpace(body) == "" {
			return "body is required", true
		}
		to := strings.TrimSpace(str("to"))
		replyTo := strings.TrimSpace(str("reply_to"))
		if replyTo == "" {
			replyTo = strings.TrimSpace(str("replyTo"))
		}
		if replyTo != "" {
			if to == "" {
				to = r.findSenderForMessage(key, replyTo)
				if to == "" {
					return fmt.Sprintf("could not resolve sender for reply_to %q; pass 'to' explicitly", replyTo), true
				}
			}
			resp, err := client.Call(r.home, true, proto.Request{
				Op: "send", ID: key, To: to, Body: body, Kind: bus.KindReply, ReplyTo: replyTo,
			})
			if err != nil {
				return err.Error(), true
			}
			if !resp.Ok {
				return resp.Error, true
			}
			if resp.Dup {
				return "duplicate suppressed (identical reply sent moments ago)", false
			}
			return fmt.Sprintf("reply %s sent to '%s' (reply_to=%s)", resp.MsgID, to, replyTo), false
		}
		resp, err := client.Call(r.home, true, proto.Request{
			Op: "reply", ID: key, To: to, Body: body,
		})
		if err != nil {
			return err.Error(), true
		}
		if !resp.Ok {
			return resp.Error, true
		}
		return fmt.Sprintf("reply %s sent to '%s'", resp.MsgID, resp.Peer), false

	case "agentbus_receipt":
		resp, err := client.Call(r.home, true, proto.Request{Op: "receipt", MsgID: str("message_id")})
		if err != nil {
			return err.Error(), true
		}
		if !resp.Ok {
			return resp.Error, true
		}
		if len(resp.Receipts) == 0 {
			return "no delivery receipt for " + str("message_id"), true
		}
		names := make([]string, 0, len(resp.Receipts))
		for name := range resp.Receipts {
			names = append(names, name)
		}
		sort.Strings(names)
		var b strings.Builder
		for _, name := range names {
			r := resp.Receipts[name]
			if r.Driver != "" {
				fmt.Fprintf(&b, "%s: %s (%s)", name, r.State, r.Driver)
			} else {
				fmt.Fprintf(&b, "%s: %s", name, r.State)
			}
			if r.Error != "" {
				b.WriteString(" — " + r.Error)
			}
			b.WriteByte('\n')
		}
		b.WriteString("accepted means the Harness accepted transport, not that the model processed the message")
		return b.String(), false

	case "agentbus_inbox":
		key, err := r.sessionID()
		if err != nil {
			return err.Error(), true
		}
		peek := false
		if v, ok := args["peek"].(bool); ok {
			peek = v
		}
		ack := !peek
		resp, err := client.Call(r.home, true, proto.Request{
			Op: "poll", ID: key, Ack: &ack, WaitMs: int(num("wait_seconds", 0) * 1000),
		})
		if err != nil {
			return err.Error(), true
		}
		if !resp.Ok {
			return resp.Error, true
		}
		if len(resp.Messages) == 0 {
			// Hooks deliver peer mail anyway; one glance at the newest delivered
			// message saves the re-check that followed 75 % of empty inboxes.
			text := "no new messages"
			if mine, err := client.Call(r.home, true, proto.Request{Op: "mine", ID: key}); err == nil && mine.Ok && len(mine.Mine) > 0 {
				last := mine.Mine[len(mine.Mine)-1]
				text += fmt.Sprintf(" · last delivered %s: [%s] %s→%s: %s", agoWords(time.Since(time.Unix(last.Ts, 0))), kindTag(last.Kind), last.From, last.To, bus.Trunc(last.Body, 160))
			}
			return text + "\npeer mail is injected automatically; no need to poll", false
		}
		var b strings.Builder
		for _, m := range resp.Messages {
			fmt.Fprintf(&b, "[%s] %s→%s (id=%s): %s\n", kindTag(m.Kind), m.From, m.To, m.ID, m.Body)
		}
		return b.String(), false
	}
	return "unknown tool " + p.Name, true
}

func (r *runner) findSenderForMessage(key, msgID string) string {
	if resp, err := client.Call(r.home, true, proto.Request{Op: "mine", ID: key}); err == nil && resp.Ok {
		for i := len(resp.Mine) - 1; i >= 0; i-- {
			if resp.Mine[i].ID == msgID {
				return resp.Mine[i].From
			}
		}
	}
	if resp, err := client.Call(r.home, true, proto.Request{Op: "log", N: 100}); err == nil && resp.Ok {
		for i := len(resp.Recent) - 1; i >= 0; i-- {
			if resp.Recent[i].ID == msgID {
				return resp.Recent[i].From
			}
		}
	}
	return ""
}

// searchQuery builds the roster search filter from tool arguments; the zero
// value means "no filter".
func searchQuery(args map[string]any, str func(string) string) bus.SearchQuery {
	return bus.SearchQuery{
		Query: strings.TrimSpace(str("query")),
		SID:   strings.TrimSpace(str("sid")),
		Repo:  strings.TrimSpace(str("repo")),
		Title: strings.TrimSpace(str("title")),
		Agent: strings.TrimSpace(str("agent")),
	}
}

func shortSID(id string) string {
	return bus.ShortSID(id)
}

func mcpSessionMatchesSelf(s bus.Session, q bus.SearchQuery) bool {
	self := s
	self.Delegates = nil
	return len(bus.MatchSessions([]bus.Session{self}, q)) > 0
}

func mcpDelegateMatchesInSession(s bus.Session, d bus.Delegate, q bus.SearchQuery) bool {
	cand := s
	cand.Delegates = []bus.Delegate{d}
	return len(bus.MatchSessions([]bus.Session{cand}, q)) > 0
}

func writeSessionLine(b *strings.Builder, s bus.Session) {
	name := s.Name
	if sid := shortSID(s.ID); sid != "" {
		name += " (" + sid + ")"
	}
	fmt.Fprintf(b, "- %s · %s · %s · %s", name, s.Agent, s.Cwd, activityStr(s))
	if s.Branch != "" && s.Branch != "HEAD" {
		fmt.Fprintf(b, "@%s", s.Branch)
	}
	if s.Title != "" {
		fmt.Fprintf(b, " · title=%q", s.Title)
	} else if s.NativeName != "" && !strings.EqualFold(s.NativeName, s.Name) {
		fmt.Fprintf(b, " · role=%q", s.NativeName)
	}
	if s.ParentID != "" {
		fmt.Fprintf(b, " · parent=%s", shortSID(s.ParentID))
	}
	if s.Status != "" {
		fmt.Fprintf(b, " · \"%s\"", s.Status)
	}
	b.WriteByte('\n')
}

func gitBranch(dir string) string {
	if dir == "" {
		return ""
	}
	ctx, cancel := context.WithTimeout(context.Background(), 800*time.Millisecond)
	defer cancel()
	out, err := exec.CommandContext(ctx, "git", "-C", dir, "rev-parse", "--abbrev-ref", "HEAD").Output()
	if err != nil {
		return ""
	}
	return strings.TrimSpace(string(out))
}

func gitRepo(dir string) string {
	if dir == "" {
		return ""
	}
	ctx, cancel := context.WithTimeout(context.Background(), 800*time.Millisecond)
	defer cancel()
	out, err := exec.CommandContext(ctx, "git", "-C", dir, "rev-parse", "--path-format=absolute", "--git-common-dir").Output()
	if err == nil {
		if p := strings.TrimSpace(string(out)); p != "" {
			return p
		}
	}
	ctx2, cancel2 := context.WithTimeout(context.Background(), 800*time.Millisecond)
	defer cancel2()
	out, err = exec.CommandContext(ctx2, "git", "-C", dir, "rev-parse", "--show-toplevel").Output()
	if err != nil {
		return ""
	}
	return strings.TrimSpace(string(out))
}

func samePath(a, b string) bool {
	if a == "" || b == "" {
		return false
	}
	return pathutil.Contains(a, b) || pathutil.Contains(b, a)
}

func classifyPeers(cwd, repo string, sessions []bus.Session) (same, sameRepo, other []bus.Session) {
	for _, s := range sessions {
		exact := pathutil.Equal(cwd, s.Cwd)
		switch {
		case exact || (pathutil.Equal(repo, s.Repo) && samePath(cwd, s.Cwd)):
			same = append(same, s)
		case pathutil.Equal(repo, s.Repo):
			sameRepo = append(sameRepo, s)
		default:
			other = append(other, s)
		}
	}
	return
}

func kindTag(k string) string {
	if k == "" {
		return "chat"
	}
	return k
}

func agoWords(d time.Duration) string {
	if d < 0 {
		d = 0
	}
	switch {
	case d < time.Minute:
		return fmt.Sprintf("%ds ago", int(d.Seconds()))
	case d < time.Hour:
		return fmt.Sprintf("%dm ago", int(d.Minutes()))
	default:
		return fmt.Sprintf("%dh ago", int(d.Hours()))
	}
}

func agoStr(ts int64) string {
	d := time.Since(time.Unix(ts, 0)).Truncate(time.Minute)
	switch {
	case d < time.Minute:
		return "<1m"
	case d < time.Hour:
		return fmt.Sprintf("%dm", int(d.Minutes()))
	default:
		return fmt.Sprintf("%dh", int(d.Hours()))
	}
}

// activityStr renders "working 4m" / "idle 12h": the derived turn state plus
// how long it has held. LastSeen is only a heartbeat (idle dsh sessions
// refresh it every 5s), so StateAt is the right anchor.
func activityStr(s bus.Session) string {
	label := "idle"
	if s.Working {
		label = "working"
	}
	since := s.StateAt
	if since == 0 {
		since = s.LastSeen
	}
	return label + " " + agoStr(since)
}
