package handlers

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/gin-gonic/gin"
	"github.com/humanlayer/humanlayer/hld/session"
	"github.com/humanlayer/humanlayer/hld/store"
	"golang.org/x/oauth2"
	"golang.org/x/oauth2/google"
)

type ProxyHandler struct {
	sessionManager    session.SessionManager
	store             store.ConversationStore
	httpClient        *http.Client
	googleTokenSource oauth2.TokenSource // nil if ADC not available

	// thoughtSigsMu guards thoughtSigs.
	thoughtSigsMu sync.Mutex
	// thoughtSigs caches thought_signature values returned by Gemini thinking-enabled
	// models. Key is "sessionID:toolCallID". Gemini requires these signatures on
	// every subsequent turn; caching them server-side means we can inject them even
	// if the client (Claude Code) strips unknown fields from tool_use blocks.
	thoughtSigs map[string]string
}

// getGoogleProject returns the GCP project ID for Vertex AI.
// Precedence: GOOGLE_CLOUD_PROJECT env var → quota_project_id from ADC JSON.
func getGoogleProject() string {
	if p := os.Getenv("GOOGLE_CLOUD_PROJECT"); p != "" {
		return p
	}
	adcPath := os.Getenv("GOOGLE_APPLICATION_CREDENTIALS")
	if adcPath == "" {
		home, err := os.UserHomeDir()
		if err != nil {
			return ""
		}
		adcPath = filepath.Join(home, ".config", "gcloud", "application_default_credentials.json")
	}
	data, err := os.ReadFile(adcPath)
	if err != nil {
		return ""
	}
	var creds struct {
		QuotaProjectID string `json:"quota_project_id"`
	}
	if err := json.Unmarshal(data, &creds); err != nil {
		return ""
	}
	return creds.QuotaProjectID
}

// modelsRequiringGlobal lists Gemini models only available in the global region.
var modelsRequiringGlobal = []string{
	"gemini-3",
	"gemini-3.1",
}

// getGoogleLocation returns the GCP region for Vertex AI.
// Always returns "global" for models that are only available there (Gemini 3+).
// Otherwise respects GOOGLE_CLOUD_LOCATION env var, defaulting to "global".
func getGoogleLocation(model string) string {
	for _, prefix := range modelsRequiringGlobal {
		if strings.Contains(model, prefix) {
			return "global"
		}
	}
	if l := os.Getenv("GOOGLE_CLOUD_LOCATION"); l != "" {
		return l
	}
	return "global"
}

// buildVertexAIURL constructs the Vertex AI OpenAI-compatible chat completions endpoint.
// For the global location the hostname has no region prefix.
func buildVertexAIURL(project, location string) string {
	if location == "global" {
		return fmt.Sprintf(
			"https://aiplatform.googleapis.com/v1beta1/projects/%s/locations/global/endpoints/openapi/chat/completions",
			project,
		)
	}
	return fmt.Sprintf(
		"https://%s-aiplatform.googleapis.com/v1beta1/projects/%s/locations/%s/endpoints/openapi/chat/completions",
		location, project, location,
	)
}

func NewProxyHandler(sessionManager session.SessionManager, store store.ConversationStore) *ProxyHandler {
	handler := &ProxyHandler{
		sessionManager: sessionManager,
		store:          store,
		httpClient:     &http.Client{},
		thoughtSigs:    make(map[string]string),
	}
	creds, err := google.FindDefaultCredentials(context.Background(),
		"https://www.googleapis.com/auth/cloud-platform")
	if err != nil {
		slog.Info("Google ADC not available, Gemini proxy disabled", "error", err)
	} else {
		handler.googleTokenSource = creds.TokenSource
		slog.Info("Google ADC initialized for Gemini proxy support",
			"project", getGoogleProject(),
			"location", getGoogleLocation(""))
	}
	return handler
}

// storeThoughtSig caches a thought_signature for a tool call so it can be
// re-injected into future Vertex AI requests regardless of whether the client
// preserved the field.
func (h *ProxyHandler) storeThoughtSig(sessionID, toolCallID, sig string) {
	h.thoughtSigsMu.Lock()
	h.thoughtSigs[sessionID+":"+toolCallID] = sig
	h.thoughtSigsMu.Unlock()
}

