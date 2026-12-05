# Cobo 演进路线图（Roadmap）

本文档规划 Cobo 从「可恢复的本机编码 Agent（v0.1）」演进为与 **Codex、OpenCode、Pi** 同梯队的个人 Agent 产品的阶段目标、关键能力和验收标准。首版实现细节见 [IMPLEMENTATION_PLAN.md](IMPLEMENTATION_PLAN.md)。

## 定位与演进原则

Cobo 的目标不是做一个依附于单终端进程的一次性脚本，而是一个**常驻 macOS 的个人 Agent 运行时与工作台**。相比多数从单进程 CLI 起步的产品，Cobo 已经具备独立 Go 守护进程（`cobod`）、SQLite 事务状态机和可重放 SSE 事件流的底座；后续演进围绕这条主线展开：

1. **保持核心小而可测。** `internal/agent` 只持有循环、状态机与抽象接口，不引入重型框架；所有新能力通过 `agenttest` 和端到端集成测试验收。
2. **协议先行，多端复用。** 新交互能力（沙箱模式、审批规则、子 Agent、回滚、费用统计）先落到 HTTP/SSE 协议和共享 fixture，再由 TUI 及后续客户端消费。
3. **默认安全、少打断。** 用操作系统级沙箱代替高频人工弹窗；只有越出边界或高风险动作才暂停等待确认。
4. **单机零依赖。** 持续保持单个 Go 二进制 + SQLite + 本机文件存储，不依赖外部数据库或云端控制面。

## 当前基线（v0.1 · 已完成）

- **分层与包结构**：`internal/agent` 内核、`internal/app/{model,session,run}` 应用用例、`internal/adapters/{workspace,localtool,skill,mcpclient,provider,sqlite,credentials}` 适配器。
- **可恢复 Agent Loop**：助手回复与 `pending` 调用同事务提交；支持崩溃/`SIGKILL` 后按边界自动恢复（`pending` 继续、`ReadOnly` 重跑、`Writes`/`External` 标 `unknown`、支持 `Reconciler` 核实）。
- **干预与控制**：`BeforeToolCall` 策略钩子、`ToolPolicy`（禁用与审批规则）、审批暂停释放 worker 及幂等答复、运行中补充指令、取消传播。
- **多协议与上下文**：OpenAI Chat Completions 与 Anthropic Messages 双向切换、思考内容与签名回放、自动 Compact 与诊断统计、429/5xx/超时退避重试与上下文溢出自动压缩。
- **TUI 与验证**：React/Ink 终端界面（流式 Markdown、工具分组与实时输出、审批横幅、运行中补充指令、状态阶段展示）、Go/TS 共享协议样例、macOS CI 与 `make demo`。

## 里程碑总览

| 里程碑 | 主题 | 核心目标 | 重点对齐 |
| --- | --- | --- | --- |
| **M1** | 速度、成本与协议升级 | Prompt Caching、Responses API、只读并发、用量可见、`AGENTS.md` | Codex / OpenCode / Pi 基础体验 |
| **M2** | 安全沙箱与可回滚 | macOS Seatbelt 沙箱、权限模式与 Plan 模式、会话级审批规则、`/undo` | Codex 沙箱与 OpenCode 快照 |
| **M3** | 高频编码体验 | 多 hunk 补丁、ripgrep 搜索、持久终端会话、`@file` 与多模态 | 日常主力编码手感 |
| **M4** | 并发、Worktree 与子 Agent | 跨工作区并发、Git Worktree 隔离、Subagent、`/fork` 与 Steering | 大型仓库与多任务并行 |
| **M5** | 生态、多 MCP 与 Headless | 多 MCP（stdio + HTTP）、`cobo exec`、插件扩展、协议类型生成 | Pi 扩展性与自动化集成 |
| **M6** | 评测与持续可靠性 | 离线/真实仓库 Eval 套件、Prompt 与压缩策略量化回归 | 持续逼近第一梯队上限 |

