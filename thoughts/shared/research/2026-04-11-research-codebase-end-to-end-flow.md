---
date: 2026-04-11T00:00:00-07:00
researcher: Dominic Chan
git_commit: f8bc66090adc48e1845e8f2ed2266addad8cfada
branch: gemini-strategy1
repository: humanlayer
topic: "End-to-end flow of the /research_codebase feature from WUI to LLM and back"
tags: [research, codebase, wui, hld, claudecode-go, hlyr, mcp, slash-commands, sse, architecture]
status: complete
last_updated: 2026-04-11
last_updated_by: Dominic Chan
last_updated_note: "Added follow-up research for Gemini proxy deep dive"
---

# Research: End-to-End Flow of `/research_codebase`

**Date**: 2026-04-11
**Researcher**: Dominic Chan
**Git Commit**: f8bc66090adc48e1845e8f2ed2266addad8cfada
**Branch**: gemini-strategy1
**Repository**: humanlayer

## Research Question

Explain end-to-end how the `/research_codebase` feature works — from the UI when the command is sent, how WUI sends the request to HLD, how HLD interacts with Claude Code (including prompt construction), how Claude Code sends commands to the underlying LLM (translating to API format), how the LLM and Claude Code respond back to HLD, HLD back to WUI, and eventually how the response is rendered. Include code-level details and diagrams.

## Summary

The `/research_codebase` flow spans 6 layers: **WUI** (React/TipTap) → **HTTP REST API** → **HLD daemon** (Go/Gin) → **claudecode-go SDK** → **Claude Code CLI** (subprocess) → **Anthropic API** (or proxy). The slash command itself is a static Markdown file (`.claude/commands/research_codebase.md`) that Claude Code's built-in command system expands into a system prompt. The WUI sends the command text via `POST /api/v1/sessions/{id}/continue`, HLD launches a Claude Code subprocess with `--resume --fork` flags passing the command as the query, the Claude CLI calls the Anthropic Messages API internally, and streaming JSON events flow back through stdout pipes → HLD event processing → SQLite storage → SSE push + HTTP polling → React rendering with Markdown/syntax highlighting.

## End-to-End Architecture Diagram

```
┌──────────────────────────────────────────────────────────────────────┐
│                            USER                                      │
│                    Types "/research_codebase"                         │
└──────────────────────┬───────────────────────────────────────────────┘
                       │
                       ▼
┌──────────────────────────────────────────────────────────────────────┐
│  LAYER 1: WUI (humanlayer-wui)  —  React + TipTap + Zustand         │
│                                                                      │
│  ResponseEditor.tsx ──► SlashCommandList.tsx ──► useSessionActions.ts │
│       (TipTap)         (autocomplete popup)     (submit handler)     │
│           │                    │                       │             │
│           │    GET /api/v1/slash-commands               │             │
│           │    ◄───────────────┘                       │             │
│           │                                            │             │
│           └──── User presses Cmd+Enter ────────────────┘             │
│                                                                      │
│  POST /api/v1/sessions/{id}/continue  { "query": "/research..." }    │
└──────────────────────┬───────────────────────────────────────────────┘
                       │  HTTP (JSON)
                       ▼
┌──────────────────────────────────────────────────────────────────────┐
│  LAYER 2: HLD Daemon (hld/)  —  Go + Gin HTTP + Event Bus           │
│                                                                      │
│  http_server.go ──► sessions.go:ContinueSession() ──► manager.go    │
│    (Gin router)       (HTTP handler)                  (session mgr)  │
│                                                            │         │
│  Builds SessionConfig:                                     │         │
│    - SessionID = parent's ClaudeSessionID                  │         │
│    - ForkSession = true                                    │         │
│    - Query = "/research_codebase ..."                      │         │
│    - MCPConfig with codelayer server injected              │         │
│    - PermissionPromptTool = mcp__codelayer__request_perm   │         │
│                                                            │         │
│  Calls client.Launch(config)                               │         │
└──────────────────────┬───────────────────────────────────────────────┘
                       │  exec.Command() subprocess
                       ▼
┌──────────────────────────────────────────────────────────────────────┐
│  LAYER 3: claudecode-go SDK  —  Go process wrapper                   │
│                                                                      │
│  client.go:Launch()                                                  │
│    buildArgs() → constructs CLI flags:                               │
│      claude --resume <id> --fork-session                             │
│             --output-format stream-json --verbose                    │
│             --mcp-config /tmp/mcp-config-xxx.json                    │
│             --permission-prompt-tool mcp__codelayer__request_perm    │
│             --print -- "/research_codebase ..."                      │
│                                                                      │
│    cmd.Start() → subprocess launched                                 │
│    stdout pipe → parseStreamingJSON() goroutine                      │
│    Events channel (buffered 100) ← line-by-line JSON parsing         │
└──────────────────────┬───────────────────────────────────────────────┘
                       │  CLI subprocess (stdin/stdout/stderr)
                       ▼
┌──────────────────────────────────────────────────────────────────────┐
│  LAYER 4: Claude Code CLI  —  Anthropic's CLI application            │
│                                                                      │
│  1. Reads --resume <id> → loads prior conversation from local store  │
│  2. Reads --fork-session → creates a new branch of that convo       │
│  3. Reads --mcp-config → starts codelayer MCP server subprocess     │
│  4. Reads --print -- <query> → uses query as user message           │
│  5. Reads .claude/commands/research_codebase.md → expands into      │
│     system prompt with full instructions                             │
│  6. Sends Messages API request to Anthropic (or proxy)              │
│  7. Streams JSON events to stdout (one per line)                    │
└──────────────────────┬───────────────────────────────────────────────┘
                       │  HTTPS (Anthropic Messages API)
                       ▼
┌──────────────────────────────────────────────────────────────────────┐
│  LAYER 5: LLM API  —  Anthropic Messages API (or proxy)             │
│                                                                      │
│  Direct: POST https://api.anthropic.com/v1/messages                  │
│    OR                                                                │
│  Proxy:  POST http://localhost:{port}/api/v1/anthropic_proxy/{id}/   │
│          v1/messages                                                 │
│    → HLD transforms Anthropic format → OpenAI format                │
│    → Forwards to OpenRouter / Vertex AI / BaseTen                   │
│    → Transforms response back to Anthropic format                   │
│                                                                      │
│  Request body: Anthropic Messages API format                         │
│    { model, messages, tools, system, stream: true, ... }            │
│  Response: SSE stream of content_block_delta events                  │
└──────────────────────┬───────────────────────────────────────────────┘
                       │  Response flows back up
                       ▼
┌──────────────────────────────────────────────────────────────────────┐
│  LAYER 6: Response Propagation (reverse path)                        │
│                                                                      │
│  LLM response → Claude Code CLI processes internally                 │
│    → Emits stream-json events on stdout                              │
│    → parseStreamingJSON() reads each line                            │
│    → Sends to Session.Events channel                                 │
│    → monitorSession() goroutine in HLD reads events                  │
│    → processStreamEvent() stores ConversationEvents in SQLite        │
│    → eventBus.Publish() pushes to SSE subscribers                    │
│    → WUI polls GET /sessions/{id}/messages every 1000ms              │
│    → Zustand store updates → React re-renders                        │
│    → ConversationStream → ConversationEventRow → MarkdownRenderer   │
└──────────────────────────────────────────────────────────────────────┘
```

