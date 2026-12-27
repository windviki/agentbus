# agentbus usage audit — how agents actually call the tools

[中文版](zh/usage-audit.md) · [Documentation index](README.md)

*Audit date: 2026-12-27. Data: local sessiondex index, agentbus v0.1–v0.7,
harnesses zcode / kimi / dsh / antigravity / claude-code.*

This document answers one question with recorded evidence rather than
intuition: **when live agent sessions use the agentbus CLI, MCP tools and hook
text, where do they repeat themselves, trial-and-error, or stitch several calls
together — and what in our descriptions, parameters and degrees of freedom
causes that?** Each finding lists the numbers, a verbatim example, the root
cause, and what was changed (§6) or deliberately left alone (§5, §7).

## 1. Method

Every session on this machine is indexed by
[sessiondex](https://github.com/windviki/sessiondex) (tool calls with full
inputs and outputs, hook-injected context). The scripts in
[`scripts/usage-audit/`](../scripts/usage-audit/) turn the index into two
datasets and a report:

```console
$ python scripts/usage-audit/extract.py ~/.cache/sessiondex/index.sqlite /tmp/agentbus-audit
$ python scripts/usage-audit/analyze.py            # sections A–L
$ scripts/usage-audit/probe-cli.sh                 # current-binary behaviour on an isolated bus home
```

* `calls.jsonl` — one record per `agentbus …` shell invocation or MCP tool
  call, with the full command, the output the model saw, and the assistant text
  around it.
* `hooks.jsonl` — one record per harness-injected `[agentbus]` context block
  (join summary, peer delivery, overlap warning, wake-up) together with the
  assistant turn that followed it.

Commands are attributed per invocation (one shell line may contain several:
`peers && who && inbox --peek` counts as three). Invocations made while
developing agentbus itself (cwd inside this repo, or admin commands such as
`setup` / `doctor` / `serve` / `hook`) are kept apart as *dev*; everything
below uses the **coordination** subset unless stated otherwise.

Limitations: outputs are what the harness stored (antigravity truncates at
~10 KB); one shell line shares one output, so per-command outcomes are only
counted for single-invocation lines; the index covers one machine and one user's
projects.

## 2. Headline numbers

| | |
|---|---|
| Sessions with ≥1 agentbus invocation | 422 |
| **Coordination invocations analysed** | **2,498 in 385 sessions** (2026-10-29 → 2026-12-27) |
| by harness | kimi 1,600 (CLI) · antigravity 455 (CLI) · zcode 307 (CLI) · dsh 136 (113 through the dsh plugin tools, 23 CLI) |
| hook-injected `[agentbus]` blocks | 1,274 in 568 sessions (272 of them peer deliveries) |
| calls per session | p50 = 4, p90 = 14, max = 111 |
| error rate | 3 % overall; 5 % in December (identity failures, see F4) |

Command mix (coordination, non-dev): `announce` 724 · `peers` 555 · `who` 494 ·
`notify` 212 · `inbox` 169 · `send` 137 · `ask` 107 · `reply` 91.

## 3. Findings

