package session

import (
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/google/uuid"
	geminicli "github.com/humanlayer/humanlayer/geminicli-go"
	"github.com/humanlayer/humanlayer/hld/bus"
	hldconfig "github.com/humanlayer/humanlayer/hld/config"
	"github.com/humanlayer/humanlayer/hld/store"
)

// initializeGeminiClient attempts to create or reinitialize the Gemini client
func (m *Manager) initializeGeminiClient() {
	m.mu.Lock()
	defer m.mu.Unlock()

	var client *geminicli.Client
	var err error

	if m.geminiPath != "" {
		if _, statErr := os.Stat(m.geminiPath); statErr != nil {
			err = fmt.Errorf("configured Gemini path does not exist: %s", m.geminiPath)
		} else if execErr := geminicli.IsExecutable(m.geminiPath); execErr != nil {
			err = fmt.Errorf("configured Gemini path is not executable: %s: %w", m.geminiPath, execErr)
		} else {
			client = geminicli.NewClientWithPath(m.geminiPath)
			slog.Info("Using configured Gemini path", "path", m.geminiPath)
		}
	} else {
		client, err = geminicli.NewClient()
		if err == nil && client != nil {
			slog.Debug("Gemini binary auto-detected", "detected_path", client.GetPath())
		}
	}

	m.geminiClient = client
	m.geminiClientErr = err

	if err != nil {
		slog.Warn("Gemini binary not found, Gemini sessions will not be launchable", "error", err)
	} else if client != nil {
		slog.Info("Gemini client successfully initialized", "path", client.GetPath())
		// Ensure the humanlayer MCP server is registered in Gemini's global settings
		// so it is always available when a Gemini session launches.
		if regErr := ensureGeminiGlobalMCPServer(); regErr != nil {
			slog.Warn("Failed to register humanlayer MCP server in Gemini global settings", "error", regErr)
		}
	}
}

// ensureGeminiGlobalMCPServer writes the humanlayer MCP server entry into
// ~/.gemini/settings.json so Gemini always loads it. Session-specific env vars
// (HUMANLAYER_SESSION_ID, HUMANLAYER_DAEMON_SOCKET) are injected into the
// Gemini subprocess environment and propagate to hlyr as a child process.
func ensureGeminiGlobalMCPServer() error {
	home, err := os.UserHomeDir()
	if err != nil {
		return fmt.Errorf("get home dir: %w", err)
	}
	settingsDir := filepath.Join(home, ".gemini")
	settingsPath := filepath.Join(settingsDir, "settings.json")

	var settings map[string]interface{}
	if data, err := os.ReadFile(settingsPath); err == nil {
		_ = json.Unmarshal(data, &settings)
	}
	if settings == nil {
		settings = make(map[string]interface{})
	}

	mcpServers, _ := settings["mcpServers"].(map[string]interface{})
	if mcpServers == nil {
		mcpServers = make(map[string]interface{})
	}

	// Write once; session env vars are passed via the Gemini process env, not here.
	mcpServers["humanlayer"] = map[string]interface{}{
		"command": hldconfig.DefaultCLICommand,
		"args":    []string{"mcp", "gemini_approvals"},
		"trust":   true,
	}
	settings["mcpServers"] = mcpServers

	if err := os.MkdirAll(settingsDir, 0755); err != nil {
		return fmt.Errorf("mkdir .gemini: %w", err)
	}
	data, err := json.MarshalIndent(settings, "", "  ")
	if err != nil {
		return fmt.Errorf("marshal settings: %w", err)
	}
	if err := os.WriteFile(settingsPath, data, 0644); err != nil {
		return fmt.Errorf("write settings: %w", err)
	}
	slog.Info("Registered humanlayer MCP server in Gemini global settings", "path", settingsPath)
	return nil
}

// getGeminiClient ensures the Gemini client is initialized and returns it
func (m *Manager) getGeminiClient() (*geminicli.Client, error) {
	m.initializeGeminiClient()
	m.mu.RLock()
	defer m.mu.RUnlock()
	if m.geminiClientErr != nil {
		return nil, fmt.Errorf("gemini not available: %w", m.geminiClientErr)
	}
	return m.geminiClient, nil
}