## Detailed Findings

### Layer 1: WUI — Command Entry and Submission

#### Slash Command Autocomplete

When the user types `/` at the start of a line in the TipTap editor, the `slash-command` Mention extension triggers:

- **Extension config**: `ResponseEditor.tsx:558-682` — `Mention.extend({ name: 'slash-command' })` with `char: '/'`, `startOfLine: true`
- **Autocomplete popup**: `SlashCommandList.tsx:27` — fetches commands from `GET /api/v1/slash-commands?working_dir=...&query=/`
- **Command selection**: `SlashCommandList.tsx:90-99` — inserts a `slash-command` TipTap node with `{ id: cmd.name, label: cmd.name }`

#### Message Submission

When the user presses Cmd+Enter or clicks Send:

1. `ActiveSessionInput.tsx:171` — `handleSubmit()` routes to `handleContinueSession()` for active sessions
2. `useSessionActions.ts:59-85` — `handleContinueSession()` walks the TipTap JSON tree via `processNode()`, extracting `node.attrs.id` for `slash-command` nodes to produce plain text like `/research_codebase explain how...`
3. `useSessionActions.ts:93-106` — `checkUnsupportedCommand()` gates blocked commands (`/clear`, `/compact`, `/help`, etc.)
4. `useSessionActions.ts:123` — calls `daemonClient.continueSession(sessionId, messageToSend)`

#### HTTP Request

- `http-client.ts:300-309` — `HTTPDaemonClient.continueSession()` calls `HLDClient.continueSession()`
- SDK `SessionsApi.ts:514` — `POST /api/v1/sessions/{id}/continue` with JSON body `{ "query": "/research_codebase ..." }`
- Base URL resolved by `http-config.ts:9-44`: checks `window.__HUMANLAYER_DAEMON_URL` → localStorage → env var → Tauri port → fallback `http://localhost:7777`

```
Sequence: Keystroke → TipTap Editor → slash-command node → Cmd+Enter
  → processNode() → plain text "/research_codebase ..."
  → checkUnsupportedCommand() → pass
  → POST /api/v1/sessions/{id}/continue { "query": "..." }
```

### Layer 2: HLD Daemon — Request Processing and Session Launch

#### HTTP Server and Routing

- `http_server.go:60-189` — Gin engine with CORS, gzip, request ID middleware
- `http_server.go:126-129` — Routes registered via `api.RegisterHandlers(v1, strictHandler)` from OpenAPI codegen
- `handlers/server.go:8-27` — `ServerImpl` embeds `*SessionHandlers`, implements `api.StrictServerInterface`

#### ContinueSession Handler

`sessions.go:1011` — `SessionHandlers.ContinueSession()`:
1. Assembles `session.ContinueSessionConfig{ParentSessionID, Query}`
2. Calls `h.manager.ContinueSession()`

#### Session Manager — ContinueSession

`manager.go:1434` — `Manager.ContinueSession()`:
1. Fetches parent session from SQLite; validates status is completed/interrupted/running/failed
2. If parent is running: calls `InterruptSession()` and waits for exit
3. Builds `claudecode.SessionConfig` with:
   - `SessionID = parentSession.ClaudeSessionID` (triggers `--resume`)
   - `ForkSession = true` (triggers `--fork-session`)
   - `Query = "/research_codebase ..."`
4. Inherits MCP servers, AllowedTools, DisallowedTools from parent
5. **Always injects the `codelayer` MCP server** (`manager.go:1684-1696`):
   ```json
   {
     "command": "hlyr",
     "args": ["mcp", "claude_approvals"],
     "env": {
       "HUMANLAYER_SESSION_ID": "<child-sessionID>",
       "HUMANLAYER_DAEMON_SOCKET": "<socket-path>"
     }
   }
   ```
6. Sets `PermissionPromptTool = "mcp__codelayer__request_permission"` if empty
7. Creates new session record in SQLite with `ParentSessionID` set
8. Calls `client.Launch(config)` (line 1786)
9. Stores process in `activeProcesses[sessionID]`, starts `monitorSession()` goroutine

```
POST /api/v1/sessions/{id}/continue
  → SessionHandlers.ContinueSession()
  → Manager.ContinueSession()
    → Fetch parent, interrupt if running
    → Build SessionConfig (--resume --fork, MCP injection)
    → client.Launch(config)
    → go monitorSession(...)
```

### Layer 3: claudecode-go SDK — Process Management

#### Argument Construction

`client.go:183-311` — `buildArgs()` translates `SessionConfig` fields to CLI flags:

