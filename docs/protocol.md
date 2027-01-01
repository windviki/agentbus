# Protocol and interface reference

For rationale see [design.md](design.md); for installation see
[integrations/](integrations/).

## 1. Identity and naming

| Concept | Rule |
|---|---|
| Session key | `sid:<uuid>` from hook JSON or `$AGENTBUS_SESSION_ID`; otherwise the harness session variables in precedence order (`ANTIGRAVITY_CONVERSATION_ID` in an active Antigravity runtime, `CLAUDE_CODE_SESSION_ID`, `CLAUDE_SESSION_ID`, `ZCODE_SESSION_ID`, `KIMI_SESSION_ID`). When several are set, the one whose harness matches the process wins, then the one the daemon knows (the last-writer sibling pidmap never overrides an explicit matching variable). With no variable (or when only foreign inherited variables are present): the command-correlated map a `PreToolUse` / `BeforeTool` hook wrote for *this* command, then the workspace-scoped pid→sid maps (parent-directory and legacy fallback); final fallback `pid:<pid>:<starttime>`. A variable naming another harness is inherited from a parent shell and is never acted as or registered under — not even when that session is live; the error names the variable and suggests `--session <key>`. `AGENTBUS_AGENT` forces the harness for this judgment. ZCode exports one id under three variable names; a key is this process's own as soon as one of them matches. Explicit `--session <key>` is used verbatim (preserving `pid:` and custom keys) |
| Name | generated or requested; normalized to `[a-z0-9-]{1,32}`; collisions get `-2` etc. |
| Tombstone | a departed name is reserved for 1h (preventing bare title-substring fallthrough); the **same session ID** re-registering within 1h reclaims its previous name |
| Human | no session identity means `user`; dashboard defaults to `user-web` |

## 2. CLI

```
agentbus hook [--async-watch]           # lifecycle entry; async mode is for Codex
agentbus setup [--yes] [--agents claude,zcode,kimi,dsh,codex,antigravity|all|none]
                                        # [--no-autostart] [--dry-run] [--uninstall] [--json]
agentbus config [--list|-l|list] [--show-origin] [--json] [--path]
agentbus config [--get|get] <key> | [set] <key> <value> | [--unset|unset] <key>
agentbus config --init [--force] [--no-web] [--no-web-ui] [--no-autostart]
agentbus service status|install|uninstall|start|stop|restart
agentbus register [--name bob] [--agent dsh] [--cwd DIR] [--print-name] [--json]
                                        # --agent also asserts the harness an inherited
                                        # session variable is judged against
agentbus who|list [-a|--all] [--find Q|-q Q] [--sid ID] [--repo R] [--title T] [--agent A]
                  [--working] [-v|--json]   # working now; --all includes idle (25 most recent)
agentbus whoami [--session KEY] [--json]    # resolved identity, short SID, state, capabilities
agentbus peers [--cwd DIR] [--session KEY] [-a|--all] [--find Q|...] [--working] [--json]
                                        # "you are '<name>'" + sessions grouped by workspace (25 idle cap across all groups)
agentbus state working|idle
agentbus announce "<status>"
agentbus send [--json] [--global] [--working] [--kind chat|request|reply|notice|urgent] [--reply-to ID]
              [--to TARGET]... <target|a,b|all> "<msg>"  # comma fan-out or repeatable --to; refuses self-send; warns on non-wakeable/paused target
agentbus receipt <message-id> [--json] # per-recipient delivery receipts (queued/pushing/accepted/expired/undelivered)
agentbus ask [<name>|--to <name>] "<question>" [--wait 60] [--urgent|--kind request|urgent] # default 60 (AGENTBUS_ASK_WAIT);
                                        # only a reply that postdates the request answers;
                                        # exits early if target leaves; --wait 0 = queue and return now
agentbus reply "<msg>" [--to <name>]   # "no recent peer message" says whether the sender left
agentbus notify [--global] [--working] [--to TARGET]... <target|a,b|all> "<info>"
agentbus halt <target> [--reason "..."] [--json]
agentbus pause <target> [--reason "..."] [--cancel] [--json]
agentbus resume <target> [--message "..."] [--json]
agentbus spawn --list [--json]
agentbus spawn --agent antigravity|kimi [--cwd DIR] [--project ID] [--model M] [--title T] ["prompt"]
agentbus inbox [--wait 60] [--peek] [--history|--all] [--json]  # empty: shows last delivered; --history lists recent delivered mail
agentbus <command> --help               # usage, flags and examples for one command (or: agentbus help <command>)
agentbus prune [--idle N]               # evict stale idle sessions
agentbus leave
agentbus log [-n 20]
agentbus primer
agentbus mcp
agentbus status | doctor
agentbus serve [--detach] | stop
```