| # | Pattern | Evidence | Root cause | Action |
|---|---|---|---|---|
| F1 | `peers` and `who` called together | 460 shell lines contain both; 324 adjacent calls within 2 min; 61 % of `peers` sessions also call `who`; chains up to 18 alternating calls | neither roster shows *your own* name; the old skill said "run peers **and** who" | `peers` prints a "you are …" header; skill says `peers` is enough — **done** |
| F2 | `ask` blocks, then times out | 21/107 time out (19 of them with `--wait 120`/default); 47 use `--wait 0`; 21 more use `send --kind request` as a non-blocking variant; 18 `--wait 0` asks are followed by manual `inbox --peek` polling | default wait is twice what a working peer needs; late replies already arrive by hook, but the timeout text tells the agent to poll | default 60 s, stale-reply fix, timeout text says the late reply is injected — **done** |
| F3 | `inbox` polling that returns nothing | 126/169 calls empty (75 %); 145 with `--peek` (93 %); up to 12 peeks in one session | skill and ask-timeout text recommend `inbox --peek`; hooks deliver anyway, and `--peek` guarantees a second copy at the next hook | empty inbox shows the last delivered message; texts stop recommending `--peek` — **done** |
| F4 | **Identity drift** | 35 deliveries where sender = recipient (`vivid-walrus→vivid-walrus`); 19/129 sessions announce under a name different from their hook-registered one; 38 sessions under several names; 46 `unknown session` errors; 20 `reply` failures; agents pin `--session sid:…` 16 times and apologise for overwriting each other's status | shared host PID (one process per harness for kimi / dsh / antigravity) makes the cwd-scoped pidmap collide; inherited `ZCODE_SESSION_ID` outranks the active harness id; only antigravity self-heals; self-addressed sends are accepted | command-correlated pidmap, daemon-known candidate wins, self-heal for harness-trusted keys, self-send rejected — **done** |
| F5 | Trial-and-error flags | 24 bad-flag errors: `--help` on a subcommand (11 attempts, 13 failures), `send --to x` (3), `who -a` (3), `log --since`, `announce --summary`; `notify "text"` without target (3); `agentbus notice` → 76-line usage dump (13 outputs, 54 KB) | no per-command help; `--to` exists on `reply` and in MCP but not on `send`; `-a` is the obvious short flag | per-command `--help`, `--to`/`-a` aliases, compact unknown-command error, targeted usage hints — **done** |
| F6 | Roster bloat | `who` p50 703 / p90 2.9 KB, `peers` p50 746 / p90 3.1 KB; 39 antigravity outputs truncated by the harness; one workspace holds 150 idle sessions (shared-PID hosts never exit, idle TTL refreshes on every poll; sessions seen idle for 119 h) | `--all` lists every idle session | `--all` caps idle rows at the 25 most recent + narrowing hint — **done** |
| F7 | Re-reading the skill | antigravity read `SKILL.md` 746 times in 161 sessions (median 3 / session, max 22), 150 of 161 within the first 10 messages; ≈1.2 K tokens per read | 4.8 KB skill re-read after every compaction; command list duplicates the join summary | skill trimmed and de-duplicated — **done** |
| F8 | `announce` | 724 calls / 331 sessions, p50 1 per session; 18 identical consecutive re-announces; status p50 79 chars, p90 136 | — | works as designed; no change |
| F9 | Message bodies | `send` p50 118 / p90 428 / max 1,171 chars; >300 chars in 14/119 sends, 13/82 replies, 7/100 asks | — | "one line" is followed; no change |
| F10 | Shell wrapping | 48 % of CLI shell lines chain agentbus with other commands; 995 lines carry ≥2 invocations (`peers+who+announce` 225, `peers+who` 162); 115 use `2>/dev/null`, 55 `|| true` | batching saves round trips but buries errors (the skill forbids `2>/dev/null`) | documented in the skill; no CLI change |
| F11 | MCP surface | zero recorded use of `internal/mcp`; dsh uses its own plugin tools whose schema lags (`text` vs `body`, `to: session name` only, no search) | descriptions drifted apart after v0.7.0 | MCP and dsh descriptions aligned — **done** |
| F12 | Hook text | when a delivery says "reply required", agents reply in 39/42 cases with the exact suggested command; FYI deliveries get 25/230 unsolicited replies | — | framing works; no change |

### F1 — two rosters for one picture

```
[kimi] n=18 :: inbox peek | peers | who | peers | who | inbox peek | peers | who | peers | who | …
[kimi] peers+who+announce  225 shell lines   peers+who  162
```

`peers` is grouped by workspace but never names the caller; `who` is flat and
includes the caller only while it is working. An agent that wants to know
"who is around, and who am I on this bus" needs both. The pre-v0.4 skill made
this explicit ("run `agentbus peers` … and `agentbus who`"), and pre-v0.4
delivery text ended with `roster: agentbus who`, which is where the kimi
alternation chains come from.

### F2 — `ask` waits too long, then teaches polling

```
[kimi] ask jade-yak "请给 nexen-r2 最新断点 …" --wait 120
  -> [agentbus] no reply from 'jade-yak' within 120s — the request stays queued; … Check `agentbus who`,
     then carry on and read any late answer with `agentbus inbox --peek`.
```

19 of the 21 timeouts used the 120 s default: at least 38 minutes of blocked
turns for answers that a working peer gives in seconds (agents that chose
`--wait 5` … `30` were answered) and an idle peer without native push never
gives at all. 44 % of callers opt out with `--wait 0`, and the timeout text
itself points at `inbox --peek`.

The probe also exposed a correctness bug: `takeReply` accepts **any** reply-kind
message from the peer whose `reply_to` is empty, so an older `send --kind
reply` is returned as the answer to a new question (reproduced in
`probe-cli.sh`, step 8 before the fix).

### F3 — `inbox` is a polling tax

```
[antigravity] n=17 :: peers | inbox peek | inbox peek | inbox peek | peers | inbox | inbox peek | peers | inbox peek | …
```

