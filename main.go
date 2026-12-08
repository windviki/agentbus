// agentbus is a local message bus for concurrent AI coding-agent sessions
// (claude code / zcode / kimi / dsh / ...). A tiny daemon owns unique
// session names, presence and per-session inboxes over a unix socket; hooks
// deliver messages into agent contexts with zero token cost when idle.
package main

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"flag"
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
	"github.com/windviki/agentbus/internal/mcp"
	"github.com/windviki/agentbus/internal/procinfo"
	"github.com/windviki/agentbus/internal/proto"
	"github.com/windviki/agentbus/internal/server"
	"github.com/windviki/agentbus/internal/web"
)

func main() { os.Exit(run(os.Args[1:])) }

func run(args []string) int {
	if len(args) == 0 {
		usage(os.Stderr)
		return 2
	}
	cmd, rest := args[0], args[1:]
	switch cmd {
	case "serve":
		return cmdServe(rest)
	case "stop":
		return cmdStop(rest)
	case "status":
		return cmdStatus(rest)
	case "hook":
		return cmdHook(rest)
	case "register":
		return cmdRegister(rest)
	case "who":
		return cmdWho(rest)
	case "peers":
		return cmdPeers(rest)
	case "state":
		return cmdState(rest)
	case "announce":
		return cmdAnnounce(rest)
	case "send":
		return cmdSend(rest)
	case "receipt":
		return cmdReceipt(rest)
	case "ask":
		return cmdAsk(rest)
	case "reply":
		return cmdReply(rest)
	case "notify":
		return cmdNotify(rest)
	case "primer":
		return cmdPrimer(rest)
	case "mcp":
		return cmdMcp(rest)
	case "inbox":
		return cmdInbox(rest)
	case "leave":
		return cmdLeave(rest)
	case "log":
		return cmdLog(rest)
	case "doctor":
		return cmdDoctor(rest)
	case "setup":
		return cmdSetup(rest)
	case "version", "--version", "-v":
		fmt.Println(server.Version)
		return 0
	case "help", "--help", "-h":
		usage(os.Stdout)
		return 0
	default:
		fmt.Fprintf(os.Stderr, "agentbus: unknown command %q\n\n", cmd)
		usage(os.Stderr)
		return 2
	}
}

func usage(w io.Writer) {
	fmt.Fprint(w, `agentbus — local message bus for concurrent AI agent sessions

Usage:
  agentbus hook                              # the hook entrypoint: reads hook JSON on
                                             # stdin, registers/polls/leaves, prints
                                             # hook-output JSON (nothing when idle)
  agentbus register [--name bob] [--agent A] # join manually (name auto-generated if omitted)
  agentbus who [--all] [-v|--json]           # sessions working right now (--all: idle too)
  agentbus peers [--cwd DIR] [--all] [--json] # working sessions in YOUR worktree / repo
  agentbus state working|idle                # report this session's turn state (hooks do
                                             # this automatically at turn boundaries)
  agentbus announce "fixing auth in wt-auth" # publish your status
  agentbus send <name|all> "message"         # queue a peer / broadcast message
                                             #   --kind chat|request|reply|notice|urgent
  agentbus receipt <message-id> [--json]     # per-recipient delivery acceptance
  agentbus ask <name> "question" [--wait 120] # send a request and wait for the reply
                                             #   --wait 0 returns immediately
  agentbus reply "message" [--to <name>]     # answer the latest peer message
  agentbus notify <name|all> "information"   # one-way notice (no reply expected)
  agentbus primer                            # print the session contract a harness
                                             # should load (system prompt / AGENTS.md)
  agentbus inbox [--wait 60] [--peek]        # read your messages
  agentbus leave                             # leave the bus (automatic on exit anyway)
  agentbus log [-n 20]                       # recent bus traffic (all sessions)
  agentbus mcp                               # run as a stdio MCP server (tools for
                                             # harnesses without lifecycle hooks)
  agentbus setup [--yes] [--dry-run]          # detect installed agents, then wire the
                                             # ones you pick (hooks/plugin/skill).
                                             # --agents claude,zcode,kimi,dsh,codex,antigravity
                                             # --uninstall removes agentbus wiring
  agentbus status | doctor                   # daemon state / installation checks
  agentbus serve [--detach] | stop           # daemon lifecycle (auto-spawns anyway)

Communication patterns: send (direct or broadcast via "all"), ask (request-
reply; --wait 0 is asynchronous), notify (one-way), urgent kind (wake for real
interruptions). Native push delivers during active turns where supported;
direct requests and urgent messages may wake idle sessions.

Session identity: taken from $AGENTBUS_SESSION_ID / $CLAUDE_SESSION_ID / the
hook JSON session_id, or from the owning agent process. Pass --session <key>
to override; humans without a session send as "user".

Env: AGENTBUS_HOME (default ~/.agentbus), AGENTBUS_AGENT (force agent label),
     AGENTBUS_NAME (preferred name for hook registration),
     AGENTBUS_PRIMER=0 (omit the session contract from the join summary),
     AGENTBUS_WAKE (default request = urgent + direct request; urgent; all),
     AGENTBUS_PUSH=0 (disable native push), AGENTBUS_KIMI_URL / AGENTBUS_KIMI_TOKEN
     (optional loopback Kimi Server API override),
     AGENTBUS_WEB_PORT (dashboard port, default 8787), AGENTBUS_WEB=0 (disable),
     AGENTBUS_WEB_TOKEN (require bearer token on the dashboard/A2A HTTP API).

Web dashboard: http://127.0.0.1:8787/ — behind code-server use /proxy/8787/.
A2A subset: GET /a2a/<name>/.well-known/agent-card.json, POST /a2a/<name>
with JSON-RPC message/send (text parts).
`)
}

func busHome() string {
	if h := os.Getenv("AGENTBUS_HOME"); h != "" {
		return h
	}
	h, err := os.UserHomeDir()
	if err != nil {
		h = "."
	}
	return filepath.Join(h, ".agentbus")
}

// sessionKey resolves the stable identity for session-scoped commands.
func sessionKey(explicit string) string {
	if explicit != "" {
		return explicit
	}
	if k := hookSessionKey(""); k != "" {
		return k
	}
	return ""
}

// hookSessionKey prefers env vars (cheapest), then the hook stdin payload's
// session_id, then the owning agent process. IDs are normalized to a single
// "sid:" prefix so a caller that already speaks the canonical form (for
// example the DSH plugin passing "sid:session-…") is not double-prefixed.
func hookSessionKey(stdinSid string) string {
	sidKey := func(v string) string {
		if strings.HasPrefix(v, "sid:") {
			return v
		}
		return "sid:" + v
	}
	if v := os.Getenv("AGENTBUS_SESSION_ID"); v != "" {
		return sidKey(v)
	}
	if stdinSid != "" {
		return sidKey(stdinSid)
	}
	if v := os.Getenv("CLAUDE_SESSION_ID"); v != "" {
		return sidKey(v)
	}
	// Claude Code exports this to Bash tool subprocesses (hooks receive the
	// same value as session_id). Without it, CLI calls made by the agent are
	// attributed to the human "user" because the pid fallback does not match
	// the sid-keyed registration.
	if v := os.Getenv("CLAUDE_CODE_SESSION_ID"); v != "" {
		return sidKey(v)
	}
	// Antigravity CLI exports ANTIGRAVITY_CONVERSATION_ID to run_command
	// subprocesses (matching conversationId in its hook JSON payloads).
	if v := os.Getenv("ANTIGRAVITY_CONVERSATION_ID"); v != "" {
		return sidKey(v)
	}
	if a := procinfo.Detect(); a.Pid > 0 {
		// The agent process may be known to the hooks (sid) even when this CLI
		// invocation is a plain Bash subprocess with no session env (ZCode).
		if sid := lookupPidMap(busHome(), a.Pid, a.Start); sid != "" {
			return sid
		}
		return fmt.Sprintf("pid:%d:%s", a.Pid, a.Start)
	}
	return ""
}

