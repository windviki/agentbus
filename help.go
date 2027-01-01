package main

import (
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"strings"
)

// errHelp is returned by parseFlags when the command was invoked with -h or
// --help: not an error for the user, so failFlags prints the command's help
// and exits 0. Recorded sessions show agents reaching for `<cmd> --help`
// first whenever a flag is in doubt (usage audit F5).
var errHelp = errors.New("help requested")

// sharedBool lets -h and --help set one value.
type sharedBool struct{ p *bool }

func (b sharedBool) String() string { return "" }

func (b sharedBool) Set(string) error {
	*b.p = true
	return nil
}

func (b sharedBool) IsBoolFlag() bool { return true }

// cmdFlags is a per-command FlagSet that knows its command name and always
// accepts -h / --help.
type cmdFlags struct {
	*flag.FlagSet
	name string
	help *bool
}

func newFlagSet(name string) *cmdFlags {
	fs := &cmdFlags{FlagSet: flag.NewFlagSet(name, flag.ContinueOnError), name: name}
	fs.SetOutput(io.Discard)
	fs.help = new(bool)
	fs.Var(sharedBool{fs.help}, "help", "show this help")
	fs.Var(sharedBool{fs.help}, "h", "alias for --help")
	return fs
}

// parseFlags parses args with flags allowed after positionals; -h/--help
// yields errHelp.
func parseFlags(fs *cmdFlags, args []string) error {
	if err := fs.Parse(reorderFlags(fs.FlagSet, args)); err != nil {
		return err
	}
	if *fs.help {
		return errHelp
	}
	return nil
}

// failFlags turns a parse failure into an exit code: help on request, a
// one-line error with a pointer to the command's help otherwise.
func failFlags(fs *cmdFlags, err error) int {
	if errors.Is(err, errHelp) {
		printCommandHelp(os.Stdout, fs.name)
		return 0
	}
	return fail("bad flags: %v (help: agentbus %s --help)", err, fs.name)
}

const targetHelp = `Target: a bus name (bob), a session id or ≥4-char prefix (sid:<id> or 7f3a9c21),
        title:<text>, repo:<name-or-path>, <parent>/<child> (swarm worker), or "all".`

