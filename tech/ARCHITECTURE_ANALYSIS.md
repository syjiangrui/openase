# OpenASE 架构分析

## 目录

1. [整体架构概览](#1-整体架构概览)
2. [调用 Code Agent 的完整流程](#2-调用-code-agent-的完整流程)
3. [交互模式分析](#3-交互模式分析)
4. [两条驱动路径：ProjectAI vs Orchestrator](#4-两条驱动路径projectai-vs-orchestrator)
5. [ProjectAI 的驱动链路](#5-projectai-的驱动链路)
6. [ProjectAI 的模型能力来源](#6-projectai-的模型能力来源)
7. [编排任务中不同 Agent 之间的产物传递](#7-编排任务中不同-agent-之间的产物传递)
8. [多 Agent 并行执行](#8-多-agent-并行执行)
9. [Ticket 与 Workflow 的匹配机制](#9-ticket-与-workflow-的匹配机制)
10. [关键文件索引](#10-关键文件索引)

---

## 1. 整体架构概览

OpenASE 采用**四层架构 + 适配器模式**来调用外部代码智能体：

```
┌─────────────────────────────────────────────────────┐
│  Layer 1: Orchestrator 编排层                        │
│  (internal/orchestrator/)                            │
│  负责：执行调度、多轮循环、事件路由                      │
├─────────────────────────────────────────────────────┤
│  Layer 2: Agent Adapter 适配器层                      │
│  (internal/orchestrator/agent_adapter_*.go)           │
│  负责：Provider 特定的参数构建、事件转换                 │
├─────────────────────────────────────────────────────┤
│  Layer 3: Infrastructure 基础设施层                   │
│  (internal/infra/adapter/claudecode/)                 │
│  负责：OS 进程生命周期管理、NDJSON I/O                  │
├─────────────────────────────────────────────────────┤
│  Layer 4: OS Process 外部进程                         │
│  (如 /usr/bin/claude-code, codex CLI)                 │
│  实际执行代码任务的 CLI 工具                            │
└─────────────────────────────────────────────────────┘
```

### 核心设计思想

- **子进程模式**：不通过 API/SDK，而是将 Claude Code/Codex/Gemini 作为 CLI 子进程启动
- **适配器模式**：统一接口屏蔽不同 Provider 的差异
- **NDJSON 流式协议**：stdin 写入 prompt，stdout 读取事件流
- **事件桥接**：Provider 事件 → 统一的编排器事件
- **多轮执行**：最多 10 轮 turn 循环，支持跨边界续接

---

## 2. 调用 Code Agent 的完整流程

### 2.1 适配器注册与选择

**文件**: `internal/orchestrator/agent_adapter.go`

系统维护一个 `agentAdapterRegistry`，注册了三个 Provider 适配器：

| AdapterType | 适配器实现 |
|---|---|
| Claude Code | `claudeCodeAgentAdapter` |
| Codex | `codexAgentAdapter` |
| Gemini | `geminiAgentAdapter` |

所有适配器实现统一接口：

```go
type agentAdapter interface {
    Start(ctx context.Context, spec agentSessionStartSpec) (agentSession, error)
    Resume(ctx context.Context, spec agentSessionResumeSpec) (agentSession, error)
}
```

### 2.2 Claude Code 适配器参数构建

**文件**: `internal/orchestrator/agent_adapter_claudecode.go`

`claudeCodeAgentAdapter.Start()` 方法：
- 复制基础命令参数
- 根据权限配置追加 `--permission-mode bypassPermissions`（不受限模式）
- 追加 `--model`、`--effort` 等参数
- 构建 `provider.ClaudeCodeSessionSpec` 配置
- 调用 `claudecode.NewAdapter().Start()` 启动进程
- 启动 bridge goroutine 进行事件转换

### 2.3 进程启动

**文件**: `internal/infra/adapter/claudecode/adapter.go`

`Start()` 方法：

1. 调用 `buildProcessSpec()` 构建 CLI 命令参数：
   ```
   /usr/bin/claude-code --verbose -p \
     --output-format stream-json \
     --input-format stream-json \
     [--permission-mode bypassPermissions] \
     [--model xxx] [--max-turns N] ...
   ```
2. 调用 `processManager.Start(ctx, processSpec)` 生成 OS 进程
3. 调用 `session.startReaders()` 启动 3 个读取 goroutine

### 2.4 NDJSON 流式通信

**发送 Prompt（写入 stdin）**:
```json
{"type":"user","message":{"role":"user","content":[{"type":"text","text":"你的提示内容"}]}}
```

**接收事件（读取 stdout）**:
Agent 进程以流式 NDJSON 输出事件，事件类型包括：
- `task_started` — 任务开始
- `task_progress` — 任务进展
- `assistant` — 助手输出
- `result` — 最终结果
- `rate_limit_event` — 速率限制

### 2.5 事件转换

**文件**: `agent_adapter_claudecode.go` 中的 `bridge()` goroutine

| Provider Event | → Orchestrator Event |
|---|---|
| `task_started` | `task_status` + `turn_started` |
| `task_progress` | `task_status` + `turn_diff_updated` |
| `assistant` | `output_produced` |
| `result (success)` | `token_usage_updated` + `turn_completed` |
| `result (error)` | `error_status` + `turn_failed` |
| `rate_limit_event` | `rate_limit_updated` |

### 2.6 多轮执行循环

**文件**: `runtime_execution_slice.go` → `runReadyExecution()`

```
for turnNumber := 1; turnNumber <= 10; turnNumber++ {
    1. loadExecutionState()  → 构建 prompt
    2. session.SendPrompt()  → 发送到 Agent 进程 stdin
    3. consumeTurn()         → 消费所有事件直到 turn 结束
    4. 判断任务状态：完成/失败/继续下一轮
}
```

每次执行最多 10 轮 turn（`defaultRuntimeMaxTurns`），支持通过 `scheduleContinuation()` 跨执行边界续接。

### 2.7 执行上下文隔离模型

**核心结论：每次 Workflow 执行都运行在完全隔离的 Agent 上下文中，Agent 不具备跨执行的"记忆"。**

#### 进程级隔离

每次 Workflow 执行时，`RuntimeLauncher.startRuntimeSessionOnMachine()` 会调用 `adapter.Start()` 启动一个**全新的 Agent CLI 子进程**（如 `claude-code`、`codex`），而非复用已有进程。进程启动时完整构建环境变量、工作目录和启动参数，与之前的执行没有任何进程状态共享。

```go
// runtime_launcher.go — 每次执行启动新 session
session, err := adapter.Start(sessionCtx, agentSessionStartSpec{
    Process:               processSpec,        // 全新的 CLI 进程规格
    DeveloperInstructions: developerInstructions, // 重新构建的 system prompt
    Model:                 launchContext.agent.Edges.Provider.ModelName,
    // ...
})
```

#### Turn 级状态重载

在同一次执行的多轮 turn 循环中（最多 10 轮），每一轮都通过 `loadExecutionState()` **从数据库重新加载**完整的执行状态，包括 ticket、agent assignment、workspace 路径和 runtime snapshot，然后重新构建 `DeveloperInstructions`：

```go
// runtime_execution_slice.go — 每个 turn 重载状态
func loadExecutionState(ctx, runID, turnNumber, lastError) {
    assignment := loadAssignmentByRun(ctx, runID)   // 从 DB 加载
    launchContext := loadLaunchContext(ctx, ...)      // 从 DB 加载
    runtimeSnapshot := loadRecordedRuntimeSnapshot(ctx, runID) // 从 DB 加载
    developerInstructions := buildDeveloperInstructions(...)    // 每轮重建
}
```

#### Session 管理

每个活跃的 Agent 会话通过 `runtimeSessionRegistry`（内存中的 `sync.Map`）按 `runID` 独立管理。不同 Workflow 执行之间的 session 互不可见：

```
runtimeSessionRegistry (sync.Map)
  ├── runID-aaa → agentSession A（进程 PID 1234）
  ├── runID-bbb → agentSession B（进程 PID 5678）
  └── runID-ccc → agentSession C（进程 PID 9012）
```

#### DeveloperInstructions 的组成

每次执行注入给 Agent 的 `DeveloperInstructions`（即 system prompt）由以下部分动态组合而成：

| 组成部分 | 来源 | 说明 |
|---------|------|------|
| **Harness 模板** | Workflow 的 `harness.md` + 模板数据渲染 | 定义 Agent 的角色、约束和工作流程 |
| **Ticket 上下文** | DB 中的 Ticket 标题、描述、评论等 | 本次任务的具体内容 |
| **Runtime Snapshot** | Workflow 绑定的 skills + harness 版本快照 | 确保执行时的 skill 版本一致性 |
| **Platform Contract** | Agent Platform API 的可用 scope 和端点 | Agent 可回调的 API 能力说明 |
| **Workspace 指令** | 项目 repo 中的 `CLAUDE.md` / `AGENTS.md` | 项目级的共享开发规范 |
| **Continuation Prompt** | 仅第 2+ 轮 turn 时追加 | 包含轮次号、上一轮错误信息等 |

#### 跨执行的信息桥梁

由于 Agent 上下文完全隔离，跨执行的信息传递依赖以下外部机制（详见 [§7](#7-编排任务中不同-agent-之间的产物传递)）：

- **共享 Workspace**：同一 Ticket 的多次 Run 操作同一磁盘目录，Agent 通过文件系统间接"继承"之前的代码变更
- **数据库状态**：Ticket 的状态、评论、依赖关系等持久化在 DB 中，每次执行通过 `loadExecutionState()` 读取
- **Run Completion Summary**：每次 Run 结束后生成的执行摘要，可被后续流程参考

```
执行 1（Run A）                    执行 2（Run B）
┌─────────────────────┐           ┌─────────────────────┐
│ 全新 CLI 进程        │           │ 全新 CLI 进程        │
│ 全新 DeveloperInstr  │           │ 全新 DeveloperInstr  │
│ 无跨执行内存          │           │ 无跨执行内存         │
└──────────┬──────────┘           └──────────┬──────────┘
           │ 写入                             │ 读取
           ▼                                  ▼
    ┌─────────────┐                    ┌─────────────┐
    │  Workspace   │ ← 文件系统持久化 → │  Workspace   │
    │  (磁盘)      │                    │  (磁盘)      │
    └─────────────┘                    └─────────────┘
    ┌─────────────┐                    ┌─────────────┐
    │  Database    │ ← DB 状态持久化 →  │  Database    │
    │  (Ticket等)  │                    │  (Ticket等)  │
    └─────────────┘                    └─────────────┘
```

### 2.8 并发模型

每个 Agent Session 启动 5+ 个 goroutine：

```
                    ┌──────────────┐
                    │  Agent 进程   │
                    │ (claude-code) │
                    └──┬─────┬─────┘
                 stdout│     │stderr
            ┌──────────┘     └──────────┐
    ┌───────▼───────┐         ┌─────────▼─────────┐
    │ readStdout()  │         │   readStderr()     │
    │ (解析 NDJSON)  │         │   (诊断日志)       │
    └───────┬───────┘         └───────────────────┘
            │ provider events
    ┌───────▼───────┐
    │   bridge()    │  ← 事件转换 goroutine
    │ (事件映射转换)  │
    └───────┬───────┘
            │ orchestrator events
    ┌───────▼───────┐         ┌───────────────────┐
    │ consumeTurn() │         │  waitProcess()    │
    │ (事件处理循环)  │         │  (等待进程退出)     │
    └───────────────┘         └───────────────────┘
```

所有 goroutine 通过 Go channel 协调，channel buffer 大小为 64。

---

## 3. 交互模式分析

### 结论：非交互模式（print mode），配合 stream-json 双向 I/O 实现"伪交互"

**文件**: `internal/infra/adapter/claudecode/adapter.go` 第 69-72 行

```go
args = append(args,
    "-p",                           // ← 非交互模式（print mode）
    "--output-format", "stream-json", // 输出格式：NDJSON 流
    "--input-format", "stream-json",  // 输入格式：NDJSON 流
)
```

### 模式对比

| 特性 | 纯交互模式 | 纯 `-p` 模式 | OpenASE 的用法 |
|---|---|---|---|
| 启动参数 | 无 `-p` | `-p` | **`-p`** |
| UI/REPL | 有 | 无 | 无 |
| I/O 格式 | 终端文本 | 文本/JSON | **stream-json** |
| 多轮对话 | 用户手动 | 单次 | 程序化通过 stdin |
| 进程生命周期 | 用户退出时结束 | 执行完退出 | **stdin 保持打开，持续存活** |

OpenASE 使用 `-p`（print/非交互模式）启动 Claude Code，但通过 `stream-json` 双向 NDJSON 协议将其当作一个长驻的流式服务来使用，在程序层面实现了多轮交互能力，无需 TUI 界面。

### Send 方法

**文件**: `adapter.go` 第 152-189 行

```go
func (s *session) Send(ctx context.Context, input provider.ClaudeCodeTurnInput) error {
    payload, err := encodeTurnInput(input)  // 编码为 NDJSON
    s.writeMu.Lock()
    defer s.writeMu.Unlock()
    s.process.Stdin().Write(payload)         // 写入子进程 stdin
}
```

---

## 4. 两条驱动路径：ProjectAI vs Orchestrator

OpenASE 有两套并行的系统来调用 Claude Code：

### 路径一：ProjectConversationService（Project AI / 项目对话）

用户在 Web UI 侧边栏中进行对话的场景。

```
用户在 Web UI 发消息 → HTTP API → ProjectConversationService.StartTurn()
    → ensureLiveRuntime()
    → live.runtime.StartTurn()
    → ClaudeRuntime.startSessionTurn()
    → adapter.Start() + session.Send()
    → bridgeSession() goroutine
```

### 路径二：Orchestrator（编排器 / Ticket 自动执行）

Ticket 工作流自动调度 Agent 执行任务的场景。

```
Orchestrator tick 定时器 → Scheduler.Run() → 扫描待执行 Ticket
    → RuntimeLauncher.LaunchExecution()
    → agentAdapterRegistry.adapterFor()
    → claudeCodeAgentAdapter.Start()
    → runReadyExecution() 多轮循环
```

### 对比

| 维度 | ProjectConversationService | Orchestrator |
|---|---|---|
| **触发方式** | 用户在 Web UI 发消息 | 定时器自动调度 Ticket |
| **入口** | `ProjectConversationService.StartTurn()` | `RuntimeLauncher.LaunchExecution()` |
| **Runtime 抽象** | `chat.Runtime` → `ClaudeRuntime` | `agentAdapter` → `claudeCodeAgentAdapter` |
| **适用场景** | Project AI 侧边栏对话 | Ticket 自动化执行 |
| **Session 管理** | `liveProjectConversation` | `agentSession` + 内存 registry |
| **多轮机制** | 单轮 + session resume | 进程内循环最多 10 轮 |
| **中断处理** | 支持 interrupt（权限审批等） | 通过 consumeTurn 处理 |
| **底层** | 共用 `infra/adapter/claudecode/` | 共用 `infra/adapter/claudecode/` |

---

## 5. ProjectAI 的驱动链路

ProjectAI 是由**用户（人类）通过 Web UI 直接驱动**的。

### 完整调用链

```
Layer 0: 人类用户 (Web UI Project 侧边栏聊天面板)
    │ 用户点击发送
    ▼
Layer 1: Svelte 前端
    project-conversation-panel.svelte → enqueueProjectConversationTurn()
    → sendNextQueuedProjectConversationTurn()
    → chat.ts → POST /api/v1/chat/conversations/{id}/turns
    + SSE 长连接: GET /api/v1/chat/conversations/{id}/stream
    │
    ▼
Layer 2: HTTP API (Echo 路由)
    handleStartProjectConversationTurn()
    → 鉴权 → 解析请求 → projectConversationService.StartTurn()
    → 返回 202 Accepted
    │
    ▼
Layer 3: ProjectConversationService (核心调度)
    (internal/chat/project_conversation_runtime.go)
    StartTurn()
    → GetConversation() → GetProject() → GetAgentProvider()
    → ensureLiveRuntime()
    → buildProjectConversationPrompt()
    → CreateTurnWithUserEntry() → CreateRun()
    → live.runtime.StartTurn(ctx, RuntimeTurnInput{...})  ← 关键调用
    → go s.consumeTurn(...)  异步消费事件流
    │
    ▼
Layer 4: ClaudeRuntime
    (internal/chat/runtime_claude.go)
    startSessionTurn()
    → buildSessionSpec() → adapter.Start() → session.Send()
    → go bridgeSession()
    │
    ▼
Layer 5: Claude Code CLI 子进程
    claude-code -p --output-format stream-json ...
```

### 关键代码

**`project_conversation_runtime.go` 第 207 行**:
```go
stream, err := live.runtime.StartTurn(ctx, RuntimeTurnInput{
    SessionID:              SessionID(conversationID.String()),
    Provider:               providerItem,
    Message:                strings.TrimSpace(message),
    SystemPrompt:           systemPrompt,
    WorkingDirectory:       live.workspace,
    Environment:            environment,
    ResumeProviderThreadID: resumeThreadID,
    PersistentConversation: true,
})
```

**`runtime_claude.go` 第 93-124 行**:
```go
func (r *ClaudeRuntime) startSessionTurn(ctx context.Context, input RuntimeTurnInput) (TurnStream, error) {
    sessionSpec, _ := r.buildSessionSpec(ctx, input)
    session, _ := r.adapter.Start(runCtx, sessionSpec)  // 启动子进程
    turnInput, _ := provider.NewClaudeCodeTurnInput(input.Message)
    session.Send(runCtx, turnInput)                       // 通过 stdin 发送
    go r.bridgeSession(runCtx, cancel, ..., session, events)
    return TurnStream{Events: events}, nil
}
```

---

## 6. ProjectAI 的模型能力来源

**ProjectAI 本身不直接调用任何 LLM API，不自己具备模型能力。它是一个 Agent 编排框架，模型能力由底层配置的 Agent Provider 提供。**

### Runtime 选择逻辑

**`runtime.go` 第 200-212 行**:
```go
func (r *compositeRuntime) StartTurn(ctx context.Context, input RuntimeTurnInput) (TurnStream, error) {
    for _, runtime := range r.runtimes {
        if !runtime.Supports(input.Provider) {
            continue
        }
        return runtime.StartTurn(ctx, input)  // 匹配到的 Runtime 处理
    }
}
```

### 三个 Runtime

| Runtime | AdapterType | 背后的模型能力 |
|---|---|---|
| `ClaudeRuntime` | `ClaudeCodeCLI` | Claude Code CLI → Claude 模型 |
| `CodexRuntime` | `CodexAppServer` | Codex CLI → OpenAI GPT 模型 |
| `GeminiRuntime` | `GeminiCLI` | Gemini CLI → Google Gemini 模型 |

ProjectAI 做的事情：管理会话、构建 system prompt、管理 workspace、处理中断审批、流式转发事件给前端——这些都是"胶水逻辑"，真正的智能来自子进程里运行的 Agent CLI。

---

## 7. 编排任务中不同 Agent 之间的产物传递

OpenASE 没有显式的"产物传递管道"，依赖以下四种机制：

### 7.1 共享 Workspace（最主要）

不同 Agent 操作同一个磁盘目录。

```
Ticket: ASE-42
Workspace: /srv/openase/workspace/acme/payments/ASE-42/
    ├── repo-a/          ← git clone 的代码仓库
    ├── repo-b/
    └── .openase/        ← OpenASE 运行时元数据
```

**关键**: 同一个 Ticket 内的多轮 Turn 共享同一个 workspace。但不同 Ticket 有**不同的** workspace 目录。

### 7.2 Prompt 注入上下文

多轮 turn 之间通过 continuation prompt 传递认知上下文：

```go
// runtime_runner.go
func buildContinuationPrompt(ticket, turnNumber, maxTurns, lastError) string {
    "- The previous orchestrated turn completed, but the ticket is still active."
    "- This is continuation turn #%d of %d."
    "- Resume from the current workspace and thread context."
    "- Continue working on ticket %s: %s."
    // 如果上一轮有错误
    "- The last turn ended with an error: %s"
}
```

### 7.3 Agent Platform API（回写 OpenASE）

Agent 启动时注入环境变量，可回调 OpenASE HTTP API：

```
OPENASE_PROJECT_ID=xxx
OPENASE_TICKET_ID=xxx
OPENASE_API_URL=https://openase.example/api
OPENASE_AGENT_TOKEN=secret-token
OPENASE_AGENT_SCOPES=tickets.create,tickets.update.self,...
```

支持的操作：
- 更新 ticket 状态（`tickets.update.self`）
- 创建子 ticket（`tickets.create`）
- 设置 ticket 依赖（`POST /tickets/{id}/dependencies`）
- 上报 usage（`tickets.report_usage`）
- 写入评论（`POST /tickets/{id}/comments`）

### 7.4 Run Completion Summary

每次 Run 完成后自动生成摘要，记录执行步骤、命令、代码变更等，持久化到数据库。

### 产物传递方式对比

| 传递方式 | 传递内容 | 隐式/显式 | 持久性 |
|---|---|---|---|
| **共享 Workspace** | 代码文件、git 提交、日志 | 隐式（文件系统） | 持久（磁盘） |
| **Continuation Prompt** | 错误信息、轮次号、指导语 | 显式（系统注入） | 临时（每轮构建） |
| **Platform API 回调** | ticket 状态、子任务、usage | 显式（Agent 主动调） | 持久（数据库） |
| **Run Summary** | 执行步骤/命令/变更摘要 | 系统自动生成 | 持久（数据库） |

### "Spec → Plan" 跨 Agent 串联

不同 Ticket 有不同 workspace，产物传递需要：
- Agent A 把 Spec **git push** → Agent B **git pull** 读取
- Agent A 通过 **Platform API 写 comment** → Agent B 通过 API 读取
- 在 **Workflow Harness Prompt** 中指导 Agent B 从 repo 或 API 获取 Spec

**最推荐的方式**：用 Workflow Harness Prompt 定义多阶段协议，让 Agent 在同一 Ticket 的多轮 Turn 中通过 workspace 文件（spec.md → plan.md）自然传递产物。

---

## 8. 多 Agent 并行执行

### 调度模型

OpenASE 的调度单元是 **Ticket**。一个 Ticket = 一个 Agent Run = 一个 Claude Code 子进程。想要 5 个并行，就创建 5 个 Ticket。

### 并发控制三层闸门

Scheduler 在每次 tick 中尝试 dispatch 所有满足条件的 ticket，受三层并发上限控制：

```go
// scheduler.go → claimTicketWithAgent()

// 闸门 1: Workflow 级
if workflow.MaxConcurrent > 0 && workflowActive >= workflow.MaxConcurrent {
    skip  // 该 Workflow 下同时执行的 ticket 数已达上限
}

// 闸门 2: Project 级
if projectMaxConcurrent > 0 && projectActive >= projectMaxConcurrent {
    skip  // 该 Project 下同时执行的 ticket 数已达上限
}

// 闸门 3: Provider 级
if providerItem.MaxParallelRuns > 0 && providerActive >= providerItem.MaxParallelRuns {
    skip  // 该 Provider 同时跑的 run 数已达上限
}
```

| 配置项 | 位置 | 默认值 | 作用 |
|---|---|---|---|
| `Workflow.max_concurrent` | Workflow 表 | 0（无限） | 该 Workflow 下最多同时执行多少个 ticket |
| `Project.max_concurrent_agents` | Project 表 | 0（无限） | 该 Project 下最多同时执行多少个 ticket |
| `AgentProvider.max_parallel_runs` | Provider 表 | 0（无限） | 该 Provider 最多并行多少个 run |
| `TicketStatus.max_active_runs` | Status 表 | null（无限） | 该状态下最多同时执行多少个 |

### 约束：一个 Workflow 只绑定一个 Agent

```go
// ent/schema/workflow.go
field.UUID("agent_id", uuidZero()).Optional().Nillable()  // 单个 agent_id
```

一个 Workflow 绑定一个 Agent，一个 Agent 绑定一个 AgentProvider。5 个 ticket 走同一 Workflow，会被分配给同一个 Agent/Provider，如果 `MaxParallelRuns=1` 就会串行。

### Plan → 5 个 Task 并行的完整方案

```
Step 1: Plan Agent 创建子 Ticket
  ASE-200 (status=plan-ready) → plan-agent 认领执行
  plan-agent 通过 Platform API 创建:
    ASE-201~205 (status=impl-ready, blocked_by ASE-200)
  plan-agent 完成 → ASE-200 → done → 依赖解除

Step 2: Scheduler 并行调度
  下次 tick → Workflow "implement" 发现 5 个 impl-ready ticket
  并发检查通过 (max_concurrent=5, max_parallel_runs=5)
  → 5 个 dispatch → 5 个 Claude Code 子进程并行

Step 3: 各自独立执行
  /srv/openase/workspace/acme/project/
  ├── ASE-201/repo/  ← Run 1
  ├── ASE-202/repo/  ← Run 2
  ├── ASE-203/repo/  ← Run 3
  ├── ASE-204/repo/  ← Run 4
  └── ASE-205/repo/  ← Run 5
```

### 关键配置

```
Workflow "plan":
  pickup_statuses = [plan-ready]
  finish_statuses = [done]
  agent = plan-agent
  max_concurrent = 1

Workflow "implement":
  pickup_statuses = [impl-ready]
  finish_statuses = [done]
  agent = coder-agent
  max_concurrent = 5

AgentProvider "claude-code-pool":
  max_parallel_runs = 5
```

### Agent 创建子 Ticket 的 API 调用

Agent 在运行时通过环境变量拿到凭证，调用 Platform API：

```bash
# 创建子 ticket
curl -X POST "$OPENASE_API_URL/v1/agent/projects/$OPENASE_PROJECT_ID/tickets" \
  -H "Authorization: Bearer $OPENASE_AGENT_TOKEN" \
  -d '{"title": "Task 1: 实现用户注册", "description": "..."}'

# 设置依赖
curl -X POST "$OPENASE_API_URL/v1/agent/tickets/{child_id}/dependencies" \
  -H "Authorization: Bearer $OPENASE_AGENT_TOKEN" \
  -d '{"source_ticket_id": "'$OPENASE_TICKET_ID'", "type": "blocks"}'
```

**Agent 不会自己知道要创建子 ticket，需要在 Workflow Harness Prompt 中明确告诉它。**

---

## 9. Ticket 与 Workflow 的匹配机制

### 匹配方向：Workflow 认领 Ticket，而非 Ticket 指定 Workflow

```go
// scheduler.go 第 140-153 行
candidates, _ := s.client.Ticket.Query().Where(
    entticket.ProjectIDEQ(workflow.ProjectID),        // 同一个 Project
    entticket.StatusIDIn(workflow.PickupStatuses...), // ← 核心: 按 Status 匹配
    entticket.CurrentRunIDIsNil(),                     // 还没被认领
)
```

```
不是:  Ticket → "我要用 Workflow A"
而是:  Workflow A → "我认领所有 status=plan-ready 的 Ticket"
       Workflow B → "我认领所有 status=impl-ready 的 Ticket"
```

### Ticket 通过 Status 间接"指定" Workflow

```
┌──────────────────────┐    pickup_statuses     ┌────────────────────┐
│ Ticket ASE-200       │                        │ Workflow "plan"    │
│ status: plan-ready ──┼───── plan-ready ──────▶│ agent: plan-agent  │
└──────────────────────┘                        └────────────────────┘

┌──────────────────────┐    pickup_statuses     ┌────────────────────┐
│ Ticket ASE-201       │                        │ Workflow "implement"│
│ status: impl-ready ──┼───── impl-ready ──────▶│ agent: coder-agent │
└──────────────────────┘                        └────────────────────┘
```

### Ticket 上的 workflow_id 字段

Ticket 表上有 `workflow_id` 字段，但它是**在 dispatch 时由 Scheduler 回写**的，不是提前指定的：

```go
// scheduler.go 第 473-477 行
claimedTickets, _ := tx.Ticket.Update().
    Where(claimPredicates...).
    SetCurrentRunID(runItem.ID).
    SetWorkflowID(workflow.ID).     // ← dispatch 时回写
    SetTargetMachineID(machine.ID).
    Save(ctx)
```

它是结果记录，不是调度输入。

### Scheduler Tick 完整流程

```go
// scheduler.go → RunTick()
func (s *Scheduler) RunTick(ctx context.Context) (TickReport, error) {
    // 1. 运行 scheduled jobs（定时创建 ticket）
    s.scheduledJobs.RunDue(ctx)

    // 2. 遍历所有活跃的 Workflow
    for _, workflow := range workflows {
        // 3. 查找该 Workflow 的候选 ticket（按 pickup_statuses 匹配）
        candidates := query(
            projectID = workflow.ProjectID,
            statusID in workflow.PickupStatuses,
            currentRunID = nil,          // 没有正在跑的 run
            retryPaused = false,
            nextRetryAt <= now,
        )
        // 4. 按优先级和创建时间排序
        sortTicketsByPriorityAndAge(candidates)
        // 5. 逐个尝试 dispatch
        for _, candidate := range candidates {
            if isTicketBlocked(candidate) { continue }  // 依赖未完成
            tryDispatch(workflow, candidate)              // 检查并发 → 创建 Run → 认领
        }
    }
}
```

### Ticket 依赖检查

```go
// scheduler.go 第 534-574 行
func (s *Scheduler) isTicketBlocked(ctx context.Context, ticketID uuid.UUID) (bool, error) {
    dependencies := query(
        targetTicketID = ticketID,
        type = "blocks",
    )
    for _, dep := range dependencies {
        if !isDependencyResolved(dep.SourceTicket) {
            return true, nil  // 有未完成的依赖，blocked
        }
    }
    return false, nil
}

func isDependencyResolved(ticket) bool {
    return ticket.CompletedAt != nil || ticket.Status.Stage.IsTerminal()
}
```

---

## 10. 关键文件索引

### Provider 层

| 文件 | 职责 |
|---|---|
| `internal/provider/claudecode.go` | 定义 Provider 层接口和数据类型（ClaudeCodeSession, ClaudeCodeAdapter, ClaudeCodeEvent 等） |

### Orchestrator 路径

| 文件 | 职责 |
|---|---|
| `internal/orchestrator/agent_adapter.go` | 适配器接口 + 注册表 + 编排器事件类型定义 |
| `internal/orchestrator/agent_adapter_claudecode.go` | Claude Code 适配器实现 + 事件桥接（439 行） |
| `internal/orchestrator/agent_adapter_codex.go` | Codex 适配器实现 |
| `internal/orchestrator/agent_adapter_gemini.go` | Gemini 适配器实现 |
| `internal/orchestrator/runtime_execution_slice.go` | 主执行循环 + 多轮调度（483 行） |
| `internal/orchestrator/runtime_runner.go` | 执行状态加载 + continuation prompt 构建 |
| `internal/orchestrator/runtime_workspace_preparation_slice.go` | Developer instructions 构建 + workspace 准备 |
| `internal/orchestrator/runtime_snapshot_materializer.go` | Runtime snapshot（skills/harness）物化到 workspace |
| `internal/orchestrator/runtime_instruction_hub.go` | 多 repo CLAUDE.md/AGENTS.md 聚合 |
| `internal/orchestrator/scheduler.go` | Ticket 调度 + 并发控制 + 依赖检查（656 行） |
| `internal/orchestrator/run_completion_summary.go` | Run 完成后的摘要生成 |

### Infrastructure 层

| 文件 | 职责 |
|---|---|
| `internal/infra/adapter/claudecode/adapter.go` | 进程管理 + NDJSON I/O（461 行） |
| `internal/infra/workspace/layout.go` | Workspace 路径布局（TicketWorkspacePath 等） |
| `internal/infra/workspace/manager.go` | 本地 workspace 准备（git clone/checkout） |
| `internal/infra/workspace/remote_manager.go` | 远程机器 workspace 准备 |

### ProjectAI / Chat 路径

| 文件 | 职责 |
|---|---|
| `internal/chat/project_conversation_service.go` | ProjectConversationService 定义 + 构造函数 |
| `internal/chat/project_conversation_runtime.go` | StartTurn / RespondInterrupt / prompt 构建（974 行） |
| `internal/chat/runtime.go` | Runtime 接口 + compositeRuntime |
| `internal/chat/runtime_claude.go` | ClaudeRuntime 实现（1010 行） |
| `internal/chat/runtime_codex.go` | CodexRuntime 实现 |
| `internal/chat/project_conversation_runtime_manager.go` | 运行时生命周期管理 |

### HTTP API 层

| 文件 | 职责 |
|---|---|
| `internal/httpapi/chat_api_project_conversation.go` | ProjectAI HTTP 路由（1281 行） |
| `internal/httpapi/agent_platform_api.go` | Agent Platform API（ticket CRUD、依赖、评论等） |

### 前端

| 文件 | 职责 |
|---|---|
| `web/src/lib/features/chat/project-conversation-controller-actions.ts` | 前端消息排队 + 发送 |
| `web/src/lib/api/chat.ts` | API 调用封装 |

### 数据模型（Ent Schema）

| 文件 | 关键字段 |
|---|---|
| `ent/schema/workflow.go` | `agent_id`, `max_concurrent`, `pickup_statuses`, `finish_statuses` |
| `ent/schema/ticket.go` | `workflow_id`（dispatch 时回写）, `status_id`, `current_run_id` |
| `ent/schema/agent.go` | `provider_id`, `project_id`, `runtime_control_state` |
| `ent/schema/agentprovider.go` | `max_parallel_runs`, `cli_command`, `adapter_type`, `model_name` |
| `ent/schema/project.go` | `max_concurrent_agents` |

### Agent Platform

| 文件 | 职责 |
|---|---|
| `internal/agentplatform/service.go` | Token 签发 + 验证 + 权限 scope 定义 |
| `internal/domain/agentplatform/contracts.go` | BuildRuntimeEnvironment / BuildCapabilityContract |

---

## 附录：核心数据流总图

```
                    ┌─────────────────────┐
                    │     Web UI 用户      │
                    │  (Svelte 前端)       │
                    └─────────┬───────────┘
                              │ HTTP POST / SSE
                              ▼
              ┌───────────────────────────────────┐
              │           HTTP API Layer           │
              │  (chat_api_project_conversation.go)│
              │  (agent_platform_api.go)           │
              └───────────────┬───────────────────┘
                              │
              ┌───────────────┼───────────────┐
              ▼                               ▼
┌──────────────────────┐        ┌──────────────────────┐
│  ProjectConversation │        │    Orchestrator       │
│  Service (ProjectAI) │        │  Scheduler + Launcher │
│                      │        │                       │
│  用户对话驱动         │        │  定时器 tick 驱动      │
│  chat.Runtime 接口   │        │  agentAdapter 接口    │
└──────────┬───────────┘        └──────────┬───────────┘
           │                               │
           │     ┌─────────────────────┐   │
           └────▶│  infra/adapter/     │◀──┘
                 │  claudecode/        │
                 │  codex/             │
                 │                     │
                 │  子进程启动 + NDJSON │
                 └─────────┬───────────┘
                           │ spawn
           ┌───────────────┼───────────────┐
           ▼               ▼               ▼
    ┌────────────┐  ┌────────────┐  ┌────────────┐
    │ Claude Code│  │   Codex    │  │  Gemini    │
    │ CLI 子进程  │  │ CLI 子进程  │  │ CLI 子进程  │
    └────────────┘  └────────────┘  └────────────┘
```