| Config field | CLI flag |
|---|---|
| `SessionID` | `--resume <id>` |
| `ForkSession` | `--fork-session` |
| `OutputFormat: "stream-json"` | `--output-format stream-json` |
| `OutputStreamJSON: true` | forces `--verbose` |
| `MCPConfig` | `--mcp-config /tmp/mcp-config-xxx.json` |
| `PermissionPromptTool` | `--permission-prompt-tool mcp__codelayer__request_permission` |
| `Query` | `--print -- "/research_codebase ..."` |

#### Process Launch

`client.go:314-418` — `Launch()`:
1. `exec.Command(claudePath, args...)` — creates subprocess
2. Sets `cmd.Env` (merged `os.Environ()` + custom vars) and `cmd.Dir`
3. Creates stdout/stderr pipes
4. `cmd.Start()` — subprocess begins executing
5. Creates `Session` with `Events chan StreamEvent` (buffered 100)
6. Starts `parseStreamingJSON()` goroutine reading stdout line-by-line with 10MB buffer
7. Starts `cmd.Wait()` goroutine that closes `session.done` after parsing completes

**Communication is exclusively via stdout/stderr pipes. No WebSocket, HTTP, or IPC sockets.**

### Layer 4: Claude Code CLI — Prompt Expansion and LLM Interaction

#### Slash Command Expansion

The Claude Code CLI is Anthropic's application (not in this repo). When it receives a query starting with `/research_codebase`:

1. It reads `.claude/commands/research_codebase.md` from the project directory
2. The file's YAML frontmatter specifies `model: opus` and `description: "Document codebase as-is..."`
3. The Markdown body becomes the system prompt / instructions for that conversation turn
4. The query arguments (text after the command name) are passed as additional context

The skill file `.claude/commands/research_codebase.md` contains the full prompt engineering: instructions to decompose the research, spawn sub-agents using the `Task` tool, and write a research document. Sub-agents are defined in `.claude/agents/*.md` (e.g., `codebase-analyzer.md`, `codebase-locator.md`).

#### LLM API Call

Claude Code internally calls the **Anthropic Messages API**:

- **Direct**: `POST https://api.anthropic.com/v1/messages` with the user's API key
- **Proxy** (when `ProxyEnabled`): `POST http://localhost:{port}/api/v1/anthropic_proxy/{sessionID}/v1/messages` — HLD's proxy endpoint

The request body follows the Anthropic Messages API format:
```json
{
  "model": "claude-opus-4-6",
  "messages": [{"role": "user", "content": "...expanded prompt..."}],
  "tools": [{"name": "Bash", ...}, {"name": "Read", ...}, ...],
  "system": "...system prompt from skill file...",
  "stream": true,
  "max_tokens": 8192
}
```

#### Proxy Transform (when enabled)

`proxy.go:168` — `ProxyAnthropicRequest()`:
- If OpenRouter/BaseTen/Vertex AI is configured, `proxy_transform.go:12` transforms Anthropic → OpenAI format
- On response, `proxy_transform.go:271` transforms OpenAI → Anthropic format back
- For Vertex AI, streaming is forced off (`proxy.go:296-305`)

#### Streaming JSON Output

Claude Code emits one JSON object per line on stdout. The event sequence:

1. **System init**: `{"type":"system","subtype":"init","session_id":"...","model":"...","tools":[...]}`
2. **Assistant messages**: `{"type":"assistant","message":{"content":[{"type":"text","text":"..."}]}}`
3. **Tool use**: `{"type":"assistant","message":{"content":[{"type":"tool_use","name":"Bash","input":{...}}]}}`
4. **Tool results**: `{"type":"user","message":{"content":[{"type":"tool_result","tool_use_id":"...","content":"..."}]}}`
5. **Final result**: `{"type":"result","subtype":"success","session_id":"...","total_cost_usd":0.05}`

### Layer 5: Response Propagation — Claude Code → HLD → WUI

#### monitorSession Goroutine

`manager.go:548` — reads from `claudeSession.GetEvents()` channel:

1. **First event with session_id**: captures `claudeSessionID`, stores in DB, calls `injectQueryAsFirstEvent()` (line 600-626) which writes a `ConversationEvent{Role:"user", Content:query}` with `Sequence:1`
2. **Each event**: stored as raw JSON via `m.store.StoreRawEvent()` (line 578)
3. **processStreamEvent()** (line 944) dispatches by type:
   - `system/init` → extracts model name, updates session DB record
   - `assistant` with text → stores `ConversationEvent{EventType:"message", Role:"assistant"}`
   - `assistant` with `tool_use` → stores `ConversationEvent{EventType:"tool_call", ToolName, ToolInputJSON}`
   - `user` with `tool_result` → stores `ConversationEvent{EventType:"tool_result"}`
   - Token usage → updates `InputTokens`, `OutputTokens`, etc. in session record
4. **Event bus publish**: `eventBus.Publish(bus.Event{Type: "conversation_updated", Data: {"session_id": ...}})` for each stored event

#### Event Bus and SSE

- `bus/events.go:12` — in-memory pub/sub with buffered channels (100 events per subscriber)
- `sse.go:42` — `SSEHandler.StreamEvents()` at `GET /api/v1/stream/events`:
  - Sets `Content-Type: text/event-stream`
  - Subscribes to event bus with filter by `eventTypes`, `sessionId`
  - Writes `data: {json}\n\n` for each event, flushes immediately
  - Sends `: keepalive\n\n` every 30 seconds

#### WUI Event Subscription

- `useSubscriptions.ts:19-135` — `useSessionSubscriptions()` subscribes to SSE for `session_status_changed`, `new_approval`, `approval_resolved`, `session_settings_changed`
- These drive session metadata updates in Zustand — **not** conversation content

#### WUI Conversation Polling

- `useConversation.ts` — polls `GET /api/v1/sessions/{id}/messages` every **1000ms**
- `http-client.ts:541` — `daemonClient.getConversation()` → `HLDClient.getSessionMessages()`
- Response is a `ConversationEvent[]` array stored via `updateActiveSessionConversation()` into Zustand
- **There is no true streaming** — the 1000ms poll simulates real-time updates

