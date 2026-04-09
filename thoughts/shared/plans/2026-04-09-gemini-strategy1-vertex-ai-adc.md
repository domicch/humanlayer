# Gemini Support via Proxy (Strategy 1, Vertex AI ADC) — Implementation Plan

## Overview

Extend the existing Anthropic proxy mechanism to route Claude Code's LLM inference to Gemini via the Vertex AI OpenAI-compatible endpoint, authenticated via Google Application Default Credentials (ADC). No Gemini API key is required; the user's SSO identity via `~/.config/gcloud/application_default_credentials.json` is used instead. Claude Code remains the agent shell; only the LLM inference backend changes.

## Current State Analysis

The proxy mechanism (`hld/api/handlers/proxy.go`) already:
- Intercepts Claude Code API calls by overriding `ANTHROPIC_BASE_URL` at session launch (`hld/session/manager.go:383-408`)
- Transforms Anthropic ↔ OpenAI format (`proxy_transform.go`)
- Authenticates via `session.ProxyAPIKey` or env vars for OpenRouter/Baseten (`proxy.go:35-83`)

The WUI already has a multi-provider model selector supporting `'anthropic' | 'openrouter' | 'baseten'` (`types.ts:37`), with hardcoded base URLs per provider in `useSessionLauncher.ts:319-335`.

**ADC status on the development machine**:
- `~/.config/gcloud/application_default_credentials.json` exists, type `authorized_user`
- `quota_project_id: ca-gcp-mesh-agents-dev` (used as billing project)
- `GOOGLE_CLOUD_PROJECT`, `GOOGLE_CLOUD_LOCATION` are not set (will be read from ADC / defaulted to `us-central1`)

**Known limitation**: The proxy's streaming path pipes OpenAI SSE events directly to Claude Code without transformation (`proxy.go:401-404`, TODO). Claude Code cannot parse raw OpenAI SSE. Streaming is therefore **disabled for Gemini proxy sessions** in this plan.

## Desired End State

A user can launch a Claude Code session via the WUI with "Gemini" as the provider and select from a dropdown of Gemini 2.5 and 3.x models. LLM inference is routed through the hld proxy to the Vertex AI OpenAI-compatible endpoint, authenticated transparently via ADC. No API key is required in the UI.

**Verification**:
1. Launch a new session from WUI with provider=Gemini, model=`google/gemini-2.5-pro`
2. Session starts and Claude Code receives responses from Gemini
3. Approvals flow through hlyr as normal
4. Session runs to completion without auth errors

## What We're NOT Doing

- Streaming responses for Gemini (deferred — requires SSE transform from OpenAI → Anthropic format)
- Native Gemini API (`generativelanguage.googleapis.com`) — using Vertex AI only
- API key support for Gemini (ADC only in this plan)
- New DB schema columns — reusing existing `proxy_enabled`, `proxy_base_url`, `proxy_model_override`, `proxy_api_key` fields
- Strategy 2 (Gemini CLI wrapper) or Strategy 3 (full provider abstraction)
- `ConfigStatus` API reporting for Gemini ADC health

## Key Discoveries

- Vertex AI OpenAI-compatible endpoint: `https://{location}-aiplatform.googleapis.com/v1beta1/projects/{project}/locations/{location}/endpoints/openapi/chat/completions`
  — note: **no `/v1/` prefix** before `chat/completions`, unlike OpenRouter/Baseten
- `golang.org/x/oauth2/google.FindDefaultCredentials()` returns an auto-refreshing `oauth2.TokenSource` — no manual token refresh logic needed
- Bearer tokens expire after 1 hour; the TokenSource handles refresh automatically
- `x-goog-user-project` header is required alongside the Bearer token for billing attribution
- The proxy's `ProxyBaseURL` appends `/v1/chat/completions` (`proxy.go:143`), which would produce a wrong URL for Vertex AI. The Gemini auto-detection path will **bypass** this construction and set the full URL directly.
- `transformAnthropicToOpenAI` already uses `proxy_model_override` as-is when set (`proxy_transform.go:101-121`) — Gemini model names pass through correctly.
- **Vertex AI OpenAI-compatible endpoint requires a `google/` prefix on model names** — e.g., `google/gemini-2.5-pro`, not `gemini-2.5-pro`. All model values stored in `ProxyModelOverride` and sent from the WUI must use this prefix.
- Available models as of April 2026 (GA stable): `google/gemini-2.5-pro`, `google/gemini-2.5-flash`, `google/gemini-2.5-flash-lite`. Preview: `google/gemini-3.1-pro-preview`, `google/gemini-3.1-pro-preview-customtools`, `google/gemini-3.1-flash-lite-preview`, `google/gemini-3-flash-preview`. Do NOT use `google/gemini-3-pro-preview` — discontinued March 26, 2026.
- ModelSelector detects provider from `session.proxyBaseUrl` (`ModelSelector.tsx:52-74`). For Gemini, detection will use `session.proxyModelOverride.startsWith('google/gemini')` since the base URL is empty.