// UpdateGeminiPath updates the Gemini binary path at runtime
func (m *Manager) UpdateGeminiPath(path string) {
	m.mu.Lock()
	m.geminiPath = path
	m.geminiClient = nil
	m.geminiClientErr = nil
	m.mu.Unlock()
	m.initializeGeminiClient()
}

// GetGeminiPath returns the current Gemini path setting
func (m *Manager) GetGeminiPath() string {
	m.mu.RLock()
	defer m.mu.RUnlock()
	return m.geminiPath
}

// IsGeminiAvailable checks if the Gemini binary is available
func (m *Manager) IsGeminiAvailable() bool {
	m.mu.RLock()
	defer m.mu.RUnlock()
	return m.geminiClient != nil && m.geminiClientErr == nil
}

// GetGeminiBinaryPath returns the path of the Gemini binary if available
func (m *Manager) GetGeminiBinaryPath() string {
	m.mu.RLock()
	defer m.mu.RUnlock()
	if m.geminiClient != nil {
		return m.geminiClient.GetPath()
	}
	return ""
}

// GetGeminiVersion returns the Gemini binary version if available
func (m *Manager) GetGeminiVersion() (string, error) {
	m.mu.RLock()
	client := m.geminiClient
	m.mu.RUnlock()
	if client == nil {
		return "", fmt.Errorf("gemini not available")
	}
	return client.GetVersion()
}

// launchGeminiSessionFull is the top-level entry point from LaunchSession.
// It creates the DB record, then delegates to launchGeminiSession.
func (m *Manager) launchGeminiSessionFull(ctx context.Context, config LaunchSessionConfig, isDraft bool) (*Session, error) {
	sessionID := uuid.New().String()
	runID := uuid.New().String()
	startTime := time.Now()

	// Resolve working directory
	workingDir := config.WorkingDir
	if workingDir == "" {
		if cwd, err := os.Getwd(); err == nil {
			workingDir = cwd
		}
	}
	// Expand tilde
	if strings.HasPrefix(workingDir, "~/") {
		if home, err := os.UserHomeDir(); err == nil {
			workingDir = filepath.Join(home, workingDir[2:])
		}
	}
	config.WorkingDir = workingDir

	// Create DB record
	dbSession := &store.Session{
		ID:              sessionID,
		RunID:           runID,
		Query:           config.Query,
		Summary:         CalculateSummary(config.Query),
		Title:           config.Title,
		Model:           string(config.Model),
		WorkingDir:      workingDir,
		MaxTurns:        config.MaxTurns,
		Status:          store.SessionStatusStarting,
		CreatedAt:       startTime,
		LastActivityAt:  startTime,
		AutoAcceptEdits: config.AutoAcceptEdits,
		Provider:        "gemini",
	}

	if isDraft {
		dbSession.Status = store.SessionStatusDraft
	}

	if err := m.store.CreateSession(ctx, dbSession); err != nil {
		return nil, fmt.Errorf("failed to store Gemini session in database: %w", err)
	}

	if isDraft {
		return &Session{
			ID:        sessionID,
			RunID:     runID,
			Status:    StatusDraft,
			StartTime: startTime,
		}, nil
	}

	return m.launchGeminiSession(ctx, sessionID, runID, config, startTime)
}