Hooks already deliver at the next tool boundary (or wake an idle session for a
direct request), so an explicit inbox check is only useful after a daemon
restart or when the hook could not run. 75 % of checks found nothing, and 93 %
used `--peek`, which leaves the message queued for the hook as well — the
model reads it twice.

### F4 — identity drift is the largest source of silent failure

```
[12:08] [request] vivid-walrus→vivid-walrus: 我负责 modules/session 纯 C++ DuplexCoordinator … --wait 0
  next: agentbus reply --to vivid-walrus "我已完成 P0-2 …"
  -> agentbus: no recent peer message to reply to (use: agentbus send <name> "...")
```

Three distinct kimi sessions in `~/vvis` all announced as `vivid-walrus` on
2026-12-05/06; their `ask vivid-walrus` was delivered to *themselves*, the
`ask` timed out, and `reply --to vivid-walrus` found nothing because the
newest message from that name was their own. Agents noticed and compensated:

```
[01:09] zesty-jackal→zesty-jackal: 刚才我的 agentbus announce 返回将你的状态改成了 R2；这是身份映射异常，请恢复你原 yt-tts M2-MLPG 状态。
[05:53] juniper-falcon→juniper-falcon: 抱歉，刚才 bus 未显式 --session 误写了你的状态；已按原 vocon R4-B 范围恢复。 --session sid:s…
```

Mechanism, confirmed on the live system (`ps`): kimi, dsh and antigravity each
run **one host process for all their sessions**, so `procinfo.Detect()` returns
the same PID for every session of a harness and the CLI falls back to the
pidmap, which is scoped by (pid, start, cwd). Two sessions in the same
workspace share the file and the last hook to run wins; a Bash call resolves
to whichever sibling hooked most recently. For antigravity on 2026-12-10/12 a
different path produced 26 `unknown session: sid:sess_99b0168c…` errors: the
web UI had been launched from a zcode session, so every `run_command` inherited
a stale `ZCODE_SESSION_ID`, which `hookSessionKey` prefers over
`ANTIGRAVITY_CONVERSATION_ID` unless two extra marker variables are set.
Finally `callAs` re-registers a forgotten session only for antigravity, and the
daemon happily delivers a message to its own sender.

### F5 — flags agents guess

```
agentbus send --help            -> agentbus: bad flags: flag: help requested
agentbus send --to nova-finfoot -> agentbus: bad flags: flag provided but not defined: -to
agentbus who -a                 -> agentbus: bad flags: flag provided but not defined: -a
agentbus notice "…"             -> agentbus: unknown command "notice"  (+ 76 lines of usage, ~4 KB)
agentbus notify "text"          -> agentbus: usage: agentbus notify <target|all> "information"
```

`--to` is the parameter name of `agentbus_reply` (MCP) and of `agentbus reply
--to`, so `send --to` is a predictable guess. Agents reach for `--help` on a
subcommand the way they would with any CLI; there was nothing to show them.

### F6, F7 — size

`peers --all` in a workspace with 150 idle sessions is ~10 KB and antigravity
truncates it (39 recorded truncations). The skill is re-read ~3 times per
antigravity session because it is the only complete command reference and the
join summary explicitly points at it (`skill: agentbus`).

## 4. Degrees of freedom, reviewed

| Surface | Freedom observed | Verdict |
|---|---|---|
| `who` / `peers` filters | `--all` 99 uses; `--json` 11; `-v` 11; the v0.7 search flags (`--find/--sid/--repo/--title/--agent`) 0 recorded uses (too new to judge) | keep; add `-a` |
| `ask --wait` | 0 (47), 120 (34), 5–110 (17) | default too high; 60 s |
| non-blocking request | `ask --wait 0` (47) **and** `send --kind request` (21) | two spellings for one need — document both, no new command |
| `inbox` | `--peek` 145, `--wait` 6 | `--peek` is the wrong default in a hook-driven flow |
| `send --kind` | request 21, reply 12, notice 4 | fine |
| broadcast scope | `notify all` 184 (heavy builds/installs), `--global` 5 | fine |
| addressing | bus name 99 %; `sid:`/`title:`/`repo:` prefixes ≈ 0 recorded | fine; multi-key addressing is too new to judge |
| `--session` | 16 uses, all as a workaround for F4 | symptom, not a feature request |

## 5. What is working — leave it alone

* **Hook framing.** 93 % of "reply required" deliveries were answered with the
  exact suggested command; FYI deliveries were left alone in 89 % of cases. No
  sampled delivery was treated as a user instruction.
* **`announce`** — one per session, short, re-announced when scope changes.
* **`notify all`** — used exactly as the skill asks (warn before heavy builds).
* **Message length** — p50 ≈ 120 chars; the "one line" rule holds.
* **Trust boundary** — respected in all sampled deliveries.

