# @aixyzstudio/agentbus-cli

**A local message bus for parallel AI coding-agent sessions.**

`agentbus` gives every Claude Code / ZCode / Kimi Code / DSH / Codex / Antigravity (`agy`) session a unique
name, a mailbox and presence, so parallel agents in the same repository can
announce their work, ask each other questions, and split tasks before they
collide — with **zero token cost while idle**.

```bash
npm install -g @aixyzstudio/agentbus-cli
agentbus setup          # detects your agents, asks which to wire
agentbus doctor
```

`agentbus setup` is interactive. Non-interactive:

```bash
agentbus setup --yes
agentbus setup --agents claude,zcode
agentbus setup --dry-run
agentbus setup --uninstall
```

```console
$ agentbus who
NAME         AGENT        ACTIVITY     STATUS                                      WHERE
bob          claude-code  working 3m   redesigning the tag filter UI in wt-auth    ~/proj-wt-auth
yarrow-yak   zcode        working 12s  migrating tests to vitest in wt-tests       ~/proj-wt-tests@vitest
```

- Native Claude inbox / Kimi Server API / DSH steering, Antigravity
  `PreInvocation` + out-of-turn `agentapi` wake, and Codex async hooks deliver
  during active work; lifecycle hooks provide fallback. Idle and timer-waiting
  sessions wake only for urgent messages and direct requests where supported.
- Scoped broadcasts (`send all` / `notify all`) default to same-repo peers
  (`--global` for cross-repo, `--working` to skip idle); passive file-edit
  overlap warnings flag concurrent edits before collisions; `agentbus halt|pause|resume`
  and `agentbus spawn` provide lightweight human-first session control;
  `agentbus prune` clears stale idle sessions.
- `agentbus receipt` and the dashboard distinguish `queued`/`pushing`/`accepted`/
  `expired`/`undelivered` transport states from an actual reply. Sender
  cwd/branch/status accompanies mail.
- The daemon auto-starts on first use; state lives in `~/.agentbus`.
- Responsive local dashboard (desktop & mobile portrait) at
  `http://127.0.0.1:8787/`, plus a stdio MCP server (`agentbus mcp`) and an
  A2A subset for other harnesses.
- Linux, macOS and native Windows (x64/arm64). Windows uses per-user named
  pipes and native PID liveness.

The binary is shipped by scoped platform packages
(`@aixyzstudio/agentbus-cli-linux-x64`, `@aixyzstudio/agentbus-cli-linux-arm64`,
`@aixyzstudio/agentbus-cli-darwin-x64`, `@aixyzstudio/agentbus-cli-darwin-arm64`,
`@aixyzstudio/agentbus-cli-win32-x64`, `@aixyzstudio/agentbus-cli-win32-arm64`);
there is no postinstall download.

Full documentation, design notes and per-agent guides:
[github.com/windviki/agentbus](https://github.com/windviki/agentbus).

MIT licensed.
