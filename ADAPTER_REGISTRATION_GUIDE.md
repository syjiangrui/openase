# OpenASE Agent Adapter Registration System - Comprehensive Analysis

## Overview
The OpenASE codebase uses an adapter pattern to support multiple agent provider types (Claude Code CLI, Codex App Server, Gemini CLI). This document provides a complete understanding of how adapters are registered and how adapter types are defined.

---

## 1. AdapterType Definition

### Database Schema (ent/schema/agentprovider.go)
The adapter type is defined as an enum field in the Ent schema:

```go
field.Enum("adapter_type").
    Values("claude-code-cli", "codex-app-server", "gemini-cli", "custom"),
```

### Generated Enum Constants (ent/agentprovider/agentprovider.go)
Ent code generation produces the following constants:

```go
type AdapterType string

const (
    AdapterTypeClaudeCodeCli  AdapterType = "claude-code-cli"
    AdapterTypeCodexAppServer AdapterType = "codex-app-server"
    AdapterTypeGeminiCli      AdapterType = "gemini-cli"
    AdapterTypeCustom         AdapterType = "custom"
)

func AdapterTypeValidator(at AdapterType) error {
    switch at {
    case AdapterTypeClaudeCodeCli, AdapterTypeCodexAppServer, AdapterTypeGeminiCli, AdapterTypeCustom:
        return nil
    default:
        return fmt.Errorf("agentprovider: invalid enum value for adapter_type field: %q", at)
    }
}
```

### Domain Layer (internal/domain/catalog/enums.go)
The catalog domain layer defines a mirrored enum type:

```go
type AgentProviderAdapterType string

const (
    DefaultAgentProviderModelTemperature   float64 = 0
    DefaultAgentProviderModelMaxTokens             = 16384
    DefaultAgentProviderMaxParallelRuns            = 0
    DefaultAgentProviderCostPerInputToken  float64 = 0
    DefaultAgentProviderCostPerOutputToken float64 = 0

    AgentProviderAdapterTypeClaudeCodeCLI  AgentProviderAdapterType = "claude-code-cli"
    AgentProviderAdapterTypeCodexAppServer AgentProviderAdapterType = "codex-app-server"
    AgentProviderAdapterTypeGeminiCLI      AgentProviderAdapterType = "gemini-cli"
    AgentProviderAdapterTypeCustom         AgentProviderAdapterType = "custom"
)

func (s AgentProviderAdapterType) String() string {
    return string(s)
}

func (s AgentProviderAdapterType) IsValid() bool {
    switch s {
    case AgentProviderAdapterTypeClaudeCodeCLI, AgentProviderAdapterTypeCodexAppServer, AgentProviderAdapterTypeGeminiCLI, AgentProviderAdapterTypeCustom:
        return true
    default:
        return false
    }
}
```

---

## 2. Orchestrator Adapter Registry

### Core Adapter Interface (internal/orchestrator/agent_adapter.go)

```go
type agentAdapter interface {
    Start(context.Context, agentSessionStartSpec) (agentSession, error)
    Resume(context.Context, agentSessionResumeSpec) (agentSession, error)
}
```

### Registry Implementation (internal/orchestrator/agent_adapter.go)

```go
type agentAdapterRegistry struct {
    adapters map[entagentprovider.AdapterType]agentAdapter
}

func newDefaultAgentAdapterRegistry() *agentAdapterRegistry {
    return &agentAdapterRegistry{
        adapters: map[entagentprovider.AdapterType]agentAdapter{
            entagentprovider.AdapterTypeCodexAppServer: codexAgentAdapter{},
            entagentprovider.AdapterTypeClaudeCodeCli:  claudeCodeAgentAdapter{},
            entagentprovider.AdapterTypeGeminiCli:      geminiAgentAdapter{},
        },
    }
}

func (r *agentAdapterRegistry) adapterFor(adapterType entagentprovider.AdapterType) (agentAdapter, error) {
    if r == nil || len(r.adapters) == 0 {
        return nil, fmt.Errorf("agent adapter registry is empty")
    }
    adapter, ok := r.adapters[adapterType]
    if !ok || adapter == nil {
        return nil, fmt.Errorf("no orchestrator agent adapter registered for %s", adapterType)
    }
    return adapter, nil
}
```

