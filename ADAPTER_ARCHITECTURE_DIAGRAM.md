# OpenASE Adapter Architecture - Visual Diagrams

## 1. Adapter Type Definition Layers

```
┌─────────────────────────────────────────────────────────────────┐
│                     Database Schema Layer                        │
│            (ent/schema/agentprovider.go)                         │
├─────────────────────────────────────────────────────────────────┤
│  Enum Values: "claude-code-cli", "codex-app-server",            │
│               "gemini-cli", "custom"                             │
│  (Auto-migrated to database)                                    │
└──────────────────────────┬──────────────────────────────────────┘
                           │
                           │ go generate ./ent
                           ▼
┌─────────────────────────────────────────────────────────────────┐
│                 Ent Generated Layer                              │
│       (ent/agentprovider/agentprovider.go)                       │
├─────────────────────────────────────────────────────────────────┤
│  type AdapterType string                                         │
│  const (                                                         │
│    AdapterTypeClaudeCodeCli  = "claude-code-cli"                │
│    AdapterTypeCodexAppServer = "codex-app-server"               │
│    AdapterTypeGeminiCli      = "gemini-cli"                     │
│    AdapterTypeCustom         = "custom"                          │
│  )                                                               │
│  + AdapterTypeValidator(at AdapterType) error                   │
└──────────────────────────┬──────────────────────────────────────┘
                           │
                           │ Imported by
                           ▼
┌─────────────────────────────────────────────────────────────────┐
│                  Domain Catalog Layer                            │
│     (internal/domain/catalog/enums.go)                           │
├─────────────────────────────────────────────────────────────────┤
│  type AgentProviderAdapterType string                            │
│  const (                                                         │
│    AgentProviderAdapterTypeClaudeCodeCLI  = "claude-code-cli"  │
│    AgentProviderAdapterTypeCodexAppServer = "codex-app-server" │
│    AgentProviderAdapterTypeGeminiCLI      = "gemini-cli"       │
│    AgentProviderAdapterTypeCustom         = "custom"            │
│  )                                                               │
│  + (s AgentProviderAdapterType) IsValid() bool                  │
└─────────────────────────────────────────────────────────────────┘
```

**Key Point**: String values must match across all three layers!

---

## 2. Orchestrator Adapter Registry Pattern

```
┌──────────────────────────────────────────────────────────────────┐
│                  At Application Startup                           │
│           (internal/app/app.go line 256-268)                      │
└──────────────────────────────────────────────────────────────────┘
                           │
                           ▼
                  ┌─────────────────┐
                  │ New Adapters:   │
                  ├─────────────────┤
                  │ Claude          │
                  │ Codex           │
                  │ Gemini          │
                  │ (if present)    │
                  └────────┬────────┘
                           │
                           ▼
┌──────────────────────────────────────────────────────────────────┐
│         newDefaultAgentAdapterRegistry()                          │
├──────────────────────────────────────────────────────────────────┤
│                                                                  │
│  adapters: map[entagentprovider.AdapterType]agentAdapter        │
│  ┌─────────────────────────┬──────────────────────────────┐     │
│  │ Key (AdapterType)       │ Value (agentAdapter)         │     │
│  ├─────────────────────────┼──────────────────────────────┤     │
│  │ AdapterTypeClaudeCodeCli│ &claudeCodeAgentAdapter{}    │     │
│  ├─────────────────────────┼──────────────────────────────┤     │
│  │ AdapterTypeCodexAppSrvr │ &codexAgentAdapter{}         │     │
│  ├─────────────────────────┼──────────────────────────────┤     │
│  │ AdapterTypeGeminiCli    │ &geminiAgentAdapter{}        │     │
│  └─────────────────────────┴──────────────────────────────┘     │
│                                                                  │
└──────────────────────────┬───────────────────────────────────────┘
                           │
                           │ adapterFor(adapterType)
                           ▼
                   ┌───────────────┐
                   │ agentAdapter  │
                   │  interface    │
                   └───────────────┘
```

---

## 3. Runtime Selection and Execution Flow