---

## M1：速度、成本与模型协议升级

解决长任务慢、贵、信息不透明和缺少项目级上下文的问题，让日常编码的延迟与成本进入第一梯队。

### 交付项
- **Prompt Caching 与用量统计**
  - 为 Anthropic Messages 自动注入 `cache_control` 断点（系统指令、工具定义、稳定历史前缀），为 OpenAI 协议读取 `cached_tokens` / `reasoning_tokens`。
  - 扩展 `agent.Reply`、`ModelFinished` 与 SQLite `runs`/`messages` 用量记录（输入、输出、缓存读取、缓存写入），汇总会话与单次 Run 的累计消耗。
- **OpenAI Responses API 适配器**
  - 新增 `responses` 协议适配器，支持流式文本、原生 reasoning summary/item 回放、函数工具调用与错误分类。
- **同轮只读工具并发执行**
  - 在 `internal/agent` 内对同一回复中连续的 `Spec.Effect == ReadOnly` 调用并发执行（受并发上限约束，默认 4），结果按原调用顺序归集提交，保持消息与事件顺序确定性。
- **项目指令自动发现**
  - 按工作区根目录到当前路径层级自动发现并加载 `AGENTS.md`、`CLAUDE.md`、`.cobo/AGENTS.md` 及全局用户指令，带字节预算与冲突去重。
- **TUI 上下文与成本面板**
  - 状态栏展示当前上下文窗口占用百分比、最近一轮缓存命中情况与估算消耗；新增 `/compact` 手动触发压缩。

### 验收标准
- 同一 10 轮以上长任务在 Anthropic 端点上出现稳定缓存命中，TUI 实时显示上下文占比与缓存命中。
- 一次回复返回 4 个并行 `read_file`/`search` 调用时并发完成，耗时显著低于串行之和，且历史消息顺序与调用列表严格一致。
- 在同时配置 Chat Completions、Responses API 和 Anthropic 三种协议的同一会话内无缝切换续聊。

---

## M2：安全沙箱、权限模式与可回滚编辑

把「默认安全且不频繁打断」做到位，让用户敢于在真实业务仓库里放手交给 Cobo 执行。

### 交付项
- **macOS 操作系统级沙箱（Seatbelt）**
  - 在 `internal/adapters/workspace` 引入 macOS `sandbox-exec` 策略生成器，约束子进程的写入范围（仅允许工作区与临时目录）及可选的网络访问开关。
  - 在 `ToolRecord.Execution` 中标记本次命令运行时的沙箱档位，沙箱拒绝时返回清晰错误提示以便模型或用户升级权限。
- **运行模式与 Plan 模式**
  - 会话支持三档执行模式：`read-only`（含 Plan Mode，只读分析与出方案，不写文件）、`workspace-write`（默认，工作区内免审批，越界/高风险才询问）、`full-access`（关闭沙箱）。
  - TUI 新增 `/mode` 与快捷键切换当前会话模式，并在顶栏持续标示。
- **分级审批规则与 TUI 策略配置**
  - 审批答复扩展为：`allow_once`、`allow_session`（记住本会话的工具名或命令前缀，如 `go test`）、`allow_always`、`deny`（附说明）。
  - 审批卡片在 TUI 中直接预览 `edit_file` diff 或 `run_command` 完整命令行；新增 `/policy` 配置界面管理禁用工具与审批规则。
- **每回合快照与 `/undo` 回滚**
  - 在每次会修改工作区的工具回合前，对受影响文件或 Git 树记录轻量快照（不污染用户的 Git 暂存区与提交历史）。
  - 提供 API 与 TUI `/undo` 命令，一键撤销最近一轮或指定 Run 的文件改动并展示恢复摘要。

### 验收标准
- `workspace-write` 模式下，`run_command` 尝试写入工作区外路径（如 `/tmp` 之外的宿主文件）被操作系统拒绝，同时工作区内的构建与测试免审批正常运行。
- 审批某条 `git status` 选择「本会话允许该命令前缀」后，后续同前缀命令不再中断，重启后会话规则按约定失效或由永久规则接管。
- 连续两轮编辑文件后执行 `/undo`，工作区逐字节恢复至改动前状态。