// thoughtSigFromToolCall extracts a thought_signature from a Vertex AI tool_call
// object. Vertex AI nests it at extra_content.google.thought_signature.
func thoughtSigFromToolCall(toolCall map[string]interface{}) string {
	if ec, ok := toolCall["extra_content"].(map[string]interface{}); ok {
		if g, ok := ec["google"].(map[string]interface{}); ok {
			if sig, ok := g["thought_signature"].(string); ok {
				return sig
			}
		}
	}
	return ""
}

// setThoughtSigOnToolCall writes a thought_signature into the correct Vertex AI
// location: extra_content.google.thought_signature.
func setThoughtSigOnToolCall(toolCall map[string]interface{}, sig string) {
	ec, ok := toolCall["extra_content"].(map[string]interface{})
	if !ok {
		ec = map[string]interface{}{}
		toolCall["extra_content"] = ec
	}
	g, ok := ec["google"].(map[string]interface{})
	if !ok {
		g = map[string]interface{}{}
		ec["google"] = g
	}
	g["thought_signature"] = sig
}

// injectThoughtSigs iterates every assistant message in the OpenAI-format
// request body and adds any cached thought_signature to tool_calls that are
// missing one. This is the server-side safety net for Gemini thinking models.
func (h *ProxyHandler) injectThoughtSigs(sessionID string, reqBody map[string]interface{}) {
	messages, ok := reqBody["messages"].([]interface{})
	if !ok {
		return
	}
	h.thoughtSigsMu.Lock()
	defer h.thoughtSigsMu.Unlock()
	for _, m := range messages {
		msg, ok := m.(map[string]interface{})
		if !ok {
			continue
		}
		if msg["role"] != "assistant" {
			continue
		}
		toolCalls, ok := msg["tool_calls"].([]interface{})
		if !ok {
			continue
		}
		for _, tc := range toolCalls {
			toolCall, ok := tc.(map[string]interface{})
			if !ok {
				continue
			}
			id, ok := toolCall["id"].(string)
			if !ok || id == "" {
				continue
			}
			if thoughtSigFromToolCall(toolCall) != "" {
				continue // already present
			}
			if cached, ok := h.thoughtSigs[sessionID+":"+id]; ok && cached != "" {
				setThoughtSigOnToolCall(toolCall, cached)
				slog.Debug("injected cached thought_signature",
					"session_id", sessionID,
					"tool_call_id", id)
			}
		}
	}
}