### Key Map Structure
- **Key Type**: `entagentprovider.AdapterType` (the Ent-generated enum)
- **Value Type**: `agentAdapter` (interface with `Start` and `Resume` methods)
- **Current Entries**:
  1. `AdapterTypeCodexAppServer` → `codexAgentAdapter{}`
  2. `AdapterTypeClaudeCodeCli` → `claudeCodeAgentAdapter{}`
  3. `AdapterTypeGeminiCli` → `geminiAgentAdapter{}`

---

## 3. Orchestrator Adapter Implementations

### Claude Code Adapter (internal/orchestrator/agent_adapter_claudecode.go)

```go
type claudeCodeAgentAdapter struct{}

func (claudeCodeAgentAdapter) Start(ctx context.Context, spec agentSessionStartSpec) (agentSession, error) {
    if spec.ProcessManager == nil {
        return nil, fmt.Errorf("claude code process manager must not be nil")
    }
    // ... builds baseArgs, modifies based on permission profile, model, reasoning effort
    sessionSpec, err := provider.NewClaudeCodeSessionSpec(...)
    session, err := claudecode.NewAdapter(spec.ProcessManager).Start(ctx, sessionSpec)
    return newClaudeCodeAgentSession(session), nil
}

func (claudeCodeAgentAdapter) Resume(ctx context.Context, spec agentSessionResumeSpec) (agentSession, error) {
    // Similar to Start but uses ParseClaudeCodeSessionID for resuming
}
```

**Key Features**:
- Supports resuming sessions across processes
- Handles `--permission-mode`, `--model`, and `--effort` arguments
- Wraps provider.ClaudeCodeSession in claudeCodeAgentSession for bridging

### Codex Adapter (internal/orchestrator/agent_adapter_codex.go)

```go
type codexAgentAdapter struct{}

func (codexAgentAdapter) Start(ctx context.Context, spec agentSessionStartSpec) (agentSession, error) {
    if spec.ProcessManager == nil {
        return nil, fmt.Errorf("codex process manager must not be nil")
    }
    adapter, err := codex.NewAdapter(codex.AdapterOptions{ProcessManager: spec.ProcessManager})
    session, err := adapter.Start(ctx, codex.StartRequest{...})
    return newCodexAgentSession(session), nil
}

func (codexAgentAdapter) Resume(_ context.Context, spec agentSessionResumeSpec) (agentSession, error) {
    return nil, unsupportedAgentAdapter{reason: "Codex app-server sessions cannot be resumed across orchestrator processes"}.unsupportedError("resume")
}
```

**Key Features**:
- Does NOT support resuming sessions
- Uses `codex.AdapterOptions` for initialization
- Configures approval policy and sandbox mode based on permission profile

### Gemini Adapter (internal/orchestrator/agent_adapter_gemini.go)

```go
type geminiAgentAdapter struct{}

func (geminiAgentAdapter) Start(_ context.Context, spec agentSessionStartSpec) (agentSession, error) {
    if spec.ProcessManager == nil {
        return nil, fmt.Errorf("gemini process manager must not be nil")
    }
    return newGeminiAgentSession(spec), nil
}

func (geminiAgentAdapter) Resume(_ context.Context, _ agentSessionResumeSpec) (agentSession, error) {
    return nil, unsupportedAgentAdapter{
        adapterType: entagentprovider.AdapterTypeGeminiCli,
        reason:      "Gemini CLI sessions cannot be resumed across orchestrator processes because conversation history is kept in memory",
    }.unsupportedError("resume")
}
```

**Key Features**:
- Does NOT support resuming sessions (history in memory)
- Creates a synthetic session ID with UUID

---

## 4. Infrastructure Layer Adapters

### Claude Code Adapter (internal/infra/adapter/claudecode/adapter.go)

```go
type Adapter struct {
    processManager provider.AgentCLIProcessManager
    logger         *slog.Logger
}

func NewAdapter(processManager provider.AgentCLIProcessManager) provider.ClaudeCodeAdapter {
    return &Adapter{
        processManager: processManager,
        logger:         logging.WithComponent(nil, claudeCodeAdapterComponent),
    }
}

func (a *Adapter) Start(ctx context.Context, spec provider.ClaudeCodeSessionSpec) (provider.ClaudeCodeSession, error) {
    processSpec, err := buildProcessSpec(spec)
    process, err := a.processManager.Start(ctx, processSpec)
    session := &session{
        process: process,
        events:  make(chan provider.ClaudeCodeEvent, 64),
        errors:  make(chan error, 64),
        done:    make(chan struct{}),
        logger:  a.logger,
    }
    session.startReaders()
    return session, nil
}
```

