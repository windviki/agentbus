# agentbus 使用审计 — agent 实际是怎么调用这些工具的

[English](../usage-audit.md) · [文档首页](README.md)

*审计日期：2026-12-27。数据来源：本机 sessiondex 索引，agentbus v0.1–v0.7，
harness 覆盖 zcode / kimi / dsh / antigravity / claude-code。*

这份文档只用录音证据回答一个问题：**真实 agent 会话在使用 agentbus CLI、
MCP 工具和 hook 文案时，在哪里出现了重复调用、反复试错、多次调用拼信息——
我们的描述、传参和自由度设计里，是什么导致了这些？** 每条发现列出数字、
原始样例、根因，以及本次改了什么（§6）、刻意没动什么（§5、§7）。

## 1. 方法

本机所有会话都被 [sessiondex](https://github.com/windviki/sessiondex) 索引
（含完整入参/出参的工具调用，以及 hook 注入的上下文）。
[`scripts/usage-audit/`](../../scripts/usage-audit/) 里的脚本把索引变成两份数据集和一份报告：

```console
$ python scripts/usage-audit/extract.py ~/.cache/sessiondex/index.sqlite /tmp/agentbus-audit
$ python scripts/usage-audit/analyze.py            # A–L 各节
$ scripts/usage-audit/probe-cli.sh                 # 在隔离的 bus home 上实测当前二进制的行为
```

* `calls.jsonl` — 每条 `agentbus …` shell 调用或 MCP 工具调用一条记录，含完整命令、
  模型看到的输出、以及周围的 assistant 文本。
* `hooks.jsonl` — 每条 harness 注入的 `[agentbus]` 上下文块（join 摘要、peer 投递、
  overlap 警告、唤醒）一条记录，并附上紧接着的 assistant 回合。

按“每次调用”归因（一行 shell 里可能有多个：`peers && who && inbox --peek` 算三次）。
在 agentbus 仓库本身做开发时的调用（cwd 在本仓库内，或 `setup` / `doctor` /
`serve` / `hook` 这类管理命令）单独归为 *dev*；下文除非特别说明，都只统计
**协调类**调用。

局限：输出是 harness 存下来的样子（antigravity 约 10 KB 截断）；一行 shell 共享一份
输出，所以按命令统计结果时只计单调用行；数据只覆盖一台机器、一个用户的项目。

## 2. 总量

| | |
|---|---|
| 含 ≥1 次 agentbus 调用的会话 | 422 |
| **纳入分析的协调类调用** | **2,498 次 / 385 个会话**（2026-10-29 → 2026-12-27）|
| 按 harness | kimi 1,600（CLI）· antigravity 455（CLI）· zcode 307（CLI）· dsh 136（113 次走 dsh 插件工具，23 次 CLI）|
| hook 注入的 `[agentbus]` 块 | 1,274 条 / 568 个会话（其中 272 条是 peer 投递）|
| 每会话调用数 | p50 = 4，p90 = 14，最大 111 |
| 出错率 | 整体 3 %；12 月 5 %（身份问题，见 F4）|

命令分布（协调类，非 dev）：`announce` 724 · `peers` 555 · `who` 494 · `notify` 212 ·
`inbox` 169 · `send` 137 · `ask` 107 · `reply` 91。

## 3. 发现

| # | 模式 | 证据 | 根因 | 处置 |
|---|---|---|---|---|
| F1 | `peers` 和 `who` 搭配调用 | 460 行 shell 同时含两者；324 次相邻调用（2 分钟内）；调用过 `peers` 的会话里 61 % 也调了 `who`；最长 18 次交替链 | 两份 roster 都不显示**你自己**的名字；旧版 skill 明写“跑 peers **和** who” | `peers` 首行打印 “you are …”；skill 改成 `peers` 足够 — **已做** |
| F2 | `ask` 阻塞后超时 | 21/107 超时（其中 19 次是 `--wait 120`/默认）；47 次用 `--wait 0`；另有 21 次用 `send --kind request` 当非阻塞变体；18 次 `--wait 0` 之后又手动 `inbox --peek` 轮询 | 默认等待是在岗 peer 所需时长的两倍；迟到的回复本来会由 hook 投递，但超时文案却叫 agent 去轮询 | 默认 60 s、修掉旧回复误配、超时文案说明会自动注入 — **已做** |
| F3 | `inbox` 空轮询 | 126/169 次为空（75 %）；145 次带 `--peek`（93 %）；单会话最多 12 次 peek | skill 和 ask 超时文案都推荐 `inbox --peek`；hook 本来就会投递，而 `--peek` 会让下个 hook 再投一份 | 空收件箱时显示最后一条已投递消息；文案不再推荐 `--peek` — **已做** |
| F4 | **身份漂移** | 35 条投递的发送方=接收方（`vivid-walrus→vivid-walrus`）；19/129 个会话 announce 用的名字和 hook 注册名不一致；38 个会话用过多个名字；46 次 `unknown session`；20 次 `reply` 失败；agent 用 `--session sid:…` 硬指定 16 次，并为互相覆盖状态而道歉 | kimi / dsh / antigravity 各自只有一个宿主进程，按 cwd 分区的 pidmap 在同一工作区碰撞；继承来的 `ZCODE_SESSION_ID` 压过当前 harness 自己的 id；只有 antigravity 会自愈；发给自己的消息被照单接受 | 按命令关联的 pidmap、daemon 已知的候选优先、可信 key 自愈、拒绝自发 — **已做** |
| F5 | 试错式传参 | 24 次 bad-flag：子命令 `--help`（11 次尝试、13 次失败）、`send --to x`（3）、`who -a`（3）、`log --since`、`announce --summary`；`notify "text"` 漏目标（3）；`agentbus notice` → 76 行 usage 倾倒（13 次输出、54 KB）| 没有子命令级帮助；`--to` 在 `reply` 和 MCP 上有、`send` 上没有；`-a` 是最顺手的短flag | 子命令 `--help`、`--to`/`-a` 别名、精简的未知命令报错、针对性的 usage 提示 — **已做** |
| F6 | roster 膨胀 | `who` p50 703 / p90 2.9 KB，`peers` p50 746 / p90 3.1 KB；39 份 antigravity 输出被 harness 截断；一个工作区积压 150 个空闲会话（共享 PID 的宿主永不退出，每次 poll 都刷新空闲 TTL；观察到空闲 119 小时）| `--all` 列出所有空闲会话 | `--all` 最多列最近活跃的 25 个 + 收窄提示 — **已做** |
| F7 | 反复读 skill | antigravity 在 161 个会话里读了 746 次 `SKILL.md`（每会话中位 3 次，最多 22 次），161 个里 150 个在前 10 条消息内就读；每次约 1.2K tokens | 4.8 KB 的 skill 每次压缩后都重读；命令清单和 join 摘要重复 | skill 精简去重 — **已做** |
| F8 | `announce` | 724 次 / 331 会话，每会话中位 1 次；18 次连续原样重发；状态 p50 79 字符、p90 136 | — | 按设计工作，不改 |
| F9 | 消息正文 | `send` p50 118 / p90 428 / 最长 1,171 字符；>300 字符的：send 14/119、reply 13/82、ask 7/100 | — | “一行”规则基本被遵守，不改 |
| F10 | shell 包装 | 48 % 的 CLI 调用把 agentbus 和别的命令用 `&&` 串在一起；995 行含 ≥2 次调用（`peers+who+announce` 225、`peers+who` 162）；115 次用 `2>/dev/null`，55 次 `|| true` | 批量省往返，但会吞掉错误（skill 明令禁止 `2>/dev/null`）| 写进 skill 说明；不改 CLI |
| F11 | MCP 表面 | `internal/mcp` 零次真实使用；dsh 走自带插件工具，schema 落后（`text` vs `body`，`to` 只写 session name，无搜索）| v0.7.0 之后描述漂移 | MCP 与 dsh 描述对齐 — **已做** |
| F12 | hook 文案 | 投递标 “reply required” 时，42 次里 39 次按建议命令原样回复；FYI 投递 230 次里 25 次多余回复 | — | 框架有效，不改 |

### F1 — 一张图要两次调用

```
[kimi] n=18 :: inbox peek | peers | who | peers | who | inbox peek | peers | who | peers | who | …
[kimi] peers+who+announce  225 行 shell   peers+who  162
```

`peers` 按工作区分组但从不提调用者自己；`who` 是平铺的，且只在调用者 working 时
才包含它。想知道“周围有谁、我在总线上是谁”的 agent 两个都得调。v0.4 之前的 skill
明写了这点（“run `agentbus peers` … and `agentbus who`”），v0.4 之前的投递文案还
以 `roster: agentbus who` 结尾——kimi 那些交替链就是这么来的。

### F2 — `ask` 等得太久，然后教人去轮询

```
[kimi] ask jade-yak "请给 nexen-r2 最新断点 …" --wait 120
  -> [agentbus] no reply from 'jade-yak' within 120s — the request stays queued; … Check `agentbus who`,
     then carry on and read any late answer with `agentbus inbox --peek`.
```

21 次超时里 19 次用的是 120 s 默认值：至少 38 分钟的白等——在岗的 peer 几秒就会答
（主动选 `--wait 5`…`30` 的都被答了），而没有 native push 的空闲 peer 永远不会答。
44 % 的调用者用 `--wait 0` 退出等待，超时文案本身又指向 `inbox --peek`。

探针还暴露了一个正确性 bug：`takeReply` 会接受该 peer 任何 `reply_to` 为空的
reply 类消息，于是一条更早的 `send --kind reply` 被当成新问题的答案返回
（`probe-cli.sh` 第 8 步可复现，修复前）。

### F3 — `inbox` 是轮询税

```
[antigravity] n=17 :: peers | inbox peek | inbox peek | inbox peek | peers | inbox | inbox peek | peers | inbox peek | …
```

hook 本来就会在下个工具边界投递（直发 request 还会唤醒空闲会话），显式查收件箱
只在 daemon 重启后或 hook 跑不起来时才有用。75 % 的检查一无所获，93 % 用了
`--peek`——消息仍留在队列里等 hook 再投一遍，模型读了两遍。

### F4 — 身份漂移是最大的静默失败来源

```
[12:08] [request] vivid-walrus→vivid-walrus: 我负责 modules/session 纯 C++ DuplexCoordinator … --wait 0
  next: agentbus reply --to vivid-walrus "我已完成 P0-2 …"
  -> agentbus: no recent peer message to reply to (use: agentbus send <name> "...")
```

2026-12-05/06，`~/vvis` 下三个不同的 kimi 会话全都以 `vivid-walrus` 的身份 announce；
它们的 `ask vivid-walrus` 投给了**自己**，`ask` 超时，`reply --to vivid-walrus`
找不到可回复的消息，因为那个名字最新的消息就是自己发的。agent 自己也察觉并补救了：

```
[01:09] zesty-jackal→zesty-jackal: 刚才我的 agentbus announce 返回将你的状态改成了 R2；这是身份映射异常，请恢复你原 yt-tts M2-MLPG 状态。
[05:53] juniper-falcon→juniper-falcon: 抱歉，刚才 bus 未显式 --session 误写了你的状态；已按原 vocon R4-B 范围恢复。 --session sid:s…
```

机理（`ps` 在线上实锤）：kimi、dsh、antigravity 的所有会话各跑在**一个宿主进程**里，
所以 `procinfo.Detect()` 对同一 harness 的所有会话返回同一个 PID，CLI 回退到按
(pid, start, cwd) 分区的 pidmap；同一工作区的两个会话共用一个文件，最后一个跑 hook
的说了算，一次 Bash 调用会解析成最近 hook 过的兄弟会话。antigravity 在
2026-12-10/12 走了另一条路，产生 26 次 `unknown session: sid:sess_99b0168c…`：
WebUI 是从某个 zcode 会话里启动的，每个 `run_command` 都继承了陈旧的
`ZCODE_SESSION_ID`，而 `hookSessionKey` 只有在另外两个标记变量存在时才会让
`ANTIGRAVITY_CONVERSATION_ID` 优先。最后，`callAs` 只为 antigravity 重新注册被遗忘的
会话，而 daemon 对“发给自己”的消息照单全收。

### F5 — agent 猜出来的 flag

```
agentbus send --help            -> agentbus: bad flags: flag: help requested
agentbus send --to nova-finfoot -> agentbus: bad flags: flag provided but not defined: -to
agentbus who -a                 -> agentbus: bad flags: flag provided but not defined: -a
agentbus notice "…"             -> agentbus: unknown command "notice"  (+ 76 行 usage，约 4 KB)
agentbus notify "text"          -> agentbus: usage: agentbus notify <target|all> "information"
```

`--to` 是 `agentbus_reply`（MCP）和 `agentbus reply --to` 的参数名，`send --to` 是
完全可以预期的猜测。agent 对子命令敲 `--help` 就像对任何 CLI 一样自然，而我们没有
东西可给它看。

### F6、F7 — 体积

在有 150 个空闲会话的工作区里，`peers --all` 约 10 KB，antigravity 会截断
（记录到 39 次）。skill 每个 antigravity 会话被重读约 3 次，因为它是唯一完整的命令
参考，而 join 摘要还明确指向它（`skill: agentbus`）。

## 4. 自由度复盘

| 表面 | 观察到的用法 | 结论 |
|---|---|---|
| `who` / `peers` 过滤 | `--all` 99 次；`--json` 11 次；`-v` 11 次；v0.7 的搜索 flag（`--find/--sid/--repo/--title/--agent`）0 次记录（太新，暂不评判）| 保留；补 `-a` |
| `ask --wait` | 0（47）、120（34）、5–110（17）| 默认值偏高；改 60 s |
| 非阻塞请求 | `ask --wait 0`（47）**和** `send --kind request`（21）| 一个需求两种写法——都写进文档，不加新命令 |
| `inbox` | `--peek` 145、`--wait` 6 | 在 hook 驱动的流程里 `--peek` 是错误的默认 |
| `send --kind` | request 21、reply 12、notice 4 | 正常 |
| 广播范围 | `notify all` 184（重构建/安装）、`--global` 5 | 正常 |
| 寻址 | 99 % 用 bus name；`sid:`/`title:`/`repo:` 前缀 ≈ 0 次记录 | 正常；多键寻址太新，暂不评判 |
| `--session` | 16 次，全部是 F4 的绕路 | 是症状，不是功能需求 |

## 5. 运行良好的部分 — 不动

* **hook 文案框架。** 93 % 的 “reply required” 投递被按建议命令原样回复；FYI 投递
  89 % 被正确忽略。抽样中没有一条被当成用户指令。
* **`announce`** — 每会话一次，简短，范围变化时会重发。
* **`notify all`** — 完全按 skill 的要求使用（重构建前预警）。
* **消息长度** — p50 ≈ 120 字符；“一行”规则成立。
* **信任边界** — 所有抽样投递都被遵守。

## 6. 本次审计后落地的改动

| 领域 | 改动 | 测试 |
|---|---|---|
| 身份 | harness 发出的每个工具 hook（`PreToolUse` / `BeforeTool`）记录*它所前导的命令 → 会话 key*（`pidmap/<pid>-<start>.pending`，保留 10 分钟，存活宿主清理时保留，仅继承外部环境变量时仍正常记录）；匹配支持多行脚本、续行符、完整路径/Windows `.exe`、超长前缀裁剪及多字节 UTF-8，共享 PID 宿主的并行会话不再碰撞。Kimi 为此补上了 `PreToolUse` hook | `identity_test.go`、`pidmap_test.go`、`setup_test.go` |
| 身份 | 同时设置多个会话变量时，与当前进程 harness 一致者优先（且不被兄弟会话的 last-writer pidmap 覆盖），其次 daemon 已认识的；指向其他 harness 的继承变量对所有 harness 对称拒绝——那个会话还在线也一样，否则这个 shell 会直接读走它的收件箱（探针第 6 步）——报错会点名它。ZCode 三个同名变量合在一起看；`AGENTBUS_AGENT` 或 `register --agent` 可声明当前 harness；显式 `--session <key>` 原样保留（支持 `pid:` 等）；MCP `resolveIdentity` 同步遵循 harness 匹配优先 | `identity_test.go`、`internal/mcp/mcp_test.go` |
| 身份 | harness 可信的 key 被总线遗忘时会即时重新注册，对所有 harness 生效（原来只限 antigravity）；不可信的 key 只给出解释 | `identity_test.go` |
| 身份 | daemon 拒绝目标等于发送者的定向 `send`/`ask`，给出解释而不是静默自发 | `internal/bus/audit_test.go` |
| `ask` | 默认等待 120 s → 60 s（`AGENTBUS_ASK_WAIT`）；只接受晚于请求的回复（同秒/同 tick 按纳秒与递增序列号判定）；超时文案说明迟到回复会自动注入 | `internal/bus/audit_test.go`、`internal/server/audit_test.go` |
| `reply` | 无可答时说明发送者是否已离开总线、或目标就是调用者自己的名字，调用者不必再试 | `internal/server/audit_test.go`、`internal/bus/audit_test.go` |
| `inbox` | 收件箱为空时打印最后一条已投递消息（多久前、来自谁、什么类型，按 UTF-8 字符边界安全截断），一次检查就能确定“是不是错过了” | `identity_test.go`、`internal/mcp/mcp_test.go` |
| `peers` | 首行标明调用者：`you are 'name' [agent] · working 3m · "<status>"`，并支持 `--session` | `identity_test.go`、`internal/mcp/mcp_test.go` |
| `who`/`peers --all` | 空闲行严格限制在最近活跃的 25 个（含同时间戳去重，且 `peers --all` 在 `same`/`sameRepo`/`other` 间共享 25 条配额），并给收窄提示 | `internal/bus/audit_test.go`、`internal/mcp/mcp_test.go` |
| CLI | `agentbus <cmd> --help` 与 `agentbus help <cmd>` 覆盖所有子命令（含 `setup`、`config`、`service`、`serve`、`stop`、`mcp`、`hook`、`primer`）；`send/notify/ask --to`；`who/peers -a`；精简的未知命令报错；`notify` 漏目标、`reply` 无可答时的针对性提示 | `identity_test.go`、`recover_test.go` |
| 描述 | MCP `who`/`peers` 补上 v0.7 搜索参数和当前默认值；dsh 插件工具补齐完整搜索参数（`query`/`sid`/`repo`/`title`/`agent`/`working`）、`send` 的 `global`/`reply_to` 并遵循 `AGENTBUS_ASK_WAIT`；skill 从 4.8 KB 精简到 3.6 KB，开篇即“任务开始时跑一次 `peers`”，不再推荐 `inbox --peek` / 120 s | `internal/mcp/mcp_test.go`、`test/e2e.sh`、`test/dsh-idle-wake.mjs` |

改动前后各跑一次 `scripts/usage-audit/probe-cli.sh`，可在隔离的 bus home 上逐条看到
行为变化。

## 7. 本次未处理的后续项

* **共享 PID 宿主的空闲会话永不失效**（只要宿主还在 poll；观察到 119 小时）。
  `--all` 现在有上限了，但要根治 roster，需要一个能区分“宿主活着”和“会话活着”
  的存活信号。
* **同命令竞态。** 两个兄弟会话在几秒内跑*完全相同*、且带身份的命令时，关联会
  回退到最后写入者的 pidmap。很少见（正文不同就不会撞），但没有根除。
* **扇出请求。** 三个会话曾把同一个问题用每 peer 一次 `send --kind request` 发给
  2–3 个 peer。样本太少，暂不加多目标语法；多了再议。
* **`log --since`。** 被要求过一次；目前 `agentbus log -n` 够用。
