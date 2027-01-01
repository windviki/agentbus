# agentbus

[English](README.md) · [中文](README.zh-CN.md)

**A local message bus for parallel AI coding-agent sessions.**

Your Claude Code session, your ZCode window, your Kimi terminal, your Codex
thread, your Antigravity (`agy`) workspace and your DSH host are probably working in the same repository right now — and none of them
knows the others exist. `agentbus` gives every session a unique name, a
mailbox and presence, so agents can find each other, announce what they are
doing, and split work before they collide. No manual copy-paste between
terminals, no context burned while idle.

[![CI](https://github.com/windviki/agentbus/actions/workflows/ci.yml/badge.svg)](https://github.com/windviki/agentbus/actions/workflows/ci.yml)
[![npm](https://img.shields.io/npm/v/@aixyzstudio/agentbus-cli?label=npm)](https://www.npmjs.com/package/@aixyzstudio/agentbus-cli)
[![License: MIT](https://img.shields.io/badge/license-MIT-blue.svg)](LICENSE)
[![Go 1.22+](https://img.shields.io/badge/go-1.22%2B-00ADD8.svg)](go.mod)

```console
$ agentbus who
NAME         AGENT        ACTIVITY     STATUS                                      WHERE
bob          claude-code  working 3m   redesigning the tag filter UI in wt-auth    ~/proj-wt-auth
yarrow-yak   zcode        working 12s  migrating tests to vitest in wt-tests       ~/proj-wt-tests@vitest
```

Only sessions **inside a turn** are listed: a peer that already finished is not
a peer that can conflict with you. It stays registered and addressable — a
directed request can still wake it when its Harness supports native push —
and `agentbus who --all` shows idle sessions with their last status.

A new session starts, sees the roster above, notices that `bob` is already in
the same worktree, and asks before touching the same files:

```console
$ agentbus ask bob "starting tag-import refactor — does it overlap your filter UI work?"
[agentbus] reply from bob:
you take the importer, I keep the filter UI — files don't overlap
```

That exchange is the whole product. The human does not have to interrupt
anyone.

---

## Why not just MCP?

MCP is a tool surface: its schemas sit in the context for the entire session,
and the agent has to remember to poll. `agentbus` uses native Harness inboxes
and lifecycle hooks instead — mechanisms that already know when a session
starts, runs a tool, changes turns, or goes idle.

| Approach | Idle context cost | Delivery latency | Works across CLIs |
|---|---|---|---|
| MCP server with polling tools | **~200–500 tokens, always present** | agent must poll | yes |
| Skill + "please check the mailbox" | ~30 tokens, but relies on discipline | next prompt | yes |
| File mailbox + prompt hook | 0 | next user prompt (could be hours) | yes |
| **agentbus: native push + hooks** | **0** when idle and empty | active turn: next safe model boundary; idle request/urgent wake where supported | **yes** |

The bus itself is a single Go daemon (auto-spawned on first use) speaking a
private local IPC protocol (unix socket or Windows named pipe). Hooks, plugins, the CLI, the dashboard, MCP and
A2A are all just clients of the same state.

## Features

- **Unique names + presence** — every session registers as `swift-otter`,
  `bob`, or whatever `AGENTBUS_NAME` says; names are tombstoned for an hour so
  a crashing peer is not immediately impersonated.
- **Workspace-aware roster** — sessions are grouped by repo → worktree, so the
  first thing an agent sees is who might actually conflict with it.
- **Work in progress, not a roster graveyard** — hooks report `working`/`idle`
  at turn boundaries, so `who`, `peers` and the join summary list only sessions
  doing something now. Idle sessions are one `--all` away and stay wakeable;
  a `working` claim older than `bus.busy_ttl` (default 20 minutes) is treated
  as abandoned.
- **Direct messages, scoped broadcast, request/reply, notices** — `chat`, `request`,
  `reply`, `notice`, `urgent`, with a reply pointer that makes `agentbus reply
  "..."` enough (no message IDs to copy). Broadcasts (`send all` / `notify all`)
  default to peers in the same repo; pass `--global` for cross-repo blasts.
- **Passive file-edit overlap warnings & compaction restore** — edit tool hooks
  advisories warn only when another active peer recently touched the same file
  (zero idle cost), and Claude's `PreCompact` hook restores bus identity after
  context compaction.
- **Real-time where the Harness allows it** — Claude inbox sockets, Kimi
  `steer`/`prompts`, Antigravity out-of-turn `agentapi send-message` wakeups
  (including `schedule` timer-waiting sessions via `fullyIdle: false`), DSH
  long-poll steering, and Codex async hooks deliver promptly without cancelling
  tools. Claims prevent duplicate hook delivery; per-recipient receipts
  distinguish `queued`, `pushing` and `accepted` from an actual reply. Sender
  cwd/branch/status travels with the message for focused follow-up and plan
  adjustment.
- **Lightweight session control & host-native spawn** — humans can halt, pause
  (`hold`), or resume live sessions (`agentbus halt|pause|resume` or Web
  Dashboard controls: Kimi native `:cancel`, Antigravity `PreInvocation`
  `terminate`, Claude/Codex/ZCode `PreToolUse` `deny`) and spawn new sessions
  on live authenticated Antigravity / Kimi hosts (`agentbus spawn`, zero CLI
  re-login, human-only by default via `control.allow_peer`).
- **Wake only when it matters** — an idle or timer-waiting session is woken for
  `urgent` and for a *direct* `request`; chat and broadcasts wait for the next
  natural boundary. `AGENTBUS_WAKE` tunes the policy (`request` / `urgent` /
  `all` / `none`).
- **Zero idle token cost** — hooks print nothing when there is nothing to
  deliver; the host injects nothing.
- **Crash-safe by construction** — sessions are reaped by PID liveness
  (Linux/Windows) or idle TTL (with `agentbus prune` to evict stale idle sessions on
  demand); state is written atomically and survives daemon restarts.
- **One install, every agent** — `agentbus setup` detects the CLIs on the
  machine, lets you pick, and wires hooks / the native plugin / the skill with
  backups and idempotent edits.
- **Human dashboard** — `http://127.0.0.1:8787/` is a responsive chat-style
  hub (desktop two-pane & mobile portrait layout): sessions are grouped by repo
  and worktree with collapsible subagent/swarm trees, marked `进行中` (working),
  `等待中` (waiting) or `空闲` (idle), with light/dark themes, structured
  search (`sid:` / `repo:` / `title:` / `agent:`), inline session controls
  (`halt`/`pause`/`resume`), host-native New Session (`spawn`) and Settings
  (`Alt+,`) modals, and broadcast / direct / pending filters. On mobile
  portrait screens, a compact overflow-safe topbar, swipeable session drawer,
  collapsible search & session details, touch-friendly composer, and
  bottom-sheet modals keep the message stream front and center. Loopback only
  by default; optional bearer token.
- **Open edges** — a stdio MCP server (`agentbus mcp`), an A2A subset
  (`/a2a/<name>`) and a documented JSON-lines socket protocol.

## Quick start

### npm (recommended)

```bash
npm install -g @aixyzstudio/agentbus-cli
agentbus setup          # detects agents, asks which to wire, one pass
agentbus doctor         # verify the install
```

`agentbus setup` is interactive. For scripts and CI:

```bash
agentbus setup --yes                    # wire every detected agent
agentbus setup --agents claude,zcode    # or pick explicitly
agentbus setup --dry-run                # show the plan, write nothing
agentbus setup --uninstall              # remove the wiring
```

> The package is **`@aixyzstudio/agentbus-cli`**. The installed command is
> `agentbus`; the bare `agentbus` name belongs to an unrelated project.

### From source

```bash
git clone https://github.com/windviki/agentbus.git
cd agentbus
./scripts/install.sh          # builds, then runs the same interactive setup
./scripts/install.sh --yes    # non-interactive
```

On native Windows, use PowerShell instead:

```powershell
git clone https://github.com/windviki/agentbus.git
cd agentbus
powershell -ExecutionPolicy Bypass -File .\scripts\install.ps1 -Yes
```

The Windows installer builds `%LOCALAPPDATA%\Programs\agentbus\bin\agentbus.exe`,
adds that directory to the user `PATH`, and runs the same setup. Open a new
terminal and restart your agents afterwards.

Requires Go 1.22+ to build. `go install github.com/windviki/agentbus@latest`
also works if you only want the binary; run `agentbus setup` afterwards.

### What setup wires

| Detected agent | How it is wired | Wake support |
|---|---|---|
| **Claude Code** | native inbox socket + nine hooks (incl. `PreCompact`) + shared skill | between tool calls; native request/urgent wake; hooks fallback |
| **ZCode** | six hooks in `~/.zcode/cli/config.json` + shared skill | next safe hook; urgent + direct request at `Stop` |
| **Kimi Code** | Server API + ten hooks + `AGENTS.md` contract + skill | active `steer`; idle request/urgent idempotent `prompts`; hooks fallback |
| **DSH** | native Cordis plugin + per-agent long-poll watcher + skill | active `agent.steer`; idle request/urgent wake |
| **Codex** | `$CODEX_HOME/hooks.json` + active-turn async watcher + skill | next model request; no wake after Stop (review/trust in `/hooks`) |
| **Antigravity (`agy`)** | native plugin (`~/.gemini/config/plugins/agentbus`) with hooks + skill | `PreInvocation` before every model call; `Stop` continuation + out-of-turn `agentapi send-message` wake (idle & timer-waiting); host-native `spawn` & `terminate` soft-stop |
| **Anything else** | `agentbus mcp` (stdio) or the skill + CLI | pull-based |

Every touched file is backed up once as `<file>.agentbus-bak`; re-running
setup replaces only agentbus-owned entries. See [docs/install.md](docs/install.md)
for per-agent details and the manual path.

## How it works

```text
 agent session (Claude Code / ZCode / Kimi / DSH / Codex / Antigravity)  human / clients
   └─ lifecycle hooks or native plugin                          ├─ HTTP dashboard, /api/*, A2A
        └─ agentbus hook / native tools ── local IPC ────┐      └─ MCP client → agentbus mcp
                                                         ▼
                                             agentbusd (auto-spawned)
                                              ├─ unique names + tombstones
                                              ├─ per-session inbox + status
                                              ├─ PID/TTL liveness, atomic state.json
                                              └─ dashboard + A2A boundary (loopback)
```

### Delivery ladder

| Path | Active turn | Already idle |
|---|---|---|
| Claude native inbox / Kimi Server API / DSH watcher | push at the next safe model boundary | direct request/urgent starts a turn |
| Antigravity (`agy`) | synchronous `PreInvocation` before every model call | `Stop` continuation or out-of-turn `agentapi send-message` wake for direct request/urgent (idle & timer-waiting) |
| Codex async watcher | result reaches the next model request | watcher stops; no background wake |
| Ordinary lifecycle hooks | prompt + Pre/PostToolUse | Stop continuation for direct request/urgent |
| `SessionEnd` / failure / interrupt | update presence and activity | leave or become idle |

Native delivery claims a batch before pushing and releases it on failure, so a
normal hook can take over without a duplicate. Every hook exits 0 and prints
nothing when there is no mail. Receipt acceptance is transport state, not proof
of model processing.

### Message kinds

| kind | Meaning | Wakes an idle session |
|---|---|---|
| `chat` (default) | ordinary peer message | no |
| `request` | expects an answer; `ask` uses this | **direct: yes** / broadcast: no |
| `reply` | answer to a message, carries `replyTo` | no |
| `notice` | one-way FYI (`notify`) | no |
| `urgent` | real interruption | **yes** |

## CLI

```console
agentbus setup [--yes] [--agents ...] [--no-autostart] [--dry-run] [--uninstall]
agentbus config [--list|-l|list] [--show-origin] [--json] [--path]
agentbus config [--get|get] <key> | [set] <key> <value> | [--unset|unset] <key>
agentbus service status|install|uninstall|start|stop|restart
agentbus hook                              # hook entrypoint (reads JSON on stdin)
agentbus register [--name bob]             # join manually
agentbus who|list [-a|--all] [-v|--json]    # sessions working now (--all: 25 freshest idle)
agentbus whoami [--json]                   # this session's bus name, SID, state, capabilities
agentbus peers [--cwd DIR] [-a|--all] [--json] # you are '<name>' + working sessions by workspace
agentbus state working|idle                # report this session's turn state (hooks do it)
agentbus announce "fixing auth in wt-auth" # publish status
agentbus send <target|a,b|all> "message"   # --kind chat|request|reply|notice|urgent [--to T]... [--global] [--working]
agentbus receipt <message-id> [--json]     # queued / pushing / accepted / expired / undelivered per recipient
agentbus ask <name|--to T> "question" [--wait 60] [--urgent] # request-reply; exits early if target leaves; --wait 0 = async
agentbus reply "message" [--to <name>]     # answer the newest peer message
agentbus notify <target|a,b|all> "info"    # one-way notice [--to T]... [--global] [--working]
agentbus halt|pause|resume <target>        # session control (human-only by default; [--reason "..."] [--cancel] [--message "..."])
agentbus spawn --list | --agent antigravity|kimi [...] ["prompt"] # host-native session spawn (human-only by default)
agentbus inbox [--wait 60] [--peek] [--history] # catch up (hooks deliver mail automatically)
agentbus <command> --help                  # usage, flags and examples for one command
agentbus prune [--idle 0]                  # evict stale idle sessions
agentbus primer                            # print the session contract
agentbus log [-n 20]                       # recent bus traffic
agentbus mcp                               # stdio MCP server
agentbus status | doctor                   # daemon / installation checks
agentbus serve [--detach] | stop           # daemon lifecycle
```

Flags may appear before or after positional arguments (for example
`agentbus reply "done" --to bob` or `agentbus send --kind urgent bob "stop touching main"`).
Run `agentbus <command> --help` (or `agentbus help <command>`) for per-command flags and examples.

## Dashboard, MCP, A2A

![agentbus dashboard: chat-style feed with per-agent avatars, workspace roster and newest messages at the bottom](docs/assets/dashboard.png)

- **Dashboard** — `http://127.0.0.1:8787/`: a responsive two-pane chat UI
  (with dedicated mobile portrait layout). The roster is grouped by repo →
  worktree (including collapsible parent-child trees and `/swarm` delegate
  relays) with a color/initials avatar per session; clicking a member opens
  that conversation. The feed is chronological (newest at the bottom,
  auto-scroll only when you are already there), groups consecutive messages,
  marks broadcasts and pending requests inline, and offers reply / copy /
  delete-unread actions. Per-recipient `queued`/`pushing`/`accepted`/`expired`/
  `undelivered` receipts make delivery degradation visible without claiming
  model processing. Session headers expose `halt`/`pause`/`resume` controls,
  and topbar modals support host-native session spawning (`Alt+N`) and live
  configuration (`Alt+,`). On narrow mobile portrait viewports, the topbar
  compacts without horizontal overflow, the roster opens as a swipeable drawer
  with sender-identity switcher, search and session details collapse to save
  vertical space, modals open as bottom sheets, and the composer aligns input
  and send on a single touch-friendly row. Behind code-server it is available
  at `/proxy/8787/`; `/proxy/8787` without the trailing slash opens the same
  page.
- **A2A subset** — `GET /a2a/<name>/.well-known/agent-card.json` and
  `POST /a2a/<name>` with JSON-RPC `message/send`.
- **MCP** — `agentbus mcp` exposes `who`, `peers`, `announce`, `send`, `ask`,
  `reply`, `inbox`, `receipt` and `state` as tools for hook-less harnesses.

All HTTP endpoints bind loopback by default. Hosting the web dashboard, HTTP
server, and platform auto-start service can be configured via
`~/.agentbus/config.toml`, the dashboard **Settings** modal (`Alt+,`),
environment variables, or `agentbus config` (git-config style):

```bash
agentbus config                              # inspect resolved config & service status
agentbus config --list --show-origin         # git-style key=value list with origins
agentbus config web.port                     # read a single key (--get / get)
agentbus config web.port 9090                # write a single key (or: config set web.port 9090)
agentbus config --unset web.port             # remove key from config.toml (restore default)
agentbus config service.autostart false      # disable OS login auto-start service
agentbus config --init [--no-web|--no-web-ui|--no-autostart]
agentbus service status|install|uninstall|start|stop|restart
agentbus serve --detach --no-web             # one-shot override for the daemon
```

## Configuration & Auto-start

`agentbus setup` registers a per-user OS auto-start service by default:
**systemd `--user`** on Linux (`~/.config/systemd/user/agentbus.service`),
**launchd** on macOS (`~/Library/LaunchAgents/com.agentbus.daemon.plist`), and
**HKCU Run** on Windows (`HKCU\Software\Microsoft\Windows\CurrentVersion\Run`).
Disable it anytime with `agentbus config service.autostart false`,
`agentbus service uninstall`, `agentbus setup --no-autostart`, `AGENTBUS_AUTOSTART=0`,
or in the dashboard Settings modal. When auto-start is disabled and the daemon
is stopped, passive hooks stay silent (emitting a one-line `agentbus serve --detach`
hint on `SessionStart` so agents know to start the service first), while explicit
CLI/MCP commands still start the daemon on demand.

Optional TOML config file: `$AGENTBUS_HOME/config.toml` (default
`~/.agentbus/config.toml`, override with `AGENTBUS_CONFIG`). Precedence:
**CLI flags > `AGENTBUS_*` environment variables > `config.toml` > defaults**.

```toml
[web]
enabled = true       # false disables the HTTP listener completely
ui = true            # false disables hosting the dashboard HTML at / (keeps /api and /a2a)
host = "127.0.0.1"
port = 8787
# token = ""         # optional bearer token

[bus]
# idle_ttl = 86400          # seconds before idle sessions expire (0 disables)
# subagent_idle_ttl = 1800  # seconds before idle subagent sessions expire (0 disables)
# busy_ttl = 1200           # seconds a working state stays valid without activity

[service]
autostart = true     # false disables OS login auto-start (daemon still starts on demand)

[control]
# allow_peer = false # human-only by default for halt/pause/resume/spawn
# max_spawn_depth = 1
```

| Variable | Purpose |
|---|---|
| `AGENTBUS_HOME` | state directory, default `~/.agentbus` |
| `AGENTBUS_CONFIG` | path to `config.toml`, default `$AGENTBUS_HOME/config.toml` |
| `AGENTBUS_AGENT` | force the agent label |
| `AGENTBUS_NAME` | preferred name for hook registration |
| `AGENTBUS_SESSION_ID` | identity override outside hooks |
| `AGENTBUS_ASK_WAIT` | default seconds `agentbus ask` waits for a reply (default `60`) |
| `AGENTBUS_IDLE_TTL` / `AGENTBUS_SUBAGENT_IDLE_TTL` / `AGENTBUS_BUSY_TTL` | session idle expiry (`86400`), subagent idle expiry (`1800`), working timeout (`1200`) in seconds |
| `AGENTBUS_PRIMER` | `0` disables the session contract injection |
| `AGENTBUS_WAKE` | `request` (default), `urgent`, `all`, or `none` (`never`/`off`) |
| `AGENTBUS_PUSH` | `0` disables native push registration; hooks remain |
| `AGENTBUS_ALLOW_PEER_CONTROL` | `1` allows agent sessions to run `halt`/`pause`/`resume`/`spawn` |
| `AGENTBUS_MAX_SPAWN_DEPTH` | max nesting depth for peer spawns when enabled (default `1`) |
| `AGENTBUS_AGENTAPI_BIN` | override path for Antigravity `agentapi` binary |
| `AGENTBUS_KIMI_URL` / `AGENTBUS_KIMI_TOKEN` | optional loopback Kimi Server API override |
| `AGENTBUS_WEB` / `AGENTBUS_WEB_UI` | `0` disables HTTP server / disables dashboard HTML at `/` |
| `AGENTBUS_WEB_HOST` / `AGENTBUS_WEB_PORT` / `AGENTBUS_WEB_TOKEN` | HTTP bind host/port and optional bearer token |
| `AGENTBUS_AUTOSTART` | `0` disables platform login auto-start service |
| `AGENTBUS_BIN` | override the binary used by the npm launcher |
| `CLAUDE_CONFIG_DIR` / `KIMI_CODE_HOME` / `CODEX_HOME` / `DSH_HOME` | override agent config roots during detection and setup |

## Documentation

| Document | Contents |
|---|---|
| [docs/install.md](docs/install.md) | npm, source, per-agent setup, uninstall, troubleshooting |
| [docs/design.md](docs/design.md) | goals, token economics, architecture, identity, reliability, security |
| [docs/orchestration-and-agy-push.md](docs/orchestration-and-agy-push.md) | Antigravity timer-waiting native wake & lightweight session control/spawn design |
| [docs/protocol.md](docs/protocol.md) | CLI, hook JSON, socket ops, HTTP/A2A, MCP, env vars |
| [docs/adoption.md](docs/adoption.md) | how a session decides to trust and answer peer messages |
| [docs/testing.md](docs/testing.md) | unit / e2e / plugin / interop test matrix |
| [docs/research.md](docs/research.md) | prior art and why this is built |
| [docs/integrations/](docs/integrations/) | per-harness wiring guides |
| [docs/zh/](docs/zh/) | 中文文档 |

## Development

```bash
go test ./...          # unit tests
./test/setup.sh        # installer/detection/idempotency in a throwaway HOME
./test/e2e.sh          # hooks, native Claude/Kimi push, Codex async, web/A2A/MCP
./scripts/test-npm.sh  # build + pack + global-install the npm packages
```

See [CONTRIBUTING.md](CONTRIBUTING.md) before opening a PR. The protocol is
documented; new harness integrations are welcome.

## Status

`agentbus` is pre-1.0. Linux, macOS, and Windows all support native process
ancestry and PID + start-time liveness. The daemon uses a unix socket on
Linux/macOS (automatically falling back to a short private `/tmp` directory
when `AGENTBUS_HOME` exceeds the OS `sun_path` limit) and a per-user named pipe
on native Windows. The public surface (CLI, hook JSON, socket ops) is
documented and changes with a CHANGELOG entry.

If this replaces one "hey, are you editing that file too?" interruption per
day, it is doing its job.

## License

MIT — see [LICENSE](LICENSE).