**Key Responsibilities**:
- Builds process spec from session spec
- Manages stdout/stderr reading
- Bridges CLI process to internal event model

### Codex Adapter (internal/infra/adapter/codex/adapter.go)

```go
type Adapter struct {
    processManager provider.AgentCLIProcessManager
    logger         *slog.Logger
}

type StartRequest struct {
    Process    provider.AgentCLIProcessSpec
    Initialize InitializeParams
    Thread     ThreadStartParams
    Turn       TurnConfig
}

func NewAdapter(opts AdapterOptions) (*Adapter, error) {
    return &Adapter{
        processManager: opts.ProcessManager,
        logger:         logging.WithComponent(nil, codexAdapterComponent),
    }, nil
}

func (a *Adapter) Start(ctx context.Context, req StartRequest) (*Session, error) {
    // Starts process, sends initialize message, sends thread message, sends turn message
    // Returns *Session with event channel
}
```

**Key Differences from Claude Code**:
- Uses JSON-RPC protocol over stdio
- Sends handshake messages (initialize, thread, turn)
- More complex session management

---

## 5. Chat Runtime Layer

### Runtime Interface (internal/chat/runtime.go)

```go
type Runtime interface {
    Supports(catalogdomain.AgentProvider) bool
    StartTurn(context.Context, RuntimeTurnInput) (TurnStream, error)
    CloseSession(SessionID) bool
}
```

### Composite Runtime Pattern (internal/chat/runtime.go)

```go
func NewRuntime(runtimes ...Runtime) Runtime {
    filtered := make([]Runtime, 0, len(runtimes))
    for _, runtime := range runtimes {
        if runtime != nil {
            filtered = append(filtered, runtime)
        }
    }

    switch len(filtered) {
    case 0:
        return nil
    case 1:
        return filtered[0]
    default:
        return &compositeRuntime{runtimes: filtered}
    }
}

type compositeRuntime struct {
    runtimes []Runtime
}

func (r *compositeRuntime) Supports(providerItem catalogdomain.AgentProvider) bool {
    for _, runtime := range r.runtimes {
        if runtime.Supports(providerItem) {
            return true
        }
    }
    return false
}

func (r *compositeRuntime) StartTurn(ctx context.Context, input RuntimeTurnInput) (TurnStream, error) {
    for _, runtime := range r.runtimes {
        if !runtime.Supports(input.Provider) {
            continue
        }
        return runtime.StartTurn(ctx, input)
    }
    return TurnStream{}, fmt.Errorf("%w: %s", ErrProviderUnsupported, input.Provider.AdapterType)
}
```

### Runtime Implementations

#### Claude Runtime (internal/chat/runtime_claude.go)

```go
type ClaudeRuntime struct {
    adapter        provider.ClaudeCodeAdapter
    secretResolver RuntimeEnvironmentResolver
    activeSessions runtimeCancelRegistry
    nativeSessions claudeSessionRegistry
}

func NewClaudeRuntime(adapter provider.ClaudeCodeAdapter) *ClaudeRuntime {
    if adapter == nil {
        return nil
    }
    return &ClaudeRuntime{adapter: adapter}
}

func (r *ClaudeRuntime) Supports(providerItem catalogdomain.AgentProvider) bool {
    return r != nil &&
        r.adapter != nil &&
        providerItem.AdapterType == catalogdomain.AgentProviderAdapterTypeClaudeCodeCLI
}
```

#### Codex Runtime (internal/chat/runtime_codex.go)

```go
type CodexRuntime struct {
    adapter        *codexadapter.Adapter
    secretResolver RuntimeEnvironmentResolver
    mu             sync.Mutex
    sessions       map[SessionID]*codexRuntimeSession
}

func NewCodexRuntime(adapter *codexadapter.Adapter) *CodexRuntime {
    if adapter == nil {
        return nil
    }
    return &CodexRuntime{
        sessions: make(map[SessionID]*codexRuntimeSession),
    }
}
```

#### Gemini Runtime (internal/chat/runtime_gemini.go)