```
┌────────────────────────────────────────────────────────────────────┐
│  Chat Service Receives Message                                     │
│  (internal/chat/service.go)                                        │
└─────────────────────────┬──────────────────────────────────────────┘
                          │
                          ▼
          ┌─────────────────────────────────┐
          │ compositeRuntime.StartTurn()    │
          │ (iterates through runtimes)     │
          └─────────────────────────────────┘
                          │
         ┌────────────────┼────────────────┐
         ▼                ▼                ▼
    ┌─────────┐      ┌─────────┐      ┌─────────┐
    │ Claude  │      │ Codex   │      │ Gemini  │
    │ Runtime │      │ Runtime │      │ Runtime │
    └────┬────┘      └────┬────┘      └────┬────┘
         │                │                │
         └────────────────┼────────────────┘
                          │
                          ▼
          ┌─────────────────────────────────────┐
          │ For each runtime, call Supports()   │
          │ (checks provider.AdapterType)       │
          └──────────┬──────────────────────────┘
                     │
          ┌──────────▼──────────┐
          │ Match Found?        │
          └──────────┬──────────┘
                     │
          ┌──────────┴──────────┐
          │ YES                 │
          ▼                     │
    ┌──────────────┐            │
    │ Call         │            │
    │ runtime.     │            │
    │ StartTurn()  │            │
    └──────┬───────┘            │
           │                    │
           ▼                    │
    ┌──────────────┐            │
    │ Runtime      │            │
    │ instantiates │            │
    │ Session      │            │
    └──────────────┘            │
                                │
                          NO    │
                                ▼
                        ┌───────────────┐
                        │ Return Error: │
                        │ ErrProvider   │
                        │ Unsupported   │
                        └───────────────┘
```

---

## 4. Session Creation Pipeline (Claude Code Example)

```
┌─────────────────────────────────────────────────────────────┐
│ Orchestrator: claudeCodeAgentAdapter.Start()               │
│ (internal/orchestrator/agent_adapter_claudecode.go)        │
└────────────────────┬────────────────────────────────────────┘
                     │
                     │ 1. Receives agentSessionStartSpec
                     │    - ProcessManager
                     │    - WorkingDirectory
                     │    - Model
                     │    - PermissionProfile
                     │    - ReasoningEffort
                     │
                     ▼
          ┌──────────────────────┐
          │ Build Args:          │
          │ - --permission-mode  │
          │ - --model            │
          │ - --effort           │
          └──────────┬───────────┘
                     │
                     ▼
          ┌──────────────────────────────────────────┐
          │ provider.NewClaudeCodeSessionSpec()      │
          │ (Creates provider-level session spec)    │
          └──────────┬───────────────────────────────┘
                     │
                     ▼
┌──────────────────────────────────────────────────────────────┐
│ Infrastructure: claudecode.NewAdapter()                     │
│ (internal/infra/adapter/claudecode/adapter.go)              │
├──────────────────────────────────────────────────────────────┤
│ 1. Adapter.Start(ctx, sessionSpec)                          │
│ 2. buildProcessSpec()                                        │
│    - Add --verbose, --output-format stream-json             │
│    - Add --input-format stream-json                         │
│ 3. processManager.Start() — spawns process                  │
│ 4. session.startReaders()                                    │
│    - goroutine: readStdout()                                 │
│    - goroutine: readStderr()                                 │
│ 5. Returns provider.ClaudeCodeSession                       │
└──────────────────────────────────────────────────────────────┘
                     │
                     ▼
          ┌──────────────────────────────┐
          │ newClaudeCodeAgentSession()  │
          │ (Wraps in orchestrator layer)│
          │ - Session bridging           │
          │ - Event mapping              │
          └──────────────────────────────┘
                     │
                     ▼
          ┌──────────────────────────────┐
          │ Return agentSession to       │
          │ orchestrator caller          │
          └──────────────────────────────┘
```

---

## 5. Adapter Type Validation Points

```
VALIDATION POINT 1: Database Write
┌─────────────────────────────────────────┐
│ AgentProvider Create/Update              │
│ (Uses Ent generated AdapterTypeValidator)│
├─────────────────────────────────────────┤
│ Validates: "claude-code-cli",           │
│            "codex-app-server",          │
│            "gemini-cli",                │
│            "custom"                     │
└─────────────────────────────────────────┘
           │
           └──► Valid? ──► Stored in DB
                Invalid? ──► Error

VALIDATION POINT 2: Domain Layer Check
┌─────────────────────────────────────────┐
│ catalogdomain.AgentProviderAdapterType   │
│ .IsValid()                              │
├─────────────────────────────────────────┤
│ Used in business logic validation       │
│ (e.g., when querying from DB)           │
└─────────────────────────────────────────┘
           │
           └──► Valid? ──► Proceed
                Invalid? ──► Handle error

VALIDATION POINT 3: Runtime Selection
┌─────────────────────────────────────────┐
│ compositeRuntime.StartTurn()             │
│ Checks: runtime.Supports()               │
├─────────────────────────────────────────┤
│ Queries each runtime:                   │
│ - ClaudeRuntime.Supports()              │
│ - CodexRuntime.Supports()               │
│ - GeminiRuntime.Supports()              │
└─────────────────────────────────────────┘
           │
           └──► Match? ──► Execute
                No match? ──► ErrProviderUnsupported

VALIDATION POINT 4: Registry Lookup
┌─────────────────────────────────────────┐
│ agentAdapterRegistry.adapterFor()        │
│ (Orchestrator layer)                    │
├─────────────────────────────────────────┤
│ Looks up by entagentprovider.AdapterType│
└─────────────────────────────────────────┘
           │
           └──► Found? ──► Return adapter
                Not found? ──► Error
```