// pidMapPath is the per-agent-process identity file written by hook runs.
// Filename includes the process start time so a reused pid cannot inherit an
// old session.
func pidMapPath(home string, pid int, start string) string {
	return filepath.Join(home, "pidmap", fmt.Sprintf("%d-%s", pid, start))
}

// recordPidMap lets a later CLI call made from inside the agent (a Bash tool
// subprocess with no session env) recover the sid identity by walking back to
// the agent process. ZCode exposes no session variable to its Bash tool.
func recordPidMap(home, key string) {
	if !strings.HasPrefix(key, "sid:") {
		return
	}
	a := procinfo.Detect()
	cwd, _ := os.Getwd()
	recordPidMapFor(home, key, a.Pid, a.Start, cwd)
}

func pidMapScopedPath(home string, pid int, start, cwd string) string {
	if cwd == "" {
		return ""
	}
	sum := sha256.Sum256([]byte(filepath.Clean(cwd)))
	return filepath.Join(home, "pidmap", fmt.Sprintf("%d-%s.d", pid, start), fmt.Sprintf("%x", sum))
}

func recordPidMapFor(home, key string, pid int, start, cwd string) {
	if pid <= 0 || start == "" || !strings.HasPrefix(key, "sid:") {
		return
	}
	legacy := pidMapPath(home, pid, start)
	if err := os.MkdirAll(filepath.Dir(legacy), 0o700); err != nil {
		return
	}
	_ = os.WriteFile(legacy, []byte(key+"\n"), 0o600)
	// A long-lived host can multiplex several sessions over one PID. Scope the
	// authoritative mapping by workspace; the legacy file remains for old clients.
	if scoped := pidMapScopedPath(home, pid, start, cwd); scoped != "" {
		if err := os.MkdirAll(filepath.Dir(scoped), 0o700); err == nil {
			_ = os.WriteFile(scoped, []byte(key+"\n"), 0o600)
		}
	}
}

func lookupPidMap(home string, pid int, start string) string {
	cwd, _ := os.Getwd()
	return lookupPidMapFor(home, pid, start, cwd)
}

func lookupPidMapFor(home string, pid int, start, cwd string) string {
	if pid <= 0 || start == "" {
		return ""
	}
	for dir := filepath.Clean(cwd); dir != "." && dir != ""; dir = filepath.Dir(dir) {
		if key := readPidMap(pidMapScopedPath(home, pid, start, dir)); key != "" {
			return key
		}
		parent := filepath.Dir(dir)
		if parent == dir {
			break
		}
	}
	return readPidMap(pidMapPath(home, pid, start))
}

func readPidMap(path string) string {
	if path == "" {
		return ""
	}
	b, err := os.ReadFile(path)
	if err != nil {
		return ""
	}
	key := strings.TrimSpace(string(b))
	if strings.HasPrefix(key, "sid:") {
		return key
	}
	return ""
}

func detectAgent() (pid int, pidStart, label string) {
	a := procinfo.Detect()
	if a.Label == "" {
		a.Label = "unknown"
	}
	return a.Pid, a.Start, a.Label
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

// gitRepo returns the git common dir for dir, so two worktrees of the same
// repository compare equal. Empty for non-git directories.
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
	// Older git: fall back to the top-level directory.
	ctx2, cancel2 := context.WithTimeout(context.Background(), 800*time.Millisecond)
	defer cancel2()
	out, err = exec.CommandContext(ctx2, "git", "-C", dir, "rev-parse", "--show-toplevel").Output()
	if err != nil {
		return ""
	}
	return strings.TrimSpace(string(out))
}

// samePath reports whether a and b are the same directory or one contains the
// other (a session started in a subdirectory of the workspace).
func samePath(a, b string) bool {
	if a == "" || b == "" {
		return false
	}
	a, b = filepath.Clean(a), filepath.Clean(b)
	if a == b {
		return true
	}
	sep := string(os.PathSeparator)
	return strings.HasPrefix(a, b+sep) || strings.HasPrefix(b, a+sep)
}

// classifyPeers splits other sessions into same worktree, same repo (a
// different worktree), and unrelated. The caller knows its own cwd/repo.
func classifyPeers(cwd, repo string, sessions []bus.Session) (same, sameRepo, other []bus.Session) {
	for _, s := range sessions {
		exact := cwd != "" && filepath.Clean(cwd) == filepath.Clean(s.Cwd)
		switch {
		case exact || (repo != "" && s.Repo == repo && samePath(cwd, s.Cwd)):
			// Same directory, or a nested directory of the same git worktree.
			same = append(same, s)
		case repo != "" && s.Repo == repo:
			sameRepo = append(sameRepo, s)
		default:
			other = append(other, s)
		}
	}
	return
}

func newFlagSet(name string) *flag.FlagSet {
	fs := flag.NewFlagSet(name, flag.ContinueOnError)
	fs.SetOutput(io.Discard)
	return fs
}

func fail(format string, a ...any) int {
	fmt.Fprintf(os.Stderr, "agentbus: "+format+"\n", a...)
	return 1
}

// --- commands ---------------------------------------------------------------

func cmdServe(args []string) int {
	fs := newFlagSet("serve")
	detach := fs.Bool("detach", false, "spawn the daemon in the background")
	if err := fs.Parse(args); err != nil {
		return fail("bad flags: %v", err)
	}
	home := busHome()
	if *detach {
		if err := client.EnsureRunning(home); err != nil {
			return fail("%v", err)
		}
		fmt.Printf("[agentbus] daemon running at %s\n", client.SocketPath(home))
		return 0
	}
	if err := server.Run(home); err != nil {
		return fail("%v", err)
	}
	return 0
}

func cmdStop(args []string) int {
	home := busHome()
	resp, err := client.Call(home, false, proto.Request{Op: "shutdown"})
	if err != nil {
		fmt.Println("[agentbus] daemon not running")
		return 0
	}
	if !resp.Ok {
		return fail("%s", resp.Error)
	}
	// The daemon finishes writing state and removing the socket after replying;
	// wait briefly so "stop; status" never reports a ghost daemon.
	deadline := time.Now().Add(2 * time.Second)
	for client.Alive(home) && time.Now().Before(deadline) {
		time.Sleep(50 * time.Millisecond)
	}
	fmt.Println("[agentbus] daemon stopped")
	return 0
}