---

## M3：高频编码工具与交互体验

补齐主力日常编码中最高频的工具短板和输入体验，减少模型反复试错。

### 交付项
- **多 Hunk 补丁编辑与文件变更感知**
  - 新增 `apply_patch` 工具，支持单次调用修改多个文件与多处 hunk，减少多轮 `edit_file` 往返。
  - 记录每个 Run 中已读取文件的修改时间/内容哈希；若文件在读取后被外部修改，编辑前明确提示 stale read 要求重读。
- **高性能代码搜索**
  - `search` 优先调用本机 `rg`（尊重 `.gitignore`、支持 glob 与上下文行），无 `rg` 时无缝回退内置 Go 实现。
- **持久交互终端 / 后台命令会话**
  - 在 `run_command` 之外增加可控的 PTY 会话工具（启动、读取增量输出、写入 stdin、关闭），支持起一个 dev server 再并发运行接口或浏览器验证，任务结束自动清理子进程组。
- **TUI 输入与多模态增强**
  - 输入框支持 `@file` 模糊补全并附带路径引用。
  - 支持附带本地图片/截图进入模型上下文（适配支持视觉输入的多模态 Provider）。
  - 历史会话支持搜索、重命名与归档。

### 验收标准
- 在万级文件仓库中，带 glob 条件的 `search` 在 200ms 内返回并正确忽略 `.gitignore` 规则。
- Agent 可在一次 Run 内启动本地 HTTP 服务、用另一条命令完成请求验证并在结束后自动回收服务进程，无孤儿进程残留。
- 在 TUI 中使用 `@` 快速引用文件并附带截图完成一次 UI/日志问题排查。

---

## M4：并发调度、Worktree 与子 Agent

突破单 worker 限制和单上下文窗口瓶颈，胜任大型仓库与多线并行开发。

### 交付项
- **跨工作区并发调度**
  - 将 `app/run` 单 worker 升级为可配置并发池：按工作区（规范化路径）互斥，不同工作区或不同 Git Worktree 的会话并行执行。
- **Git Worktree 隔离会话**
  - 新建会话支持选择「创建独立 Git Worktree」，在同一仓库并行运行多个改造任务互不冲突，任务完成后在 TUI 查看 diff、合并或一键清理 worktree。
- **Subagent（子 Agent 委派）**
  - 内核与工具层支持派生受限子 Run（如只读探索 `explore`、代码审查 `review` 或独立子任务），拥有独立上下文窗口、独立回合预算与可选轻量模型。
  - 子 Run 的阶段与摘要作为结构化事件透传到父会话，不把海量中间读取记录塞入父上下文；父 Run 取消时级联取消子 Run。
- **树形会话（`/fork`）与 Steering**
  - 支持从会话中任意历史消息序号分叉出新会话（共享前缀历史，后续独立演进）。
  - 将运行中用户输入明确拆分为两类：**Steering（立即转向）**——跳过未开始的后续工具调用，立刻把新意图带入下一轮模型请求；**Follow-up（追问排队）**——等当前轮收尾后再处理。

### 验收标准
- 两个不同仓库的会话同时提交长任务，并发推进且互不阻塞；同一仓库的两个会话默认串行，启用 Worktree 后可并行。
- 主会话派发探索子 Agent 检索大型仓库，父上下文只接收精炼结论，token 占用明显下降；取消父任务时子任务在 1 秒内停止。
- 从第 3 轮消息执行 `/fork` 后，新旧两个会话分别按不同思路继续且历史互不影响。

---

## M5：生态扩展、多 MCP 与 Headless 入口

让 Cobo 从「只靠 TUI 使用的编码工具」成长为可扩展、可脚本化、可接多端入口的个人 Agent 平台。

