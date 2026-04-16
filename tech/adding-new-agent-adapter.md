# Adding a New Agent Adapter Type

This guide describes how to add a new agent adapter type to OpenASE, based on the
experience of adding `claudecode-internal`, `codex-internal`, and `codebuddy-cli`.
A new adapter type may reuse one of the existing adapter implementations
(Claude, Codex, Gemini) or introduce a completely new runtime (as `codebuddy-cli` did).

## Architecture Overview

OpenASE uses a four-layer architecture for agent execution:

```
Orchestrator / Chat Service
        |
  Agent Adapter  (protocol translation: adapter type -> NDJSON exchange)
        |
  Infrastructure  (process management, stdin/stdout pipes)
        |
  OS Process       (the actual CLI binary, e.g. claude, codex, gemini)
```

An **adapter type** (`adapter_type` enum) is the key that routes through all layers.
Adding a new adapter type means registering it in every layer that switches on this key.

## Checklist

Below is the complete list of files that need modification, grouped by layer.
The examples use a hypothetical adapter type `my-agent` backed by a CLI binary
called `my-agent-cli`.

---

### Layer 1: Database Schema & Generated Code

#### 1.1 Ent Schema — `ent/schema/agentprovider.go`

Add the new value to the `adapter_type` enum:

```go
field.Enum("adapter_type").
    Values("claude-code-cli", "codex-app-server", "gemini-cli", ..., "my-agent", "custom"),
```

#### 1.2 Regenerate Ent Code

```bash
go generate ./ent
```

This updates:
- `ent/agentprovider/agentprovider.go` — constants (`AdapterTypeMyAgent`) and validator
- `ent/migrate/schema.go` — migration enum list

Verify the generated constant name matches your expectations.

---

### Layer 2: Domain Layer

#### 2.1 Adapter Type Constant — `internal/domain/catalog/enums.go`

Add a new constant and update `IsValid()`:

```go
const (
    AgentProviderAdapterTypeMyAgent AgentProviderAdapterType = "my-agent"
)

func (s AgentProviderAdapterType) IsValid() bool {
    switch s {
    case ..., AgentProviderAdapterTypeMyAgent:
        return true
    }
}
```

#### 2.2 Adapter Type Parser — `internal/domain/catalog/agent_catalog.go`

Update the error message in `parseAgentProviderAdapterType()` to include
the new type in the allowed list.

#### 2.3 Provider Availability — `internal/domain/catalog/agent_provider_availability.go`

Two locations:

**`providerCLISnapshot()`** — Map the adapter type to the L4 monitoring snapshot
key. If the new agent shares a binary with an existing type, reuse its key:

```go
case AgentProviderAdapterTypeMyAgent:
    entryName = "my_agent"  // or "claude_code" / "codex" if sharing
```

**L4 bypass (optional)** — If the adapter uses a different binary than what the
machine monitor probes, add it to the internal bypass logic so that providers
with an explicit `cli_command` skip the L4 installed/auth/ready checks:

```go
func isInternalAdapterType(adapterType AgentProviderAdapterType) bool {
    switch adapterType {
    case ..., AgentProviderAdapterTypeMyAgent:
        return true
    }
}
```

#### 2.4 Capabilities — `internal/domain/catalog/agent_provider_capabilities.go`

If the adapter supports ephemeral chat (interactive project conversations),
add it to `adapterSupportsEphemeralChat()`:

```go
case AgentProviderAdapterTypeMyAgent:
    return true
```

#### 2.5 Secret Bindings — `internal/domain/catalog/provider_secret_bindings.go`

Map the adapter type to its required API key environment variable(s):

```go
case AgentProviderAdapterTypeMyAgent:
    return []string{"MY_AGENT_API_KEY"}
```

---

### Layer 3: Orchestrator & Chat Service

#### 3.1 Adapter Registry — `internal/orchestrator/agent_adapter.go`

Register the adapter implementation in `newDefaultAgentAdapterRegistry()`.
If the new adapter shares the NDJSON protocol with an existing adapter,
reuse its implementation:

```go
entagentprovider.AdapterTypeMyAgent: claudeCodeAgentAdapter{},
```

Also update `runtimeProviderName()` to return the correct provider name:

```go
case entagentprovider.AdapterTypeMyAgent:
    return "my-agent"
```

#### 3.2 Instruction Hub — `internal/orchestrator/runtime_instruction_hub.go`

Map the adapter type to its instruction file name (the file the orchestrator
reads from the project workspace to provide runtime instructions):

```go
case entagentprovider.AdapterTypeMyAgent:
    return "MY_AGENT.md", true
```

#### 3.3 Chat Runtime — `internal/chat/runtime_*.go`

**Option A: Reuse an existing runtime.** Add the adapter type to the `Supports()`
method of the appropriate runtime (ClaudeRuntime, CodexRuntime, GeminiRuntime):

