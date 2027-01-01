# 测试与验证

## 1. 测试分层

| 层 | 位置 | 验证什么 | 依赖 |
|---|---|---|---|
| 单元 | `internal/{bus,client,config,delivery,localconn,mcp,pathutil,procinfo,server,service,sessionmeta,web}/*_test.go`、`*_test.go` | 注册、占用/降级、回执、原生 frame/API、答复关联、会话控制/新开、配置/自启动、看板与手机竖屏布局防回归、持久化、本地传输、进程身份与路径 | Go |
| Windows 安装器 | [test/install-windows.ps1](../../test/install-windows.ps1) | 隔离的原生构建/setup/doctor/卸载与 `-NoPath` 安全性 | Windows PowerShell 5.1+ |
| 端到端 | [test/e2e.sh](../../test/e2e.sh) | 真 daemon + hook JSON + 原生推送 + 异步 watcher + Web/A2A/MCP + 重启 | Go、Node、curl |
| 原生传输 | [test/native-push.mjs](../../test/native-push.mjs) | 真实二进制对 mock Claude socket、Kimi Server API、Codex 异步 hook | Go、Node |
| DSH 原生推送 | [test/dsh-idle-wake.mjs](../../test/dsh-idle-wake.mjs) | 空闲 request 唤醒 + 活动中无工具事件推送（mock agent，不花模型额度） | Go、Node |
| 插件结构 | `claude plugin validate` / `plugin details` | 插件清单、hooks 是否被宿主接受 | Claude Code |
| 安装器 | [test/setup.sh](../../test/setup.sh) | 临时 `HOME` 下的探测、选择、幂等、备份与卸载 | Go、python3 |
| 使用审计探针 | [scripts/usage-audit/probe-cli.sh](../../scripts/usage-audit/probe-cli.sh) | 在隔离的 bus home 上逐条验证[使用审计](usage-audit.md)改动的 CLI 行为（子命令 help、`--to`、拒绝自发、`ask` 关联、空收件箱、roster 上限）；`AGENTBUS_BIN` 分别指向上一版和新一版二进制各跑一次，即可看到每条行为变化 | Go |
| 互操作 | [test/interop.sh](../../test/interop.sh) | 真实 dsh ↔ claude 会话能否收发并作出反应 | dsh、claude、额度 |

## 2. 单元测试

```bash
go test ./...            # 全部
go test ./internal/bus -v
go test -race ./...      # 并发/竞态（可选，较慢）
```

## 3. 端到端（e2e）

```bash
./test/setup.sh           # 安装器：探测/幂等/卸载，使用临时 HOME
./test/e2e.sh
node test/native-push.mjs  # 通过真实二进制验证原生传输
./test/dsh-idle-wake.sh   # DSH 空闲 + 活动中推送（mock agent）
```

原生 Windows 还需运行：

```powershell
powershell -ExecutionPolicy Bypass -File .\test\install-windows.ps1
```

CI 在 `ubuntu-latest`、`macos-latest` 与 `windows-latest` 运行单元、安装器、
总线、DSH 与 npm 测试，并交叉构建 Linux、macOS 与 Windows 的 x64/arm64 二进制。

脚本会在 `mktemp` 的 `AGENTBUS_HOME` 中自起 daemon（看板端口默认 18787，
可用 `AGENTBUS_WEB_PORT` 覆盖），退出时停止 daemon，不碰真实 `~/.agentbus`。
覆盖场景：

| 段 | 断言 |
|---|---|
| build | 二进制可构建 |
| daemon | 首次使用自动拉起，`status` 通告 web 地址 |
| SessionStart | 注册、名字、名册包含对端状态、会话契约（primer） |
| 工作区 | `peers` 按 worktree/repo 分组；Kimi 首个 prompt 自动注入名册 |
| 投递 | PostToolUse 注入、ack 后不重复投递 |
| 投递梯子 | chat 不唤醒；定向 request 唤醒并 flush 队列；广播 request 不唤醒；`AGENTBUS_WAKE=urgent` 退回仅 urgent；urgent 始终唤醒 |
| 原生 + 异步 | Claude socket 推送/空闲策略/不重复，Kimi steer/空闲 prompt/回执，Codex 活动中异步上下文；独立临时 daemon |
| ask | 定向 request 请求-答复往返，答复被消费不重复投递 |
| reply | 无需记 id，回复最近一条对端消息（kind=reply + replyTo） |
| notify | 单向通知、无回复语义 |
| 错误 | 未知收件人报错并给建议 |
| Web | `/api/state`（含 unread、receipts、hosts）、`/api/send`（含 kind=request 唤醒与 swarm 转达）、`/api/delete` 删除未读、`/api/control`、`/api/spawn`、`/api/config`、内嵌页面与相对路径、广播/单点、工作区分组、聊天式消息流与手机竖屏响应式 UI 标记 |
| A2A | Agent Card、`message/send` 投递、未知方法 `-32601` |
| MCP | initialize / tools/list / tools/call 走真实总线 |
| 运维 | log、leave + 墓碑、PID 回收、重启持久化、人类以 `user` 发送 |

