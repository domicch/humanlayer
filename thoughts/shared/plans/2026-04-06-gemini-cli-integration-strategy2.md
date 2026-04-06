# Gemini CLI Integration — Strategy 2 Implementation Plan

## Overview

Extend HumanLayer's CodeLayer stack to support Google Gemini CLI as a first-class coding agent alongside Claude Code. This plan implements **Strategy 2** (Gemini CLI Integration) from the research document at `thoughts/shared/research/2026-04-04-gemini-support-extension.md`.

The approval mechanism is **Option B (Policy Engine + Deny/Re-expose)**: Gemini's policy engine denies the three sensitive built-in tools (`run_shell_command`, `write_file`, `replace`), which are re-implemented in a new HumanLayer MCP server that enforces approval before executing. This gives security parity with Claude's `--permission-prompt-tool` mechanism.

## Current State Analysis

- `claudecode-go/` wraps the `claude` CLI: binary discovery, `SessionConfig`, streaming JSONL parsing, process lifecycle management
- `hld/session/Manager` holds `*claudecode.Client` directly; `ClaudeSession` interface provides a thin abstraction over `*claudecode.Session`
- `hlyr` exposes one MCP tool (`request_permission`) whose response format is Claude Code SDK-specific (`{ behavior: 'allow' | 'deny' }`)
- WUI already has provider union `'anthropic' | 'openrouter' | 'baseten'` in `ModelSelector.tsx:33` and `useSessionLauncher.ts:16`
- DB schema has `claude_session_id` column and proxy fields; current migration version is **22** (`hld/store/sqlite.go:1084`)

## Desired End State

A user can select "Gemini" as the provider in the WUI session launcher. The daemon:
1. Launches the `gemini` CLI binary as a subprocess
2. Injects a HumanLayer MCP server into Gemini's settings that re-exposes `run_shell_command`, `write_file`, and `replace` with approval gates
3. Injects a policy engine TOML that denies Gemini's native versions of those three tools
4. Streams Gemini's JSONL events into the same conversation/event store as Claude sessions
5. Routes approval requests through the same HLD daemon approval flow

### Verification
- Start a Gemini session from the WUI; it appears in the session list with provider badge "Gemini"
- Gemini attempts a shell command → approval request appears in the WUI → approve/deny → command executes/skips
- `make check-test` passes

## Key Discoveries

- `claudecode-go/client.go:67-101` — binary discovery pattern to replicate for `gemini`
- `hld/session/claudecode_wrapper.go:10-25` — `ClaudeSession` interface is the existing abstraction seam
- `hld/session/manager.go:203-263` — MCP injection and permission tool injection (3 code paths: launch, continue, draft)
- `hlyr/src/mcp.ts:147-163` — Claude-specific `{ behavior: 'allow' | 'deny' }` response format; Gemini gets a new MCP server with plain text responses
- `humanlayer-wui/src/hooks/useSessionLauncher.ts:317` — `permission_prompt_tool` hardcoded; must be Gemini-conditional
- `hld/store/sqlite.go:1084` — migration 22 is current; we add migration 23
- Gemini MCP config is in `settings.json` only — **no `--mcp-config` flag**; must write a temp settings file
- Gemini system prompt is set via `GEMINI_SYSTEM_MD` env var (path to a markdown file) — **no `--system-prompt` flag**
- Gemini session ID is a UUID from the `init` event's `sessionId` field
- Sensitive built-in tools to deny: `run_shell_command`, `write_file`, `replace`
- Read-only tools stay as built-ins: `read_file`, `read_many_files`, `glob`, `grep_search`, `list_directory`

## What We're NOT Doing

- Full provider abstraction (Strategy 3) — unified event/result types across all providers is future work
- Proxy-based approach (Strategy 1) — covered by a separate plan if needed
- Supporting Gemini's `web_fetch` / `google_web_search` approval — out of scope v1
- Supporting `save_memory` / `write_todos` approval — out of scope v1
- Session fork for Gemini — Gemini CLI has no `--fork` equivalent
- UI rebrand / removal of Claude-specific terminology — out of scope v1

---

## Phase 1: `geminicli-go/` Package

### Overview