```go
func NewGeminiRuntime(processManager provider.AgentCLIProcessManager) *GeminiRuntime {
    if processManager == nil {
        return nil
    }
    return &GeminiRuntime{
        processManager: processManager,
    }
}
```

---

## 6. Instantiation Flow (internal/app/app.go)

```go
// Line 256-268: Runtime instantiation
codexRuntime := chatservice.NewCodexRuntime(codexRuntimeAdapter)
codexRuntime.ConfigureSecretResolver(chatSecretResolver)

claudeRuntime := chatservice.NewClaudeRuntime(claudecodeadapter.NewAdapter(chatProcessManager))
claudeRuntime.ConfigureSecretResolver(chatSecretResolver)

geminiRuntime := chatservice.NewGeminiRuntime(chatProcessManager)
geminiRuntime.ConfigureSecretResolver(chatSecretResolver)

chatSvc := chatservice.NewService(
    a.logger,
    chatservice.NewRuntime(
        claudeRuntime,
        codexRuntime,
        geminiRuntime,
    ),
    selectRuntimeChatCatalog(catalogPorts),
    ticketSvc,
    workflowSvc,
    ticketStatusSvc,
    provider.MustParseAbsolutePath(projectsRoot),
)
```

**Flow**:
1. Each concrete runtime is instantiated individually
2. Secret resolver is configured on each
3. All three are passed to `NewRuntime()` which creates a `compositeRuntime`
4. The composite runtime is passed to the chat service
5. When a chat turn starts, the composite runtime queries each child runtime's `Supports()` method to find a match

---

## 7. Adapter Type Selection Chain

```
AgentProvider.AdapterType (catalogdomain enum)
    ↓
switch statement in chat/runtime.go line 606
    ↓
routes to specific runtime (Claude, Codex, or Gemini)
    ↓
runtime.Supports() checks provider.AdapterType
    ↓
if true, calls runtime.StartTurn()
    ↓
runtime instantiates session using appropriate adapter
```

### Example for Claude Code:
```go
switch providerItem.AdapterType {
case catalogdomain.AgentProviderAdapterTypeClaudeCodeCLI:
    return true, "host_local"  // Can resume sessions
default:
    return false, "process_local"  // Cannot resume
}
```

---

## 8. Validation Points

### Database Schema Validation
- Ent validates during `Create/Update` operations
- Only allows: "claude-code-cli", "codex-app-server", "gemini-cli", "custom"

### Runtime Adapter Registry Lookup
- Returns error if adapter type not found in registry
- Error message: "no orchestrator agent adapter registered for {type}"

### Chat Service Selection
- Queries each runtime's `Supports()` method
- Returns `ErrProviderUnsupported` with adapter type if no match found
- Error: "provider unsupported: {adapter_type}"

---

## 9. Key Implementation Patterns

### 1. Dual AdapterType Definitions
- **Ent Layer** (`entagentprovider.AdapterType`): String-based enum for database
- **Domain Layer** (`catalogdomain.AgentProviderAdapterType`): Mirrored enum for business logic
- Both use identical string values for consistency

### 2. Registry Pattern
- Static `newDefaultAgentAdapterRegistry()` creates registry at startup
- Map-based lookup by adapter type
- No factory pattern; direct struct instantiation

### 3. Composite Runtime Pattern
- Multiple runtime implementations wrapped in composite
- Each runtime has independent `Supports()` method
- First matching runtime handles the request

### 4. Adapter Layering
- **Orchestrator Adapters**: Generic agent session management
- **Infrastructure Adapters**: CLI process management and protocol handling
- Orchestrator adapters use infrastructure adapters

### 5. CLI Command Resolution
- `provider.AgentCLIProcessSpec` contains command and args
- Infrastructure adapter builds full process spec with additional arguments
- Process manager executes the command

---

## 10. Data Flow for Adding New Adapter Type

To add support for internal versions (e.g., "claudecode-internal", "codex-internal"):

### Step 1: Schema Update
```go
// ent/schema/agentprovider.go
field.Enum("adapter_type").
    Values("claude-code-cli", "codex-app-server", "gemini-cli", "custom", 
           "claudecode-internal", "codex-internal"),
```

### Step 2: Enum Generation
- Run `go generate ./ent`
- Produces new constants in `ent/agentprovider/agentprovider.go`