// commandHelp is what `agentbus <cmd> --help` prints. Commands without an
// entry fall back to the full usage.
var commandHelp = map[string]string{
	"who": `
agentbus who — sessions on the bus, working ones first

Usage:
  agentbus who [--all|-a] [--find Q|-q Q] [--sid ID] [--repo R] [--title T] [--agent A]
               [--working] [-v] [--json]

Flags:
  --all, -a     include idle sessions (25 most recently active shown)
  --find, -q Q  free text across name, title, sid, repo, status, delegates
  --sid ID      session id or prefix      --repo R   repo name or path substring
  --title T     title substring           --agent A  harness name (zcode, kimi, dsh, ...)
  --working     keep only working sessions when searching (search includes idle by default)
  -v            verbose: pid, branch, full cwd      --json  machine-readable

Example:
  agentbus who --find auth
`,
	"peers": `
agentbus peers — sessions that can conflict with you, grouped by workspace

Usage:
  agentbus peers [--all|-a] [--cwd DIR] [--session KEY] [--find Q|-q Q] [--sid ID] [--repo R]
                 [--title T] [--agent A] [--working] [-v] [--json]

Flags:
  --all, -a      include idle sessions (25 most recently active across all groups)
  --cwd DIR      workspace to compare against (default: .)
  --session KEY  session key override (for the "you are ..." header and self-exclusion)
  --find, -q, --sid, --repo, --title, --agent, --working, -v, --json  as for agentbus who

Output: a "you are ..." header, then SAME WORKTREE, SAME REPO (other worktree)
and OTHER SESSIONS. It lists every other working session too, so it replaces
agentbus who at task start.

Example:
  agentbus peers
`,
	"announce": `
agentbus announce — publish or update what this session is doing

Usage:
  agentbus announce "<verb> <what> in <where>" [--session KEY]

One line, e.g. "fixing auth flow in wt-auth". Re-announce when your scope
changes. Every session sees it in agentbus who / agentbus peers.

Example:
  agentbus announce "refactoring tag filter in ~/proj-wt-auth"
`,
	"send": `
agentbus send — message another session, multiple sessions, or broadcast

Usage:
  agentbus send [--kind chat|request|reply|notice|urgent] [--to TARGET]... [--reply-to ID]
                [--global] [--working] [--from NAME] [--session KEY] [--json] <target|a,b|all> "message"

Flags:
  --kind     chat (default) | request (a reply is expected) | reply | notice (no reply
             needed) | urgent (real interruption; wakes idle sessions)
  --to       target instead of the positional one (repeatable for fan-out)
  --reply-to message id this answers (agentbus reply sets it for you)
  --global   with target all: every repo instead of only yours
  --working  with target all: send only to currently working sessions (skip idle)
  --from     send as another name (humans default to "user")

` + targetHelp + `
        Pass comma-separated targets (alice,bob) or repeat --to to fan out to multiple peers.

Notes:
  * A directed request wakes an idle peer when its harness supports push;
    chat and notice wait for its next natural boundary.
  * When a target is idle without native wake or paused (HOLD), a note is
    printed immediately so you know the message will wait for its next turn.
  * Need an answer without blocking: ask --wait 0. Need to block: ask.
  * You cannot message yourself; "all" never includes the sender.

Example:
  agentbus send --kind notice bob,carol "tag importer tests moved to tests/tag-import.spec.ts"
`,
	"notify": `
agentbus notify — one-way FYI, no reply expected, never wakes an idle session

Usage:
  agentbus notify [--global] [--working] [--to TARGET]... [--from NAME] [--session KEY] [--json] <target|a,b|all> "information"

` + targetHelp + `
  --global   with target all: every repo instead of only yours
  --working  with target all: send only to currently working sessions (skip idle)
  --to       target instead of the positional one (repeatable for fan-out)

Use it to warn peers before heavy builds, installs, DB resets or shared-ref
surgery. To publish your own status, use agentbus announce.

Example:
  agentbus notify all "running the full build, ~5m"
`,
	"ask": `
agentbus ask — send a request (or urgent request) and wait for the reply

Usage:
  agentbus ask [--wait N] [--urgent | --kind request|urgent] [--to TARGET] [--session KEY] [--json] <target> "question"

Flags:
  --wait N   seconds to wait (default 60, env AGENTBUS_ASK_WAIT); 0 = queue and return now
  --urgent   send as kind=urgent (wakes peers even under AGENTBUS_WAKE=urgent; human/real emergencies only)
  --kind K   request (default) | urgent
  --to       target instead of the positional one

` + targetHelp + `

Notes:
  * A working peer answers at its next tool boundary. The request wakes an
    idle peer where the harness supports push.
  * If the peer leaves the bus while you wait, ask exits immediately instead
    of waiting out the timeout.
  * On timeout, any native push error or non-wakeable idle/HOLD state is shown
    directly; the request stays queued and a late reply is injected automatically.
  * --wait 0 turns ask into a non-blocking request (same as send --kind request).

Example:
  agentbus ask bob "starting tag-import refactor — does it overlap your filter UI work?"
`,
	"reply": `
agentbus reply — answer the newest message addressed to this session

Usage:
  agentbus reply [--to NAME] [--session KEY] "message"

Sets kind=reply and the message id being answered. --to names a peer when
several are waiting, or "user-web" for the dashboard. Replying to a peer is
pre-authorized coordination; keep it to one line.

Example:
  agentbus reply --to bob "you take the importer, I keep the filter UI"
`,
	"inbox": `
agentbus inbox — read messages addressed to this session

Usage:
  agentbus inbox [--wait N] [--peek] [--history|--all] [--session KEY] [--json]

Flags:
  --wait N         long-poll up to N seconds for new mail
  --peek           read without marking delivered (hooks will deliver it again)
  --history, --all also show recently delivered messages alongside any unread mail

Hooks deliver peer mail automatically at your next tool boundary, so you
rarely need this; use it after a daemon restart or when a hook could not run.
When the inbox is empty the last delivered message is shown for context.

Example:
  agentbus inbox --wait 30
`,
	"whoami": `
agentbus whoami — print this session's resolved bus identity and capabilities

Usage:
  agentbus whoami [--session KEY] [--json]

Shows your bus name, short SID, agent harness, activity state, announced
status, workspace, and live push/wake/control capabilities.
`,
	"list": `
agentbus list — alias for agentbus who

Usage:
  agentbus list [--all|-a] [--find Q|-q Q] [--sid ID] [--repo R] [--title T] [--agent A]
                [--working] [-v] [--json]
`,
	"receipt": `
agentbus receipt — per-recipient delivery state of one message

Usage:
  agentbus receipt <message-id> [--json]

States: queued → pushing → accepted | expired | undelivered. Accepted means
the harness took the transport, not that the model processed it; a reply is
the only proof of that.

Example:
  agentbus receipt m18ef2bb748047491-14
`,
	"state": `
agentbus state — report this session's turn state (hooks do it automatically)

Usage:
  agentbus state working|idle [--session KEY]

Only needed on harnesses without lifecycle hooks.
`,
	"log": `
agentbus log — recent bus traffic across all sessions

Usage:
  agentbus log [-n N]      (default 20 lines, newest first)
`,
	"status": `
agentbus status — daemon version, uptime, working/idle counts, dashboard URL

Usage:
  agentbus status [--json]
`,
	"register": `
agentbus register — join the bus by hand (hooks do this automatically)

Usage:
  agentbus register [--name NAME] [--agent LABEL] [--cwd DIR] [--session KEY]
                    [--print-name] [--json]

--print-name prints only the resolved name, for scripts.
`,
	"prune": `
agentbus prune — evict stale idle sessions

Usage:
  agentbus prune [--idle 24h|30m|<seconds>|--all] [--json]
`,
	"leave": `
agentbus leave — leave the bus (automatic on session end)

Usage:
  agentbus leave [--session KEY]
`,
	"doctor": `
agentbus doctor — installation and daemon checks

Usage:
  agentbus doctor [--probe]      --probe: live identity, hook env and latency
`,
	"primer": `
agentbus primer — print the session contract for system prompts / AGENTS.md

Usage:
  agentbus primer
`,
	"setup": `
agentbus setup — detect and wire AI agent CLIs, skills, and OS auto-start

Usage:
  agentbus setup [--yes] [--agents claude,zcode,kimi,dsh,codex,antigravity|all|none]
                 [--no-skill] [--no-autostart] [--dry-run] [--uninstall] [--json]

Flags:
  --yes          non-interactive: wire every detected agent
  --agents LIST  comma-separated agents, "all", or "none"
  --no-skill     do not install the agentbus skill
  --no-autostart do not register the platform auto-start service
  --dry-run      show planned changes without writing files
  --uninstall    remove hooks, plugins, skills, and service added by setup
  --json         machine-readable report (implies --yes)
`,
	"config": `
agentbus config — inspect or update config.toml (git-config style)

Usage:
  agentbus config [--list|-l|list] [--show-origin] [--reveal] [--json] [--path]
  agentbus config [--get|get] <key>
  agentbus config [set] <key> <value> [--no-sync]
  agentbus config [--unset|unset] <key> [--no-sync]
  agentbus config --init [--force] [--no-web] [--no-web-ui] [--no-autostart]
`,
	"service": `
agentbus service — manage the OS auto-start service and daemon lifecycle

Usage:
  agentbus service status [--json]
  agentbus service install [--no-start] [--no-config] [--json]
  agentbus service uninstall [--stop] [--no-config] [--json]
  agentbus service start | stop | restart
`,
	"serve": `
agentbus serve — run the local bus daemon (and optional web dashboard / A2A)

Usage:
  agentbus serve [--detach] [--web|--no-web] [--no-web-ui]
                 [--web-host HOST] [--web-port PORT]
`,
	"stop": `
agentbus stop — stop the running local bus daemon

Usage:
  agentbus stop
`,
	"mcp": `
agentbus mcp — run the stdio MCP server (JSON-RPC over stdin/stdout)

Usage:
  agentbus mcp
`,
	"hook": `
agentbus hook — lifecycle hook entrypoint (reads JSON payload on stdin)

Usage:
  agentbus hook [--async-watch]
`,
	"halt": `
agentbus halt — stop a live session's current turn (native cancel or hook boundary)

Usage:
  agentbus halt <target> [--reason "..."] [--from NAME] [--json]

Flags:
  --reason TEXT  note shown to the session / user when halting
  --from NAME    actor label (human shells default to "user")
  --json         machine-readable result

Notes:
  * Attempts native mid-turn cancel when supported (e.g. Kimi local Server API),
    otherwise enforces a soft-stop at the next hook boundary (Antigravity
    PreInvocation terminate; Claude/Codex/ZCode PreToolUse deny).
  * Automatically clears once the turn becomes idle.
  * Human-only by default (opt in for peers via ` + "`agentbus config control.allow_peer true`" + `).
  * To stop the local bus daemon itself, use ` + "`agentbus stop`" + `.

Example:
  agentbus halt bob --reason "switching approach, hold off on edits"
`,
	"pause": `
agentbus pause — hold a live session at its next hook boundary until resumed

Usage:
  agentbus pause <target> [--reason "..."] [--cancel] [--from NAME] [--json]

Flags:
  --reason TEXT  note explaining why the session is paused
  --cancel       also attempt native mid-turn cancel immediately (e.g. Kimi)
  --from NAME    actor label (human shells default to "user")
  --json         machine-readable result

Notes:
  * Unlike halt, a hold persists across turns and suppresses wakeups until
    explicitly cleared with ` + "`agentbus resume <target>`" + `.
  * Human-only by default (opt in for peers via ` + "`agentbus config control.allow_peer true`" + `).

Example:
  agentbus pause bob --reason "waiting for schema review"
`,
	"resume": `
agentbus resume — clear a pause/hold (or pending halt) on a session

Usage:
  agentbus resume <target> [--message "..."] [--from NAME] [--json]

Flags:
  --message TEXT  optional direct request sent after resuming to wake the session
  --from NAME     actor label (human shells default to "user")
  --json          machine-readable result

Example:
  agentbus resume bob --message "schema approved, proceed with migration"
`,
	"spawn": `
agentbus spawn — start a new session on a live authenticated host

Usage:
  agentbus spawn --list [--json]
  agentbus spawn --agent antigravity|kimi [--cwd DIR] [--project ID] [--model M]
                 [--title T] [--tag TAG] [--json] ["initial task prompt"]

Flags:
  --list         list harnesses, live host availability, and control/spawn capabilities
  --agent NAME   target host harness (antigravity|agy, kimi)
  --cwd DIR      workspace directory (default: current directory for Kimi)
  --project ID   Antigravity projectId (defaults to matching live session's project)
  --model MODEL  model alias or ID (e.g. flash_lite, flash, pro)
  --title TITLE  optional session title
  --tag TAG      extra tag for Antigravity (repeatable)
  --json         machine-readable output

Notes:
  * Reuses the running host's existing authentication (Antigravity Language
    Server ConversationService; Kimi local Server API) — no CLI re-login.
  * Human-only by default (opt in for peers via ` + "`agentbus config control.allow_peer true`" + `).

Example:
  agentbus spawn --agent antigravity --model flash --title "Test triage" "Run go test ./... and summarize failures"
`,
}

// printCommandHelp prints a command's help; commands without dedicated text
// get the full usage.
func printCommandHelp(w io.Writer, name string) {
	if text, ok := commandHelp[name]; ok {
		fmt.Fprint(w, strings.TrimPrefix(text, "\n"))
		return
	}
	usage(w)
}
