// agentbus is a local message bus for concurrent AI coding-agent sessions
// (claude code / zcode / kimi / dsh / ...). A tiny daemon owns unique
// session names, presence and per-session inboxes over a local socket; hooks
// deliver messages into agent contexts with zero token cost when idle.
package main

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/windviki/agentbus/internal/bus"
	"github.com/windviki/agentbus/internal/client"
	"github.com/windviki/agentbus/internal/config"
	"github.com/windviki/agentbus/internal/mcp"
	"github.com/windviki/agentbus/internal/pathutil"
	"github.com/windviki/agentbus/internal/procinfo"
	"github.com/windviki/agentbus/internal/proto"
	"github.com/windviki/agentbus/internal/server"
	"github.com/windviki/agentbus/internal/service"
	"github.com/windviki/agentbus/internal/sessionmeta"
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
	case "who", "list", "ls":
		return cmdWho(rest)
	case "whoami":
		return cmdWhoami(rest)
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
	case "halt":
		return cmdHalt(rest)
	case "pause":
		return cmdPause(rest)
	case "resume":
		return cmdResume(rest)
	case "spawn":
		return cmdSpawn(rest)
	case "primer":
		return cmdPrimer(rest)
	case "mcp":
		return cmdMcp(rest)
	case "inbox":
		return cmdInbox(rest)
	case "prune":
		return cmdPrune(rest)
	case "leave":
		return cmdLeave(rest)
	case "log":
		return cmdLog(rest)
	case "doctor":
		return cmdDoctor(rest)
	case "config":
		return cmdConfig(rest)
	case "service":
		return cmdService(rest)
	case "setup":
		return cmdSetup(rest)
	case "version", "--version", "-v":
		fmt.Println(server.Version)
		return 0
	case "help", "--help", "-h":
		if cmd == "help" && len(rest) > 0 && !strings.HasPrefix(rest[0], "-") {
			printCommandHelp(os.Stdout, rest[0])
			return 0
		}
		usage(os.Stdout)
		return 0
	default:
		// One line, not the 76-line usage: recorded sessions hit this 13 times
		// and lost ~4 KB of context each time (usage audit F5).
		if strings.HasPrefix(cmd, "-") {
			fmt.Fprintf(os.Stderr, "agentbus: unknown command %q — flags go after the command: agentbus <command> --session <key> ... (help: agentbus help)\n", cmd)
			return 2
		}
		fmt.Fprintf(os.Stderr, "agentbus: unknown command %q — common: who · peers · announce · send · ask · reply · notify · inbox · status · help (help: agentbus help, or agentbus <command> --help)\n", cmd)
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
  agentbus who [-a|--all] [--find Q|--sid ID|--repo R|--title T|--agent A] [--working] [-v|--json]
                                             # sessions working right now (alias: list)
  agentbus whoami [--json]                   # print your resolved bus identity and capabilities
  agentbus peers [--cwd DIR] [-a|--all] [--find Q|--sid ID|--repo R|--title T|--agent A] [--working] [--json]
                                             # you are '<name>' + working sessions in YOUR worktree / repo
                                             #   and everywhere else; enough at task start
  agentbus state working|idle                # report this session's turn state (hooks do
                                             # this automatically at turn boundaries)
  agentbus announce "fixing auth in wt-auth" # publish your status
  agentbus send [--kind chat|request|reply|notice|urgent] [--global] [--working] <target|a,b|all|--to T> "message"
                                             # queue a peer / fan-out / broadcast / swarm-relay message
                                             #   target: name | sid:<id> | title:<q> | repo:<q> | <parent>/<child>
  agentbus receipt <message-id> [--json]     # per-recipient delivery acceptance
  agentbus ask <target|--to T> "question" [--wait 60] [--urgent] # send a request (or urgent) and wait for the reply
                                             #   a late reply is injected automatically; --wait 0 returns now
  agentbus reply "message" [--to <name>]     # answer the latest peer message
  agentbus notify [--global] [--working] <target|a,b|all|--to T> "information" # one-way notice (--global for all repos)
  agentbus halt <target> [--reason "..."]    # stop a live session's turn (native cancel or hook boundary)
  agentbus pause <target> [--reason "..."] [--cancel] # hold a session at hook boundaries until resumed
  agentbus resume <target> [--message "..."] # clear a hold/halt (optional wake message)
  agentbus spawn --agent antigravity|kimi [--model M] [--title T] ["prompt"]
  agentbus spawn --list                      # start a new session on a live host / list host capabilities
  agentbus primer                            # print the session contract a harness
                                             # should load (system prompt / AGENTS.md)
  agentbus inbox [--wait 60] [--peek] [--history|--all] # read your messages (hooks deliver mail
                                             #   automatically; --history includes recent delivered)
  agentbus <command> --help                  # usage, flags and examples for one command
                                             # (or: agentbus help <command>)
  agentbus prune [--idle 24h | --all]        # evict stale idle sessions
  agentbus leave                             # leave the bus (automatic on exit anyway)
  agentbus log [-n 20]                       # recent bus traffic (all sessions)
  agentbus mcp                               # run as a stdio MCP server (tools for
                                             # harnesses without lifecycle hooks)
  agentbus setup [--yes] [--dry-run] [--no-autostart]
                                             # detect installed agents, wire hooks/plugin/skill,
                                             # and register the platform auto-start service.
                                             # --agents claude,zcode,kimi,dsh,codex,antigravity
                                             # --uninstall removes agentbus wiring & service
  agentbus config [--list|-l|list] [--show-origin] [--json] [--path]
  agentbus config [--get|get] <key> | [set] <key> <value> | [--unset|unset] <key>
                                             # print or edit config.toml (git config style)
  agentbus config --init [--force] [--no-web] [--no-web-ui] [--no-autostart]
                                             # generate starter config.toml
  agentbus service status|install|uninstall|start|stop|restart
                                             # manage platform login auto-start & daemon
  agentbus status | doctor [--probe]         # daemon state / installation & live checks
  agentbus serve [--detach] [--home DIR] [--no-web] [--no-web-ui] [--web-host H] [--web-port P] | stop
                                             # daemon lifecycle (auto-starts on demand)

Communication patterns: send (direct or broadcast via "all"), ask (request-
reply; --wait 0 is asynchronous), notify (one-way), urgent kind (wake for real
interruptions). Native push delivers during active turns where supported;
direct requests and urgent messages may wake idle sessions.

Session identity: taken from $AGENTBUS_SESSION_ID / $CLAUDE_SESSION_ID / the
hook JSON session_id, or from the owning agent process. Pass --session <key>
to override; humans without a session send as "user".

Config file: $AGENTBUS_HOME/config.toml (default ~/.agentbus/config.toml,
             override via AGENTBUS_CONFIG). Precedence: CLI flags > env > config.toml > defaults.

Env: AGENTBUS_HOME (default ~/.agentbus), AGENTBUS_CONFIG (config.toml path),
     AGENTBUS_AGENT (force agent label),
     AGENTBUS_NAME (preferred name for hook registration),
     AGENTBUS_PRIMER=0 (omit the session contract from the join summary),
     AGENTBUS_ASK_WAIT (seconds agentbus ask blocks by default; default 60),
     AGENTBUS_WAKE (default request = urgent + direct request; urgent; all; none),
     AGENTBUS_PUSH=0 (disable native push), AGENTBUS_KIMI_URL / AGENTBUS_KIMI_TOKEN
     (optional loopback Kimi Server API override),
     AGENTBUS_ALLOW_PEER_CONTROL=1 (opt in to peer halt/pause/resume/spawn),
     AGENTBUS_MAX_SPAWN_DEPTH (max peer spawn nesting depth; default 1),
     AGENTBUS_WEB=0 (disable HTTP server), AGENTBUS_WEB_UI=0 (disable dashboard HTML at /),
     AGENTBUS_WEB_HOST (default 127.0.0.1), AGENTBUS_WEB_PORT (default 8787),
     AGENTBUS_WEB_TOKEN (require bearer token on the dashboard/A2A HTTP API),
     AGENTBUS_AUTOSTART=0 (disable platform login auto-start service).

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

// sessionKey resolves the stable identity for session-scoped commands. An
// explicit --session is used verbatim.
func sessionKey(explicit string) string {
	if explicit != "" {
		return explicit
	}
	return hookSessionKey("")
}

// resolveCLISession resolves identity for a CLI command that accepts --session.
// An explicit --session is used verbatim (so pid:<pid>:<start> and custom keys
// are not prefixed with sid:); otherwise harness env/hook resolution runs.
func resolveCLISession(harness, explicit string) sessionKeyInfo {
	if explicit = strings.TrimSpace(explicit); explicit != "" {
		return sessionKeyInfo{key: explicit, trusted: true}
	}
	return resolveSessionKeyAs(harness, "")
}

// requireSession resolves the identity a session-scoped command acts as. No
// identity reports the usual hint; a refused one reports why.
func requireSession(session string) (sessionKeyInfo, int) {
	info := resolveCLISession("", session)
	switch {
	case info.refused():
		fail("%s", info.note)
	case info.key == "":
		fail("no agent session detected; run inside an agent session or pass --session <key>")
	default:
		return info, 0
	}
	return info, 1
}

// hookSessionKey is resolveSessionKey's key alone (hook payload id first). An
// identity that must not be acted on (see refused) yields "".
func hookSessionKey(stdinSid string) string {
	info := resolveSessionKey(stdinSid)
	if info.refused() {
		return ""
	}
	return info.key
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

// sessionKeyInfo is a resolved identity plus how far to trust it. A trusted
// key comes from the harness itself (hook payload, explicit override, or a
// hook that preceded this very command), so a daemon that forgot the session
// may have it re-registered. An untrusted key is an inherited session
// variable naming another harness, or the last-writer pidmap; it is reported,
// never registered.
type sessionKeyInfo struct {
	key     string
	trusted bool
	note    string // why the key is untrusted
}

// refused reports an identity this process must not act as: a session variable
// inherited from another harness. The bus may know that session — it is live —
// which is exactly why its mailbox, name and state are off limits here.
func (info sessionKeyInfo) refused() bool {
	return !info.trusted && info.note != ""
}

type envCandidate struct {
	key    string   // canonical sid:<id>
	agents []string // harnesses whose variables carry this key ("" when unknown)
	vars   []string // variable names, for diagnostics
}

// foreign reports whether every variable naming this key belongs to another
// harness than label: inherited from a parent shell, not this process's own.
// ZCode exports one session id under several names (ZCODE_SESSION_ID,
// CLAUDE_SESSION_ID, CLAUDE_CODE_SESSION_ID), so the key is this process's
// own as soon as one of them is.
func (c envCandidate) foreign(label string) bool {
	if label == "" || len(c.agents) == 0 {
		return false
	}
	for _, a := range c.agents {
		if a == "" || a == label {
			return false
		}
	}
	return true
}

func (c envCandidate) names() string     { return "$" + strings.Join(c.vars, ", $") }
func (c envCandidate) harnesses() string { return strings.Join(c.agents, "/") }

// identityInputs is what identity resolution consults; production wires the
// real environment, tests inject fakes.
type identityInputs struct {
	getenv  func(string) string
	detect  func() procinfo.Agent
	argv    []string
	home    string
	known   func(home string) map[string]bus.Session
	pending func(home string, pid int, start string, argv []string) string
	pidmap  func(home string, pid int, start string) string
	harness string // harness the caller asserts it runs as (register --agent)
}

// sessionEnvCandidates lists the harness session ids present in the
// environment, most specific first. Several can be set at once when one
// harness was launched from inside another's shell (usage audit F4).
func sessionEnvCandidates(getenv func(string) string) []envCandidate {
	agyActive := getenv("ANTIGRAVITY_AGENT") != "" || getenv("ANTIGRAVITY_LS_ADDRESS") != ""
	agy := sidKey(getenv("ANTIGRAVITY_CONVERSATION_ID"))
	var out []envCandidate
	add := func(key, agent, name string) {
		if key == "" {
			return
		}
		for i := range out {
			if out[i].key == key {
				if !containsString(out[i].agents, agent) {
					out[i].agents = append(out[i].agents, agent)
				}
				out[i].vars = append(out[i].vars, name)
				return
			}
		}
		out = append(out, envCandidate{key: key, agents: []string{agent}, vars: []string{name}})
	}
	if agyActive {
		// Active Antigravity runtime: its conversation id outranks CLAUDE_*
		// env vars that leak from a parent shell.
		add(agy, "antigravity", "ANTIGRAVITY_CONVERSATION_ID")
	}
	// Claude Code exports CLAUDE_CODE_SESSION_ID to Bash tool subprocesses
	// (matching session_id in hooks).
	add(sidKey(getenv("CLAUDE_CODE_SESSION_ID")), "claude-code", "CLAUDE_CODE_SESSION_ID")
	add(sidKey(getenv("CLAUDE_SESSION_ID")), "claude-code", "CLAUDE_SESSION_ID")
	add(sidKey(getenv("ZCODE_SESSION_ID")), "zcode", "ZCODE_SESSION_ID")
	add(sidKey(getenv("KIMI_SESSION_ID")), "kimi", "KIMI_SESSION_ID")
	// Fallback when ANTIGRAVITY_CONVERSATION_ID is set standalone (e.g. scripts/tests).
	add(agy, "antigravity", "ANTIGRAVITY_CONVERSATION_ID")
	return out
}

func containsString(list []string, s string) bool {
	for _, v := range list {
		if v == s {
			return true
		}
	}
	return false
}

func resolveSessionKey(stdinSid string) sessionKeyInfo {
	return resolveSessionKeyAs("", stdinSid)
}

// resolveSessionKeyAs resolves identity for a caller that asserts its harness
// (register --agent X): the inherited-variable check judges against X.
func resolveSessionKeyAs(harness, stdinSid string) sessionKeyInfo {
	return (identityInputs{
		getenv:  os.Getenv,
		detect:  procinfo.Detect,
		argv:    os.Args[1:],
		home:    busHome(),
		known:   daemonKnownSessions,
		pending: lookupPendingCommand,
		pidmap:  lookupPidMap,
		harness: harness,
	}).resolve(stdinSid)
}

// resolve picks the identity a CLI call acts as.
//
// Precedence: the hook payload's own session_id, an explicit
// AGENTBUS_SESSION_ID, then the harness session variables in the order
// sessionEnvCandidates lists them. Two refinements keep a shared-PID host
// (kimi / dsh / antigravity run every session in one process) honest:
//
//   - A tool hook records the exact command it precedes together with the
//     session it belongs to; a CLI whose own arguments match that command is
//     that session, whatever sibling hooked last.
//   - When several session variables disagree, the one whose harness matches
//     the process we run under wins, and otherwise the one the daemon actually
//     knows. An inherited variable from another harness is never registered.
//
// With no session variable at all the hook-correlated key is used, then the
// cwd-scoped pidmap (last sibling that hooked), then a pid identity.
func (in identityInputs) resolve(stdinSid string) sessionKeyInfo {
	if k := sidKey(stdinSid); k != "" {
		return sessionKeyInfo{key: k, trusted: true}
	}
	if k := sidKey(in.getenv("AGENTBUS_SESSION_ID")); k != "" {
		return sessionKeyInfo{key: k, trusted: true}
	}
	env := sessionEnvCandidates(in.getenv)
	a := in.detect()
	if forced := firstNonEmptyStr(in.harness, strings.TrimSpace(in.getenv("AGENTBUS_AGENT"))); forced != "" {
		// An asserted harness (register --agent) or AGENTBUS_AGENT already
		// forces the label everywhere else; identity resolution is no
		// exception. It is also how a probe imitates the shell of a harness.
		a.Label = forced
	}
	var pending, pidmap string
	if a.Pid > 0 {
		pending = in.pending(in.home, a.Pid, a.Start, in.argv)
		pidmap = in.pidmap(in.home, a.Pid, a.Start)
	}
	trusted := pending
	if trusted == "" {
		trusted = pidmap
	}
	if len(env) == 0 {
		if trusted != "" {
			// A hook-correlated key is the session beyond doubt; the cwd-scoped
			// pidmap is only the last sibling that hooked, so it is not
			// re-registered when the daemon does not know it.
			return sessionKeyInfo{key: trusted, trusted: pending != ""}
		}
		if a.Pid > 0 {
			// The agent process may be known to the hooks (sid) even when this CLI
			// invocation is a plain Bash subprocess with no session env (ZCode/Kimi).
			return sessionKeyInfo{key: fmt.Sprintf("pid:%d:%s", a.Pid, a.Start), trusted: true}
		}
		return sessionKeyInfo{}
	}
	mismatch := func(c envCandidate) bool { return c.foreign(a.Label) }
	var matching, mismatched []envCandidate
	for _, c := range env {
		if mismatch(c) {
			mismatched = append(mismatched, c)
		} else {
			matching = append(matching, c)
		}
	}
	if len(matching) == 1 && (pending == "" || pending == matching[0].key) {
		return sessionKeyInfo{key: matching[0].key, trusted: true}
	}
	if len(matching) == 0 && pending != "" {
		// Every session variable names another harness while a hook preceded
		// this very command for a session of this process: that hook wins.
		// The cwd-scoped pidmap alone does not: it only names the last sibling
		// that hooked, which is exactly the collision being fixed.
		return sessionKeyInfo{key: pending, trusted: true}
	}
	if len(matching) == 0 {
		// Inherited variables only and nothing better: they are explained,
		// never acted on — not even when the bus knows that session, because
		// then it is another harness's live session.
		return sessionKeyInfo{key: mismatched[0].key, note: foreignNote(mismatched, a.Label, in.known(in.home))}
	}
	// Genuinely ambiguous (two plausible variables, or a hook-correlated
	// pending command that disagrees with the variable): let the daemon decide.
	// Neither a variable of another harness nor the last-writer sibling pidmap
	// may override an explicit matching session variable.
	known := in.known(in.home)
	order := append([]envCandidate{}, matching...)
	if pending != "" {
		order = append(order, envCandidate{key: pending, agents: []string{a.Label}, vars: []string{"pending"}})
	}
	for _, c := range order {
		if _, ok := known[c.key]; ok {
			return sessionKeyInfo{key: c.key, trusted: true}
		}
	}
	return sessionKeyInfo{key: matching[0].key, trusted: true}
}

// foreignNote explains variables that belong to other harnesses. They are
// inherited from a parent shell (a zcode terminal that launched antigravity,
// say), so they name either sessions that are gone or other harnesses' live
// ones — never this process's own.
func foreignNote(foreign []envCandidate, label string, known map[string]bus.Session) string {
	verb := func(c envCandidate) string {
		if len(c.vars) > 1 {
			return "name"
		}
		return "names"
	}
	for _, c := range foreign {
		if _, ok := known[c.key]; ok {
			return fmt.Sprintf("%s %s session %s, a live %s session, but this shell runs under a %s process: the variable is inherited from a parent shell, so this shell will not act as that session; pass --session <key> from your SessionStart summary", c.names(), verb(c), c.key, c.harnesses(), label)
		}
	}
	if len(foreign) == 1 {
		c := foreign[0]
		return fmt.Sprintf("%s %s session %s (harness %s) but this shell runs under a %s process and the bus does not know that session; pass --session <key> from your SessionStart summary", c.names(), verb(c), c.key, c.harnesses(), label)
	}
	var names, harnesses []string
	for _, c := range foreign {
		names = append(names, c.names())
		harnesses = append(harnesses, c.harnesses())
	}
	return fmt.Sprintf("%s name sessions of other harnesses (%s) but this shell runs under a %s process and the bus knows none of them; pass --session <key> from your SessionStart summary", strings.Join(names, ", "), strings.Join(harnesses, ", "), label)
}

// daemonKnownSessions returns the live sessions by id, or nil when the daemon
// cannot be reached (the caller then keeps the plain precedence).
func daemonKnownSessions(home string) map[string]bus.Session {
	resp, err := client.Call(home, false, proto.Request{Op: "who"})
	if err != nil || !resp.Ok {
		return nil
	}
	out := make(map[string]bus.Session, len(resp.Sessions))
	for _, s := range resp.Sessions {
		out[s.ID] = s
	}
	return out
}

// hasExplicitSessionEnv reports whether the current process already carries a
// subprocess-inherited session environment variable, making pidmap writes
// unnecessary on every hook call.
func hasExplicitSessionEnv() bool {
	return os.Getenv("AGENTBUS_SESSION_ID") != "" ||
		os.Getenv("CLAUDE_CODE_SESSION_ID") != "" ||
		os.Getenv("ANTIGRAVITY_CONVERSATION_ID") != ""
}

// hasExplicitSessionEnvFor reports whether a subprocess-inherited session
// environment variable already names this exact session key. A foreign
// variable inherited from a parent harness does NOT match key, so pidmap and
// pending-command recording still run for the child harness.
func hasExplicitSessionEnvFor(key string) bool {
	if key == "" {
		return false
	}
	for _, name := range []string{"AGENTBUS_SESSION_ID", "CLAUDE_CODE_SESSION_ID", "ANTIGRAVITY_CONVERSATION_ID"} {
		if sidKey(os.Getenv(name)) == key {
			return true
		}
	}
	return false
}

// pidMapPath is the per-agent-process identity file written by hook runs.
// Filename includes the process start time so a reused pid cannot inherit an
// old session.
func pidMapPath(home string, pid int, start string) string {
	return filepath.Join(home, "pidmap", fmt.Sprintf("%d-%s", pid, start))
}

// recordPidMap lets a later CLI call made from inside the agent (a Bash tool
// subprocess with no session env) recover the sid identity by walking back to
// the agent process. ZCode/Kimi expose no session variable to their Bash tool.
// It returns the detected agent process so callers can reuse it.
func recordPidMap(home, key string) procinfo.Agent {
	a := procinfo.Detect()
	if !strings.HasPrefix(key, "sid:") || hasExplicitSessionEnvFor(key) {
		return a
	}
	cwd, _ := os.Getwd()
	recordPidMapFor(home, key, a.Pid, a.Start, cwd)
	maybePrunePidMap(home)
	return a
}

func pidMapScopedPath(home string, pid int, start, cwd string) string {
	if cwd == "" {
		return ""
	}
	sum := sha256.Sum256([]byte(pathutil.Key(cwd)))
	return filepath.Join(home, "pidmap", fmt.Sprintf("%d-%s.d", pid, start), fmt.Sprintf("%x", sum))
}

func writeFileAtomic(path string, data []byte, perm os.FileMode) error {
	dir := filepath.Dir(path)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return err
	}
	f, err := os.CreateTemp(dir, ".tmp-*")
	if err != nil {
		return err
	}
	tmp := f.Name()
	if _, err := f.Write(data); err != nil {
		_ = f.Close()
		_ = os.Remove(tmp)
		return err
	}
	if err := f.Chmod(perm); err != nil {
		_ = f.Close()
		_ = os.Remove(tmp)
		return err
	}
	if err := f.Close(); err != nil {
		_ = os.Remove(tmp)
		return err
	}
	if err := os.Rename(tmp, path); err != nil {
		_ = os.Remove(tmp)
		return err
	}
	return nil
}