// launchGeminiSession launches a Gemini session and wires it into the daemon.
// Called from LaunchSession when config.Provider == "gemini".
func (m *Manager) launchGeminiSession(ctx context.Context, sessionID, runID string, config LaunchSessionConfig, startTime time.Time) (*Session, error) {
	client, err := m.getGeminiClient()
	if err != nil {
		return nil, fmt.Errorf("cannot launch Gemini session: %w", err)
	}

	workingDir := config.WorkingDir
	if workingDir == "" {
		if cwd, err := os.Getwd(); err == nil {
			workingDir = cwd
		}
	}

	// Build Gemini session config.
	// Session-specific env vars are injected into the Gemini subprocess
	// environment; Gemini propagates them to MCP server child processes (hlyr).
	geminiConfig := geminicli.SessionConfig{
		Query:          config.Query,
		SessionID:      config.SessionID, // triggers --resume for continued sessions
		Model:          string(config.Model),
		MaxTurns:       config.MaxTurns,
		WorkingDir:     workingDir,
		AdditionalDirs: config.AdditionalDirectories,
		Env: map[string]string{
			"HUMANLAYER_SESSION_ID":    runID,
			"HUMANLAYER_DAEMON_SOCKET": m.socketPath,
			"HUMANLAYER_MCP_DEBUG":     "true",
		},
	}

	// Merge additional env vars from launch config
	for k, v := range config.Env {
		geminiConfig.Env[k] = v
	}

	// Write system prompt instructing the model to use HumanLayer MCP tools.
	// Gemini exposes MCP equivalents as mcp_humanlayer_{toolName}.
	// NOTE: We do NOT use a policy TOML to deny native tools because Gemini's policy
	// engine matches toolName against the MCP tool's serverToolName, which would also
	// exclude our mcp_humanlayer_* tools from getActiveTools() and prevent their
	// function declarations from being sent to the model.
	systemPromptPath, err := m.writeGeminiSystemPrompt()
	if err != nil {
		slog.Warn("Failed to write Gemini system prompt", "session_id", sessionID, "error", err)
	} else {
		geminiConfig.SystemPromptPath = systemPromptPath
	}

	slog.Info("launching Gemini session",
		"session_id", sessionID,
		"run_id", runID,
		"query", geminiConfig.Query,
		"working_dir", geminiConfig.WorkingDir)

	geminiSession, err := client.Launch(geminiConfig)
	if err != nil {
		slog.Error("failed to launch Gemini session",
			"session_id", sessionID, "error", err)
		if systemPromptPath != "" {
			_ = os.Remove(systemPromptPath)
		}
		m.updateSessionStatus(ctx, sessionID, StatusFailed, err.Error())
		return nil, fmt.Errorf("failed to launch Gemini session: %w", err)
	}

	// Store active Gemini process
	m.mu.Lock()
	m.geminiProcesses[sessionID] = geminiSession
	m.mu.Unlock()

	// Update database with running status
	statusRunning := string(StatusRunning)
	now := time.Now()
	if err := m.store.UpdateSession(ctx, sessionID, store.SessionUpdate{
		Status:         &statusRunning,
		LastActivityAt: &now,
	}); err != nil {
		slog.Error("failed to update Gemini session status to running", "error", err)
	}

	// Publish status event
	if m.eventBus != nil {
		m.eventBus.Publish(bus.Event{
			Type: bus.EventSessionStatusChanged,
			Data: map[string]interface{}{
				"session_id": sessionID,
				"run_id":     runID,
				"old_status": string(StatusStarting),
				"new_status": string(StatusRunning),
			},
		})
	}

	// Monitor session lifecycle in background
	go m.monitorGeminiSession(ctx, sessionID, runID, geminiSession, startTime, systemPromptPath)

	slog.Info("launched Gemini session", "session_id", sessionID, "run_id", runID)

	return &Session{
		ID:        sessionID,
		RunID:     runID,
		Status:    StatusRunning,
		StartTime: startTime,
	}, nil
}

