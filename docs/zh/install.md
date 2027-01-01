# 安装

`agentbus` 以单个静态 Go 二进制加一步 setup 分发。关键在 setup 这一步：它检测本机
安装了哪些 AI 编码 CLI，让你选择要接入哪些，然后写入各自的 hooks、原生插件或
skill。

三个受支持的入口，结果相同：

| 入口 | 命令 | 适合 |
|---|---|---|
| npm | `npm install -g @aixyzstudio/agentbus-cli`，然后 `agentbus setup` | 大多数用户；无需 Go 工具链 |
| 源码 | `git clone`，然后 `./scripts/install.sh` | 开发、离线机器、预发布测试 |
| Go | `go install github.com/windviki/agentbus@latest`，然后 `agentbus setup` | 只需要二进制的 Go 用户 |

> npm 包名是 **`@aixyzstudio/agentbus-cli`**。裸的 `agentbus` 名字属于一个
> 无关项目，所以 `npm install -g agentbus` 会装错包。二进制在任何情况下都叫 `agentbus`。

## 环境要求

- **操作系统**：Linux、macOS（Darwin `sysctl`）与原生 Windows（Win32），三者均
  支持原生进程祖先探测与 PID + 启动时间存活检测。三平台均提供 x64/arm64 预构建包。
- **Node.js 18+** 用于 npm 包；CLI 本身是 Go 二进制。
- **Go 1.22+** 仅在从源码构建时需要。原生 Windows 源码安装器支持 Windows
  PowerShell 5.1 与 PowerShell 7+。
- 无需数据库，也无需配置服务。daemon 首次使用时启动，在 Linux/macOS 监听
  `~/.agentbus` 下的私有 unix socket（当自定义 `AGENTBUS_HOME` 超过系统
  `sun_path` 上限时，例如 macOS 的 103 字节，会自动回退到 `/tmp` 下的私有短目录），
  在 Windows 使用每用户命名管道。

## npm

```bash
npm install -g @aixyzstudio/agentbus-cli
agentbus setup
```

`agentbus setup` 打印检测到的结果，询问要给哪些 agent 接线，然后应用改动。在你
回答之前不会写入任何内容。

npm 包刻意**不**在 `postinstall` 里自动跑 setup：postinstall 里的交互会破坏
CI、可能早于 npm bin 链接就绪，而且很多包管理器会隐藏它的输出。显式执行一次
`agentbus setup` 就是那个"一键"步骤；`npm install -g` 之后二进制已经装好，
setup 只负责接线其他 agent。

更新与移除：

```bash
npm install -g @aixyzstudio/agentbus-cli@latest
agentbus setup --yes               # refresh hooks after an upgrade
agentbus setup --uninstall         # remove the wiring (state is kept)
npm uninstall -g @aixyzstudio/agentbus-cli
```

## 从源码安装

Linux/macOS（或 Windows 上的 Git Bash）：

```bash
git clone https://github.com/windviki/agentbus.git
cd agentbus
./scripts/install.sh               # build to ~/.local/bin, then run setup
```

原生 Windows PowerShell：

```powershell
git clone https://github.com/windviki/agentbus.git
cd agentbus
powershell -ExecutionPolicy Bypass -File .\scripts\install.ps1
# 非交互：
powershell -ExecutionPolicy Bypass -File .\scripts\install.ps1 -Yes
```

PowerShell 安装器在 `%LOCALAPPDATA%\Programs\agentbus\bin` 下构建 `agentbus.exe`，
加入持久用户 `PATH`，并把 `-Agents`、`-Yes`、`-DryRun`、`-Uninstall`、`-NoSkill`、
`-NoAutostart` 和 `-Json` 传给 setup；`-NoPath` 不修改用户 `PATH`。安装后请新开终端并重启
agent，让它们继承更新后的环境。

Bash 脚本接受同样的 setup 参数，另加几个便捷别名：