```
Claude CLI stdout (JSON lines)
  → parseStreamingJSON() goroutine (10MB buffer, line-by-line)
  → Session.Events channel (buffered 100)
  → monitorSession() goroutine
    → processStreamEvent() → SQLite INSERT (ConversationEvent rows)
    → eventBus.Publish("conversation_updated")
  → SSE endpoint → WUI EventSource (metadata only)
  → WUI polls GET /sessions/{id}/messages every 1000ms
  → Zustand store update → React re-render
```

### Layer 6: WUI — Response Rendering

#### Component Hierarchy

```
SessionDetailRouter.tsx
  └─ ActiveSession.tsx
       ├─ ConversationStream.tsx          (event list)
       │   ├─ useConversation()           (1000ms polling)
       │   ├─ useTaskGrouping()           (groups sub-agent events)
       │   └─ map(eventsToRender) →
       │       ├─ TaskGroupEventRow.tsx    (collapsible sub-agent group)
       │       └─ ConversationEventRow.tsx (per-event renderer)
       │           ├─ ConversationEventRowShell  (layout: icon + content + timestamp)
       │           ├─ AssistantMessageContent → MarkdownRenderer
       │           ├─ UserMessageContent → MarkdownRenderer
       │           ├─ BashToolCallContent
       │           ├─ EditToolCallContent → DiffViewer
       │           ├─ ReadToolCallContent
       │           ├─ TaskToolCallContent
       │           ├─ MCPToolCallContent
       │           ├─ TodoWriteToolCallContent
       │           └─ ... (15+ tool-specific renderers)
       └─ ActiveSessionInput.tsx          (TipTap editor)
```

#### Event Processing in ConversationStream

`ConversationStream.tsx:17`:
1. `ToolResult` events are indexed by `toolResultForId` into `toolResultsByKey` — they are NOT rendered directly but passed as props to their corresponding tool call
2. `useTaskGrouping()` groups events with `parentToolUseId` under their parent `Task` tool call
3. Only `rootEvents` (top-level) are rendered; sub-task events appear nested under collapsed `TaskGroupEventRow`

#### ConversationEventRow Dispatch

`ConversationEventRow.tsx:349` — a large `if/else if` chain dispatches by `eventType` + `toolName`:

| eventType | toolName | Component |
|---|---|---|
| `tool_call` | `Bash` | `BashToolCallContent` |
| `tool_call` | `Read` | `ReadToolCallContent` |
| `tool_call` | `Write` | `WriteToolCallContent` |
| `tool_call` | `Edit` | `EditToolCallContent` |
| `tool_call` | `Grep` | `GrepToolCallContent` |
| `tool_call` | `Task` | `TaskToolCallContent` |
| `tool_call` | `TodoWrite` | `TodoWriteToolCallContent` |
| `tool_call` | `mcp__*` | `MCPToolCallContent` |
| `tool_call` | other | `UnknownToolCallContent` |
| `message` | — (assistant) | `AssistantMessageContent` |
| `message` | — (user) | `UserMessageContent` |

#### Markdown Rendering

`MarkdownRenderer.tsx:185`:
- Uses `ReactMarkdown` with `remark-gfm` for GFM tables, strikethrough
- Custom components: headings prepend `#` chars, code blocks use `PrismLight` syntax highlighter
- Registered languages: json, ts, tsx, js, jsx, py, go, rust, bash, lua, clojure, zig
- Terminal-aesthetic CSS via `prose-terminal` class (`markdown-terminal.css`)
- Copy-to-clipboard button on code blocks with 2s feedback

#### Approval UI

If `event.approvalStatus === 'pending'`, the tool call content is wrapped in `ApprovalWrapper` (lines 665-715) rendering Approve/Deny buttons. The `codelayer` MCP server's `request_permission` tool triggers this flow.

#### Auto-Scroll

`useAutoScroll.ts` — tracks whether user was at bottom (2.5% threshold); scrolls to bottom on new content after 50ms delay; user scrolling up disables auto-scroll.

## Complete Sequence Diagram