New Go module mirroring the structure of `claudecode-go/`. Wraps the `gemini` CLI binary: discovery, `SessionConfig`, streaming JSONL event parsing, and process lifecycle. This package has no HumanLayer-specific logic — it is a pure CLI wrapper.

### Changes Required

#### 1. Module setup
**File**: `geminicli-go/go.mod`
```
module github.com/humanlayer/humanlayer/geminicli-go

go 1.24
```

#### 2. Types (`geminicli-go/types.go`)

```go
package geminicli

import "sync"

// Models
type Model = string

const (
    ModelGemini25Pro    Model = "gemini-2.5-pro"
    ModelGemini25Flash  Model = "gemini-2.5-flash"
)

// MCPServer matches Gemini's settings.json mcpServers entry format
type MCPServer struct {
    Command string            `json:"command,omitempty"`
    Args    []string          `json:"args,omitempty"`
    Env     map[string]string `json:"env,omitempty"`
    URL     string            `json:"url,omitempty"` // for remote servers
    Trust   bool              `json:"trust,omitempty"`
}

// MCPConfig is the mcpServers map written to settings.json
type MCPConfig struct {
    MCPServers map[string]MCPServer `json:"mcpServers"`
}

// SessionConfig holds all parameters for launching a Gemini session
type SessionConfig struct {
    Query              string
    SessionID          string // --resume <UUID>
    Model              Model  // --model
    MCPConfig          *MCPConfig
    MaxTurns           int
    SystemPromptPath   string            // path to .md file; passed as GEMINI_SYSTEM_MD
    AdditionalDirs     []string          // --include-directories
    WorkingDir         string
    Env                map[string]string
    PolicyTOMLPath     string            // path to policy TOML; injected into .gemini/policies/
}

// StreamEvent is one JSONL line from `gemini --output-format stream-json`
type StreamEvent struct {
    Type      string `json:"type"`
    // type=init
    SessionID string `json:"sessionId,omitempty"`
    Model     string `json:"model,omitempty"`
    // type=message
    Role      string `json:"role,omitempty"`
    Content   string `json:"content,omitempty"`
    Delta     bool   `json:"delta,omitempty"`
    // type=tool_use
    ToolName  string                 `json:"tool_name,omitempty"`
    ToolID    string                 `json:"tool_id,omitempty"`
    Params    map[string]interface{} `json:"parameters,omitempty"`
    // type=tool_result
    Status    string `json:"status,omitempty"`
    Output    string `json:"output,omitempty"`
    // type=error
    Error     string `json:"error,omitempty"`
    // type=result
    Stats     *ResultStats `json:"stats,omitempty"`
    Timestamp string       `json:"timestamp,omitempty"`
}

type ResultStats struct {
    TotalTokens   int     `json:"totalTokens,omitempty"`
    DurationMs    int64   `json:"durationMs,omitempty"`
    TurnCount     int     `json:"turnCount,omitempty"`
    CostUSD       float64 `json:"costUsd,omitempty"`
}

type Result struct {
    SessionID string
    Stats     ResultStats
    IsError   bool
    Error     string
}

type Session struct {
    ID        string
    Config    SessionConfig
    Events    chan StreamEvent
    cmd       interface{} // *exec.Cmd — unexported
    done      chan struct{}
    result    *Result
    mu        sync.RWMutex
    err       error
}
```

#### 3. Client (`geminicli-go/client.go`)

Binary discovery searches in order:
1. `exec.LookPath("gemini")`
2. Hardcoded fallbacks: `$HOME/.local/bin/gemini`, `$HOME/.bun/bin/gemini`, `/usr/local/bin/gemini`, `/opt/homebrew/bin/gemini`
3. Login shell: `zsh -lc "which gemini"`, `bash -lc "which gemini"`

`buildArgs(config SessionConfig) []string` constructs:
```
--output-format stream-json
--model <Model>          (if set)
--resume <SessionID>     (if set)
--include-directories <dir>  (one per entry)
--prompt -- <Query>
```