---

## 6. Adding Internal Adapter Type - Implementation Order

```
STEP 1: Schema
┌─────────────────────────────────┐
│ ent/schema/agentprovider.go    │
│ Add "claudecode-internal",     │
│     "codex-internal" to enum   │
└──────────────┬──────────────────┘
               │
               ▼
STEP 2: Code Generation
┌─────────────────────────────────┐
│ go generate ./ent               │
│ Updates:                        │
│ ent/agentprovider/agentprovider.go
└──────────────┬──────────────────┘
               │
               ▼
STEP 3: Domain Enum
┌──────────────────────────────────────┐
│ internal/domain/catalog/enums.go    │
│ Add new const values                │
│ Update IsValid() switch            │
└──────────────┬───────────────────────┘
               │
               ▼
STEP 4: Orchestrator Registry
┌──────────────────────────────────────┐
│ internal/orchestrator/              │
│ agent_adapter.go                    │
│ Add to map:                         │
│ AdapterTypeClaudeCodeInternal ->    │
│   claudeCodeAgentAdapter{}          │
│ AdapterTypeCodexInternal ->         │
│   codexAgentAdapter{}               │
└──────────────┬───────────────────────┘
               │
               ▼
STEP 5: Runtime Support Methods
┌──────────────────────────────────────┐
│ internal/chat/runtime_claude.go     │
│ Update Supports() to check BOTH     │
│ - AdapterTypeClaudeCodeCLI          │
│ - AdapterTypeClaudeCodeInternal     │
│                                    │
│ internal/chat/runtime_codex.go     │
│ Update Supports() to check BOTH    │
│ - AdapterTypeCodexAppServer        │
│ - AdapterTypeCodexInternal         │
└──────────────┬───────────────────────┘
               │
               ▼
STEP 6: Service Selection Logic
┌──────────────────────────────────────┐
│ internal/chat/service.go            │
│ Update switch statements that       │
│ handle adapter-specific logic       │
│ (e.g., providerResumeContract)      │
└──────────────────────────────────────┘
```

---

## 7. Request Routing Example

```
USER REQUEST: Start chat with agent provider

┌────────────────────────────────────────┐
│ Chat Service                           │
│ input.Provider.AdapterType = "codex-app-server"
└──────────┬─────────────────────────────┘
           │
           ▼
┌────────────────────────────────────────┐
│ compositeRuntime.StartTurn()           │
│ Iterate: [ClaudeRuntime, CodexRuntime,│
│           GeminiRuntime]               │
└──────────┬─────────────────────────────┘
           │
           ├─► ClaudeRuntime.Supports()
           │   ├─ Check: AdapterType == 
           │   │         "claude-code-cli"?
           │   └─ ❌ NO → continue
           │
           ├─► CodexRuntime.Supports()
           │   ├─ Check: AdapterType ==
           │   │         "codex-app-server"?
           │   └─ ✅ YES → call StartTurn()
           │
           └─► (GeminiRuntime not called)
                
┌────────────────────────────────────────┐
│ CodexRuntime.StartTurn()               │
│ internal/chat/runtime_codex.go         │
└──────────┬─────────────────────────────┘
           │
           ▼
┌────────────────────────────────────────┐
│ Codex Infrastructure Adapter           │
│ internal/infra/adapter/codex/adapter.go│
│ Starts process, sends JSON-RPC messages
└──────────┬─────────────────────────────┘
           │
           ▼
┌────────────────────────────────────────┐
│ Process Manager                        │
│ Spawns: codex app-server --listen ... │
└────────────────────────────────────────┘
```

---

## 8. File Modification Summary for Internal Types

```
MUST MODIFY:
├── ent/schema/agentprovider.go
│   └─ Add enum values
├── internal/domain/catalog/enums.go
│   ├─ Add const declarations
│   └─ Update IsValid() method
├── internal/orchestrator/agent_adapter.go
│   └─ Update registry map in newDefaultAgentAdapterRegistry()
├── internal/chat/runtime_claude.go
│   └─ Update Supports() method
├── internal/chat/runtime_codex.go
│   └─ Update Supports() method
└── internal/chat/service.go
    └─ Update switch statements handling adapter types

AUTO-GENERATED (by go generate):
├── ent/agentprovider/agentprovider.go
│   ├─ New AdapterType constants
│   └─ Updated AdapterTypeValidator()
└── ent/schema files
    └─ SQL migration (if migration system active)

NO CHANGES NEEDED:
├── internal/infra/adapter/claudecode/adapter.go
│   └─ Can reuse existing implementation
├── internal/infra/adapter/codex/adapter.go
│   └─ Can reuse existing implementation
└── Internal orchestrator adapters
    └─ Can reuse existing implementations
```