func recordPidMapFor(home, key string, pid int, start, cwd string) {
	if pid <= 0 || start == "" || !strings.HasPrefix(key, "sid:") {
		return
	}
	payload := []byte(key + "\n")
	legacy := pidMapPath(home, pid, start)
	if readPidMap(legacy) != key {
		_ = writeFileAtomic(legacy, payload, 0o600)
	}
	// A long-lived host can multiplex several sessions over one PID. Scope the
	// authoritative mapping by workspace; the legacy file remains for old clients.
	if scoped := pidMapScopedPath(home, pid, start, cwd); scoped != "" {
		if readPidMap(scoped) != key {
			_ = writeFileAtomic(scoped, payload, 0o600)
		}
	}
}

const pidMapPruneInterval = 5 * time.Minute

func maybePrunePidMap(home string) {
	if runtime.GOOS != "linux" && runtime.GOOS != "windows" && runtime.GOOS != "darwin" {
		return
	}
	dir := filepath.Join(home, "pidmap")
	stamp := filepath.Join(dir, ".last-prune")
	if info, err := os.Stat(stamp); err == nil && time.Since(info.ModTime()) < pidMapPruneInterval {
		return
	}
	prunePidMap(home, procinfo.Alive)
	_ = writeFileAtomic(stamp, []byte("1\n"), 0o600)
}

// prunePidMap removes pidmap files/directories belonging to dead PIDs.
func prunePidMap(home string, alive func(pid int, start string) bool) int {
	if alive == nil {
		return 0
	}
	dir := filepath.Join(home, "pidmap")
	entries, err := os.ReadDir(dir)
	if err != nil {
		return 0
	}
	removed := 0
	for _, e := range entries {
		name := e.Name()
		if strings.HasPrefix(name, ".") {
			continue
		}
		base := strings.TrimSuffix(strings.TrimSuffix(name, ".d"), ".pending")
		pidStr, start, ok := strings.Cut(base, "-")
		if !ok || start == "" {
			continue
		}
		pid, err := strconv.Atoi(pidStr)
		if err != nil || pid <= 0 {
			continue
		}
		if !alive(pid, start) {
			if os.RemoveAll(filepath.Join(dir, name)) == nil {
				removed++
			}
		}
	}
	return removed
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

// --- command-correlated identity -----------------------------------------
//
// On a shared-PID host (one kimi / dsh / antigravity process for every
// session) the cwd-scoped pidmap cannot tell two sessions in the same
// workspace apart: the last hook to run wins, and a Bash call resolves to
// whichever sibling hooked most recently (usage audit F4: sessions announcing
// under each other's names, requests delivered to their own sender). Every
// tool hook therefore also records the command it is about to precede, and a
// CLI whose own arguments appear in that command is that session.

const (
	pendingTTL      = 10 * time.Minute
	pendingMaxBytes = 64 * 1024
	pendingKeep     = 32
	pendingCmdMax   = 2048
	pendingMaxAge   = 5 * time.Second // two sessions running one line within this window: ambiguous
)

// pidMapPendingPath is the per-host-process log of (time, session, command)
// entries written by tool hooks, in append order.
func pidMapPendingPath(home string, pid int, start string) string {
	return filepath.Join(home, "pidmap", fmt.Sprintf("%d-%s.pending", pid, start))
}

type pendingEntry struct {
	ts  int64
	key string
	cmd string
}

// hookToolCommand extracts the shell command a tool hook precedes. Harnesses
// name it differently; Antigravity's run_command takes a JSON blob whose
// CommandLine is the real command line.
func hookToolCommand(h hookInput) string {
	raw := h.ToolInput
	if len(raw) == 0 {
		raw = h.ToolInputCC
	}
	if len(raw) == 0 {
		return ""
	}
	var m map[string]any
	if err := json.Unmarshal(raw, &m); err != nil {
		return ""
	}
	for _, k := range []string{"command", "CommandLine", "cmd", "script"} {
		v, ok := m[k].(string)
		if !ok {
			continue
		}
		s := strings.TrimSpace(v)
		if strings.HasPrefix(s, "{") {
			var inner map[string]any
			if json.Unmarshal([]byte(s), &inner) == nil {
				if c, ok := inner["CommandLine"].(string); ok {
					return c
				}
			}
		}
		return v
	}
	return ""
}

// normalizeCommand strips shell quoting and normalises whitespace so a
// hook-recorded shell line and the argv the CLI receives compare equal.
// Newlines become ';' (a shell command boundary) so multiline scripts keep
// separate commands distinct, while '\<newline>' line continuations fold into
// whitespace and Windows path separators like C:\bin\agentbus.exe survive.
func normalizeCommand(s string) string {
	runes := []rune(s)
	var b strings.Builder
	b.Grow(len(s))
	space := false
	for i := 0; i < len(runes); i++ {
		r := runes[i]
		if r == '\\' && i+1 < len(runes) {
			next := runes[i+1]
			if next == '\r' || next == '\n' {
				if next == '\r' && i+2 < len(runes) && runes[i+2] == '\n' {
					i++
				}
				i++
				space = true
				continue
			}
			switch next {
			case '"', '\'', '`', '\\', ' ', '\t', '$', ';', '&', '|', '(', ')':
				continue
			}
		}
		switch r {
		case '"', '\'', '`':
			continue
		case '\n', '\r':
			space = false
			if b.Len() > 0 {
				cur := b.String()
				if cur[len(cur)-1] != ';' {
					b.WriteByte(';')
				}
			}
			continue
		case ' ', '\t':
			space = true
			continue
		}
		if space && b.Len() > 0 {
			cur := b.String()
			if cur[len(cur)-1] != ';' {
				b.WriteByte(' ')
			}
		}
		space = false
		b.WriteRune(r)
	}
	return b.String()
}

// truncateUTF8 trims s to at most maxBytes without splitting a multi-byte rune.
func truncateUTF8(s string, maxBytes int) string {
	if len(s) <= maxBytes {
		return s
	}
	n := 0
	for i := range s {
		if i > maxBytes {
			break
		}
		n = i
	}
	return s[:n]
}

// clipPendingCommand keeps a normalized command within pendingCmdMax bytes
// without dropping an `agentbus` invocation near the tail of a long shell line.
func clipPendingCommand(norm string) string {
	if len(norm) <= pendingCmdMax {
		return norm
	}
	if idx := strings.Index(strings.ToLower(norm), "agentbus"); idx > 0 {
		// Rewind to the nearest command boundary before the first agentbus token
		// so path prefixes (e.g. /usr/local/bin/agentbus) stay intact.
		start := idx
		for start > 0 && !strings.ContainsRune(";&|(\n", rune(norm[start-1])) {
			start--
		}
		for start < len(norm) && norm[start] == ' ' {
			start++
		}
		norm = norm[start:]
	}
	return truncateUTF8(norm, pendingCmdMax)
}

// recordPendingCommand remembers that session key's tool hook precedes a
// command invoking agentbus. Cheap enough for every tool call: one append,
// only when the command mentions agentbus and no env variable already names
// this exact session key.
func recordPendingCommand(home, key string, h hookInput, host procinfo.Agent) {
	if host.Pid <= 0 || host.Start == "" || !strings.HasPrefix(key, "sid:") || hasExplicitSessionEnvFor(key) {
		return
	}
	cmd := hookToolCommand(h)
	if !strings.Contains(strings.ToLower(cmd), "agentbus") {
		return
	}
	path := pidMapPendingPath(home, host.Pid, host.Start)
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return
	}
	if st, err := os.Stat(path); err == nil && st.Size() > pendingMaxBytes {
		compactPending(path)
	}
	f, err := os.OpenFile(path, os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o600)
	if err != nil {
		return
	}
	defer f.Close()
	fmt.Fprintf(f, "%d\t%s\t%s\n", time.Now().Unix(), key, clipPendingCommand(normalizeCommand(cmd)))
}

func readPendingEntries(path string) []pendingEntry {
	b, err := os.ReadFile(path)
	if err != nil {
		return nil
	}
	var out []pendingEntry
	for _, line := range strings.Split(string(b), "\n") {
		parts := strings.SplitN(line, "\t", 3)
		if len(parts) != 3 {
			continue
		}
		ts, err := strconv.ParseInt(parts[0], 10, 64)
		if err != nil || !strings.HasPrefix(parts[1], "sid:") {
			continue
		}
		out = append(out, pendingEntry{ts: ts, key: parts[1], cmd: parts[2]})
	}
	return out
}

// compactPending keeps the newest entries once the log grows.
func compactPending(path string) {
	entries := readPendingEntries(path)
	if len(entries) <= pendingKeep {
		return
	}
	entries = entries[len(entries)-pendingKeep:]
	var b strings.Builder
	for _, e := range entries {
		fmt.Fprintf(&b, "%d\t%s\t%s\n", e.ts, e.key, e.cmd)
	}
	_ = writeFileAtomic(path, []byte(b.String()), 0o600)
}

// commandBoundary reports whether s[i:] ends the agentbus invocation: the
// end of the line, a shell operator, or a redirection (`2>/dev/null`).
func commandBoundary(s string, i int) bool {
	for i < len(s) && s[i] == ' ' {
		i++
	}
	if i >= len(s) {
		return true
	}
	switch s[i] {
	case ';', '&', '|', '<', '>', '#', ')':
		return true
	}
	// fd redirection such as 2>&1 or 2>/dev/null
	if s[i] >= '0' && s[i] <= '9' && i+1 < len(s) && s[i+1] == '>' {
		return true
	}
	return false
}

// isShellEnvAssign reports whether tok looks like KEY=value.
func isShellEnvAssign(tok string) bool {
	eq := strings.IndexByte(tok, '=')
	if eq <= 0 {
		return false
	}
	for i := 0; i < eq; i++ {
		c := tok[i]
		ok := (c >= 'A' && c <= 'Z') || (c >= 'a' && c <= 'z') || c == '_' || (i > 0 && c >= '0' && c <= '9')
		if !ok {
			return false
		}
	}
	return true
}

// isCommandPosition reports whether pos starts a command word (start of line,
// after a shell separator, or after leading VAR=val assignments).
func isCommandPosition(cmd string, pos int) bool {
	for {
		for pos > 0 && (cmd[pos-1] == ' ' || cmd[pos-1] == '\t') {
			pos--
		}
		if pos == 0 {
			return true
		}
		if strings.ContainsRune(";&|(`", rune(cmd[pos-1])) {
			return true
		}
		end := pos
		for pos > 0 && !strings.ContainsRune(" \t;&|(`", rune(cmd[pos-1])) {
			pos--
		}
		if !isShellEnvAssign(cmd[pos:end]) {
			return false
		}
	}
}

// containsInvocation reports whether the recorded command runs
// `agentbus <argv>` (bare, path-qualified, or .exe) as written.
func containsInvocation(cmd, argv string) bool {
	lower := strings.ToLower(cmd)
	const name = "agentbus"
	for i := 0; ; {
		j := strings.Index(lower[i:], name)
		if j < 0 {
			return false
		}
		start := i + j
		after := start + len(name)
		if strings.HasPrefix(lower[after:], ".exe ") {
			after += len(".exe ")
		} else if after < len(cmd) && cmd[after] == ' ' {
			after++
		} else {
			i = start + len(name)
			continue
		}
		wordOK := start == 0 || strings.ContainsRune(" \t;&|(`", rune(cmd[start-1]))
		if !wordOK && (cmd[start-1] == '/' || cmd[start-1] == '\\') {
			tokStart := start
			for tokStart > 0 && !strings.ContainsRune(" \t;&|(`", rune(cmd[tokStart-1])) {
				tokStart--
			}
			wordOK = isCommandPosition(cmd, tokStart)
		}
		if wordOK {
			rest := cmd[after:]
			if strings.HasPrefix(rest, argv) && commandBoundary(rest, len(argv)) {
				return true
			}
		}
		i = start + len(name)
	}
}

// lookupPendingCommand returns the session whose tool hook most recently
// preceded a command containing the agentbus invocation argv (the CLI's own
// arguments). Empty when nothing matches within pendingTTL, or when two
// sessions ran the same line within pendingMaxAge — then the caller falls
// back to the cwd-scoped pidmap, as before.
func lookupPendingCommand(home string, pid int, start string, argv []string) string {
	needle := normalizeCommand(strings.Join(argv, " "))
	if needle == "" {
		return ""
	}
	entries := readPendingEntries(pidMapPendingPath(home, pid, start))
	now := time.Now().Unix()
	var hits []pendingEntry
	for _, e := range entries {
		if now-e.ts > int64(pendingTTL.Seconds()) || !containsInvocation(e.cmd, needle) {
			continue
		}
		hits = append(hits, e)
	}
	if len(hits) == 0 {
		return ""
	}
	newest := hits[len(hits)-1]
	for _, e := range hits[:len(hits)-1] {
		if e.key != newest.key && newest.ts-e.ts <= int64(pendingMaxAge.Seconds()) {
			return ""
		}
	}
	return newest.key
}

func detectAgent() (pid int, pidStart, label string) {
	a := procinfo.Detect()
	if a.Label == "" {
		a.Label = "unknown"
	}
	return a.Pid, a.Start, a.Label
}

// resolveAgentLabel picks the harness label: explicit AGENTBUS_AGENT env wins,
// then explicit hook payload harness (agy/kimi), then active Antigravity env,
// then procinfo detection.
func resolveAgentLabel(detected string, agy, kimi bool) string {
	if env := strings.TrimSpace(os.Getenv("AGENTBUS_AGENT")); env != "" {
		return env
	}
	if agy {
		return "antigravity"
	}
	if kimi {
		return "kimi"
	}
	if os.Getenv("ANTIGRAVITY_AGENT") != "" {
		return "antigravity"
	}
	if detected == "" || detected == "unknown" {
		if os.Getenv("ANTIGRAVITY_CONVERSATION_ID") != "" {
			return "antigravity"
		}
		return "unknown"
	}
	return detected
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
	return pathutil.Contains(a, b) || pathutil.Contains(b, a)
}