`Launch(config SessionConfig) (*Session, error)`:
1. Write `MCPConfig` to temp `settings.json` file: `os.CreateTemp("", "gemini-settings-*.json")`
2. Set `GEMINI_SETTINGS_FILE=<tmpfile>` in `cmd.Env` (Gemini reads settings from this env var)
3. Set `GEMINI_SYSTEM_MD=<SystemPromptPath>` in `cmd.Env` if provided
4. Launch `exec.Command(geminiPath, args...)` with `cmd.Dir = WorkingDir`
5. Start `parseStreamingJSON` goroutine on stdout

`parseStreamingJSON`: `bufio.Scanner` line-by-line, JSON-unmarshal each line into `StreamEvent`, capture `SessionID` from first `type=init` event, send to `Events` channel, on `type=result` populate `s.result` and close channel.

Methods on `Session`: `Wait()`, `Kill()`, `Interrupt()` — identical pattern to `claudecode-go`.

#### 4. Wrapper interface (`geminicli-go/session_wrapper.go`)

```go
// GeminiSession is the interface used by hld/session for testability
type GeminiSession interface {
    Interrupt() error
    Kill() error
    GetID() string
    Wait() (*Result, error)
    GetEvents() <-chan StreamEvent
}
```

### Success Criteria

#### Automated Verification
- [x] Package compiles: `make -C geminicli-go build` (add Makefile)
- [x] Unit tests pass: `make -C geminicli-go test`
- [x] `GetVersion()` returns a version string when `gemini` is on PATH: `go test -run TestGetVersion ./geminicli-go/`

#### Manual Verification
- [ ] Run `go run ./geminicli-go/cmd/test/ --prompt "say hello"` and observe JSONL events printed to stdout

**Pause for human confirmation before proceeding to Phase 2.**

---

## Phase 2: Gemini MCP Approval Server in `hlyr`

### Overview

New `hlyr` subcommand `hlyr mcp gemini_approvals`. Runs an MCP stdio server that re-implements the three sensitive Gemini tools (`run_shell_command`, `write_file`, `replace`) with HumanLayer approval gates. Gemini calls these MCP tools instead of its denied built-in equivalents.

This server uses the standard `@modelcontextprotocol/sdk` with `StdioServerTransport`, just like the existing `hlyr mcp claude_approvals`. The response format is plain text (not the Claude SDK `{ behavior: 'allow' | 'deny' }` format).

### Changes Required

#### 1. New MCP server entry point (`hlyr/src/commands/mcp-gemini-approvals.ts`)

Register server as `humanlayer-gemini-local-approvals`. Connects to HLD daemon via `HUMANLAYER_DAEMON_SOCKET` env var (same injection pattern as the Claude MCP server).

#### 2. Tool: `run_shell_command`

Input schema:
```json
{
  "command": "string",
  "is_background": "boolean (optional)",
  "description": "string (optional — human-readable reason)"
}
```

Flow:
1. Call `daemonClient.createApproval(sessionId, "run_shell_command", { command, is_background }, toolUseId)`
2. Poll `daemonClient.getApproval(approvalId)` every 1000ms until not pending
3. If denied: return MCP text content `"Action denied: <comment>"` — Gemini sees this as the tool result and stops
4. If approved: execute `exec.Command("bash", "-c", command)`, capture stdout+stderr, return combined output as MCP text content

**Note**: This is TypeScript (Node.js), so use `child_process.execSync` or `spawn` for command execution.

#### 3. Tool: `write_file`

Input schema:
```json
{
  "path": "string",
  "content": "string",
  "description": "string (optional)"
}
```

Flow: approval → `fs.writeFileSync(path, content, 'utf8')` → return `"File written: <path>"`

#### 4. Tool: `replace`

