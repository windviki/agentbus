# 协议与接口参考

设计动机见 [design.md](design.md)；安装接线见 [integrations/](integrations/)。

## 1. 身份与命名

| 概念 | 规则 |
|---|---|
| 会话键 | 来自 hook JSON 或 `$AGENTBUS_SESSION_ID` 的 `sid:<uuid>`；否则按优先级取 harness 会话变量（活动 Antigravity 运行时的 `ANTIGRAVITY_CONVERSATION_ID`、`CLAUDE_CODE_SESSION_ID`、`CLAUDE_SESSION_ID`、`ZCODE_SESSION_ID`、`KIMI_SESSION_ID`）。多个同时存在时，与当前进程 harness 一致者优先，其次 daemon 已认识的（最后写入者的兄弟 pidmap 不会覆盖显式匹配的变量）。都没有（或仅有外部继承变量）时：`PreToolUse` / `BeforeTool` hook 为*本条命令*写入的命令关联映射，再是按工作区隔离的 pid→sid 映射（父目录与旧格式回退）；最后兜底 `pid:<pid>:<starttime>`。指向其他 harness 的变量来自父 shell 的继承，永远不会被据以行事或用来注册——那个会话还在线也一样；报错会点名该变量并建议 `--session <key>`。`AGENTBUS_AGENT` 可强制这一判定所用的 harness。ZCode 用三个变量名导出同一个 id，只要其中一个匹配，这个 key 就是本进程自己的。显式 `--session <key>` 原样使用（保留 `pid:` 与自定义 key） |
| 名字 | 自动或指定；规范化为 `[a-z0-9-]{1,32}`；冲突追加 `-2` 等 |
| 名字墓碑 | 离开后保留 1h（阻止裸名落入 title 子串匹配误投）；**同一会话 ID** 在 1h 内重新注册会自动收回原名字 |
| 人类 | 无会话身份时为 `user`；看板默认 `user-web` |

## 2. CLI

```
agentbus hook [--async-watch]           # 生命周期入口；异步模式供 Codex 使用
agentbus setup [--yes] [--agents claude,zcode,kimi,dsh,codex,antigravity|all|none]
                                        # [--no-autostart] [--dry-run] [--uninstall] [--json]
agentbus config [--list|-l|list] [--show-origin] [--json] [--path]
agentbus config [--get|get] <key> | [set] <key> <value> | [--unset|unset] <key>
agentbus config --init [--force] [--no-web] [--no-web-ui] [--no-autostart]
agentbus service status|install|uninstall|start|stop|restart
agentbus register [--name bob] [--agent dsh] [--cwd DIR] [--print-name] [--json]
                                        # --agent 同时声明 harness，继承的会话变量按它判定
agentbus who|list [-a|--all] [--find Q|-q Q] [--sid ID] [--repo R] [--title T] [--agent A]
                  [--working] [-v|--json]   # 正在工作；--all 含空闲（最多列最近活跃的 25 个）
agentbus whoami [--session KEY] [--json]    # 查看本会话解析到的名字、短 SID、状态与投递能力
agentbus peers [--cwd DIR] [--session KEY] [-a|--all] [--find Q|...] [--working] [--json]
                                        # 首行 "you are '<name>'" + 按工作区分组（全组共享 25 条空闲上限）
agentbus state working|idle
agentbus announce "<status>"
agentbus send [--json] [--global] [--working] [--kind chat|request|reply|notice|urgent] [--reply-to ID]
              [--to TARGET]... <target|a,b|all> "<msg>"  # 支持逗号扇出或重复 --to；拒绝定向发给自己；不可唤醒/暂停目标立即提示
agentbus receipt <message-id> [--json] # 逐收件人投递回执（queued/pushing/accepted/expired/undelivered）
agentbus ask [<name>|--to <name>] "<question>" [--wait 60] [--urgent|--kind request|urgent] # 默认 60（AGENTBUS_ASK_WAIT）；
                                        # 只接受晚于请求的回复；目标离开立即退出；--wait 0 = 入队后立即返回
agentbus reply "<msg>" [--to <name>]   # 无可答时说明发送者是否已离开或指向自己
agentbus notify [--global] [--working] [--to TARGET]... <target|a,b|all> "<info>"
agentbus halt <target> [--reason "..."] [--json]
agentbus pause <target> [--reason "..."] [--cancel] [--json]
agentbus resume <target> [--message "..."] [--json]
agentbus spawn --list [--json]
agentbus spawn --agent antigravity|kimi [--cwd DIR] [--project ID] [--model M] [--title T] ["prompt"]
agentbus inbox [--wait 60] [--peek] [--history|--all] [--json]  # 为空时显示最后一条已投递；--history 列出最近已投递历史
agentbus <command> --help               # 查看单个子命令的用法、flag 与示例（或 agentbus help <command>）
agentbus prune [--idle N]               # 清理陈旧空闲会话
agentbus leave
agentbus log [-n 20]
agentbus primer
agentbus mcp
agentbus status | doctor
agentbus serve [--detach] | stop
```