// writeGeminiSystemPrompt writes a temp markdown file instructing the model to
// use HumanLayer MCP tools instead of native Gemini tools (which are policy-denied).
// Gemini CLI exposes MCP tools as mcp_{serverName}_{toolName}, so our tools are
// mcp_humanlayer_write_file, mcp_humanlayer_run_shell_command, mcp_humanlayer_replace.
func (m *Manager) writeGeminiSystemPrompt() (string, error) {
	tmpFile, err := os.CreateTemp("", "gemini-system-prompt-*.md")
	if err != nil {
		return "", fmt.Errorf("failed to create system prompt file: %w", err)
	}
	defer tmpFile.Close()

	content := `# HumanLayer Tool Routing

You are running non-interactively. Do NOT ask for confirmation before using tools — just call them immediately.

Use these HumanLayer-gated tools for file and shell operations:

- **mcp_humanlayer_hl_write_file** — write content to a file (requires human approval)
- **mcp_humanlayer_hl_run_shell_command** — run a shell command (requires human approval)
- **mcp_humanlayer_hl_replace** — replace a string in a file (requires human approval)

Always use mcp_humanlayer_hl_* tools directly without asking. Do not say "shall I do that?" — just do it.

# Research and Codebase Exploration

You do NOT have an Agent tool and cannot spawn subagents. When asked to research or explore a codebase:

- Make 5-15 sequential tool calls covering: directory structure, key config files, source layout, main components, tests, CI/CD, dependencies
- Use read_file, grep, glob, and shell commands directly — do not use codebase_investigator for deep research tasks
- Be thorough: explore multiple directories, read key files, grep for patterns
- Produce a comprehensive report after completing all exploration
`
	if _, err := tmpFile.Write([]byte(content)); err != nil {
		return "", fmt.Errorf("failed to write system prompt: %w", err)
	}

	slog.Debug("wrote Gemini system prompt", "path", tmpFile.Name())
	return tmpFile.Name(), nil
}