Flags may follow positional arguments (`agentbus reply "done" --to bob`).
`--session <key>` overrides identity verbatim. `agentbus <command> --help` (or
`agentbus help <command>`) prints that command's usage.

## 3. Hook entry point

Input:

```json
{ "hook_event_name": "PostToolUse", "session_id": "uuid", "cwd": "/repo" }
```

| Event | State | Behaviour / output |
|---|---|---|
| `SessionStart` | idle | register + native endpoint; primer + roster where supported |
| `UserPromptSubmit` | working | poll(ack); output messages as `additionalContext` (Kimi: plain text) |
| `PreInvocation` | working | Antigravity pre-model-call hook: polls(ack) and emits `injectSteps`; returns `terminationBehavior: "terminate"` when `halt`/`hold` is armed |
| `PreToolUse`, `PostToolUse`, `PostToolUseFailure`, `PostToolBatch` | working | same + passive file-edit overlap warnings when another peer recently touched the same file; Kimi only peeks because tool output is observation-only |
| `PreCompact` | unchanged | Claude Code compaction survival: re-injects concise bus identity and peer summary |
| `TurnStarted` | working | Kimi/native API turn starts; peek + refresh endpoint, no output |
| `Stop` | idle | peek, then consume + continue only for wake-worthy mail (`decision:block`; Kimi exit 2 + stderr) |
| `StopFailure`, `Interrupt` | idle | mark idle without forcing continuation |
| `SessionHeartbeat` | unchanged | refresh presence/native discovery without consuming |
| `SessionEnd` | — | leave silently |

`agentbus hook --async-watch` is used only by Codex's async
`UserPromptSubmit` hook. It long-polls up to 540s with `active_only=true`;
Stop/Interrupt makes it return empty without consuming. When a message arrives
during the active turn, its `additionalContext` is delivered to the next model
request. Async completion does not wake an idle Codex session.

The DSH plugin's internal `Watch` event takes `agentbus_state` and `wait_ms`.
Active watches use `active_only`; idle watches use `wake_only` and return only
urgent/direct requests. The plugin maps a returned reason to `agent.steer`.

## 4. Local IPC protocol

The wire format is one JSON-lines request/response per line on every platform:

| Platform | Endpoint |
|---|---|
| Linux / macOS | `$AGENTBUS_HOME/bus.sock`, mode 0600 (or `/tmp/ab-<uid>-<hash>/bus.sock` inside a `0700` dir when `$AGENTBUS_HOME/bus.sock` exceeds the OS `sun_path` limit: 103 bytes on macOS, 107 on Linux) |
| Native Windows | `\\.\pipe\agentbus-<hash>`, derived from the canonical `AGENTBUS_HOME`; the pipe ACL grants access only to the current user |

`agentbus status` / `doctor` prints the active endpoint. Clients should use the
Go client transport rather than assuming a filesystem socket on Windows.

Request fields: `op, id, want, agent, cwd, repo, branch, pid, pid_start,
status, state, delivery, to, from, body, kind, reply_to, global, working_only,
wait_ms, ack, wake_only, wake_policy, active_only, claim, driver, error, msg_id, n`.

