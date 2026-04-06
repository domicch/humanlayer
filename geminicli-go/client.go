package geminicli

import (
	"bufio"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"log"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"syscall"
	"time"
)

// Client provides methods to interact with the Gemini CLI
type Client struct {
	geminiPath string
}

// shouldSkipPath checks if a path should be skipped during binary search
func shouldSkipPath(path string) bool {
	if strings.Contains(path, "/node_modules/") {
		return true
	}
	if strings.HasSuffix(path, ".bak") {
		return true
	}
	return false
}

// isExecutable checks if a file is executable
func isExecutable(path string) error {
	info, err := os.Stat(path)
	if err != nil {
		return err
	}
	if info.Mode()&0111 == 0 {
		return fmt.Errorf("file is not executable")
	}
	return nil
}

// IsExecutable is the exported version of isExecutable
func IsExecutable(path string) error {
	return isExecutable(path)
}

// tryLoginShell attempts to find the gemini binary via a login shell
func tryLoginShell() string {
	shells := []string{"zsh", "bash"}
	for _, shell := range shells {
		cmd := exec.Command(shell, "-lc", "which gemini")
		out, err := cmd.Output()
		if err == nil {
			path := strings.TrimSpace(string(out))
			if path != "" && path != "gemini not found" && !shouldSkipPath(path) {
				return path
			}
		}
	}
	return ""
}

// NewClient creates a new Gemini CLI client by auto-detecting the binary
func NewClient() (*Client, error) {
	// First try standard PATH
	path, err := exec.LookPath("gemini")
	if err == nil && !shouldSkipPath(path) {
		return &Client{geminiPath: path}, nil
	}

	// Try common installation paths
	commonPaths := []string{
		filepath.Join(os.Getenv("HOME"), ".local/bin/gemini"),
		filepath.Join(os.Getenv("HOME"), ".bun/bin/gemini"),
		filepath.Join(os.Getenv("HOME"), ".npm/bin/gemini"),
		"/usr/local/bin/gemini",
		"/opt/homebrew/bin/gemini",
	}

	for _, candidatePath := range commonPaths {
		if shouldSkipPath(candidatePath) {
			continue
		}
		if _, err := os.Stat(candidatePath); err == nil {
			if err := isExecutable(candidatePath); err == nil {
				return &Client{geminiPath: candidatePath}, nil
			}
		}
	}

	// Try login shell as last resort
	if shellPath := tryLoginShell(); shellPath != "" {
		return &Client{geminiPath: shellPath}, nil
	}

	return nil, fmt.Errorf("gemini binary not found in PATH or common locations")
}

// NewClientWithPath creates a client with a specific gemini binary path
func NewClientWithPath(geminiPath string) *Client {
	return &Client{geminiPath: geminiPath}
}

// GetPath returns the path to the Gemini binary
func (c *Client) GetPath() string {
	return c.geminiPath
}

// GetVersion executes gemini --version and returns the version string
func (c *Client) GetVersion() (string, error) {
	if c.geminiPath == "" {
		return "", fmt.Errorf("gemini path not set")
	}

	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()

	cmd := exec.CommandContext(ctx, c.geminiPath, "--version")
	output, err := cmd.Output()
	if err != nil {
		if ctx.Err() == context.DeadlineExceeded {
			return "", fmt.Errorf("gemini --version timed out after 5 seconds")
		}
		if exitErr, ok := err.(*exec.ExitError); ok {
			return "", fmt.Errorf("gemini --version failed with exit code %d: %s", exitErr.ExitCode(), string(exitErr.Stderr))
		}
		return "", fmt.Errorf("failed to execute gemini --version: %w", err)
	}

	version := strings.TrimSpace(string(output))
	if version == "" {
		return "", fmt.Errorf("gemini --version returned empty output")
	}
	return version, nil
}

// buildArgs constructs the command-line arguments for gemini
func (c *Client) buildArgs(config SessionConfig) []string {
	args := []string{"--output-format", "stream-json"}

	if config.Model != "" {
		args = append(args, "--model", config.Model)
	}

	if config.SessionID != "" {
		args = append(args, "--resume", config.SessionID)
	}

	if config.MaxTurns > 0 {
		args = append(args, "--max-turns", fmt.Sprintf("%d", config.MaxTurns))
	}

	for _, dir := range config.AdditionalDirs {
		args = append(args, "--include-directories", dir)
	}

	if config.Query != "" {
		args = append(args, "--prompt", config.Query)
	}

	return args
}