```
User          WUI (React)           HLD (Go)         claudecode-go      Claude CLI        Anthropic API
 │                │                    │                   │                 │                  │
 │ Type /research │                    │                   │                 │                  │
 │───────────────►│                    │                   │                 │                  │
 │                │ GET /slash-commands │                   │                 │                  │
 │                │───────────────────►│                   │                 │                  │
 │                │◄───────────────────│                   │                 │                  │
 │                │ [{name:"research_  │                   │                 │                  │
 │                │   codebase",...}]   │                   │                 │                  │
 │ Select command │                    │                   │                 │                  │
 │ + Cmd+Enter    │                    │                   │                 │                  │
 │───────────────►│                    │                   │                 │                  │
 │                │ processNode()      │                   │                 │                  │
 │                │ extract text       │                   │                 │                  │
 │                │                    │                   │                 │                  │
 │                │ POST /sessions/{id}/continue           │                 │                  │
 │                │ {"query":"/research_codebase ..."}     │                 │                  │
 │                │───────────────────►│                   │                 │                  │
 │                │                    │ ContinueSession() │                 │                  │
 │                │                    │ Fetch parent sess  │                 │                  │
 │                │                    │ Build SessionConfig│                 │                  │
 │                │                    │ Inject codelayer   │                 │                  │
 │                │                    │   MCP server       │                 │                  │
 │                │                    │───────────────────►│                 │                  │
 │                │                    │ client.Launch()    │                 │                  │
 │                │                    │                    │ buildArgs()     │                  │
 │                │                    │                    │ exec.Command()  │                  │
 │                │                    │                    │────────────────►│                  │
 │                │                    │                    │ cmd.Start()     │                  │
 │                │                    │                    │                 │                  │
 │                │                    │                    │                 │ Read .claude/    │
 │                │                    │                    │                 │ commands/        │
 │                │                    │                    │                 │ research_        │
 │                │                    │                    │                 │ codebase.md      │
 │                │                    │                    │                 │                  │
 │                │                    │                    │                 │ POST /v1/messages│
 │                │                    │                    │                 │─────────────────►│
 │                │                    │                    │                 │                  │
 │                │                    │                    │                 │◄─────────────────│
 │                │                    │                    │                 │ SSE stream       │
 │                │                    │                    │                 │                  │
 │                │                    │                    │◄────────────────│                  │
 │                │                    │                    │ stdout JSON     │                  │
 │                │                    │                    │ events (stream) │                  │
 │                │                    │                    │                 │                  │
 │                │                    │◄───────────────────│                 │                  │
 │                │                    │ Session.Events     │                 │                  │
 │                │                    │ channel            │                 │                  │
 │                │                    │                    │                 │                  │
 │                │                    │ monitorSession()   │                 │                  │
 │                │                    │ processStreamEvent()                 │                  │
 │                │                    │ → SQLite INSERT    │                 │                  │
 │                │                    │ → eventBus.Publish │                 │                  │
 │                │                    │                    │                 │                  │
 │                │ SSE: conversation_ │                    │                 │                  │
 │                │   updated          │                    │                 │                  │
 │                │◄───────────────────│                    │                 │                  │
 │                │                    │                    │                 │                  │
 │                │ GET /sessions/{id}/│messages (poll 1s)  │                 │                  │
 │                │───────────────────►│                    │                 │                  │
 │                │◄───────────────────│                    │                 │                  │
 │                │ ConversationEvent[]│                    │                 │                  │
 │                │                    │                    │                 │                  │
 │                │ Zustand update     │                    │                 │                  │
 │                │ React re-render    │                    │                 │                  │
 │                │ ConversationStream │                    │                 │                  │
 │                │ → EventRow         │                    │                 │                  │
 │                │ → MarkdownRenderer │                    │                 │                  │
 │◄───────────────│                    │                    │                 │                  │
 │ See rendered   │                    │                    │                 │                  │
 │ response       │                    │                    │                 │                  │
```

## Data Format Transformations

### 1. TipTap JSON → Plain Text (WUI)
```
TipTap document:
  { type: "doc", content: [
    { type: "paragraph", content: [
      { type: "slash-command", attrs: { id: "research_codebase" } },
      { type: "text", text: " explain the auth flow" }
    ]}
  ]}

processNode() extracts → "/research_codebase explain the auth flow"
```

### 2. HTTP Request (WUI → HLD)
```json
POST /api/v1/sessions/{id}/continue
Content-Type: application/json
X-Client: codelayer

{ "query": "/research_codebase explain the auth flow" }
```

### 3. CLI Arguments (HLD → Claude Code via claudecode-go)
```
claude --resume abc123 --fork-session \
  --output-format stream-json --verbose \
  --mcp-config /tmp/mcp-config-xyz.json \
  --permission-prompt-tool mcp__codelayer__request_permission \
  --print -- "/research_codebase explain the auth flow"
```

### 4. MCP Config File (written to /tmp/)
```json
{
  "mcpServers": {
    "codelayer": {
      "command": "hlyr",
      "args": ["mcp", "claude_approvals"],
      "env": {
        "HUMANLAYER_SESSION_ID": "child-session-uuid",
        "HUMANLAYER_DAEMON_SOCKET": "/Users/x/.humanlayer/daemon.sock"
      }
    }
  }
}
```

### 5. Claude Code → Anthropic API
```json
POST https://api.anthropic.com/v1/messages
{
  "model": "claude-opus-4-6",
  "system": "...expanded content of research_codebase.md...",
  "messages": [{"role": "user", "content": "/research_codebase explain the auth flow"}],
  "tools": [{"name": "Bash", ...}, {"name": "Read", ...}, {"name": "Task", ...}],
  "stream": true,
  "max_tokens": 8192
}
```

### 6. Streaming JSON Events (Claude Code stdout)
```jsonl
{"type":"system","subtype":"init","session_id":"new-uuid","model":"claude-opus-4-6","tools":["Bash","Read","Write",...]}
{"type":"assistant","session_id":"new-uuid","message":{"role":"assistant","content":[{"type":"text","text":"I'll research..."}],"usage":{"input_tokens":4000,"output_tokens":50}}}
{"type":"assistant","session_id":"new-uuid","message":{"role":"assistant","content":[{"type":"tool_use","id":"toolu_xxx","name":"Task","input":{"description":"Research auth","prompt":"..."}}]}}
{"type":"user","session_id":"new-uuid","message":{"role":"user","content":[{"type":"tool_result","tool_use_id":"toolu_xxx","content":"...agent findings..."}]}}
{"type":"result","subtype":"success","session_id":"new-uuid","total_cost_usd":0.12,"duration_ms":45000}
```

### 7. ConversationEvent (stored in SQLite, served to WUI)
```json
{
  "id": "evt-uuid",
  "session_id": "child-session-uuid",
  "claude_session_id": "new-uuid",
  "event_type": "message",
  "role": "assistant",
  "content": "I'll research...",
  "sequence": 2,
  "created_at": "2026-04-11T..."
}
```

## Code References

### WUI Layer
- `humanlayer-wui/src/components/internal/SessionDetail/components/ResponseEditor.tsx:558-682` — TipTap slash-command Mention extension
- `humanlayer-wui/src/components/internal/SessionDetail/components/SlashCommandList.tsx:27` — Autocomplete dropdown, fetches from HLD
- `humanlayer-wui/src/components/internal/SessionDetail/hooks/useSessionActions.ts:59-85` — `handleContinueSession()`, TipTap JSON → plain text
- `humanlayer-wui/src/lib/daemon/http-client.ts:300-309` — `continueSession()` HTTP call
- `humanlayer-wui/src/lib/daemon/http-config.ts:9-44` — Daemon URL resolution
- `humanlayer-wui/src/hooks/useConversation.ts` — 1000ms polling for conversation events
- `humanlayer-wui/src/hooks/useSubscriptions.ts:19-135` — SSE event subscription
- `humanlayer-wui/src/components/internal/ConversationStream/ConversationStream.tsx:17` — Event list renderer
- `humanlayer-wui/src/components/internal/ConversationStream/ConversationEventRow.tsx:349` — Per-event type dispatch
- `humanlayer-wui/src/components/internal/SessionDetail/MarkdownRenderer.tsx:185` — ReactMarkdown + PrismLight
- `humanlayer-wui/src/AppStore.ts` — Zustand store (sessions, conversation state)