## Implementation Approach

Two phases:

1. **Backend (hld)**: Add ADC token sourcing to `ProxyHandler`; add Vertex AI as an auto-detected provider target; force non-streaming for Vertex AI sessions.
2. **Frontend (WUI)**: Add `'gemini'` to the provider union; add Gemini config in session launcher and model selector.

---

## Phase 1: ADC Token Support in hld Proxy

### Overview

Add Google ADC as an auth mechanism in the proxy. When a session has `ProxyEnabled=true` and no `ProxyBaseURL` configured, and ADC credentials are available, route inference to Vertex AI.

### Changes Required

#### 1. Add `golang.org/x/oauth2` dependency

**Directory**: `hld/`

```bash
cd hld && go get golang.org/x/oauth2
```

This adds `golang.org/x/oauth2` (and its `google` sub-package) to `go.mod` and `go.sum`.

#### 2. Add helpers and ADC token source to `ProxyHandler`

**File**: `hld/api/handlers/proxy.go`

Add imports:
```go
import (
    // existing imports...
    "context"
    "encoding/json"
    "os"
    "path/filepath"

    "golang.org/x/oauth2"
    "golang.org/x/oauth2/google"
)
```

Add `googleTokenSource` field to `ProxyHandler`:
```go
type ProxyHandler struct {
    sessionManager  session.SessionManager
    store           store.ConversationStore
    httpClient      *http.Client
    googleTokenSource oauth2.TokenSource  // nil if ADC not available
}
```

Add helper functions (new, outside any method):
```go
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

// getGoogleLocation returns the GCP region for Vertex AI.
// Defaults to us-central1 if GOOGLE_CLOUD_LOCATION is not set.
func getGoogleLocation() string {
    if l := os.Getenv("GOOGLE_CLOUD_LOCATION"); l != "" {
        return l
    }
    return "us-central1"
}

// buildVertexAIURL constructs the Vertex AI OpenAI-compatible chat completions endpoint.
func buildVertexAIURL(project, location string) string {
    return fmt.Sprintf(
        "https://%s-aiplatform.googleapis.com/v1beta1/projects/%s/locations/%s/endpoints/openapi/chat/completions",
        location, project, location,
    )
}
```

Update `NewProxyHandler` to initialize the token source:
```go
func NewProxyHandler(sessionManager session.SessionManager, store store.ConversationStore) *ProxyHandler {
    handler := &ProxyHandler{
        sessionManager: sessionManager,
        store:          store,
        httpClient:     &http.Client{},
    }
    creds, err := google.FindDefaultCredentials(context.Background(),
        "https://www.googleapis.com/auth/cloud-platform")
    if err != nil {
        slog.Info("Google ADC not available, Gemini proxy disabled", "error", err)
    } else {
        handler.googleTokenSource = creds.TokenSource
        slog.Info("Google ADC initialized for Gemini proxy support",
            "project", getGoogleProject(),
            "location", getGoogleLocation())
    }
    return handler
}
```

#### 3. Add Vertex AI branch in `setAuthHeaders`

**File**: `hld/api/handlers/proxy.go`, function `setAuthHeaders` (currently lines 35-83)

Add a new branch **before** the OpenRouter/generic branch:
```go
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
    // existing OpenRouter/generic branch...
```

#### 4. Add Gemini auto-detection in target URL resolution

**File**: `hld/api/handlers/proxy.go`, function `ProxyAnthropicRequest` (lines 138-169)

Add a new branch **between** the Baseten check and the Anthropic fallback:
```go
} else if os.Getenv("BASETEN_API_KEY") != "" {
    // existing Baseten branch...
} else if session.ProxyEnabled && h.googleTokenSource != nil {
    // Gemini via Vertex AI: proxy enabled but no explicit base URL → use ADC
    project := getGoogleProject()
    location := getGoogleLocation()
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
    // existing Anthropic passthrough...
```

#### 5. Force non-streaming for Vertex AI

**File**: `hld/api/handlers/proxy.go`, function `ProxyAnthropicRequest`

After the target URL resolution block, before the stream dispatch (around line 196), add:
```go
// Vertex AI: force non-streaming (SSE format transform not yet implemented)
if strings.Contains(targetURL, "aiplatform.googleapis.com") && stream {
    slog.Info("forcing non-streaming for Vertex AI proxy (SSE transform TODO)",
        "session_id", sessionID)
    requestBody["stream"] = false
    stream = false
    // Re-marshal so the forwarded body also has stream=false
    if needsTransform {
        forwardBytes, _ = json.Marshal(requestBody)
    } else {
        forwardBytes, _ = json.Marshal(requestBody)
    }
}
```

