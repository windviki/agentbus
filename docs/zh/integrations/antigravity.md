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
  空闲零 token 成本。若会话被标记了 `halt` 或 `pause`（`hold`），会在模型调用前返回
  `terminationBehavior: "terminate"` 执行软停止。
- `Stop` 将会话标记为 `idle`（当 Antigravity 传入 `fullyIdle: false`，即正在等待
  `schedule` timer 或后台任务时额外标记 `waiting: true`），先 peek 收件箱，仅对
  `urgent` 或定向 `request` 返回 `{"decision": "continue", "reason": "..."}`（若因
  `USER_CANCELED`、`ERROR`、上限中止、`AGENTBUS_WAKE=none` 或会话处于 `hold` 则不续跑）。
- Antigravity 会向命令工具子进程导出 `ANTIGRAVITY_CONVERSATION_ID`，因此会话内执行
  `agentbus peers` / `announce` / `send` / `reply` 会自动复用与 hook 一致的会话身份
  （并同步刷新仅驻留内存的 loopback LS 端点供原生唤醒与新开会话使用）。

## 原生唤醒（等待 timer / 空闲）与活宿主新开会话

当 Antigravity 会话结束当前 turn（包括闲置或因 `schedule` timer / 后台任务挂起等待
`fullyIdle: false`）时，同步 hooks 在下一 turn 前不会触发。AgentBus 会捕获
`ANTIGRAVITY_LS_ADDRESS` 与仅走内存的 `ANTIGRAVITY_CSRF_TOKEN`（绝不写入
`state.json`），通过 Antigravity 的 `agentapi send-message`（绝不传 `--as-user`，
守住 `peer ≠ user` 边界）仅对定向 `request` 与 `urgent` 消息即时唤醒 turn 外会话：

- 活动 turn 内仍直接走 `PreInvocation`（无额外子进程开销）。
- 唤醒正文明确标注消息来自 `agentbus` 而**不是 timer 触发**（并提醒若 timer 使用了
  `TimerCondition='any'` 可能已被提前取消，必要时重建 timer）。
- 值守/定时会话可通过 `AGENTBUS_WAKE=none`（或 `AGENTBUS_PUSH=0`）完全静音。
- `agentbus spawn --agent antigravity ...` 直接调用活着的 Language Server 的
  `ConversationService/CreateConversation`，复用已有认证免重新登录（默认仅人类可用，
  详见 [orchestration-and-agy-push.md](../orchestration-and-agy-push.md)）。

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