### HLD Layer
- `hld/daemon/http_server.go:60-189` — Gin HTTP server setup and route registration
- `hld/api/handlers/sessions.go:1011` — `ContinueSession()` HTTP handler
- `hld/api/handlers/sessions.go:1602` — `GetSlashCommands()` — walks `.claude/commands/` directories
- `hld/session/manager.go:1434` — `Manager.ContinueSession()` — session fork logic
- `hld/session/manager.go:182` — `Manager.LaunchSession()` — MCP injection, client.Launch()
- `hld/session/manager.go:548` — `monitorSession()` — event loop goroutine
- `hld/session/manager.go:944` — `processStreamEvent()` — event type dispatch and DB storage
- `hld/session/manager.go:2274` — `injectQueryAsFirstEvent()` — stores user query as first conversation event
- `hld/bus/events.go:12` — In-memory pub/sub event bus
- `hld/api/handlers/sse.go:42` — SSE streaming endpoint
- `hld/api/handlers/proxy.go:168` — `ProxyAnthropicRequest()` — LLM API proxy
- `hld/api/handlers/proxy_transform.go:12` — Anthropic ↔ OpenAI format transforms

### claudecode-go SDK
- `claudecode-go/client.go:183-311` — `buildArgs()` — SessionConfig → CLI flags
- `claudecode-go/client.go:314-418` — `Launch()` — subprocess creation, pipe setup
- `claudecode-go/client.go:462-542` — `parseStreamingJSON()` — stdout line-by-line parsing
- `claudecode-go/types.go:50` — `SessionConfig` — all launch parameters
- `claudecode-go/types.go:76-105` — `StreamEvent` — JSON event schema
- `claudecode-go/types.go:264-280` — `Result` — final session result
- `claudecode-go/types.go:283-289` — `Session` — process handle with Events channel

### hlyr / Skills
- `.claude/commands/research_codebase.md` — The skill definition (prompt template)
- `.claude/agents/codebase-analyzer.md` — Sub-agent definition
- `.claude/agents/codebase-locator.md` — Sub-agent definition
- `hlyr/src/mcp.ts:19` — MCP server: `request_permission` tool implementation
- `hlyr/src/daemonClient.ts:110` — JSON-RPC 2.0 client over Unix socket
- `hlyr/src/commands/claude/init.ts:48` — `humanlayer claude init` — copies skill files to project

## Architecture Documentation

### Transport Protocols by Layer

| From → To | Protocol | Format |
|---|---|---|
| WUI → HLD | HTTP REST (TCP) | JSON request/response |
| HLD → WUI (events) | SSE (`text/event-stream`) | `data: {json}\n\n` |
| HLD → WUI (conversation) | HTTP polling (1000ms) | JSON `ConversationEvent[]` |
| HLD → Claude Code | subprocess stdout/stderr | Newline-delimited JSON |
| hlyr MCP → HLD | Unix socket JSON-RPC 2.0 | `{jsonrpc, method, params}\n` |
| Claude Code → Anthropic | HTTPS | Anthropic Messages API (SSE streaming) |
| Claude Code → HLD proxy | HTTP | Anthropic format → transformed to OpenAI → back |

### Key Design Decisions

1. **Skills are static Markdown files** — no runtime TypeScript processing. Claude Code's built-in `/command` system reads `.claude/commands/*.md` and `.claude/agents/*.md` directly.
2. **No true streaming to WUI** — conversation updates arrive via 1000ms HTTP polling. SSE is used only for metadata events (status changes, approvals).
3. **Session forking for continuations** — every `continueSession` creates a new child session by forking the parent's Claude conversation (`--resume --fork`).
4. **MCP injection** — HLD always injects a `codelayer` MCP server into every Claude session, enabling the approval workflow.
5. **Proxy-based LLM switching** — when proxy is enabled, Claude Code's API calls are redirected through HLD's proxy endpoint, which can transform and route to OpenRouter, Vertex AI, or BaseTen.

## Open Questions

- How does Claude Code internally handle the `.md` skill file expansion — does it prepend the Markdown body as a system prompt, inject it as a user message, or use `--append-system-prompt`?
- What is the exact relationship between the `--print` flag and Claude Code's interactive vs. non-interactive modes?
- How does Claude Code's internal conversation management handle the `--resume --fork` combination at the stored conversation level?

---

## Follow-up Research: Gemini Proxy Deep Dive (2026-04-11)

### Research Question

How does the HLD proxy work specifically for Gemini models? What is the full request lifecycle, format transformation, authentication, and Gemini-specific handling?

### Overview

When a session has `ProxyEnabled=true` and `ProxyBaseURL=""` (empty), HLD intercepts Claude Code's Anthropic API calls and re-routes them to the **Vertex AI OpenAI-compatible endpoint**. The transformation chain is: **Anthropic format → OpenAI chat completions format → Vertex AI** (which natively accepts OpenAI format). Responses are transformed back: **Vertex AI OpenAI response → Anthropic response format**. All Gemini calls are **forced non-streaming**.

### Architecture Diagram: Gemini Proxy Path

