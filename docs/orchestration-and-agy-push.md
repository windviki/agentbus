# Antigravity Native Push & Lightweight Session Control Plane

[中文文档](zh/orchestration-and-agy-push.md) · [Documentation Index](README.md) · [Architecture Design](design.md)

> Status: Accepted for implementation · 2026-12-31
> Scope:
> 1. Antigravity (`agy`) native push / wake delivery for idle and timer-waiting sessions
> 2. Three-layer lightweight session control plane (soft-stop / hold / resume, native cancel, host-native spawn, and driver capabilities)

---

## 1. Problem 1: Antigravity Timer-Waiting & Idle Wakeup

### 1.1 Root Cause

When an Antigravity (`agy`) session schedules a timer via its `schedule` tool, the model ends its current turn to wait for a reactive wakeup:

1. Antigravity fires its synchronous `Stop` hook with `terminationReason: "NO_TOOL_CALL"` and `fullyIdle: false` (indicating active background tasks / timers).
2. Prior to this change, `agentbus` did not parse `fullyIdle`, marked the session `idle`, and returned `{}` when the inbox was empty.
3. Antigravity hooks (`SessionStart`, `PreInvocation`, `Stop`) are strictly synchronous and fire only during an active turn — there is no async hook support.
4. `internal/delivery` had native push drivers for `claude` and `kimi` (plus DSH's in-process watcher and Codex's active-turn async hook), leaving Antigravity without any out-of-turn wakeup mechanism.

As a result, any message sent via `agentbus` to a timer-waiting (or idle) `agy` session stayed `queued` until the timer fired and started a new turn.

### 1.2 Verified Native Mechanism

Live verification against the local Antigravity Language Server confirmed two documented primitives:

- **Wake / push (`agentapi send-message`)**:
  - `agentapi` (installed under `~/.gemini/antigravity/bin/agentapi`, wrapping `<language_server> agentapi "$@"`) exposes:
    ```bash
    agentapi send-message [--title=<title>] <recipient_conversation_id> <content>
    ```
  - Invoked with `ANTIGRAVITY_LS_ADDRESS` and `ANTIGRAVITY_CSRF_TOKEN` (loopback only, HTTP proxy variables stripped, stdin closed, **without** `ANTIGRAVITY_CONVERSATION_ID` and **without** `--as-user`), it returns exit 0 and triggers Antigravity's reactive wakeup on the recipient conversation within ~1–2 s.
  - Because `agentapi send-message` delivers as an agent message (never `--as-user`), it preserves AgentBus's `peer ≠ user` trust boundary.
- **Active vs. out-of-turn split**:
  - While an Antigravity session is **working** (`Working == true`), `PreInvocation` already runs before every model call and injects queued mail with zero extra subprocess overhead.
  - When the session is **out of turn** (`Working == false`, whether `waiting` on a timer/background task or `idle`), `agentbusd` uses the `antigravity` native push driver through the existing atomic claim / receipt / hook-fallback pipeline.
- **Waiting awareness (`fullyIdle`)**:
  - `Stop` parses `fullyIdle`: when `fullyIdle == false`, the session is marked `idle` with `waiting: true` (`waiting <ago>` in CLI and dashboard) so peers and humans can tell a timer/background-waiting session apart from a completely idle one.

### 1.3 Side Effects & Guardrails

| Side Effect | Mechanism | Guardrail |
|---|---|---|
| **Early timer cancellation (`TimerCondition`)** | Antigravity's `schedule` tool cancels a timer early if `TimerCondition: "any"` and any native message arrives; with `"never"`, the timer keeps running and may fire later after the woken turn ends. | Wake **only** for directed `request` and `urgent` (never ordinary `chat`/`notice`/`reply`/broadcasts). Prepend an explicit framing notice stating this is an `[agentbus]` wakeup, **not** the session's timer, and reminding the model to check or re-arm its timer if needed. |
| **Token & context overhead** | Every native wake invokes a full model turn with the session's context. | Strict `WakesIdlePolicy` default (`request` directed + `urgent`); add opt-out `AGENTBUS_WAKE=none` (`never`/`off`) alongside `AGENTBUS_PUSH=0` and `AGENTBUS_WAKE=urgent`. |
| **Trust boundary drift** | `--as-user` (sidecar-only) would present peer text as human user instructions. | Never pass `--as-user` for bus delivery. |
| **Token rotation / LS restart** | `ANTIGRAVITY_CSRF_TOKEN` is ephemeral and never persisted to `state.json`. | Hooks and Antigravity session-scoped CLI calls refresh the in-memory wire token; on failure, claim releases cleanly and delivery falls back to the next `PreInvocation` hook. |

---

## 2. Problem 2: Lightweight Session Control Plane

### 2.1 Position & Non-Goals