编写测试的注意点：

- 不要把 `cmd | grep -q` 直接串起来：`grep -q` 提前退出会让 Go 进程收到
  SIGPIPE，配合 `pipefail` 产生偶发 141；先捕获变量再用 `<<<` 匹配。
- 用 `--session sid:...` 构造确定身份；测试 daemon 用临时 HOME 与独立端口。

## 4. 插件包校验

```bash
claude plugin validate integrations/claude-code
claude plugin validate integrations/zcode
claude --plugin-dir "$PWD/integrations/claude-code/plugin" plugin details agentbus
agy plugin validate integrations/antigravity/plugin --strict   # 已安装 agy 时
```

期望 `plugin details` 显示 1 skill、9 hooks（SessionStart / UserPromptSubmit /
PreToolUse / PostToolUse / PostToolUseFailure / PreCompact / Stop / StopFailure /
SessionEnd），且 `Status: ✔ loaded`。

ZCode 没有可脚本化的 CLI，插件清单按 `.zcode-plugin/plugin.json` 规范编写；
本机只能做 JSON/结构校验与人工加载验证。

## 5. 互操作实测（dsh ↔ claude）

脚本：[../test/interop.sh](../../test/interop.sh)。

```bash
./test/interop.sh                                # 预检，不花额度
RUN_INTEROP=1 ./test/interop.sh                  # DSH 接收 + Claude 接收
RUN_INTEROP=1 RUN_INTEROP_BASELINE=1 ./test/interop.sh   # 再加无 primer 基线
```

前置：`go`、`dsh`、`claude`、`python3`、`curl`；Claude 的本地路由要可达
（`ccr start`，默认 `127.0.0.1:3456`）；DSH 模型凭据来自
`DEEPSEEK_API_KEY` 或 `~/.dsh/.credentials.yaml`（脚本只读取、不打印）。

脚本在临时 `AGENTBUS_HOME` 中：

1. 起 daemon + 一个 `interop-sender` 会话；
2. **DSH**：`dsh headless --patch` 加载 `integrations/dsh/plugin`，等它注册
   后发一条 `request`，断言总线日志出现 `dsh-probe→…: dsh-ack-42`
   以及模型输出 `RECEIVED`；
3. **Claude**：写入只含 hooks 的 `--settings`，预注册 session 并预置
   `request`，运行 `claude -p "Say hello …"`，断言契约已注入且出现
   `claude-probe→…: claude-ack-7`；
4. **基线**（可选）：`AGENTBUS_PRIMER=0` 跑同一场景，只记录“回复/忽略”，
   不作为失败条件；
5. 结束停 daemon，保留日志目录并打印路径。

最近一次结果（2026-10-29）：DSH 插件、Claude primed 全部 PASS；无 primer
基线忽略 peer 消息。行为分析见 [adoption.md](adoption.md) §6。

### 长程并发场景（半自动，人工核对）

双 agent 并发任务不确定性高，没有固定断言脚本；按以下步骤复现，结果写入
[adoption.md](adoption.md) §6。

1. 建共享仓库：`TASK.md` 要求 calc + words 两半，且都要改
   `toolkit/__init__.py` 与 `README.md`；
2. 起 daemon；先起 DSH words 半（`DSH_PERMISSION_MODE=danger-full-access`），
   等它注册；再起 Claude calc 半（`--plugin-dir`），prompt **不提 agentbus**；
3. 运行中向两边各发一条 `agentbus send --from user --kind urgent <name>
   "reply 'ack-running' then continue"`；
4. 结束后跑 `python3 -m unittest discover -s tests`，核对 `__init__.py`/README
   内容与 `agentbus log`。

最近结果（2026-10-29）：双方自动 `who`/`announce`；DSH 发 2 条 request、Claude
3 条 reply（含分工协商与两条 urgent ack）；21 tests OK；无文件覆盖。过程中发现
并修复了 Claude Bash 身份、人类回复、flag 误用三类问题（见 adoption.md）。

## 6. ZCode hooks 实测（2026-10-29）

安装：`agentbus setup --agents zcode`（源码检出可用 `./scripts/install.sh --zcode-hooks`）。用 `zcode -p`（桌面 bundle 的
`server-3.16/glm/zcode.cjs`）在 `/tmp/ab-zrepo` 起真实会话：

- SessionStart hook 注册成功，`agentbus who --all` 出现 `zcode` 会话（它当时处于
  空闲；`who` 现在默认只列正在回合中的会话）；
- 会话运行中从 peer 发 `request`，hook 注入后模型执行 `agentbus reply`，
  总线日志为 `zprobe3→zpeer: z-ack-9`（带 replyTo）；