func cmdStatus(args []string) int {
	fs := newFlagSet("status")
	asJSON := fs.Bool("json", false, "")
	if err := fs.Parse(args); err != nil {
		return fail("bad flags: %v", err)
	}
	home := busHome()
	resp, err := client.Call(home, false, proto.Request{Op: "status"})
	if err != nil {
		fmt.Printf("[agentbus] daemon not running (%s) — start with: agentbus serve --detach\n", client.SocketPath(home))
		return 1
	}
	if *asJSON {
		printJSON(resp)
		return 0
	}
	working, idle := bus.CountWorking(resp.Sessions)
	fmt.Printf("[agentbus] daemon %s up %s · %d working · %d idle · home %s\n",
		resp.Version, dur(time.Duration(resp.Uptime)*time.Second), working, idle, home)
	if resp.WebAddr != "" {
		fmt.Printf("[agentbus] web: http://%s/ (code-server: /proxy/%s/)\n",
			resp.WebAddr, strings.TrimPrefix(resp.WebAddr, "127.0.0.1:"))
	}
	for _, s := range bus.WorkingOnly(resp.Sessions) {
		fmt.Printf("  %s\n", rosterLine(s))
	}
	if idle > 0 {
		fmt.Printf("  (+%d idle: agentbus who --all)\n", idle)
	}
	return 0
}

// kimiRosterMarker is a per-session marker so Kimi's first prompt gets the
// roster exactly once (Kimi ignores SessionStart stdout).
func kimiRosterMarker(home, key string) string {
	sum := sha256.Sum256([]byte(key))
	return filepath.Join(home, "roster", fmt.Sprintf("%x", sum))
}

func kimiFirstRoster(home, key, cwd string) {
	marker := kimiRosterMarker(home, key)
	if _, err := os.Stat(marker); err == nil {
		return
	}
	if cwd == "" {
		cwd, _ = os.Getwd()
	}
	pid, pidStart, label := detectAgent()
	repo := gitRepo(cwd)
	resp, err := client.Call(home, true, proto.Request{
		Op: "register", ID: key, Want: os.Getenv("AGENTBUS_NAME"), Agent: label, Cwd: cwd,
		Repo: repo, Branch: gitBranch(cwd), Pid: pid, PidStart: pidStart,
	})
	if err != nil || !resp.Ok {
		return
	}
	fmt.Print(joinSummary(resp, cwd, repo))
	_ = os.MkdirAll(filepath.Dir(marker), 0o700)
	_ = os.WriteFile(marker, []byte("1\n"), 0o600)
}

type hookInput struct {
	EventName          string   `json:"hook_event_name"`
	SessionID          string   `json:"session_id"`
	Cwd                string   `json:"cwd"`
	ClientType         string   `json:"client_type"`
	AgentState         string   `json:"agentbus_state"`
	WaitMs             int      `json:"wait_ms"`
	AgyEventName       string   `json:"hookEventName"`
	ConversationID     string   `json:"conversationId"`
	WorkspacePaths     []string `json:"workspacePaths"`
	TerminationReason  string   `json:"terminationReason"`
	ContinuationActive bool     `json:"continuationActive"`
}

func nativeDeliveryForHook(h hookInput) *proto.Delivery {
	if os.Getenv("AGENTBUS_PUSH") == "0" {
		return nil
	}
	if h.ClientType == "kimi_code_cli" {
		return &proto.Delivery{Driver: "kimi", Address: os.Getenv("AGENTBUS_KIMI_URL"), NativeID: h.SessionID, Wake: wakeMode(), Token: os.Getenv("AGENTBUS_KIMI_TOKEN")}
	}
	if address := os.Getenv("CLAUDE_CODE_MESSAGING_SOCKET"); address != "" {
		return &proto.Delivery{
			Driver: "claude", Address: address, NativeID: h.SessionID, Wake: wakeMode(),
			Token: os.Getenv("CLAUDE_CODE_MESSAGING_TOKEN"),
		}
	}
	return nil
}