// setAuthHeaders sets the appropriate authentication headers based on the target URL and session
func (h *ProxyHandler) setAuthHeaders(c *gin.Context, req *http.Request, url string, session *store.Session) error {
	if strings.Contains(url, "api.anthropic.com") {
		req.Header.Set("anthropic-version", c.GetHeader("anthropic-version"))
		apiKey := os.Getenv("ANTHROPIC_API_KEY")
		if apiKey == "" {
			slog.Error("ANTHROPIC_API_KEY not configured",
				"error", "ANTHROPIC_API_KEY not configured",
				"session_id", session.ID,
				"operation", "ProxyAnthropicRequest",
			)
			c.JSON(500, gin.H{"error": "ANTHROPIC_API_KEY not configured"})
			return fmt.Errorf("ANTHROPIC_API_KEY not configured")
		}
		req.Header.Set("x-api-key", apiKey)
	} else if strings.Contains(url, "inference.baseten.co") {
		// Baseten uses Bearer token - check Baseten-specific keys first
		apiKey := session.ProxyAPIKey
		if apiKey == "" {
			apiKey = os.Getenv("BASETEN_API_KEY")
		}
		if apiKey == "" {
			slog.Error("BASETEN_API_KEY not configured",
				"error", "BASETEN_API_KEY not configured",
				"session_id", session.ID,
				"operation", "ProxyAnthropicRequest",
			)
			c.JSON(500, gin.H{"error": "BASETEN_API_KEY not configured"})
			return fmt.Errorf("BASETEN_API_KEY not configured")
		}
		req.Header.Set("Authorization", fmt.Sprintf("Bearer %s", apiKey))
	} else if strings.Contains(url, "aiplatform.googleapis.com") {
		if h.googleTokenSource == nil {
			slog.Error("Google ADC not configured for Vertex AI proxy",
				"session_id", session.ID,
				"operation", "ProxyAnthropicRequest",
			)
			c.JSON(500, gin.H{"error": "Google ADC not configured"})
			return fmt.Errorf("google ADC not configured")
		}
		token, err := h.googleTokenSource.Token()
		if err != nil {
			slog.Error("failed to get Google ADC token",
				"session_id", session.ID,
				"error", fmt.Sprintf("%v", err),
			)
			c.JSON(500, gin.H{"error": "Failed to get Google ADC token"})
			return fmt.Errorf("failed to get Google ADC token: %w", err)
		}
		req.Header.Set("Authorization", fmt.Sprintf("Bearer %s", token.AccessToken))
		if project := getGoogleProject(); project != "" {
			req.Header.Set("x-goog-user-project", project)
		}
	} else if strings.Contains(url, "openrouter.ai") || session.ProxyEnabled {
		// OpenRouter or general proxy - check OpenRouter-specific keys
		apiKey := session.ProxyAPIKey
		if apiKey == "" {
			apiKey = os.Getenv("OPENROUTER_API_KEY")
		}
		if apiKey == "" {
			slog.Error("No API key configured for proxy",
				"error", "No API key configured for proxy",
				"session_id", session.ID,
				"operation", "ProxyAnthropicRequest",
			)
			c.JSON(500, gin.H{"error": "No API key configured for proxy"})
			return fmt.Errorf("no API key configured for proxy")
		}
		req.Header.Set("Authorization", fmt.Sprintf("Bearer %s", apiKey))
	}
	return nil
}