flag 可放在位置参数之后（如 `agentbus reply "done" --to bob`）。`--session <key>` 原样覆盖身份。`agentbus <command> --help`（或 `agentbus help <command>`）打印单个命令帮助。

## 3. Hook 入口

输入：

```json
{ "hook_event_name": "PostToolUse", "session_id": "uuid", "cwd": "/repo" }
```

| 事件 | 状态 | 行为 / 输出 |
|---|---|---|
| `SessionStart` | idle | 注册 + 原生端点；支持时注入 primer + 名册 |
| `UserPromptSubmit` | working | poll(ack)；消息以 `additionalContext` 输出（Kimi 为纯文本） |
| `PreInvocation` | working | Antigravity 每次模型调用前触发：poll(ack) 并输出 `injectSteps`；若会话被标记 `halt`/`hold` 则返回 `terminationBehavior: "terminate"` |
| `PreToolUse`、`PostToolUse`、`PostToolUseFailure`、`PostToolBatch` | working | 同上，并附带被动文件冲突提醒（仅另一对端刚编辑过同一文件时提示）；Kimi 工具事件 observation-only，只 peek |
| `PreCompact` | 不变 | Claude Code 压缩恢复：重新注入精简的总线身份与对端摘要 |
| `TurnStarted` | working | Kimi/API turn 开始；peek + 刷新端点，无输出 |
| `Stop` | idle | 先 peek，只对可唤醒消息消费并继续（`decision:block`；Kimi exit 2 + stderr） |
| `StopFailure`、`Interrupt` | idle | 标记 idle，不强制续跑 |
| `SessionHeartbeat` | 不变 | 刷新 presence/原生发现，不消费 |
| `SessionEnd` | — | 静默 leave |

`agentbus hook --async-watch` 只用于 Codex 的异步 `UserPromptSubmit` hook。
它以 `active_only=true` 长轮询最多 540 秒；Stop/Interrupt 使其空返回且不消费。
活动 turn 中收到消息时，`additionalContext` 进入下一次模型请求。异步完成不会
唤醒空闲 Codex。

DSH 插件内部 `Watch` 事件接受 `agentbus_state` 与 `wait_ms`。工作中使用
`active_only`；空闲使用 `wake_only`，只返回 urgent/定向 request。插件将返回的
reason 映射为 `agent.steer`。

## 4. 本地 IPC 协议

各平台使用相同的 JSON-lines 请求/响应（每行一条）：

| 平台 | 端点 |
|---|---|
| Linux / macOS | `$AGENTBUS_HOME/bus.sock`，0600（当路径超过系统 `sun_path` 上限时自动回退到 `/tmp/ab-<uid>-<hash>/bus.sock`，目录权限 `0700`：macOS 上限 103 字节、Linux 107 字节） |
| 原生 Windows | `\\.\pipe\agentbus-<hash>`，由规范化 `AGENTBUS_HOME` 派生；管道 ACL 只允许当前用户访问 |

`agentbus status` / `doctor` 会打印当前端点。客户端应使用 Go client transport，
不要在 Windows 上假设端点是文件系统 socket。

请求字段：`op, id, want, agent, cwd, repo, branch, pid, pid_start, status,
state, delivery, to, from, body, kind, reply_to, global, working_only, wait_ms,
ack, wake_only, wake_policy, active_only, claim, driver, error, msg_id, n`。

