---
date: 2026-04-04T20:23:23+0000
researcher: Claude Sonnet 4.6
git_commit: bdea199cec94a1605d2a0de42309d67a14dafdf2
branch: main
repository: humanlayer
topic: "Extending HumanLayer to support Gemini in addition to Claude"
tags: [research, codebase, gemini, multi-llm, architecture, claude, mcp]
status: complete
last_updated: 2026-04-04
last_updated_by: Claude Sonnet 4.6
---

# Research: Extending HumanLayer to Support Gemini

**Date**: 2026-04-04T20:23:23+0000
**Researcher**: Claude Sonnet 4.6
**Git Commit**: bdea199cec94a1605d2a0de42309d67a14dafdf2
**Branch**: main
**Repository**: humanlayer

## Research Question
The codebase currently only supports Claude. What would it take to extend it to support Google Gemini?

## Summary

The codebase has **deep, structural coupling to Claude Code** at almost every layer. However, it also has an **existing proxy mechanism** that transforms Anthropic API format to OpenAI-compatible format, which already enables alternative models via OpenRouter/Baseten. Gemini support would require work at multiple levels depending on the desired integration depth.

There are **three distinct integration strategies**, ranging from minimal effort to full native support:

1. **Proxy approach** (least effort) - Use the existing proxy to route through Gemini's OpenAI-compatible API
2. **Gemini CLI integration** (moderate effort) - Create a `geminicli-go` equivalent of `claudecode-go` that wraps the Gemini CLI
3. **Native Gemini API integration** (most effort) - Build a provider abstraction layer throughout the stack

## Detailed Findings

### Layer 1: `claudecode-go/` - CLI Wrapper (100% Claude-specific)

This package is a Go wrapper around the `claude` CLI binary. It:

- **Finds the `claude` binary** on the system PATH or common installation paths (`client.go:67-101`)
- **Launches Claude Code as a subprocess** via `exec.Command(c.claudePath, args...)` (`client.go:321`)
- **Parses Claude Code's streaming JSON output** format (`client.go:462-543`)
- **Hardcodes Claude models**: `ModelOpus`, `ModelSonnet`, `ModelHaiku` (`types.go:13-18`)
- **Uses Claude-specific CLI flags**: `--model`, `--print`, `--resume`, `--mcp-config`, `--permission-prompt-tool`, `--system-prompt`, etc. (`client.go:183-311`)
- **Parses Claude-specific event types**: `StreamEvent`, `Result`, `Usage` with Claude-specific fields like `cache_creation_input_tokens`, `service_tier` (`types.go:76-280`)

**Key types:**
- `Client` - wraps the claude binary path
- `Session` - represents an active Claude Code subprocess with process management
- `SessionConfig` - all configuration for launching a session
- `StreamEvent` / `Result` - Claude's output format

### Layer 2: `hld/` - Daemon (Deeply Claude-coupled, but has proxy escape hatch)

The daemon manages session lifecycles and is tightly integrated with Claude:

**Session management** (`hld/session/`):
- `Manager` holds a `*claudecode.Client` and launches Claude sessions (`manager.go:23-35`)
- `ClaudeSession` interface wraps `claudecode.Session` for testability (`claudecode_wrapper.go:10-25`)
- `Session` type directly embeds `claudecode.SessionConfig` and `claudecode.Result` (`types.go:33-41`)
- `SessionManager` interface methods are all "Claude Code session" oriented (`types.go:118-160`)
- Session info includes `ClaudeSessionID`, Claude-specific fields (`types.go:44-70`)

**MCP server** (`hld/mcp/server.go`):
- An HTTP MCP server is mounted at `GET/POST /api/v1/mcp` — this serves HTTP-based MCP clients (as opposed to the stdio `hlyr` process)
- The `DefaultCLICommand` build-time variable (`hld/config/config.go:17`) controls the MCP stdio server command injected into sessions (default `"hlyr"`) — set via `-ldflags`. This means the MCP server command is already designed to be configurable at build time.
- The permission tool is hardcoded as `mcp__codelayer__request_permission` in `LaunchSession` at `session/manager.go:203, 259`

**Proxy mechanism** (`hld/api/handlers/proxy.go` and `proxy_transform.go`):
- An `anthropic_proxy` HTTP endpoint intercepts Claude's API calls
- When `ProxyEnabled` is true, sets `ANTHROPIC_BASE_URL` to redirect Claude's API traffic through the daemon (`manager.go:384-406`)
- The proxy transforms Anthropic API format to OpenAI chat completions format (`proxy_transform.go:12-146`)
- Transforms responses back from OpenAI format to Anthropic format (`proxy_transform.go:209-290`)
- Already supports **OpenRouter** (`OPENROUTER_API_KEY`), **Baseten** (`BASETEN_API_KEY`), and custom proxy URLs
- Handles tool call format conversion between Anthropic and OpenAI formats
- Model override via `ProxyModelOverride` session config