// cmdHook is the single hook entrypoint wired into agent configs. It must
// never break the host session: all failures exit 0 silently (logged to
// $AGENTBUS_HOME/hook.log).
func cmdHook(args []string) int {
	in, _ := io.ReadAll(os.Stdin)
	var h hookInput
	_ = json.Unmarshal(in, &h)
	// Antigravity (agy) hooks send camelCase protojson fields (hookEventName,
	// conversationId, workspacePaths) and expect injectSteps / decision=continue.
	agy := h.EventName == "" && (h.AgyEventName != "" || h.ConversationID != "")
	eventName := h.EventName
	if eventName == "" {
		eventName = h.AgyEventName
	}
	stdinSid := h.SessionID
	if stdinSid == "" {
		stdinSid = h.ConversationID
	}
	cwd := h.Cwd
	if cwd == "" && len(h.WorkspacePaths) > 0 {
		cwd = h.WorkspacePaths[0]
	}
	agyEmpty := func() int {
		if agy {
			fmt.Println("{}")
		}
		return 0
	}
	home := busHome()
	key := hookSessionKey(stdinSid)
	if key == "" {
		return agyEmpty() // not called from inside an agent session
	}
	recordPidMap(home, key)
	// Kimi's hook contract differs from Claude Code / ZCode: plain stdout is
	// appended to the model context, and Stop blocks by exiting 2 with the
	// reason on stderr (no JSON envelope).
	kimi := h.ClientType == "kimi_code_cli"
	native := nativeDeliveryForHook(h)
	asyncWatch := len(args) == 1 && args[0] == "--async-watch"
	if asyncWatch {
		if eventName != "UserPromptSubmit" {
			return 0
		}
		msgs := pollForHook(home, key, bus.StateWorking, hookPollOptions{waitMs: 540000, activeOnly: true, cwd: cwd})
		if len(msgs) > 0 {
			fmt.Print(hookContextJSON(eventName, incomingText(msgs)))
		}
		return 0
	}
	switch eventName {
	case "SessionStart":
		pid, pidStart, label := detectAgent()
		if agy && label == "unknown" {
			label = "antigravity"
		}
		if cwd == "" {
			cwd, _ = os.Getwd()
		}
		resp, err := client.Call(home, true, proto.Request{
			Op: "register", ID: key, Want: os.Getenv("AGENTBUS_NAME"), Agent: label, Cwd: cwd,
			Repo: gitRepo(cwd), Branch: gitBranch(cwd), Pid: pid, PidStart: pidStart, Delivery: native,
			// A freshly started session sits at the prompt until its first
			// prompt arrives; that is idle, not "in progress".
			State: bus.StateIdle,
		})
		if err != nil || !resp.Ok {
			hookFail(home, err, resp)
			return agyEmpty()
		}
		if agy {
			fmt.Print(agyInjectJSON(joinSummary(resp, cwd, gitRepo(cwd))))
		} else if !kimi {
			fmt.Print(hookContextJSON("SessionStart", joinSummary(resp, cwd, gitRepo(cwd))))
		}
	case "UserPromptSubmit":
		if kimi {
			kimiFirstRoster(home, key, cwd)
		}
		if msgs := pollForHook(home, key, bus.StateWorking, hookPollOptions{delivery: native, cwd: cwd}); len(msgs) > 0 {
			if kimi {
				fmt.Print(incomingText(msgs))
			} else {
				fmt.Print(hookContextJSON(eventName, incomingText(msgs)))
			}
		}
	case "PreInvocation", "PostInvocation":
		if msgs := pollForHook(home, key, bus.StateWorking, hookPollOptions{delivery: native, agent: hookAgent(agy), cwd: cwd}); len(msgs) > 0 {
			if agy {
				fmt.Print(agyInjectJSON(incomingText(msgs)))
			} else {
				fmt.Print(hookContextJSON(eventName, incomingText(msgs)))
			}
		} else {
			return agyEmpty()
		}
	case "PreToolUse", "PostToolUse", "PostToolUseFailure", "PostToolBatch":
		// Kimi treats tool events as observation-only: refresh presence and the
		// native delivery endpoint without consuming mail that stdout cannot show.
		if kimi {
			peek := false
			_, _ = client.Call(home, true, proto.Request{Op: "poll", ID: key, Ack: &peek, State: bus.StateWorking, Delivery: native})
			return 0
		}
		if agy {
			// Antigravity tool hooks cannot inject context; PreInvocation handles
			// mid-turn delivery before every model call.
			peek := false
			_, _ = client.Call(home, true, proto.Request{Op: "poll", ID: key, Ack: &peek, State: bus.StateWorking, Delivery: native})
			return agyEmpty()
		}
		if msgs := pollForHook(home, key, bus.StateWorking, hookPollOptions{delivery: native}); len(msgs) > 0 {
			fmt.Print(hookContextJSON(eventName, incomingText(msgs)))
		}
	case "TurnStarted":
		peek := false
		_, _ = client.Call(home, true, proto.Request{Op: "poll", ID: key, Ack: &peek, State: bus.StateWorking, Delivery: native})
	case "SessionHeartbeat":
		peek := false
		_, _ = client.Call(home, true, proto.Request{Op: "poll", ID: key, Ack: &peek, Delivery: native})
	case "Watch":
		state := h.AgentState
		if state != bus.StateIdle {
			state = bus.StateWorking
		}
		waitMs := h.WaitMs
		if waitMs <= 0 || waitMs > 55000 {
			waitMs = 30000
		}
		take := true
		resp, err := client.Call(home, true, proto.Request{
			Op: "poll", ID: key, Ack: &take, State: state, WaitMs: waitMs, WakeOnly: state == bus.StateIdle, WakePolicy: wakeMode(), ActiveOnly: state == bus.StateWorking,
		})
		if err != nil || !resp.Ok || len(resp.Messages) == 0 {
			return 0
		}
		text := incomingText(resp.Messages)
		if state == bus.StateIdle {
			text = stopReason(resp.Messages)
		}
		fmt.Print(stopBlockJSON(text))
	case "StopFailure", "Interrupt":
		peek := false
		_, _ = client.Call(home, true, proto.Request{Op: "poll", ID: key, Ack: &peek, State: bus.StateIdle, Delivery: native})
	case "Stop":
		// The turn is ending: report idle first (a Stop from the DSH idle
		// poller re-asserts it every few seconds), then apply the delivery
		// ladder. An idle session is woken by urgent messages and by requests
		// addressed directly to it (a question needs an answer).
		// AGENTBUS_WAKE=urgent restores the old urgent-only ladder;
		// AGENTBUS_WAKE=all wakes on anything. Peek first so messages that do
		// not qualify stay queued for the next natural boundary.
		peek := false
		resp, err := client.Call(home, true, proto.Request{Op: "poll", ID: key, Ack: &peek, State: bus.StateIdle, Delivery: native})
		if err != nil || !resp.Ok || len(resp.Messages) == 0 {
			return agyEmpty()
		}
		if agy && isAgyNonContinuableStop(h.TerminationReason) {
			return agyEmpty()
		}
		if !shouldWakeIdle(resp.Messages, resp.Name) {
			return agyEmpty()
		}
		take := true
		resp, err = client.Call(home, true, proto.Request{Op: "poll", ID: key, Ack: &take, Delivery: native})
		if err != nil || !resp.Ok || len(resp.Messages) == 0 {
			return agyEmpty()
		}
		if kimi {
			fmt.Fprint(os.Stderr, stopReason(resp.Messages))
			return 2
		}
		if agy {
			fmt.Print(agyStopContinueJSON(stopReason(resp.Messages)))
			return 0
		}
		fmt.Print(stopBlockJSON(stopReason(resp.Messages)))
	case "SessionEnd":
		if kimi {
			_ = os.Remove(kimiRosterMarker(home, key))
		}
		_, _ = client.Call(home, true, proto.Request{Op: "leave", ID: key})
	default:
		return agyEmpty()
	}
	return 0
}

func isAgyNonContinuableStop(reason string) bool {
	switch reason {
	case "USER_CANCELED", "ERROR", "MAX_INVOCATIONS", "MAX_FORCED_INVOCATIONS", "MAX_TOKEN_BUDGET_EXCEEDED":
		return true
	default:
		return false
	}
}

// wakeMode interprets AGENTBUS_WAKE. Default ("request") wakes an idle session
// for urgent messages and direct requests; "urgent" keeps the old urgent-only
// behavioural; "all" wakes for any message.
func wakeMode() string {
	switch mode := strings.ToLower(strings.TrimSpace(os.Getenv("AGENTBUS_WAKE"))); mode {
	case "urgent":
		return "urgent"
	case "all":
		return "all"
	default:
		return "request"
	}
}

// shouldWakeIdle decides whether the Stop hook may interrupt an idle session.
// Keep the policy in one place: the hook calls it, and the injected text
// (stopReason / incomingText) explains exactly what the model should do.
func shouldWakeIdle(msgs []bus.Msg, name string) bool {
	switch wakeMode() {
	case "all":
		return len(msgs) > 0
	case "urgent":
		return bus.HasUrgent(msgs)
	default:
		return bus.WakesIdle(msgs, name)
	}
}

type hookPollOptions struct {
	delivery   *proto.Delivery
	waitMs     int
	wakeOnly   bool
	activeOnly bool
	// agent / cwd describe the session for the register a forgotten one needs
	agent string
	cwd   string
}

// pollForHook polls once and reports the turn state in the same round-trip;
// if the daemon forgot us (state wiped), it silently re-registers and retries.
// The re-register hands back the join summary with the mail, because a
// session the bus did not know never got it from a SessionStart.
func pollForHook(home, key, state string, options ...hookPollOptions) []bus.Msg {
	var opt hookPollOptions
	if len(options) > 0 {
		opt = options[0]
	}
	req := proto.Request{
		Op: "poll", ID: key, State: state, Delivery: opt.delivery,
		WaitMs: opt.waitMs, WakeOnly: opt.wakeOnly, ActiveOnly: opt.activeOnly,
	}
	resp, err := client.Call(home, true, req)
	if err != nil {
		hookFail(home, err, resp)
		return nil
	}
	if resp.Ok {
		return resp.Messages
	}
	if strings.Contains(resp.Error, "unknown session") {
		if reg := registerForgotten(home, key, state, opt.cwd, opt.agent, opt.delivery); reg != nil {
			if resp, err = client.Call(home, true, req); err == nil && resp.Ok {
				return append([]bus.Msg{joinMsg(*reg, opt.cwd)}, resp.Messages...)
			}
		}
		return nil
	}
	hookFail(home, nil, resp)
	return nil
}