### 交付项
- **多 MCP 服务与远程协议**
  - 从单个 stdio MCP 升级为多命名 MCP 配置，支持 stdio 与 Streamable HTTP（含鉴权头与 OAuth 令牌刷新）。
  - 支持全局配置与项目级 `.cobo/mcp.json` 合并、单服务启停、健康状态检查以及按 MCP 服务/工具设置审批策略。
- **Headless CLI 与结构化输出**
  - 提供 `cobo exec "..."` / `cobo run --session ... --json` 非交互命令，支持流式 JSONL 事件输出与确定性退出码，便于接入脚本、CI、Git hook 和定时自动化。
- **轻量扩展机制（对齐 Pi Extensions）**
  - 定义稳定的扩展契约：允许通过本机脚本/插件包注册自定义工具、自定义斜杠命令及生命周期钩子（`BeforeToolCall`、`AfterToolCall`、`OnCompaction`、`OnRunFinish`）。
  - 以 2–3 个真实个人场景扩展验证通用性（例如本地笔记检索、GitHub/Issue 工作流或定时日报）。
- **协议 Schema 与多端 SDK**
  - 以统一的 OpenAPI / JSON Schema 描述 `cobod` HTTP 与 SSE 协议，自动生成 TypeScript（及后续客户端）类型定义，替代手工双写。

### 验收标准
- 同一任务同时调用本地工具、两个不同 stdio/HTTP MCP 服务工具与一个自定义扩展工具，全部共用统一日志、取消与审批链路。
- 在无 TTY 的 CI 环境中通过 `cobo exec --json` 完成自动代码检查并产出结构化退出码。
- 修改服务端协议字段时，类型生成与共享 fixture 校验能立即发现 Go 与 TS 漂移。

---

## M6：自动化评测与持续可靠性

建立量化闭环，避免 Prompt、工具和压缩策略的调整靠体感回归。

### 交付项
- **双层 Eval 套件**
  - **离线确定性套件**（基于 `agenttest` + 模拟 Provider）：覆盖崩溃恢复、并发只读、审批边界、连续压缩保留目标、重试与退避、沙箱拦截。
  - **真实模型任务基准集**：15–30 个自包含小型仓库任务（定位并修复 bug、跨文件重构、补测试、根据失败日志排错、超长输出后压缩续做）。
- **统一评测指标与对比报告**
  - 记录并对比每次实验的任务通过率、平均回合数、工具错误率、总 Token / 缓存命中率、端到端耗时与估算成本。
- **回归门禁**
  - 离线确定性套件纳入每次 PR 的 CI；真实模型基准集支持按需一键运行并生成 Markdown 对比表。

### 验收标准
- 一条命令即可针对指定 Provider/模型跑完基准集并产出可比较的指标报告。
- 任何对系统提示词、工具 schema 或 Compact 算法的改动，均可量化验证是否提升了通过率或降低了回合数与成本。

---

## 阶段的非目标（Non-Goals）

为保持项目聚焦，在完成 M1–M5 之前**暂不优先做**：
- 多租户云端托管或团队 SaaS 权限体系（Cobo 优先服务单人本机与个人远程访问）。
- 绑定特定 IDE 的专有插件（优先把 `cobod` 协议、TUI 和 Headless CLI 打透）。
- 绑定单一模型厂商的专有会话存储（所有跨协议对话历史继续以 Cobo 自身 SQLite 为准）。

## 推荐推进顺序

1. **先打 M1 + M2**：直接解决速度、费用、安全与可回滚四大日常使用门槛，让 Cobo 立刻能作为主力工具天天用。
2. **再打 M3 + M4**：围绕真实日常使用中暴露的痛点，打磨补丁/搜索/终端手感，并补上跨工作区并发与子 Agent 应对大仓库。
3. **同步起 M6 的离线基准，在 M5 收口生态与协议**：先有 Eval 托底，再开放多 MCP、Headless CLI 与外部扩展契约。