// Launch starts a new Gemini session and returns immediately
func (c *Client) Launch(config SessionConfig) (*Session, error) {
	// Write MCPConfig to a temp settings.json if provided
	var settingsFile string
	if config.MCPConfig != nil {
		mcpJSON, err := json.Marshal(config.MCPConfig)
		if err != nil {
			return nil, fmt.Errorf("failed to marshal MCP config: %w", err)
		}

		tmpFile, err := os.CreateTemp("", "gemini-settings-*.json")
		if err != nil {
			return nil, fmt.Errorf("failed to create temp settings file: %w", err)
		}
		if _, err := tmpFile.Write(mcpJSON); err != nil {
			_ = tmpFile.Close()
			return nil, fmt.Errorf("failed to write settings file: %w", err)
		}
		_ = tmpFile.Close()
		settingsFile = tmpFile.Name()
		log.Printf("Gemini settings written to: %s", settingsFile)
	}

	args := c.buildArgs(config)
	log.Printf("Executing Gemini command: %s %v", c.geminiPath, args)

	cmd := exec.Command(c.geminiPath, args...)

	// Build environment
	cmd.Env = os.Environ()
	if settingsFile != "" {
		cmd.Env = append(cmd.Env, fmt.Sprintf("GEMINI_SETTINGS_FILE=%s", settingsFile))
	}
	if config.SystemPromptPath != "" {
		cmd.Env = append(cmd.Env, fmt.Sprintf("GEMINI_SYSTEM_MD=%s", config.SystemPromptPath))
	}
	for key, value := range config.Env {
		cmd.Env = append(cmd.Env, fmt.Sprintf("%s=%s", key, value))
	}

	// Set working directory
	if config.WorkingDir != "" {
		cmd.Dir = config.WorkingDir
	}

	stdout, err := cmd.StdoutPipe()
	if err != nil {
		return nil, fmt.Errorf("failed to create stdout pipe: %w", err)
	}
	stderr, err := cmd.StderrPipe()
	if err != nil {
		return nil, fmt.Errorf("failed to create stderr pipe: %w", err)
	}

	if err := cmd.Start(); err != nil {
		return nil, fmt.Errorf("failed to start gemini: %w", err)
	}

	session := &Session{
		Config: config,
		cmd:    cmd,
		done:   make(chan struct{}),
		Events: make(chan StreamEvent, 100),
	}

	parseDone := make(chan struct{})
	go func() {
		session.parseStreamingJSON(stdout, stderr)
		close(parseDone)
	}()

	go func() {
		session.SetError(cmd.Wait())
		<-parseDone
		// Clean up temp settings file
		if settingsFile != "" {
			_ = os.Remove(settingsFile)
		}
		close(session.done)
	}()

	return session, nil
}

// Wait blocks until the session completes and returns the result
func (s *Session) Wait() (*Result, error) {
	<-s.done
	if err := s.Error(); err != nil && s.result == nil {
		return nil, fmt.Errorf("gemini process failed: %w", err)
	}
	return s.result, nil
}

// Kill forcefully terminates the session
func (s *Session) Kill() error {
	if s.cmd.Process != nil {
		return s.cmd.Process.Kill()
	}
	return nil
}

// Interrupt sends SIGINT to the session process
func (s *Session) Interrupt() error {
	if s.cmd.Process != nil {
		return s.cmd.Process.Signal(syscall.SIGINT)
	}
	return nil
}

// GetID returns the session ID (populated from the init event)
func (s *Session) GetID() string {
	s.mu.RLock()
	defer s.mu.RUnlock()
	return s.ID
}

// GetEvents returns the events channel for streaming
func (s *Session) GetEvents() <-chan StreamEvent {
	return s.Events
}

// parseStreamingJSON reads and parses streaming JSON output from gemini
func (s *Session) parseStreamingJSON(stdout, stderr io.Reader) {
	scanner := bufio.NewScanner(stdout)
	scanner.Buffer(make([]byte, 0), 10*1024*1024) // 10MB max line size

	var stderrBuf strings.Builder
	stderrDone := make(chan struct{})

	go func() {
		defer close(stderrDone)
		buf := make([]byte, 1024)
		for {
			n, readErr := stderr.Read(buf)
			if readErr != nil {
				break
			}
			stderrBuf.Write(buf[:n])
		}
	}()

	for scanner.Scan() {
		line := scanner.Text()
		if line == "" {
			continue
		}

		log.Printf("DEBUG: Gemini raw line: %s", line)

		var event StreamEvent
		if err := json.Unmarshal([]byte(line), &event); err != nil {
			log.Printf("WARNING: Failed to unmarshal gemini event: %v\nRaw: %s", err, line)
			continue
		}

		// Capture session ID from init event
		if event.Type == "init" && event.SessionID != "" {
			s.mu.Lock()
			if s.ID == "" {
				s.ID = event.SessionID
			}
			s.mu.Unlock()
		}

		// Capture result
		if event.Type == "result" {
			r := &Result{
				SessionID: s.ID,
			}
			if event.Stats != nil {
				r.Stats = *event.Stats
			}
			if event.Error != nil && FormatError(event.Error) != "" {
				r.IsError = true
				r.Error = event.Error
			}
			s.mu.Lock()
			s.result = r
			s.mu.Unlock()
		}

		s.Events <- event
	}

	if err := scanner.Err(); err != nil {
		s.SetError(fmt.Errorf("stream parsing failed: %w", err))
	}

	<-stderrDone
	if stderrOutput := stderrBuf.String(); stderrOutput != "" {
		s.SetError(fmt.Errorf("gemini error: %s", stderrOutput))
	}

	close(s.Events)
}
