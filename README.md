# Cobo

Cobo 是一个本机运行的个人 Agent。Go 后台（`cobod`）持有会话、模型和任务状态，纯 Go 单二进制客户端（`cobo`）内建自研终端光学引擎 `pkg/tui/` 与无头 CLI（`exec`/`run`/`mcp`/`extensions`）。关闭终端后，只要后台进程还在，任务就能继续运行。

需要 macOS、Go 1.25 或更新版本，以及 Xcode Command Line Tools 提供的 C 编译器（SQLite 驱动需要 CGO）。运行 `cobo` 无需 Node.js（仅运行 `make demo` 脚本时需要 Node.js 22+）。

## 可复现演示

```sh
make demo
```

演示会创建临时 Git 仓库，使用本地模拟模型驱动真实的 Cobo 后台、文件编辑和测试。无须模型 API Key。

1. 保持演示终端运行。在第二个终端粘贴它打印的启动命令，然后在 TUI 输入「修复加法函数并运行测试」。
2. 看到失败测试和重连提示后，关闭 TUI 所在的终端。打开新终端，重新运行同一条命令，按 **Esc**，再选中 `calculator-demo` 会话并按 **Enter**。
3. 在演示终端按 **Enter** 继续。回到 TUI，展开工具记录可查看失败与通过的两次测试，再输入 **`/diff`** 查看修复。
4. 在演示终端按 **Ctrl+C** 结束，临时仓库和演示会话会一起清理。

## 开始使用

```sh
make build
./build/cobod
```

在项目目录打开另一个终端，运行下面的命令即可启动纯 Go 交互 TUI（也可用 `./build/cobo-tui --demo` 离线体验引擎与 6 套光学主题）：

```sh
./build/cobo
```

常用快捷键：`Ctrl+P` 命令面板、`Ctrl+T` 主题实时预览（按 `g` 切换透明玻璃）、`Ctrl+D` 双栏/统一 Git Diff、`Ctrl+B` 折叠右侧工作区栏、`Shift+Tab` 切换执行模式、`Ctrl+X` Leader 和弦（`s` 会话 / `a` 子 Agent / `l` 日志 / `e` 外部 `$EDITOR` / `k` 取消执行）、`?` 帮助与鼠标捕获开关。

首次构建后，也可以在项目目录运行 `make install-cli`，把 `cobo` 加到 `~/.local/bin`。这个目录在 PATH 中时，进入任意仓库后运行 `cobo` 即可打开 TUI。用 `make uninstall-cli` 可以移除这个命令。

没有配置提供商时，聊天界面会显示 **Setup Required**。输入 **`/setup`** 并选择 DeepSeek 或 MiniMax，只需粘贴 API Key，再按 **Enter** 保存。MiniMax 按 Key 的签发站点选择中国站或国际站。默认模型分别是 `deepseek-flash` 和 `MiniMax-M3`。DeepSeek 在历史可以回放思考内容时开启思考并显示过程；MiniMax 使用非思考模式，以便通过同一套会话历史连续调用工具。

用 **`/model`** 可以切换、编辑或添加提供商。连接其他服务时，选择 **自定义提供商** 并填写协议、端点、模型 ID 和所需的 API Key。用 **Ctrl+T** 可以测试文本、流式输出与工具调用。第一个提供商会自动设为默认。如果发送时还没有选定模型，TUI 会提示配置并暂留这条消息，用 **↑** 可以取回。

- **chat-completions** 支持 OpenAI 兼容接口。Base URL 要保留接口前缀，如本机 Ollama 的 `http://127.0.0.1:11434/v1`。选用支持工具调用的模型，本机免认证的端点可留空 API Key。
- **anthropic** 支持 Anthropic Messages。可填写 `https://api.anthropic.com`，或采用同一协议的自定义端点。
- 表单用 **Ctrl+L** 查询模型列表，**Ctrl+N** 逐个选取结果。也可以直接填写模型 ID。会话内用 **Ctrl+O** 切换下一次任务的模型。