// classifyPeers splits other sessions into same worktree, same repo (a
// different worktree), and unrelated. The caller knows its own cwd/repo.
func classifyPeers(cwd, repo string, sessions []bus.Session) (same, sameRepo, other []bus.Session) {
	for _, s := range sessions {
		exact := pathutil.Equal(cwd, s.Cwd)
		switch {
		case exact || (pathutil.Equal(repo, s.Repo) && samePath(cwd, s.Cwd)):
			// Same directory, or a nested directory of the same git worktree.
			same = append(same, s)
		case pathutil.Equal(repo, s.Repo):
			sameRepo = append(sameRepo, s)
		default:
			other = append(other, s)
		}
	}
	return
}

type isBoolFlag interface {
	IsBoolFlag() bool
}

// reorderFlags moves known flags (and their values) ahead of positional
// arguments so commands like `agentbus reply "done" --to bob` and
// `agentbus ask bob "hi?" --wait 60` work with Go's flag package. Scanning
// stops at "--", preserving everything after it as positional arguments.
func reorderFlags(fs *flag.FlagSet, args []string) []string {
	known := map[string]bool{}
	bools := map[string]bool{}
	fs.VisitAll(func(f *flag.Flag) {
		known[f.Name] = true
		if bf, ok := f.Value.(isBoolFlag); ok && bf.IsBoolFlag() {
			bools[f.Name] = true
		}
	})
	var flags, pos []string
	sawDashDash := false
	for i := 0; i < len(args); i++ {
		a := args[i]
		if a == "--" {
			sawDashDash = true
			pos = append(pos, args[i+1:]...)
			break
		}
		if strings.HasPrefix(a, "-") && a != "-" {
			raw := strings.TrimPrefix(strings.TrimPrefix(a, "-"), "-")
			name := raw
			hasEq := false
			if eq := strings.IndexByte(raw, '='); eq >= 0 {
				name = raw[:eq]
				hasEq = true
			}
			if known[name] {
				flags = append(flags, a)
				if !hasEq && !bools[name] && i+1 < len(args) {
					i++
					flags = append(flags, args[i])
				}
				continue
			}
			// Keep unknown flags before positional args in the flag list so
			// fs.Parse still reports them as bad flags.
			if len(pos) == 0 {
				flags = append(flags, a)
				continue
			}
		}
		pos = append(pos, a)
	}
	if sawDashDash {
		out := make([]string, 0, len(flags)+1+len(pos))
		out = append(out, flags...)
		out = append(out, "--")
		out = append(out, pos...)
		return out
	}
	return append(flags, pos...)
}

func fail(format string, a ...any) int {
	fmt.Fprintf(os.Stderr, "agentbus: "+format+"\n", a...)
	return 1
}

// --- commands ---------------------------------------------------------------

func webPortOf(addr string) string {
	_, port, err := net.SplitHostPort(addr)
	if err != nil || port == "" {
		return strings.TrimPrefix(addr, "127.0.0.1:")
	}
	return port
}

func cmdServe(args []string) int {
	fs := newFlagSet("serve")
	detach := fs.Bool("detach", false, "spawn the daemon in the background")
	detachShort := fs.Bool("d", false, "alias for --detach")
	homeFlag := fs.String("home", "", "bus home directory override")
	autostartCheck := fs.Bool("autostart", false, "invoked by OS auto-start service: exit 0 when service.autostart is disabled")
	cfgPath := fs.String("config", "", "path to config.toml")
	enableWeb := fs.Bool("web", false, "enable the local HTTP server (overrides config/env)")
	noWeb := fs.Bool("no-web", false, "disable the local HTTP server completely (overrides config/env)")
	enableWebUI := fs.Bool("web-ui", false, "enable hosting the dashboard HTML page at /")
	noWebUI := fs.Bool("no-web-ui", false, "disable hosting the dashboard HTML page at / (keeps /api and /a2a)")
	webHost := fs.String("web-host", "", "bind host for the local HTTP server (default 127.0.0.1)")
	webPort := fs.Int("web-port", 0, "bind port for the local HTTP server (default 8787)")
	if err := parseFlags(fs, args); err != nil {
		return failFlags(fs, err)
	}
	if *enableWeb && *noWeb {
		return fail("cannot specify both --web and --no-web")
	}
	if *enableWebUI && *noWebUI {
		return fail("cannot specify both --web-ui and --no-web-ui")
	}
	if *webPort < 0 || *webPort > 65535 {
		return fail("invalid --web-port %d (expected 1-65535)", *webPort)
	}

	home := busHome()
	if h := strings.TrimSpace(*homeFlag); h != "" {
		home = h
	}
	runOpt := server.RunOptions{
		ConfigPath: *cfgPath,
		WebHost:    *webHost,
		WebPort:    *webPort,
	}
	if *enableWeb {
		v := true
		runOpt.WebEnabled = &v
	} else if *noWeb {
		v := false
		runOpt.WebEnabled = &v
	}
	if *enableWebUI {
		v := true
		runOpt.WebUI = &v
	} else if *noWebUI {
		v := false
		runOpt.WebUI = &v
	}

	if *autostartCheck {
		cfg, err := config.LoadPath(home, runOpt.ConfigPath)
		if err != nil {
			return fail("%v", err)
		}
		if !cfg.Service.AutoStart {
			fmt.Fprintf(os.Stderr, "[agentbus] autostart is disabled in config (%s); skipping startup\n", cfg.Path)
			return 0
		}
	}

	if *detach || *detachShort {
		// Validate config early so typos surface immediately instead of only in daemon.log.
		cfg, err := config.LoadPath(home, runOpt.ConfigPath)
		if err != nil {
			return fail("%v", err)
		}
		if strings.TrimSpace(runOpt.ConfigPath) != "" && !cfg.Exists {
			return fail("config file not found: %s", cfg.Path)
		}
		hasOverrides := runOpt.ConfigPath != "" || runOpt.WebEnabled != nil || runOpt.WebUI != nil || runOpt.WebHost != "" || runOpt.WebPort != 0
		if client.Alive(home) {
			if hasOverrides {
				return fail("daemon already running at %s — restart with `agentbus stop` first to apply new serve flags", client.SocketPath(home))
			}
			fmt.Printf("[agentbus] daemon running at %s\n", client.SocketPath(home))
			return 0
		}
		if strings.TrimSpace(*homeFlag) != "" {
			_ = os.Setenv("AGENTBUS_HOME", home)
		}
		if runOpt.ConfigPath != "" {
			_ = os.Setenv("AGENTBUS_CONFIG", cfg.Path)
		}
		if runOpt.WebEnabled != nil {
			if *runOpt.WebEnabled {
				_ = os.Setenv("AGENTBUS_WEB", "1")
			} else {
				_ = os.Setenv("AGENTBUS_WEB", "0")
			}
		}
		if runOpt.WebUI != nil {
			if *runOpt.WebUI {
				_ = os.Setenv("AGENTBUS_WEB_UI", "1")
			} else {
				_ = os.Setenv("AGENTBUS_WEB_UI", "0")
			}
		}
		if runOpt.WebHost != "" {
			_ = os.Setenv("AGENTBUS_WEB_HOST", runOpt.WebHost)
		}
		if runOpt.WebPort != 0 {
			_ = os.Setenv("AGENTBUS_WEB_PORT", strconv.Itoa(runOpt.WebPort))
		}
		if err := client.EnsureRunning(home); err != nil {
			return fail("%v", err)
		}
		fmt.Printf("[agentbus] daemon running at %s\n", client.SocketPath(home))
		return 0
	}
	if err := server.RunWithOptions(home, runOpt); err != nil {
		return fail("%v", err)
	}
	return 0
}

func shouldAutoSyncOSService(userHome, busHomeDir, explicitCfgPath string) bool {
	if strings.TrimSpace(explicitCfgPath) != "" || strings.TrimSpace(os.Getenv("AGENTBUS_CONFIG")) != "" {
		return false
	}
	if os.Getenv("AGENTBUS_SERVICE_SYNC") == "1" {
		return true
	}
	return service.IsDefaultBusHome(userHome, busHomeDir)
}

func serviceOptionsFor(userHome, busHomeDir, cfgPath string, startNow, stopNow bool) service.Options {
	if strings.TrimSpace(userHome) == "" {
		userHome, _ = os.UserHomeDir()
	}
	return service.Options{
		UserHome:   userHome,
		BusHome:    busHomeDir,
		ConfigPath: cfgPath,
		StartNow:   startNow,
		StopNow:    stopNow,
	}
}

func cmdConfig(args []string) int {
	fs := newFlagSet("config")
	initFile := fs.Bool("init", false, "write a documented starter config.toml")
	force := fs.Bool("force", false, "overwrite an existing config.toml with --init")
	cfgPath := fs.String("config", "", "config file path override")
	showPath := fs.Bool("path", false, "print the resolved config.toml path")
	listFlag := fs.Bool("list", false, "list all config keys as key=value lines (git config style)")
	listShort := fs.Bool("l", false, "alias for --list")
	getFlag := fs.Bool("get", false, "get a single config key (git config style)")
	unsetFlag := fs.Bool("unset", false, "remove a key from config.toml to restore its default")
	showOrigin := fs.Bool("show-origin", false, "show the source (default / file / env) alongside values")
	reveal := fs.Bool("reveal", false, "print raw secret values (e.g. web.token) instead of (set)")
	noSync := fs.Bool("no-sync", false, "do not sync OS auto-start service when changing service.autostart")
	noWeb := fs.Bool("no-web", false, "with --init: set [web] enabled = false (disable HTTP server)")
	noWebUI := fs.Bool("no-web-ui", false, "with --init: set [web] ui = false (disable dashboard HTML page)")
	noAutoStart := fs.Bool("no-autostart", false, "with --init: set [service] autostart = false")
	webHost := fs.String("web-host", config.DefaultWebHost, "with --init: bind host under [web]")
	webPort := fs.Int("web-port", config.DefaultWebPort, "with --init: bind port under [web]")
	asJSON := fs.Bool("json", false, "output as JSON")
	if err := parseFlags(fs, args); err != nil {
		return failFlags(fs, err)
	}

	wantList := *listFlag || *listShort
	modes := 0
	for _, b := range []bool{*showPath, *initFile, wantList, *getFlag, *unsetFlag} {
		if b {
			modes++
		}
	}
	if modes > 1 {
		return fail("cannot combine --path, --init, --list, --get, and --unset")
	}

	home := busHome()
	userHome, _ := os.UserHomeDir()
	pos := fs.Args()

	if *showPath {
		if len(pos) > 0 {
			return fail("config --path takes no positional arguments")
		}
		fmt.Println(config.ResolvePath(home, *cfgPath))
		return 0
	}

	if *initFile {
		if len(pos) > 0 {
			return fail("config --init takes no positional arguments")
		}
		if *webPort < 1 || *webPort > 65535 {
			return fail("invalid --web-port %d (expected 1-65535)", *webPort)
		}
		opts := config.InitOptions{
			WebEnabled: !*noWeb,
			WebUI:      !*noWebUI,
			WebHost:    *webHost,
			WebPort:    *webPort,
			AutoStart:  !*noAutoStart,
		}
		written, err := config.WriteDefault(home, *cfgPath, opts, *force)
		if err != nil {
			return fail("%v", err)
		}
		if !*noSync && shouldAutoSyncOSService(userHome, home, *cfgPath) {
			if _, err := service.Sync(serviceOptionsFor(userHome, home, "", false, false), opts.AutoStart); err != nil {
				fmt.Fprintf(os.Stderr, "[agentbus] warning: failed to sync OS auto-start service: %v\n", err)
			}
		}
		fmt.Printf("[agentbus] wrote %s (web.enabled=%t, web.ui=%t, web.host=%s, web.port=%d, service.autostart=%t)\n",
			written, opts.WebEnabled, opts.WebUI, opts.WebHost, opts.WebPort, opts.AutoStart)
		if client.Alive(home) {
			fmt.Println("[agentbus] daemon is currently running — restart with `agentbus stop && agentbus serve --detach` to apply changes")
		}
		return 0
	}

	// Subcommand aliases (git 2.46+ style): list, get, set, unset.
	if !wantList && !*getFlag && !*unsetFlag && len(pos) > 0 {
		switch strings.ToLower(pos[0]) {
		case "list":
			wantList = true
			pos = pos[1:]
		case "get":
			*getFlag = true
			pos = pos[1:]
		case "unset":
			*unsetFlag = true
			pos = pos[1:]
		case "set":
			if len(pos) != 3 {
				return fail("usage: agentbus config set <key> <value>")
			}
			return cmdConfigSet(home, userHome, *cfgPath, pos[1], pos[2], *asJSON, *noSync)
		}
	}

	if wantList {
		if len(pos) > 0 {
			return fail("usage: agentbus config --list [--show-origin] [--json] [--reveal]")
		}
		cfg, entries, err := config.Entries(home, *cfgPath, *reveal)
		if err != nil {
			return fail("%v", err)
		}
		if *asJSON {
			printJSON(map[string]any{
				"config_path":   cfg.Path,
				"config_exists": cfg.Exists,
				"entries":       entries,
			})
			return 0
		}
		for _, e := range entries {
			if *showOrigin {
				fmt.Printf("%s\t%s=%s\n", e.Origin, e.Key, e.DisplayValue)
			} else {
				fmt.Printf("%s=%s\n", e.Key, e.DisplayValue)
			}
		}
		return 0
	}

	if *getFlag {
		if len(pos) != 1 {
			return fail("usage: agentbus config --get <key> [--show-origin] [--json] [--reveal]")
		}
		return cmdConfigGet(home, *cfgPath, pos[0], *showOrigin, *asJSON, *reveal)
	}

	if *unsetFlag {
		if len(pos) != 1 {
			return fail("usage: agentbus config --unset <key>")
		}
		return cmdConfigUnset(home, userHome, *cfgPath, pos[0], *asJSON, *noSync)
	}

	// Git-style positional single-key read/write:
	//   agentbus config <key>           -> read
	//   agentbus config <key> <value>   -> write
	if len(pos) == 1 {
		return cmdConfigGet(home, *cfgPath, pos[0], *showOrigin, *asJSON, *reveal)
	}
	if len(pos) == 2 {
		return cmdConfigSet(home, userHome, *cfgPath, pos[0], pos[1], *asJSON, *noSync)
	}
	if len(pos) > 2 {
		return fail("usage: agentbus config [list | get <key> | set <key> <value> | unset <key> | <key> [<value>]]")
	}

	// Default: print resolved configuration overview.
	cfg, entries, err := config.Entries(home, *cfgPath, *reveal)
	if err != nil {
		return fail("%v", err)
	}
	svcStatus := service.Inspect(serviceOptionsFor(userHome, home, *cfgPath, false, false))
	if *asJSON {
		out := struct {
			ConfigPath   string `json:"config_path"`
			ConfigExists bool   `json:"config_exists"`
			Web          struct {
				Enabled  bool   `json:"enabled"`
				UI       bool   `json:"ui"`
				Host     string `json:"host"`
				Port     int    `json:"port"`
				TokenSet bool   `json:"token_set"`
			} `json:"web"`
			Bus     config.BusConfig     `json:"bus"`
			Control config.ControlConfig `json:"control"`
			Service struct {
				AutoStart bool   `json:"autostart"`
				Backend   string `json:"backend"`
				Supported bool   `json:"supported"`
				Installed bool   `json:"installed"`
				Enabled   bool   `json:"enabled"`
				Active    bool   `json:"active"`
				Target    string `json:"target,omitempty"`
				Detail    string `json:"detail,omitempty"`
			} `json:"service"`
			Entries []config.Entry `json:"entries"`
		}{
			ConfigPath:   cfg.Path,
			ConfigExists: cfg.Exists,
			Bus:          cfg.Bus,
			Control:      cfg.Control,
			Entries:      entries,
		}
		out.Web.Enabled = cfg.Web.Enabled
		out.Web.UI = cfg.Web.UI
		out.Web.Host = cfg.Web.Host
		out.Web.Port = cfg.Web.Port
		out.Web.TokenSet = cfg.Web.Token != ""
		out.Service.AutoStart = cfg.Service.AutoStart
		out.Service.Backend = svcStatus.Backend
		out.Service.Supported = svcStatus.Supported
		out.Service.Installed = svcStatus.Installed
		out.Service.Enabled = svcStatus.Enabled
		out.Service.Active = svcStatus.Active
		out.Service.Target = svcStatus.Target
		out.Service.Detail = svcStatus.Detail
		printJSON(out)
		return 0
	}

	byKey := make(map[string]config.Entry, len(entries))
	for _, e := range entries {
		byKey[e.Key] = e
	}
	originTag := func(key string) string {
		e := byKey[key]
		if *showOrigin {
			return "  # " + e.Origin
		}
		if e.EnvOverride {
			return "  # env: " + e.EnvVar
		}
		return ""
	}
	stateStr := "not created (using defaults; run `agentbus config --init` or `agentbus config <key> <value>`)"
	if cfg.Exists {
		stateStr = "loaded"
	}
	tokenStr := "(not set)"
	if cfg.Web.Token != "" {
		if *reveal {
			tokenStr = fmt.Sprintf("%q", cfg.Web.Token)
		} else {
			tokenStr = "(set)"
		}
	}
	svcDetail := svcStatus.Backend
	if svcStatus.Detail != "" {
		svcDetail += ": " + svcStatus.Detail
	}
	fmt.Printf("[agentbus] config: %s (%s)\n", cfg.Path, stateStr)
	fmt.Printf("  [web]\n")
	fmt.Printf("    enabled   = %t%s\n", cfg.Web.Enabled, originTag("web.enabled"))
	fmt.Printf("    ui        = %t%s\n", cfg.Web.UI, originTag("web.ui"))
	fmt.Printf("    host      = %q%s\n", cfg.Web.Host, originTag("web.host"))
	fmt.Printf("    port      = %d%s\n", cfg.Web.Port, originTag("web.port"))
	fmt.Printf("    token     = %s%s\n", tokenStr, originTag("web.token"))
	fmt.Printf("  [bus]\n")
	fmt.Printf("    idle_ttl          = %d%s\n", cfg.Bus.IdleTTLSeconds, originTag("bus.idle_ttl"))
	fmt.Printf("    subagent_idle_ttl = %d%s\n", cfg.Bus.SubagentIdleTTLSeconds, originTag("bus.subagent_idle_ttl"))
	fmt.Printf("    busy_ttl          = %d%s\n", cfg.Bus.BusyTTLSeconds, originTag("bus.busy_ttl"))
	fmt.Printf("  [service]\n")
	fmt.Printf("    autostart = %t%s  (%s)\n", cfg.Service.AutoStart, originTag("service.autostart"), svcDetail)
	fmt.Printf("  [control]\n")
	fmt.Printf("    allow_peer      = %t%s\n", cfg.Control.AllowPeer, originTag("control.allow_peer"))
	fmt.Printf("    max_spawn_depth = %d%s\n", cfg.Control.MaxSpawnDepth, originTag("control.max_spawn_depth"))
	return 0
}

