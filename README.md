# Cobo

Cobo 是一个本机运行的个人 Agent。Go 后台持有会话、模型和任务状态，TypeScript TUI 用本机 API 显示进度。关闭终端后，只要后台进程还在，任务就能继续运行。

## 开始使用

需要 macOS、Go 1.25 或更新版本、Node.js 22 或更新版本，以及 Xcode Command Line Tools 提供的 C 编译器。SQLite 驱动和 Keychain 适配器需要 CGO。

```sh
make build
./build/cobod
```

在项目目录打开另一个终端，运行下面的命令启动 TUI。打开后可以直接输入。新对话默认使用启动 TUI 的目录。要选择其他工作区，按 **Esc → n**。

```sh
node ui/tui/dist/index.js
```

首次构建后，也可以在项目目录运行 `make install-cli`，把 `cobo` 加到 `~/.local/bin`。这个目录在 PATH 中时，进入任意仓库后运行 `cobo` 即可打开 TUI。用 `make uninstall-cli` 可以移除这个命令。

没有配置提供商时，聊天界面会显示 **Setup Required**。输入 **`/setup`** 并选择 DeepSeek 或 MiniMax，只需粘贴 API Key，再按 **Enter** 保存。MiniMax 按 Key 的签发站点选择中国站或国际站。默认模型分别是 `deepseek-flash` 和 `MiniMax-M3`。这两个预设使用它们支持的非思考模式，以便通过同一套会话历史连续调用工具。

用 **`/model`** 可以切换、编辑或添加提供商。连接其他服务时，选择 **自定义提供商** 并填写协议、端点、模型 ID 和所需的 API Key。用 **Ctrl+T** 可以测试文本、流式输出与工具调用。第一个提供商会自动设为默认。如果发送时还没有选定模型，TUI 会提示配置并暂留这条消息，用 **↑** 可以取回。

- **chat-completions** 支持 OpenAI 兼容接口。Base URL 要保留接口前缀，如本机 Ollama 的 `http://127.0.0.1:11434/v1`。选用支持工具调用的模型，本机免认证的端点可留空 API Key。
- **anthropic** 支持 Anthropic Messages。可填写 `https://api.anthropic.com`，或采用同一协议的自定义端点。
- 表单用 **Ctrl+L** 查询模型列表，**Ctrl+N** 逐个选取结果。也可以直接填写模型 ID。会话内用 **Ctrl+O** 切换下一次任务的模型。

第一次成功提交消息时，新对话会保存为会话。输入 **/** 查看当前命令，使用 **↑↓** 选择、**Tab** 补全、**Enter** 执行或 **Esc** 收起菜单。

会话中的工具记录直接显示命令和输出预览。进程写出的 **stdout** 和 **stderr** 会实时显示，命令结束后会记录耗时和可取得的退出码。按 **Ctrl+L** 或输入 **/logs** 原地浏览工具，使用 **↑↓** 选择，按 **Enter** 展开已保存的日志。每条命令每个输出流最多保留 64 KiB，超过时会标记已截断。

**PgUp/PgDn** 用于翻页，**End** 回到最新消息。**Ctrl+D** 查看 Git diff，**Ctrl+X** 取消任务。退出 TUI 后，再打开并按 **Esc** 选择原会话即可接回记录和后续输出。任务中断后，工具记录会标明没有确认结果的调用。

## 常驻后台

先退出以前台方式运行的后台，再执行：

```sh
make install-agent
```

这会将后台安装为当前 macOS 登录用户的 LaunchAgent。用 `make uninstall-agent` 卸载，SQLite 数据与模型配置会保留。用 `COBO_HOME` 可以为后台和 TUI 指定同一个备用数据目录。默认目录为 `~/Library/Application Support/Cobo`。

服务只监听本机随机端口，连接信息存放在当前用户私有目录。API Key 存在 macOS 钥匙串里。文件工具限制在会话工作区，运行命令与 stdio MCP 服务则具有当前用户的系统权限。请按信任范围选择工作区和 MCP 程序。

## Skill 与 MCP

- 在工作区的 `.cobo/skills/技能名/SKILL.md` 或数据目录的 `skills/技能名/SKILL.md` 添加 Agent Skills。YAML 元数据至少包括 `name` 和 `description`，并让名称与目录名一致。Agent 先看到索引，按需读取指令和引用文件。
- 首页按 **m** 设置一个 stdio MCP 服务，填写名称、可执行文件和参数 JSON 数组。建议填写可执行文件的绝对路径。将命令字段清空可以禁用服务。MCP 服务在执行任务时连接，工具与本地工具走同一调用链。
- 接近上下文预算时，后台会自动压缩早期对话。完整历史继续显示在会话里。

## 开发与验证

```sh
make test
```

前端按 `package-lock.json` 安装。后端集成测试以本地模拟 Provider 测试 HTTP/SSE、编码任务、历史恢复和跨协议续聊。真实云模型的验证可以用 TUI 设置页执行。

分层、开发阶段与首版验收见 [实现计划](IMPLEMENTATION_PLAN.md)。