func (h *ProxyHandler) ProxyAnthropicRequest(c *gin.Context) {
	startTime := time.Now()
	sessionID := c.Param("session_id")

	slog.Info("🟢 PROXY REQUEST RECEIVED",
		"session_id", sessionID,
		"method", c.Request.Method,
		"path", c.Request.URL.Path,
		"remote_addr", c.Request.RemoteAddr,
		"user_agent", c.Request.UserAgent(),
		"start_time", startTime)

	// Get session with proxy config
	session, err := h.store.GetSession(c.Request.Context(), sessionID)
	if err != nil {
		slog.Error("session not found", "session_id", sessionID, "error", fmt.Sprintf("%v", err))
		c.JSON(404, gin.H{"error": "Session not found"})
		return
	}

	slog.Debug("session loaded",
		"session_id", sessionID,
		"proxy_enabled", session.ProxyEnabled,
		"proxy_base_url", session.ProxyBaseURL,
		"proxy_model_override", session.ProxyModelOverride,
		"has_proxy_api_key", session.ProxyAPIKey != "")

	// Read request body
	bodyBytes, err := io.ReadAll(c.Request.Body)
	if err != nil {
		slog.Error("failed to read request body", "error", fmt.Sprintf("%v", err))
		c.JSON(400, gin.H{"error": "Failed to read request body"})
		return
	}

	slog.Debug("request body read",
		"session_id", sessionID,
		"body_size", len(bodyBytes),
		"elapsed_ms", time.Since(startTime).Milliseconds())

	// Parse to check if streaming is requested
	var requestBody map[string]interface{}
	if err := json.Unmarshal(bodyBytes, &requestBody); err != nil {
		slog.Error("invalid JSON in request", "error", fmt.Sprintf("%v", err))
		c.JSON(400, gin.H{"error": "Invalid JSON"})
		return
	}

	// Save original stream flag before any modification — we need this to know
	// whether to emit SSE back to the client even when we force non-streaming upstream.
	originalStream, _ := requestBody["stream"].(bool)

	// Determine target URL based on session config
	var targetURL string
	var needsTransform bool

	// Check session proxy configuration
	if session.ProxyEnabled && session.ProxyBaseURL != "" {
		// Use configured proxy (e.g., custom proxy server)
		// Handle both formats: with or without /v1 suffix
		baseURL := strings.TrimSuffix(session.ProxyBaseURL, "/v1")
		baseURL = strings.TrimSuffix(baseURL, "/")
		targetURL = baseURL + "/v1/chat/completions"
		needsTransform = true
		slog.Info("using session proxy configuration",
			"session_id", sessionID,
			"target_url", targetURL)
	} else if os.Getenv("OPENROUTER_API_KEY") != "" {
		// If OpenRouter API key is set, use OpenRouter
		targetURL = "https://openrouter.ai/api/v1/chat/completions"
		needsTransform = true
		slog.Info("using OpenRouter proxy",
			"session_id", sessionID,
			"target_url", targetURL)
	} else if os.Getenv("BASETEN_API_KEY") != "" {
		// If Baseten API key is set, use Baseten
		targetURL = "https://inference.baseten.co/v1/chat/completions"
		needsTransform = true
		slog.Info("using Baseten proxy",
			"session_id", sessionID,
			"target_url", targetURL)
	} else if session.ProxyEnabled && h.googleTokenSource != nil {
		// Gemini via Vertex AI: proxy enabled but no explicit base URL → use ADC
		project := getGoogleProject()
		location := getGoogleLocation(session.ProxyModelOverride)
		if project == "" {
			slog.Error("GOOGLE_CLOUD_PROJECT not set and quota_project_id not found in ADC",
				"session_id", sessionID)
			c.JSON(500, gin.H{"error": "Google Cloud project not configured"})
			return
		}
		targetURL = buildVertexAIURL(project, location)
		needsTransform = true
		slog.Info("using Gemini via Vertex AI proxy",
			"session_id", sessionID,
			"target_url", targetURL,
			"project", project,
			"location", location)
	} else {
		// Default passthrough to Anthropic
		targetURL = "https://api.anthropic.com/v1/messages"
		needsTransform = false
		slog.Info("using direct Anthropic API",
			"session_id", sessionID,
			"target_url", targetURL)
	}

	// Apply transformations if needed
	if needsTransform {
		transformStart := time.Now()
		// Convert session to map for transform functions
		sessionMap := map[string]interface{}{
			"id":                   session.ID,
			"proxy_enabled":        session.ProxyEnabled,
			"proxy_base_url":       session.ProxyBaseURL,
			"proxy_model_override": session.ProxyModelOverride,
			"proxy_api_key":        session.ProxyAPIKey,
		}
		requestBody = h.transformAnthropicToOpenAI(requestBody, sessionMap)
		slog.Debug("request transformed",
			"session_id", sessionID,
			"transform_duration_ms", time.Since(transformStart).Milliseconds(),
			"model", requestBody["model"])
	}

	// Vertex AI-specific fixups after transformation
	if strings.Contains(targetURL, "aiplatform.googleapis.com") {
		// Move thinking config from extra_body.google.thinking_config to top-level
		// thinking_config, which is the format Vertex AI actually expects.
		if extraBody, ok := requestBody["extra_body"].(map[string]interface{}); ok {
			if google, ok := extraBody["google"].(map[string]interface{}); ok {
				if thinkingConfig, ok := google["thinking_config"].(map[string]interface{}); ok {
					requestBody["thinking_config"] = thinkingConfig
					slog.Debug("moved thinking_config to top level for Vertex AI",
						"session_id", sessionID)
				}
			}
			delete(requestBody, "extra_body")
		}
	}

	// Marshal back to bytes for forwarding
	forwardBytes := bodyBytes
	if needsTransform {
		forwardBytes, _ = json.Marshal(requestBody)
	}

	// Vertex AI: inject any server-cached thought_signatures into outgoing tool_calls.
	// This is the safety net for when the client (Claude Code) strips unknown fields
	// from tool_use blocks in the conversation history.
	if strings.Contains(targetURL, "aiplatform.googleapis.com") && needsTransform {
		h.injectThoughtSigs(sessionID, requestBody)
		forwardBytes, _ = json.Marshal(requestBody)
	}

	// Vertex AI: force non-streaming to upstream. We'll convert the response back
	// to Anthropic SSE format if the client originally requested streaming.
	emitSSEToClient := false
	if strings.Contains(targetURL, "aiplatform.googleapis.com") {
		if stream, _ := requestBody["stream"].(bool); stream || originalStream {
			slog.Info("forcing non-streaming for Vertex AI upstream; will emit SSE to client",
				"session_id", sessionID)
			requestBody["stream"] = false
			emitSSEToClient = originalStream
			if needsTransform {
				forwardBytes, _ = json.Marshal(requestBody)
			}
		}
	}

	// Check if streaming
	stream, _ := requestBody["stream"].(bool)

	slog.Info("routing request",
		"session_id", sessionID,
		"streaming", stream,
		"target_url", targetURL,
		"needs_transform", needsTransform,
		"request_size", len(forwardBytes),
		"elapsed_ms", time.Since(startTime).Milliseconds())

	if stream {
		h.handleStreamingProxy(c, sessionID, targetURL, forwardBytes, needsTransform)
	} else {
		h.handleNonStreamingProxy(c, sessionID, targetURL, forwardBytes, needsTransform, emitSSEToClient)
	}

	slog.Info("proxy request completed",
		"session_id", sessionID,
		"total_duration_ms", time.Since(startTime).Milliseconds())
}