```bash
./scripts/install.sh --yes
./scripts/install.sh --agents claude,zcode
./scripts/install.sh --hooks            # = --agents all
./scripts/install.sh --claude-hooks     # = --agents claude
./scripts/install.sh --zcode-hooks      # = --agents zcode
./scripts/install.sh --kimi-hooks       # = --agents kimi
./scripts/install.sh --dsh-plugin       # = --agents dsh
./scripts/install.sh --codex-hooks      # = --agents codex
./scripts/install.sh --agy-plugin       # = --agents antigravity
./scripts/install.sh --dry-run
./scripts/install.sh --uninstall
./scripts/install.sh --plugin           # repo plugin bundles only
```

设置 `AGENTBUS_BIN_DIR` 可以安装到 `~/.local/bin` 之外的位置：

```bash
AGENTBUS_BIN_DIR="$HOME/bin" ./scripts/install.sh
```

## `agentbus setup` 做了什么

1. **检测** Claude Code、ZCode、Kimi Code、DSH、Codex、Antigravity 以及通用 skill 支持：检查配置目录
   与 `PATH`。
2. **询问**要给哪些检测到的 agent 接线（或接受 `--yes` / `--agents`）。
3. **安装 skill** 到 `~/.agents/skills/agentbus/SKILL.md`（Claude Code、ZCode 与
   DSH 共用），以及已存在的各 agent 专属 skill 目录。
4. 为选中的 agent **接线 hooks 或原生插件**。
5. **注册各平台用户级自启动服务**（除非 `config.toml` 中设置 `service.autostart = false` 或传入 `--no-autostart`）：Linux 为 systemd `--user`、macOS 为 LaunchAgent、Windows 为 `HKCU\...\Run`。
6. 把它碰过的每个文件**备份**一次，命名为 `<file>.agentbus-bak`。

它是幂等的：再跑一次只替换 agentbus 自己写入的条目，其他内容（别的 hooks、env
块、Kimi 文件里的注释）原样保留。这也意味着升级之后可以安全重跑。

### 参数

| 参数 | 作用 |
|---|---|
| *（无）* | 交互式选择；默认选中所有检测到的 agent |
| `--yes`、`-y` | 非交互，为所有检测到的 agent 接线 |
| `--agents <list>` | 逗号列表：`claude,zcode,kimi,dsh,codex,antigravity`，或 `all` / `none` |
| `--dry-run` | 打印计划；不写入任何内容（可与 `--uninstall` 组合预览移除） |
| `--uninstall` | 移除 agentbus 的 hooks、配置块、插件与 skill |
| `--no-skill` | 跳过 skill 安装 |
| `--no-autostart` | 跳过注册平台自启动服务 |
| `--json` | 机器可读报告（隐含 `--yes`） |

### 各 agent 的接线

| Agent | 文件 | 说明 |
|---|---|---|
| Claude Code | `$CLAUDE_CONFIG_DIR/settings.json`（默认 `~/.claude/settings.json`） | 原生 inbox + SessionStart、prompt、Pre/PostToolUse(+Failure)、PreCompact、Stop(Failure)、SessionEnd |
| ZCode | `~/.zcode/cli/config.json` | 6 个生命周期事件；设置 `hooks.enabled: true`；无 SessionEnd |
| Kimi Code | `$KIMI_CODE_HOME/config.toml`、`$KIMI_CODE_HOME/AGENTS.md`、skill（默认 `~/.kimi-code`） | Server API + 10 个生命周期事件（含 `PreToolUse` 命令关联）；托管 TOML 与指令块 |
| DSH | `~/.agentbus/integrations/dsh-plugin`、DSH web profile | 原生插件 + 长轮询 watcher；可用时用 `dsh plugin --profile web add` 注册 |
| Codex | `$CODEX_HOME/hooks.json` | 生命周期 hooks + 活动 turn 异步 watcher；需在 `/hooks` 审核信任 |
| Antigravity | `~/.gemini/config/plugins/agentbus/` | 原生插件（`plugin.json`、`hooks.json`、skill）；兼容 `agy plugin list` |
| 其他任意 CLI | skill / MCP | `agentbus mcp` 或加载 skill；见 [integrations/generic.md](integrations/generic.md) |