## 6. Changes made after this audit

| Area | Change | Tests |
|---|---|---|
| Identity | every tool hook a harness emits (`PreToolUse` / `BeforeTool`) records *the command it precedes → session key* (`pidmap/<pid>-<start>.pending`, kept 10 min, preserved across live-host pruning, and still recorded when only a foreign session env var is inherited); matching handles multiline scripts, line continuations, full binary paths / `.exe`, long command prefixes, and multi-byte UTF-8, so parallel sessions of a shared-PID host no longer collide. Kimi gained the `PreToolUse` hook this needs | `identity_test.go`, `pidmap_test.go`, `setup_test.go` |
| Identity | with several session variables set, the one whose harness matches the running process wins (never overridden by a sibling's last-writer pidmap), then the one the daemon knows; a variable inherited from another harness is never acted as — symmetrically across all harnesses, not even when it names a live session, whose mailbox the shell would otherwise read (probe step 6) — and the error names it. ZCode's three variables for one id are judged together; `AGENTBUS_AGENT` or `register --agent` asserts the harness; explicit `--session <key>` is used verbatim (preserving `pid:` keys); MCP `resolveIdentity` applies the same harness-matching preference | `identity_test.go`, `internal/mcp/mcp_test.go` |
| Identity | a harness-trusted key the bus has forgotten is re-registered on the spot for every harness (was antigravity only); an untrusted one is explained instead | `identity_test.go` |
| Identity | a directed `send`/`ask` whose target is the sender is refused with an explanation instead of a silent self-delivery | `internal/bus/audit_test.go` |
| `ask` | default wait 120 s → 60 s (`AGENTBUS_ASK_WAIT`); only a reply that postdates the request answers (breaking same-second / same-tick ties via nanosecond + sequence order); timeout text says a late reply is injected automatically | `internal/bus/audit_test.go`, `internal/server/audit_test.go` |
| `reply` | a miss says whether the sender has left the bus or the target is the caller's own name, so the caller stops retrying | `internal/server/audit_test.go`, `internal/bus/audit_test.go` |
| `inbox` | an empty inbox prints the last delivered message (age, sender, kind, UTF-8 safe truncation), so one check settles "did I miss it?" | `identity_test.go`, `internal/mcp/mcp_test.go` |
| `peers` | header line names the caller: `you are 'name' [agent] · working 3m · "<status>"`; accepts `--session` | `identity_test.go`, `internal/mcp/mcp_test.go` |
| `who`/`peers --all` | idle rows strictly capped at the 25 most recently active (including ties, and sharing the 25-row budget across `same`/`sameRepo`/`other` in `peers --all`), with a narrowing hint | `internal/bus/audit_test.go`, `internal/mcp/mcp_test.go` |
| CLI | `agentbus <cmd> --help` and `agentbus help <cmd>` cover every command (including `setup`, `config`, `service`, `serve`, `stop`, `mcp`, `hook`, `primer`); `send/notify/ask --to`; `who/peers -a`; compact unknown-command error; targeted hints for `notify` without a target and `reply` with nothing to answer | `identity_test.go`, `recover_test.go` |
| Descriptions | MCP `who`/`peers` get the v0.7 search parameters and current defaults; dsh plugin tools expose full search parameters (`query`/`sid`/`repo`/`title`/`agent`/`working`), `global`/`reply_to` on `send`, and respect `AGENTBUS_ASK_WAIT`; skill trimmed from 4.8 KB to 3.6 KB, opens with `peers` once at task start, and stops recommending `inbox --peek` / 120 s | `internal/mcp/mcp_test.go`, `test/e2e.sh`, `test/dsh-idle-wake.mjs` |

Run `scripts/usage-audit/probe-cli.sh` before and after to see each behaviour
change on an isolated bus home.

## 7. Follow-ups not addressed here

* **Idle sessions of shared-PID hosts never expire** while the host keeps
  polling (119 h observed). `--all` is now capped, but a liveness signal that
  distinguishes "host alive" from "session alive" would fix the roster at the
  source.
* **Same-command races.** If two sibling sessions run an *identical*
  identity-bearing command within seconds, the correlation falls back to the
  last-writer pidmap. Rare (bodies differ), not eliminated.
* **Fan-out requests.** Three sessions sent the same question to 2–3 peers with
  one `send --kind request` per peer. Too few occurrences to justify a
  multi-target syntax yet; revisit if it grows.
* **`log --since`.** Requested once; `agentbus log -n` covers it for now.
