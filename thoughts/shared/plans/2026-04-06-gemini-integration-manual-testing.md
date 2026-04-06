# Gemini CLI Integration — Manual Testing Guide

## Prerequisites

1. **Gemini CLI installed:**
   ```bash
   npm install -g @google/gemini-cli
   gemini --version
   ```

2. **Gemini API key configured:**
   ```bash
   export GEMINI_API_KEY=<your-key>
   # or run `gemini` once to authenticate interactively
   ```

3. **hlyr built** (provides the MCP approval server Gemini uses):
   ```bash
   cd hlyr && bun run build
   # verify:
   hlyr mcp gemini_approvals --help
   ```

4. **HLD TypeScript SDK built** (required by the WUI — local file dependency):
   ```bash
   cd hld/sdk/typescript
   npm install
   node_modules/.bin/tsc   # bun not required; tsc is in local node_modules
   ```

5. **WUI dependencies installed:**
   ```bash
   cd humanlayer-wui
   npm install
   ```

---

## Step 1 — Start the Dev Daemon

Run in a dedicated terminal. Uses a separate socket/port/database to avoid conflicting with the production daemon.

```bash
cd hld
HUMANLAYER_DATABASE_PATH=/tmp/humanlayer-dev.db \
HUMANLAYER_DAEMON_SOCKET=/tmp/humanlayer-dev.sock \
HUMANLAYER_DAEMON_HTTP_PORT=7778 \
go run ./cmd/hld/
```

Expected output: daemon starts without error, logs show `level=INFO msg="daemon started"`.

**Verify config API returns Gemini fields:**
```bash
curl -s http://localhost:7778/api/v1/config | jq '{gemini_available, gemini_path, gemini_detected_path}'
```

Expected:
```json
{
  "gemini_available": true,
  "gemini_path": "",
  "gemini_detected_path": "/path/to/gemini"
}
```

If `gemini_available` is `false`, check that `gemini` is on PATH.

---

## Step 2 — Start the WUI Dev Server

Run in a second terminal, pointed at the dev daemon:

```bash
cd humanlayer-wui
VITE_HUMANLAYER_DAEMON_HTTP_PORT=7778 npm run dev
```

Open the URL shown (typically `http://localhost:1420` or `http://localhost:5173`).

---

## Step 3 — Settings Dialog

1. Open **Settings** (gear icon or keyboard shortcut)
2. Verify a **Gemini** section appears below the Claude section
3. Verify the detected binary path is shown (e.g. `/Users/.../bin/gemini`)
4. Verify an **Available** badge is shown (green) when Gemini is found
5. Test the manual path input: clear the field, enter a bad path, click update → badge should show **Not found**
6. Restore auto-detect by clearing the field → badge should return to **Available**

---

## Step 4 — Session Launcher: Provider Selection

1. Click **New Session**
2. Enable **Advanced Providers** (toggle in session launcher or settings)
3. Open the **Provider** dropdown
4. Verify **Gemini** appears as an option alongside Anthropic, OpenRouter, Baseten
5. Select **Gemini**
6. Verify the **Model** dropdown changes to show:
   - Gemini 2.5 Pro
   - Gemini 2.5 Flash
7. Select **Gemini 2.5 Flash**

---

## Step 5 — Launch a Gemini Session (Basic)

1. With Gemini provider + Gemini 2.5 Flash selected, enter prompt:
   ```
   say hello and tell me what tools you have available
   ```
2. Click **Launch**
3. Verify the session appears in the session list with a **Gemini** provider badge
4. Verify Gemini responds in the conversation view
5. Verify events (messages, tool calls) stream into the UI

---

## Step 6 — Approval Flow: write_file

1. Start a new Gemini session with prompt:
   ```
   create a file called /tmp/gemini-test.txt with the content "hello from gemini"
   ```
2. Verify an **approval request** appears in the WUI for `write_file`
3. **Approve** it
4. Verify the file was created:
   ```bash
   cat /tmp/gemini-test.txt
   ```
5. Expected: `hello from gemini`

---

## Step 7 — Approval Flow: write_file (Deny)

1. Start a new Gemini session with prompt:
   ```
   create a file called /tmp/gemini-denied.txt with the content "should not exist"
   ```
2. Verify an approval request appears for `write_file`
3. **Deny** it
4. Verify Gemini receives the denial and stops (no file created):
   ```bash
   ls /tmp/gemini-denied.txt  # should not exist
   ```

---

## Step 8 — Approval Flow: run_shell_command

1. Start a new Gemini session with prompt:
   ```
   run the command: echo "hello from shell"
   ```
2. Verify an approval request appears for `run_shell_command`
3. **Approve** it
4. Verify the command output appears in the conversation

---

## Step 9 — Approval Flow: replace

1. First create a test file:
   ```bash
   echo "original content" > /tmp/gemini-replace-test.txt
   ```
2. Start a new Gemini session with prompt:
   ```
   in the file /tmp/gemini-replace-test.txt, replace "original content" with "replaced content"
   ```
3. Verify an approval request appears for `replace`
4. **Approve** it
5. Verify the file was updated:
   ```bash
   cat /tmp/gemini-replace-test.txt
   ```

---

## Step 10 — Claude Sessions Unaffected

1. Create a new session with provider **Anthropic** (default)
2. Verify it launches normally and appears with no Gemini badge
3. Verify Claude's normal approval flow still works (permission prompt tool, not the Gemini MCP server)

---

## Step 11 — DB Migration Verification

Verify the `provider` column exists and Gemini sessions are stored correctly:

```bash
sqlite3 /tmp/humanlayer-dev.db "SELECT id, provider, status FROM sessions ORDER BY created_at DESC LIMIT 5;"
```

Expected: Gemini sessions show `provider=gemini`, Claude sessions show `provider=claude`.

---

## Checklist

### Phase 6 (API)
- [ ] `curl localhost:7778/api/v1/config` returns `gemini_available`, `gemini_path`, `gemini_detected_path`

### Phase 5 (WUI)
- [ ] Settings dialog shows Gemini binary section with auto-detect
- [ ] Provider selector shows "Gemini" option
- [ ] Selecting Gemini shows Gemini model dropdown (Pro / Flash)
- [ ] Existing Claude session creation flow is unaffected

### Phase 3 (Session launch)
- [ ] Gemini session appears in session list with provider badge
- [ ] Gemini streams events into conversation store (visible in UI)
- [ ] Claude sessions still work normally

### Phase 2 (Approval MCP server)
- [ ] `write_file` approval request appears → approve → file created
- [ ] `write_file` approval request appears → deny → file not created
- [ ] `run_shell_command` approval request appears → approve → output returned
- [ ] `replace` approval request appears → approve → file updated

### Phase 4 (DB)
- [ ] `provider` column in DB shows `gemini` for Gemini sessions
- [ ] Existing sessions have `provider=claude` default
