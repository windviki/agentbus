# Antigravity 原生推送与轻量会话控制面方案

[English](../orchestration-and-agy-push.md) · [中文文档首页](README.md) · [设计文档](design.md)

> 状态：已确认并推进实施 · 2026-12-31
> 范围：
> 1. Antigravity（`agy`）等待 timer / 空闲会话的原生推送与唤醒机制
> 2. 三层轻量会话控制面（Hook 边界软停止/暂停、宿主原生打断与新开会话、能力矩阵与权限护栏）

---

## 1. 问题一：Antigravity 等待 timer / 空闲会话的即时唤醒

### 1.1 现状根因

在 Antigravity（`agy`）中，当会话调用 `schedule` 设置 timer 后，模型会主动结束当前 turn，挂起等待系统事件唤醒：

1. turn 结束触发同步 `Stop` hook，Antigravity 在 stdin 中传入 `terminationReason: "NO_TOOL_CALL"` 与 `fullyIdle: false`（表示仍有后台任务或 timer 在运行）；
2. 此前 `agentbus` 未解析 `fullyIdle`，直接将该会话标为 `idle` 并在收件箱为空时返回 `{}`；
3. Antigravity 的 hooks（`SessionStart` / `PreInvocation` / `Stop`）均为同步阻塞，仅在活动 turn 内触发，不支持 async hook；
4. `internal/delivery` 仅支持 `claude` 与 `kimi` 的 native push（外加 DSH 进程内 watcher 与 Codex 活动 turn 异步 hook），Antigravity 缺少 turn 外唤醒通道。

因此，发往“等待 timer”或“空闲” `agy` 会话的消息只能停留在 `queued`，直到 timer 到点开启新 turn 并执行 `PreInvocation` 后才被看到。

### 1.2 实测可用的原生机制

在本机 Antigravity Language Server 上实测验证了两个官方原语：

- **原生唤醒推送（`agentapi send-message`）**：
  - Antigravity 提供的 `agentapi`（位于 `~/.gemini/antigravity/bin/agentapi`，封装 `<language_server> agentapi "$@"`）支持：
    ```bash
    agentapi send-message [--title=<title>] <recipient_conversation_id> <content>
    ```
  - 仅凭 `ANTIGRAVITY_LS_ADDRESS` 与 `ANTIGRAVITY_CSRF_TOKEN`（仅限 loopback、剥离代理环境变量、关闭 stdin、**不依赖** `ANTIGRAVITY_CONVERSATION_ID` 且**不使用** `--as-user`）即可返回 0，并在 1–2 秒内触发目标会话的 reactive wakeup 开启新 turn。
  - 不使用 `--as-user` 保证了消息仍为 agent message，不破坏 `peer ≠ user` 信任边界。
- **活动 turn 与 turn 外分工**：
  - 当 `agy` 会话处于 **working** 状态时，`PreInvocation` 已在每次模型调用前自动注入待读消息，无需额外拉起 `agentapi` 子进程；
  - 当 `agy` 会话处于 **turn 外**（`Working == false`，包括等待 timer/后台任务或完全空闲）时，由 `agentbusd` 通过现有原子 claim / receipt / hook 降级管线调用 `antigravity` driver 唤醒。
- **等待态感知（`fullyIdle`）**：
  - `Stop` hook 解析 `fullyIdle`：`fullyIdle == false` 时将 `waiting` 置为 `true`（在 CLI 与看板中显示为 `waiting <ago>`），让 peer 和人类能够区分“挂起等 timer/后台任务”与“彻底闲置”。

### 1.3 副作用与护栏

