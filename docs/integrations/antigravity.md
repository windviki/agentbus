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