| op | Important fields | Semantics |
|---|---|---|
| `ping` | — | daemon alive |
| `register` | `id, want, agent, cwd, state?, delivery?` | register/refresh (same ID within 1h reclaims prior name); returns name + other sessions |
| `announce` | `id, status` | update status |
| `send` | `to, body, kind, reply_to, global?, working_only?` (`id` or `from`) | queue; returns `msg_id`, `recipients`, `working_recipients`, `idle_recipients`, `dup`, and target delivery diagnostics (`delivery_warning`, `target_state`, `target_can_wake`, `push_error`) |
| `ask` | `id, to, body, kind?, wait_ms` | direct `request` or `urgent`; positive wait consumes correlated reply or exits early with `target_gone: true` if peer leaves; zero returns after queueing with diagnostics |
| `reply` | `id, body, to?` | reply to newest addressable message with replyTo |
| `poll` | `id, ack, wait_ms, state?, delivery?, wake_only?, active_only?, claim?` | peek/consume/claim; accepted messages move to the 5-message re-read area |
| `complete` | `id, claim, driver, error?` | internal: accept or release a native claim |
| `receipt` | `msg_id` | `receipts{recipient: {state, driver, error, updated_at}}` |
| `state` | `id, state` | explicit working/idle report |
| `mine` | `id` | recently accepted messages |
| `who` / `status` | — | all live sessions, each with derived `working` and optional native `delivery` |
| `leave` | `id` | leave + tombstone |
| `log` | `n` | recent ring, newest first |
| `control` | `to, action (stop\|hold\|resume), reason?, cancel?, body?` | human-only by default (`control.allow_peer`); native cancel or hook-boundary halt/hold |
| `hosts` | — | live harness host capabilities and spawn readiness |
| `spawn` | `agent, cwd?, project_id?, model?, title?, tags?, prompt?` | host-native spawn on live Antigravity LS or Kimi Server (human-only by default) |
| `shutdown` | — | stop daemon |

Receipt states are `queued`, `pushing`, `accepted`, `expired`, `undelivered`.
`accepted` means the hook or Harness API accepted the batch, not that the model
processed it. `expired` marks unread copies dropped by the 6h message TTL or
200-message inbox cap; `undelivered` marks unread copies left behind when the
recipient departed or was reaped. Claims are not persisted; pushing receipts
become queued after restore.

`delivery` on the wire is `{driver, address?, native_id?, wake?, project_id?, bin?, token?}`.
The token is allowed in this request only. Session objects, `/api/state` and
`state.json` deliberately omit it. `wake` is `request` (default), `urgent`,
`all`, or `none`.

Activity derivation: explicit working is trusted for `bus.busy_ttl` (default
20 minutes / `1200s`, configurable via `AGENTBUS_BUSY_TTL` or `config.toml`),
idle is idle (with `waiting: true` when reported), and an unreported session is
working only when seen in the last 10 minutes.

Limits: body 8KB, inbox 200, re-read 5, recent 300, 20 msgs/min/sender,
60s duplicate suppression, 30s native claim.

## 5. Message model

```json
{
  "messageId": "m17a...-3",
  "replyTo": "m17a...-2",
  "from": "bob",
  "to": "hazel-yorkie",
  "kind": "request",
  "recipients": 1,
  "body": "split files or tests?",
  "ts": 1730000000,
  "context": {"cwd": "/repo", "repo": "/repo/.git", "branch": "main", "status": "refactoring tests"}
}
```

Broadcast `to="all"` defaults to peers in the sender's repository (pass
`--global` / `global: true` for cross-repo broadcasts), creating one copy per
matched online session except the sender with independent claims/receipts. `user` and `user-web` are virtual human
recipients in the global log/dashboard. `ask` only consumes a reply from the
requested peer with a matching `replyTo` (empty replyTo is legacy-compatible);
other mail stays queued.

Kimi's `client_type=kimi_code_cli` selects plain prompt output and exit-2 Stop
continuations. Tool events remain observation-only and do not consume.

## 6. Native Harness endpoints

### Claude Code

