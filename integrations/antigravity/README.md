# Antigravity (`agy`) integration assets

This directory carries the native Antigravity plugin bundle (`plugin/`):

- `plugin.json` — native Antigravity plugin manifest
- `hooks.json` — `SessionStart` / `PreInvocation` / `Stop` lifecycle hooks, all calling `agentbus hook`
- `skills/agentbus/SKILL.md` — bundled copy of the skill

Install via `agentbus setup --agents antigravity` or directly with the Antigravity CLI:

```bash
agy plugin validate integrations/antigravity/plugin --strict
agy plugin install integrations/antigravity/plugin
```

Wiring guide and verification steps: [docs/integrations/antigravity.md](../../docs/integrations/antigravity.md).
