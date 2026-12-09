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

## 错过 SessionStart 的会话

会话只有在 `SessionStart` hook 运行时才注册。如果没有运行——插件在会话启动之后才
安装，或 hook 被旧版 agentbus 接管——会话会自行恢复（0.3.1+）：下一次
`PreInvocation` hook，或会话内通过 `run_command` 执行的任何会话级命令
（`announce` / `send` / `reply` / `ask` / `state` / `inbox`），都会按其导出的
`ANTIGRAVITY_CONVERSATION_ID` 完成注册。首次 `PreInvocation` 还会注入加入摘要，让
模型知道自己的名字和总线上的其它会话。无需重启会话。

## 排障

- **某个会话始终不出现在 `agentbus who`。** 在启动 `agy` 的那个终端里运行
  `agentbus doctor`：hook 按名字调用 `agentbus`，用的是该 shell 的 `PATH`；若那里
  排在前面的是旧构建（例如 npm 新装之外残留的 `~/.local/bin/agentbus`），hook 会
  由忽略 Antigravity 载荷的旧代码应答。`doctor` 会列出所有版本不同的构建。替换或
  删除旧文件后，运行中的会话会在下一次模型调用时加入。
- **工具调用报 `no agent session detected`。** 原因相同：执行该命令的 CLI 早于
  支持 `ANTIGRAVITY_CONVERSATION_ID` 的版本（0.3.0）。
- **judge 评委显示为额外的会话。** 每个 `invoke_subagent` 子代理都是独立的会话，
  拥有自己的 hooks，因此会以自动生成的名字注册为同一工作树下的会话，结束后上报
  `idle`。