- 身份修复：ZCode 不给 Bash 传 session id，靠 hook 写入的 pid→sid 映射解析
  （见 [protocol.md](protocol.md) 身份表）；
- 中性任务（不提 agentbus）下模型会读取注入的名册并判断同目录 peer 冲突，
  但未主动 `announce`。

注意：裸 `zcode -p` 可能报 `Select a model before sending a message`
（桌面账号 provider 对独立 CLI 不可见），这是 CLI 限制；测试时临时启用
API-key provider 并还原，详见 [integrations/zcode.md](integrations/zcode.md)。

## 7. Kimi hooks 契约验证（2026-10-29）

本机 Kimi 7 天额度用尽（429），无法起真实模型会话；用真实 hook payload 验证：

```bash
printf '%s' '{"hook_event_name":"SessionStart","session_id":"kimi-sim-2",
  "cwd":"/tmp/ab-zrepo","client_type":"kimi_code_cli"}' | agentbus hook
# → 注册为 kimi 会话
printf '%s' '{"hook_event_name":"UserPromptSubmit",...}' | agentbus hook
# → 纯文本 peer 消息（Kimi 拼入上下文）
printf '%s' '{"hook_event_name":"Stop",...}' | agentbus hook
# → 有 urgent 或定向 request 时 exit 2，reason 在 stderr
```

安装见 [integrations/kimi.md](integrations/kimi.md)。额度恢复后用
`kimi -p "..."` 做一次 live smoke test 即可。

## 8. 原生投递验证（2026-11-24）

当前测试在本机 Go 1.24.13、Node 24.22.1、Claude Code 2.1.139、Kimi Code
2.6.2、DSH 0.2.2-rc.5 环境下通过。`test/native-push.mjs` 使用真实 AgentBus
二进制与 daemon，对 mock loopback Harness 端点验证，而非真实模型：Claude 带鉴权
socket frame（含空闲策略且不重复）、Kimi `steer` + 幂等空闲 `prompts` + accepted
回执，以及 Codex 活动 turn 异步 `additionalContext`。`test/dsh-idle-wake.mjs`
还验证活动中 DSH 推送。生成的 10 事件 Kimi 配置通过 `kimi doctor`。这些测试不花
模型额度，验证的是传输与生命周期行为，不宣称真实模型已处理原生消息。

### 原生 Windows 验证（2026-12-17）

相同测试已在原生 Windows 的 Go 1.24.5、Node.js 22.18.0 环境通过：真实命名管道
覆盖往返通信、Claude 鉴权 frame 与断连安全的长轮询。`test/setup.sh`、`test/e2e.sh`、
`test/native-push.mjs`、`test/dsh-idle-wake.mjs`、`test/install-windows.ps1` 和
`scripts/test-npm.sh` 均运行真实 Windows 二进制、安装器与 daemon，不消耗模型额度。

### 原生 macOS 验证（2026-12-21）

单元（`go test -race ./...`）、安装器（`test/setup.sh`）、端到端（`test/e2e.sh`）、
原生传输（`test/native-push.mjs`）、DSH（`test/dsh-idle-wake.sh`）与 npm 打包
（`scripts/test-npm.sh`）测试均在原生 macOS（`darwin/arm64`，Go 1.25.7）全部通过。
原生 Darwin `sysctl`（`kern.proc.pid` / `kern.procargs2`）覆盖进程祖先探测、
macOS `.app` 包与含空格路径，以及基于微秒启动时间的即时 PID 存活检测；`localconn`
自动兼容 macOS 103 字节 `sun_path` 上限（长 `AGENTBUS_HOME` / `$TMPDIR`）；
`pathutil` 统一规范 `/tmp`↔`/private/tmp`、`/var`↔`/private/var` 与
`/etc`↔`/private/etc`。

## 9. 看板显示 0 会话的排查

若 `agentbus who` 有会话但看板/API 为空：

```bash
curl -s http://127.0.0.1:8787/api/state | jq '.sessions|length'
# 找到占用 8787 的进程，核对它的 AGENTBUS_HOME
ss -ltnp | grep 8787                 # Linux（或读 /proc/net/tcp + /proc/<pid>/fd）
lsof -nP -iTCP:8787 -sTCP:LISTEN     # macOS
```

常见原因：早期测试 daemon 仍占用 8787，而 `~/.agentbus` 的 daemon 绑定失败
（日志里是 `web disabled: bind: address already in use`）。停掉占用端口的
测试 daemon，再重启默认 daemon 即可。

## 10. 提交前检查清单

```bash
gofmt -l .
go vet ./...
go test -race ./...
./test/setup.sh
./test/e2e.sh
./scripts/test-npm.sh
powershell -ExecutionPolicy Bypass -File ./test/install-windows.ps1  # 原生 Windows
python3 scripts/check-docs.py
git diff --check
```
