# Cobo 演进路线图（Roadmap）

本文档记录 Cobo 从「可恢复的本机编码 Agent（v0.1）」演进为与 **Codex、OpenCode、pi-agent、Hermes** 同梯队的个人工程代理与终端工作台的完成状态、当前校准阶段与冻结 Backlog。首版架构设计见 [IMPLEMENTATION_PLAN.md](IMPLEMENTATION_PLAN.md)。

## 定位与演进原则

Cobo 是一个**常驻 macOS 的纯 Go 零依赖个人 Agent 运行时与终端工作台**，采用独立守护进程（`cobod`）、纯 Go SQLite 事务状态机（`CGO_ENABLED=0`）、可重放 SSE 事件流与原生 Chronicle Tape TUI 引擎。

1. **保持核心小而可测**：`internal/agent` 只持有循环、状态机与抽象接口，不引入重型框架；能力由 `agenttest`、无头 `testkit` 与端到端 HTTP 集成测试验收。
2. **协议先行，单一真源**：HTTP/SSE 协议与 `protocol/openapi.json` 直接由 Go 领域类型生成（`make proto-gen` / `make proto-check`）。
3. **默认安全、少打断**：用 macOS Seatbelt、Linux Bubblewrap 与未信任工作区门禁（`.cobo/`、`.mcp.json`、`extensions`、`lsp.servers` 与预算字段隔离）替代高频人工弹窗。
4. **单机零依赖**：`CGO_ENABLED=0` 单二进制分发（`cobod`、`cobo`、`cobo-eval`、`cobo-tui`）+ `~/.cobo/` 统一配置与 SQLite 状态存储。

---

## 里程碑总览

| 阶段 | 主题 | 状态 | 关键提交 / 交付 |
| --- | --- | --- | --- |
| **M1** | 速度、成本与协议升级 | **已完成** | Prompt Caching、Responses API、同轮只读并发、用量/缓存统计、`AGENTS.md` 自动发现 |
| **M2** | 安全沙箱与可回滚 | **已完成** | macOS Seatbelt 与 Linux Bubblewrap 沙箱、`read-only`/`workspace-write`/`full-access` 分档、分级审批规则、每回合快照 `/undo` |
| **M3** | 高频编码体验 | **已完成** | `apply_patch`（JSON 与 Codex unified diff）、stale-read 校验、`rg` 搜索、macOS 与 Linux 持久 PTY 终端、`@file` 与多模态图片 |
| **M4** | 并发、Worktree 与子 Agent | **已完成** | 跨工作区并发池、Git Worktree 隔离、Subagent 委派、`/fork`、Steering vs. Follow-up |
| **M5** | 生态、多 MCP 与 Headless | **已完成** | 多 MCP（stdio + Streamable HTTP + OAuth）、`cobo exec`/`cobo run`、Pi 风格本地扩展、OpenAPI 协议生成 |
| **M6** | 评测与持续可靠性 | **已完成** | `cobo-eval` 离线确定性套件（8/8）+ 24 题基准任务集（oracle 24/24）+ 回归对比门禁 |
| **TUI 重写** | 纯 Go Chronicle Tape 引擎 | **已完成** | `64f8172` · 移除 React/Ink，6 套光学主题、透明玻璃、双栏 Diff、无头 `testkit` |
| **M6.5** | Harness Parity 与安全加固 | **已完成** | `4083147` · 统一 `~/.cobo/config.json`（JSONC 分层）、纯 Go SQLite + FTS5、`session_search`、跨生态 Skills + `skill_manage`、Markdown 记忆、`web_fetch`/`web_search`、并行只读/worktree/后台子 Agent、混合模型成本汇总、`MCPHealth` 未信任门禁、`RequireReadBefore` |
| **S1** | TUI 丝滑性与核心 HCI | **已完成** | `80a5aef` · 零空闲重绘、`SessionState.Version` + 行缓存、流式滚屏锁定与 `↓ 新输出 +N` 胶囊、持久化输入历史与长粘贴折叠、拖入图片自动 `/attach`、分层 `Ctrl+C`、`Ctrl+R` 折叠思考块、`Ctrl+F` 搜索、`/copy`、OSC 2/9/777 标题与失焦通知 |
| **S2** | TUI × Agent 协作信息架构 | **已完成** | `e86ea92` · 排队输入可见与撤回（`PendingInputs` + `DELETE /v1/runs/{run}/inputs/{input}`）、多题/多选滚动 `ask_user` 卡片、零空闲噪音 Dock 上方信息条（未信任提示 / 实时状态与 `Ctrl+X u` 行内 Todo / `Ctrl+X w` 排队撤回）、`@spill/` 完整落盘日志懒加载、并行子 Agent 树与窄屏/CJK 适配 |
| **S3** | Agent 通用护栏与能力补齐 | **已完成** | `b69efc6` · 死循环检测（`doomLoopThreshold`）、服务端单次/每日费用硬上限（`maxRunCostUSD` / `maxDailyCostUSD` + `/v1/budget`）、低频内置工具延迟加载（`deferBuiltinTools` + `search_tools`）、角色级 `reasoningEffort`（默认 `explore: "off"`）、纯 Go 按需 `lsp` 工具、非破坏性 `contextTransform` 钩子 + `/reload`、零 token 预检 Trigger/Cron（`cobo trigger` / `/triggers`）、双模式 `/fork [seq] [--worktree]` |
| **S4** | 低成本真实模型校准与收敛 | **进行中** | 评测护栏对齐、分模型家族提示词微调、`ROADMAP.md` 同步已完成；待接真实 API Key 执行低成本 DeepSeek 冒烟与 24 题基准校准 |