func (h *ProxyHandler) handleNonStreamingProxy(c *gin.Context, sessionID string, url string, body []byte, needsTransform bool, emitSSE bool) {
	handlerStart := time.Now()
	slog.Debug("starting non-streaming proxy",
		"session_id", sessionID,
		"url", url,
		"body_size", len(body))

	// Get session for auth details
	session, _ := h.store.GetSession(c.Request.Context(), sessionID)

	// Retry loop with exponential backoff for 429 rate-limit responses.
	const maxRetries = 3
	backoff := 5 * time.Second

	var resp *http.Response
	var respBody []byte

	for attempt := 0; attempt <= maxRetries; attempt++ {
		// Create request to upstream provider
		req, err := http.NewRequest("POST", url, bytes.NewReader(body))
		if err != nil {
			slog.Error("failed to create upstream request",
				"session_id", sessionID,
				"error", fmt.Sprintf("%v", err))
			c.JSON(500, gin.H{"error": "Failed to create request"})
			return
		}

		// Set headers
		req.Header.Set("Content-Type", "application/json")

		// Set authentication headers based on provider
		if err := h.setAuthHeaders(c, req, url, session); err != nil {
			return
		}

		// Make request
		requestStart := time.Now()
		// Log outgoing request body for Vertex AI to observe thought_signature handling.
		if strings.Contains(url, "aiplatform.googleapis.com") {
			slog.Debug("outgoing Vertex AI request body",
				"session_id", sessionID,
				"body", string(body))
		}
		slog.Info("sending upstream request",
			"session_id", sessionID,
			"url", url,
			"attempt", attempt+1,
			"has_auth", req.Header.Get("Authorization") != "" || req.Header.Get("x-api-key") != "",
			"elapsed_since_handler_start_ms", time.Since(handlerStart).Milliseconds())

		resp, err = h.httpClient.Do(req)
		if err != nil {
			slog.Error("upstream request failed",
				"session_id", sessionID,
				"url", url,
				"error", fmt.Sprintf("%v", err),
				"duration_ms", time.Since(requestStart).Milliseconds())
			c.JSON(500, gin.H{"error": "Upstream request failed"})
			return
		}

		slog.Info("upstream response received",
			"session_id", sessionID,
			"status_code", resp.StatusCode,
			"attempt", attempt+1,
			"duration_ms", time.Since(requestStart).Milliseconds(),
			"content_length", resp.ContentLength)

		// Read response body
		readStart := time.Now()
		respBody, err = io.ReadAll(resp.Body)
		_ = resp.Body.Close()
		if err != nil {
			slog.Error("failed to read response body",
				"session_id", sessionID,
				"error", fmt.Sprintf("%v", err))
			c.JSON(500, gin.H{"error": "Failed to read response"})
			return
		}

		slog.Debug("response body read",
			"session_id", sessionID,
			"body_size", len(respBody),
			"read_duration_ms", time.Since(readStart).Milliseconds())

		// Retry on 429 (rate limit) with exponential backoff
		if resp.StatusCode == 429 && attempt < maxRetries {
			retryAfter := backoff
			if ra := resp.Header.Get("Retry-After"); ra != "" {
				if secs, err := strconv.Atoi(ra); err == nil {
					retryAfter = time.Duration(secs) * time.Second
				}
			}
			slog.Warn("rate limited by upstream, retrying",
				"session_id", sessionID,
				"attempt", attempt+1,
				"retry_after", retryAfter,
				"body", string(respBody))
			select {
			case <-time.After(retryAfter):
			case <-c.Request.Context().Done():
				c.JSON(499, gin.H{"error": "Request cancelled"})
				return
			}
			backoff *= 2
			continue
		}

		// Not a retriable error — proceed with this response
		break
	}

	// For transformed providers, convert non-200 errors to Anthropic error format
	// so Claude Code can display them meaningfully.
	if needsTransform && resp.StatusCode != 200 {
		slog.Error("upstream proxy returned error",
			"session_id", sessionID,
			"url", url,
			"status_code", resp.StatusCode,
			"body", string(respBody))

		// Extract error message from OpenAI-format error (object or array)
		errMsg := fmt.Sprintf("upstream error (HTTP %d): %s", resp.StatusCode, string(respBody))
		var errObj map[string]interface{}
		if json.Unmarshal(respBody, &errObj) == nil {
			if e, ok := errObj["error"].(map[string]interface{}); ok {
				if msg, ok := e["message"].(string); ok {
					errMsg = msg
				}
			}
		} else {
			// Vertex AI wraps errors in a JSON array
			var errArr []map[string]interface{}
			if json.Unmarshal(respBody, &errArr) == nil && len(errArr) > 0 {
				if e, ok := errArr[0]["error"].(map[string]interface{}); ok {
					if msg, ok := e["message"].(string); ok {
						errMsg = msg
					}
				}
			}
		}

		c.JSON(resp.StatusCode, gin.H{
			"type": "error",
			"error": gin.H{
				"type":    "api_error",
				"message": errMsg,
			},
		})
		return
	}

	// Transform response if needed
	if needsTransform && resp.StatusCode == 200 {
		transformStart := time.Now()
		// Log raw Vertex AI response for thought_signature debugging.
		if strings.Contains(url, "aiplatform.googleapis.com") {
			slog.Debug("raw Vertex AI response body",
				"session_id", sessionID,
				"body", string(respBody))
		}
		var openAIResp map[string]interface{}
		if err := json.Unmarshal(respBody, &openAIResp); err == nil {
			// Extract message, finish_reason, and usage from OpenAI response
			if choices, ok := openAIResp["choices"].([]interface{}); ok && len(choices) > 0 {
				choice := choices[0].(map[string]interface{})
				message, _ := choice["message"].(map[string]interface{})
				finishReason, _ := choice["finish_reason"].(string)
				usage, _ := openAIResp["usage"].(map[string]interface{})

				// Cache thought_signatures from Gemini tool calls so we can
				// re-inject them on future turns even if the client strips them.
				// Vertex AI nests the signature at extra_content.google.thought_signature
				// on each tool_call object. For parallel calls, only the first tool_call
				// in the response receives a signature; the rest have none.
				if toolCalls, ok := message["tool_calls"].([]interface{}); ok {
					for _, tc := range toolCalls {
						if toolCall, ok := tc.(map[string]interface{}); ok {
							if id, ok := toolCall["id"].(string); ok && id != "" {
								if sig := thoughtSigFromToolCall(toolCall); sig != "" {
									h.storeThoughtSig(sessionID, id, sig)
									slog.Debug("cached thought_signature",
										"session_id", sessionID,
										"tool_call_id", id)
								}
							}
						}
					}
				}

				anthResp := transformOpenAIToAnthropic(message, finishReason, usage)

				slog.Debug("response transformed",
					"session_id", sessionID,
					"transform_duration_ms", time.Since(transformStart).Milliseconds())

				if emitSSE {
					h.emitAnthropicSSE(c, anthResp)
					slog.Info("non-streaming proxy completed (SSE emit)",
						"session_id", sessionID,
						"total_duration_ms", time.Since(handlerStart).Milliseconds())
					return
				}

				respBody, _ = json.Marshal(anthResp)
			}
		} else {
			slog.Warn("failed to parse OpenAI response for transformation",
				"session_id", sessionID,
				"error", err)
		}
	}

	// Forward response
	c.Data(resp.StatusCode, "application/json", respBody)

	slog.Info("non-streaming proxy completed",
		"session_id", sessionID,
		"total_duration_ms", time.Since(handlerStart).Milliseconds(),
		"response_size", len(respBody))
}