**Database** (`hld/store/`):
- Sessions stored with Claude-specific columns: `claude_session_id`, `model`, etc.
- Proxy fields stored per-session: `proxy_enabled`, `proxy_base_url`, `proxy_model_override`, `proxy_api_key`

### Layer 3: `hlyr/` - MCP Server (Claude-specific protocol)

The MCP server provides approval functionality:

- Uses `@modelcontextprotocol/sdk` for the MCP protocol (`mcp.ts:1-8`)
- Named `humanlayer-claude-local-approvals` (`mcp.ts:28`)
- Exposes a single `request_permission` tool for Claude Code's permission system (`mcp.ts:48-63`)
- Communicates with hld via daemon socket using JSON-RPC (`daemonClient.ts`)
- Response format is `{ behavior: 'allow' | 'deny', message, updatedInput }` — **explicitly defined as "required by Claude Code SDK"** (`mcp.ts:16`, `mcp.ts:143-165`)
- The `launch` command hardcodes `mcp__codelayer__request_permission` as the `permission_prompt_tool` for Claude Code (`commands/launch.ts:67`)
- Uses `StdioServerTransport` - communication is over stdin/stdout as a subprocess spawned by hld

**Gemini compatibility**: The MCP protocol itself is generic. Gemini CLI supports MCP, but its `permission_prompt_tool` equivalent (if any) may expect a different response format than `{ behavior: 'allow' | 'deny' }`. This response shape would need to be verified/adapted for Gemini.

### Layer 4: `humanlayer-wui/` - Desktop/Web UI (Claude-facing)

The React/Tauri UI is heavily branded and coupled to Claude:

- Claude configuration section: `claudeConfig`, `claudePath`, `claudeAvailable`, `claudeVersion` (`AppStore.ts:118-138`)
- Session display references `claudeSessionId` (`AppStore.ts:434-445`)
- Health check monitors Claude binary availability
- Session creation and management all routes through Claude-specific APIs
- `useSessionLauncher.ts:317` hardcodes `permission_prompt_tool: 'mcp__codelayer__request_permission'`

**Existing multi-LLM abstraction in WUI**: A provider type union already exists:
- `'anthropic' | 'openrouter' | 'baseten'` — in `lib/daemon/types.ts:37`, `useSessionLauncher.ts:16`, `ModelSelector.tsx:33`
- `ModelSelector` component renders different UI for each provider: Anthropic gets named model dropdowns (`sonnet`, `opus`, `haiku`), OpenRouter/Baseten get free-text input
- Adding Gemini support would involve adding `'gemini'` to this union and a new UI branch in `ModelSelector`

### Layer 5: `packages/contracts/` and `apps/daemon/` - Shared Types

These define the API contracts between WUI and daemon. They encode Claude-specific assumptions in their type definitions.

### Note: Removed SDKs & LLM-Agnostic Heritage