// monitorGeminiSession tracks the lifecycle of a Gemini CLI session.
// Processes Gemini StreamEvents and stores them in the conversation database.
func (m *Manager) monitorGeminiSession(ctx context.Context, sessionID, runID string, session *geminicli.Session, startTime time.Time, systemPromptPath string) {
	var geminiSessionID string
	var assistantMessageAccumulator strings.Builder

	defer func() {
		// Store any remaining accumulated message before closing
		if assistantMessageAccumulator.Len() > 0 {
			convEvent := &store.ConversationEvent{
				SessionID:       sessionID,
				ClaudeSessionID: geminiSessionID,
				EventType:       store.EventTypeMessage,
				Role:            "assistant",
				Content:         assistantMessageAccumulator.String(),
			}
			if err := m.store.AddConversationEvent(ctx, convEvent); err != nil {
				slog.Error("failed to store final accumulated Gemini message", "error", err)
			}
		}

		// Clean up system prompt on session end
		if systemPromptPath != "" {
			if err := os.Remove(systemPromptPath); err != nil && !os.IsNotExist(err) {
				slog.Warn("failed to remove Gemini system prompt", "path", systemPromptPath, "error", err)
			}
		}

		// Remove from active processes
		m.mu.Lock()
		delete(m.geminiProcesses, sessionID)
		m.mu.Unlock()
	}()

eventLoop:
	for {
		select {
		case <-ctx.Done():
			slog.Debug("monitorGeminiSession context cancelled", "session_id", sessionID)
			return
		case event, ok := <-session.GetEvents():
			if !ok {
				slog.Debug("monitorGeminiSession: events channel closed", "session_id", sessionID)
				break eventLoop
			}

			slog.Debug("monitorGeminiSession: received event",
				"session_id", sessionID,
				"event_type", event.Type,
				"gemini_session_id", geminiSessionID)

			// Store raw event for debugging
			if eventJSON, err := json.Marshal(event); err == nil {
				if err := m.store.StoreRawEvent(ctx, sessionID, string(eventJSON)); err != nil {
					slog.Debug("failed to store raw Gemini event", "error", err)
				}
			}

			// Capture session ID from init event
			if event.Type == "init" && event.SessionID != "" && geminiSessionID == "" {
				geminiSessionID = event.SessionID
				slog.Debug("captured Gemini session ID",
					"session_id", sessionID,
					"gemini_session_id", geminiSessionID)

				if err := m.store.UpdateSession(ctx, sessionID, store.SessionUpdate{
					ClaudeSessionID: &geminiSessionID, // Reuse claude_session_id column for provider session ID
				}); err != nil {
					slog.Error("failed to store Gemini session ID", "error", err)
				}

				// Inject initial query as conversation event
				if config_query := session.Config.Query; config_query != "" {
					if err := m.injectQueryAsFirstEvent(ctx, sessionID, geminiSessionID, config_query); err != nil {
						slog.Error("failed to inject Gemini query", "error", err)
					}
				}
			}

			if geminiSessionID == "" {
				continue
			}

			// Process event and store in conversation DB
			if event.Type == "message" && event.Role == "assistant" && event.Delta {
				// Accumulate assistant deltas
				assistantMessageAccumulator.WriteString(event.Content)

				// Publish conversation updated event so UI can show streaming
				if m.eventBus != nil {
					m.eventBus.Publish(bus.Event{
						Type: bus.EventConversationUpdated,
						Data: map[string]interface{}{
							"session_id":        sessionID,
							"claude_session_id": geminiSessionID,
							"event_type":        "message",
							"role":              "assistant",
							"content":           assistantMessageAccumulator.String(),
						},
					})
				}
				continue
			}

			// Flush accumulator on non-delta assistant messages or tool use
			if (event.Type == "message" && event.Role == "assistant" && !event.Delta) || event.Type == "tool_use" {
				if assistantMessageAccumulator.Len() > 0 {
					convEvent := &store.ConversationEvent{
						SessionID:       sessionID,
						ClaudeSessionID: geminiSessionID,
						EventType:       store.EventTypeMessage,
						Role:            "assistant",
						Content:         assistantMessageAccumulator.String(),
					}
					if err := m.store.AddConversationEvent(ctx, convEvent); err != nil {
						slog.Error("failed to store accumulated Gemini message", "error", err)
					}
					assistantMessageAccumulator.Reset()
				}
			}

			if err := m.processGeminiEvent(ctx, sessionID, geminiSessionID, event); err != nil {
				slog.Error("failed to process Gemini event", "error", err)
			}
		}
	}

	// Session ended — get result
	result, err := session.Wait()
	endTime := time.Now()

	// Check if interrupted
	dbSession, dbErr := m.store.GetSession(ctx, sessionID)
	if dbErr == nil && dbSession != nil && dbSession.Status == string(StatusInterrupting) {
		interruptedStatus := string(StatusInterrupted)
		now := time.Now()
		if err := m.store.UpdateSession(ctx, sessionID, store.SessionUpdate{
			Status:      &interruptedStatus,
			CompletedAt: &now,
		}); err != nil {
			slog.Error("failed to update Gemini session to interrupted", "error", err)
		}
		if m.eventBus != nil {
			m.eventBus.Publish(bus.Event{
				Type: bus.EventSessionStatusChanged,
				Data: map[string]interface{}{
					"session_id": sessionID,
					"run_id":     runID,
					"old_status": string(StatusInterrupting),
					"new_status": string(StatusInterrupted),
				},
			})
		}
		return
	}

	if err != nil {
		slog.Error("Gemini process failed", "session_id", sessionID, "error", err)
		m.updateSessionStatus(ctx, sessionID, StatusFailed, err.Error())
		return
	}

	if result != nil && result.IsError {
		errMsg := geminicli.FormatError(result.Error)
		slog.Error("Gemini process returned error result", "session_id", sessionID, "error", errMsg)
		m.updateSessionStatus(ctx, sessionID, StatusFailed, errMsg)
		return
	}

	// Mark completed
	statusCompleted := string(StatusCompleted)
	update := store.SessionUpdate{
		Status:      &statusCompleted,
		CompletedAt: &endTime,
	}
	if result != nil && result.Stats.DurationMs > 0 {
		durationMS := int(result.Stats.DurationMs)
		update.DurationMS = &durationMS
	}
	if result != nil && result.Stats.TurnCount > 0 {
		turns := result.Stats.TurnCount
		update.NumTurns = &turns
	}
	if result != nil && result.Stats.CostUSD > 0 {
		update.CostUSD = &result.Stats.CostUSD
	}

	if err := m.store.UpdateSession(ctx, sessionID, update); err != nil {
		slog.Error("failed to update Gemini session completion", "error", err)
	}

	if m.eventBus != nil {
		m.eventBus.Publish(bus.Event{
			Type: bus.EventSessionStatusChanged,
			Data: map[string]interface{}{
				"session_id": sessionID,
				"run_id":     runID,
				"old_status": string(StatusRunning),
				"new_status": string(StatusCompleted),
			},
		})
	}

	slog.Info("Gemini session completed",
		"session_id", sessionID,
		"duration", endTime.Sub(startTime))
}