// registerForgotten brings a session online when the bus does not know it:
// its SessionStart hook never ran (plugin installed mid-session, a stale
// binary earlier on PATH, a hook that timed out) or the bus state was wiped.
// Every later hook and CLI call of such a session fails with "unknown
// session", so without this it stays offline until it is restarted. *agent*
// names the harness when the caller already knows it; empty means detect it.
func registerForgotten(home, key, state, cwd, agent string, delivery *proto.Delivery) *proto.Response {
	if cwd == "" {
		cwd, _ = os.Getwd()
	}
	pid, pidStart, label := detectAgent()
	if agent != "" {
		label = agent
	}
	reg, err := client.Call(home, true, proto.Request{
		Op: "register", ID: key, Want: os.Getenv("AGENTBUS_NAME"), Agent: label,
		Cwd: cwd, Repo: gitRepo(cwd), Branch: gitBranch(cwd),
		Pid: pid, PidStart: pidStart, State: state, Delivery: delivery,
	})
	if err != nil || !reg.Ok {
		return nil
	}
	return &reg
}

// joinMsg wraps the join summary as a notice so a session registered late
// meets the same contract a SessionStart hands out.
func joinMsg(resp proto.Response, cwd string) bus.Msg {
	return bus.Msg{
		From: "agentbus", To: resp.Name, Kind: bus.KindNotice, Ts: time.Now().Unix(),
		Body: joinSummary(resp, cwd, gitRepo(cwd)),
	}
}

// hookAgent is the harness label for a hook payload that already identifies
// itself as Antigravity's, so the label does not depend on what a walk up the
// process tree finds.
func hookAgent(agy bool) string {
	if agy {
		return "antigravity"
	}
	return ""
}

// agySession reports whether the identity comes from Antigravity's own
// environment: the CLI exports ANTIGRAVITY_CONVERSATION_ID to every
// run_command subprocess, which is what lets an agy session that missed its
// SessionStart hook be recovered from inside the session.
func agySession(key string) bool {
	return key != "" && key == "sid:"+os.Getenv("ANTIGRAVITY_CONVERSATION_ID")
}

// callAs sends a session-scoped request. When the bus does not know an
// Antigravity session yet, it is registered and the request sent again, so
// announce / reply / inbox work before the session's next hook runs.
func callAs(key string, req proto.Request) (proto.Response, error) {
	home := busHome()
	resp, err := client.Call(home, true, req)
	if err != nil || resp.Ok || !agySession(key) || !strings.Contains(resp.Error, "unknown session") {
		return resp, err
	}
	if registerForgotten(home, key, "", "", "antigravity", nil) == nil {
		return resp, err
	}
	return client.Call(home, true, req)
}

// ensureAgy registers an unknown Antigravity session ahead of a request that
// would not fail without it: a send from an unregistered id goes out under
// the human's name instead of the session's.
func ensureAgy(key string) {
	if !agySession(key) {
		return
	}
	home := busHome()
	peek := false
	resp, err := client.Call(home, true, proto.Request{Op: "poll", ID: key, Ack: &peek})
	if err == nil && !resp.Ok && strings.Contains(resp.Error, "unknown session") {
		registerForgotten(home, key, "", "", "antigravity", nil)
	}
}

func hookFail(home string, err error, resp proto.Response) {
	msg := ""
	if err != nil {
		msg = err.Error()
	}
	if resp.Error != "" {
		msg = resp.Error
	}
	if msg == "" {
		return
	}
	f, e := os.OpenFile(filepath.Join(home, "hook.log"), os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o600)
	if e != nil {
		return
	}
	defer f.Close()
	fmt.Fprintf(f, "%s %s\n", time.Now().Format(time.RFC3339), msg)
}

func cmdRegister(args []string) int {
	fs := newFlagSet("register")
	name := fs.String("name", "", "requested session name (auto-generated when omitted)")
	agent := fs.String("agent", "", "agent label, e.g. claude-code, zcode, kimi, dsh, codex")
	session := fs.String("session", "", "session key override")
	cwdF := fs.String("cwd", "", "working directory (default: $PWD)")
	pidF := fs.Int("pid", 0, "override agent pid (testing)")
	pidStart := fs.String("pid-start", "", "override agent pid starttime (testing)")
	printName := fs.Bool("print-name", false, "print only the resolved name (for scripts)")
	asJSON := fs.Bool("json", false, "")
	if err := fs.Parse(args); err != nil {
		return fail("bad flags: %v", err)
	}
	key := sessionKey(*session)
	if key == "" {
		return fail("no agent session detected; run inside an agent session or pass --session <key>")
	}
	pid, pstart, label := detectAgent()
	if *pidF != 0 {
		pid, pstart = *pidF, *pidStart
	}
	if *agent != "" {
		label = *agent
	}
	cwd := *cwdF
	if cwd == "" {
		cwd, _ = os.Getwd()
	}
	resp, err := client.Call(busHome(), true, proto.Request{
		Op: "register", ID: key, Want: *name, Agent: label, Cwd: cwd,
		Repo: gitRepo(cwd), Branch: gitBranch(cwd), Pid: pid, PidStart: pstart,
	})
	if err != nil {
		return fail("%v", err)
	}
	if !resp.Ok {
		return fail("%s", resp.Error)
	}
	if *printName {
		fmt.Println(resp.Name)
		return 0
	}
	if *asJSON {
		printJSON(resp)
		return 0
	}
	fmt.Print(joinSummary(resp, cwd, gitRepo(cwd)))
	return 0
}

func cmdWho(args []string) int {
	fs := newFlagSet("who")
	verbose := fs.Bool("v", false, "")
	verbose2 := fs.Bool("verbose", false, "")
	asJSON := fs.Bool("json", false, "")
	all := fs.Bool("all", false, "include idle sessions (alive but not inside a turn)")
	if err := fs.Parse(args); err != nil {
		return fail("bad flags: %v", err)
	}
	resp, err := client.Call(busHome(), true, proto.Request{Op: "who"})
	if err != nil {
		return fail("%v", err)
	}
	if !resp.Ok {
		return fail("%s", resp.Error)
	}
	// --json stays the machine view of the whole bus; the per-session working
	// flag lets a caller filter. The human/agent table defaults to work in
	// progress, because a finished session is not a conflict.
	if *asJSON {
		printJSON(resp)
		return 0
	}
	if len(resp.Sessions) == 0 {
		fmt.Println("[agentbus] no live agent sessions (just you)")
		return 0
	}
	working, idle := bus.CountWorking(resp.Sessions)
	sessions := resp.Sessions
	if !*all {
		sessions = bus.WorkingOnly(sessions)
	} else {
		// Full view: work in progress first, then idle sessions.
		ordered := bus.WorkingOnly(resp.Sessions)
		for _, s := range resp.Sessions {
			if !s.Working {
				ordered = append(ordered, s)
			}
		}
		sessions = ordered
	}
	if len(sessions) > 0 {
		printRoster(sessions, *verbose || *verbose2)
	}
	switch {
	case *all:
		if idle > 0 {
			fmt.Println("[agentbus] idle sessions are not working now; a directed request wakes sessions with native push")
		}
	case working == 0:
		fmt.Printf("[agentbus] no session is working right now (%d idle, not a conflict) — agentbus who --all to list\n", idle)
	case idle > 0:
		fmt.Printf("[agentbus] %d idle session(s) hidden (finished or waiting) — agentbus who --all\n", idle)
	}
	return 0
}