| 副作用 | 触发机制 | 护栏设计 |
|---|---|---|
| **提前取消或混淆 Timer（`TimerCondition` 冲突）** | 若目标的 `schedule` 设置了 `TimerCondition: "any"`，任何原生消息到达都会提前取消该 timer；若为 `"never"`，timer 仍在后台运行，被提前唤醒的模型可能误判为定时触发或重复设 timer。 | **严格遵守唤醒梯子**：仅对定向 `request` 和 `urgent` 唤醒，普通 `chat`/`notice`/`reply`/广播绝不惊醒；推送正文明确标注“这是 `[agentbus]` 跨会话唤醒，**不是你的 timer 触发**”，提示模型处理后检查或必要时重建 timer。 |
| **Token 与上下文开销** | 每次唤醒都会跑一轮带完整历史的模型调用。 | 默认沿用 `WakesIdlePolicy`（仅定向 request / urgent）；新增 `AGENTBUS_WAKE=none`（`never`/`off`）静音策略，与 `AGENTBUS_PUSH=0`、`AGENTBUS_WAKE=urgent` 配合。 |
| **信任边界漂移** | `--as-user`（仅 sidecar 可用）会把 peer 文本伪装成用户指令。 | 严禁对总线投递使用 `--as-user`。 |
| **Token 轮换 / 重启窗口** | `ANTIGRAVITY_CSRF_TOKEN` 仅驻留内存，绝不落盘 `state.json`。 | hooks 与 Antigravity 会话内 CLI 命令都会刷新内存 token；若推送失败，释放 claim 并平滑降级到下一次 `PreInvocation` hook。 |

---

## 2. 问题二：轻量会话控制面与编排边界

### 2.1 定位与非目标

`agentbus` 的核心价值是**轻量、零运维、不接管宿主进程、空闲零 token、跨 CLI 对等总线**。它不应演化为重型进程托管器，也不应在核心 daemon 中重写各厂商 CLI 的 OAuth / Provider 认证逻辑（例如 ZCode 桌面端与 CLI 配置割裂的问题）。

因此，将编排拆分为**三层能力模型**，按“低成本高通用 → 活宿主免认证 → 可选外置”渐进落地：

| 层级 | 底层机制 | 能提供的能力 | 认证与维护成本 |
|---|---|---|---|
| **L1：纯 Hook 边界层** | 现有生命周期 hooks + daemon 控制标记 | 全 hook harness 通用的**软停止（`stop`）与边界暂停（`hold`）**、恢复（`resume`） | 零额外认证，立即覆盖活会话 |
| **L2：活宿主原生控制面** | 多会话宿主的 loopback API / 进程内插件 | 真打断（Kimi `:cancel`）、**免认证在活宿主内新开会话**（Antigravity `ConversationService/CreateConversation`、Kimi `POST /api/v1/sessions` + `/prompts`） | 复用宿主已有鉴权，新会话直接出现在原 UI |
| **L3：外部 CLI / ACP Runner**（后续可选） | 用户配置模板或 ACP 协议（`agy acp`、`kimi acp` 等） | 拉起与控制单会话进程型 CLI（Claude Code、Codex、ZCode） | 成本最高，明确保持在核心之外 |

### 2.2 6 家 Harness 能力矩阵

| Harness | 宿主架构 | 原生推送 / 唤醒 | 原生打断 | Hook 软停止 / 暂停 | 活宿主新开会话 |
|---|---|---|---|---|---|
| **Antigravity (`agy`)** | 共享 Language Server | `agentapi send-message`（turn 外唤醒） | 无公开 cancel RPC | `PreInvocation` / `PostInvocation` 返回 `terminationBehavior: "terminate"` | `ConversationService/CreateConversation` |
| **Kimi Code** | 共享本地 Server（`kimi web`/Desktop） | `POST /api/v1/sessions/{id}/steer` 与 `/prompts` | `POST /api/v1/sessions/{id}:cancel` | 暂停/停止时禁止 Stop 延续 | `POST /api/v1/sessions` + `/prompts` |
| **DSH** | 共享 Host（Cordis 插件） | 长轮询 watcher + `agent.steer` | 视后续 Host API | hook 提示 + 禁止 Stop 延续 | 视后续 Host 插件 API |
| **Claude Code** | 单会话独立进程 | 每会话 inbox socket | 无（明确不取消工具） | `PreToolUse` 返回 `permissionDecision: "deny"` | 无（归 L3 Runner） |
| **Codex** | 单会话 CLI | 活动 turn 异步 hook | 外部 CLI 无附着接口 | `PreToolUse` 返回 `permissionDecision: "deny"` | 无（归 L3 Runner） |
| **ZCode** | 桌面 / CLI 分离 | 纯 hook | 无 | `PreToolUse` 返回 `permissionDecision: "deny"` | 无（归 L3 Runner） |