### Success Criteria

#### Automated Verification:
- [x] Dependencies compile: `cd hld && go build ./...`
- [x] Tests pass: `cd hld && go test ./...`
- [ ] Linting passes: `make -C hld lint` (or `cd hld && golangci-lint run`)

#### Manual Verification:
- [ ] With ADC present: `NewProxyHandler` logs "Google ADC initialized for Gemini proxy support" at daemon startup
- [ ] With ADC absent: logs "Google ADC not available, Gemini proxy disabled" (test by temporarily unsetting ADC)
- [ ] A session with `ProxyEnabled=true`, `ProxyBaseURL=""`, `ProxyModelOverride="google/gemini-2.5-pro"` routes to Vertex AI URL (check daemon logs)
- [ ] Auth header is `Authorization: Bearer <token>` and `x-goog-user-project: ca-gcp-mesh-agents-dev` (check via verbose logging or mitmproxy)

**Implementation Note**: After completing Phase 1 and all automated verification passes, pause here for manual confirmation that the Gemini proxy routes correctly before proceeding to Phase 2.

---

## Phase 2: WUI Gemini Provider Support

### Overview

Add `'gemini'` as a provider option in the WUI session launcher and model selector. No API key input — the daemon's ADC handles auth transparently.

### Changes Required

#### 1. Add `'gemini'` to provider union

**File**: `humanlayer-wui/src/lib/daemon/types.ts`

Line 37 — `LaunchSessionParams.provider`:
```ts
provider?: 'anthropic' | 'openrouter' | 'baseten' | 'gemini'
```

Line 207 — `LaunchSessionRequest.provider`:
```ts
provider?: 'anthropic' | 'openrouter' | 'baseten' | 'gemini'
```

#### 2. Add Gemini model key and config in `useSessionLauncher.ts`

**File**: `humanlayer-wui/src/hooks/useSessionLauncher.ts`

Add new localStorage key constant (after existing keys at lines 52-58):
```ts
const GEMINI_MODEL_KEY = 'humanlayer-gemini-model'
```

Update `getSavedModel()` (lines 70-79) to handle `'gemini'`:
```ts
function getSavedModel(provider: string): string {
  if (provider === 'openrouter') return localStorage.getItem(OPENROUTER_MODEL_KEY) || ''
  if (provider === 'baseten') return localStorage.getItem(BASETEN_MODEL_KEY) || ''
  if (provider === 'gemini') return localStorage.getItem(GEMINI_MODEL_KEY) || 'google/gemini-2.5-pro'
  return localStorage.getItem(MODEL_KEY) || 'claude-sonnet-4-5'
}
```

Update `setConfig` persistence (lines 190-197) to save Gemini model:
```ts
// In the model persistence ternary, add gemini branch:
const modelStorageKey =
  newConfig.provider === 'openrouter' ? OPENROUTER_MODEL_KEY
  : newConfig.provider === 'baseten' ? BASETEN_MODEL_KEY
  : newConfig.provider === 'gemini' ? GEMINI_MODEL_KEY
  : MODEL_KEY
```

Add Gemini launch config block in `launchSession()` (after the Baseten block, lines 328-335):
```ts
...(config.provider === 'gemini'
  ? {
      proxy_enabled: true,
      proxy_base_url: '',              // daemon auto-constructs Vertex AI URL via ADC
      proxy_model_override: config.model || 'google/gemini-2.5-pro',
      proxy_api_key: '',               // ADC handles auth, no key needed
    }
  : {}),
```

#### 3. Add Gemini provider UI in `ModelSelector.tsx`

**File**: `humanlayer-wui/src/components/internal/SessionDetail/components/ModelSelector.tsx`

Update `getProviderAndModel()` (lines 52-74) to detect Gemini from an existing session. Add before the `anthropic` fallthrough:
```ts
// Detect Gemini by model name prefix (proxy_base_url is empty for auto-detected Vertex AI)
if (session.proxyEnabled && session.proxyModelOverride?.startsWith('google/gemini')) {
  return { provider: 'gemini', model: session.proxyModelOverride }
}
```

Add `'gemini'` to the provider dropdown options (lines 333-353):
```tsx
<SelectItem value="gemini">Gemini (Vertex AI)</SelectItem>
```