Hooks register `CLAUDE_CODE_MESSAGING_SOCKET` and
`CLAUDE_CODE_MESSAGING_TOKEN`. The daemon writes an auth frame and an ordered
`priority=next` user frame to that per-session unix socket or Windows named
pipe, with `session_id` as the stale-target guard. Claude delivers between tool calls while active and
starts a turn when an allowed request/urgent arrives idle. Socket write success
means transport acceptance only; inbound hold/refuse policy still applies.

### Kimi Code

The daemon discovers live loopback instances under
`$KIMI_CODE_HOME/server/instances` (desktop first, then newest) and reads
`$KIMI_CODE_HOME/server.token`. Active sessions use
`POST /api/v1/sessions/<id>/steer`; allowed idle delivery uses idempotent
`POST …/prompts` with a stable AgentBus `prompt_id`. Custom
`AGENTBUS_KIMI_URL` / `AGENTBUS_KIMI_TOKEN` overrides are passed via the hook;
URL must be loopback HTTP. No live server means ordinary hook fallback.

### Antigravity (`agy`)

Hooks and session-scoped CLI calls register `ANTIGRAVITY_LS_ADDRESS`,
`ANTIGRAVITY_CSRF_TOKEN` (wire-only), `ANTIGRAVITY_PROJECT_ID`, and the
`agentapi` binary hint. Active turns continue using synchronous `PreInvocation`;
out-of-turn sessions (idle or `waiting` after `Stop` with `fullyIdle: false`)
are woken for directed `request` / `urgent` via `agentapi send-message` (never
`--as-user`, proxy env stripped, timer-safe wake notice). Host-native `spawn`
calls loopback `ConversationService/CreateConversation`.

### DSH / Codex / ZCode

DSH uses plugin long-poll + `agent.steer`. Codex uses async hooks, not a second
app-server attached to a live thread. ZCode uses lifecycle hooks. This avoids
concurrent app-server ownership of a conversation.

## 7. HTTP dashboard and A2A

Loopback `127.0.0.1:${AGENTBUS_WEB_PORT:-8787}`; optional bearer token applies
to all endpoints.

| Endpoint | Description |
|---|---|
| `GET /` | embedded responsive dashboard (desktop two-pane & mobile portrait layout) |
| `GET /api/state` | `{ok, version, uptime, now, web_identity, sessions[], messages[], unread, receipts, hosts[]}` |
| `POST /api/send` | `{to, body, kind, from, replyTo?}` → `{ok, messageId, to, recipients, dup, relayedVia?, relayedTarget?, relayedNativeId?}` |
| `POST /api/delete` | delete unread pending copies; accepted history returns 409 |
| `POST /api/control` | `{target, action (stop\|hold\|resume), reason?, cancel?, message?}` → control session |
| `POST /api/spawn` | `{agent, cwd?, project_id?, model?, title?, prompt?}` → host-native spawn |
| `GET /api/config` | effective config, per-key origins, and platform auto-start service status (token masked) |
| `POST /api/config` | `{updates?: {key: val}, unsets?: [key]}` — atomically persist to `config.toml` and sync OS auto-start |
| `GET /.well-known/agent-card.json` | root card |
| `GET /a2a/<name>/.well-known/agent-card.json` | session card |
| `POST /a2a/<name>` | A2A JSON-RPC `message/send`, text parts only |

The dashboard calls its API relative to its own address (`./api/…`), so it
works behind code-server's `/proxy/<port>/`. code-server serves `/proxy/<port>`
and `/proxy/<port>/` as the same page and the server cannot tell them apart;
opened without the trailing slash, the page moves itself to `/proxy/<port>/`
before its first request (a one-line script in the page, not a redirect).

`receipts` has shape `{messageId: {recipient: {state, driver, error,
updated_at}}}`. A2A returns synchronously after queueing; it does not claim the
model processed the message. Streaming/tasks/artifacts/push notifications are
not implemented.

## 8. MCP (stdio)

Protocol `2025-06-18`, newline-delimited JSON-RPC: initialize, ping, tools/list,
tools/call.