func cmdConfigGet(home, cfgPath, key string, showOrigin, asJSON, reveal bool) int {
	entry, err := config.Get(home, cfgPath, key, reveal)
	if err != nil {
		return fail("%v", err)
	}
	if asJSON {
		printJSON(entry)
		return 0
	}
	if showOrigin {
		fmt.Printf("%s\t%s\n", entry.Origin, entry.DisplayValue)
		return 0
	}
	fmt.Println(entry.DisplayValue)
	return 0
}

func cmdConfigSet(home, userHome, cfgPath, key, rawVal string, asJSON, noSync bool) int {
	target, entry, err := config.SetKey(home, cfgPath, key, rawVal)
	if err != nil {
		return fail("%v", err)
	}
	var svcRes *service.Result
	svcSkippedCustom := false
	var svcErr error
	if entry.Key == "service.autostart" && !noSync {
		if shouldAutoSyncOSService(userHome, home, cfgPath) {
			enabled, _ := entry.Value.(bool)
			r, err := service.Sync(serviceOptionsFor(userHome, home, "", false, false), enabled)
			svcRes = &r
			svcErr = err
		} else {
			svcSkippedCustom = true
		}
	}
	restartNeeded := entry.RestartRequired && client.Alive(home)
	if asJSON {
		payload := map[string]any{
			"ok":               true,
			"key":              entry.Key,
			"config_path":      target,
			"entry":            entry,
			"restart_required": restartNeeded,
		}
		if svcRes != nil {
			payload["service_sync"] = svcRes
		}
		if svcErr != nil {
			payload["service_warning"] = svcErr.Error()
		}
		printJSON(payload)
		return 0
	}
	fmt.Printf("[agentbus] set %s = %s in %s\n", entry.Key, entry.DisplayValue, target)
	if entry.EnvOverride {
		fmt.Printf("[agentbus] note: %s is set in your environment and currently overrides config.toml\n", entry.EnvVar)
	}
	if entry.Key == "service.autostart" && !noSync {
		if svcErr != nil {
			fmt.Fprintf(os.Stderr, "[agentbus] warning: failed to sync OS auto-start service: %v\n", svcErr)
		} else if svcRes != nil {
			if svcRes.Warning != "" {
				fmt.Fprintf(os.Stderr, "[agentbus] warning: %s\n", svcRes.Warning)
			} else if svcRes.Note != "" {
				fmt.Printf("[agentbus] service (%s): %s\n", svcRes.Backend, svcRes.Note)
			}
		} else if svcSkippedCustom {
			fmt.Println("[agentbus] note: custom config/home in use — run `agentbus service install` or `agentbus service uninstall` explicitly to update OS auto-start")
		}
		if enabled, ok := entry.Value.(bool); ok && !enabled {
			fmt.Println("[agentbus] autostart disabled — when the daemon is not running, agents can start it on demand or with `agentbus serve --detach`")
		}
	}
	if restartNeeded {
		fmt.Println("[agentbus] daemon is currently running — restart with `agentbus stop && agentbus serve --detach` to apply changes")
	}
	return 0
}

func cmdConfigUnset(home, userHome, cfgPath, key string, asJSON, noSync bool) int {
	target, removed, entry, err := config.UnsetKey(home, cfgPath, key)
	if err != nil {
		return fail("%v", err)
	}
	var svcRes *service.Result
	var svcErr error
	if entry.Key == "service.autostart" && !noSync && shouldAutoSyncOSService(userHome, home, cfgPath) {
		enabled, _ := entry.Value.(bool)
		r, err := service.Sync(serviceOptionsFor(userHome, home, "", false, false), enabled)
		svcRes = &r
		svcErr = err
	}
	restartNeeded := removed && entry.RestartRequired && client.Alive(home)
	if asJSON {
		payload := map[string]any{
			"ok":               true,
			"key":              entry.Key,
			"removed":          removed,
			"config_path":      target,
			"entry":            entry,
			"restart_required": restartNeeded,
		}
		if svcRes != nil {
			payload["service_sync"] = svcRes
		}
		if svcErr != nil {
			payload["service_warning"] = svcErr.Error()
		}
		printJSON(payload)
		return 0
	}
	if removed {
		fmt.Printf("[agentbus] unset %s in %s (effective: %s, origin: %s)\n", entry.Key, target, entry.DisplayValue, entry.Origin)
	} else {
		fmt.Printf("[agentbus] %s was not set in %s (effective: %s, origin: %s)\n", entry.Key, target, entry.DisplayValue, entry.Origin)
	}
	if svcErr != nil {
		fmt.Fprintf(os.Stderr, "[agentbus] warning: failed to sync OS auto-start service: %v\n", svcErr)
	} else if svcRes != nil && svcRes.Note != "" {
		fmt.Printf("[agentbus] service (%s): %s\n", svcRes.Backend, svcRes.Note)
	}
	if restartNeeded {
		fmt.Println("[agentbus] daemon is currently running — restart with `agentbus stop && agentbus serve --detach` to apply changes")
	}
	return 0
}

func cmdService(args []string) int {
	if len(args) > 0 && (args[0] == "-h" || args[0] == "--help") {
		printCommandHelp(os.Stdout, "service")
		return 0
	}
	action := "status"
	rest := args
	if len(args) > 0 && !strings.HasPrefix(args[0], "-") {
		action = strings.ToLower(strings.TrimSpace(args[0]))
		rest = args[1:]
	}

	home := busHome()
	userHome, _ := os.UserHomeDir()

	switch action {
	case "status":
		fs := newFlagSet("service status")
		asJSON := fs.Bool("json", false, "output as JSON")
		if err := parseFlags(fs, rest); err != nil {
			return failFlags(fs, err)
		}
		cfg, err := config.Load(home)
		if err != nil {
			return fail("%v", err)
		}
		st := service.Inspect(serviceOptionsFor(userHome, home, "", false, false))
		alive := client.Alive(home)
		if *asJSON {
			printJSON(map[string]any{
				"autostart_config": cfg.Service.AutoStart,
				"config_path":      cfg.Path,
				"daemon_running":   alive,
				"socket":           client.SocketPath(home),
				"service":          st,
			})
			return 0
		}
		fmt.Printf("[agentbus] service (%s / %s)\n", st.Platform, st.Backend)
		fmt.Printf("  autostart config: %t (%s)\n", cfg.Service.AutoStart, cfg.Path)
		fmt.Printf("  os service:       installed=%t enabled=%t", st.Installed, st.Enabled)
		if st.Detail != "" {
			fmt.Printf(" (%s)", st.Detail)
		}
		fmt.Println()
		if st.Target != "" {
			fmt.Printf("  target:           %s\n", st.Target)
		}
		if alive {
			fmt.Printf("  daemon:           running (%s)\n", client.SocketPath(home))
		} else {
			fmt.Printf("  daemon:           stopped — start with `agentbus serve --detach` or `agentbus service start`\n")
		}
		return 0

	case "install", "enable":
		fs := newFlagSet("service install")
		noStart := fs.Bool("no-start", false, "register auto-start without starting the daemon now")
		noConfig := fs.Bool("no-config", false, "do not update service.autostart in config.toml")
		asJSON := fs.Bool("json", false, "output as JSON")
		if err := parseFlags(fs, rest); err != nil {
			return failFlags(fs, err)
		}
		if !*noConfig {
			cfg, err := config.Load(home)
			if err == nil && !cfg.Service.AutoStart {
				if _, _, err := config.SetKey(home, "", "service.autostart", "true"); err != nil {
					return fail("%v", err)
				}
			}
		}
		res, err := service.Install(serviceOptionsFor(userHome, home, "", !*noStart, false))
		if err != nil {
			return fail("%v", err)
		}
		if *asJSON {
			printJSON(res)
			return 0
		}
		fmt.Printf("[agentbus] service installed (%s): %s\n", res.Backend, res.Target)
		if res.Note != "" {
			fmt.Printf("[agentbus] %s\n", res.Note)
		}
		if res.Warning != "" {
			fmt.Fprintf(os.Stderr, "[agentbus] warning: %s\n", res.Warning)
		}
		return 0

	case "uninstall", "disable":
		fs := newFlagSet("service uninstall")
		stopNow := fs.Bool("stop", false, "also stop the currently running daemon")
		noConfig := fs.Bool("no-config", false, "do not set service.autostart = false in config.toml")
		asJSON := fs.Bool("json", false, "output as JSON")
		if err := parseFlags(fs, rest); err != nil {
			return failFlags(fs, err)
		}
		if !*noConfig {
			if _, _, err := config.SetKey(home, "", "service.autostart", "false"); err != nil {
				return fail("%v", err)
			}
		}
		res, err := service.Uninstall(serviceOptionsFor(userHome, home, "", false, *stopNow))
		if err != nil {
			return fail("%v", err)
		}
		if *stopNow && client.Alive(home) {
			_ = cmdStop(nil)
		}
		if *asJSON {
			printJSON(res)
			return 0
		}
		fmt.Printf("[agentbus] service uninstalled (%s): %s\n", res.Backend, res.Note)
		fmt.Println("[agentbus] when autostart is disabled, agents can start the daemon on demand or via `agentbus serve --detach`")
		return 0

	case "start":
		fs := newFlagSet("service")
		if err := parseFlags(fs, rest); err != nil {
			return failFlags(fs, err)
		}
		cfg, _ := config.Load(home)
		note, err := service.Start(serviceOptionsFor(userHome, home, "", true, false), cfg.Service.AutoStart)
		if err != nil {
			return fail("%v", err)
		}
		fmt.Printf("[agentbus] %s (%s)\n", note, client.SocketPath(home))
		return 0

	case "stop":
		return cmdStop(rest)

	case "restart":
		fs := newFlagSet("service")
		if err := parseFlags(fs, rest); err != nil {
			return failFlags(fs, err)
		}
		if client.Alive(home) {
			if code := cmdStop(nil); code != 0 {
				return code
			}
		}
		cfg, _ := config.Load(home)
		note, err := service.Start(serviceOptionsFor(userHome, home, "", true, false), cfg.Service.AutoStart)
		if err != nil {
			return fail("%v", err)
		}
		fmt.Printf("[agentbus] %s (%s)\n", note, client.SocketPath(home))
		return 0

	default:
		return fail("usage: agentbus service <status|install|uninstall|start|stop|restart>")
	}
}

func readDaemonPID(home string) int {
	data, err := os.ReadFile(filepath.Join(home, "daemon.pid"))
	if err != nil {
		return 0
	}
	pid, err := strconv.Atoi(strings.TrimSpace(string(data)))
	if err != nil || pid <= 0 {
		return 0
	}
	return pid
}

func cmdStop(args []string) int {
	fs := newFlagSet("stop")
	if err := parseFlags(fs, args); err != nil {
		return failFlags(fs, err)
	}
	home := busHome()
	daemonPID := readDaemonPID(home)
	resp, err := client.Call(home, false, proto.Request{Op: "shutdown"})
	if err != nil {
		fmt.Println("[agentbus] daemon not running")
		return 0
	}
	if !resp.Ok {
		return fail("%s", resp.Error)
	}
	// The daemon finishes writing state and removing the socket after replying;
	// wait briefly so "stop; status" never reports a ghost daemon and Windows
	// upgrades can replace the executable cleanly once the process has exited.
	deadline := time.Now().Add(2 * time.Second)
	for client.Alive(home) && time.Now().Before(deadline) {
		time.Sleep(50 * time.Millisecond)
	}
	if client.Alive(home) {
		return fail("daemon still running after shutdown timeout (%s)", client.SocketPath(home))
	}
	if daemonPID > 0 {
		for procinfo.Alive(daemonPID, "") && time.Now().Before(deadline) {
			time.Sleep(50 * time.Millisecond)
		}
	}
	fmt.Println("[agentbus] daemon stopped")
	return 0
}

func cmdStatus(args []string) int {
	fs := newFlagSet("status")
	asJSON := fs.Bool("json", false, "")
	if err := parseFlags(fs, args); err != nil {
		return failFlags(fs, err)
	}
	home := busHome()
	resp, err := client.Call(home, false, proto.Request{Op: "status"})
	if err != nil {
		fmt.Printf("[agentbus] daemon not running (%s) — start it first with: agentbus serve --detach\n", client.SocketPath(home))
		if cfg, cfgErr := config.Load(home); cfgErr == nil {
			userHome, _ := os.UserHomeDir()
			st := service.Inspect(serviceOptionsFor(userHome, home, "", false, false))
			if !cfg.Service.AutoStart {
				fmt.Println("[agentbus] autostart: disabled in config (`agentbus config service.autostart true` to enable)")
			} else if st.Installed {
				fmt.Printf("[agentbus] autostart: enabled (%s — %s)\n", st.Backend, st.Detail)
			} else {
				fmt.Printf("[agentbus] autostart: enabled in config, OS service not installed (`agentbus service install`)\n")
			}
		}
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
		if resp.WebUIDisabled {
			fmt.Printf("[agentbus] web: http://%s/ (API/A2A only; dashboard UI disabled)\n", resp.WebAddr)
		} else {
			fmt.Printf("[agentbus] web: http://%s/ (code-server: /proxy/%s/)\n",
				resp.WebAddr, webPortOf(resp.WebAddr))
		}
	} else {
		fmt.Println("[agentbus] web: disabled")
	}
	for _, s := range bus.WorkingOnly(resp.Sessions) {
		fmt.Printf("  %s\n", rosterLine(s))
	}
	if idle > 0 {
		fmt.Printf("  (+%d idle: agentbus who --all)\n", idle)
	}
	return 0
}

// autostartDisabledHint is injected once at SessionStart (or Kimi's first
// prompt) when service.autostart is disabled and the daemon is stopped, so the
// agent knows to start the service first before using agentbus.
const autostartDisabledHint = "[agentbus] daemon is not running (autostart disabled in config). If you need agentbus coordination, start it first with: agentbus serve --detach\n"

func hookAutoStartEnabled(home string) bool {
	cfg, err := config.Load(home)
	if err != nil {
		return config.DefaultAutoStart
	}
	return cfg.Service.AutoStart
}

func kimiAutostartHintMarker(home, key string) string {
	sum := sha256.Sum256([]byte("autostart-hint:" + key))
	return filepath.Join(home, "roster", fmt.Sprintf("%x", sum))
}

// kimiRosterMarker is a per-session marker so Kimi's first prompt gets the
// roster exactly once (Kimi ignores SessionStart stdout).
func kimiRosterMarker(home, key string) string {
	sum := sha256.Sum256([]byte(key))
	return filepath.Join(home, "roster", fmt.Sprintf("%x", sum))
}

func kimiFirstRoster(home, key, cwd string, h *hookInput) {
	marker := kimiRosterMarker(home, key)
	if _, err := os.Stat(marker); err == nil {
		return
	}
	if !hookAutoStartEnabled(home) && !client.Alive(home) {
		hintMarker := kimiAutostartHintMarker(home, key)
		if _, err := os.Stat(hintMarker); err != nil {
			fmt.Print(autostartDisabledHint)
			_ = os.MkdirAll(filepath.Dir(hintMarker), 0o700)
			_ = os.WriteFile(hintMarker, []byte("1\n"), 0o600)
		}
		return
	}
	if cwd == "" {
		cwd, _ = os.Getwd()
	}
	pid, pidStart, label := detectAgent()
	label = resolveAgentLabel(label, false, true)
	repo := gitRepo(cwd)
	req := proto.Request{
		Op: "register", ID: key, Want: os.Getenv("AGENTBUS_NAME"), Agent: label, Cwd: cwd,
		Repo: repo, Branch: gitBranch(cwd), Pid: pid, PidStart: pidStart,
	}
	applySessionMeta(&req, resolveSessionMeta(label, key, cwd, h), true)
	resp, err := client.Call(home, true, req)
	if err != nil || !resp.Ok {
		return
	}
	fmt.Print(joinSummary(resp, cwd, repo))
	_ = os.MkdirAll(filepath.Dir(marker), 0o700)
	_ = os.WriteFile(marker, []byte("1\n"), 0o600)
}

type hookInput struct {
	EventName          string          `json:"hook_event_name"`
	SessionID          string          `json:"session_id"`
	Cwd                string          `json:"cwd"`
	ClientType         string          `json:"client_type"`
	AgentState         string          `json:"agentbus_state"`
	WaitMs             int             `json:"wait_ms"`
	Source             string          `json:"source"`
	Trigger            string          `json:"trigger"`
	ToolName           string          `json:"tool_name"`
	ToolNameCC         string          `json:"toolName"`
	ToolInput          json.RawMessage `json:"tool_input"`
	ToolInputCC        json.RawMessage `json:"toolInput"`
	AgyEventName       string          `json:"hookEventName"`
	ConversationID     string          `json:"conversationId"`
	WorkspacePaths     []string        `json:"workspacePaths"`
	TerminationReason  string          `json:"terminationReason"`
	ContinuationActive bool            `json:"continuationActive"`
	FullyIdle          *bool           `json:"fullyIdle"`
	TranscriptPath     string          `json:"transcript_path"`
	TranscriptPathCC   string          `json:"transcriptPath"`
	AgentID            string          `json:"agent_id"`
	AgentIDCC          string          `json:"agentId"`
	AgentType          string          `json:"agent_type"`
	AgentTypeCC        string          `json:"agentType"`
	AgentName          string          `json:"agent_name"`
	AgentNameCC        string          `json:"agentName"`
	HookTitle          string          `json:"title"`
	ParentSessionID    string          `json:"parent_session_id"`
	ParentSessionIDCC  string          `json:"parentSessionId"`
	ParentID           string          `json:"parent_id"`
	ParentIDCC         string          `json:"parentId"`
	TeamName           string          `json:"team_name"`
	TeamNameCC         string          `json:"teamName"`
	Group              string          `json:"group"`
}

func firstNonEmptyStr(vals ...string) string {
	for _, v := range vals {
		if s := strings.TrimSpace(v); s != "" {
			return s
		}
	}
	return ""
}