```
Claude Code CLI                    HLD Daemon                           Vertex AI
     │                                │                                    │
     │ POST /v1/messages              │                                    │
     │ (Anthropic format)             │                                    │
     │ To: ANTHROPIC_BASE_URL         │                                    │
     │  = localhost:{port}/api/v1/    │                                    │
     │    anthropic_proxy/{sid}/      │                                    │
     │    v1/messages                 │                                    │
     │───────────────────────────────►│                                    │
     │                                │                                    │
     │                                │ ProxyAnthropicRequest()            │
     │                                │  1. Load session from SQLite       │
     │                                │  2. Route: ProxyEnabled=true,      │
     │                                │     ProxyBaseURL="",               │
     │                                │     googleTokenSource != nil       │
     │                                │     → Vertex AI path               │
     │                                │                                    │
     │                                │  3. buildVertexAIURL()             │
     │                                │     https://{region}-aiplatform.   │
     │                                │     googleapis.com/v1beta1/        │
     │                                │     projects/{proj}/locations/     │
     │                                │     {region}/endpoints/openapi/    │
     │                                │     chat/completions               │
     │                                │                                    │
     │                                │  4. Force stream=false             │
     │                                │                                    │
     │                                │  5. transformAnthropicToOpenAI()   │
     │                                │     - system → role:system msg     │
     │                                │     - tool_result → expand 1:1    │
     │                                │     - tool_use → tool_calls        │
     │                                │     - tools → functions            │
     │                                │     - model = proxy_model_override │
     │                                │       (e.g. google/gemini-2.5-pro) │
     │                                │     - filter BatchTool             │
     │                                │     - removeURIFormat from schemas │
     │                                │                                    │
     │                                │  6. setAuthHeaders()               │
     │                                │     - ADC OAuth2 token             │
     │                                │     - Authorization: Bearer {tok}  │
     │                                │     - x-goog-user-project: {proj}  │
     │                                │                                    │
     │                                │  POST (OpenAI format, non-stream)  │
     │                                │───────────────────────────────────►│
     │                                │                                    │
     │                                │◄───────────────────────────────────│
     │                                │  OpenAI-format JSON response       │
     │                                │                                    │
     │                                │  7. transformOpenAIToAnthropic()   │
     │                                │     - choices[0].message → content │
     │                                │     - tool_calls → tool_use blocks │
     │                                │     - finish_reason → stop_reason  │
     │                                │     - usage mapping                │
     │                                │                                    │
     │◄───────────────────────────────│                                    │
     │  Anthropic-format response     │                                    │
     │  (Claude Code doesn't know     │                                    │
     │   it talked to Gemini)         │                                    │
```

### How the Proxy Gets Enabled for Gemini

#### 1. WUI Session Launch

When a user selects Gemini as the provider in `ModelSelector.tsx:254-262`:
```
proxyEnabled: true
proxyBaseUrl: ''              ← empty string signals "use Google ADC"
proxyModelOverride: 'google/gemini-2.5-pro'
proxyApiKey: undefined        ← no API key needed (ADC handles auth)
```

No API key input field is shown for Gemini — only for OpenRouter and Baseten (`ModelSelector.tsx:477`).

#### 2. HLD Session Manager

`LaunchSession()` at `manager.go:384-408` injects environment variables into the Claude Code subprocess:
```go
ANTHROPIC_BASE_URL = "http://localhost:{port}/api/v1/anthropic_proxy/{sessionID}"
ANTHROPIC_API_KEY  = "proxy-handled"   // dummy value; Claude Code requires non-empty
```

Claude Code then unknowingly sends all its Anthropic API calls to HLD's proxy endpoint.

#### 3. Proxy Routing Decision

`ProxyAnthropicRequest()` at `proxy.go:221-269` uses a priority waterfall:

| Priority | Condition | Target |
|---|---|---|
| 1 | `ProxyEnabled && ProxyBaseURL != ""` | Explicit URL (OpenRouter/Baseten) |
| 2 | `OPENROUTER_API_KEY` env var set | OpenRouter |
| 3 | `BASETEN_API_KEY` env var set | Baseten |
| **4** | **`ProxyEnabled && googleTokenSource != nil`** | **Vertex AI (Gemini)** |
| 5 | None of the above | Direct Anthropic passthrough |

Gemini hits priority 4: `ProxyEnabled=true`, `ProxyBaseURL=""`, and Google ADC was initialized at daemon startup.

### Vertex AI URL Construction

`buildVertexAIURL()` at `proxy.go:68-74`:
```
https://{location}-aiplatform.googleapis.com/v1beta1/projects/{project}/locations/{location}/endpoints/openapi/chat/completions
```

- **Project**: `GOOGLE_CLOUD_PROJECT` env var → or `quota_project_id` from ADC JSON file (`proxy.go:34-57`)
- **Location**: `GOOGLE_CLOUD_LOCATION` env var → defaults to `"us-central1"` (`proxy.go:61-66`)

This is the **Vertex AI OpenAI-compatible endpoint** — not the native Gemini API.

### Authentication

`NewProxyHandler()` at `proxy.go:76-93` initializes Google ADC at daemon startup:
```go
creds, err := google.FindDefaultCredentials(ctx, "https://www.googleapis.com/auth/cloud-platform")
```

Per-request at `setAuthHeaders()` (`proxy.go:126-148`):
- Calls `h.googleTokenSource.Token()` to get a fresh OAuth2 access token
- Sets `Authorization: Bearer {token.AccessToken}`
- Sets `x-goog-user-project: {project}` if project is known

No static API key is used.

### Format Transformation: Anthropic → OpenAI

`transformAnthropicToOpenAI()` at `proxy_transform.go:12-155`:

#### System Prompt
- Anthropic `system` (string) → `{"role":"system","content":"..."}` prepended to messages
- Anthropic `system` (array) → one `role:system` message per element; only `type:text` blocks survive

#### Messages
- `type:"text"` blocks → joined with space into `"content"` string
- `type:"tool_use"` blocks → `"tool_calls": [{"id":...,"type":"function","function":{"name":...,"arguments":"..."}}]`
- `type:"tool_result"` blocks → expanded by `expandToolResultMessages()` (see below)
- `type:"thinking"` blocks → **silently dropped** (no handling exists)
- Image blocks → **silently dropped**

#### Tool Results (Gemini-Specific)
`expandToolResultMessages()` at `proxy_transform.go:162-208`:

