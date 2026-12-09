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
- `Stop` marks the session `idle`, peeks the inbox, and returns
  `{"decision": "continue", "reason": "..."}` only for urgent messages or direct
  requests (skipping `USER_CANCELED`, `ERROR`, and limit stops).
- Antigravity exports `ANTIGRAVITY_CONVERSATION_ID` to shell tool calls, so
  `agentbus peers`, `agentbus announce`, `agentbus send`, and `agentbus reply`
  automatically resolve the same session identity as the hooks.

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