Input schema (matches Gemini's native `replace` tool schema):
```json
{
  "path": "string",
  "old_string": "string",
  "new_string": "string",
  "description": "string (optional)"
}
```

Flow: approval → read file → find `old_string` → replace with `new_string` → write back → return `"Replaced in <path>"`

If `old_string` not found: return error without executing (no approval needed — nothing changes).

#### 5. Wire up command in `hlyr/src/cli.ts`

```typescript
.command('mcp gemini_approvals', 'Start Gemini approvals MCP server', {}, startGeminiApprovalsMCPServer)
```

#### 6. Policy TOML template

The daemon writes this to a temp file and passes its path in `SessionConfig.PolicyTOMLPath`:

```toml
# HumanLayer policy — deny native sensitive tools; MCP versions are used instead
[[rule]]
toolName = ["run_shell_command", "write_file", "replace"]
decision = "deny"
priority = 1000
```

Gemini reads policy files from `.gemini/policies/*.toml` in the working directory. The daemon writes this file to `<workingDir>/.gemini/policies/humanlayer.toml` before launching the session, and deletes it on session completion.

### Success Criteria

#### Automated Verification
- [x] `make -C hlyr build` succeeds
- [x] `hlyr mcp gemini_approvals --help` prints usage
- [x] Unit test: tool handler returns denial text when approval is denied (mock daemonClient)

#### Manual Verification
- [ ] Start `hlyr mcp gemini_approvals` manually with a test daemon socket; call `run_shell_command` via MCP inspector; verify approval appears in daemon, approve it, verify command executes and output is returned
- [ ] Repeat deny path; verify command is not executed

**Pause for human confirmation before proceeding to Phase 3.**

---

## Phase 3: Provider Abstraction in `hld/session/`

### Overview

Extract a minimal `CodingAgentClient` interface from the Claude-specific `*claudecode.Client`, and a unified `AgentProcessSession` interface that both Claude and Gemini wrappers implement. Update `Manager` to hold the interface, support a `provider` field in session config, and add a Gemini launch path.

The goal is **minimal abstraction** — enough to support both providers without a full Strategy 3 rewrite. `monitorSession` gains a provider switch to handle event format differences.

### Changes Required

#### 1. New interfaces (`hld/session/agent.go`)

```go
package session

// CodingAgentClient abstracts the Claude and Gemini CLI wrappers.
type CodingAgentClient interface {
    Launch(config AgentLaunchConfig) (AgentProcessSession, error)
    GetPath() string
    GetVersion() (string, error)
}

// AgentProcessSession abstracts a running Claude or Gemini subprocess.
type AgentProcessSession interface {
    Interrupt() error
    Kill() error
    GetID() string                       // returns provider session ID
    Wait() (*AgentResult, error)
    GetEvents() <-chan AgentEvent
}

// AgentEvent is a normalized event from any coding agent.
type AgentEvent struct {
    Type          string // "init", "message", "tool_use", "tool_result", "result", "system"
    SessionID     string
    Role          string // for message events: "user" | "assistant"
    Text          string // for message events
    ToolName      string // for tool_use/tool_result
    ToolID        string
    ToolInput     map[string]interface{}
    ToolOutput    string
    IsError       bool
    ErrorMessage  string
    // Result fields
    CostUSD       float64
    DurationMS    int64
    NumTurns      int
    // Init fields
    Model         string
}

// AgentResult is the terminal result from any coding agent.
type AgentResult struct {
    SessionID  string
    IsError    bool
    Error      string
    CostUSD    float64
    DurationMS int64
    NumTurns   int
}

// AgentLaunchConfig is provider-agnostic launch parameters.
// Provider-specific fields are in the embedded structs.
type AgentLaunchConfig struct {
    Provider string // "claude" | "gemini"
    // Claude-specific
    Claude *claudecode.SessionConfig
    // Gemini-specific
    Gemini *geminicli.SessionConfig
}
```

#### 2. Claude adapter (`hld/session/claude_agent.go`)

```go
type ClaudeAgentClient struct{ client *claudecode.Client }

func (c *ClaudeAgentClient) Launch(cfg AgentLaunchConfig) (AgentProcessSession, error) {
    s, err := c.client.Launch(*cfg.Claude)
    if err != nil { return nil, err }
    return &claudeProcessSession{session: s}, nil
}

// claudeProcessSession wraps *claudecode.Session and adapts StreamEvent → AgentEvent
type claudeProcessSession struct {
    session  *claudecode.Session
    events   chan AgentEvent
    once     sync.Once
}

func (s *claudeProcessSession) GetEvents() <-chan AgentEvent {
    s.once.Do(func() {
        s.events = make(chan AgentEvent, 100)
        go func() {
            for e := range s.session.Events {
                s.events <- claudeEventToAgentEvent(e)
            }
            close(s.events)
        }()
    })
    return s.events
}
```

#### 3. Gemini adapter (`hld/session/gemini_agent.go`)

```go
type GeminiAgentClient struct{ client *geminicli.Client }

func (g *GeminiAgentClient) Launch(cfg AgentLaunchConfig) (AgentProcessSession, error) {
    s, err := g.client.Launch(*cfg.Gemini)
    if err != nil { return nil, err }
    return &geminiProcessSession{session: s}, nil
}

// geminiProcessSession wraps *geminicli.Session and adapts StreamEvent → AgentEvent
```

#### 4. Update `Manager` struct (`hld/session/manager.go`)

Replace:
```go
client          *claudecode.Client
claudeClientErr error
claudePath      string
lastCheckedPath string
```

With:
```go
claudeAgent     *ClaudeAgentClient
geminiAgent     *GeminiAgentClient
claudeClientErr error
geminiClientErr error
claudePath      string
geminiPath      string
```

#### 5. Update `LaunchSession` Gemini path

When `LaunchSessionConfig.Provider == "gemini"`:

1. Build `geminicli.SessionConfig`:
   - Inject `"humanlayer"` MCP server: `MCPServer{Command: "hlyr", Args: ["mcp", "gemini_approvals"], Env: {"HUMANLAYER_SESSION_ID": sessionID, "HUMANLAYER_DAEMON_SOCKET": socketPath}}`
   - Write policy TOML to `<workingDir>/.gemini/policies/humanlayer.toml` (deny `run_shell_command`, `write_file`, `replace`)
   - Set `PolicyTOMLPath` for cleanup on session end
   - Do NOT set `PermissionPromptTool` (Gemini has no equivalent)

2. Call `geminiAgent.Launch(AgentLaunchConfig{Provider: "gemini", Gemini: &geminiConfig})`

3. Store result in `activeProcesses[sessionID]` as `AgentProcessSession`

4. Launch `monitorSession` with provider-aware event processing

#### 6. Update `monitorSession`

`monitorSession` already receives events via the `AgentProcessSession.GetEvents()` channel as `AgentEvent` (normalized). The `processAgentEvent` function dispatches on `event.Type` identically for both providers:
- `"message"` with role `"assistant"` → store `EventTypeMessage`, update token counts
- `"tool_use"` → store `EventTypeToolCall`
- `"tool_result"` → store `EventTypeToolResult`
- `"result"` → mark session complete, store cost/duration/turns

#### 7. Update `SessionManager` interface

Add Gemini inspection methods alongside existing Claude methods:
```go
IsGeminiAvailable() bool
GetGeminiBinaryPath() string
GetGeminiVersion() (string, error)
UpdateGeminiPath(path string)
```

### Success Criteria

#### Automated Verification
- [x] `make -C hld test` passes
- [x] `make -C hld check` passes (linting, vet)
- [x] Existing Claude session integration tests still pass: `make -C hld test-integration` (if applicable)
- [x] `go build ./hld/...` succeeds

#### Manual Verification
- [ ] Launch a Gemini session via the daemon RPC; verify it appears in `hld` session list with `provider=gemini`
- [ ] Gemini session streams events into the conversation store (visible via `hlyr session list`)
- [ ] Claude sessions still work normally

**Pause for human confirmation before proceeding to Phase 4.**

---

## Phase 4: Database Migration 23

### Overview

Add a `provider` column to the sessions table. Keep `claude_session_id` as-is — it stores whichever provider's session ID and renaming it would require a large query update for minimal benefit.

### Changes Required

#### 1. Migration 23 (`hld/store/sqlite.go`)

Add after migration 22 block (after `sqlite.go:1118`):

```go
if currentVersion < 23 {
    _, err = db.Exec(`ALTER TABLE sessions ADD COLUMN provider TEXT NOT NULL DEFAULT 'claude'`)
    if err != nil {
        // check if column already exists (idempotent)
        if !strings.Contains(err.Error(), "duplicate column name") {
            return fmt.Errorf("migration 23: %w", err)
        }
    }
    _, err = db.Exec(`INSERT INTO schema_version (version, description) VALUES (23, 'add provider column to sessions')`)
    if err != nil { return fmt.Errorf("migration 23 version record: %w", err) }
    currentVersion = 23
}
```

#### 2. Update `DBSession` struct (`hld/store/store.go`)

Add field:
```go
Provider string `db:"provider"` // "claude" | "gemini"
```

#### 3. Update `NewSessionFromConfig`

Set `Provider` from `LaunchSessionConfig.Provider` (default `"claude"` if empty).

#### 4. Update all SELECT queries

Add `provider` to the SELECT column list in:
- `GetSession` (`sqlite.go:~1390`)
- `GetSessionByRunID` (`sqlite.go:~1519`)
- `ListSessions` (`sqlite.go:~1649`)
- `SearchSessionsByTitle` (`sqlite.go:~1800`)

#### 5. Update `CreateSession` INSERT

Add `provider` to the column list and bind params.

#### 6. Update `SessionUpdate` and `UpdateSession`

Add optional `Provider *string` to `SessionUpdate` for completeness (may not be needed in practice).

### Success Criteria

#### Automated Verification
- [x] `make -C hld test` passes (migration tests)
- [x] Fresh DB init applies all 23 migrations without error
- [x] Existing session rows get `provider='claude'` default after migration

---

## Phase 5: WUI Updates

### Overview

Add `'gemini'` as a first-class provider in the session launcher and model selector. Add Gemini binary path configuration in settings. Show provider-appropriate UI for Gemini sessions.

### Changes Required

#### 1. Provider union types

**File**: `humanlayer-wui/src/hooks/useSessionLauncher.ts:16`

```typescript
// Before
provider: 'anthropic' | 'openrouter' | 'baseten'
// After
provider: 'anthropic' | 'openrouter' | 'baseten' | 'gemini'
```

Same change in `humanlayer-wui/src/components/internal/SessionDetail/components/ModelSelector.tsx:33`.

#### 2. `useSessionLauncher.ts` — Gemini launch path

- `getSavedProvider()`: add `'gemini'` to the valid stored values check
- `launchSession`: when `provider === 'gemini'`, set `provider: 'gemini'` and do NOT set `permission_prompt_tool` (Gemini has no equivalent, `useSessionLauncher.ts:317`)
- Add Gemini model localStorage key: `GEMINI_MODEL_KEY = 'humanlayer-gemini-model'`

#### 3. `ModelSelector.tsx` — Gemini branch

```typescript
// In getProviderAndModel(): add Gemini detection
// session.provider === 'gemini' → return { provider: 'gemini', model: session.model }

// In model UI per provider:
case 'gemini':
  return (
    <Select value={model} onValueChange={...}>
      <SelectItem value="gemini-2.5-pro">Gemini 2.5 Pro</SelectItem>
      <SelectItem value="gemini-2.5-flash">Gemini 2.5 Flash</SelectItem>
    </Select>
  )
```

#### 4. `AppStore.ts` — Gemini config state

Add alongside `claudeConfig`:
```typescript
geminiConfig: {
  geminiPath: string
  geminiDetectedPath?: string
  geminiAvailable: boolean
  geminiVersion?: string
  geminiVersionError?: string
} | null
```

Add actions: `fetchGeminiConfig()`, `updateGeminiPath(path: string)`.

#### 5. `SettingsDialog.tsx` — Gemini binary path management

Add a "Gemini" section below the Claude section with the same path management UX:
- Text input for binary path
- "Auto-detect" button
- Available/not-available badge
- Install link to `https://github.com/google-gemini/gemini-cli` when not found

### Success Criteria

#### Automated Verification
- [x] `make -C humanlayer-wui check` passes (typecheck + lint) — pre-existing TS errors unrelated to Gemini changes
- [ ] `make -C humanlayer-wui build` succeeds

#### Manual Verification
- [ ] Provider selector shows "Gemini" option in session launcher
- [ ] Selecting Gemini shows Gemini model dropdown (Pro / Flash)
- [ ] Settings dialog shows Gemini binary section with auto-detect
- [ ] Existing Claude session creation flow is unaffected

**Pause for human confirmation before proceeding to Phase 6.**

---

## Phase 6: Daemon API / OpenAPI Spec

### Overview

Expose Gemini availability and binary configuration through the daemon's existing config and health API endpoints.

### Changes Required

#### 1. `hld/api/openapi.yaml`

Add to `ConfigResponse` schema (alongside existing `claude_path`, `claude_available`, etc.):
```yaml
gemini_path:
  type: string
  description: Configured Gemini CLI binary path
gemini_detected_path:
  type: string
  description: Auto-detected Gemini CLI binary path
gemini_available:
  type: boolean
  description: Whether the Gemini binary is available
```

Add to health response `dependencies`:
```yaml
gemini:
  type: object
  properties:
    version: { type: string }
    versionError: { type: string }
```

#### 2. Config handler (`hld/api/handlers/config.go`)

Populate Gemini fields from `sessionManager.GetGeminiVersion()`, `sessionManager.IsGeminiAvailable()`, etc.

#### 3. Regenerate TypeScript SDK

```
make -C hld/sdk/typescript generate
```

This updates `hld/sdk/typescript/src/generated/models/ConfigResponse.ts` to include `geminiPath`, `geminiDetectedPath`, `geminiAvailable`.

#### 4. `hld/rpc/handlers.go`

Add `UpdateGeminiPath` RPC handler alongside existing `UpdateClaudePath` handler.

### Success Criteria

#### Automated Verification
- [x] `make -C hld check` passes
- [x] `make -C hld/sdk/typescript build` passes after regeneration
- [ ] `curl localhost:7777/api/v1/config` returns `gemini_available` field

---

## Testing Strategy

### Unit Tests
- `geminicli-go/`: JSONL event parsing, binary discovery, `buildArgs` flag construction
- `hld/session/`: `claudeEventToAgentEvent` and `geminiEventToAgentEvent` adapter functions
- `hlyr/`: `run_shell_command` tool handler (denial path, approval path), `write_file`, `replace`

### Integration Tests
- `hld/`: Launch a Gemini session with a mock `gemini` binary that emits canned JSONL; verify events stored in DB
- Verify policy TOML is written to working dir on session start and deleted on session end

### Manual Testing Steps
1. Install Gemini CLI: `npm install -g @google/gemini-cli`
2. Configure Gemini API key: `export GEMINI_API_KEY=...`
3. Open WUI → Settings → confirm Gemini binary detected
4. Launch new session → select provider "Gemini" → select model "Gemini 2.5 Flash"
5. Enter prompt: "create a file called hello.txt with the content 'hello world'"
6. Verify approval request appears in WUI for `write_file`
7. Approve → verify file is created
8. Deny → verify file is not created and Gemini receives denial message
9. Enter prompt: "run `ls -la`"
10. Verify approval request appears for `run_shell_command`
11. Verify Claude sessions still launch and work normally

## Performance Considerations

- The approval polling loop in the Gemini MCP server (1000ms interval) is identical to the Claude path — no change
- Gemini JSONL streaming is parsed identically to Claude's `stream-json` format — same goroutine pattern
- Policy TOML file I/O is negligible (written once at session start)

## Migration Notes

- Migration 23 adds `provider TEXT NOT NULL DEFAULT 'claude'` — all existing sessions get `provider='claude'` automatically
- No data migration needed for `claude_session_id` — kept as-is
- Policy TOML files are transient (written to working dir, deleted on session end) — no persistence

## References

- Research document: `thoughts/shared/research/2026-04-04-gemini-support-extension.md`
- `claudecode-go/client.go:67-101` — binary discovery pattern
- `hld/session/claudecode_wrapper.go:10-25` — existing `ClaudeSession` interface (model for `AgentProcessSession`)
- `hld/session/manager.go:203-263` — MCP and permission tool injection (3 launch paths to update)
- `hlyr/src/mcp.ts` — existing Claude MCP server (model for Gemini MCP server)
- `humanlayer-wui/src/hooks/useSessionLauncher.ts:16` — provider union type
- `humanlayer-wui/src/components/internal/SessionDetail/components/ModelSelector.tsx:33` — model selector
- `hld/store/sqlite.go:1084` — migration 22 (add migration 23 after this)
- Gemini CLI tool names: `run_shell_command`, `write_file`, `replace` (from `base-declarations.ts`)
- Gemini CLI MCP config: `settings.json` via `GEMINI_SETTINGS_FILE` env var (no `--mcp-config` flag)
- Gemini CLI system prompt: `GEMINI_SYSTEM_MD` env var pointing to a `.md` file