---

## S4：低成本真实模型校准手册

`cobo-eval` 已对齐 `cobod` 生产护栏（默认开启 `defer-builtins`、`doom-loop=3`、`RequireReadBefore`、`@spill/` 落盘、prompt cache session key），并内置套件级 **`--max-budget-usd`** 硬上限，超限自动跳过剩余任务。

### 1. 准备模型凭据（二选一）
- 在 TUI 中运行 `/setup` 将模型 Profile 保存到 `~/.cobo/`，然后使用 `--profile <name>`；或
- 临时导出环境变量 `export DEEPSEEK_API_KEY=...`（不写入仓库）。

### 2. 低成本 4 题冒烟校准（约 ¥0.1–0.2）
```sh
make build
./build/cobo-eval run --suite benchmark \
  --protocol chat-completions \
  --url https://api.deepseek.com/v1 \
  --model deepseek-chat \
  --api-key-env DEEPSEEK_API_KEY \
  --filter "bench-01,bench-12,bench-19,bench-22" \
  --concurrency 2 \
  --max-budget-usd 0.10 \
  --label deepseek-smoke \
  --fail-on-fail=false \
  --out build/eval-deepseek-smoke.json \
  --md build/eval-deepseek-smoke.md
```

### 3. 全量 24 题基准校准（约 ¥1–2，硬上限 `$0.40`）
```sh
./build/cobo-eval run --suite benchmark \
  --protocol chat-completions \
  --url https://api.deepseek.com/v1 \
  --model deepseek-chat \
  --api-key-env DEEPSEEK_API_KEY \
  --concurrency 2 \
  --max-budget-usd 0.40 \
  --label deepseek-s4-baseline \
  --fail-on-fail=false \
  --out build/eval-deepseek-s4.json \
  --md build/eval-deepseek-s4.md
```

### 4. 校准回归对比
针对失败用例微调工具描述、提示词或压缩策略后，使用 `cobo-eval compare` 验证通过率、平均回合数、工具错误率与缓存命中率无回归。

---

## 验证基线（零真实 Token 门禁）

每次主线变更均需保持以下 6 项全绿：
- `make proto-check`（OpenAPI 3.1 Schema 零漂移）
- `make build`（4 个 `CGO_ENABLED=0` 二进制）
- `go vet ./...`
- `make test`（`go test -race ./...`）
- `make eval-offline`（8/8 确定性场景 100%）
- `make eval-bench`（24/24 mock-oracle 基准 100%）

---

## 后续扩展 Backlog（S4 完成前保持冻结）

为聚焦「第一梯队 Agent 能力」与「第一梯队 TUI 交互体验」两条北极星，以下方向在 S4 收口前保持冻结：
- 内嵌 Web Inbox / 浏览器工作台
- macOS 原生菜单栏常驻 App
- Telegram / 飞书等 IM 网关接入
- Windows 原生沙箱适配
- 200+ Provider 目录模板与订阅制 OAuth 登录
- 远程加密 Relay / 多设备同步