// emitAnthropicSSE converts a complete Anthropic JSON response into the SSE event
// stream format that Claude Code expects when it sends stream:true. This is needed
// because Vertex AI non-streaming responses must be re-wrapped as SSE for the client.
func (h *ProxyHandler) emitAnthropicSSE(c *gin.Context, anthResp map[string]interface{}) {
	c.Header("Content-Type", "text/event-stream")
	c.Header("Cache-Control", "no-cache")
	c.Header("Connection", "keep-alive")
	c.Header("X-Accel-Buffering", "no")

	flusher, ok := c.Writer.(http.Flusher)
	if !ok {
		data, _ := json.Marshal(anthResp)
		c.Data(200, "application/json", data)
		return
	}

	id, _ := anthResp["id"].(string)
	stopReason, _ := anthResp["stop_reason"].(string)
	usage, _ := anthResp["usage"].(map[string]interface{})
	content, _ := anthResp["content"].([]interface{})

	inputTokens := 0
	outputTokens := 0
	if usage != nil {
		if v, ok := usage["input_tokens"].(int); ok {
			inputTokens = v
		}
		if v, ok := usage["output_tokens"].(int); ok {
			outputTokens = v
		}
	}

	writeEvent := func(event string, data interface{}) {
		b, _ := json.Marshal(data)
		fmt.Fprintf(c.Writer, "event: %s\ndata: %s\n\n", event, b)
		flusher.Flush()
	}

	writeEvent("message_start", map[string]interface{}{
		"type": "message_start",
		"message": map[string]interface{}{
			"id":            id,
			"type":          "message",
			"role":          "assistant",
			"content":       []interface{}{},
			"model":         "proxy-model",
			"stop_reason":   nil,
			"stop_sequence": nil,
			"usage": map[string]interface{}{
				"input_tokens":  inputTokens,
				"output_tokens": 1,
			},
		},
	})

	writeEvent("ping", map[string]interface{}{"type": "ping"})

	for idx, block := range content {
		blockMap, ok := block.(map[string]interface{})
		if !ok {
			continue
		}
		blockType, _ := blockMap["type"].(string)

		switch blockType {
		case "text":
			text, _ := blockMap["text"].(string)
			writeEvent("content_block_start", map[string]interface{}{
				"type":  "content_block_start",
				"index": idx,
				"content_block": map[string]interface{}{
					"type": "text",
					"text": "",
				},
			})
			if text != "" {
				writeEvent("content_block_delta", map[string]interface{}{
					"type":  "content_block_delta",
					"index": idx,
					"delta": map[string]interface{}{
						"type": "text_delta",
						"text": text,
					},
				})
			}
			writeEvent("content_block_stop", map[string]interface{}{
				"type":  "content_block_stop",
				"index": idx,
			})

		case "tool_use":
			toolID, _ := blockMap["id"].(string)
			toolName, _ := blockMap["name"].(string)
			input, _ := blockMap["input"].(map[string]interface{})
			contentBlock := map[string]interface{}{
				"type":  "tool_use",
				"id":    toolID,
				"name":  toolName,
				"input": map[string]interface{}{},
			}
			// Include thought_signature so Claude Code stores and echoes it back on
			// the next turn — Gemini rejects requests that drop this field.
			if sig, ok := blockMap["thought_signature"].(string); ok && sig != "" {
				contentBlock["thought_signature"] = sig
			}
			writeEvent("content_block_start", map[string]interface{}{
				"type":          "content_block_start",
				"index":         idx,
				"content_block": contentBlock,
			})
			if len(input) > 0 {
				inputJSON, _ := json.Marshal(input)
				writeEvent("content_block_delta", map[string]interface{}{
					"type":  "content_block_delta",
					"index": idx,
					"delta": map[string]interface{}{
						"type":         "input_json_delta",
						"partial_json": string(inputJSON),
					},
				})
			}
			writeEvent("content_block_stop", map[string]interface{}{
				"type":  "content_block_stop",
				"index": idx,
			})
		}
	}

	writeEvent("message_delta", map[string]interface{}{
		"type": "message_delta",
		"delta": map[string]interface{}{
			"stop_reason":   stopReason,
			"stop_sequence": nil,
		},
		"usage": map[string]interface{}{
			"output_tokens": outputTokens,
		},
	})

	writeEvent("message_stop", map[string]interface{}{"type": "message_stop"})
}

