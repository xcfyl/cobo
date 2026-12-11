<div align="center">

# Cobo

**本地优先、耐久执行的纯 Go 工程 Agent 与零闪烁终端工作台**

单二进制零 CGO（`CGO_ENABLED=0`）· 耐久 SQLite 守护进程（`cobod`）· OS 级 Seatbelt / Bubblewrap 沙箱 · 亚微秒自研光学 TUI 引擎

[English](README.md) · **简体中文**

[![CI](https://github.com/xcfyl/cobo/actions/workflows/ci.yml/badge.svg)](https://github.com/xcfyl/cobo/actions/workflows/ci.yml)
[![Release](https://img.shields.io/github/v/release/xcfyl/cobo?color=4ade9a)](https://github.com/xcfyl/cobo/releases/latest)
[![Go Version](https://img.shields.io/badge/Go-1.26%2B-00ADD8?logo=go&logoColor=white)](go.mod)
[![License: MIT](https://img.shields.io/badge/License-MIT-blue.svg)](LICENSE)
[![Platform](https://img.shields.io/badge/Platform-macOS%20%7C%20Linux-555555)](#快速安装)

<br/>

<picture>
  <source media="(prefers-color-scheme: dark)" srcset="docs/assets/cobo-dark.svg">
  <source media="(prefers-color-scheme: light)" srcset="docs/assets/cobo-light.svg">
  <img alt="Cobo Chronicle Tape 终端界面 — Phosphor Moss 深色与 Paper Draft 浅色主题" src="docs/assets/cobo-dark.svg" width="100%">
</picture>

</div>

---

## 为什么选择 Cobo？

多数终端 Coding Agent 只是依附于当前终端窗口的短生命周期脚本，或重度绑定某个运行时与单一模型厂商。Cobo 从第一性原理出发，围绕 5 项工程不变量构建：

| 核心特性 | Cobo 的工程实现 |
| --- | --- |
| **耐久本机守护进程** | 纯 Go 后台 `cobod` 将会话、运行状态、审批、撤销快照与 FTS5 检索持久化在事务型 SQLite（`modernc.org/sqlite`）中。关闭终端任务不断，重连后按 SSE 游标无损续播。 |
| **OS 级沙箱 + 实时 `/permission`** | 所有 `shell`、持久 PTY、LSP、扩展钩子与本地 stdio MCP 均运行在 **macOS Seatbelt** 或 **Linux Bubblewrap** 沙箱内（`read-only` / `workspace-write` / `full-access`），运行中用 `Shift+Tab` 或 `/permission full` 即刻生效。 |
| **零闪烁光学 TUI（`pkg/tui`）** | 自研独立纯 Go 保留式 TUI 引擎：SoA 帧缓冲、`0.29 µs` / `0 alloc` 帧差分、DEC `?2026` 同步帧、6 套明度校准深/浅/透明主题、自适应双栏/统一语法 Diff，彻底消除滚屏闪烁与跳动。 |
| **模型中立 & 跨生态兼容** | 原生流式支持 **OpenAI Chat Completions**、**OpenAI Responses** 与 **Anthropic Messages**（内置声明式 Provider 兼容注册表）。直接兼容 `AGENTS.md`、`CLAUDE.md`、`.claude`/`.codex`/`.agents` Skill、多 MCP（stdio + Streamable HTTP + PKCE OAuth）与本地扩展。 |
| **可复现的评测门禁** | 内置 `cobo-eval` 自动化评测套件：**8/8** 离线故障恢复/压缩/沙箱可靠性场景 + **24/24** 编码基准任务，无需 API Key 即可本地复现。 |

---

## 快速安装

### Homebrew（macOS & Linux）

```sh
brew install xcfyl/tap/cobo
cobo
```

升级与可选 Homebrew 后台托管：

```sh
brew upgrade cobo
brew services start cobo
```

### Go Install（Go 1.26+）

```sh
go install github.com/xcfyl/cobo/cmd/cobod@latest
go install github.com/xcfyl/cobo/cmd/cobo@latest
cobo
```

### 从源码构建

```sh
git clone https://github.com/xcfyl/cobo.git
cd cobo
make build          # 纯 Go CGO_ENABLED=0 编译 -> ./build/{cobo,cobod,cobo-eval,cobo-tui}
./build/cobo        # 首次启动自动拉起 cobod，输入 /model add 即可配置模型
```

> **环境要求**：支持 macOS 与 Linux。源码编译需要 **Go 1.26+**（`CGO_ENABLED=0`，无需 C 编译器）。Linux 受限沙箱模式需要系统安装 [Bubblewrap](https://github.com/containers/bubblewrap)（`bwrap`）并开启非特权用户命名空间。

---

## 10 秒离线体验（无需 API Key）

```sh
# 1. 离线体验 Chronicle Tape TUI 与 6 套光学主题
./build/cobo-tui --demo

# 2. 启动 pkg/tui 交互式组件画廊（t 切主题、g 透明玻璃、F12 性能 DevTools）
./build/cobo-tui --gallery

# 3. 运行端到端断线重连演示（需要 Node.js 22+）
make demo
```

---

## 无头 CLI 与定时触发器

除了交互式 TUI，`cobo` 也可直接接入脚本、CI 流水线与零 token 预检定时任务：

```sh
# 单次无头执行 + 结构化 JSON 输出 + 硬费用上限
cobo exec --workspace . --auto-approve --trust "修复失败测试并总结改动"
cobo exec --output-schema ./schema.json --max-budget-usd 0.50 --image ./bug.png --json "分析截图并输出 JSON"

# 续接上次会话
cobo run --session last "继续补充边界测试"

# 零 token 本地预检定时任务（仅当预检命令有输出时才唤醒模型）
cobo trigger add --name watch-ci --schedule '*/10 * * * *' --preflight 'git status -s' --prompt '检查变更：{{output}}'

# 分层 JSONC 配置管理
cobo config set reasoningEffort high
cobo config set web.search.provider tavily --global
```

---

## 系统架构

```mermaid
flowchart LR
    TUI["cobo 终端界面\n(pkg/tui Chronicle Tape)"] --> API["cobod 本机 HTTP + 游标 SSE API\n(OpenAPI 3.1 单一真源)"]
    CLI["cobo 无头 CLI\n(exec / run / trigger / config)"] --> API
    API --> APP["应用编排层\n(会话 · 并发池 · 信任门禁 · 费用预算 · 触发器)"]
    APP --> LOOP["Agent 核心循环\n(耐久日志 · 多层压缩 · 死循环熔断)"]
    APP --> DB[("纯 Go SQLite WAL\n状态 · 事件 · 审批 · 快照 · FTS5")]
    LOOP --> PROV["多协议模型适配\n(Chat Completions · Responses · Anthropic)"]
    LOOP --> TOOLS["沙箱化工具链\n(Seatbelt / bwrap · PTY · LSP · MCP 池 · Skill · Worktree)"]
```

详见 [架构设计文档](docs/architecture.md)（耐久恢复机制、协议生成与包分层边界）。

---

## 独立纯 Go 终端引擎（`pkg/tui`）

Cobo 的终端界面引擎作为独立纯 Go 子模块（[`github.com/xcfyl/cobo/pkg/tui`](pkg/tui/README.md)）维护，仅依赖 3 个外部包（`rivo/uniseg`、`golang.org/x/sys`、`golang.org/x/term`），并通过 [`arch_test.go`](pkg/tui/arch_test.go) 强制保证 4 层依赖纯净与零业务耦合。

<div align="center">
<picture>
  <source media="(prefers-color-scheme: dark)" srcset="docs/assets/cobo-gallery-dark.svg">
  <source media="(prefers-color-scheme: light)" srcset="docs/assets/cobo-gallery-light.svg">
  <img alt="pkg/tui 独立组件库 Storybook 画廊" src="docs/assets/cobo-gallery-dark.svg" width="100%">
</picture>
</div>

| 实测基准（Apple M1 Pro，`CGO_ENABLED=0`） | 耗时 | 内存分配 |
| --- | ---: | ---: |
| `BenchmarkDiff200x60SwapSingleRow` | **0.29 µs/op**（`292 ns`） | `0 B/op · 0 allocs` |
| `BenchmarkDiff200x60SteadySingleSpinner` | **0.30 µs/op**（`299 ns`） | `0 B/op · 0 allocs` |
| `BenchmarkVirtualList100K`（变高 10 万项） | **32.9 ns/op** | `0 B/op · 0 allocs` |
| `BenchmarkMarkdown100TurnsCached` | **13.6 µs/op** | `0 B/op · 0 allocs` |
| `BenchmarkStreaming500Turns`（1,001 块，120×40） | **0.17 ms/frame** | `36 KB · 175 allocs` |
| `BenchmarkDiff10KLines`（Myers + Patience） | **1.10–1.25 ms/op** | `2.1–2.6 MB` |

更多用法与设计法则见 [`pkg/tui/README.md`](pkg/tui/README.md) 与 [`pkg/tui/DESIGN.md`](pkg/tui/DESIGN.md)。

---

## 开发与验证

每次提交均在 macOS 与 Linux CI（[`.github/workflows/ci.yml`](.github/workflows/ci.yml)）上执行完整校验：

```sh
make build         # 纯 Go CGO_ENABLED=0 编译 cobod / cobo / cobo-eval / cobo-tui
make test          # 全仓 + pkg/tui 竞态测试（go test -race）
make eval-offline  # 8/8 离线可靠性评测（崩溃恢复、压缩、沙箱、回滚）
make eval-bench    # 24/24 编码基准评测（修复、重构、调试、多 hunk 补丁）
make proto-check   # 校验 protocol/openapi.json 与 Go 定义零漂移
make bench-tui     # 运行 pkg/tui 微基准测试
```

---

## 文档导航

| 文档 | 内容 |
| --- | --- |
| [系统架构](docs/architecture.md) | `cobod` 守护进程、事务型耐久循环、SSE 游标重放与分层包边界 |
| [配置参考](docs/configuration.md) | `~/.cobo/config.json` 分层 JSONC、`cobo config`、模型协议、推理深度与预算上限 |
| [沙箱与安全模型](docs/sandbox-security.md) | macOS Seatbelt / Linux Bubblewrap 策略、实时 `/permission` 切换、工作区信任门禁与 `/rewind` 检查点 |
| [工具、Skill、MCP 与扩展](docs/tools-and-skills.md) | 内置工具、`AGENTS.md`/`CLAUDE.md`、跨生态 Skill、MCP OAuth 连接池、钩子、子 Agent 与触发器 |
| [快捷键与斜杠命令](docs/keybindings.md) | 完整 TUI 快捷键、Leader 和弦与斜杠命令速查表 |
| [`pkg/tui` 引擎文档](pkg/tui/README.md) | 独立集成纯 Go TUI 引擎与 `agentkit` 组件库 |
| [`pkg/tui` 设计宪章](pkg/tui/DESIGN.md) | Chronicle Tape 视觉语法、明度平面与瑞士排版网格规范 |

---

## 参与贡献与开源协议

欢迎提交 Issue、讨论想法或发起 Pull Request！提交前请先阅读 [CONTRIBUTING.md](CONTRIBUTING.md)；安全漏洞报告请参考 [SECURITY.md](SECURITY.md)。

本项目基于 [MIT License](LICENSE) 开源。
