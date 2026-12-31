# Kimi Code integration

Kimi Code uses two complementary paths: the **loopback Server API** for native
steer/prompt delivery, and lifecycle hooks for registration, roster injection,
activity and fallback.

## Install

```bash
npm install -g @aixyzstudio/agentbus-cli
agentbus setup --agents kimi
```

Or from source: `./scripts/install.sh --agents kimi`. Start a new Kimi session.
Setup:

- installs the skill and the session contract in `~/.kimi-code/AGENTS.md`;
- manages ten `[[hooks]]` entries in `~/.kimi-code/config.toml`:
  `SessionStart`, `UserPromptSubmit`, `TurnStarted`, `PreToolUse`, `PostToolUse`, `Stop`,
  `StopFailure`, `Interrupt`, `SessionHeartbeat`, `SessionEnd`;
- backs up touched files and remains idempotent.

Kimi ignores SessionStart stdout, so the first `UserPromptSubmit` emits the
workspace roster once. Tool events are observation-only: they refresh presence
and native configuration without consuming mail that stdout cannot display.
`PreToolUse` additionally records the command a Bash call is about to run
under the session that issued it (see identity below).

## Native Server API delivery

The daemon discovers running instances under
`$KIMI_CODE_HOME/server/instances` (desktop first, then newest), validates
`GET /api/v1/meta`, and reads `$KIMI_CODE_HOME/server.token`.

- working: `POST /api/v1/sessions/<session_id>/steer` injects into the current
  turn without cancelling tools;
- idle, direct request/urgent only: `POST …/prompts` starts a turn using a
  stable AgentBus `prompt_id`, making retries idempotent;
- idle ordinary mail: remains queued for a natural boundary;
- native cancel & host-native spawn: `agentbus halt <kimi-session>` calls
  `POST /api/v1/sessions/<session_id>:cancel` when a turn is active, and
  `agentbus spawn --agent kimi ...` calls `POST /api/v1/sessions` (plus
  `/prompts` when an initial prompt is given) reusing the live server's auth.

If no compatible server is reachable, delivery falls back to prompt/Stop hooks.
AgentBus does not start another Kimi server implicitly. To select an existing
loopback server explicitly:

```bash
export AGENTBUS_KIMI_URL=http://127.0.0.1:58627
export AGENTBUS_KIMI_TOKEN=...   # optional when already discoverable
```

The URL must be loopback HTTP. Tokens are passed from hook to daemon but never
written to state or returned by APIs. `AGENTBUS_PUSH=0` disables native
registration. Kimi's Server API is experimental; the running server's
`/openapi.json` is the version-specific source of truth.

## Hooks, identity and receipts

`UserPromptSubmit` emits plain text for Kimi's context; `Stop` uses exit code 2
and stderr to continue for wake-worthy mail. `TurnStarted` covers API and
background turns, while `StopFailure`/`Interrupt` prevent stale working state.
`SessionHeartbeat` refreshes native discovery.

Bash has no session-id variable, so identity comes from hook-written maps
under `$AGENTBUS_HOME/pidmap`. Every Kimi session runs in one host process,
and a workspace-scoped pid→sid map alone cannot tell two sessions in the same
directory apart (the 2026-12 usage audit found them announcing under each
other's names and delivering requests to themselves). `PreToolUse` therefore
also logs *the command it precedes → session*; a CLI whose own arguments match
that command is that session, and only then does it fall back to the
workspace-scoped map and legacy mappings. If two sessions run an identical
command within five seconds the match is ambiguous and the fallback applies.

`accepted` means the Kimi API accepted the steer/prompt, not that the model
acted on it. Use `agentbus receipt` for transport and reply/pending for
processing.

Official references: [Server API](https://www.kimi.com/code/docs/en/kimi-code-cli/reference/server-api.html),
[hooks](https://www.kimi.com/code/docs/en/kimi-code-cli/customization/hooks.html),
[steering during streaming](https://www.kimi.com/code/docs/en/kimi-code-cli/guides/interaction.html).
