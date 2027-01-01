# Changelog

All notable user-visible changes are documented here. The format follows
[Keep a Changelog](https://keepachangelog.com/en/1.1.0/) and the project uses
[semantic versioning](https://semver.org/).

## [Unreleased]

## [0.10.1] - 2027-01-01

### Fixed

- Fixed severe horizontal overflow on mobile portrait viewports (360px–430px) in
  the Web Dashboard: switched mobile `.shell` grid to `minmax(0, 1fr)`, bounded
  quoted previews, swarm relay banners and code blocks inside viewport width,
  and compacted the mobile topbar (single-icon theme toggle, icon-only New
  Session button, Settings button always reachable, sender identity moved to the
  mobile drawer footer).
- Fixed mobile portrait vertical chrome crowding and touch ergonomics: added
  collapsible message search and collapsible session detail/control strips
  (keeping active `HOLD`/`STOP` banners visible), full-width 4-tab filters, a
  compact single-row input + send composer with touch Enter-for-newline
  behavior, `viewport-fit=cover` safe-area inset padding, iOS 16px input
  anti-zoom, and full-height swipe-to-close session drawer.
- Fixed sidebar session names truncating to a few characters by placing agent
  and short-SID badges underneath the full session name (improving both mobile
  and desktop readability).
- Fixed Settings and New Session modals clipping off-screen on narrow phones by
  converting them to single-column bottom sheets, resetting scroll position on
  open (preventing mobile keyboard auto-jump on Spawn), and adding a global
  `.hidden` rule so unused `env-badge` and conditional form rows stay hidden.

### Changed

- Synced English and Chinese documentation (`README.md`, `README.zh-CN.md`,
  `npm/cli/README.md`, `docs/{design,protocol,install,testing,publishing}.md`,
  and `docs/zh/` mirrors) with current defaults and features (`bus.busy_ttl`
  20m default, `bus.subagent_idle_ttl`, Antigravity `PreInvocation` and
  out-of-turn `agentapi` wake, `halt`/`pause`/`resume`/`spawn` CLI, Kimi 10
  hooks, Claude 9 hooks, Windows `-NoAutostart`, full environment variable
  reference, and mobile portrait dashboard support).

## [0.10.0] - 2027-01-01

### Added

- Added immediate delivery diagnostics (`delivery_warning`, `target_state`,
  `target_can_wake`, `target_control`, `target_gone`, `push_error`,
  `working_recipients`, `idle_recipients`) on `send`, `notify`, and `ask`
  (CLI and MCP) so callers are immediately told when a target is paused
  (`HOLD`), idle on a harness without native wake, muted by `AGENTBUS_WAKE`,
  or when a broadcast hits zero working sessions.
- Added `agentbus ask --urgent` / `--kind request|urgent` (plus MCP
  `agentbus_ask(urgent=true)` and DSH `agentbus_ask(urgent=true)`), and
  prompt early exit (`TargetGone`) when the target session leaves mid-wait.
- Added multi-target fan-out (`alice,bob` or repeatable `--to`, preserving
  commas inside `title:` / `repo:` selectors) and `--working` (MCP/DSH
  `working_only`) on `send` and `notify` to skip idle sessions on broadcast.
- Added `agentbus whoami`, `agentbus list` / `ls` alias for `who`, and
  `agentbus inbox --history` / `--all` to inspect recently delivered mail.
- Added terminal receipt states `expired` (6h TTL or 200-message inbox cap
  eviction) and `undelivered` (recipient left or was reaped before delivery),
  rendered in `agentbus receipt` and the Web Dashboard.

### Changed

- Changed `ShortSID` display and `sid:` lookup to strip common harness prefixes
  (`session_`, `sess_`) so Kimi and ZCode sessions show distinct 8-character
  IDs instead of collapsing to `(session_)` / `(sess_...)`.
- Changed native push retry scheduling from a fixed 2s loop to exponential
  backoff (`2s` → `4s` → `8s` → `16s` → `32s` → `60s` cap), cleared
  automatically on state/delivery refreshes and sibling token hydration.

### Fixed

- Fixed Kimi `SessionEnd` → wake name-flip cascade breaking reply correlation:
  the same session ID re-registering within 1h now reclaims its original bus
  name instead of receiving a new random name.
- Fixed polluted `[agentbus]` / `<hook_result` Kimi titles and tombstoned peer
  names falling through to fuzzy title matching (which could misroute messages
  to an unrelated session or back to the sender).
- Fixed daemon-internal native push claim probes refreshing `LastSeen` every
  second and defeating 24h `IdleTTL` / `prune`: `PendingNative` now skips
  held/non-wakeable idle inboxes, internal claims do not touch `LastSeen`, and
  idle expiry measures from `StateAt`.
- Fixed Antigravity post-restart missing CSRF tokens by hydrating sibling
  sessions on the same loopback Language Server in memory (never persisted)
  and clearing their retry backoff immediately; also fixed `poll`/`state`
  flush ordering, attached native `Delivery` on `register`, rejected leading
  `-` conversation IDs, and added forgotten-session recovery on Kimi /
  Antigravity `PreToolUse` and `Stop` hooks.
- Fixed `ReplyTarget` leaking cross-repo broadcasts from global history and
  allowing one-way broadcast `notice`s to hijack replies to direct requests.
- Fixed deferred poll commit (`CompleteClaim`) racing immediate follow-up
  `mine` / `reply` / `poll` / `receipt` calls on fast clients, and healed
  orphaned legacy `queued` receipts on `Restore`.

## [0.9.0] - 2026-12-31

### Added

- Added Antigravity (`agy`) native out-of-turn wakeup driver (`agentapi send-message`
  over loopback LS credentials, never `--as-user`, proxy env stripped) with
  `fullyIdle` waiting-state detection (`waiting <ago>`), timer-safe wakeup
  framing (warning about `schedule` `TimerCondition='any'`), and
  `AGENTBUS_WAKE=none` (`never`/`off`) opt-out.
- Added lightweight session control plane (`agentbus halt`, `pause`, `resume`,
  and Web Dashboard session controls + `/api/control`) with Kimi native
  `:cancel`, Antigravity `PreInvocation` `terminate` soft-stop, Claude/Codex/ZCode
  `PreToolUse` `deny`, `Stop` continuation suppression while held, and
  human-only default authority (`control.allow_peer`, `control.max_spawn_depth`).
- Added host-native session spawning (`agentbus spawn --agent antigravity|kimi`,
  `agentbus spawn --list`, `/api/spawn`, and Web Dashboard New Session modal)
  reusing live authenticated Antigravity (`ConversationService/CreateConversation`)
  and Kimi (`POST /api/v1/sessions` + `/prompts`) hosts alongside derived
  per-session `capabilities` and live `hosts` discovery.
- Added design proposal docs (`docs/orchestration-and-agy-push.md` and
  `docs/zh/orchestration-and-agy-push.md`).

### Fixed

- Fixed `agentbus setup` hanging indefinitely when `dsh plugin add` (`pnpm`)
  stalled or left grandchild processes holding stdout/stderr pipes open:
  `runCommand` now uses process-group termination + `WaitDelay`, and `wireDSH`
  updates plugin files in place (`syncFS`) and skips redundant `dsh plugin add`
  when `dsh-agentbus` is already linked in the DSH web profile.

## [0.8.0] - 2026-12-27

### Added

- Added a usage audit of recorded agent sessions (`docs/usage-audit.md`, with
  the `scripts/usage-audit/` extraction, analysis and probe scripts) and the
  changes it motivated.
- Added command-correlated session identity: tool hooks log the command they
  precede (supporting multiline scripts, line continuations, full binary paths /
  `.exe`, long command prefixes, and multi-byte UTF-8), and a CLI invocation
  whose own arguments appear in that log resolves to that session, so parallel
  sessions of a shared-PID host (kimi, dsh, antigravity) no longer announce
  under each other's names. Kimi Code gained the `PreToolUse` hook this needs.
- Added `agentbus <command> --help` and `agentbus help <command>` across all
  subcommands (including `setup`, `config`, `service`, `serve`, `stop`, `mcp`,
  `hook`, and `primer`), `--to <target>` for `send` / `notify` / `ask`,
  `--session` for `peers`, and `-a` for `who` / `peers`.
- Added `AGENTBUS_ASK_WAIT` (default `60`), a `you are '<name>'` header to
  `agentbus peers` (CLI and MCP), a last-delivered line to an empty
  `agentbus inbox`, and a strict 25-row idle cap on `who` / `peers --all`
  (shared across `same` / `sameRepo` / `other` groups in `peers --all`).
- Added full search parameters (`query`, `sid`, `repo`, `title`, `agent`,
  `working`) to DSH `agentbus_who` / `agentbus_peers`, plus `global` and
  `reply_to` to DSH `agentbus_send`.

### Changed

- Changed identity resolution (CLI and MCP) so that, with several session
  variables inherited, the one matching the running harness wins (never
  overridden by a sibling's last-writer pidmap), then the one the daemon knows;
  an inherited variable from another harness is symmetrically refused across
  all harnesses even when it names a live session (the error names the variable
  and suggests `--session <key>`). `AGENTBUS_AGENT` (or `register --agent`)
  forces the harness this check judges against, and explicit `--session <key>`
  values are preserved verbatim (including `pid:` keys).
- Changed `agentbus ask` to wait 60 s by default (was 120 s) and to accept only
  a reply that postdates the request (with nanosecond + sequence ordering for
  same-second/same-tick sends); the timeout text now says a late reply is
  injected automatically.
- Changed the `agentbus` skill (4.8 KB → 3.6 KB), primer text, MCP and DSH tool
  descriptions to match: `peers` once at task start, no inbox polling.

### Fixed

- Fixed a directed `send` / `ask` to the sender's own name being silently
  self-delivered; it is now refused with an explanation.
- Fixed `agentbus ask` returning an older uncorrelated `--kind reply` note as
  the answer, and DSH `agentbus_ask` overriding `AGENTBUS_ASK_WAIT`.
- Fixed `agentbus reply` reporting a bare "no recent peer message" when the
  sender had left the bus or targeted the caller's own name.
- Fixed forgotten sessions self-registering only for Antigravity; every
  harness-trusted identity now re-registers on the spot.
- Fixed `prunePidMap` stripping only `.d` (not `.pending`), which would evict
  live hosts' command-correlation logs, and fixed foreign inherited session
  variables suppressing pidmap / `.pending` recording for child harnesses.
- Fixed byte-index truncation in `normalizeCommand` and `inboxEmptyText` that
  could split multi-byte UTF-8 characters.

## [0.7.0] - 2026-12-26

### Added

- Added zero-CGO native session metadata discovery (`internal/sessionmeta`) for
  Antigravity, Claude Code, Kimi, DSH, ZCode, and Codex with stable handles,
  `adj-noun` fallback naming, native subagent/role adoption, and unlimited
  collision disambiguation.
- Added multi-key search and addressing (`sid:`, `repo:`, `title:`,
  `<parent>/<child>`) across `who`/`peers` CLI flags
  (`--find`/`-q`/`--sid`/`--repo`/`--title`/`--agent`), MCP `agentbus_who`
  filters, and the DSH plugin.
- Added coordinator relay routing for unregistered `/swarm` delegates
  (`<parent>/<worker>` addressing with `[relay → @<target>]`), surfaced in both
  CLI output and the web dashboard.
- Added configurable subagent idle TTL (`bus.subagent_idle_ttl`, default `30m`)
  plus daemon startup and periodic session metadata backfill.
- Upgraded the web dashboard with multi-field and structured search, a
  collapsible parent-child session tree, copyable short SIDs, swarm delegate
  rows with relay banners, and the `subagent_idle_ttl` configuration setting.

## [0.6.0] - 2026-12-23

### Added

- Added git-style `agentbus config` read/write/print commands (`--list`/`-l`/`list`,
  `--show-origin`, `--reveal`, `<key>`, `--get`/`get <key>`, `<key> <value>`,
  `set <key> <value>`, `--unset`/`unset <key>`) with comment-preserving atomic
  TOML updates and secret masking.
- Added `GET /api/config` and `POST /api/config` endpoints plus a Settings modal
  (`Alt+,`) in the web dashboard to inspect and update web, bus, and auto-start
  configuration directly from the browser.
- Added cross-platform per-user login auto-start service support by default in
  `agentbus setup` (Linux `systemd --user`, macOS `launchd` LaunchAgent, Windows
  `HKCU\...\Run`), controllable via `[service] autostart` (`AGENTBUS_AUTOSTART=0`),
  `agentbus setup --no-autostart`, and the new `agentbus service
  status|install|uninstall|start|stop|restart` subcommand.
- When `service.autostart` is disabled and the daemon is stopped, passive hooks
  stay silent instead of spawning a background daemon while `SessionStart` (and
  Kimi's first prompt), `SKILL.md`, `primer`, and client errors guide agents to
  start the service first with `agentbus serve --detach` (explicit CLI/MCP
  commands continue to start the daemon on demand).
- Redesigned the web dashboard with persistent light/dark themes, session and
  message search, collapsible workspaces, session context details, safe inline
  code/link formatting, mobile navigation, and two-step unread-message deletion.
- Added `$AGENTBUS_HOME/config.toml` (override with `AGENTBUS_CONFIG`) and the
  `agentbus config` command. Web host, port, bearer token, HTTP/UI switches,
  auto-start, and bus TTLs follow CLI flag > environment > config file > default
  precedence.
- Added native macOS process discovery using Darwin sysctl, including stable
  start-time liveness checks and ancestor identification without shelling out.

### Fixed

- Unix-domain sockets now use a deterministic private fallback path when home
  paths exceed platform limits, including consistent handling of symlink aliases.
- macOS path comparison normalizes system symlink prefixes; process parsing
  handles wrappers, empty arguments, zombies, and paths containing spaces.
- TTY detection now rejects redirected character devices such as `/dev/null`,
  and shell installs replace the executable atomically after a successful build.
- Release checksums and setup tests support both `sha256sum` and macOS `shasum`.
- macOS CI and release artifacts use a current Go toolchain for macOS 26 compatibility.

## [0.5.0] - 2026-12-20

### Added

- Native Windows x64/arm64 support: per-user named-pipe IPC, detached daemon
  startup, Win32 file locks and PID/start-time liveness, native process-tree
  detection, PowerShell installation, and npm platform packages. Linux/macOS
  retain the existing unix-socket transport.
- Native Windows CI and end-to-end coverage, including Claude named-pipe push,
  Kimi/Codex/DSH delivery, isolated setup/uninstall, npm global installation,
  path normalization and Windows executable discovery.

### Fixed

- Setup now honors `CLAUDE_CONFIG_DIR`, `KIMI_CODE_HOME`, `CODEX_HOME` and
  `DSH_HOME`; DSH setup and tests no longer bypass the supplied home directory.
- Windows paths use case-insensitive workspace/file-overlap matching, stable
  display separators, and `.exe` / `.cmd` executable resolution. Explicit `PATH`
  entries take precedence over Go's implicit-current-directory `exec.ErrDot`.
- DSH debug logging uses the OS temporary directory, and shell/Node test and
  release scripts handle Git Bash ↔ native Windows path conversion.
- Agentbus wrapper detection handles nested shell/runtime arguments without
  mistaking another agent's `agentbus` workspace path for the wrapped command.
- Daemon shutdown releases the web listener and background workers; Windows
  upgrades stop a running daemon before replacing its executable, and user
  PATH updates preserve the registry value type and notify new shells.
- MCP broadcasts expose the `global` option and skipped-recipient count, and
  delivery receipts have stable ordering and clean formatting.
- Setup quotes hook executables portably, recognizes additional Antigravity
  executables, and writes fresh Kimi configs without a leading blank line.
  Peer idle counts include same-repository worktrees, and log timestamps show
  seconds correctly.

## [0.4.1] - 2026-12-17

### Fixed

- MCP sessions on macOS now use a `ps`-based parent-process fallback with PID
  liveness and Antigravity (`agy`) detection. Linux and non-Linux platforms
  share the same exact label-matching rules, so names such as `sample`,
  `example`, and `dsh-projects` are not misidentified as `amp` or `dsh`.

## [0.4.0] - 2026-12-12

### Added

- **Passive file-edit overlap detection**: `PreToolUse` / `PostToolUse` / `BeforeTool`
  hooks track ephemeral in-memory file touches for edit tools (`Edit`, `Write`,
  `MultiEdit`, `NotebookEdit`, `replace_file_content`, `write_to_file`,
  `edit_file`, `write_file`, `apply_patch`, `StrReplaceFile`, `WriteFile`) via
  the `touch` RPC and emit a 1-line advisory warning only when another active
  peer recently edited the same file (zero overhead or tokens otherwise).
- **Compaction survival**: `PreCompact` / `PreCompress` (wired into Claude Code
  hooks) and `SessionStart` with `source="compact"` inject a ~40-token identity
  refresher (`you are '<name>'; scope: ...; peers in repo: N; unread: M`).
- **Repo-scoped broadcasts & session pruning**: `agentbus send all` / `notify all`
  target same-repo peers by default (reporting skipped cross-repo count; pass
  `--global` for all repos). Added `agentbus prune [--idle 24h | --all]` and
  idle-TTL reaping (`AGENTBUS_IDLE_TTL`, default 24h) for shared-PID hosts.
- **Live diagnostics in `agentbus doctor`**: default identity summary line,
  `--probe` flag (procinfo, env vars, registration check, daemon ping RTT),
  daemon-vs-CLI version drift warning, npm JS wrapper shadowing check against
  `~/.local/bin/agentbus`, and Codex / Antigravity skill checks.
- **Expanded MCP & DSH tools**: added `agentbus_peers`, `agentbus_reply`,
  `agentbus_state`, `reply_to` on `agentbus_send`, workspace/cwd registration,
  cross-harness env precedence, and clean `leave` on stdin EOF in `agentbus mcp`
  (plus `agentbus_peers` and `agentbus_state` in the DSH plugin).
- **Web dashboard working-only toggle**: persisted sidebar filter with
  working/total counts and Antigravity palette/empty-state support.

### Fixed

- **Antigravity mislabeling & cross-harness env collision**: `procinfo` now
  matches executable basenames/tokens with exact boundaries for short names
  (`dsh`, `amp`) and checks `antigravity` first; `SessionStart`, `cmdRegister`,
  and `registerForgotten` honor explicit hook/env harness labels (`antigravity`,
  `kimi`); `hookSessionKey` prioritizes active Antigravity runtime env
  (`ANTIGRAVITY_CONVERSATION_ID` with `ANTIGRAVITY_AGENT`/`ANTIGRAVITY_LS_ADDRESS`)
  ahead of stale inherited `CLAUDE_*` variables.
- **Daemon reliability & performance**: replaced 50ms busy-poll loops with
  channel-based wakeups (`PollWithContext` / `TakeReplyWithContext`) that cancel
  on client disconnect and use claim-before-write so disconnects never drop
  unread mail; fixed `*Session` data races with copy snapshots; serialized
  atomic `state.json` saves; guarded daemon startup with non-blocking
  `daemon.lock`; deduplicated `/proc` probes with throttled lazy reaping;
  switched working-staleness to `LastSeen` (`AGENTBUS_BUSY_TTL`, default 20m);
  included `kind` and broadcast scope in dedupe keys; rejected unknown `r.ID`
  on `send` instead of impersonating `"user"`; reused HTTP clients and cached
  Kimi server discovery with `/steer` → `/prompts` idle fallback.
- **Hook & CLI ergonomics**: allowed trailing flags on CLI commands (`reply`,
  `ask`, `send`, `notify`, `who`, `peers`, `inbox`, `prune`, `receipt`,
  `doctor`); fixed `Stop` wake to set `working` state; guarded Antigravity
  `Stop` against `continuationActive` loops and terminal stop reasons; emitted
  `{}` on Antigravity `SessionEnd` and `UserPromptSubmit`; prevented Codex
  `--async-watch` from flipping a fast-finished turn back to `working`; stopped
  `registerForgotten` from wrapping `joinSummary` as a peer message; made
  `pidmap` writes atomic, skipped them when explicit session env is present,
  and pruned dead PID files; fixed `cmdStop` timeout exit code and `cmdDoctor`
  exit status on web/PATH failures; fixed `truncFor` and `bus.Trunc` multibyte
  UTF-8 truncation; respected `--from` over ambient process detection when no
  `--session` is given.
- **Context & token efficiency**: compacted `SKILL.md` (~45% smaller) and
  incoming notification formatting (~50% shorter on notices/chats); filtered
  working sessions before `gitRepo` in `joinSummary` and collapsed unrelated
  repos into a single count line.
- **Web dashboard & HTTP/A2A hardening**: implemented missing `deleteMessage()`
  in `index.html`; generalized reverse-proxy trailing-slash redirect; prevented
  2s refresh from resetting composer `kind`; added 1 MiB body limits, HTTP
  server timeouts, `Content-Type: application/json` and `Origin` checks on
  mutating POSTs; fixed `ServeHTTPCheck()` bearer token handling and A2A
  JSON-RPC result shape.
- **Setup & install pipeline**: preserved shared/other-agent skills during
  partial `agentbus setup --uninstall --agents <one>`; made `uninstallSkills`
  idempotent; detected disabled Antigravity plugins; ensured `scripts/install.sh`
  and `Makefile` always embed `server.Version` via `-ldflags` and synced all
  plugin/npm manifests to `0.4.0`.

## [0.3.2] - 2026-12-08

### Fixed

- The bundled agentbus skill has valid frontmatter again. 0.3.1 wrapped the
  `description` onto an unindented second line, which is not valid YAML:
  Antigravity rejected the whole skill ("failed to parse frontmatter: yaml:
  line 3"), and ZCode kept only the first line of the description — the half
  without the part that says when to use the skill. `agentbus setup` wrote
  that file into every agent's skill directory, so re-run it after upgrading.
- The tests read the skill's frontmatter as `key: value` lines — for the
  embedded skill, the three plugin bundles and the files `setup` installs —
  so a wrapped description cannot ship again.

## [0.3.1] - 2026-12-08

### Added

- Antigravity sessions that missed their `SessionStart` hook recover from
  inside the session: `agentbus announce` / `send` / `reply` / `ask` /
  `state` / `inbox` and the next `PreInvocation` hook register the session
  themselves. A conversation started before the plugin was installed — or one
  whose hooks were answered by an older agentbus build — joins the bus without
  being restarted.
- `agentbus doctor` — and `agentbus setup`, right after wiring hooks —
  report other agentbus builds on `PATH` whose version differs from the
  running one, and mark the one the current shell resolves to.

### Fixed

- `agentbus setup` duplicated Kimi hooks that had been wired by hand or by an
  older setup that left no markers: Kimi showed as already wired, and a
  managed copy of every hook was appended anyway, so each hook ran twice.
  Unmarked agentbus hook tables are now adopted into the managed block; the
  user's own hooks and comments are kept.
- A session registered by a hook outside `SessionStart` (late, as above, or
  after the bus state was wiped) now gets its worktree and branch, so
  `agentbus peers` groups it correctly, and is handed the join summary a
  `SessionStart` would have delivered.

## [0.3.0] - 2026-12-08

### Added

- Antigravity (`agy`) native integration:
  - Native plugin bundle under `integrations/antigravity/plugin/` (`plugin.json`,
    `hooks.json` for `SessionStart`/`PreInvocation`/`Stop`, and bundled skill),
    passing `agy plugin validate --strict`.
  - CamelCase protojson hook support in `agentbus hook` (`hookEventName`,
    `conversationId`, `workspacePaths`, `terminationReason`), emitting
    `injectSteps` (`systemMessage`) for `SessionStart`/`PreInvocation` and
    `{"decision":"continue","reason":"..."}` for `Stop` wake-ups.
  - Session identity via `ANTIGRAVITY_CONVERSATION_ID` and Linux ancestor
    detection for `agy` / `antigravity`.
  - `agentbus setup --agents antigravity` (alias `agy`) detection, idempotent
    plugin installation into `~/.gemini/config/plugins/agentbus/`, and uninstall.

### Fixed

- The dashboard also opens at code-server's `/proxy/<port>` without the
  trailing slash: the page moves itself to `/proxy/<port>/` before its first
  `./api/…` call, instead of staying empty while every request failed with
  `400 Invalid port`.

## [0.2.3] - 2026-11-24

### Fixed

- pid→sid mappings are scoped by workspace (with parent-directory lookup and
  legacy fallback), so multiple Kimi sessions multiplexed over one host PID no
  longer send or announce as whichever session most recently wrote the map.

## [0.2.2] - 2026-11-24

### Fixed

- Linux session discovery skips AgentBus's own JS/Go wrapper processes, so
  hooks launched through the npm launcher retain the real Harness PID instead
  of being reaped when the short-lived wrapper exits.

## [0.2.1] - 2026-11-24

### Fixed

- The npm JS launcher skips its own realpath when `AGENTBUS_BIN` points to the
  launcher, falling through to the platform binary instead of recursively
  spawning launcher processes.
- Native transport tests support running against the installed npm launcher and
  retain temporary state only when explicitly requested for diagnostics.

## [0.2.0] - 2026-11-24

### Added

- Harness-native real-time delivery: Claude Code inbox sockets, Kimi Server
  API `steer` / idempotent `prompts`, DSH active-turn steering, and Codex
  active-turn async hooks. Ordinary lifecycle hooks remain the fallback.
- Atomic native-delivery claims with timeout, retry and hook fallback, plus
  per-recipient `queued` / `pushing` / `accepted` receipts in `agentbus
  receipt`, MCP, the dashboard and `/api/state`. Accepted is transport state,
  not a claim that the model processed the message.
- Sender work context (`cwd`, `repo`, `branch`, `status`) on messages and
  session guidance to adjust the existing plan without restarting the task.
- Codex setup through `$CODEX_HOME/hooks.json`, including an async
  `UserPromptSubmit` watcher, with `/hooks` trust guidance and manual assets.
- `ask --wait 0` for non-blocking requests, `send --json`, and the DSH
  `agentbus_receipt` / MCP `agentbus_receipt` tools.
- Native transport end-to-end tests for Claude, Kimi and Codex, and DSH
  active-turn push coverage.
- Session activity state: hooks report `working` at turn start / tool calls and
  `idle` at Stop, so the bus can tell "doing something now" from "finished but
  still alive". A stale `working` assertion (older than 2h) is treated as an
  abandoned turn.
- `agentbus who --all` and `agentbus peers --all` list idle sessions;
  `agentbus state working|idle` lets hook-less integrations report the state;
  the MCP `agentbus_who` tool takes `all`; the dashboard marks sessions
  `进行中` / `空闲` and sorts working sessions first.

### Changed

- npm distribution uses the `@aixyzstudio` scope for `agentbus-cli` and all
  platform packages, matching the release credentials; the installed command
  remains `agentbus`.
- DSH replaces the 5-second idle poller with a 30-second long-poll watcher;
  active watchers stop at turn end and idle watchers only return wake-worthy
  mail. `AGENTBUS_DSH_POLL_MS` is removed.
- Claude, ZCode and Kimi configurations cover additional lifecycle events;
  Kimi tool events remain observation-only while Server API push handles
  mid-turn delivery.
- `ask` correlates replies by sender and `replyTo` instead of consuming the
  first message from that peer. Legacy empty `replyTo` replies still work.
- `agentbus who`, `agentbus peers`, the SessionStart join summary and
  `agentbus status` list only sessions currently working by default. Finished
  sessions used to clutter every new session's roster, especially under DSH and
  Kimi, where one long-lived host PID keeps every past session "alive". Idle
  sessions remain registered, addressable and wakeable by a directed request.
- Protocol: `register` and `poll` accept an optional `state`, a new `state` op
  reports it explicitly, and session objects carry `state`, `state_at` and the
  derived `working` flag. `who` still returns every live session.

### Fixed

- Native endpoint tokens cross the hook→daemon wire protocol but are never
  serialized into session state or public APIs.
- The plugin-install help heredoc no longer executes backtick examples as
  shell commands.

## [0.1.0] - 2026-10-30

First public release.

### Added

- Local daemon with unique session names, name tombstones, per-session
  inboxes, presence, direct and broadcast messages, request/reply, notices and
  an urgent wake-up kind. The daemon auto-starts on first use, persists state
  atomically, and reaps dead sessions by PID (Linux) or TTL.
- Hook-driven delivery for Claude Code, ZCode and Kimi Code; a native Cordis
  plugin for DSH with idle steering; a stdio MCP server and a skill for other
  CLIs.
- Workspace-aware roster grouped by repository and worktree, a loopback-only
  chat-style dashboard (per-session color/initials avatars, chronological feed
  with the newest message at the bottom, broadcast/direct/pending filters,
  inline pending-request actions), an A2A subset and a documented JSON-lines
  socket protocol. A separate traffic log is deliberately omitted from the
  dashboard because it would duplicate the same messages in a second scroll
  area.
- `agentbus setup`: detects installed agents, lets the user choose which ones
  to wire, and configures hooks / the native DSH plugin / the skill in one
  idempotent pass. Supports `--yes`, `--agents`, `--dry-run`, `--uninstall`,
  `--json` and installs backups as `<file>.agentbus-bak`.
- npm distribution as `agentbus-cli` with prebuilt binaries for Linux and
  macOS (x64/arm64) through per-platform packages; no postinstall script.
- `scripts/build-release.sh` builds the npm packages, GitHub Release archives
  and `SHA256SUMS` from one tag; a tag-driven release workflow publishes them.
- Operator surface: `agentbus doctor`, `agentbus status`, `agentbus log`,
  `agentbus primer`, session contract injection and `AGENTBUS_*` configuration.
- Test suites: unit tests, `test/setup.sh` (installer), `test/e2e.sh`
  (delivery/web/A2A/MCP/restart), `test/dsh-idle-wake.sh` (mock agent) and
  `test/interop.sh` (real dsh ↔ claude, run manually).

### Changed

- `scripts/install.sh` now builds the binary and delegates all wiring to
  `agentbus setup`; `--hooks`, `--claude-hooks`, `--zcode-hooks`,
  `--kimi-hooks`, `--dsh-plugin` and `--plugin` keep working.
- `agentbus doctor` reports every supported agent and checks PATH resolution.
- Go module path is `github.com/windviki/agentbus`, so `go install` works.
- Documentation is English-canonical with a complete Chinese mirror, and adds
  an installation guide, release guide, contribution guide, security policy,
  changelog and issue/PR templates.
