# Cobo

Cobo 是一个本机运行的个人与软件工程 Agent。纯 Go 后台（`cobod`）持有会话、模型、耐久执行与 SQLite（`modernc.org/sqlite`，内置 FTS5）状态；纯 Go 单二进制客户端（`cobo`）内建自研终端光学引擎 `pkg/tui/` 与无头 CLI（`exec` / `run` / `config` / `mcp` / `extensions`）。关闭终端后，只要后台进程还在，任务就能继续运行。

支持 macOS 和 Linux，源码构建需要 **Go 1.26+**。`make build` 使用 **`CGO_ENABLED=0`** 全纯 Go 编译，无需 C 编译器（运行 `make test` 的 `-race` 检测器时需要 CGO；运行 `make demo` 或 JS 扩展时需要 Node.js 22+）。Linux 的受限执行模式需要系统安装 [Bubblewrap](https://github.com/containers/bubblewrap)（`bwrap`）并允许创建非特权用户命名空间。Linux 持久终端通过 `/dev/ptmx` 使用原生 PTY。

## 快速安装（Homebrew）

```sh
brew install xcfyl/tap/cobo
cobo
```

升级与可选常驻后台：

```sh
brew upgrade cobo
brew services start cobo   # 可选：由 Homebrew 托管 cobod 常驻后台
```

## 可复现演示

```sh
make demo
```

演示会创建临时 Git 仓库，使用本地模拟模型驱动真实的 Cobo 后台、文件编辑和测试，无需模型 API Key。

1. 保持演示终端运行。在第二个终端粘贴它打印的启动命令，然后在 TUI 输入「修复加法函数并运行测试」。
2. 看到失败测试和重连提示后，关闭 TUI 所在的终端。打开新终端，重新运行同一条命令，按 **Esc**，再选中 `calculator-demo` 会话并按 **Enter**。
3. 在演示终端按 **Enter** 继续。回到 TUI，展开工具记录可查看失败与通过的两次测试，再输入 **`/diff`** 查看修复。
4. 在演示终端按 **Ctrl+C** 结束，临时仓库和演示会话会一起清理。

## 开始使用

```sh
make build
./build/cobo
```

`cobo` 在找不到或连不上本机 `cobod` 时会自动拉起同目录（或 `PATH` 中）的 `cobod`（可用 `--no-autostart` 或 `config.json` 中 `"autoStartDaemon": false` 关闭）。也可以手动先运行 `./build/cobod`，或用 `./build/cobo-tui --demo` 离线体验引擎与 6 套光学主题。

常用快捷键：`Ctrl+P` 命令面板、`Ctrl+F` 会话内搜索（`/find`）、`Ctrl+O` 快速切换模型、`Ctrl+R` 展开/折叠思考块、`Ctrl+L` 工具输出日志（自动加载 `@spill/` 完整落盘日志）、`Ctrl+T` 主题实时预览（按 `g` 切换透明玻璃）、`Ctrl+D` 双栏/统一 Git Diff、`Ctrl+B` 打开会话概览（上下文 / 费用 / 任务清单 / 改动 / MCP）、`Shift+Tab` 切换执行模式、`↑`/`↓` 翻阅输入历史、`Ctrl+J` 或 `\`+`Enter` 插入换行、`Home`/`End` 跳顶/回底、`Ctrl+X` Leader 和弦（`s` 会话 / `a` 子 Agent / `u` 展开或折叠行内 Todo / `w` 撤回排队消息 / `y` 复制最新回复 / `o` 展开或折叠全部工具 / `e` 外部 `$EDITOR` / `k` 取消执行 / `q` 退出）、`Ctrl+C` 分层保护（有选区复制 → 有弹窗关闭 → 有草稿清空 → 双击退出）、`?` 帮助与鼠标捕获开关。支持长粘贴自动折叠、拖入图片路径自动 `/attach`、多题/多选 `ask_user` 交互卡片与未信任项目配置提示条。

首次构建后，也可以运行 `make install-cli` 将 `cobo` 安装到 `~/.local/bin`（`make uninstall-cli` 卸载）。

### 无头 CLI

```sh
cobo exec --workspace . --auto-approve --trust "修复测试并总结改动"
cobo exec --output-schema ./schema.json --max-budget-usd 0.50 --image ./bug.png --json "分析截图并输出 JSON"
cobo run --session last "继续补充边界测试"
cobo reload --workspace .
cobo trigger add --name watch-ci --schedule '*/10 * * * *' --preflight 'git status -s' --prompt '检查变更：{{output}}'
cobo trigger run <trigger-id>
```

在 `--auto-approve` 无头模式下遇到 `ask_user` 澄清提问时，CLI 不会盲目批准，而是返回非交互提示让 Agent 基于合理假设继续执行并显式说明假设。

内置通用运行时护栏与高级能力（provider 无关）：死循环检测（`doomLoopThreshold`，默认 3）、服务端单次/每日费用硬上限（`maxRunCostUSD` / `maxDailyCostUSD`）、低频内置工具延迟加载（`deferBuiltinTools` + `search_tools`）、按子 Agent 角色覆写推理深度（`roleReasoning`，默认 `explore: "off"`，支持自定义 Agent frontmatter）、按需拉起的纯 Go `lsp` 工具（`diagnostics`/`definition`/`references`）、非破坏性 `contextTransform` 扩展钩子与 `/reload` 热重载、零 token 本地预检的 Trigger/Cron，以及双模式 `/fork [seq] [--worktree]`。

## 统一配置系统（`~/.cobo/`）

全局目录默认为 **`~/.cobo/`**（可通过 `--home` 或环境变量 `$COBO_HOME` 覆盖）。配置采用 **`config.json`**（支持 JSONC `//`、`/* */` 注释与尾逗号），分层优先级从低到高为：

`默认值 < ~/.cobo/config.json < <repo>/.cobo/config.json < <repo>/.cobo/config.local.json < COBO_* 环境变量 < CLI 参数`

使用 `cobo config` 可离线管理配置：

```sh
cobo config path
cobo config list
cobo config get mode
cobo config set reasoningEffort high
cobo config set web.search.provider tavily --global
cobo config validate
cobo config edit
```

- **工作区信任隔离**：未信任仓库的 `.cobo/mcp.json`、`.mcp.json`、`.cobo/extensions/` 以及 `.cobo/config.json` 和 `.cobo/config.local.json` 中的受限字段会被忽略。通过 TUI **`/trust`** 或 CLI **`--trust`** 信任后启用，任一受保护项目文件变更时会重新要求信任。
- **OS 沙箱**：`shell`、持久终端、LSP 和 Trigger 预检使用任务的沙箱策略。macOS 通过 Seatbelt 限制读取，Linux 通过 Bubblewrap 从空文件系统挂载必要路径。`read-only` 和 `workspace-write` 允许读取当前工作区、必要运行时、常用构建缓存及显式授权的路径。`sandbox.extraReadDirs` 给子进程和 `read_file` 授权读取额外目录，支持绝对路径和工作区相对路径。自定义工具链或装在其他目录的 MCP 服务可通过这个配置授权。Cobo 数据目录和常见凭据目录受保护，受管 worktree 只开放当前工作区。
- **扩展与本地 MCP**：全局扩展、受信任项目的扩展及其钩子，以及本地 stdio MCP 进程，都继承当前任务的沙箱。全局扩展只能额外读取自己的安装目录。`workspace-write` 下，示例扩展把笔记和日志写到 `.cobo-data/`。任务之外的 MCP 健康检查和目录查询以只读模式执行本地服务。HTTP MCP 连接由守护进程管理。
- **写入和网络**：`workspace-write` 允许写入工作区、私有 `$TMPDIR`、已有的常用构建缓存和 `sandbox.writablePaths`。工作区中已有的 `.git` 和 `.cobo` 为只读。链接 worktree 中的沙箱命令如需运行 Git，可通过 `sandbox.extraReadDirs` 授权原仓库的 Git 元数据目录。Linux 上 `allowNetwork=false` 为每条命令启用独立网络命名空间，通过一条命令访问另一终端启动的本地服务需要启用 `allowNetwork`。系统沙箱无法启动时，受限命令直接失败。`full-access` 直接执行命令。

## 模型配置与核心能力

- **三协议支持**：`chat-completions`（OpenAI 兼容 / DeepSeek / MiniMax / Ollama）、`responses`（OpenAI Responses）与 `anthropic`（Anthropic Messages）。支持空闲流超时保护、Session Prompt Cache Key、多模态图片工具返回、推理深度（`/think off|low|medium|high|max`）及按模型估算费用与缓存节省。
- **内置工具**：`shell`（完整管道/重定向/子目录 `cwd`/头尾保留截断与 `@spill/<callId>.log` 完整日志溢写）、`read_file`（行范围/`tail`/图片/溢写日志）、`edit_file`（三层精确/空白/缩进唯一匹配与统一 diff）、`apply_patch`（JSON `files[]`、重命名与 Codex 统一补丁格式）、`glob`、`search`（ripgrep + 内置兜底）、`list_files`、持久 PTY 终端、`git_diff`、`web_fetch`（SSRF 防护）、`web_search`（在 `config.json` 配置 `web.search` 后自动启用，支持 `tavily`/`brave`/`exa`/`firecrawl`/`searxng`）、`memory`（跨会话 `MEMORY.md` 索引）、`todo`、`ask_user`、`session_search`（SQLite FTS5 BM25 + 中文子串检索）、`read_skill`、`skill_manage`（默认受 `requireApproval` 保护）、`run_subagent`（并发只读 `explore`/`review`、`isolation="worktree"`、`background=true`、自定义 `.cobo/agents/*.md` 与 `.claude/agents/*.md` 角色）、`send_subagent_message`、`wait_subagent`，以及超过 20 个 MCP 工具时自动启用的 `search_tools` 延迟加载。
- **常用斜杠命令**：`/setup`、`/model`、`/mode`、`/policy`、`/think`、`/compact [保留重点]`、`/init`、`/config`、`/trust`、`/undo`、`/fork`、`/steer`、`/attach`、`/worktree`、`/agents`、`/logs`、`/diff`、`/mcp`、`/extensions`、`/skill:<name> [参数]`、`/theme`、`/info`、`/help`。

## 项目指令、Skill、MCP 与扩展

- **项目指令**：自动发现并预算化注入 `AGENTS.override.md`、`AGENTS.md`、`CLAUDE.md`、`CLAUDE.local.md`（含全局 `~/.cobo/`、`~/.agents/`、`~/.claude/`、`~/.codex/`）、`@relative/path` 导入展开、`rules/*.md` 路径条件规则以及子目录懒加载规则。
- **跨生态 Skill**：同时扫描项目与全局 `.cobo/skills/`、`.agents/skills/`、`.claude/skills/`、`.codex/skills/`（支持 symlink 与 Agent Skills 完整 YAML frontmatter：`allowed-tools`、`disable-model-invocation`、`user-invocable`、`argument-hint`、`context: fork`、`model`）。在 TUI 中可直接输入 `/skill:<名称> [参数]` 展开 `$ARGUMENTS`。
- **MCP 与扩展**：支持全局 `config.json` 与项目 `.cobo/mcp.json` / `.mcp.json`（daemon 级连接池复用与容错降级）；扩展钩子（`beforeToolCall` 默认 fail-closed 并支持 `updatedArgs` 改写、`afterToolCall` 支持 `additionalContext` 注入、`stop` 最多拦截 2 次、`userPromptSubmit`、`sessionStart`）同样在受信任工作区生效，且主 Agent 与 Subagent 共享策略、钩子与 `/undo` 快照。
- **撤销快照**：Git 工作区默认启用独立的增量快照。`/undo` 按检查点之间的文件差异回滚。非 Git 工作区的 `/undo` 面板会显示快照不可用。项目可用 `cobo config set --scope local snapshot false` 关闭自动快照。

## 常驻后台与凭据存储

```sh
make install-agent    # 安装为当前 macOS 用户的 LaunchAgent（默认数据目录 ~/.cobo）
make uninstall-agent  # 卸载 LaunchAgent（保留数据与配置）
```

重新构建后，等待运行中的任务结束，再执行 `launchctl kill SIGTERM gui/$(id -u)/local.cobo.agent` 以加载新版本。Provider API Key 存储在 `~/.cobo/credentials.json`（原子写入，权限 `0600`，目录权限 `0700`）。

## 开发与验证

```sh
make build         # CGO_ENABLED=0 编译 cobod / cobo / cobo-eval / cobo-tui
make test          # go test -race ./...
make eval-offline  # 8 项离线可靠性评测
make eval-bench    # 24 项基准编码与压缩评测
make proto-check   # 校验 protocol/openapi.json 与 Go 协议定义一致
```

[CI 工作流](.github/workflows/ci.yml) 在 macOS 和 Linux 上执行 `make build` 和 `make test`。Linux 作业要求 Bubblewrap 和原生 PTY 测试通过。所有测试均使用本地模拟 Provider，无需真实 API Key。分层与演进记录见 [实现计划](IMPLEMENTATION_PLAN.md) 与 [路线图](ROADMAP.md)。