func resolveMetaAgent(agentLabel string, agy, kimi bool, h *hookInput) string {
	if env := strings.TrimSpace(os.Getenv("AGENTBUS_AGENT")); env != "" {
		return env
	}
	if agy {
		return "antigravity"
	}
	if kimi {
		return "kimi"
	}
	if strings.TrimSpace(agentLabel) != "" {
		return strings.TrimSpace(agentLabel)
	}
	if h != nil && firstNonEmptyStr(h.TranscriptPath, h.TranscriptPathCC) != "" {
		return "claude-code"
	}
	if os.Getenv("ANTIGRAVITY_AGENT") != "" || os.Getenv("ANTIGRAVITY_CONVERSATION_ID") != "" {
		return "antigravity"
	}
	if os.Getenv("CLAUDE_CODE_SESSION_ID") != "" || os.Getenv("CLAUDE_SESSION_ID") != "" {
		return "claude-code"
	}
	if os.Getenv("KIMI_SESSION_ID") != "" {
		return "kimi"
	}
	if os.Getenv("ZCODE_SESSION_ID") != "" {
		return "zcode"
	}
	return ""
}

func resolveSessionMeta(agent, key, cwd string, h *hookInput) sessionmeta.Info {
	in := sessionmeta.Input{
		Agent:     agent,
		SessionID: key,
		Cwd:       cwd,
	}
	if h != nil {
		in.TranscriptPath = firstNonEmptyStr(h.TranscriptPath, h.TranscriptPathCC)
		in.HookTitle = strings.TrimSpace(h.HookTitle)
		in.HookNativeName = firstNonEmptyStr(h.AgentName, h.AgentNameCC, h.AgentType, h.AgentTypeCC)
		in.HookParentID = firstNonEmptyStr(h.ParentSessionID, h.ParentSessionIDCC, h.ParentID, h.ParentIDCC)
		in.HookGroup = firstNonEmptyStr(h.TeamName, h.TeamNameCC, h.Group)
	}
	return sessionmeta.Resolve(in)
}

func applySessionMeta(req *proto.Request, meta sessionmeta.Info, allowWant bool) {
	if allowWant && strings.TrimSpace(req.Want) == "" && meta.Want != "" {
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
					Name:     d.Name,
					NativeID: d.NativeID,
					Role:     d.Role,
					State:    d.State,
				}
			}
		}
	}
}

