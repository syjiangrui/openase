# Changes Summary: Internal Adapter Support Implementation

## Quick Reference

This document provides a quick reference of all code changes made to support internal versions of Claude Code and Codex CLI adapters.

## Change 1: Database Schema
**File:** `ent/schema/agentprovider.go` (Line 20-21)

```diff
  field.Enum("adapter_type").
-     Values("claude-code-cli", "codex-app-server", "gemini-cli", "custom"),
+     Values("claude-code-cli", "codex-app-server", "gemini-cli", "claudecode-internal", "codex-internal", "custom"),
```

## Change 2: Ent-Generated Code
**File:** `ent/agentprovider/agentprovider.go` (Auto-generated)

**Constants Added:**
```go
AdapterTypeClaudecodeInternal AdapterType = "claudecode-internal"
AdapterTypeCodexInternal      AdapterType = "codex-internal"
```

**Validator Updated:**
```go
case AdapterTypeClaudeCodeCli, AdapterTypeCodexAppServer, AdapterTypeGeminiCli, AdapterTypeClaudecodeInternal, AdapterTypeCodexInternal, AdapterTypeCustom:
    return nil
```

## Change 3: Domain Catalog Enums
**File:** `internal/domain/catalog/enums.go` (Lines 134-151)

**Constants Added:**
```diff
  const (
      DefaultAgentProviderModelTemperature   float64 = 0
      ...
      AgentProviderAdapterTypeClaudeCodeCLI  AgentProviderAdapterType = "claude-code-cli"
      AgentProviderAdapterTypeCodexAppServer AgentProviderAdapterType = "codex-app-server"
      AgentProviderAdapterTypeGeminiCLI      AgentProviderAdapterType = "gemini-cli"
+     AgentProviderAdapterTypeClaudecodeInternal AgentProviderAdapterType = "claudecode-internal"
+     AgentProviderAdapterTypeCodexInternal      AgentProviderAdapterType = "codex-internal"
      AgentProviderAdapterTypeCustom         AgentProviderAdapterType = "custom"
  )
```

**Validator Updated:**
```diff
  func (s AgentProviderAdapterType) IsValid() bool {
      switch s {
-     case AgentProviderAdapterTypeClaudeCodeCLI, AgentProviderAdapterTypeCodexAppServer, AgentProviderAdapterTypeGeminiCLI, AgentProviderAdapterTypeCustom:
+     case AgentProviderAdapterTypeClaudeCodeCLI, AgentProviderAdapterTypeCodexAppServer, AgentProviderAdapterTypeGeminiCLI, AgentProviderAdapterTypeClaudecodeInternal, AgentProviderAdapterTypeCodexInternal, AgentProviderAdapterTypeCustom:
          return true
      default:
          return false
      }
  }
```

## Change 4: Orchestrator Registry
**File:** `internal/orchestrator/agent_adapter.go` (Lines 296-304)

**Registry Updated:**
```diff
  func newDefaultAgentAdapterRegistry() *agentAdapterRegistry {
      return &agentAdapterRegistry{
          adapters: map[entagentprovider.AdapterType]agentAdapter{
              entagentprovider.AdapterTypeCodexAppServer: codexAgentAdapter{},
              entagentprovider.AdapterTypeClaudeCodeCli:  claudeCodeAgentAdapter{},
+             entagentprovider.AdapterTypeClaudecodeInternal: claudeCodeAgentAdapter{},
              entagentprovider.AdapterTypeGeminiCli:      geminiAgentAdapter{},
+             entagentprovider.AdapterTypeCodexInternal:      codexAgentAdapter{},
          },
      }
  }
```

**Runtime Name Mapping Updated:**
```diff
  func runtimeProviderName(adapterType entagentprovider.AdapterType) string {
      switch adapterType {
-     case entagentprovider.AdapterTypeClaudeCodeCli:
+     case entagentprovider.AdapterTypeClaudeCodeCli, entagentprovider.AdapterTypeClaudecodeInternal:
          return "claude"
      case entagentprovider.AdapterTypeGeminiCli:
          return "gemini"
      default:
          return "codex"
      }
  }
```

## Change 5: Claude Runtime
**File:** `internal/chat/runtime_claude.go` (Lines 50-54)

```diff
  func (r *ClaudeRuntime) Supports(providerItem catalogdomain.AgentProvider) bool {
      return r != nil &&
          r.adapter != nil &&
-         providerItem.AdapterType == catalogdomain.AgentProviderAdapterTypeClaudeCodeCLI
+         (providerItem.AdapterType == catalogdomain.AgentProviderAdapterTypeClaudeCodeCLI ||
+             providerItem.AdapterType == catalogdomain.AgentProviderAdapterTypeClaudecodeInternal)
  }
```

## Change 6: Codex Runtime
**File:** `internal/chat/runtime_codex.go` (Lines 105-109)

```diff
  func (r *CodexRuntime) Supports(providerItem catalogdomain.AgentProvider) bool {
      return r != nil &&
          r.adapter != nil &&
-         providerItem.AdapterType == catalogdomain.AgentProviderAdapterTypeCodexAppServer
+         (providerItem.AdapterType == catalogdomain.AgentProviderAdapterTypeCodexAppServer ||
+             providerItem.AdapterType == catalogdomain.AgentProviderAdapterTypeCodexInternal)
  }
```

## Change 7: Chat Service
**File:** `internal/chat/service.go` (Line 607)

```diff
  func (s *Service) providerResumeContract(providerItem catalogdomain.AgentProvider) (bool, string) {
      if s == nil || s.sessionStore == nil {
          return false, "process_local"
      }
  
      switch providerItem.AdapterType {
-     case catalogdomain.AgentProviderAdapterTypeClaudeCodeCLI:
+     case catalogdomain.AgentProviderAdapterTypeClaudeCodeCLI, catalogdomain.AgentProviderAdapterTypeClaudecodeInternal:
          return true, "host_local"
      default:
          return false, "process_local"
      }
  }
```

## Summary of Changes

| Layer | File | Type | Count |
|-------|------|------|-------|
| Database | `ent/schema/agentprovider.go` | Schema | +2 enum values |
| Generated | `ent/agentprovider/agentprovider.go` | Constants | +2 constants, validator update |
| Domain | `internal/domain/catalog/enums.go` | Domain Types | +2 constants, validator update |
| Orchestrator | `internal/orchestrator/agent_adapter.go` | Registry | +2 registry entries, 1 switch case |
| Chat Service | `internal/chat/runtime_claude.go` | Runtime | 1 Supports() update |
| Chat Service | `internal/chat/runtime_codex.go` | Runtime | 1 Supports() update |
| Chat Service | `internal/chat/service.go` | Service Logic | 1 switch case update |

## Compilation Results

```bash
$ go build ./internal/orchestrator ./internal/chat ./internal/domain/catalog
# ✅ Success - No errors or warnings
```

## Design Pattern

All changes follow the existing design patterns in the codebase:

1. **Enum Layering:** Each enum is defined at multiple layers (schema, generated code, domain) with identical string values for cross-layer type safety.

2. **Registry Pattern:** Adapter types are mapped to implementations in a central registry that doesn't require hot-reloading.

3. **Runtime Selection:** Multiple runtime implementations are composed together, and each uses a `Supports()` method to determine if it handles a given adapter type.

4. **Feature Parity:** Internal adapters automatically inherit all features (session resumption, async support, etc.) from their base implementations because they reuse the same adapter code.

## No Breaking Changes

This implementation is 100% backward compatible:
- Existing code using official adapter types continues to work unchanged
- Existing database records are unaffected
- No deprecations or warnings needed
