package geminicli

import (
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestBuildArgs_Basic(t *testing.T) {
	c := NewClientWithPath("/usr/bin/gemini")
	config := SessionConfig{
		Query: "say hello",
		Model: ModelGemini25Flash,
	}
	args := c.buildArgs(config)
	assert.Contains(t, args, "--output-format")
	assert.Contains(t, args, "stream-json")
	assert.Contains(t, args, "--model")
	assert.Contains(t, args, ModelGemini25Flash)
	assert.Contains(t, args, "--prompt")
	assert.Contains(t, args, "say hello")
}

func TestBuildArgs_Resume(t *testing.T) {
	c := NewClientWithPath("/usr/bin/gemini")
	config := SessionConfig{
		SessionID: "test-session-uuid",
		Query:     "continue",
	}
	args := c.buildArgs(config)
	assert.Contains(t, args, "--resume")
	assert.Contains(t, args, "test-session-uuid")
}

func TestBuildArgs_MaxTurns(t *testing.T) {
	c := NewClientWithPath("/usr/bin/gemini")
	config := SessionConfig{
		Query:    "hello",
		MaxTurns: 5,
	}
	args := c.buildArgs(config)
	assert.Contains(t, args, "--max-turns")
	assert.Contains(t, args, "5")
}

func TestBuildArgs_AdditionalDirs(t *testing.T) {
	c := NewClientWithPath("/usr/bin/gemini")
	config := SessionConfig{
		Query:          "hello",
		AdditionalDirs: []string{"/tmp/a", "/tmp/b"},
	}
	args := c.buildArgs(config)
	assert.Contains(t, args, "--include-directories")
	assert.Contains(t, args, "/tmp/a")
	assert.Contains(t, args, "/tmp/b")
}

func TestNewClientWithPath(t *testing.T) {
	c := NewClientWithPath("/fake/path/gemini")
	require.NotNil(t, c)
	assert.Equal(t, "/fake/path/gemini", c.GetPath())
}

func TestSessionInterfaceCompliance(t *testing.T) {
	// Compile-time check is in session_wrapper.go; this just documents intent
	var _ GeminiSession = (*Session)(nil)
}