每个在线会话在 `who` / `/api/state` 中动态上报派生字段 `capabilities`（`push` / `wake` / `cancel` / `soft_stop` / `spawn`），`/api/state` 同时上报当前可用的活宿主列表 `hosts`，CLI 与 Web 看板按实际能力渲染和降级，不强求 6 家拉齐。

### 2.3 停止（Halt）、暂停（Pause/Hold）与恢复（Resume）语义

不对进程发送 `SIGSTOP`（会直接憋断 LLM 流式 HTTP 连接），而是采用清晰的回合/边界控制语义：

- **`halt` / `stop`（停止本轮）**：
  - 在目标会话上写入 `control.action = "stop"`；
  - 若目标支持原生 cancel（如 Kimi `:cancel`）且正在工作，daemon 立即发起原生取消；
  - 否则（或原生取消失败）在下一 hook 边界执行软停止：Antigravity 通过 `PreInvocation`/`PostInvocation` 返回 `terminationBehavior: "terminate"` 终止模型调用；Claude Code / Codex / ZCode 通过 `PreToolUse` 返回 `deny` 阻止下一步工具调用；
  - 会话转入 `idle` 后，`stop` 标记自动清除。
- **`pause` / `hold`（暂停直至恢复）**：
  - 写入 `control.action = "hold"`（可选 `--cancel` 同步尝试原生取消当前轮）；
  - 跨回合持续生效，在 hook 边界持续拦截并禁止 `Stop` 延续，直到显式调用 `resume`。
- **`resume`（恢复）**：
  - 清除 `control` 标记；若附带 `--message "..."`，同步向目标发送定向消息（支持原生唤醒的 harness 会立即继续执行）。

### 2.4 信任边界（默认仅人类可用）

发消息只是协作建议（`peer ≠ user`），而**新开会话**与**打断/暂停他人会话**属于执行控制权。为防止递归 fork bomb、越权提权或跑偏 agent 误杀人类会话：

- **默认策略（`control.allow_peer = false`）**：
  - **人类调用方**（Web 看板 `/api/control`、`/api/spawn`，或在非 agent 终端执行的本地 CLI）默认放行；
  - **agent 会话内部发起的调用**（通过会话环境变量与进程树识别）默认**拒绝**。
- **显式开启（`control.allow_peer = true` / `AGENTBUS_ALLOW_PEER_CONTROL=1`）**：
  - 允许 peer 发起控制与 spawn，同时强制受 `control.max_spawn_depth`（默认 `1`，环境变量 `AGENTBUS_MAX_SPAWN_DEPTH`）约束，避免无限嵌套拉起。

---

## 3. 分阶段实施路线

1. **阶段一（本次落地）**：
   - Antigravity `fullyIdle` 等待态 + `antigravity` native push driver（`agentapi send-message`、防 timer 误判 framing、`AGENTBUS_WAKE=none`）；
   - 会话控制状态机（`halt` / `pause` / `resume`）、Kimi 原生 `:cancel`、hook 边界拦截（`PreInvocation` terminate、`PreToolUse` deny、`Stop` 抑制）与默认仅人类权限护栏（`control.allow_peer`、`control.max_spawn_depth`）；
   - 每会话 `capabilities` 与活宿主 `hosts` 发现；
   - Antigravity（`ConversationService/CreateConversation`）与 Kimi（`POST /api/v1/sessions` + `/prompts`）活宿主原生 `spawn`；
   - CLI（`halt`、`pause`、`resume`、`spawn`）与 Web 看板（`/api/control`、`/api/spawn`、会话控制条、新建会话弹窗、配置开关）。
2. **阶段二（后续演进）**：
   - 验证 DSH Host 插件 API 后接入 DSH 原生 spawn / abort；
   - 结合任务公告提案推进 Steering 2.0（`queue`/`steer` + `handled` ack）。
3. **阶段三（可选外置）**：
   - 面向单会话进程型 CLI 的用户自定义 Runner 模板或独立 ACP Runner（`agy acp`、`kimi acp` 等），不污染核心总线。