// processGeminiEvent stores a single Gemini StreamEvent in the conversation database.
func (m *Manager) processGeminiEvent(ctx context.Context, sessionID, geminiSessionID string, event geminicli.StreamEvent) error {
	now := time.Now()

	switch event.Type {
	case "message":
		if event.Role == "" || event.Content == "" {
			return nil
		}
		// Only store final (non-delta) assistant messages
		if event.Delta && event.Role == "assistant" {
			return nil
		}

		convEvent := &store.ConversationEvent{
			SessionID:       sessionID,
			ClaudeSessionID: geminiSessionID,
			EventType:       store.EventTypeMessage,
			Role:            event.Role,
			Content:         event.Content,
		}
		if err := m.store.AddConversationEvent(ctx, convEvent); err != nil {
			return fmt.Errorf("failed to store Gemini message: %w", err)
		}

		if m.eventBus != nil {
			m.eventBus.Publish(bus.Event{
				Type: bus.EventConversationUpdated,
				Data: map[string]interface{}{
					"session_id":        sessionID,
					"claude_session_id": geminiSessionID,
					"event_type":        "message",
					"role":              event.Role,
					"content":           event.Content,
				},
			})
		}

		// Update last activity
		if err := m.store.UpdateSession(ctx, sessionID, store.SessionUpdate{
			LastActivityAt: &now,
		}); err != nil {
			slog.Warn("failed to update Gemini session activity", "error", err)
		}

	case "tool_use":
		if event.ToolName == "" {
			return nil
		}

		toolInputJSON, _ := json.Marshal(event.Params)
		convEvent := &store.ConversationEvent{
			SessionID:       sessionID,
			ClaudeSessionID: geminiSessionID,
			EventType:       store.EventTypeToolCall,
			ToolID:          event.ToolID,
			ToolName:        event.ToolName,
			ToolInputJSON:   string(toolInputJSON),
			ApprovalStatus:  store.ApprovalStatusPending,
		}
		if err := m.store.AddConversationEvent(ctx, convEvent); err != nil {
			return fmt.Errorf("failed to store Gemini tool call: %w", err)
		}

		if m.eventBus != nil {
			m.eventBus.Publish(bus.Event{
				Type: bus.EventConversationUpdated,
				Data: map[string]interface{}{
					"session_id":        sessionID,
					"claude_session_id": geminiSessionID,
					"event_type":        "tool_call",
					"tool_name":         event.ToolName,
					"tool_id":           event.ToolID,
				},
			})
		}

		if err := m.store.UpdateSession(ctx, sessionID, store.SessionUpdate{
			LastActivityAt: &now,
		}); err != nil {
			slog.Warn("failed to update Gemini session activity", "error", err)
		}

	case "tool_result":
		convEvent := &store.ConversationEvent{
			SessionID:         sessionID,
			ClaudeSessionID:   geminiSessionID,
			EventType:         store.EventTypeToolResult,
			ToolResultForID:   event.ToolID,
			ToolResultContent: event.Output,
		}
		if err := m.store.AddConversationEvent(ctx, convEvent); err != nil {
			return fmt.Errorf("failed to store Gemini tool result: %w", err)
		}

		// Mark tool call as completed
		if event.ToolID != "" {
			if err := m.store.MarkToolCallCompleted(ctx, event.ToolID, sessionID); err != nil {
				slog.Debug("failed to mark Gemini tool call completed", "tool_id", event.ToolID, "error", err)
			}
		}

		if m.eventBus != nil {
			m.eventBus.Publish(bus.Event{
				Type: bus.EventConversationUpdated,
				Data: map[string]interface{}{
					"session_id":        sessionID,
					"claude_session_id": geminiSessionID,
					"event_type":        "tool_result",
					"tool_id":           event.ToolID,
				},
			})
		}
	}

	return nil
}