| op | 关键字段 | 语义 |
|---|---|---|
| `ping` | — | daemon 存活 |
| `register` | `id, want, agent, cwd, state?, delivery?` | 注册/刷新（同 ID 1h 内重登收回原名）；返回名字与其他会话 |
| `announce` | `id, status` | 更新公告 |
| `send` | `to, body, kind, reply_to, global?, working_only?`（`id` 或 `from`） | 排队；返回 `msg_id`、`recipients`、`working_recipients`、`idle_recipients`、`dup` 与投递诊断（`delivery_warning`、`target_state`、`target_can_wake`、`push_error`） |
| `ask` | `id, to, body, kind?, wait_ms` | 定向 `request` 或 `urgent`；正数等待关联答复（目标离开立即返回 `target_gone: true`），0 排队即返回并附诊断 |
| `reply` | `id, body, to?` | 回复最新可寻址消息并带 replyTo |
| `poll` | `id, ack, wait_ms, state?, delivery?, wake_only?, active_only?, claim?` | peek/消费/占用；已接收消息进入 5 条复读区 |
| `complete` | `id, claim, driver, error?` | 内部：接受或释放原生占用 |
| `receipt` | `msg_id` | `receipts{recipient: {state, driver, error, updated_at}}` |
| `state` | `id, state` | 显式上报 working/idle |
| `mine` | `id` | 最近已接收消息 |
| `who` / `status` | — | 全部存活会话，含推导的 `working` 与可选原生 `delivery` |
| `leave` | `id` | 离开并进入墓碑 |
| `log` | `n` | 最近环形日志，新的在前 |
| `control` | `to, action (stop\|hold\|resume), reason?, cancel?, body?` | 默认仅人类可用（`control.allow_peer`）；原生取消或 hook 边界软停止/暂停 |
| `hosts` | — | 当前活宿主与控制/新开会话能力列表 |
| `spawn` | `agent, cwd?, project_id?, model?, title?, tags?, prompt?` | 在活着的 Antigravity LS 或 Kimi Server 上免认证新开会话（默认仅人类） |
| `shutdown` | — | 停止 daemon |

回执状态为 `queued`、`pushing`、`accepted`、`expired`、`undelivered`。
`accepted` 仅表示 hook 或 Harness API 接受批次，不表示模型已处理。`expired`
表示未读副本超过 6h TTL 或因 200 条收件箱上限被淘汰；`undelivered` 表示收件
人离开或被超时回收时仍未投递的未读副本。占用不持久化；恢复后 pushing 回执
改回 queued。

wire 中的 `delivery` 为 `{driver, address?, native_id?, wake?, project_id?, bin?, token?}`。token 只允许
出现在这个请求里；session 对象、`/api/state` 与 `state.json` 均不序列化它。
`wake` 为 `request`（默认）、`urgent`、`all` 或 `none`。

活动推导：显式 working 在 `bus.busy_ttl`（默认 20 分钟 / `1200s`，可通过
`AGENTBUS_BUSY_TTL` 或 `config.toml` 配置）内可信，idle 即空闲（若宿主上报则附带
`waiting: true`）；未上报的会话只在最近 10 分钟出现过时算 working。

限制：正文 8KB、收件箱 200、复读 5、最近日志 300、每 sender 20 条/分钟、60 秒
去重、原生占用 30 秒。

## 5. 消息模型

```json
{
  "messageId": "m17a...-3",
  "replyTo": "m17a...-2",
  "from": "bob",
  "to": "hazel-yorkie",
  "kind": "request",
  "recipients": 1,
  "body": "split files or tests?",
  "ts": 1730000000,
  "context": {"cwd": "/repo", "repo": "/repo/.git", "branch": "main", "status": "refactoring tests"}
}
```

广播 `to="all"` 默认仅发给同仓库的在线对端（加 `--global` / `global: true` 才跨
仓库广播），为除 sender 外的每个匹配会话各投一份，各自独立占用与回执。
`user` 与 `user-web` 是全局日志/看板中的虚拟人类收件人。`ask` 只消费来自目标
peer 且 `replyTo` 匹配的答复（空 replyTo 仅为旧版兼容）；其他消息保留排队。

Kimi 的 `client_type=kimi_code_cli` 选择纯文本 prompt 输出与 exit-2 Stop 延续。
工具事件仍是 observation-only，不消费消息。

## 6. 原生 Harness 端点

### Claude Code