| Tool | Arguments | CLI |
|---|---|---|
| `agentbus_who` | `all?, query?, sid?, repo?, title?, agent?, working?` | `who` |
| `agentbus_peers` | `all?, cwd?, query?, sid?, repo?, title?, agent?, working?` (starts with `you are '<name>'`) | `peers` |
| `agentbus_announce` | `status` | `announce` |
| `agentbus_send` | `to, body, kind?, reply_to?, global?, working_only?` | `send` |
| `agentbus_ask` | `to, body, wait_seconds?, urgent?` | `ask` |
| `agentbus_reply` | `body, to?, reply_to?` | `reply` |
| `agentbus_inbox` | `peek?, wait_seconds?` | `inbox` |
| `agentbus_receipt` | `message_id` | `receipt` |
| `agentbus_state` | `state` | `state` |

Identity uses native process ancestry (`/proc` on Linux, Darwin `sysctl` on
macOS, Toolhelp/Win32 on Windows, `ps` on other Unix platforms); calls from one
agent process share a mailbox.

## 9. Environment variables

| Variable | Default | Effect |
|---|---|---|
| `AGENTBUS_HOME` | `~/.agentbus` | state directory |
| `AGENTBUS_CONFIG` | `$AGENTBUS_HOME/config.toml` | override path to TOML config file |
| `AGENTBUS_AGENT` | detected | force agent label — and the harness the inherited-variable check judges against |
| `AGENTBUS_NAME` | automatic | preferred registration name |
| `AGENTBUS_SESSION_ID` | detected | identity override |
| `AGENTBUS_ASK_WAIT` | `60` | seconds `agentbus ask` blocks for a reply by default |
| `AGENTBUS_IDLE_TTL` | `86400` | seconds before idle sessions expire (`0` disables) |
| `AGENTBUS_SUBAGENT_IDLE_TTL` | `1800` | seconds before idle subagent sessions expire (`0` disables) |
| `AGENTBUS_BUSY_TTL` | `1200` | seconds a `working` assertion stays valid without activity |
| `AGENTBUS_PRIMER` | on | `0` omits session contract |
| `AGENTBUS_WAKE` | `request` | `urgent` = urgent only; `all` = any message may wake; `none` (`never`/`off`) = mute idle/waiting wakeups |
| `AGENTBUS_PUSH` | on | `0` disables native push registration; hooks remain |
| `AGENTBUS_ALLOW_PEER_CONTROL` | `false` | allow agent sessions (not only humans) to call `halt`/`pause`/`resume`/`spawn` |
| `AGENTBUS_MAX_SPAWN_DEPTH` | `1` | max nesting depth for peer-initiated spawns when `control.allow_peer` is enabled |
| `AGENTBUS_AGENTAPI_BIN` | auto | optional override path for Antigravity `agentapi` binary |
| `AGENTBUS_KIMI_URL` | discovered | loopback Kimi Server API base URL |
| `AGENTBUS_KIMI_TOKEN` | discovered | Kimi API token override (wire-only) |
| `KIMI_CODE_HOME` | `~/.kimi-code` | Kimi config, instance/token discovery root |
| `CLAUDE_CONFIG_DIR` | `~/.claude` | Claude settings and private skill root |
| `CODEX_HOME` | `~/.codex` | Codex hooks and private skill root |
| `DSH_HOME` | `~/.dsh` | DSH profile root used by setup |
| `AGENTBUS_WEB` | on | `0` disables dashboard/A2A HTTP listener |
| `AGENTBUS_WEB_UI` | on | `0` disables HTML dashboard at `/` while keeping `/api/*` and `/a2a/*` |
| `AGENTBUS_WEB_HOST` | `127.0.0.1` | HTTP bind host |
| `AGENTBUS_WEB_PORT` | `8787` | web port |
| `AGENTBUS_WEB_TOKEN` | empty | HTTP bearer token |
| `AGENTBUS_AUTOSTART` | on | `0` disables platform login auto-start service |
| `AGENTBUS_BIN` | launcher-dependent | binary used by npm launcher/DSH plugin |