```go
func (r *ClaudeRuntime) Supports(providerItem catalogdomain.AgentProvider) bool {
    return r != nil && r.adapter != nil &&
        (providerItem.AdapterType == catalogdomain.AgentProviderAdapterTypeClaudeCodeCLI ||
         providerItem.AdapterType == catalogdomain.AgentProviderAdapterTypeMyAgent)
}
```

**Option B: Create a new runtime.** If the adapter has a unique CLI protocol or
argument set, create a new `runtime_myagent.go` file implementing the `Runtime`
interface (and optionally `projectConversationInterruptRuntime` and
`projectConversationTurnStopRuntime`). See `runtime_codebuddy.go` for a complete
example of a standalone runtime that:

- Manages per-session CLI processes with stdin/stdout pipes
- Builds adapter-specific CLI args (`-p`, `--output-format stream-json`, `--resume`, etc.)
- Parses stream-json NDJSON from stdout and translates to `StreamEvent` types
- Supports interrupt response and turn stop
- Supports session anchoring for resume

#### 3.4 Runtime Manager — `internal/chat/project_conversation_runtime_manager.go`

Add the adapter type to the correct branch in the runtime instance creation switch:

```go
case catalogdomain.AgentProviderAdapterTypeMyAgent:
    // route to the correct runtime (claude/codex/gemini/custom)
```

#### 3.5 Session Resume — `internal/chat/service.go`

If the adapter supports session resumption (persistent conversations),
add it to the `host_local` case in `providerResumeContract()`:

```go
case catalogdomain.AgentProviderAdapterTypeMyAgent:
    return true, "host_local"
```

#### 3.6 Lifecycle — `internal/chat/project_conversation_lifecycle.go`

If the adapter uses Codex-style behavior (no anchor thread/turn IDs for
interrupt handling), add it to the skip condition. Otherwise no changes needed.

#### 3.7 Skill Resolution — `internal/workflow/skills.go`

Add the adapter type to the allow-list and map it to a skills directory:

```go
case "claude-code-cli":
    skillsDir = filepath.Join(workspace.String(), ".claude", "skills")
case "claudecode-internal":
    skillsDir = filepath.Join(workspace.String(), ".claude-internal", "skills")
case "codex-app-server":
    skillsDir = filepath.Join(workspace.String(), ".codex", "skills")
case "codex-internal":
    skillsDir = filepath.Join(workspace.String(), ".codex-internal", "skills")
case "codebuddy-cli":
    skillsDir = filepath.Join(workspace.String(), ".codebuddy", "skills")
case "my-agent":
    skillsDir = filepath.Join(workspace.String(), ".my-agent", "skills")
```

---

### Layer 4: Catalog Service

#### 4.1 Default CLI Command — `internal/service/catalog/agent_catalog.go`

Add the default binary name in `defaultAgentProviderCommand()`:

```go
case domain.AgentProviderAdapterTypeMyAgent:
    return "my-agent-cli", true
```

#### 4.2 CLI Args Normalization — `internal/service/catalog/agent_catalog.go`

If the adapter needs specific CLI args sanitization, add a case in
`normalizeAgentProviderCLIArgs()`:

```go
case domain.AgentProviderAdapterTypeMyAgent:
    return normalizeMyAgentCLIArgs(args)
```

---

### Layer 5: Frontend (Web UI)

#### 5.1 Type Definition — `web/src/lib/features/agents/types.ts`

Add to the `ProviderAdapterType` union:

```ts
export type ProviderAdapterType = '...' | 'my-agent' | 'custom'
```

#### 5.2 Dropdown Options — `web/src/lib/features/agents/provider-draft.ts`

Add a new option to `providerAdapterOptions`:

```ts
{ value: 'my-agent', get label() { return t('agents.providerAdapter.myAgent') } },
```

#### 5.3 Secret Binding Hints — `web/src/lib/features/agents/provider-secret-bindings.ts`

```ts
'my-agent': ['MY_AGENT_API_KEY'],
```

#### 5.4 Icons & Display Names — `web/src/lib/features/providers/adapter-icons.ts`

```ts
'my-agent': myAgentIcon,        // in adapterIcons
'my-agent': 'My Agent',         // in adapterNames
```

#### 5.5 Rate Limit Display — `web/src/lib/features/providers/rate-limit.ts`

If the adapter has rate limit information in the L4 snapshot, add the
adapter type to the relevant rate limit summarization branches.

#### 5.6 Onboarding Guide — `web/src/lib/features/onboarding/provider-guides.ts`

Either add `'my-agent'` to an existing guide's `adapterTypes` array,
or create a new guide entry with install/auth/verify steps.

#### 5.7 Onboarding Guide Data — `web/src/lib/features/onboarding/provider-guide-data.ts`

If creating a new guide, you must also:

