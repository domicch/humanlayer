package geminicli

// GeminiSession is the interface used by hld/session for testability
//
//go:generate mockgen -source=session_wrapper.go -destination=mock_geminicli.go -package=geminicli GeminiSession
type GeminiSession interface {
	// Interrupt sends a SIGINT signal to the session process
	Interrupt() error

	// Kill forcefully terminates the session process
	Kill() error

	// GetID returns the provider session ID
	GetID() string

	// Wait blocks until the session completes and returns the result
	Wait() (*Result, error)

	// GetEvents returns the events channel for streaming
	GetEvents() <-chan StreamEvent
}

// Ensure *Session implements GeminiSession
var _ GeminiSession = (*Session)(nil)