Gemini enforces 1:1 pairing between function calls and function responses. A single Anthropic user message containing multiple `tool_result` blocks must be split into separate `role:"tool"` messages:

```
Anthropic (single message):
  {"role":"user","content":[
    {"type":"tool_result","tool_use_id":"a","content":"result1"},
    {"type":"tool_result","tool_use_id":"b","content":"result2"}
  ]}

OpenAI (expanded to separate messages):
  {"role":"tool","tool_call_id":"a","content":"result1"},
  {"role":"tool","tool_call_id":"b","content":"result2"}
```

#### Tools
- Anthropic `tools[].input_schema` → OpenAI `tools[].function.parameters`
- `BatchTool` is filtered out entirely (`proxy_transform.go:65`)
- `removeURIFormat()` strips `"format":"uri"` from string schemas recursively (`proxy_transform.go:369-401`)
- Default `tool_choice: "auto"` if tools exist and no explicit choice

#### Model
- Uses `session["proxy_model_override"]` directly (e.g., `"google/gemini-2.5-pro"`)
- Fallback: `"openai/gpt-oss-120b"` (never reached for Gemini since `proxy_model_override` is always set)

### Gemini-Specific Behaviors

#### 1. Forced Non-Streaming
`proxy.go:295-305`:
```go
if strings.Contains(targetURL, "aiplatform.googleapis.com") {
    if stream, _ := requestBody["stream"].(bool); stream {
        requestBody["stream"] = false
    }
}
```
All Vertex AI requests are forced non-streaming because SSE-to-Anthropic stream format transform is not yet implemented.

#### 2. Retry with Exponential Backoff
`handleNonStreamingProxy()` at `proxy.go:340-434`:
- `maxRetries = 3`, initial `backoff = 5s`, doubling each attempt
- On HTTP 429: reads `Retry-After` header; uses that value if parseable, otherwise exponential backoff
- Context cancellation during retry wait returns HTTP 499

#### 3. Vertex AI Error Array Format
`proxy.go:456-463`: Vertex AI wraps errors in a JSON array (not an object):
```json
[{"error":{"message":"Model not found"}}]
```
The handler tries object format first, then falls back to array format.

#### 4. Context Limits
`rpc/types_constants.go:84-111`: All Gemini models are mapped to 1,048,576 tokens (1M context):
```go
"google/gemini-2.5-pro":        1048576,
"google/gemini-2.5-flash":      1048576,
"google/gemini-2.5-flash-lite": 1048576,
"google/gemini-3.1-pro-preview": 1048576,
// ...
```

### Response Transformation: OpenAI → Anthropic

`transformOpenAIToAnthropic()` at `proxy_transform.go:271-352`:

- `choices[0].message.content` → `[{"type":"text","text":"..."}]`
- `choices[0].message.tool_calls` → `[{"type":"tool_use","id":...,"name":...,"input":{...}}]`
- `choices[0].finish_reason` mapping:
  - `"tool_calls"` → `"tool_use"`
  - `"stop"` → `"end_turn"`
  - `"length"` → `"max_tokens"`
- Usage: `prompt_tokens` → `input_tokens`, `completion_tokens` → `output_tokens`
- If usage is nil: hardcoded fallback `input_tokens=100, output_tokens=50`
- Generated `id`: `"msg_{UnixNano}"` (not a UUID)

### Known Limitations and Edge Cases

1. **No streaming for Gemini** — all calls are non-streaming, which means Claude Code waits for the full response before seeing any output
2. **Thinking blocks dropped** — `type:"thinking"` content is silently removed in the Anthropic→OpenAI transform
3. **Images dropped** — no `type:"image"` handling exists in the transform
4. **Multi-text blocks merged** — multiple `type:"text"` blocks are joined with a space, losing block boundaries
5. **Empty usage fallback** — if Vertex AI returns no usage data, hardcoded `input_tokens=100, output_tokens=50` is used, causing inaccurate token tracking
6. **No streaming transform TODO** — `proxy.go:590-592` has a comment: "SSE transform TODO"

### Proxy Inheritance on Session Continuation

When a Gemini session is continued/forked (`manager.go:1640-1657`):
- Child session inherits `ProxyEnabled`, `ProxyBaseURL`, `ProxyModelOverride`, `ProxyAPIKey` from parent
- Request overrides take precedence over parent values if non-empty
- `ANTHROPIC_BASE_URL` injection happens again with the child's `sessionID` (`manager.go:1745-1766`)

### Code References

- `hld/api/handlers/proxy.go:68-74` — `buildVertexAIURL()`
- `hld/api/handlers/proxy.go:76-93` — Google ADC initialization
- `hld/api/handlers/proxy.go:126-148` — `setAuthHeaders()` for Vertex AI
- `hld/api/handlers/proxy.go:221-269` — Proxy routing waterfall
- `hld/api/handlers/proxy.go:295-305` — Forced non-streaming for Vertex AI
- `hld/api/handlers/proxy.go:340-434` — `handleNonStreamingProxy()` with retry
- `hld/api/handlers/proxy.go:456-463` — Vertex AI error array handling
- `hld/api/handlers/proxy_transform.go:12-155` — `transformAnthropicToOpenAI()`
- `hld/api/handlers/proxy_transform.go:162-208` — `expandToolResultMessages()` (Gemini 1:1 requirement)
- `hld/api/handlers/proxy_transform.go:271-352` — `transformOpenAIToAnthropic()`
- `hld/api/handlers/proxy_transform.go:369-401` — `removeURIFormat()` schema fix
- `hld/rpc/types_constants.go:84-111` — Gemini model context limit map
- `hld/api/mapper/mapper.go:86-109` — `ProxyModelOverride` used for context limit display
- `hld/session/manager.go:384-408` — `ANTHROPIC_BASE_URL` injection at launch
- `hld/session/manager.go:1640-1657` — Proxy config inheritance on continuation
- `humanlayer-wui/src/components/internal/SessionDetail/components/ModelSelector.tsx:254-262` — Gemini provider UI config
- `hld/store/sqlite.go:785-795` — Proxy columns DB migration
