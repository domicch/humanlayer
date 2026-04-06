# Research: What Is This Project?

**Date**: 2026-02-28
**Repository**: HumanLayer
**Git Commit**: bdea199c
**Branch**: main

## Research Question

What is this project about?

## Summary

**HumanLayer / CodeLayer** is an open-source IDE and platform for orchestrating AI coding agents, built on top of Claude Code. It brands itself as "Superhuman for Claude Code" — a keyboard-first, productivity-focused tool for running and managing AI coding sessions at scale.

The monorepo contains two interconnected project groups: **CodeLayer** (the primary product today) and the **HumanLayer SDK** (legacy, now integrated into the daemon ecosystem).

## Detailed Findings

### Project Overview

From `README.md`, the project's core value proposition is:

- **Superhuman for Claude Code** - Keyboard-first workflows designed for builders who value speed and control
- **Advanced Context Engineering** - Scale AI-first dev to your entire team, without devolving into a chaotic slop-fest
- **M U L T I C L A U D E** - Run Claude Code sessions in parallel. Worktrees? Done. Remote cloud workers? You got it.

The README describes it as "The best way to get Coding Agents to solve hard problems in complex codebases" and positions it as "Open source. Scale from your laptop to your entire team."

### Two Project Groups

#### 1. CodeLayer (Primary Product Today)

A desktop application + daemon system for managing Claude Code sessions with approval workflows.

| Component | Language | Location | Purpose |
|-----------|----------|----------|---------|
| **hld** | Go | `hld/` | Central daemon — manages Claude Code sessions, approvals, persistence (SQLite), and exposes JSON-RPC + REST APIs |
| **hlyr** | TypeScript | `hlyr/` | CLI + MCP server — bridges Claude Code to the daemon, provides `humanlayer` CLI commands |
| **humanlayer-wui** | Tauri + React | `humanlayer-wui/` | Desktop app (CodeLayer) — graphical UI for sessions, approvals, and settings with vim-style keyboard navigation |
| **claudecode-go** | Go | `claudecode-go/` | SDK for programmatically launching Claude Code from Go applications |

**Architecture Flow:**
```
Claude Code → MCP Protocol → hlyr → JSON-RPC → hld → SQLite/Events
                                         ↑         ↑
                                    CLI/TUI ─┘    WUI (Desktop App)
```

**Key Capabilities:**
- **Multi-Claude** — run parallel Claude Code sessions with worktree isolation
- **Approval workflows** — human-in-the-loop approval for dangerous tool calls
- **Context engineering** — battle-tested workflows and skills for complex codebases
- **Keyboard-first** — vim-style navigation (j/k, x, e) throughout the UI
- **Session persistence** — sessions stored in SQLite with rich history and snapshots
- **Real-time events** — server-sent events (SSE) for session updates

#### 2. HumanLayer SDK (Legacy, Integrated)

The original standalone SDKs (`humanlayer-ts`, `humanlayer-go`, `humanlayer-ts-vercel-ai-sdk`) were removed in PR #646. Their functionality now lives inside the daemon ecosystem:

- **HLD TypeScript SDK** (`hld/sdk/typescript/`) — REST client (`@humanlayer/hld-sdk`) for daemon operations
  - Provides `HLDClient` class for session management, approvals, file operations
  - Supports Node.js and browser environments
  - Works with Server-Sent Events (SSE) for real-time updates
  - REST API port: Default 7777

- **HLD Go Client** (`hld/client/`) — JSON-RPC + REST client for daemon communication
  - Implements `Client` interface with methods for session, approval, and conversation operations
  - JSON-RPC 2.0 protocol over Unix sockets (`~/.humanlayer/daemon.sock`)
  - Context-first API design (all async operations accept `context.Context`)

### Supporting Components

| Directory | Purpose |
|-----------|---------|
| `docs/` | Mintlify documentation site (user-facing) |
| `apps/daemon/` | TypeScript daemon application |
| `apps/react/` | Shared React application layer |
| `packages/contracts/` | Shared TypeScript type definitions |
| `packages/database/` | Shared database layer (Drizzle ORM) |
| `hack/` | Build scripts, worktree management, utilities |
| `.claude/` | Claude Code configuration (commands, agents, settings) |
| `.github/workflows/` | CI/CD pipelines, macOS release builds |

### Team & Origins