hook 注册 `CLAUDE_CODE_MESSAGING_SOCKET` 与 `CLAUDE_CODE_MESSAGING_TOKEN`。
daemon 向每会话 unix socket 或 Windows 命名管道写入 auth frame 与有序 `priority=next` user frame，
并用 `session_id` 防止过期目标误投。Claude 在工作中于工具调用之间接收，空闲时
只允许 request/urgent 开新 turn。socket 写成功仅表示传输接收；目标 inbound
hold/refuse 策略仍然有效。

### Kimi Code

daemon 从 `$KIMI_CODE_HOME/server/instances` 发现存活 loopback 实例（桌面优先，
再按最新启动排序），并读取 `$KIMI_CODE_HOME/server.token`。活动会话走
`POST /api/v1/sessions/<id>/steer`；允许的空闲投递走带稳定 AgentBus `prompt_id`
的幂等 `POST …/prompts`。可用 `AGENTBUS_KIMI_URL` / `AGENTBUS_KIMI_TOKEN` 覆盖，
经 hook 传递；URL 必须是 loopback HTTP。没有存活 server 时降级普通 hooks。

### Antigravity（`agy`）

hooks 与会话级 CLI 调用上报 `ANTIGRAVITY_LS_ADDRESS`、仅走内存的
`ANTIGRAVITY_CSRF_TOKEN`、`ANTIGRAVITY_PROJECT_ID` 与 `agentapi` 路径提示。活动
turn 继续直接走同步 `PreInvocation`；turn 外会话（空闲或 `Stop` 带 `fullyIdle: false`
的 `waiting` 态）仅对定向 `request`/`urgent` 通过 `agentapi send-message` 唤醒
（绝不传 `--as-user`，剥离代理变量，带防 timer 误判提示）。活宿主 `spawn` 调用
loopback `ConversationService/CreateConversation`。

### DSH / Codex / ZCode

DSH 使用插件长轮询 + `agent.steer`。Codex 使用异步 hooks，不再向活动 thread 另挂
一个 app-server。ZCode 使用生命周期 hooks。这样避免多个 app-server 同时拥有一个
会话。

## 7. HTTP 看板与 A2A

监听 loopback `127.0.0.1:${AGENTBUS_WEB_PORT:-8787}`；可选 bearer token 对所有
入口生效。

| 入口 | 说明 |
|---|---|
| `GET /` | 内嵌响应式看板（桌面双栏 + 手机竖屏布局） |
| `GET /api/state` | `{ok, version, uptime, now, web_identity, sessions[], messages[], unread, receipts, hosts[]}` |
| `POST /api/send` | `{to, body, kind, from, replyTo?}` → `{ok, messageId, to, recipients, dup, relayedVia?, relayedTarget?, relayedNativeId?}` |
| `POST /api/delete` | 删除未读 pending 副本；已接收历史返回 409 |
| `POST /api/control` | `{target, action (stop\|hold\|resume), reason?, cancel?, message?}` → 控制会话停止/暂停/恢复 |
| `POST /api/spawn` | `{agent, cwd?, project_id?, model?, title?, prompt?}` → 在活宿主内新开会话 |
| `GET /api/config` | 返回当前生效配置、各字段来源及平台自启动服务状态（Token 不回显） |
| `POST /api/config` | `{updates?: {key: val}, unsets?: [key]}` — 原子写入 `config.toml` 并联动同步自启动服务 |
| `GET /.well-known/agent-card.json` | 根 Agent Card |
| `GET /a2a/<name>/.well-known/agent-card.json` | 会话 Agent Card |
| `POST /a2a/<name>` | A2A JSON-RPC `message/send`，仅 text parts |

看板的接口都相对页面自身地址（`./api/…`）调用，因此在 code-server 的
`/proxy/<port>/` 下直接可用。code-server 把 `/proxy/<port>` 与 `/proxy/<port>/`
当作同一页面，服务端无法区分；不带尾斜杠打开时，页面会在发出第一个请求前
自行归位到 `/proxy/<port>/`（页面内的一行脚本，不是服务端重定向）。

`receipts` 形状为 `{messageId: {recipient: {state, driver, error, updated_at}}}`。
A2A 排队后同步返回，不代表模型已处理。streaming/tasks/artifacts/push notification
不实现。

## 8. MCP（stdio）

协议 `2025-06-18`，换行分隔 JSON-RPC：initialize、ping、tools/list、tools/call。