// cmdPeers shows only the sessions that matter for conflict avoidance: the
// same worktree, then other worktrees of the same repo, then everyone else.
// By default it lists only sessions currently working; --all adds idle ones.
func cmdPeers(args []string) int {
	fs := newFlagSet("peers")
	cwdF := fs.String("cwd", "", "workspace directory (default: $PWD)")
	asJSON := fs.Bool("json", false, "")
	all := fs.Bool("all", false, "include idle sessions (alive but not inside a turn)")
	if err := fs.Parse(args); err != nil {
		return fail("bad flags: %v", err)
	}
	cwd := *cwdF
	if cwd == "" {
		cwd, _ = os.Getwd()
	}
	resp, err := client.Call(busHome(), true, proto.Request{Op: "who"})
	if err != nil {
		return fail("%v", err)
	}
	if !resp.Ok {
		return fail("%s", resp.Error)
	}
	key := sessionKey("")
	var sessions []bus.Session
	for _, s := range resp.Sessions {
		if key != "" && s.ID == key {
			continue
		}
		sessions = append(sessions, s)
	}
	for i := range sessions {
		if sessions[i].Repo == "" && sessions[i].Cwd != "" {
			sessions[i].Repo = gitRepo(sessions[i].Cwd)
		}
	}
	repo := gitRepo(cwd)
	same, sameRepo, other := classifyPeers(cwd, repo, sessions)
	// The machine view keeps every peer, with the working flag on each
	// session; callers can filter by it. The human table below defaults to
	// working sessions.
	if *asJSON {
		printJSON(map[string]any{
			"cwd": cwd, "repo": repo,
			"same_worktree": same, "same_repo": sameRepo, "other": other,
		})
		return 0
	}
	hidden := 0
	if !*all {
		hidden = len(same) - len(bus.WorkingOnly(same))
		same = bus.WorkingOnly(same)
		sameRepo = bus.WorkingOnly(sameRepo)
		other = bus.WorkingOnly(other)
	}
	fmt.Printf("[agentbus] workspace %s%s\n", tilde(cwd), func() string {
		if repo != "" {
			return " · repo " + tilde(repo)
		}
		return ""
	}())
	if len(same) == 0 && len(sameRepo) == 0 {
		if hidden > 0 {
			fmt.Printf("[agentbus] no parallel session working in this workspace (%d idle) — agentbus peers --all\n", hidden)
		} else {
			fmt.Println("[agentbus] no parallel session working in this workspace")
		}
	} else {
		if len(same) > 0 {
			fmt.Printf("SAME WORKTREE (%d) — coordinate before editing shared files\n", len(same))
			printRoster(same, false)
		}
		if len(sameRepo) > 0 {
			fmt.Printf("SAME REPO, OTHER WORKTREE (%d)\n", len(sameRepo))
			printRoster(sameRepo, false)
		}
	}
	if len(other) > 0 {
		fmt.Printf("OTHER WORKING SESSIONS (%d)\n", len(other))
		printRoster(other, false)
	}
	if hidden > 0 {
		fmt.Printf("[agentbus] %d idle session(s) in this workspace hidden (finished or waiting) — agentbus peers --all\n", hidden)
	}
	return 0
}

// cmdState reports the calling session's turn state for integrations that do
// not run the hook entrypoint. Hooks do this automatically, so agents rarely
// need it.
func cmdState(args []string) int {
	fs := newFlagSet("state")
	session := fs.String("session", "", "session key override")
	if err := fs.Parse(args); err != nil {
		return fail("bad flags: %v", err)
	}
	if fs.NArg() < 1 {
		return fail("usage: agentbus state working|idle")
	}
	key := sessionKey(*session)
	if key == "" {
		return fail("no agent session detected; run inside an agent session or pass --session <key>")
	}
	state := strings.ToLower(strings.TrimSpace(fs.Arg(0)))
	resp, err := callAs(key, proto.Request{Op: "state", ID: key, State: state})
	if err != nil {
		return fail("%v", err)
	}
	if !resp.Ok {
		return fail("%s", resp.Error)
	}
	fmt.Printf("[agentbus] '%s' is now %s\n", resp.Name, state)
	return 0
}

func cmdAnnounce(args []string) int {
	fs := newFlagSet("announce")
	session := fs.String("session", "", "session key override")
	if err := fs.Parse(args); err != nil {
		return fail("bad flags: %v", err)
	}
	if fs.NArg() < 1 {
		return fail("usage: agentbus announce \"<what you're doing>\"")
	}
	key := sessionKey(*session)
	if key == "" {
		return fail("no agent session detected; run inside an agent session or pass --session <key>")
	}
	status := strings.Join(fs.Args(), " ")
	resp, err := callAs(key, proto.Request{Op: "announce", ID: key, Status: status})
	if err != nil {
		return fail("%v", err)
	}
	if !resp.Ok {
		return fail("%s", resp.Error)
	}
	fmt.Printf("[agentbus] status of '%s' set to: %s\n", resp.Name, truncFor(status, 80))
	return 0
}

// guardBody rejects a body that starts with "--". Go's flag package stops
// parsing at the first positional argument, so `send bob "hi" --kind reply`
// would silently fold the flag into the message body. Fail loudly instead.
func guardBody(body string) error {
	if strings.HasPrefix(strings.TrimSpace(body), "--") {
		return fmt.Errorf(`message must not start with "--" — put flags before the recipient, e.g. agentbus send --kind reply bob "text"`)
	}
	return nil
}

func cmdSend(args []string) int {
	fs := newFlagSet("send")
	session := fs.String("session", "", "session key override")
	from := fs.String("from", "", "sender name override (humans default to \"user\")")
	kind := fs.String("kind", "chat", "chat|request|reply|notice|urgent")
	kindAlias := fs.String("type", "", "alias for --kind")
	replyTo := fs.String("reply-to", "", "messageId this replies to")
	asJSON := fs.Bool("json", false, "")
	if err := fs.Parse(args); err != nil {
		return fail("bad flags: %v", err)
	}
	if fs.NArg() < 2 {
		return fail("usage: agentbus send <name|all> \"message\"")
	}
	if *kindAlias != "" {
		*kind = *kindAlias
	}
	to, body := fs.Arg(0), strings.Join(fs.Args()[1:], " ")
	if err := guardBody(body); err != nil {
		return fail("%v", err)
	}
	req := proto.Request{Op: "send", To: to, Body: body, Kind: *kind, ReplyTo: *replyTo}
	if key := sessionKey(*session); key != "" {
		ensureAgy(key)
		req.ID = key
	} else if *from != "" {
		req.From = *from
	}
	resp, err := client.Call(busHome(), true, req)
	if err != nil {
		return fail("%v", err)
	}
	if !resp.Ok {
		return fail("%s", resp.Error)
	}
	if *asJSON {
		printJSON(resp)
		return 0
	}
	switch {
	case resp.Dup:
		fmt.Println("[agentbus] identical message sent moments ago — suppressed")
	case to == "all" || to == "#all":
		if strings.EqualFold(*kind, "request") {
			fmt.Printf("[agentbus] broadcast request queued for %d session(s) — replies are optional and it will not wake idle sessions\n", resp.Recipients)
		} else {
			fmt.Printf("[agentbus] broadcast queued for %d session(s)\n", resp.Recipients)
		}
	case strings.EqualFold(*kind, "request"):
		fmt.Printf("[agentbus] request %s queued for '%s' (a reply is expected; native push wakes an idle peer when available)\n", resp.MsgID, strings.ToLower(to))
	default:
		fmt.Printf("[agentbus] message %s queued for '%s'\n", resp.MsgID, strings.ToLower(to))
	}
	return 0
}