The project is from the team that:
- Coined the term **"context engineering"** (April 2025)
- Authored **12 Factor Agents** — principles for building reliable and scalable LLM applications
- Gave a talk at YC (August 2025) on "Advanced Context Engineering for Coding Agents"
- Host the **"AI That Works"** podcast (weekly conversations about getting the most out of today's models)

**For Teams:** The company offers tailored workflows, custom integrations, and cutting-edge advice for organizations wanting to scale AI-first development (contact: contact@humanlayer.dev).

### Technology Stack

**TypeScript Projects:**
- Uses either npm or bun (check `package.json` for which)
- Testing frameworks: Jest or Vitest (check `package.json`)
- Build tools vary by project

**Go Projects:**
- Go versions range from 1.21 to 1.24 (check `go.mod` per project)
- Some projects have `Makefile` with available commands
- Integration tests available with `-tags=integration` flag

### Key Conventions

**TODO Annotations** (priority-based):
- `TODO(0)`: Critical - never merge
- `TODO(1)`: High - architectural flaws, major bugs
- `TODO(2)`: Medium - minor bugs, missing features
- `TODO(3)`: Low - polish, tests, documentation
- `TODO(4)`: Questions/investigations needed
- `PERF`: Performance optimization opportunities

**Development Commands:**
```bash
make setup              # Resolve dependencies and installation issues
make check-test        # Run all checks and tests
make check             # Run linting and type checking
make test              # Run all test suites
```

**GitHub Workflows:**
- Trigger macOS nightly build: `gh workflow run "Build macOS Release Artifacts" --repo humanlayer/humanlayer`

## Architecture Diagram

```
┌─────────────────────────────────────────────────────────────┐
│                    Claude Code IDE                          │
└────────────────────────┬────────────────────────────────────┘
                         │ MCP Protocol
                         ↓
┌─────────────────────────────────────────────────────────────┐
│          hlyr (MCP Server + CLI)                            │
│    • contact_human command                                  │
│    • thoughts management                                    │
│    • claude code setup                                      │
│    • config management                                      │
└────────────────────────┬────────────────────────────────────┘
                    JSON-RPC + REST
                         ↓
┌──────────────────────────────────────────────────────────────┐
│                 hld Daemon (Go)                             │
│    ┌──────────────────────────────────────────┐            │
│    │  Session Management                      │            │
│    │  • Create/list/continue sessions        │            │
│    │  • Interrupts & resumptions              │            │
│    │  • Worktree coordination                 │            │
│    └──────────────────────────────────────────┘            │
│    ┌──────────────────────────────────────────┐            │
│    │  Approval Workflows                      │            │
│    │  • Tool call approval                   │            │
│    │  • Human-in-the-loop decisions           │            │
│    │  • Contact channels (Slack, Email, Web)  │            │
│    └──────────────────────────────────────────┘            │
│    ┌──────────────────────────────────────────┐            │
│    │  Data Layer                              │            │
│    │  • SQLite persistence                   │            │
│    │  • Session history                      │            │
│    │  • Real-time events (SSE)                │            │
│    └──────────────────────────────────────────┘            │
└─────────────┬────────────────────┬──────────────────────────┘
              │                    │
              ↓                    ↓
    ┌──────────────────┐  ┌──────────────────┐
    │ CLI/TUI (hlyr)   │  │ WUI (Tauri+React)│
    │                  │  │  CodeLayer       │
    │ humanlayer <cmd> │  │  Desktop App     │
    └──────────────────┘  └──────────────────┘
```

## Code References

Key entry points and files:

- `README.md:1-114` — Main project overview and value proposition
- `CLAUDE.md` — Developer guide with architecture overview and conventions
- `humanlayer.md` — Legacy SDK documentation (original TypeScript/Go SDKs removed in PR #646)
- `.github/workflows/` — CI/CD and build automation
- `hack/spec_metadata.sh` — Script for gathering metadata
- `make setup`, `make check-test` — Primary development commands

## Historical Context

**SDK Evolution:**
- Original SDKs (`humanlayer-ts`, `humanlayer-go`, `humanlayer-ts-vercel-ai-sdk`) provided direct HumanLayer platform API access
- Removed in PR #646 in favor of daemon-based architecture
- Current approach centralizes coordination in the HLD daemon
- Newer SDKs (`@humanlayer/hld-sdk`, HLD Go Client) provide daemon access instead

**Terminology:**
- "CodeLayer" = the desktop/web IDE application (primary product)
- "HumanLayer" = the broader platform/SDK ecosystem
- "context engineering" = the philosophy/methodology coined by this team
- "12 Factor Agents" = principles for building reliable LLM applications

## Related Documentation

- `docs/` — User-facing Mintlify documentation
- `CONTRIBUTING.md` — Contribution guidelines
- `LICENSE` — Apache 2 License (open source)
- Discord community: https://humanlayer.dev/discord