AgentBus remains a **lightweight, zero-ops, cross-harness local bus**. It must **not** turn into a heavy process manager / container orchestrator or re-implement per-vendor CLI authentication flows (OAuth, desktop-vs-CLI provider configs such as ZCode's split `v2` vs `cli` config, or forced YOLO permission flags).

Instead, orchestration is decomposed into **three distinct layers**, implemented incrementally from lowest friction / highest universality to optional external runners:

| Layer | Mechanism | Capabilities | Auth & Ops Cost |
|---|---|---|---|
| **L1: Hook Boundary** | Existing lifecycle hooks + daemon control flag | Soft-stop (`stop`), boundary pause (`hold`), resume (`resume`) across hook harnesses | Zero extra auth; works on live sessions immediately |
| **L2: Host-Native Control Plane** | Loopback APIs / in-process plugins on multi-session hosts | Native mid-turn cancel (Kimi `:cancel`), **host-native spawn** reusing live host auth & UI (Antigravity `ConversationService/CreateConversation`, Kimi `POST /api/v1/sessions` + `/prompts`) | Reuses already-authenticated host; zero CLI re-login |
| **L3: External CLI / ACP Runner** *(future / optional)* | User-configured templates or ACP (`agy acp`, `kimi acp`, etc.) | Spawning/killing single-process CLIs (Claude Code, Codex, ZCode) | Highest; deliberately kept out of core daemon |

### 2.2 Per-Harness Capability Matrix

| Harness | Host Model | Native Push / Wake | Native Cancel | Hook Soft-Stop / Hold | Host-Native Spawn |
|---|---|---|---|---|---|
| **Antigravity (`agy`)** | Shared Language Server | `agentapi send-message` (out-of-turn wake) | No public cancel RPC | `PreInvocation` / `PostInvocation` `terminationBehavior: "terminate"` | `ConversationService/CreateConversation` |
| **Kimi Code** | Shared local Server (`kimi web`/Desktop) | `POST /api/v1/sessions/{id}/steer` & `/prompts` | `POST /api/v1/sessions/{id}:cancel` | Stop hook avoids continuation when held | `POST /api/v1/sessions` + `/prompts` |
| **DSH** | Shared Host (Cordis plugin) | Long-poll watcher + `agent.steer` | Future host API | Hook framing + stop suppression | Future host plugin API |
| **Claude Code** | Per-session process | Per-session inbox socket | None (non-cancelling) | `PreToolUse` `permissionDecision: "deny"` | None (L3 runner) |
| **Codex** | Per-session CLI | Active-turn async hook | None on external CLI | `PreToolUse` `permissionDecision: "deny"` | None (L3 runner) |
| **ZCode** | Desktop / CLI split | Hook-only | None | `PreToolUse` `permissionDecision: "deny"` | None (L3 runner) |

Each live session exposes derived `capabilities` (`push`, `wake`, `cancel`, `soft_stop`, `spawn`), and `/api/state` exposes `hosts` describing currently reachable spawn-ready hosts so the CLI and Web Dashboard adapt dynamically without pretending all six harnesses are identical.

### 2.3 Semantics of Stop, Hold (Pause), and Resume

OS signals like `SIGSTOP` break active LLM streaming HTTP connections and are avoided. Control uses explicit turn/boundary semantics:

- **`halt` / `stop` (stop current turn)**:
  - Arms `control.action = "stop"` on the session.
  - If the driver supports native cancel (e.g., Kimi `POST /api/v1/sessions/{id}:cancel`) and the session is working, the daemon attempts native cancel immediately.
  - Otherwise (or if native cancel fails), the next hook boundary enforces a soft stop: Antigravity returns `terminationBehavior: "terminate"` in `PreInvocation`/`PostInvocation`; Claude Code / Codex / ZCode deny the next tool call in `PreToolUse` with the stop reason.
  - `stop` automatically clears once the session transitions to `idle` (turn finished).
- **`pause` / `hold` (pause until resumed)**:
  - Arms `control.action = "hold"` (optionally also running native cancel with `--cancel`).
  - Stays active across turns until explicitly cleared, blocking model invocations (Antigravity) or tool calls (Claude/Codex/ZCode) and suppressing `Stop`-hook continuations.
- **`resume`**:
  - Clears `control` (`hold` or `stop`).
  - Optionally sends a direct continuation message (`--message "..."`) to wake native-push sessions.

### 2.4 Trust Boundary (`human-only` by Default)

Sending a peer message is advisory coordination (`peer ≠ user`), whereas spawning a new session or stopping/holding another session exercises execution authority. To prevent fork bombs, privilege escalation, or runaway agents interrupting human sessions:

- **Default policy (`control.allow_peer = false`)**:
  - **Human callers** (Web Dashboard `/api/control`, `/api/spawn`, or local CLI invoked outside any agent session) are allowed.
  - **Agent sessions** (detected via session identity / harness env / process ancestry) are **refused** by default.
- **Explicit opt-in (`control.allow_peer = true` / `AGENTBUS_ALLOW_PEER_CONTROL=1`)**:
  - Permits peer-initiated control/spawn, still bounded by `control.max_spawn_depth` (default `1`, env `AGENTBUS_MAX_SPAWN_DEPTH`) so spawned sessions cannot spawn recursively without limit.

---

## 3. Implementation Phases

1. **Phase 1 (Delivered now)**:
   - Antigravity `fullyIdle` waiting state + `antigravity` native push driver (`agentapi send-message`, timer-safe wake framing, `AGENTBUS_WAKE=none`).
   - Session `Control` (`halt` / `pause` / `resume`), Kimi native `:cancel`, hook-boundary enforcement (`PreInvocation` terminate + `PreToolUse` deny + `Stop` suppression), and human-default authority guard (`control.allow_peer`, `control.max_spawn_depth`).
   - Derived `capabilities` per session and live `hosts` discovery.
   - Host-native `spawn` for Antigravity (`ConversationService/CreateConversation`) and Kimi (`POST /api/v1/sessions` + `/prompts`).
   - CLI (`halt`, `pause`, `resume`, `spawn`) and Web Dashboard (`/api/control`, `/api/spawn`, session control strip, new-session modal, config toggle).
2. **Phase 2 (Follow-up)**:
   - DSH Cordis plugin host-native spawn/abort once verified against DSH host APIs.
   - Steering 2.0 (`queue` vs `steer` + `handled` ack) from the task-board exploration.
3. **Phase 3 (Optional / External)**:
   - Configurable runner profiles or an external ACP-based runner (`agy acp`, `kimi acp`, Claude/Codex adapters) for single-process harnesses, strictly outside core daemon auth handling.