Add Gemini UI branch in the model input rendering (after the Baseten branch, around lines 374-389). Use a `<Select>` dropdown for the known models rather than free text:
```tsx
{provider === 'gemini' && (
  <Select value={customModel} onValueChange={setCustomModel}>
    <SelectTrigger>
      <SelectValue placeholder="Select Gemini model" />
    </SelectTrigger>
    <SelectContent>
      <SelectGroup>
        <SelectLabel>Stable (GA)</SelectLabel>
        <SelectItem value="google/gemini-2.5-pro">gemini-2.5-pro</SelectItem>
        <SelectItem value="google/gemini-2.5-flash">gemini-2.5-flash</SelectItem>
        <SelectItem value="google/gemini-2.5-flash-lite">gemini-2.5-flash-lite</SelectItem>
      </SelectGroup>
      <SelectGroup>
        <SelectLabel>Preview</SelectLabel>
        <SelectItem value="google/gemini-3.1-pro-preview">gemini-3.1-pro-preview</SelectItem>
        <SelectItem value="google/gemini-3.1-pro-preview-customtools">gemini-3.1-pro-preview-customtools</SelectItem>
        <SelectItem value="google/gemini-3.1-flash-lite-preview">gemini-3.1-flash-lite-preview</SelectItem>
        <SelectItem value="google/gemini-3-flash-preview">gemini-3-flash-preview</SelectItem>
      </SelectGroup>
    </SelectContent>
  </Select>
)}
```

Note: Use the same `Select`, `SelectTrigger`, `SelectValue`, `SelectContent`, `SelectGroup`, `SelectLabel`, `SelectItem` components already imported for the Anthropic model dropdown.

Update `handleApply` (lines 200-232) to handle Gemini. Add after the Baseten block:
```ts
case 'gemini':
  proxyConfig = {
    proxyEnabled: true,
    proxyBaseUrl: '',
    proxyModelOverride: customModel || 'google/gemini-2.5-pro',
    proxyApiKey: undefined,
  }
  modelValue = ''
  break
```

Note: Gemini does not need an API key input field in the UI — the auth is transparent via ADC. The existing API key state variable (`apiKey`) is irrelevant for Gemini.

### Success Criteria

#### Automated Verification:
- [x] TypeScript compiles: `npm run typecheck`
- [x] No linting errors: `npm run lint`

#### Manual Verification:
- [ ] "Gemini (Vertex AI)" appears in the provider dropdown when Advanced Providers is enabled in settings
- [ ] Selecting Gemini shows a model dropdown with Stable (GA) and Preview groups; no API key field shown
- [ ] Launching a session with Gemini provider sends `proxy_enabled=true`, `proxy_base_url=""`, `proxy_model_override="google/gemini-2.5-pro"`, `proxy_api_key=""` to the daemon (verify via daemon logs)
- [ ] The full session completes a task with Gemini inference (non-streaming)
- [ ] ModelSelector on an existing Gemini session detects provider as "Gemini (Vertex AI)" and shows the model name correctly

**Implementation Note**: After completing Phase 2, do a full end-to-end test: launch a Gemini session, verify it completes a small task, and verify approvals still flow through hlyr.

---

## Testing Strategy

### Unit Tests:
- `hld/api/handlers/proxy_test.go` (if it exists): add test cases for `setAuthHeaders` with a mock `oauth2.TokenSource` and a Vertex AI URL
- Test `getGoogleProject()` with and without env var set

### Manual Testing Steps:
1. Build daemon: `cd hld && go build -o hld-dev ./cmd/hld/`
2. Start daemon: follow dev setup from memory (HUMANLAYER_DAEMON_SOCKET, HUMANLAYER_DATABASE_PATH, HUMANLAYER_DAEMON_HTTP_PORT)
3. Build WUI: `cd humanlayer-wui && npm run build`
4. Launch WUI dev server: `cd humanlayer-wui && VITE_HUMANLAYER_DAEMON_HTTP_PORT=7778 npm run dev`
5. Open Settings → enable Advanced Providers
6. New session → provider = Gemini → model = `google/gemini-2.5-pro` → launch
7. Observe daemon logs for `"using Gemini via Vertex AI proxy"` and successful upstream calls
8. Verify the session runs and produces output

## Migration Notes

No database migrations required. The existing proxy columns (`proxy_enabled`, `proxy_base_url`, `proxy_model_override`, `proxy_api_key`) are reused as-is. Existing sessions are unaffected.

## References

- Research document: `thoughts/shared/research/2026-04-04-gemini-support-extension.md`
- Proxy handler: `hld/api/handlers/proxy.go`
- Proxy transform: `hld/api/handlers/proxy_transform.go`
- Session proxy injection: `hld/session/manager.go:383-408`
- WUI provider union: `humanlayer-wui/src/lib/daemon/types.ts:37`
- WUI session launcher: `humanlayer-wui/src/hooks/useSessionLauncher.ts:308-336`
- WUI model selector: `humanlayer-wui/src/components/internal/SessionDetail/components/ModelSelector.tsx:52-74`
- Vertex AI OpenAI-compatible endpoint docs: https://cloud.google.com/vertex-ai/generative-ai/docs/start/openai