func cmdReceipt(args []string) int {
	fs := newFlagSet("receipt")
	asJSON := fs.Bool("json", false, "")
	if err := fs.Parse(args); err != nil {
		return fail("bad flags: %v", err)
	}
	if fs.NArg() != 1 {
		return fail("usage: agentbus receipt <message-id> [--json]")
	}
	resp, err := client.Call(busHome(), true, proto.Request{Op: "receipt", MsgID: fs.Arg(0)})
	if err != nil {
		return fail("%v", err)
	}
	if !resp.Ok {
		return fail("%s", resp.Error)
	}
	if *asJSON {
		printJSON(resp)
		return 0
	}
	if len(resp.Receipts) == 0 {
		return fail("no delivery receipt for %s", fs.Arg(0))
	}
	names := make([]string, 0, len(resp.Receipts))
	for name := range resp.Receipts {
		names = append(names, name)
	}
	sort.Strings(names)
	for _, name := range names {
		r := resp.Receipts[name]
		fmt.Printf("%s\t%s\t%s", name, r.State, time.Unix(r.UpdatedAt, 0).Format(time.RFC3339))
		if r.Driver != "" {
			fmt.Printf("\t%s", r.Driver)
		}
		if r.Error != "" {
			fmt.Printf("\t%s", r.Error)
		}
		fmt.Println()
	}
	return 0
}

// cmdAsk: request-reply. Sends kind=request and blocks (long-poll) for the
// peer's answer, which is printed and thereby consumed (no double delivery).
func cmdAsk(args []string) int {
	fs := newFlagSet("ask")
	session := fs.String("session", "", "session key override")
	waitS := fs.Int("wait", 120, "seconds to wait for the reply")
	if err := fs.Parse(args); err != nil {
		return fail("bad flags: %v", err)
	}
	if fs.NArg() < 2 {
		return fail("usage: agentbus ask <name> \"question\"")
	}
	if *waitS < 0 {
		return fail("--wait must be >= 0")
	}
	key := sessionKey(*session)
	if key == "" {
		return fail("no agent session detected; run inside an agent session or pass --session <key>")
	}
	to, body := fs.Arg(0), strings.Join(fs.Args()[1:], " ")
	if err := guardBody(body); err != nil {
		return fail("%v", err)
	}
	resp, err := callAs(key, proto.Request{
		Op: "ask", ID: key, To: to, Body: body, WaitMs: *waitS * 1000,
	})
	if err != nil {
		return fail("%v", err)
	}
	if !resp.Ok {
		return fail("%s", resp.Error)
	}
	if len(resp.Messages) == 0 {
		if *waitS == 0 {
			fmt.Printf("[agentbus] request %s queued for '%s'; the reply will arrive asynchronously (agentbus inbox --peek, or receipt %s)\n", resp.MsgID, strings.ToLower(to), resp.MsgID)
			return 0
		}
		fmt.Printf("[agentbus] no reply from '%s' within %ds — the request stays queued; a directed request wakes an idle peer when its harness supports push, so it may be busy or not running hooks. Check `agentbus who`, then carry on and read any late answer with `agentbus inbox --peek`.\n",
			strings.ToLower(to), *waitS)
		return 1
	}
	m := resp.Messages[0]
	fmt.Printf("[agentbus] reply from %s:\n%s\n", m.From, m.Body)
	return 0
}

// cmdReply: answer the most recent peer message (kind=reply with replyTo set),
// so agents do not need to track message ids themselves.
func cmdReply(args []string) int {
	fs := newFlagSet("reply")
	session := fs.String("session", "", "session key override")
	to := fs.String("to", "", "reply to this peer (default: the most recent peer message)")
	if err := fs.Parse(args); err != nil {
		return fail("bad flags: %v", err)
	}
	if fs.NArg() < 1 {
		return fail("usage: agentbus reply \"message\" [--to <name>]")
	}
	key := sessionKey(*session)
	if key == "" {
		return fail("no agent session detected; run inside an agent session or pass --session <key>")
	}
	body := strings.Join(fs.Args(), " ")
	if err := guardBody(body); err != nil {
		return fail("%v", err)
	}
	resp, err := callAs(key, proto.Request{Op: "reply", ID: key, To: *to, Body: body})
	if err != nil {
		return fail("%v", err)
	}
	if !resp.Ok {
		return fail("%s", resp.Error)
	}
	fmt.Printf("[agentbus] replied to %s\n", resp.Peer)
	return 0
}

// cmdPrimer prints the session contract for harnesses that can load it into a
// system prompt / AGENTS.md instead of relying on hook injection.
func cmdPrimer(args []string) int {
	fmt.Print(primerText())
	return 0
}

// cmdNotify: one-way notice (kind=notice) — delivered at the next natural
// boundary, never wakes an idle session, no reply expected.
func cmdNotify(args []string) int {
	fs := newFlagSet("notify")
	session := fs.String("session", "", "session key override")
	from := fs.String("from", "", "sender name override")
	if err := fs.Parse(args); err != nil {
		return fail("bad flags: %v", err)
	}
	if fs.NArg() < 2 {
		return fail("usage: agentbus notify <name|all> \"information\"")
	}
	to, body := fs.Arg(0), strings.Join(fs.Args()[1:], " ")
	if err := guardBody(body); err != nil {
		return fail("%v", err)
	}
	req := proto.Request{Op: "send", To: to, Body: body, Kind: "notice"}
	if key := sessionKey(*session); key != "" {
		ensureAgy(key)
		req.ID = key
	} else if *from != "" {
		req.From = *from
	}
	resp, err := client.Call(busHome(), true, req)
	if err != nil {
		return fail("%v", err)
	}
	if !resp.Ok {
		return fail("%s", resp.Error)
	}
	fmt.Printf("[agentbus] notice queued for %d session(s)\n", resp.Recipients)
	return 0
}

// cmdMcp runs agentbus as a stdio MCP server for harnesses without lifecycle
// hooks or native delivery.
func cmdMcp(args []string) int {
	if err := mcp.Run(); err != nil {
		return fail("mcp: %v", err)
	}
	return 0
}

func cmdInbox(args []string) int {
	fs := newFlagSet("inbox")
	session := fs.String("session", "", "session key override")
	waitS := fs.Int("wait", 0, "long-poll up to N seconds")
	peek := fs.Bool("peek", false, "read without marking delivered")
	asJSON := fs.Bool("json", false, "")
	if err := fs.Parse(args); err != nil {
		return fail("bad flags: %v", err)
	}
	key := sessionKey(*session)
	if key == "" {
		return fail("no agent session detected; run inside an agent session or pass --session <key>")
	}
	ack := !*peek
	resp, err := callAs(key, proto.Request{
		Op: "poll", ID: key, Ack: &ack, WaitMs: *waitS * 1000,
	})
	if err != nil {
		return fail("%v", err)
	}
	if !resp.Ok {
		return fail("%s", resp.Error)
	}
	if *asJSON {
		printJSON(resp)
		return 0
	}
	if len(resp.Messages) == 0 {
		if *waitS > 0 {
			fmt.Println("[agentbus] no messages yet (waited)")
		} else {
			fmt.Println("[agentbus] no new messages")
		}
		return 0
	}
	fmt.Print(incomingText(resp.Messages))
	return 0
}

