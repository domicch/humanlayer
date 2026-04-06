package geminicli

import (
	"encoding/json"
	"fmt"
	"os/exec"
	"sync"
)

// Model constants for Gemini CLI
type Model = string

const (
	ModelGemini25Pro   Model = "gemini-2.5-pro"
	ModelGemini25Flash Model = "gemini-2.5-flash"
)

// FormatError converts an error field (which could be a string or an object) to a human-readable string
func FormatError(err interface{}) string {
	if err == nil {
		return ""
	}
	if s, ok := err.(string); ok {
		return s
	}
	if m, ok := err.(map[string]interface{}); ok {
		if msg, ok := m["message"].(string); ok {
			return msg
		}
		if bytes, marshalErr := json.Marshal(m); marshalErr == nil {
			return string(bytes)
		}
	}
	// Fallback to generic representation
	return fmt.Sprintf("%v", err)
}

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
	Query            string
	SessionID        string // --resume <UUID>
	Model            Model  // --model
	MCPConfig        *MCPConfig
	MaxTurns         int
	SystemPromptPath string            // path to .md file; passed as GEMINI_SYSTEM_MD
	AdditionalDirs   []string          // --include-directories
	WorkingDir       string
	Env              map[string]string
	PolicyTOMLPath   string // path to policy TOML; injected into .gemini/policies/
}

// StreamEvent is one JSONL line from `gemini --output-format stream-json`
type StreamEvent struct {
	Type string `json:"type"`
	// type=init
	SessionID string `json:"session_id,omitempty"`
	Model     string `json:"model,omitempty"`
	// type=message
	Role    string `json:"role,omitempty"`
	Content string `json:"content,omitempty"`
	Delta   bool   `json:"delta,omitempty"`
	// type=tool_use
	ToolName string                 `json:"tool_name,omitempty"`
	ToolID   string                 `json:"tool_id,omitempty"`
	Params   map[string]interface{} `json:"parameters,omitempty"`
	// type=tool_result
	Status string `json:"status,omitempty"`
	Output string `json:"output,omitempty"`
	// type=error
	Error interface{} `json:"error,omitempty"`
	// type=result
	Stats     *ResultStats `json:"stats,omitempty"`
	Timestamp string       `json:"timestamp,omitempty"`
}

// ResultStats holds the stats from a result event
type ResultStats struct {
	TotalTokens int     `json:"totalTokens,omitempty"`
	DurationMs  int64   `json:"durationMs,omitempty"`
	TurnCount   int     `json:"turnCount,omitempty"`
	CostUSD     float64 `json:"costUsd,omitempty"`
}

// Result is the terminal result of a Gemini session
type Result struct {
	SessionID string
	Stats     ResultStats
	IsError   bool
	Error     interface{}
}

// Session represents an active Gemini CLI subprocess
type Session struct {
	ID     string
	Config SessionConfig
	Events chan StreamEvent

	cmd    *exec.Cmd
	done   chan struct{}
	result *Result
	mu     sync.RWMutex
	err    error
}

// SetError safely sets the session error
func (s *Session) SetError(err error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.err == nil {
		s.err = err
	}
}

// Error safely retrieves the session error
func (s *Session) Error() error {
	s.mu.RLock()
	defer s.mu.RUnlock()
	return s.err
}