### Step 3: Domain Enum Update
```go
// internal/domain/catalog/enums.go
const (
    AgentProviderAdapterTypeClaudeCodeCLI     AgentProviderAdapterType = "claude-code-cli"
    AgentProviderAdapterTypeCodexAppServer    AgentProviderAdapterType = "codex-app-server"
    AgentProviderAdapterTypeGeminiCLI         AgentProviderAdapterType = "gemini-cli"
    AgentProviderAdapterTypeCustom            AgentProviderAdapterType = "custom"
    AgentProviderAdapterTypeClaudeCodeInternal AgentProviderAdapterType = "claudecode-internal"
    AgentProviderAdapterTypeCodexInternal     AgentProviderAdapterType = "codex-internal"
)

func (s AgentProviderAdapterType) IsValid() bool {
    switch s {
    case AgentProviderAdapterTypeClaudeCodeCLI, 
         AgentProviderAdapterTypeCodexAppServer, 
         AgentProviderAdapterTypeGeminiCLI, 
         AgentProviderAdapterTypeCustom,
         AgentProviderAdapterTypeClaudeCodeInternal,
         AgentProviderAdapterTypeCodexInternal:
        return true
    default:
        return false
    }
}
```

### Step 4: Orchestrator Registry Update
```go
// internal/orchestrator/agent_adapter.go
func newDefaultAgentAdapterRegistry() *agentAdapterRegistry {
    return &agentAdapterRegistry{
        adapters: map[entagentprovider.AdapterType]agentAdapter{
            entagentprovider.AdapterTypeCodexAppServer: codexAgentAdapter{},
            entagentprovider.AdapterTypeClaudeCodeCli:  claudeCodeAgentAdapter{},
            entagentprovider.AdapterTypeCodexInternal:  codexAgentAdapter{},  // REUSE existing
            entagentprovider.AdapterTypeClaudeCodeCli:  claudeCodeAgentAdapter{},  // REUSE existing
            entagentprovider.AdapterTypeGeminiCli:      geminiAgentAdapter{},
        },
    }
}
```

### Step 5: Runtime Selection Update
```go
// internal/chat/runtime.go (runtimeProviderName function)
func runtimeProviderName(adapterType entagentprovider.AdapterType) string {
    switch adapterType {
    case entagentprovider.AdapterTypeClaudeCodeCli, entagentprovider.AdapterTypeClaudeCodeInternal:
        return "claude"
    case entagentprovider.AdapterTypeCodexAppServer, entagentprovider.AdapterTypeCodexInternal:
        return "codex"
    case entagentprovider.AdapterTypeGeminiCli:
        return "gemini"
    default:
        return "codex"
    }
}
```

### Step 6: Chat Service Selection Update
```go
// internal/chat/service.go
switch providerItem.AdapterType {
case catalogdomain.AgentProviderAdapterTypeClaudeCodeCLI,
     catalogdomain.AgentProviderAdapterTypeClaudeCodeInternal:
    return true, "host_local"
default:
    return false, "process_local"
}
```

### Step 7: Runtime Support Methods
```go
// internal/chat/runtime_claude.go
func (r *ClaudeRuntime) Supports(providerItem catalogdomain.AgentProvider) bool {
    return r != nil &&
        r.adapter != nil &&
        (providerItem.AdapterType == catalogdomain.AgentProviderAdapterTypeClaudeCodeCLI ||
         providerItem.AdapterType == catalogdomain.AgentProviderAdapterTypeClaudeCodeInternal)
}

// internal/chat/runtime_codex.go
func (r *CodexRuntime) Supports(providerItem catalogdomain.AgentProvider) bool {
    return r != nil &&
        (providerItem.AdapterType == catalogdomain.AgentProviderAdapterTypeCodexAppServer ||
         providerItem.AdapterType == catalogdomain.AgentProviderAdapterTypeCodexInternal)
}
```

---

## Summary

- **AdapterType is defined at multiple layers**: Ent schema, generated enums, domain enums
- **Adapters are registered in a static map** at startup
- **Runtime selection uses a composite pattern** with multiple runtimes checked sequentially
- **Internal versions can reuse existing adapters** since interfaces are identical
- **All validation is string-based** using the adapter_type enum values
- **CLI command execution is handled by infrastructure adapters** separate from orchestration adapters
