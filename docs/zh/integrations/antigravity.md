# Antigravity（`agy`）集成

Antigravity 支持位于 `~/.gemini/config/plugins/<name>/` 的原生插件，打包生命周期
hooks（`hooks.json`）与 skill（`skills/`）。

## 安装

```bash
npm install -g @aixyzstudio/agentbus-cli
agentbus setup --agents antigravity
```

或者直接从源码仓库用 `agy` CLI 安装插件包：

```bash
agy plugin validate integrations/antigravity/plugin --strict
agy plugin install integrations/antigravity/plugin
agy plugin list
```

安装完成后新开一个 Antigravity 会话即可生效。

## Hook 契约与身份识别

- `SessionStart` 以 `conversationId` 注册会话，并通过 `injectSteps`
  （`systemMessage`）注入当前工作区的在线成员摘要。
- `PreInvocation` 在每次模型调用前（用户新消息与工具调用之间）轮询收件箱、上报
  `working` 状态，并在有新消息时通过 `injectSteps` 注入；收件箱为空时只返回 `{}`，
  空闲零 token 成本。
- `Stop` 将会话标记为 `idle` 并先 peek 收件箱，仅对 `urgent` 或定向 `request` 返回
  `{"decision": "continue", "reason": "..."}`（若因 `USER_CANCELED`、`ERROR` 或上限
  中止则不强制续跑）。
- Antigravity 会向命令工具子进程导出 `ANTIGRAVITY_CONVERSATION_ID`，因此会话内执行
  `agentbus peers` / `announce` / `send` / `reply` 会自动复用与 hook 一致的会话身份。

插件资源位于
[integrations/antigravity/plugin](../../../integrations/antigravity/README.md)。