func nativeDeliveryForHook(h hookInput) *proto.Delivery {
	if os.Getenv("AGENTBUS_PUSH") == "0" {
		return nil
	}
	if h.ClientType == "kimi_code_cli" {
		return &proto.Delivery{Driver: "kimi", Address: os.Getenv("AGENTBUS_KIMI_URL"), NativeID: h.SessionID, Wake: wakeMode(), Token: os.Getenv("AGENTBUS_KIMI_TOKEN")}
	}
	if h.ConversationID != "" || (h.EventName == "" && h.AgyEventName != "") {
		addr := strings.TrimSpace(os.Getenv("ANTIGRAVITY_LS_ADDRESS"))
		token := strings.TrimSpace(os.Getenv("ANTIGRAVITY_CSRF_TOKEN"))
		convID := firstNonEmptyStr(h.ConversationID, h.SessionID, os.Getenv("ANTIGRAVITY_CONVERSATION_ID"))
		if addr != "" && token != "" && convID != "" {
			return &proto.Delivery{
				Driver:    "antigravity",
				Address:   addr,
				NativeID:  convID,
				Wake:      wakeMode(),
				ProjectID: strings.TrimSpace(os.Getenv("ANTIGRAVITY_PROJECT_ID")),
				Bin:       strings.TrimSpace(os.Getenv("ANTIGRAVITY_AGENTAPI_EXE")),
				Token:     token,
			}
		}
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
	if len(args) == 1 && (args[0] == "-h" || args[0] == "--help") {
		printCommandHelp(os.Stdout, "hook")
		return 0
	}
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
	host := recordPidMap(home, key)
	// Kimi's hook contract differs from Claude Code / ZCode: plain stdout is
	// appended to the model context, and Stop blocks by exiting 2 with the
	// reason on stderr (no JSON envelope).
	kimi := h.ClientType == "kimi_code_cli"
	native := nativeDeliveryForHook(h)
	agentLabel := hookAgent(agy, kimi)
	autoStart := hookAutoStartEnabled(home)
	asyncWatch := len(args) == 1 && args[0] == "--async-watch"
	if asyncWatch {
		if eventName != "UserPromptSubmit" {
			return 0
		}
		if !autoStart && !client.Alive(home) {
			return 0
		}
		// Do not force StateWorking here: the synchronous UserPromptSubmit hook
		// already marks the turn working, and setting StateWorking from an async
		// hook can race with a fast Stop and leave a finished turn stuck working.
		msgs, joined := pollForHook(home, key, "", hookPollOptions{waitMs: 540000, activeOnly: true, agent: agentLabel, cwd: cwd})
		if text := formatHookOutput(joined, msgs, ""); text != "" {
			fmt.Print(hookContextJSON(eventName, text))
		}
		return 0
	}
	// When autostart is disabled in config and the daemon is stopped, passive
	// hooks stay silent instead of spawning the daemon behind the user's back;
	// SessionStart (and Kimi's first UserPromptSubmit) injects a concise hint so
	// the agent knows to start the service first with `agentbus serve --detach`.
	if !autoStart && !client.Alive(home) {
		switch eventName {
		case "SessionStart":
			if agy {
				fmt.Print(agyInjectJSON(autostartDisabledHint))
			} else if !kimi {
				fmt.Print(hookContextJSON("SessionStart", autostartDisabledHint))
			}
			return 0
		case "UserPromptSubmit":
			if kimi {
				kimiFirstRoster(home, key, cwd, &h)
			}
			return agyEmpty()
		case "SessionEnd":
			if kimi {
				_ = os.Remove(kimiRosterMarker(home, key))
				_ = os.Remove(kimiAutostartHintMarker(home, key))
			}
			return agyEmpty()
		default:
			return agyEmpty()
		}
	}
	metaAgent := resolveMetaAgent(agentLabel, agy, kimi, &h)
	switch eventName {
	case "SessionStart":
		pid, pidStart, label := detectAgent()
		label = resolveAgentLabel(label, agy, kimi)
		if cwd == "" {
			cwd, _ = os.Getwd()
		}
		repo := gitRepo(cwd)
		req := proto.Request{
			Op: "register", ID: key, Want: os.Getenv("AGENTBUS_NAME"), Agent: label, Cwd: cwd,
			Repo: repo, Branch: gitBranch(cwd), Pid: pid, PidStart: pidStart, Delivery: native,
			// A freshly started session sits at the prompt until its first
			// prompt arrives; that is idle, not "in progress".
			State: bus.StateIdle,
		}
		applySessionMeta(&req, resolveSessionMeta(label, key, cwd, &h), true)
		resp, err := client.Call(home, true, req)
		if err != nil || !resp.Ok {
			hookFail(home, err, resp)
			return agyEmpty()
		}
		summary := joinSummary(resp, cwd, repo)
		if strings.EqualFold(h.Source, "compact") {
			if ref := compactRefresherText(home, key, cwd, repo, resp.Name, agentLabel, native, &h); ref != "" {
				summary = ref
			}
		}
		if agy {
			fmt.Print(agyInjectJSON(summary))
		} else if !kimi {
			fmt.Print(hookContextJSON("SessionStart", summary))
		}
	case "PreCompact", "PreCompress":
		ref := compactRefresherText(home, key, cwd, "", "", agentLabel, native, &h)
		if ref == "" {
			return agyEmpty()
		}
		if agy {
			fmt.Print(agyInjectJSON(ref))
		} else if kimi {
			fmt.Print(ref)
		} else {
			fmt.Print(hookContextJSON(eventName, ref))
		}
	case "UserPromptSubmit":
		if kimi {
			kimiFirstRoster(home, key, cwd, &h)
		}
		meta := resolveSessionMeta(metaAgent, key, cwd, &h)
		msgs, joined, ctrl := pollForHookWithControl(home, key, bus.StateWorking, hookPollOptions{
			delivery: native, agent: agentLabel, cwd: cwd, meta: &meta, hook: &h,
		})
		ctrlText := controlNotice(ctrl)
		if text := formatHookOutput(joined, msgs, ctrlText); text != "" {
			if kimi {
				fmt.Print(text)
			} else if agy {
				fmt.Print(agyInjectJSON(text))
			} else {
				fmt.Print(hookContextJSON(eventName, text))
			}
		} else {
			return agyEmpty()
		}
	case "PreInvocation", "PostInvocation":
		meta := resolveSessionMeta(metaAgent, key, cwd, &h)
		msgs, joined, ctrl := pollForHookWithControl(home, key, bus.StateWorking, hookPollOptions{
			delivery: native, agent: agentLabel, cwd: cwd, meta: &meta, hook: &h,
		})
		if agy && ctrl != nil {
			fmt.Print(agyTerminateJSON(controlNotice(ctrl)))
			return 0
		}
		if text := formatHookOutput(joined, msgs, controlNotice(ctrl)); text != "" {
			if agy {
				fmt.Print(agyInjectJSON(text))
			} else {
				fmt.Print(hookContextJSON(eventName, text))
			}
		} else {
			return agyEmpty()
		}
	case "PreToolUse", "PostToolUse", "PostToolUseFailure", "PostToolBatch", "BeforeTool":
		// Keep tool hooks fast without disk metadata scans; only attach hook
		// payload for lazy recovery if the session was forgotten.
		if eventName == "PreToolUse" || eventName == "BeforeTool" {
			recordPendingCommand(home, key, h, host)
		}
		if kimi {
			peek := false
			resp, err := client.Call(home, true, proto.Request{Op: "poll", ID: key, Ack: &peek, State: bus.StateWorking, Delivery: native})
			if err == nil && !resp.Ok && strings.Contains(resp.Error, "unknown session") {
				_, _, _ = registerForgotten(home, key, bus.StateWorking, cwd, agentLabel, native, &h, nil)
			}
			if eventName == "PreToolUse" || eventName == "PostToolUse" || eventName == "BeforeTool" {
				_ = touchToolFile(home, key, h, cwd)
			}
			return 0
		}
		if agy {
			// Antigravity tool hooks cannot inject context; PreInvocation handles
			// mid-turn delivery before every model call. PreToolUse can still
			// enforce an armed halt/hold directive immediately before a tool runs.
			peek := false
			resp, err := client.Call(home, true, proto.Request{Op: "poll", ID: key, Ack: &peek, State: bus.StateWorking, Delivery: native})
			if err == nil && !resp.Ok && strings.Contains(resp.Error, "unknown session") {
				if reg, _, _ := registerForgotten(home, key, bus.StateWorking, cwd, agentLabel, native, &h, nil); reg != nil {
					resp = *reg
				}
			}
			if (eventName == "PreToolUse" || eventName == "BeforeTool") && resp.Ok && resp.Control != nil {
				fmt.Print(agyDenyToolJSON(controlNotice(resp.Control)))
				return 0
			}
			if eventName == "PreToolUse" || eventName == "PostToolUse" || eventName == "BeforeTool" {
				_ = touchToolFile(home, key, h, cwd)
			}
			return agyEmpty()
		}
		msgs, joined, ctrl := pollForHookWithControl(home, key, bus.StateWorking, hookPollOptions{
			delivery: native, agent: agentLabel, cwd: cwd, hook: &h,
		})
		if (eventName == "PreToolUse" || eventName == "BeforeTool") && ctrl != nil {
			fmt.Print(hookDenyToolJSON(eventName, controlNotice(ctrl)))
			return 0
		}
		warn := ""
		if eventName == "PreToolUse" || eventName == "PostToolUse" || eventName == "BeforeTool" {
			warn = touchToolFile(home, key, h, cwd)
		}
		if text := formatHookOutput(joined, msgs, warn); text != "" {
			fmt.Print(hookContextJSON(eventName, text))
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
		waiting := agy && h.FullyIdle != nil && !*h.FullyIdle
		stopReq := proto.Request{Op: "poll", ID: key, Ack: &peek, State: bus.StateIdle, Waiting: waiting, Delivery: native}
		applySessionMeta(&stopReq, resolveSessionMeta(metaAgent, key, cwd, &h), false)
		resp, err := client.Call(home, true, stopReq)
		if err == nil && !resp.Ok && strings.Contains(resp.Error, "unknown session") {
			if reg, _, _ := registerForgotten(home, key, bus.StateIdle, cwd, agentLabel, native, &h, nil); reg != nil {
				resp, err = client.Call(home, true, stopReq)
			}
		}
		if err != nil || !resp.Ok || len(resp.Messages) == 0 {
			return agyEmpty()
		}
		if resp.Control != nil {
			return agyEmpty()
		}
		if agy && (h.ContinuationActive || isAgyNonContinuableStop(h.TerminationReason)) {
			return agyEmpty()
		}
		if !shouldWakeIdle(resp.Messages, resp.Name) {
			return agyEmpty()
		}
		take := true
		resp, err = client.Call(home, true, proto.Request{Op: "poll", ID: key, Ack: &take, State: bus.StateWorking, Delivery: native})
		if err != nil || !resp.Ok || len(resp.Messages) == 0 {
			_, _ = client.Call(home, true, proto.Request{Op: "poll", ID: key, Ack: &peek, State: bus.StateIdle, Waiting: waiting, Delivery: native})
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
			_ = os.Remove(kimiAutostartHintMarker(home, key))
		}
		_, _ = client.Call(home, false, proto.Request{Op: "leave", ID: key})
		return agyEmpty()
	default:
		return agyEmpty()
	}
	return 0
}

func isAgyNonContinuableStop(reason string) bool {
	switch reason {
	case "USER_CANCELED", "ERROR", "MAX_INVOCATIONS", "MAX_FORCED_INVOCATIONS", "MAX_TOKEN_BUDGET_EXCEEDED",
		"TERMINAL_STEP_TYPE", "TERMINAL_CUSTOM_HOOK", "INJECTED_RESPONSE":
		return true
	default:
		return false
	}
}

var fileEditTools = map[string]bool{
	"Edit":                       true,
	"Write":                      true,
	"MultiEdit":                  true,
	"NotebookEdit":               true,
	"replace_file_content":       true,
	"multi_replace_file_content": true,
	"write_to_file":              true,
	"edit_file":                  true,
	"write_file":                 true,
	"apply_patch":                true,
	"StrReplaceFile":             true,
	"WriteFile":                  true,
}

func isFileEditTool(name string) bool {
	return fileEditTools[name]
}

// extractToolFilePath pulls the target file path from a file-editing tool's
// JSON input payload and resolves relative paths against cwd.
func extractToolFilePath(toolName string, raw json.RawMessage, cwd string) string {
	if len(raw) == 0 || !isFileEditTool(toolName) {
		return ""
	}
	var m map[string]any
	if err := json.Unmarshal(raw, &m); err != nil {
		return ""
	}
	path := ""
	for _, k := range []string{"file_path", "path", "TargetFile", "target_file", "notebook_path", "Path"} {
		if v, ok := m[k].(string); ok && strings.TrimSpace(v) != "" {
			path = strings.TrimSpace(v)
			break
		}
	}
	if path == "" && toolName == "apply_patch" {
		for _, k := range []string{"patch", "input"} {
			if v, ok := m[k].(string); ok {
				for _, line := range strings.Split(v, "\n") {
					line = strings.TrimSpace(line)
					for _, prefix := range []string{"*** Update File: ", "*** Add File: ", "*** Delete File: "} {
						if strings.HasPrefix(line, prefix) {
							path = strings.TrimSpace(strings.TrimPrefix(line, prefix))
							break
						}
					}
					if path != "" {
						break
					}
				}
			}
			if path != "" {
				break
			}
		}
	}
	if path == "" {
		return ""
	}
	if !pathutil.IsAbs(path) {
		base := cwd
		if base == "" {
			base, _ = os.Getwd()
		}
		if base != "" {
			path = filepath.Join(base, path)
		}
	}
	return filepath.Clean(path)
}

func touchToolFile(home, key string, h hookInput, cwd string) string {
	toolName := h.ToolName
	if toolName == "" {
		toolName = h.ToolNameCC
	}
	toolInput := h.ToolInput
	if len(toolInput) == 0 {
		toolInput = h.ToolInputCC
	}
	absPath := extractToolFilePath(toolName, toolInput, cwd)
	if absPath == "" {
		return ""
	}
	resp, err := client.Call(home, true, proto.Request{Op: "touch", ID: key, Path: absPath})
	if err != nil || !resp.Ok || len(resp.Overlaps) == 0 {
		return ""
	}
	return overlapWarning(resp.Overlaps, cwd)
}

func formatHookOutput(joined string, msgs []bus.Msg, extra string) string {
	var parts []string
	if s := strings.TrimSpace(joined); s != "" {
		parts = append(parts, s)
	}
	if len(msgs) > 0 {
		if s := strings.TrimSpace(incomingText(msgs)); s != "" {
			parts = append(parts, s)
		}
	}
	if s := strings.TrimSpace(extra); s != "" {
		parts = append(parts, s)
	}
	if len(parts) == 0 {
		return ""
	}
	return strings.Join(parts, "\n") + "\n"
}

func compactRefresherText(home, key, cwd, repo, knownName, agent string, delivery *proto.Delivery, h *hookInput) string {
	peek := false
	pollResp, err := client.Call(home, true, proto.Request{Op: "poll", ID: key, Ack: &peek, Delivery: delivery})
	if err != nil {
		return ""
	}
	if !pollResp.Ok && strings.Contains(pollResp.Error, "unknown session") {
		if reg, rCwd, rRepo := registerForgotten(home, key, "", cwd, agent, delivery, h, nil); reg != nil {
			knownName = reg.Name
			if cwd == "" {
				cwd = rCwd
			}
			if repo == "" {
				repo = rRepo
			}
			pollResp, err = client.Call(home, true, proto.Request{Op: "poll", ID: key, Ack: &peek, Delivery: delivery})
			if err != nil {
				return ""
			}
		}
	}
	if !pollResp.Ok {
		return ""
	}
	name := pollResp.Name
	if name == "" {
		name = knownName
	}
	if name == "" {
		return ""
	}
	unread := len(pollResp.Messages)
	status := ""
	myRepo := repo
	myCwd := cwd
	repoPeers := 0
	if whoResp, err := client.Call(home, true, proto.Request{Op: "who"}); err == nil && whoResp.Ok {
		for _, s := range whoResp.Sessions {
			if s.ID == key {
				status = s.Status
				if myRepo == "" {
					myRepo = s.Repo
				}
				if myCwd == "" {
					myCwd = s.Cwd
				}
				break
			}
		}
		for _, s := range whoResp.Sessions {
			if s.ID == key || !s.Working {
				continue
			}
			if pathutil.Equal(myRepo, s.Repo) || (myRepo == "" && myCwd != "" && samePath(myCwd, s.Cwd)) {
				repoPeers++
			}
		}
	}
	return compactRefresher(name, status, repoPeers, unread)
}

// wakeMode interprets AGENTBUS_WAKE. Default ("request") wakes an idle session
// for urgent messages and direct requests; "urgent" wakes only for urgent;
// "all" wakes for any message; "none" ("never"/"off") mutes wakeups completely.
func wakeMode() string {
	switch mode := strings.ToLower(strings.TrimSpace(os.Getenv("AGENTBUS_WAKE"))); mode {
	case "none", "never", "off":
		return "none"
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
	return bus.WakesIdlePolicy(msgs, name, wakeMode())
}

type hookPollOptions struct {
	delivery   *proto.Delivery
	waitMs     int
	wakeOnly   bool
	activeOnly bool
	// agent / cwd describe the session for the register a forgotten one needs
	agent string
	cwd   string
	meta  *sessionmeta.Info
	hook  *hookInput
}

// pollForHook polls once and reports the turn state in the same round-trip;
// if the daemon forgot us (state wiped or missed SessionStart), it silently
// re-registers and retries, returning the join summary separately so it is
// never wrapped inside a fake peer-message block.
func pollForHook(home, key, state string, options ...hookPollOptions) ([]bus.Msg, string) {
	msgs, joined, _ := pollForHookWithControl(home, key, state, options...)
	return msgs, joined
}

func pollForHookWithControl(home, key, state string, options ...hookPollOptions) ([]bus.Msg, string, *bus.SessionControl) {
	var opt hookPollOptions
	if len(options) > 0 {
		opt = options[0]
	}
	req := proto.Request{
		Op: "poll", ID: key, State: state, Delivery: opt.delivery,
		WaitMs: opt.waitMs, WakeOnly: opt.wakeOnly, ActiveOnly: opt.activeOnly,
	}
	if opt.meta != nil {
		applySessionMeta(&req, *opt.meta, false)
	}
	resp, err := client.Call(home, true, req)
	if err != nil {
		hookFail(home, err, resp)
		return nil, "", nil
	}
	if resp.Ok {
		return resp.Messages, "", resp.Control
	}
	if strings.Contains(resp.Error, "unknown session") {
		if reg, cwd, repo := registerForgotten(home, key, state, opt.cwd, opt.agent, opt.delivery, opt.hook, opt.meta); reg != nil {
			joined := joinSummary(*reg, cwd, repo)
			if resp, err = client.Call(home, true, req); err == nil && resp.Ok {
				return resp.Messages, joined, resp.Control
			}
			return nil, joined, reg.Control
		}
		return nil, "", nil
	}
	hookFail(home, nil, resp)
	return nil, "", nil
}

// registerForgotten brings a session online when the bus does not know it:
// its SessionStart hook never ran (plugin installed mid-session, a stale
// binary earlier on PATH, a hook that timed out) or the bus state was wiped.
// Every later hook and CLI call of such a session fails with "unknown
// session", so without this it stays offline until it is restarted. *agent*
// names the harness when the caller already knows it; empty means detect it.
func registerForgotten(home, key, state, cwd, agent string, delivery *proto.Delivery, h *hookInput, preResolved *sessionmeta.Info) (*proto.Response, string, string) {
	if cwd == "" {
		cwd, _ = os.Getwd()
	}
	pid, pidStart, label := detectAgent()
	label = resolveAgentLabel(label, agent == "antigravity", agent == "kimi")
	if agent != "" && strings.TrimSpace(os.Getenv("AGENTBUS_AGENT")) == "" {
		label = agent
	}
	repo := gitRepo(cwd)
	req := proto.Request{
		Op: "register", ID: key, Want: os.Getenv("AGENTBUS_NAME"), Agent: label,
		Cwd: cwd, Repo: repo, Branch: gitBranch(cwd),
		Pid: pid, PidStart: pidStart, State: state, Delivery: delivery,
	}
	var meta sessionmeta.Info
	if preResolved != nil {
		meta = *preResolved
	} else {
		meta = resolveSessionMeta(label, key, cwd, h)
	}
	applySessionMeta(&req, meta, true)
	reg, err := client.Call(home, true, req)
	if err != nil || !reg.Ok {
		return nil, cwd, repo
	}
	return &reg, cwd, repo
}

// hookAgent is the harness label for a hook payload that already identifies
// itself (Antigravity or Kimi), so the label does not depend on what a walk
// up the process tree finds.
func hookAgent(agy, kimi bool) string {
	if agy {
		return "antigravity"
	}
	if kimi {
		return "kimi"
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

// unknownSelf reports the daemon's "unknown session" for exactly our own key
// (a bad recipient is reported differently and must not trigger a re-register).
func unknownSelf(resp proto.Response, key string) bool {
	return !resp.Ok && resp.Error == bus.ErrUnknownSession.Error()+": "+key
}

// unknownSelfError explains an identity the bus does not know, with the next
// step, instead of the raw key.
func unknownSelfError(info sessionKeyInfo) proto.Response {
	msg := info.note
	if msg == "" {
		msg = fmt.Sprintf("the bus does not know this shell's session (%s); it re-registers at your next prompt, or run: agentbus register", info.key)
	}
	return proto.Response{Error: msg}
}

// callAs sends a session-scoped request. When the bus does not know a
// harness-trusted session yet (SessionStart hook missed, state wiped, a shell
// whose hook-correlated key was never registered), it is registered and the
// request sent again, so announce / reply / inbox work before the session's
// next hook runs. An untrusted identity is explained, never registered; a
// refused one is not even sent as.
func callAs(info sessionKeyInfo, req proto.Request) (proto.Response, error) {
	home := busHome()
	if info.refused() {
		return unknownSelfError(info), nil
	}
	if req.Delivery == nil {
		req.Delivery = nativeDeliveryForCLI(info.key)
	}
	resp, err := client.Call(home, true, req)
	if err != nil || resp.Ok || !unknownSelf(resp, info.key) {
		return resp, err
	}
	if !info.trusted && !agySession(info.key) {
		return unknownSelfError(info), nil
	}
	agent := ""
	if agySession(info.key) {
		agent = "antigravity"
	}
	if reg, _, _ := registerForgotten(home, info.key, "", "", agent, req.Delivery, nil, nil); reg == nil {
		return resp, err
	}
	return client.Call(home, true, req)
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
	if err := parseFlags(fs, args); err != nil {
		return failFlags(fs, err)
	}
	// --agent asserts the harness, so an inherited variable is judged against it.
	info := resolveCLISession(*agent, *session)
	if info.refused() {
		return fail("%s", info.note)
	}
	key := info.key
	if key == "" {
		return fail("no agent session detected; run inside an agent session or pass --session <key>")
	}
	pid, pstart, label := detectAgent()
	label = resolveAgentLabel(label, false, false)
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
	repo := gitRepo(cwd)
	wantName := strings.TrimSpace(*name)
	if wantName == "" {
		wantName = strings.TrimSpace(os.Getenv("AGENTBUS_NAME"))
	}
	req := proto.Request{
		Op: "register", ID: key, Want: wantName, Agent: label, Cwd: cwd,
		Repo: repo, Branch: gitBranch(cwd), Pid: pid, PidStart: pstart,
		Delivery: nativeDeliveryForCLI(key),
	}
	applySessionMeta(&req, resolveSessionMeta(label, key, cwd, nil), true)
	resp, err := client.Call(busHome(), true, req)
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
	fmt.Print(joinSummary(resp, cwd, repo))
	return 0
}

func cmdWhoami(args []string) int {
	fs := newFlagSet("whoami")
	session := fs.String("session", "", "session key override")
	asJSON := fs.Bool("json", false, "machine-readable output")
	if err := parseFlags(fs, args); err != nil {
		return failFlags(fs, err)
	}
	info := resolveCLISession("", *session)
	if info.refused() {
		return fail("%s", info.note)
	}
	if info.key == "" {
		if *asJSON {
			printJSON(map[string]any{"ok": true, "registered": false, "human": true})
			return 0
		}
		fmt.Println("[agentbus] no agent session detected (human shell — pass --session <key> or run inside an agent)")
		return 0
	}
	resp, err := client.Call(busHome(), true, proto.Request{Op: "who"})
	if err != nil {
		return fail("%v", err)
	}
	if !resp.Ok {
		return fail("%s", resp.Error)
	}
	var self *bus.Session
	for i := range resp.Sessions {
		if resp.Sessions[i].ID == info.key {
			s := resp.Sessions[i]
			self = &s
			break
		}
	}
	if *asJSON {
		printJSON(map[string]any{
			"ok":         true,
			"registered": self != nil,
			"session_id": info.key,
			"session":    self,
		})
		return 0
	}
	if self == nil {
		fmt.Printf("[agentbus] session %s is not registered on the bus yet (run: agentbus announce \"...\" or agentbus register)\n", info.key)
		return 0
	}
	where := tilde(self.Cwd)
	if self.Branch != "" && self.Branch != "HEAD" {
		where += "@" + self.Branch
	}
	line := fmt.Sprintf("[agentbus] you are '%s' (%s) [%s] · %s · %s", self.Name, shortSID(self.ID), self.Agent, sessionActivity(*self), where)
	if self.Status != "" {
		line += fmt.Sprintf(" · %q", truncFor(self.Status, 80))
	}
	fmt.Println(line)
	if self.Capabilities != nil {
		var caps []string
		if self.Capabilities.Push {
			caps = append(caps, "push")
		}
		if self.Capabilities.Wake {
			caps = append(caps, "wake")
		}
		if self.Capabilities.Cancel {
			caps = append(caps, "cancel")
		}
		if self.Capabilities.SoftStop {
			caps = append(caps, "soft-stop")
		}
		if self.Capabilities.Spawn {
			caps = append(caps, "spawn")
		}
		if len(caps) > 0 {
			fmt.Printf("[agentbus] capabilities: %s\n", strings.Join(caps, ", "))
		}
	}
	return 0
}

func cmdWho(args []string) int {
	fs := newFlagSet("who")
	verbose := fs.Bool("v", false, "verbose: pid, branch, full cwd")
	verbose2 := fs.Bool("verbose", false, "alias for -v")
	asJSON := fs.Bool("json", false, "machine-readable output")
	all := fs.Bool("all", false, "include idle sessions (alive but not inside a turn)")
	allShort := fs.Bool("a", false, "alias for --all")
	workingOnly := fs.Bool("working", false, "show only working sessions (even when search filters are set)")
	findQ := fs.String("find", "", "free-text search across name, title, sid, repo, status, and delegates")
	shortQ := fs.String("q", "", "alias for --find")
	sidF := fs.String("sid", "", "filter by session ID or prefix (including swarm delegate native ID)")
	repoF := fs.String("repo", "", "filter by repo name or path substring")
	titleF := fs.String("title", "", "filter by session title or group substring")
	agentF := fs.String("agent", "", "filter by agent harness name")
	if err := parseFlags(fs, args); err != nil {
		return failFlags(fs, err)
	}
	*all = *all || *allShort
	resp, err := client.Call(busHome(), true, proto.Request{Op: "who"})
	if err != nil {
		return fail("%v", err)
	}
	if !resp.Ok {
		return fail("%s", resp.Error)
	}

	query := bus.SearchQuery{
		Query: firstNonEmptyStr(*findQ, *shortQ),
		SID:   strings.TrimSpace(*sidF),
		Repo:  strings.TrimSpace(*repoF),
		Title: strings.TrimSpace(*titleF),
		Agent: strings.TrimSpace(*agentF),
	}
	filtering := hasSearchQuery(query)
	includeIdle := *all || (filtering && !*workingOnly)

	matched := resp.Sessions
	if filtering {
		matched = bus.MatchSessions(resp.Sessions, query)
	}
	if *asJSON {
		if filtering || *workingOnly {
			outResp := resp
			if !includeIdle {
				outResp.Sessions = bus.WorkingOnly(matched)
			} else {
				outResp.Sessions = matched
			}
			printJSON(outResp)
			return 0
		}
		printJSON(resp)
		return 0
	}
	if len(resp.Sessions) == 0 {
		fmt.Println("[agentbus] no live agent sessions (just you)")
		return 0
	}
	working, idle := bus.CountWorking(matched)
	sessions := matched
	if !includeIdle {
		sessions = bus.WorkingOnly(matched)
	} else {
		// Full view: work in progress first, then idle sessions.
		ordered := bus.WorkingOnly(matched)
		for _, s := range matched {
			if !s.Working {
				ordered = append(ordered, s)
			}
		}
		sessions = ordered
	}
	verb := *verbose || *verbose2
	// A shared-PID host keeps idle sessions as long as it lives; one workspace
	// was seen holding 150 of them, and `--all` then overflowed the harness
	// output limit (usage audit F6). Show the freshest idle rows and a hint.
	var hiddenIdle int
	if *all && !*asJSON {
		sessions, hiddenIdle = bus.CapIdleRows(sessions, bus.IdleRowCap)
	}
	if len(sessions) > 0 {
		printRosterOpts(sessions, rosterOptions{
			Verbose:       verb,
			ShowDelegates: *all || verb,
			Query:         query,
		})
	}
	if hiddenIdle > 0 {
		fmt.Printf("[agentbus] +%d older idle session(s) not shown — narrow with --find Q / --repo R / --sid ID / --title T / --agent A\n", hiddenIdle)
	}
	switch {
	case filtering && len(sessions) == 0:
		if *workingOnly && idle > 0 {
			fmt.Printf("[agentbus] no matching working session (%d idle match(es) — omit --working to include idle)\n", idle)
		} else {
			fmt.Println("[agentbus] no matching sessions")
		}
	case filtering:
		// Search output stays clean without extra idle-hint chatter.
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
// By default it lists only sessions currently working; --all adds idle ones,
// and search filters automatically include idle sessions unless --working is set.
func cmdPeers(args []string) int {
	fs := newFlagSet("peers")
	cwdF := fs.String("cwd", "", "workspace directory (default: $PWD)")
	session := fs.String("session", "", "session key override")
	verbose := fs.Bool("v", false, "verbose: pid, branch, full cwd")
	verbose2 := fs.Bool("verbose", false, "alias for -v")
	asJSON := fs.Bool("json", false, "machine-readable output")
	all := fs.Bool("all", false, "include idle sessions (alive but not inside a turn)")
	allShort := fs.Bool("a", false, "alias for --all")
	workingOnly := fs.Bool("working", false, "show only working sessions (even when search filters are set)")
	findQ := fs.String("find", "", "free-text search across name, title, sid, repo, status, and delegates")
	shortQ := fs.String("q", "", "alias for --find")
	sidF := fs.String("sid", "", "filter by session ID or prefix (including swarm delegate native ID)")
	repoF := fs.String("repo", "", "filter by repo name or path substring")
	titleF := fs.String("title", "", "filter by session title or group substring")
	agentF := fs.String("agent", "", "filter by agent harness name")
	if err := parseFlags(fs, args); err != nil {
		return failFlags(fs, err)
	}
	*all = *all || *allShort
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
	selfInfo := resolveCLISession("", *session)
	key := selfInfo.key
	if selfInfo.refused() {
		key = ""
	}
	var self *bus.Session
	var sessions []bus.Session
	for _, s := range resp.Sessions {
		if key != "" && s.ID == key {
			sCopy := s
			self = &sCopy
			continue
		}
		sessions = append(sessions, s)
	}
	for i := range sessions {
		if sessions[i].Repo == "" && sessions[i].Cwd != "" {
			sessions[i].Repo = gitRepo(sessions[i].Cwd)
		}
	}

	query := bus.SearchQuery{
		Query: firstNonEmptyStr(*findQ, *shortQ),
		SID:   strings.TrimSpace(*sidF),
		Repo:  strings.TrimSpace(*repoF),
		Title: strings.TrimSpace(*titleF),
		Agent: strings.TrimSpace(*agentF),
	}
	filtering := hasSearchQuery(query)
	includeIdle := *all || (filtering && !*workingOnly)
	if filtering {
		sessions = bus.MatchSessions(sessions, query)
	}

	repo := gitRepo(cwd)
	same, sameRepo, other := classifyPeers(cwd, repo, sessions)
	// The machine view keeps every peer (respecting explicit search/--working
	// filters); the human table below defaults to working sessions unless --all
	// or a search filter is active.
	if *asJSON {
		if *workingOnly {
			same = bus.WorkingOnly(same)
			sameRepo = bus.WorkingOnly(sameRepo)
			other = bus.WorkingOnly(other)
		}
		printJSON(map[string]any{
			"cwd": cwd, "repo": repo,
			"same_worktree": same, "same_repo": sameRepo, "other": other,
		})
		return 0
	}
	hidden := 0
	if !includeIdle {
		hidden = (len(same) - len(bus.WorkingOnly(same))) + (len(sameRepo) - len(bus.WorkingOnly(sameRepo)))
		same = bus.WorkingOnly(same)
		sameRepo = bus.WorkingOnly(sameRepo)
		other = bus.WorkingOnly(other)
	}
	verb := *verbose || *verbose2
	opts := rosterOptions{
		Verbose:       verb,
		ShowDelegates: *all || verb,
		Query:         query,
	}
	// Name the caller first: without it agents call `who` as well just to
	// learn who they are on the bus (usage audit F1).
	if selfInfo.refused() {
		fmt.Printf("[agentbus] no identity of your own: %s\n", selfInfo.note)
	} else {
		fmt.Print(selfHeader(self))
	}
	fmt.Printf("[agentbus] workspace %s%s\n", tilde(cwd), func() string {
		if repo != "" {
			return " · repo " + tilde(repo)
		}
		return ""
	}())
	// Cap idle rows across all three groups with a shared budget (prioritising
	// same-worktree, then same-repo, then other) so even a single workspace with
	// 150 idle sessions stays compact (usage audit F6).
	var hiddenIdle int
	if *all {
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
	if len(same) == 0 && len(sameRepo) == 0 {
		if filtering && len(other) == 0 {
			if *workingOnly && hidden > 0 {
				fmt.Printf("[agentbus] no matching working peer in this workspace (%d idle match(es) — omit --working to include idle)\n", hidden)
			} else {
				fmt.Println("[agentbus] no matching peer sessions")
			}
		} else if hidden > 0 {
			if filtering && *workingOnly {
				fmt.Printf("[agentbus] no matching working peer in this workspace (%d idle match(es) — omit --working to include idle)\n", hidden)
			} else {
				fmt.Printf("[agentbus] no parallel session working in this workspace (%d idle) — agentbus peers --all\n", hidden)
			}
		} else {
			fmt.Println("[agentbus] no parallel session working in this workspace")
		}
	} else {
		if len(same) > 0 {
			fmt.Printf("SAME WORKTREE (%d) — coordinate before editing shared files\n", len(same))
			printRosterOpts(same, opts)
		}
		if len(sameRepo) > 0 {
			fmt.Printf("SAME REPO, OTHER WORKTREE (%d)\n", len(sameRepo))
			printRosterOpts(sameRepo, opts)
		}
	}
	if len(other) > 0 {
		heading := "OTHER WORKING SESSIONS"
		if includeIdle {
			heading = "OTHER SESSIONS"
		}
		fmt.Printf("%s (%d)\n", heading, len(other))
		printRosterOpts(other, opts)
	}
	if hidden > 0 {
		if filtering && *workingOnly {
			fmt.Printf("[agentbus] %d matching idle session(s) in this workspace hidden — omit --working to include idle\n", hidden)
		} else {
			fmt.Printf("[agentbus] %d idle session(s) in this workspace hidden (finished or waiting) — agentbus peers --all\n", hidden)
		}
	}
	if hiddenIdle > 0 {
		fmt.Printf("[agentbus] +%d older idle session(s) not shown — narrow with --find Q / --repo R / --sid ID / --title T / --agent A\n", hiddenIdle)
	}
	return 0
}

// cmdState reports the calling session's turn state for integrations that do
// not run the hook entrypoint. Hooks do this automatically, so agents rarely
// need it.
func cmdState(args []string) int {
	fs := newFlagSet("state")
	session := fs.String("session", "", "session key override")
	if err := parseFlags(fs, args); err != nil {
		return failFlags(fs, err)
	}
	if fs.NArg() < 1 {
		return fail("usage: agentbus state working|idle")
	}
	info, code := requireSession(*session)
	if code != 0 {
		return code
	}
	state := strings.ToLower(strings.TrimSpace(fs.Arg(0)))
	resp, err := callAs(info, proto.Request{Op: "state", ID: info.key, State: state})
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
	if err := parseFlags(fs, args); err != nil {
		return failFlags(fs, err)
	}
	if fs.NArg() < 1 {
		return fail("usage: agentbus announce \"<what you're doing>\" (help: agentbus announce --help)")
	}
	info, code := requireSession(*session)
	if code != 0 {
		return code
	}
	status := strings.Join(fs.Args(), " ")
	resp, err := callAs(info, proto.Request{Op: "announce", ID: info.key, Status: status})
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

type targetListFlag []string

func (t *targetListFlag) String() string { return strings.Join(*t, ",") }
func (t *targetListFlag) Set(v string) error {
	if s := strings.TrimSpace(v); s != "" {
		*t = append(*t, s)
	}
	return nil
}

// splitTargetSpecs expands comma-separated target lists (e.g. "alice,bob")
// while keeping selector values that may legitimately contain commas
// ("title:foo, bar", "repo:...") intact.
func splitTargetSpecs(raw []string) []string {
	var out []string
	seen := map[string]bool{}
	add := func(v string) {
		v = strings.TrimSpace(v)
		if v == "" {
			return
		}
		key := strings.ToLower(v)
		if seen[key] {
			return
		}
		seen[key] = true
		out = append(out, v)
	}
	for _, item := range raw {
		item = strings.TrimSpace(item)
		if item == "" {
			continue
		}
		low := strings.ToLower(item)
		if strings.HasPrefix(low, "title:") || strings.HasPrefix(low, "repo:") || !strings.Contains(item, ",") {
			add(item)
			continue
		}
		for _, part := range strings.Split(item, ",") {
			add(part)
		}
	}
	return out
}

// targetsAndBody accepts `<target|a,b> "message"` or repeatable `--to <target> "message"`.
func targetsAndBody(args []string, toFlags []string) (targets []string, body string, ok bool) {
	if len(toFlags) > 0 {
		if len(args) != 1 {
			return nil, "", false
		}
		targets = splitTargetSpecs(toFlags)
		return targets, args[0], len(targets) > 0
	}
	if len(args) < 2 {
		return nil, "", false
	}
	targets = splitTargetSpecs([]string{args[0]})
	return targets, strings.Join(args[1:], " "), len(targets) > 0
}

// targetAndBody accepts `<target> "message"` or `--to <target> "message"`.
// The flag form is what agents reach for first: reply and the MCP tools name
// the recipient `to` (usage audit F5).
func targetAndBody(args []string, toFlag string) (target, body string, ok bool) {
	if to := strings.TrimSpace(toFlag); to != "" {
		if len(args) >= 2 {
			return "", "", false // target given twice
		}
		return to, strings.Join(args, " "), len(args) >= 1
	}
	if len(args) < 2 {
		return "", "", false
	}
	return args[0], strings.Join(args[1:], " "), true
}

func broadcastBreakdown(resp proto.Response) string {
	if resp.Recipients <= 0 || resp.IdleRecipients <= 0 {
		return ""
	}
	return fmt.Sprintf(" (%d working, %d idle)", resp.WorkingRecipients, resp.IdleRecipients)
}

func cmdSend(args []string) int {
	fs := newFlagSet("send")
	session := fs.String("session", "", "session key override")
	from := fs.String("from", "", "sender name override (humans default to \"user\")")
	kind := fs.String("kind", "chat", "chat|request|reply|notice|urgent")
	kindAlias := fs.String("type", "", "alias for --kind")
	replyTo := fs.String("reply-to", "", "messageId this replies to")
	global := fs.Bool("global", false, "broadcast across all repos (default for 'all' is same repo)")
	workingOnly := fs.Bool("working", false, "with target all: send only to currently working sessions")
	var toFlags targetListFlag
	fs.Var(&toFlags, "to", "target (same as the positional <target>; repeatable)")
	asJSON := fs.Bool("json", false, "")
	if err := parseFlags(fs, args); err != nil {
		return failFlags(fs, err)
	}
	if *kindAlias != "" {
		*kind = *kindAlias
	}
	targets, body, ok := targetsAndBody(fs.Args(), []string(toFlags))
	if !ok {
		return fail("usage: agentbus send <target|a,b|all> \"message\" (help: agentbus send --help)")
	}
	if err := guardBody(body); err != nil {
		return fail("%v", err)
	}
	var info sessionKeyInfo
	baseReq := proto.Request{Op: "send", Body: body, Kind: *kind, ReplyTo: *replyTo, Global: *global, WorkingOnly: *workingOnly}
	if *from != "" && *session == "" {
		baseReq.From = *from
	} else if info = resolveCLISession("", *session); info.key != "" {
		baseReq.ID = info.key
	}
	var jsonResults []proto.Response
	failed := false
	for _, to := range targets {
		req := baseReq
		req.To = to
		isBroadcast := strings.EqualFold(to, "all") || strings.EqualFold(to, "#all")
		if isBroadcast && !*global && req.ID == "" {
			if cwd, err := os.Getwd(); err == nil {
				req.Repo = gitRepo(cwd)
			}
		}
		resp, err := callAs(info, req)
		if err != nil {
			if len(targets) == 1 {
				return fail("%v", err)
			}
			failed = true
			if *asJSON {
				jsonResults = append(jsonResults, proto.Response{Ok: false, Peer: to, Error: err.Error()})
			} else {
				fmt.Fprintf(os.Stderr, "agentbus: %s: %v\n", to, err)
			}
			continue
		}
		if !resp.Ok {
			if len(targets) == 1 {
				return fail("%s", resp.Error)
			}
			failed = true
			if *asJSON {
				resp.Peer = to
				jsonResults = append(jsonResults, resp)
			} else {
				fmt.Fprintf(os.Stderr, "agentbus: %s: %s\n", to, resp.Error)
			}
			continue
		}
		if *asJSON {
			if len(targets) == 1 {
				printJSON(resp)
				return 0
			}
			jsonResults = append(jsonResults, resp)
			continue
		}
		skipNote := ""
		if resp.Skipped > 0 {
			skipNote = fmt.Sprintf(" (%d in other repos skipped; pass --global to include)", resp.Skipped)
		}
		peer := resp.Peer
		if peer == "" {
			peer = strings.ToLower(to)
		}
		switch {
		case resp.Dup:
			if len(targets) > 1 {
				fmt.Printf("[agentbus] identical message to '%s' sent moments ago — suppressed\n", peer)
			} else {
				fmt.Println("[agentbus] identical message sent moments ago — suppressed")
			}
		case isBroadcast:
			breakdown := broadcastBreakdown(resp)
			if strings.EqualFold(*kind, "request") {
				fmt.Printf("[agentbus] broadcast request queued for %d session(s)%s%s — replies are optional and it will not wake idle sessions\n", resp.Recipients, breakdown, skipNote)
			} else {
				fmt.Printf("[agentbus] broadcast queued for %d session(s)%s%s\n", resp.Recipients, breakdown, skipNote)
			}
		case resp.RelayedVia != "":
			if strings.EqualFold(*kind, "request") {
				fmt.Printf("[agentbus] request relayed to @%s via %s (%s) (a reply is expected)\n", resp.RelayedTarget, resp.RelayedVia, resp.MsgID)
			} else {
				fmt.Printf("[agentbus] relayed to @%s via %s (%s)\n", resp.RelayedTarget, resp.RelayedVia, resp.MsgID)
			}
		case strings.EqualFold(*kind, "request"):
			fmt.Printf("[agentbus] request %s queued for '%s' (a reply is expected; native push wakes an idle peer when available)\n", resp.MsgID, peer)
		default:
			fmt.Printf("[agentbus] message %s queued for '%s'\n", resp.MsgID, peer)
		}
		if resp.DeliveryWarning != "" && !resp.Dup {
			fmt.Printf("[agentbus] note: %s\n", resp.DeliveryWarning)
		}
	}
	if *asJSON {
		printJSON(map[string]any{"ok": !failed, "results": jsonResults})
	}
	if failed {
		return 1
	}
	return 0
}

func cmdReceipt(args []string) int {
	fs := newFlagSet("receipt")
	asJSON := fs.Bool("json", false, "")
	if err := parseFlags(fs, args); err != nil {
		return failFlags(fs, err)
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

// cmdAsk: request-reply. Sends kind=request (or kind=urgent with --urgent /
// --kind urgent) and blocks (long-poll) for the peer's answer, which is
// printed and thereby consumed (no double delivery).
func cmdAsk(args []string) int {
	fs := newFlagSet("ask")
	session := fs.String("session", "", "session key override")
	waitS := fs.Int("wait", bus.DefaultAskWaitSeconds(), "seconds to wait for the reply (0 = queue and return now)")
	urgent := fs.Bool("urgent", false, "send as kind=urgent (real emergencies / human requests only)")
	kindFlag := fs.String("kind", bus.KindRequest, "request (default) | urgent")
	toFlag := fs.String("to", "", "target (same as the positional <target>)")
	asJSON := fs.Bool("json", false, "")
	if err := parseFlags(fs, args); err != nil {
		return failFlags(fs, err)
	}
	if *waitS < 0 {
		return fail("--wait must be >= 0")
	}
	askKind := strings.ToLower(strings.TrimSpace(*kindFlag))
	if askKind == "" {
		askKind = bus.KindRequest
	}
	if *urgent {
		askKind = bus.KindUrgent
	}
	if askKind != bus.KindRequest && askKind != bus.KindUrgent {
		return fail("ask --kind must be request or urgent (help: agentbus ask --help)")
	}
	to, body, ok := targetAndBody(fs.Args(), *toFlag)
	if !ok {
		return fail("usage: agentbus ask <target> \"question\" (help: agentbus ask --help)")
	}
	info, code := requireSession(*session)
	if code != 0 {
		return code
	}
	if err := guardBody(body); err != nil {
		return fail("%v", err)
	}
	resp, err := callAs(info, proto.Request{
		Op: "ask", ID: info.key, To: to, Body: body, Kind: askKind, WaitMs: *waitS * 1000,
	})
	if err != nil {
		return fail("%v", err)
	}
	if !resp.Ok {
		return fail("%s", resp.Error)
	}
	if *asJSON {
		printJSON(resp)
		if len(resp.Messages) == 0 && (*waitS > 0 || resp.TargetGone) {
			return 1
		}
		return 0
	}
	peer := resp.Peer
	if peer == "" {
		peer = strings.ToLower(to)
	}
	if len(resp.Messages) == 0 {
		if resp.TargetGone {
			fmt.Printf("[agentbus] '%s' left the bus while waiting for a reply — carry on\n", peer)
			return 1
		}
		if *waitS == 0 {
			if resp.Dup {
				fmt.Printf("[agentbus] identical request to '%s' was already queued moments ago (%s) — suppressed\n", peer, resp.MsgID)
			} else if resp.RelayedVia != "" {
				fmt.Printf("[agentbus] request %s relayed to @%s via %s; the reply will arrive in your context automatically (receipt %s)\n", resp.MsgID, resp.RelayedTarget, resp.RelayedVia, resp.MsgID)
			} else {
				fmt.Printf("[agentbus] request %s queued for '%s'; the reply will arrive in your context automatically — no need to poll\n", resp.MsgID, peer)
			}
			if resp.DeliveryWarning != "" {
				fmt.Printf("[agentbus] note: %s\n", resp.DeliveryWarning)
			}
			return 0
		}
		if resp.RelayedVia != "" {
			fmt.Printf("[agentbus] no reply from @%s via %s within %ds — the request stays queued and a late reply will arrive in your context automatically; carry on\n",
				resp.RelayedTarget, resp.RelayedVia, *waitS)
			if resp.DeliveryWarning != "" {
				fmt.Printf("[agentbus] note: %s\n", resp.DeliveryWarning)
			}
			return 1
		}
		if resp.PushError != "" {
			fmt.Printf("[agentbus] no reply from '%s' within %ds — native push failed (%s); the request stays queued for its next turn, carry on\n",
				peer, *waitS, resp.PushError)
			return 1
		}
		if resp.DeliveryWarning != "" {
			fmt.Printf("[agentbus] no reply from '%s' within %ds — %s; the request stays queued and a late reply will arrive in your context automatically, so carry on\n",
				peer, *waitS, resp.DeliveryWarning)
			return 1
		}
		fmt.Printf("[agentbus] no reply from '%s' within %ds — the request stays queued and a late reply will arrive in your context automatically, so carry on (the peer may be mid-task, or idle on a harness without native push; roster: agentbus who)\n",
			peer, *waitS)
		return 1
	}
	m := resp.Messages[0]
	if resp.RelayedVia != "" {
		fmt.Printf("[agentbus] reply from %s (relayed to @%s):\n%s\n", m.From, resp.RelayedTarget, m.Body)
		return 0
	}
	fmt.Printf("[agentbus] reply from %s:\n%s\n", m.From, m.Body)
	return 0
}

// cmdReply: answer the most recent peer message (kind=reply with replyTo set),
// so agents do not need to track message ids themselves.
func cmdReply(args []string) int {
	fs := newFlagSet("reply")
	session := fs.String("session", "", "session key override")
	to := fs.String("to", "", "reply to this peer (default: the most recent peer message)")
	if err := parseFlags(fs, args); err != nil {
		return failFlags(fs, err)
	}
	if fs.NArg() < 1 {
		return fail("usage: agentbus reply \"message\" [--to <name>] (help: agentbus reply --help)")
	}
	info, code := requireSession(*session)
	if code != 0 {
		return code
	}
	body := strings.Join(fs.Args(), " ")
	if err := guardBody(body); err != nil {
		return fail("%v", err)
	}
	resp, err := callAs(info, proto.Request{Op: "reply", ID: info.key, To: *to, Body: body})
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
	fs := newFlagSet("primer")
	if err := parseFlags(fs, args); err != nil {
		return failFlags(fs, err)
	}
	fmt.Print(primerText())
	return 0
}

// cmdNotify: one-way notice (kind=notice) — delivered at the next natural
// boundary, never wakes an idle session, no reply expected.
func cmdNotify(args []string) int {
	fs := newFlagSet("notify")
	session := fs.String("session", "", "session key override")
	from := fs.String("from", "", "sender name override")
	global := fs.Bool("global", false, "broadcast across all repos (default for 'all' is same repo)")
	workingOnly := fs.Bool("working", false, "with target all: send only to currently working sessions")
	var toFlags targetListFlag
	fs.Var(&toFlags, "to", "target (same as the positional <target>; repeatable)")
	asJSON := fs.Bool("json", false, "")
	if err := parseFlags(fs, args); err != nil {
		return failFlags(fs, err)
	}
	targets, body, ok := targetsAndBody(fs.Args(), []string(toFlags))
	if !ok {
		// The common miss is `notify "status"` — publishing one's own status is announce.
		return fail("usage: agentbus notify <target|a,b|all> \"information\" — to publish your own status use: agentbus announce \"...\" (help: agentbus notify --help)")
	}
	if err := guardBody(body); err != nil {
		return fail("%v", err)
	}
	baseReq := proto.Request{Op: "send", Body: body, Kind: "notice", Global: *global, WorkingOnly: *workingOnly}
	var info sessionKeyInfo
	if *from != "" && *session == "" {
		baseReq.From = *from
	} else if info = resolveCLISession("", *session); info.key != "" {
		baseReq.ID = info.key
	}
	var jsonResults []proto.Response
	failed := false
	for _, to := range targets {
		req := baseReq
		req.To = to
		isBroadcast := strings.EqualFold(to, "all") || strings.EqualFold(to, "#all")
		if isBroadcast && !*global && req.ID == "" {
			if cwd, err := os.Getwd(); err == nil {
				req.Repo = gitRepo(cwd)
			}
		}
		resp, err := callAs(info, req)
		if err != nil {
			if len(targets) == 1 {
				return fail("%v", err)
			}
			failed = true
			if *asJSON {
				jsonResults = append(jsonResults, proto.Response{Ok: false, Peer: to, Error: err.Error()})
			} else {
				fmt.Fprintf(os.Stderr, "agentbus: %s: %v\n", to, err)
			}
			continue
		}
		if !resp.Ok {
			if len(targets) == 1 {
				return fail("%s", resp.Error)
			}
			failed = true
			if *asJSON {
				resp.Peer = to
				jsonResults = append(jsonResults, resp)
			} else {
				fmt.Fprintf(os.Stderr, "agentbus: %s: %s\n", to, resp.Error)
			}
			continue
		}
		if *asJSON {
			if len(targets) == 1 {
				printJSON(resp)
				return 0
			}
			jsonResults = append(jsonResults, resp)
			continue
		}
		if resp.Dup {
			if len(targets) > 1 {
				fmt.Printf("[agentbus] identical notice to '%s' sent moments ago — suppressed\n", to)
			} else {
				fmt.Println("[agentbus] identical notice sent moments ago — suppressed")
			}
			continue
		}
		if resp.RelayedVia != "" {
			fmt.Printf("[agentbus] relayed to @%s via %s (%s)\n", resp.RelayedTarget, resp.RelayedVia, resp.MsgID)
		} else if !isBroadcast && len(targets) > 1 {
			peer := resp.Peer
			if peer == "" {
				peer = strings.ToLower(to)
			}
			fmt.Printf("[agentbus] notice %s queued for '%s'\n", resp.MsgID, peer)
		} else {
			skipNote := ""
			if resp.Skipped > 0 {
				skipNote = fmt.Sprintf(" (%d in other repos skipped; pass --global to include)", resp.Skipped)
			}
			fmt.Printf("[agentbus] notice queued for %d session(s)%s%s\n", resp.Recipients, broadcastBreakdown(resp), skipNote)
		}
		if resp.DeliveryWarning != "" {
			fmt.Printf("[agentbus] note: %s\n", resp.DeliveryWarning)
		}
	}
	if *asJSON {
		printJSON(map[string]any{"ok": !failed, "results": jsonResults})
	}
	if failed {
		return 1
	}
	return 0
}

// cmdMcp runs agentbus as a stdio MCP server for harnesses without lifecycle
// hooks or native delivery.
func cmdMcp(args []string) int {
	fs := newFlagSet("mcp")
	if err := parseFlags(fs, args); err != nil {
		return failFlags(fs, err)
	}
	if err := mcp.Run(); err != nil {
		return fail("mcp: %v", err)
	}
	return 0
}

// inboxEmptyText is the empty-inbox reply plus the newest message already
// delivered to this session, when there is one.
func inboxEmptyText(home, key string, waited bool) string {
	text := "[agentbus] no new messages"
	if waited {
		text += " (waited)"
	}
	if m, ok := lastDelivered(home, key); ok {
		text += fmt.Sprintf(" · last delivered %s: %s", agoWords(time.Since(time.Unix(m.Ts, 0))), msgCompact(m))
	}
	text = truncFor(text, 400)
	return text + "\n[agentbus] peer mail is injected automatically at your next tool call; no need to poll\n"
}

// lastDelivered returns the newest message in the session's delivered history.
func lastDelivered(home, key string) (bus.Msg, bool) {
	resp, err := client.Call(home, true, proto.Request{Op: "mine", ID: key})
	if err != nil || !resp.Ok || len(resp.Mine) == 0 {
		return bus.Msg{}, false
	}
	return resp.Mine[len(resp.Mine)-1], true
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

func cmdInbox(args []string) int {
	fs := newFlagSet("inbox")
	session := fs.String("session", "", "session key override")
	waitS := fs.Int("wait", 0, "long-poll up to N seconds")
	peek := fs.Bool("peek", false, "read without marking delivered")
	history := fs.Bool("history", false, "also show recently delivered messages")
	allFlag := fs.Bool("all", false, "alias for --history")
	asJSON := fs.Bool("json", false, "")
	if err := parseFlags(fs, args); err != nil {
		return failFlags(fs, err)
	}
	showHistory := *history || *allFlag
	info, code := requireSession(*session)
	if code != 0 {
		return code
	}
	ack := !*peek
	resp, err := callAs(info, proto.Request{
		Op: "poll", ID: info.key, Ack: &ack, WaitMs: *waitS * 1000,
	})
	if err != nil {
		return fail("%v", err)
	}
	if !resp.Ok {
		return fail("%s", resp.Error)
	}
	var mine []bus.Msg
	if showHistory {
		if mr, err := client.Call(busHome(), true, proto.Request{Op: "mine", ID: info.key}); err == nil && mr.Ok {
			mine = mr.Mine
		}
	}
	if *asJSON {
		if showHistory {
			resp.Mine = mine
		}
		printJSON(resp)
		return 0
	}
	if len(resp.Messages) == 0 {
		if showHistory {
			if len(mine) == 0 {
				fmt.Print(inboxEmptyText(busHome(), info.key, *waitS > 0))
				return 0
			}
			fmt.Println("[agentbus] no unread messages; recently delivered:")
			for _, m := range mine {
				fmt.Printf("  %s %s\n", formatLogTime(m.Ts), msgCompact(m))
			}
			return 0
		}
		// Three out of four inbox checks in the recorded usage found nothing.
		// Show the newest delivered message so one check settles "did I miss
		// it?" without another round of peeking (usage audit F3).
		fmt.Print(inboxEmptyText(busHome(), info.key, *waitS > 0))
		return 0
	}
	fmt.Print(incomingText(resp.Messages))
	if showHistory && len(mine) > 0 {
		unreadIDs := make(map[string]bool, len(resp.Messages))
		for _, m := range resp.Messages {
			unreadIDs[m.ID] = true
		}
		var older []bus.Msg
		for _, m := range mine {
			if !unreadIDs[m.ID] {
				older = append(older, m)
			}
		}
		if len(older) > 0 {
			fmt.Println("[agentbus] previously delivered:")
			for _, m := range older {
				fmt.Printf("  %s %s\n", formatLogTime(m.Ts), msgCompact(m))
			}
		}
	}
	return 0
}

func parseIdleDuration(raw string) (int64, error) {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return 24 * 3600, nil
	}
	if n, err := strconv.ParseInt(raw, 10, 64); err == nil {
		if n < 0 {
			return 0, fmt.Errorf("--idle must be >= 0")
		}
		return n, nil
	}
	d, err := time.ParseDuration(raw)
	if err != nil {
		return 0, fmt.Errorf("invalid --idle duration %q (use e.g. 24h, 30m, or seconds)", raw)
	}
	if d < 0 {
		return 0, fmt.Errorf("--idle must be >= 0")
	}
	return int64(d.Seconds()), nil
}

func cmdPrune(args []string) int {
	fs := newFlagSet("prune")
	idle := fs.String("idle", "24h", "evict idle sessions older than this duration (e.g. 24h, 30m, or seconds)")
	all := fs.Bool("all", false, "evict all currently idle sessions")
	asJSON := fs.Bool("json", false, "")
	if err := parseFlags(fs, args); err != nil {
		return failFlags(fs, err)
	}
	var maxIdleSec int64
	if !*all {
		sec, err := parseIdleDuration(*idle)
		if err != nil {
			return fail("%v", err)
		}
		maxIdleSec = sec
	}
	resp, err := client.Call(busHome(), true, proto.Request{Op: "prune", MaxIdleSec: maxIdleSec})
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
	fmt.Printf("[agentbus] pruned %d idle session(s)\n", resp.Pruned)
	return 0
}

func cmdLeave(args []string) int {
	fs := newFlagSet("leave")
	session := fs.String("session", "", "session key override")
	if err := parseFlags(fs, args); err != nil {
		return failFlags(fs, err)
	}
	info, code := requireSession(*session)
	if code != 0 {
		return code
	}
	key := info.key
	home := busHome()
	if !client.Alive(home) {
		fmt.Println("[agentbus] daemon not running (already offline)")
		return 0
	}
	resp, err := client.Call(home, false, proto.Request{Op: "leave", ID: key})
	if err != nil {
		return fail("%v", err)
	}
	if !resp.Ok {
		return fail("%s", resp.Error)
	}
	fmt.Println("[agentbus] left the bus")
	return 0
}

func formatLogTime(ts int64) string {
	return time.Unix(ts, 0).Format("01-02 15:04:05")
}

func cmdLog(args []string) int {
	fs := newFlagSet("log")
	n := fs.Int("n", 20, "number of messages")
	if err := parseFlags(fs, args); err != nil {
		return failFlags(fs, err)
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
		fmt.Printf("%s %s\n", formatLogTime(m.Ts), msgCompact(m))
	}
	return 0
}

func cmdDoctor(args []string) int {
	fs := newFlagSet("doctor")
	probe := fs.Bool("probe", false, "run live identity, hook-env, and daemon latency probe")
	if err := parseFlags(fs, args); err != nil {
		return failFlags(fs, err)
	}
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
	pingStart := time.Now()
	pingResp, pingErr := client.Call(home, false, proto.Request{Op: "ping"})
	pingRTT := time.Since(pingStart)
	if pingErr == nil && pingResp.Ok {
		extra := ""
		if started {
			extra = " (just auto-started)"
		}
		note(true, "daemon: reachable at %s%s (ping %s)", client.SocketPath(home), extra, pingRTT.Round(100*time.Microsecond))
	} else {
		note(false, "daemon: NOT reachable at %s (see %s)", client.SocketPath(home), filepath.Join(home, "daemon.log"))
	}
	daemonVersion := pingResp.Version
	if st, err := client.Call(home, true, proto.Request{Op: "status"}); err == nil && st.Ok {
		if st.Version != "" {
			daemonVersion = st.Version
		}
		working, idle := bus.CountWorking(st.Sessions)
		note(true, "sessions: %d live (%d working, %d idle)", len(st.Sessions), working, idle)
		if daemonVersion != "" && daemonVersion != server.Version {
			fmt.Printf("[warn] daemon version drift: daemon is v%s, CLI is v%s — restart with `agentbus stop && agentbus serve --detach`\n",
				daemonVersion, server.Version)
		}
	}

	procPid, _, procLabel := detectAgent()
	resolvedLabel := resolveAgentLabel(procLabel, false, false)
	idInfo := resolveSessionKey("")
	resolvedKey, sessDisplay := idInfo.key, idInfo.key
	switch {
	case idInfo.refused():
		// An inherited variable: shown, but never peeked or acted as.
		resolvedKey = ""
		sessDisplay = "refused: " + idInfo.note
	case resolvedKey == "":
		sessDisplay = "none (human)"
	}
	pingDisplay := "unreachable"
	if pingErr == nil && pingResp.Ok {
		pingDisplay = pingRTT.Round(100 * time.Microsecond).String()
	}
	fmt.Printf("[ok] identity: harness=%s session=%s ping=%s\n", resolvedLabel, sessDisplay, pingDisplay)
	if *probe {
		fmt.Printf("     probe: procinfo pid=%d label=%s\n", procPid, procLabel)
		var setEnvs []string
		for _, k := range []string{
			"AGENTBUS_SESSION_ID", "AGENTBUS_AGENT", "ANTIGRAVITY_CONVERSATION_ID",
			"ANTIGRAVITY_AGENT", "ANTIGRAVITY_LS_ADDRESS", "CLAUDE_CODE_SESSION_ID",
			"CLAUDE_SESSION_ID", "ZCODE_SESSION_ID", "KIMI_SESSION_ID",
		} {
			if os.Getenv(k) != "" {
				setEnvs = append(setEnvs, k)
			}
		}
		if len(setEnvs) == 0 {
			fmt.Println("     probe: session env vars: (none)")
		} else {
			fmt.Printf("     probe: session env vars: %s\n", strings.Join(setEnvs, ", "))
		}
		if resolvedKey != "" && pingErr == nil && pingResp.Ok {
			peek := false
			if pr, err := client.Call(home, false, proto.Request{Op: "poll", ID: resolvedKey, Ack: &peek}); err == nil && pr.Ok {
				fmt.Printf("     probe: registered as '%s' (%d unread)\n", pr.Name, len(pr.Messages))
			} else {
				fmt.Println("     probe: not currently registered on daemon")
			}
		}
	}

	cfg, cfgErr := config.Load(home)
	if cfgErr != nil {
		note(false, "config: %v", cfgErr)
		cfg = config.DefaultConfig(home)
	} else if cfg.Exists {
		fmt.Printf("[ok] config: %s\n", cfg.Path)
	} else {
		fmt.Printf("[--] config: %s (not created; using defaults — `agentbus config --init`)\n", cfg.Path)
	}

	userHome, _ := os.UserHomeDir()
	svcStatus := service.Inspect(serviceOptionsFor(userHome, home, "", false, false))
	if !cfg.Service.AutoStart {
		fmt.Println("[--] autostart: disabled in config (daemon starts on demand; run `agentbus serve --detach` to start manually)")
	} else if svcStatus.Installed {
		fmt.Printf("[ok] autostart: enabled (%s — %s)\n", svcStatus.Backend, svcStatus.Detail)
	} else if svcStatus.Supported {
		fmt.Printf("[--] autostart: enabled in config, OS service not installed — run `agentbus service install` or `agentbus setup`\n")
	} else {
		fmt.Printf("[--] autostart: unsupported on %s (daemon starts on demand)\n", svcStatus.Platform)
	}

	webOpts := web.OptionsFromConfig(cfg.Web)
	if !webOpts.Enabled {
		fmt.Println("[--] web: disabled (config / AGENTBUS_WEB=0)")
	} else if web.CheckHTTP(webOpts) {
		addr := web.AddrFor(webOpts)
		if !webOpts.UI {
			fmt.Printf("[ok] web: http://%s/ (API/A2A active; dashboard UI disabled)\n", addr)
		} else {
			fmt.Printf("[ok] web: http://%s/ (code-server: /proxy/%s/)\n", addr, webPortOf(addr))
		}
	} else {
		note(false, "web: not reachable on %s (port busy? see config.toml or AGENTBUS_WEB_PORT)", web.AddrFor(webOpts))
	}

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
		filepath.Join(claudeConfigDir(userHome), "skills", "agentbus", "SKILL.md"),
		filepath.Join(kimiCodeHomeDir(userHome), "skills", "agentbus", "SKILL.md"),
		filepath.Join(userHome, ".kimi", "skills", "agentbus", "SKILL.md"),
		filepath.Join(userHome, ".codex", "skills", "agentbus", "SKILL.md"),
		filepath.Join(userHome, ".gemini", "config", "plugins", "agentbus", "skills", "agentbus", "SKILL.md"),
	}
	if codexHome := strings.TrimSpace(os.Getenv("CODEX_HOME")); codexHome != "" {
		skillPaths = append(skillPaths, filepath.Join(codexHome, "skills", "agentbus", "SKILL.md"))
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

	if p, err := lookPathAgentbus(); err == nil {
		fmt.Printf("[ok] PATH: agentbus resolves to %s\n", p)
		shadowCheck(os.Stdout, p, self)
		npmShadowCheck(os.Stdout, p, userHome)
	} else {
		note(false, "PATH: agentbus not found (%v) — hooks must be able to run `agentbus`; add %s to PATH", err, filepath.Dir(self))
	}

	if ok {
		fmt.Println("doctor: all core checks passed")
		return 0
	}
	return 1
}

func isJSWrapper(path string) bool {
	real, err := filepath.EvalSymlinks(path)
	if err != nil {
		real = path
	}
	ext := strings.ToLower(filepath.Ext(real))
	if ext == ".js" || ext == ".mjs" || ext == ".cjs" {
		return true
	}
	f, err := os.Open(real)
	if err != nil {
		return false
	}
	defer f.Close()
	buf := make([]byte, 4096)
	n, _ := f.Read(buf)
	head := strings.ToLower(string(buf[:n]))
	if runtime.GOOS == "windows" && (ext == ".cmd" || ext == ".bat") {
		return strings.Contains(head, "node") && strings.Contains(head, "agentbus")
	}
	return strings.HasPrefix(head, "#!") && strings.Contains(head, "node")
}

func nativeLocalCandidates(userHome string) []string {
	var out []string
	if runtime.GOOS == "windows" {
		if localAppData := strings.TrimSpace(os.Getenv("LOCALAPPDATA")); localAppData != "" {
			out = append(out, filepath.Join(localAppData, "Programs", "agentbus", "bin", agentbusBinaryName()))
		}
	}
	if userHome != "" {
		out = append(out, filepath.Join(userHome, ".local", "bin", agentbusBinaryName()))
	}
	return out
}

// npmShadowCheck warns when PATH resolves to an npm JS wrapper while a native
// Go binary already exists in the standard local install location.
func npmShadowCheck(w io.Writer, resolved, userHome string) {
	if !isJSWrapper(resolved) {
		return
	}
	resReal, _ := filepath.EvalSymlinks(resolved)
	for _, localNative := range nativeLocalCandidates(userHome) {
		info, err := os.Stat(localNative)
		if err != nil || info.IsDir() || isJSWrapper(localNative) {
			continue
		}
		natReal, _ := filepath.EvalSymlinks(localNative)
		if resReal != "" && natReal != "" && pathutil.Equal(resReal, natReal) {
			return
		}
		fmt.Fprintf(w, "[warn] PATH: %s is an npm JS wrapper while native Go binary exists at %s — put %s earlier on PATH or remove the global npm wrapper to avoid Node startup overhead on every hook\n",
			tilde(resolved), tilde(localNative), tilde(filepath.Dir(localNative)))
		return
	}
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
		for _, name := range agentbusCommandNames() {
			candidate := filepath.Join(dir, name)
			key := pathutil.Key(candidate)
			if seen[key] {
				continue
			}
			seen[key] = true
			if real, err := filepath.EvalSymlinks(candidate); err == nil && pathutil.Equal(real, selfReal) {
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
			if pathutil.Equal(candidate, resolved) {
				where = "first on PATH here"
			}
			out = append(out, fmt.Sprintf("PATH: agentbus v%s at %s (%s) — hooks and CLI calls run that"+
				" build in any shell where it comes first; replace or remove it",
				v, tilde(candidate), where))
		}
	}
	return out
}

func lookPathAgentbus() (string, error) {
	resolved, err := exec.LookPath("agentbus")
	if err == nil || !errors.Is(err, exec.ErrDot) {
		return resolved, err
	}
	for _, dir := range filepath.SplitList(os.Getenv("PATH")) {
		if !filepath.IsAbs(dir) {
			continue
		}
		for _, name := range agentbusCommandNames() {
			candidate := filepath.Join(dir, name)
			info, statErr := os.Stat(candidate)
			if statErr != nil || info.IsDir() {
				continue
			}
			if runtime.GOOS != "windows" && info.Mode().Perm()&0o111 == 0 {
				continue
			}
			return candidate, nil
		}
	}
	return "", err
}

func agentbusBinaryName() string {
	if runtime.GOOS == "windows" {
		return "agentbus.exe"
	}
	return "agentbus"
}

func agentbusCommandNames() []string {
	if runtime.GOOS == "windows" {
		return []string{"agentbus.exe", "agentbus.cmd", "agentbus.bat"}
	}
	return []string{"agentbus"}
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
	var cmd *exec.Cmd
	ext := strings.ToLower(filepath.Ext(bin))
	if runtime.GOOS == "windows" && (ext == ".cmd" || ext == ".bat") {
		comspec := os.Getenv("ComSpec")
		if comspec == "" {
			comspec = "cmd.exe"
		}
		cmd = exec.CommandContext(ctx, comspec, "/d", "/c", bin, "version")
	} else {
		cmd = exec.CommandContext(ctx, bin, "version")
	}
	out, err := cmd.Output()
	if err != nil {
		return ""
	}
	return strings.TrimSpace(string(out))
}

func printJSON(v any) {
	data, _ := json.MarshalIndent(v, "", "  ")
	fmt.Println(string(data))
}