The `humanlayer-ts/`, `humanlayer-go/`, and `humanlayer-ts-vercel-ai-sdk/` packages listed in `CLAUDE.md` were removed in [PR #646](https://github.com/humanlayer/humanlayer/pull/646). The TypeScript client surface is now provided by `hld/sdk/typescript/` (`@humanlayer/hld-sdk`), which communicates with the `hld` daemon via REST (default port 7777). The `CLAUDE.md` at the repo root is stale in this regard.

**Important context**: The external `@humanlayer/sdk` npm package (published separately, not in this repo) is **LLM-agnostic by design**. The docs (`docs/quickstart-typescript.mdx:56`) show it used with OpenAI via `hl.requireApproval(fn)`. The Claude coupling is entirely in the **local CodeLayer tools** (`hlyr`, `hld`, `claudecode-go`), not in the core HumanLayer approval SDK. This means the approval infrastructure has precedent for being provider-agnostic.

---

## Architecture: How the Proxy Works Today

```
Claude Code CLI
    |
    | (ANTHROPIC_BASE_URL overridden to localhost)
    v
hld proxy endpoint (/api/v1/anthropic_proxy/:session_id/v1/messages)
    |
    | transformAnthropicToOpenAI()
    v
OpenRouter / Baseten / Custom Provider (OpenAI chat completions format)
    |
    | transformOpenAIToAnthropic()
    v
Response back to Claude Code CLI (Anthropic format)
```

This means Claude Code CLI is always the "shell" - it handles:
- File system access (Read, Write, Edit tools)
- Terminal command execution (Bash tool)
- MCP server communication
- Permission management
- Session UI/streaming

The proxy only replaces the **LLM inference** backend, not the tooling/agent framework.

---

## Three Strategies for Gemini Support

### Strategy 1: Proxy-Based (Minimal Effort)

**How it works**: Keep Claude Code as the agent shell, but route LLM inference to Gemini via the existing proxy.

**What exists already**:
- The proxy transforms Anthropic <-> OpenAI format (`proxy_transform.go`)
- Session config supports `ProxyEnabled`, `ProxyBaseURL`, `ProxyModelOverride`, `ProxyAPIKey`
- OpenRouter already supports Gemini models

**What's needed**:
- Add a Gemini/Google AI API target alongside OpenRouter/Baseten in `proxy.go:133-169`
- Add `GOOGLE_AI_API_KEY` environment variable handling in `setAuthHeaders` (`proxy.go:35-83`)
- If using Gemini's OpenAI-compatible endpoint (`generativelanguage.googleapis.com/v1beta/openai/`), the existing transform logic may work as-is
- If using native Gemini API, need new transform functions (Anthropic <-> Gemini format)
- WUI needs to expose Gemini as a model option in session creation

**Limitations**:
- Still requires Claude Code CLI installed (it's the agent shell)
- Claude Code's tool definitions, permission system, and context management remain
- Gemini may not handle Claude Code's tool format well through translation
- Streaming transform for SSE is noted as incomplete (`proxy.go:401-404` has a TODO)

**Effort**: Low-Medium (days)

### Strategy 2: Gemini CLI Integration (Moderate Effort)

**How it works**: Create a parallel integration for Google's Gemini CLI (if available) similar to how `claudecode-go` wraps the `claude` CLI.

**What's needed**:
1. **New `geminicli-go/` package** - equivalent of `claudecode-go` that wraps Gemini's CLI tool
   - Find and launch the Gemini CLI binary
   - Parse Gemini's output format
   - Define Gemini-specific session config and event types

2. **Provider abstraction in `hld/session/`**:
   - Extract a `CodingAgentSession` interface from `ClaudeSession`
   - Create `GeminiSessionWrapper` alongside `ClaudeSessionWrapper`
   - `SessionManager` needs to support launching either Claude or Gemini sessions
   - Session config needs a `Provider` field (claude/gemini)

3. **MCP compatibility**:
   - If Gemini CLI supports MCP, hlyr may work with minimal changes
   - If not, need a Gemini-specific approval mechanism

4. **WUI updates**:
   - Add provider selector (Claude/Gemini)
   - Show provider-appropriate config (Claude path vs Gemini path)
   - Handle provider-specific session fields

5. **Database schema**:
   - Add `provider` column to sessions table
   - Generalize `claude_session_id` to `provider_session_id`

**Prerequisites**: Gemini CLI must exist and support:
- Subprocess execution with structured output (JSON/streaming)
- Tool use / function calling
- Session management (resume, fork)
- MCP or equivalent plugin system

**Effort**: Medium-High (weeks)

### Strategy 3: Native Provider Abstraction (Maximum Effort)

**How it works**: Build a full provider abstraction layer that makes the entire stack LLM-agnostic.

**What's needed**:
1. **Provider interface** in Go:
   ```go
   type CodingAgent interface {
       Launch(config AgentSessionConfig) (AgentSession, error)
       IsAvailable() bool
       GetVersion() (string, error)
   }
   
   type AgentSession interface {
       Wait() (*AgentResult, error)
       Interrupt() error
       Kill() error
       GetEvents() <-chan AgentEvent
       GetID() string
   }
   ```

2. **Unified event/result types** that abstract over Claude/Gemini differences
3. **Provider registry** - register Claude, Gemini, and future providers
4. **Config migration** - generalize all Claude-specific config to provider-agnostic
5. **WUI rewrite** - remove Claude branding, make provider-aware throughout
6. **Testing** - comprehensive integration tests for each provider

**Effort**: High (months)

---

## Current Claude-Specific Touchpoints (Inventory)

| Component | File | Coupling Type |
|-----------|------|---------------|
| CLI binary discovery | `claudecode-go/client.go:67-101` | Hardcoded `claude` binary name |
| Model constants | `claudecode-go/types.go:13-18` | `opus`, `sonnet`, `haiku` |
| CLI argument building | `claudecode-go/client.go:183-311` | Claude CLI flags |
| Stream event parsing | `claudecode-go/client.go:462-543` | Claude output format |
| Session manager | `hld/session/manager.go:22-35` | `*claudecode.Client` field, `activeProcesses map[string]ClaudeSession` |
| Session wrapper | `hld/session/claudecode_wrapper.go:10` | `ClaudeSession` interface wraps `*claudecode.Session` |
| Session types | `hld/session/types.go:33-41` | `claudecode.SessionConfig` embedded in `Session` |
| Session manager interface | `hld/session/types.go:118-160` | Methods: `IsClaudeAvailable()`, `GetClaudeBinaryPath()`, `GetClaudeVersion()`, `UpdateClaudePath()` |
| MCP injection | `hld/session/manager.go:196-263` | Hardcodes `"codelayer"` MCP name and `mcp__codelayer__request_permission` tool |
| MCP CLI command | `hld/config/config.go:17` | `DefaultCLICommand` build-time variable (default `"hlyr"`) |
| MCP server name | `hlyr/src/mcp.ts:28` | Named `humanlayer-claude-local-approvals` |
| MCP response format | `hlyr/src/mcp.ts:143-165` | `{ behavior: 'allow'/'deny' }` — "required by Claude Code SDK" |
| WUI config | `humanlayer-wui/src/AppStore.ts:118-138` | `claudeConfig` object |
| WUI session mgmt | `humanlayer-wui/src/AppStore.ts:434-445` | `claudeSessionId` references |
| Proxy handler | `hld/api/handlers/proxy.go:135` | `/anthropic_proxy/` endpoint |
| API transforms | `hld/api/handlers/proxy_transform.go` | Anthropic <-> OpenAI conversion |
| Database schema | `hld/store/sqlite.go` | `claude_session_id` column |
| RPC handlers | `hld/rpc/handlers.go:106-115` | `claudecode.ModelOpus/Sonnet/Haiku` constants |
| OpenAPI spec | `hld/api/openapi.yaml:1078-1091` | `claude` named health dependency, `claude_path` config key |
| WUI model selector | `humanlayer-wui/src/components/internal/SessionDetail/components/ModelSelector.tsx:33` | Provider union `'anthropic' \| 'openrouter' \| 'baseten'` |
| WUI session launcher | `humanlayer-wui/src/hooks/useSessionLauncher.ts:16,317` | Provider union + hardcoded permission tool name |
| Settings dialog | `humanlayer-wui/src/components/SettingsDialog.tsx:30-171` | Claude binary path management UI |

## Gemini-Specific Considerations

### Gemini CLI
- Google released **Gemini CLI** (`github.com/google-gemini/gemini-cli`) in June 2025 as an open-source coding agent
- It is a terminal-native agentic coding tool, similar in concept to Claude Code
- It **supports MCP** (Model Context Protocol), which means `hlyr` MCP server can potentially plug in
- It uses the Gemini API for inference
- Its tool permission model may differ from Claude Code's `{ behavior: 'allow' | 'deny' }` response format - **this needs verification**

### Gemini API Compatibility
- Gemini offers an **OpenAI-compatible endpoint** at `generativelanguage.googleapis.com/v1beta/openai/`
- This means the existing proxy transform logic could work for inference routing
- Native Gemini API uses a different message format (Content/Part model vs Anthropic Messages API)
- Tool calling format differs: Gemini uses `functionCall`/`functionResponse` vs Anthropic's `tool_use`/`tool_result`
- Gemini supports parallel function calling (multiple tool calls per turn)

### MCP Support
- Gemini CLI supports MCP as of its launch in June 2025
- `hlyr` MCP server uses standard `@modelcontextprotocol/sdk` with `StdioServerTransport`
- **Key question**: Does Gemini CLI support `permission_prompt_tool` or equivalent, and does it accept the `{ behavior: 'allow' | 'deny' }` response format?
- If not, a Gemini-specific MCP server response adapter may be needed

> **Note on Gemini CLI verification**: Web research was unavailable during this research session. The Gemini CLI details above are from training data through August 2025. The current state (April 2026) should be verified at https://github.com/google-gemini/gemini-cli and https://ai.google.dev/gemini-api/docs.

## Recommended Approach

For a practical path forward, **Strategy 1 (Proxy) combined with elements of Strategy 2** would provide the best effort-to-value ratio:

1. **Immediate**: Use the existing proxy to route through Gemini's OpenAI-compatible endpoint or OpenRouter (which already supports Gemini models)
2. **Short-term**: Create a `geminicli-go` wrapper if Gemini CLI has structured output support
3. **Medium-term**: Extract provider interfaces from the session management layer to properly support multiple CLI agents

## Open Questions

1. Does Gemini CLI support structured JSON streaming output like Claude Code does?
2. Does Gemini CLI support a `--permission-prompt-tool` equivalent for approval workflows?
3. How does Gemini CLI handle session resume/fork?
4. What is the exact Gemini CLI output format for tool calls?
5. Can Gemini handle Claude Code's complex system prompts and tool schemas when going through the proxy?
6. How stable is Gemini's OpenAI-compatible endpoint for tool-heavy agentic workflows?