func cmdLeave(args []string) int {
	fs := newFlagSet("leave")
	session := fs.String("session", "", "session key override")
	if err := fs.Parse(args); err != nil {
		return fail("bad flags: %v", err)
	}
	key := sessionKey(*session)
	if key == "" {
		return fail("no agent session detected; run inside an agent session or pass --session <key>")
	}
	resp, err := client.Call(busHome(), true, proto.Request{Op: "leave", ID: key})
	if err != nil {
		return fail("%v", err)
	}
	if !resp.Ok {
		return fail("%s", resp.Error)
	}
	fmt.Println("[agentbus] left the bus")
	return 0
}

func cmdLog(args []string) int {
	fs := newFlagSet("log")
	n := fs.Int("n", 20, "number of messages")
	if err := fs.Parse(args); err != nil {
		return fail("bad flags: %v", err)
	}
	resp, err := client.Call(busHome(), true, proto.Request{Op: "log", N: *n})
	if err != nil {
		return fail("%v", err)
	}
	if !resp.Ok {
		return fail("%s", resp.Error)
	}
	if len(resp.Recent) == 0 {
		fmt.Println("[agentbus] no messages yet")
		return 0
	}
	for _, m := range resp.Recent {
		fmt.Printf("%s %s\n", time.Unix(m.Ts, 0).Format("01-02 15:04:04"), msgCompact(m))
	}
	return 0
}

func cmdDoctor(args []string) int {
	home := busHome()
	ok := true
	note := func(good bool, format string, a ...any) {
		mark := "[!!]"
		if good {
			mark = "[ok]"
		} else {
			ok = false
		}
		fmt.Printf("%s %s\n", mark, fmt.Sprintf(format, a...))
	}

	self, err := os.Executable()
	note(err == nil, "binary: %s (v%s)", self, server.Version)

	if err := os.MkdirAll(home, 0o700); err != nil {
		note(false, "bus home %s: %v", home, err)
	} else {
		note(true, "bus home: %s (writable)", home)
	}

	started := false
	if !client.Alive(home) {
		if _, err := client.Call(home, true, proto.Request{Op: "ping"}); err == nil {
			started = true
		}
	}
	if client.Alive(home) {
		extra := ""
		if started {
			extra = " (just auto-started)"
		}
		note(true, "daemon: reachable at %s%s", client.SocketPath(home), extra)
	} else {
		note(false, "daemon: NOT reachable at %s (see %s)", client.SocketPath(home), filepath.Join(home, "daemon.log"))
	}
	if resp, err := client.Call(home, true, proto.Request{Op: "who"}); err == nil && resp.Ok {
		note(true, "sessions: %d live", len(resp.Sessions))
	}
	if web.ServeHTTPCheck() {
		fmt.Printf("[ok] web: http://%s/ (code-server: /proxy/%s/)\n", web.Addr(), strings.TrimPrefix(web.Addr(), "127.0.0.1:"))
	} else if os.Getenv("AGENTBUS_WEB") == "0" {
		fmt.Println("[--] web: disabled (AGENTBUS_WEB=0)")
	} else {
		fmt.Printf("[!!] web: not reachable on %s (port busy? see AGENTBUS_WEB_PORT)\n", web.Addr())
	}

	userHome, _ := os.UserHomeDir()
	specs := discoverAgents(userHome)
	wired := 0
	for _, s := range specs {
		switch {
		case s.Configured:
			wired++
			fmt.Printf("[ok] integration: %-12s wired (%s)\n", s.Name, s.Method)
		case s.Detected:
			fmt.Printf("[--] integration: %-12s detected but not wired — `agentbus setup`\n", s.Name)
		}
	}
	if wired == 0 {
		fmt.Println("[--] integrations: none wired — run `agentbus setup` (or `agentbus setup --yes`)")
	}

	skillPaths := []string{
		filepath.Join(userHome, ".agents", "skills", "agentbus", "SKILL.md"),
		filepath.Join(userHome, ".claude", "skills", "agentbus", "SKILL.md"),
		filepath.Join(userHome, ".kimi-code", "skills", "agentbus", "SKILL.md"),
		filepath.Join(userHome, ".kimi", "skills", "agentbus", "SKILL.md"),
	}
	found := false
	for _, p := range skillPaths {
		if _, err := os.Stat(p); err == nil {
			found = true
		}
	}
	if !found {
		fmt.Println("[--] skill: not installed — `agentbus setup` installs it")
	}

	if p, err := exec.LookPath("agentbus"); err == nil {
		fmt.Printf("[ok] PATH: agentbus resolves to %s\n", p)
		shadowCheck(os.Stdout, p, self)
	} else {
		fmt.Printf("[!!] PATH: agentbus not found — hooks must be able to run `agentbus`; add %s to PATH\n", filepath.Dir(self))
	}

	if ok {
		fmt.Println("doctor: all core checks passed")
		return 0
	}
	return 1
}

// staleBuilds describes other agentbus binaries on PATH whose version differs
// from this one. Harnesses run `agentbus hook` by name with whatever PATH their
// shell had, so a stale build that comes first there silently runs the old
// hook code: an Antigravity session served by 0.2.x hooks never joins the bus,
// and nothing says why.
func staleBuilds(resolved, self string) []string {
	selfReal, _ := filepath.EvalSymlinks(self)
	seen := map[string]bool{}
	var out []string
	for _, dir := range filepath.SplitList(os.Getenv("PATH")) {
		candidate := filepath.Join(dir, "agentbus")
		if seen[candidate] {
			continue
		}
		seen[candidate] = true
		if real, err := filepath.EvalSymlinks(candidate); err == nil && real == selfReal {
			continue
		}
		if info, err := os.Stat(candidate); err != nil || info.IsDir() {
			continue
		}
		v := binaryVersion(candidate)
		if v == "" || v == server.Version {
			continue
		}
		where := "also on PATH"
		if candidate == resolved {
			where = "first on PATH here"
		}
		out = append(out, fmt.Sprintf("PATH: agentbus v%s at %s (%s) — hooks and CLI calls run that"+
			" build in any shell where it comes first; replace or remove it",
			v, tilde(candidate), where))
	}
	return out
}

// shadowCheck prints the stale builds doctor reports.
func shadowCheck(w io.Writer, resolved, self string) {
	for _, line := range staleBuilds(resolved, self) {
		fmt.Fprintf(w, "[warn] %s\n", line)
	}
}

// binaryVersion asks another agentbus binary for its version ("" when it
// cannot run).
func binaryVersion(bin string) string {
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	out, err := exec.CommandContext(ctx, bin, "version").Output()
	if err != nil {
		return ""
	}
	return strings.TrimSpace(string(out))
}

func printJSON(v any) {
	data, _ := json.MarshalIndent(v, "", "  ")
	fmt.Println(string(data))
}