第一次成功提交消息时，新对话会保存为会话。输入 **/** 查看当前命令，使用 **↑↓** 选择、**Tab** 补全、**Enter** 执行或 **Esc** 收起菜单。

Agent 正文以 Markdown 流式显示。模型思考时显示一行状态，收到的思考内容可按 **Ctrl+R** 定位，再按 **Enter** 展开。两段正文之间的连续工具调用合成一组，组内的思考按顺序保留。

每个工具组默认占一行，显示正在执行或最近执行的调用，以及完成数和异常状态。点击工具组，或用 **Ctrl+L**、**/logs** 聚焦后按 **Enter** 展开列表。使用 **↑↓** 或鼠标选择单条记录，再展开查看实时 **stdout**、**stderr**、耗时和可取得的退出码。展开工具组后，新的调用会继续加入列表。每条命令每个输出流最多保留 64 KiB，超过时会标记已截断。

点击输入框上方的 **子 Agent** 状态行，或输入 **/agents**，可以查看本会话委派的任务。工具组默认折叠，展开后可以查看调用结果和实时命令输出。可在详情页直接发送消息，运行中的子 Agent 会在当前操作结束后读取，**Ctrl+G** 会跳过这一轮尚未开始的工具调用。给已结束的子 Agent 发消息会保留原记录并开始新一轮。旧版任务可回看已保存的报告。按 **Esc** 返回列表，再按一次回到主会话。

**PgUp/PgDn** 用于翻页，**End** 回到最新消息。**Ctrl+D** 查看 Git diff，**Ctrl+X** 取消任务。退出 TUI 后，再打开并按 **Esc** 选择原会话即可接回记录和后续输出。任务中断后，工具记录会标明没有确认结果的调用。

## 常驻后台

先退出以前台方式运行的后台，再执行：

```sh
make install-agent
```

这会将后台安装为当前 macOS 登录用户的 LaunchAgent。用 `make uninstall-agent` 卸载，SQLite 数据与模型配置会保留。用 `COBO_HOME` 可以为后台和 TUI 指定同一个备用数据目录。默认目录为 `~/Library/Application Support/Cobo`。

重新构建后，等运行中的任务结束，再执行 `launchctl kill SIGTERM gui/$(id -u)/local.cobo.agent`。LaunchAgent 会重新启动 `cobod` 并加载新构建。

服务只监听本机随机端口，连接信息存放在当前用户私有目录。API Key 保存在数据目录的 `credentials.json`，文件权限为 0600。文件工具限制在会话工作区，运行命令与 stdio MCP 服务则具有当前用户的系统权限。请按信任范围选择工作区和 MCP 程序。

### 凭据存储

Provider API Key 存在 `COBO_HOME` 下的 `credentials.json`，写入时使用临时文件加原子替换，文件权限固定为 0600，数据目录本身要求 0700。后台会在进程内缓存已读取的密钥，每次启动最多读取一次。

这意味着任何以当前用户身份运行的程序都能读取这个文件。请依赖 FileVault 做静态加密，并注意备份或同步这个目录，不要把它提交到仓库。

之前版本使用 macOS 钥匙串保存密钥，升级后这些条目不会再被读取。请在 **`/model`** 中编辑提供商，重新粘贴一次 API Key；旧的钥匙串条目可以留在原处或手动删除。

## Skill 与 MCP

- 在工作区的 `.cobo/skills/技能名/SKILL.md` 或数据目录的 `skills/技能名/SKILL.md` 添加 Agent Skills。YAML 元数据至少包括 `name` 和 `description`，并让名称与目录名一致。Agent 先看到索引，按需读取指令和引用文件。
- 首页按 **m** 设置一个 stdio MCP 服务，填写名称、可执行文件和参数 JSON 数组。建议填写可执行文件的绝对路径。将命令字段清空可以禁用服务。MCP 服务在执行任务时连接，工具与本地工具走同一调用链。
- 接近上下文预算时，后台会自动压缩早期对话。完整历史继续显示在会话里，压缩位置会插入一条提示。

## 开发与验证

```sh
make test
```

前端按 `package-lock.json` 安装。后端集成测试以本地模拟 Provider 测试 HTTP/SSE、编码任务、历史恢复和跨协议续聊。真实云模型的验证可以用 TUI 设置页执行。

[CI 工作流](.github/workflows/ci.yml) 在 macOS 上执行 `make build` 和 `make test`，覆盖推送到 `main` 和拉取请求。构建和测试可以在没有模型 API Key 的环境里运行。

分层、开发阶段与首版验收见 [实现计划](IMPLEMENTATION_PLAN.md)，后续演进里程碑见 [路线图](ROADMAP.md)。