每个 agent 的手动路径仍保留在集成指南中（[Claude Code](integrations/claude-code.md)、
[ZCode](integrations/zcode.md)、[Kimi](integrations/kimi.md)、
[DSH](integrations/dsh.md)、[Codex](integrations/codex.md)、
[Antigravity](integrations/antigravity.md)）。

## 验证

```bash
agentbus doctor
```

健康的安装会报告二进制、总线 home、可达的 daemon、web 看板（除非禁用）、已接线的
agent、skill 以及 PATH 解析结果。hooks 按名字调用 `agentbus`，所以二进制目录必须
在启动 agent 的那些进程的 `PATH` 上。

最快的端到端检查是用两个终端：

```bash
# terminal 1
agentbus register --name alice --agent claude
agentbus inbox --wait 30

# terminal 2
agentbus who
agentbus send alice "hello from bob"
```

在真实会话中，setup 之后请新开一个 agent 会话；已经在跑的会话不会重新加载它们的
hook 配置。

## 卸载

```bash
agentbus setup --uninstall
```

这会移除 agentbus 自己写入的 hooks、Kimi TOML 块、`AGENTS.md` 契约、解出的 DSH
插件、Antigravity 插件以及各份 skill 拷贝（使用 `--uninstall --agents <name>` 仅
卸载单个 agent 时，只删除该 agent 的接线与私有 skill，若仍有其他已配置的 agent
则保留共享的 `~/.agents/skills/agentbus`）。它**不会**删除 `~/.agentbus`（消息历史与配置）、二进制，
也不会删除你 agent 配置文件里任何不是 agentbus 写入的内容。想要一台干净的机器，
请另行删除这些：

```bash
rm -rf ~/.agentbus
npm uninstall -g @aixyzstudio/agentbus-cli     # or: rm ~/.local/bin/agentbus
```

被修改过的文件会备份为 `*.agentbus-bak`；用
`cp <file>.agentbus-bak <file>` 恢复。

## 排障

| 症状 | 修复 |
|---|---|
| `npm i -g` 之后 `agentbus: command not found` | npm 全局 prefix 不在 `PATH` 上；运行 `npm prefix -g`，把 `<prefix>/bin`（Windows 为 `<prefix>`）加入环境，然后新开一个 shell |
| hooks 从不投递消息 | `agentbus doctor`；二进制必须在 agent 进程的 `PATH` 上，而不只是你的交互 shell。Windows 源码安装后需新开终端并重启 agent |
| Windows 的 doctor 找不到 daemon | 检查 `%USERPROFILE%\.agentbus\daemon.log`；用启动时的同一个 `AGENTBUS_HOME` 停掉陈旧测试 daemon。原生传输是命名管道，Windows 上不会有 `bus.sock` |
| 某个 CLI 未被检测到 | 先运行它一次以创建其配置目录，或强制指定：`agentbus setup --agents claude` |
| 看板端口 8787 被占用 | `AGENTBUS_WEB_PORT=8788 agentbus status`（daemon 在启动时读取环境变量；先执行 `agentbus stop`） |
| 消息收到两次 | 插件与 hooks 同时生效；二选一——`agentbus setup` 用 hooks，插件包是另一种方案 |
| `dsh plugin add` 失败 | 插件已经解出；手动运行打印出的 `dsh plugin --profile web add <path>`，或按 [integrations/dsh.md](integrations/dsh.md) 添加 loader 行 |
| macOS GUI 应用内 hook 找不到 `agentbus` | 从 Finder/Dock 启动的 macOS 应用未必继承 `~/.zshrc` 的 `PATH`；将 `agentbus` 放到应用可见的目录（如 Homebrew bin 目录），或在应用内置终端运行 `agentbus doctor` 检查 |
| 崩溃后无 PID 会话残留 | 关联了宿主 PID 的会话在 Linux、macOS 与 Windows 都会立即回收；无 PID 会话按 TTL 过期，或执行 `agentbus prune` / `agentbus leave` |

各 agent 的更多排障见 [集成指南](integrations/)。