func (h *ProxyHandler) handleStreamingProxy(c *gin.Context, sessionID string, url string, body []byte, needsTransform bool) {
	handlerStart := time.Now()
	slog.Debug("starting streaming proxy",
		"session_id", sessionID,
		"url", url,
		"body_size", len(body))

	// Get session for auth details
	session, _ := h.store.GetSession(c.Request.Context(), sessionID)

	// Create request to upstream provider
	req, err := http.NewRequest("POST", url, bytes.NewReader(body))
	if err != nil {
		slog.Error("failed to create streaming upstream request",
			"session_id", sessionID,
			"error", fmt.Sprintf("%v", err))
		c.JSON(500, gin.H{"error": "Failed to create request"})
		return
	}

	// Set headers
	req.Header.Set("Content-Type", "application/json")

	// Set authentication headers based on provider
	if err := h.setAuthHeaders(c, req, url, session); err != nil {
		return
	}

	// Make request
	requestStart := time.Now()
	slog.Info("sending streaming upstream request",
		"session_id", sessionID,
		"url", url,
		"has_auth", req.Header.Get("Authorization") != "" || req.Header.Get("x-api-key") != "")

	resp, err := h.httpClient.Do(req)
	if err != nil {
		slog.Error("streaming upstream request failed",
			"session_id", sessionID,
			"url", url,
			"error", fmt.Sprintf("%v", err),
			"duration_ms", time.Since(requestStart).Milliseconds())
		c.JSON(500, gin.H{"error": "Upstream request failed"})
		return
	}
	defer func() { _ = resp.Body.Close() }()

	slog.Info("streaming response started",
		"session_id", sessionID,
		"status_code", resp.StatusCode,
		"initial_response_ms", time.Since(requestStart).Milliseconds())

	// Set SSE headers
	c.Header("Content-Type", "text/event-stream")
	c.Header("Cache-Control", "no-cache")
	c.Header("Connection", "keep-alive")
	c.Header("X-Accel-Buffering", "no")

	// Get flusher
	flusher, ok := c.Writer.(http.Flusher)
	if !ok {
		c.JSON(500, gin.H{"error": "Streaming not supported"})
		return
	}

	// Stream response
	scanner := bufio.NewScanner(resp.Body)
	chunkCount := 0

	for scanner.Scan() {
		line := scanner.Text()
		chunkCount++

		if chunkCount == 1 {
			slog.Debug("first streaming chunk received",
				"session_id", sessionID,
				"time_to_first_chunk_ms", time.Since(requestStart).Milliseconds())
		}

		// TODO: For transformed responses, we'd need to buffer and transform
		// SSE events from OpenAI format to Anthropic format.
		// For MVP, we disable streaming for transformed requests.
		// Future enhancement: Parse SSE events and transform on the fly.

		_, _ = fmt.Fprintf(c.Writer, "%s\n", line)
		flusher.Flush()
	}

	if err := scanner.Err(); err != nil {
		slog.Error("streaming scanner error",
			"session_id", sessionID,
			"error", fmt.Sprintf("%v", err))
		_, _ = fmt.Fprintf(c.Writer, "event: error\ndata: %s\n\n", err.Error())
		flusher.Flush()
	}

	slog.Info("streaming proxy completed",
		"session_id", sessionID,
		"total_duration_ms", time.Since(handlerStart).Milliseconds(),
		"chunk_count", chunkCount)
}