1. Add the guide key to the `GuideKey` union type.
2. Add all `guideCopy` entries (title, docsUrl, docsLabel, recommendedModel,
   install, auth, verify, commonFixHints) with fallback strings:

```ts
export type GuideKey = '...' | 'my-agent'

// In guideCopy:
'my-agent.title': { fallback: 'My Agent' },
'my-agent.docsUrl': { fallback: 'https://...' },
// ...
```

#### 5.8 i18n Translations — `web/src/lib/i18n/locales/en.json` and `zh.json`

Add display labels:

```json
"agents.providerAdapter.myAgent": "My Agent"
```

---

## Environment & Process Considerations

### PATH in Child Processes

The CLI binary is launched via Go's `exec.Command`. When `spec.Environment`
is set (non-nil), Go **replaces** the inherited environment entirely with
`cmd.Env`. OpenASE sets `cmd.Env = append(os.Environ(), spec.Environment...)`,
so the parent's environment is preserved but `spec.Environment` entries can
**override** existing values (Go picks the last occurrence of a variable).

If the CLI uses a shebang like `#!/usr/bin/env node`, ensure the PATH
available to the OpenASE service includes the directory where `node` (or
whatever runtime) is installed.

**Common pitfall:** If the service is managed by launchd and sources a `.env`
file, ensure PATH values containing spaces are quoted:

```bash
# Wrong (PATH truncated at space):
export PATH=/foo:/Applications/Sublime Text.app/bin:/opt/homebrew/bin

# Correct:
export PATH="/foo:/Applications/Sublime Text.app/bin:/opt/homebrew/bin"
```

### L4 Machine Monitor Bypass

The machine monitor (L4) only probes official CLI tools. If the new adapter
type uses a different binary, the standard availability checks (installed,
auth_status, ready) will fail. Use the `isInternalAdapterType()` + explicit
`cli_command` bypass pattern to skip these checks.

---

## Quick Verification

After making all changes:

1. **Build:** `make build` — ensure no compilation errors.
2. **Ent generation:** `go generate ./ent` — if you modified the schema.
3. **Create a provider:** Use the web UI to create a provider with the new
   adapter type. Verify:
   - The dropdown shows the new option
   - The provider can be saved without validation errors
   - Availability shows as "available" (not "unsupported_adapter" or "cli_missing")
4. **Start a conversation:** Open a project AI chat with the new agent. Verify:
   - Skills are resolved without errors
   - The CLI process starts and communicates via NDJSON
   - No `env: <runtime>: No such file or directory` errors

## File Reference (Complete)

| # | File | Purpose |
|---|------|---------|
| 1 | `ent/schema/agentprovider.go` | DB enum definition |
| 2 | `ent/agentprovider/agentprovider.go` | Generated constants (auto) |
| 3 | `ent/migrate/schema.go` | Migration schema (auto) |
| 4 | `internal/domain/catalog/enums.go` | Domain adapter type constant |
| 5 | `internal/domain/catalog/agent_catalog.go` | Adapter type parser error message |
| 6 | `internal/domain/catalog/agent_provider_availability.go` | Availability checks & L4 bypass |
| 7 | `internal/domain/catalog/agent_provider_capabilities.go` | Ephemeral chat capability |
| 8 | `internal/domain/catalog/provider_secret_bindings.go` | Secret env var mapping |
| 9 | `internal/orchestrator/agent_adapter.go` | Adapter registry & provider name |
| 10 | `internal/orchestrator/runtime_instruction_hub.go` | Instruction file mapping |
| 11 | `internal/chat/runtime_*.go` | Runtime Supports() or new runtime file |
| 12 | `internal/chat/project_conversation_runtime_manager.go` | Runtime instance routing |
| 13 | `internal/chat/service.go` | Session resume contract |
| 14 | `internal/chat/project_conversation_lifecycle.go` | Interrupt anchor handling |
| 15 | `internal/workflow/skills.go` | Skill resolution & directory |
| 16 | `internal/service/catalog/agent_catalog.go` | Default command & args normalization |
| 17 | `web/src/lib/features/agents/types.ts` | TS type union |
| 18 | `web/src/lib/features/agents/provider-draft.ts` | Dropdown options |
| 19 | `web/src/lib/features/agents/provider-secret-bindings.ts` | Secret hints |
| 20 | `web/src/lib/features/providers/adapter-icons.ts` | Icons & display names |
| 21 | `web/src/lib/features/providers/rate-limit.ts` | Rate limit display |
| 22 | `web/src/lib/features/onboarding/provider-guides.ts` | Onboarding guide entry |
| 23 | `web/src/lib/features/onboarding/provider-guide-data.ts` | Guide key union & fallback copy |
| 24 | `web/src/lib/i18n/locales/en.json` | English translations |
| 25 | `web/src/lib/i18n/locales/zh.json` | Chinese translations |