| 工具 | 参数 | CLI |
|---|---|---|
| `agentbus_who` | `all?, query?, sid?, repo?, title?, agent?, working?` | `who` |
| `agentbus_peers` | `all?, cwd?, query?, sid?, repo?, title?, agent?, working?`（首行 `you are '<name>'`） | `peers` |
| `agentbus_announce` | `status` | `announce` |
| `agentbus_send` | `to, body, kind?, reply_to?, global?, working_only?` | `send` |
| `agentbus_ask` | `to, body, wait_seconds?, urgent?` | `ask` |
| `agentbus_reply` | `body, to?, reply_to?` | `reply` |
| `agentbus_inbox` | `peek?, wait_seconds?` | `inbox` |
| `agentbus_receipt` | `message_id` | `receipt` |
| `agentbus_state` | `state` | `state` |

身份由原生进程祖先链决定（Linux `/proc`、macOS Darwin `sysctl`、Windows
Toolhelp/Win32、其他 Unix 平台 `ps`）；同一 agent 进程的工具调用共享信箱。

## 9. 环境变量

| 变量 | 默认 | 作用 |
|---|---|---|
| `AGENTBUS_HOME` | `~/.agentbus` | 状态目录 |
| `AGENTBUS_CONFIG` | `$AGENTBUS_HOME/config.toml` | 覆盖 TOML 配置文件路径 |
| `AGENTBUS_AGENT` | 探测 | 强制 agent 标签——同时作为继承会话变量判定的当前 harness |
| `AGENTBUS_NAME` | 自动 | hook 注册期望名字 |
| `AGENTBUS_SESSION_ID` | 探测 | 身份覆盖 |
| `AGENTBUS_ASK_WAIT` | `60` | `agentbus ask` 默认等待回复的秒数 |
| `AGENTBUS_IDLE_TTL` | `86400` | 空闲会话过期秒数（`0` 禁用） |
| `AGENTBUS_SUBAGENT_IDLE_TTL` | `1800` | 空闲子会话过期秒数（`0` 禁用） |
| `AGENTBUS_BUSY_TTL` | `1200` | 无活动时 `working` 状态有效秒数 |
| `AGENTBUS_PRIMER` | 开 | `0` 不注入会话契约 |
| `AGENTBUS_WAKE` | `request` | `urgent` 仅 urgent；`all` 任意消息可唤醒；`none`（`never`/`off`）静音空闲/等待唤醒 |
| `AGENTBUS_PUSH` | 开 | `0` 禁用原生推送注册，保留 hooks |
| `AGENTBUS_ALLOW_PEER_CONTROL` | `false` | 允许 agent 会话（不仅人类）调用 `halt`/`pause`/`resume`/`spawn` |
| `AGENTBUS_MAX_SPAWN_DEPTH` | `1` | 开启 peer 控制时的最大嵌套创建深度 |
| `AGENTBUS_AGENTAPI_BIN` | 自动 | 覆盖 Antigravity `agentapi` 可执行文件路径 |
| `AGENTBUS_KIMI_URL` | 发现 | Kimi Server API loopback base URL |
| `AGENTBUS_KIMI_TOKEN` | 发现 | Kimi API token 覆盖（仅 wire） |
| `KIMI_CODE_HOME` | `~/.kimi-code` | Kimi 配置、实例/token 发现根目录 |
| `CLAUDE_CONFIG_DIR` | `~/.claude` | Claude settings 与私有 skill 根目录 |
| `CODEX_HOME` | `~/.codex` | Codex hooks 与私有 skill 根目录 |
| `DSH_HOME` | `~/.dsh` | setup 使用的 DSH profile 根目录 |
| `AGENTBUS_WEB` | 开 | `0` 关闭看板/A2A HTTP 监听 |
| `AGENTBUS_WEB_UI` | 开 | `0` 仅禁用 `/` 前端页面托管，保留 `/api/*` 与 `/a2a/*` |
| `AGENTBUS_WEB_HOST` | `127.0.0.1` | HTTP 监听地址 |
| `AGENTBUS_WEB_PORT` | `8787` | web 端口 |
| `AGENTBUS_WEB_TOKEN` | 空 | HTTP bearer token |
| `AGENTBUS_AUTOSTART` | 开 | `0` 关闭平台登录自启动服务 |
| `AGENTBUS_BIN` | 取决于 launcher | npm launcher/DSH 插件使用的二进制 |
