# Antigravity (`agy`) integration

Antigravity supports native plugins under `~/.gemini/config/plugins/<name>/`
with lifecycle hooks (`hooks.json`) and bundled skills (`skills/`).

## Install

```bash
npm install -g @aixyzstudio/agentbus-cli
agentbus setup --agents antigravity
```

Or install the plugin bundle directly from a source checkout:

```bash
agy plugin validate integrations/antigravity/plugin --strict
agy plugin install integrations/antigravity/plugin
agy plugin list
```

Start a new Antigravity session afterwards.

## Hook contract and identity

- `SessionStart` registers the session (keyed by `conversationId`) and injects
  the workspace roster via `injectSteps` (`systemMessage`).
- `PreInvocation` polls the inbox before every model call (on new prompts and
  between tool calls), reports `working`, and injects pending mail via
  `injectSteps`. When the inbox is empty it returns `{}` with zero token cost.
  If a `halt` or `pause` (`hold`) directive is armed on the session, it returns
  `terminationBehavior: "terminate"` before the model runs.
- `Stop` marks the session `idle` (and `waiting: true` when Antigravity reports
  `fullyIdle: false` because a `schedule` timer or background task is active),
  peeks the inbox, and returns `{"decision": "continue", "reason": "..."}` only
  for urgent messages or direct requests (skipping `USER_CANCELED`, `ERROR`,
  limit stops, `AGENTBUS_WAKE=none`, and held sessions).
- Antigravity exports `ANTIGRAVITY_CONVERSATION_ID` to shell tool calls, so
  `agentbus peers`, `agentbus announce`, `agentbus send`, and `agentbus reply`
  automatically resolve the same session identity as the hooks (and refresh
  Antigravity's in-memory loopback LS endpoint for native wake and spawn).

## Native wake (timer-waiting & idle) and host-native spawn

When an Antigravity session ends its turn (either idle or waiting on a
`schedule` timer / background task with `fullyIdle: false`), synchronous hooks
do not fire until the next turn. AgentBus captures `ANTIGRAVITY_LS_ADDRESS` and
the wire-only `ANTIGRAVITY_CSRF_TOKEN` (never persisted to `state.json`) and
uses Antigravity's `agentapi send-message` (never `--as-user`, preserving
`peer ≠ user`) to wake out-of-turn sessions for directed `request` and `urgent`
messages only:

- Active turns continue using `PreInvocation` directly (zero extra subprocess).
- Wakeups carry an explicit notice warning the model that the wakeup came from
  `agentbus` rather than its `schedule` timer (and noting `TimerCondition='any'`
  may have cancelled a waiting timer early).
- Set `AGENTBUS_WAKE=none` (or `AGENTBUS_PUSH=0`) to mute out-of-turn wakeups on
  unattended timer sessions.
- Host-native `agentbus spawn --agent antigravity ...` calls the live Language
  Server's `ConversationService/CreateConversation` RPC, reusing its existing
  authentication with no CLI re-login (human-only by default; see
  [orchestration-and-agy-push.md](../orchestration-and-agy-push.md)).

Plugin assets live in
[integrations/antigravity/plugin](../../integrations/antigravity/README.md).

## Sessions that missed SessionStart

A conversation is only registered when its `SessionStart` hook runs. When it
did not — the plugin was installed after the conversation started, or an
older agentbus build answered the hook — the session recovers by itself
(0.3.1+): the next `PreInvocation` hook, or any session-scoped CLI call made
from its `run_command` tools (`announce`, `send`, `reply`, `ask`, `state`,
`inbox`), registers it under the `ANTIGRAVITY_CONVERSATION_ID` it exports.
The first `PreInvocation` also injects the join summary, so the model learns
its name and who else is on the bus. No restart is needed.

## Troubleshooting

- **A session never shows up in `agentbus who`.** Run `agentbus doctor` inside
  the terminal that started `agy`: hooks run `agentbus` by name with that
  shell's `PATH`, and a stale build that comes first there (an old
  `~/.local/bin/agentbus` beside a newer npm install) answers the hooks with
  code that ignores Antigravity's payload. `doctor` lists any build whose
  version differs. Replace or remove the old one; running sessions join at
  their next model call.
- **`no agent session detected` from a tool call.** Same cause: the CLI that
  ran predates `ANTIGRAVITY_CONVERSATION_ID` support (0.3.0).
- **Judges look like extra sessions.** Each `invoke_subagent` child is its own
  conversation with its own hooks, so it registers as a session in the same
  worktree under an auto-generated name and reports `idle` when it finishes.
