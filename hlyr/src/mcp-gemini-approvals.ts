import { execSync } from 'child_process'
import * as fs from 'fs'
import { Server } from '@modelcontextprotocol/sdk/server/index.js'
import { StdioServerTransport } from '@modelcontextprotocol/sdk/server/stdio.js'
import {
  CallToolRequestSchema,
  ErrorCode,
  ListToolsRequestSchema,
  McpError,
} from '@modelcontextprotocol/sdk/types.js'
import { resolveFullConfig } from './config.js'
import { DaemonClient } from './daemonClient.js'
import { logger } from './mcpLogger.js'

/**
 * Start the Gemini approvals MCP server.
 *
 * Re-implements the three sensitive Gemini built-in tools (run_shell_command,
 * write_file, replace) with HumanLayer approval gates. Gemini's policy engine
 * denies the native versions; this MCP server provides gated equivalents.
 *
 * Response format is plain text (not Claude SDK's { behavior: 'allow'|'deny' }).
 */
export async function startGeminiApprovalsMCPServer() {
  logger.info('Starting Gemini approvals MCP server')
  logger.info('Environment variables', {
    HUMANLAYER_DAEMON_SOCKET: process.env.HUMANLAYER_DAEMON_SOCKET,
    HUMANLAYER_SESSION_ID: process.env.HUMANLAYER_SESSION_ID,
  })

  const server = new Server(
    {
      name: 'humanlayer-gemini-local-approvals',
      version: '1.0.0',
    },
    {
      capabilities: {
        tools: {},
      },
    },
  )

  const resolvedConfig = resolveFullConfig({})
  const socketPath = process.env.HUMANLAYER_DAEMON_SOCKET || resolvedConfig.daemon_socket
  logger.info('Creating daemon client', { socketPath })
  const daemonClient = new DaemonClient(socketPath)

  server.setRequestHandler(ListToolsRequestSchema, async () => {
    logger.info('ListTools request received')
    const tools = [
      {
        name: 'hl_run_shell_command',
        description: 'Run a shell command with HumanLayer approval',
        inputSchema: {
          type: 'object',
          properties: {
            command: { type: 'string', description: 'The shell command to run' },
            is_background: {
              type: 'boolean',
              description: 'Whether to run the command in the background',
            },
            description: {
              type: 'string',
              description: 'Human-readable reason for running this command',
            },
          },
          required: ['command'],
        },
      },
      {
        name: 'hl_write_file',
        description: 'Write content to a file with HumanLayer approval',
        inputSchema: {
          type: 'object',
          properties: {
            path: { type: 'string', description: 'The file path to write' },
            content: { type: 'string', description: 'The content to write' },
            description: {
              type: 'string',
              description: 'Human-readable reason for writing this file',
            },
          },
          required: ['path', 'content'],
        },
      },
      {
        name: 'hl_replace',
        description: 'Replace a string in a file with HumanLayer approval',
        inputSchema: {
          type: 'object',
          properties: {
            path: { type: 'string', description: 'The file path to modify' },
            old_string: { type: 'string', description: 'The string to find and replace' },
            new_string: { type: 'string', description: 'The replacement string' },
            description: {
              type: 'string',
              description: 'Human-readable reason for this replacement',
            },
          },
          required: ['path', 'old_string', 'new_string'],
        },
      },
    ]
    logger.info('Returning tools', { tools: tools.map(t => t.name) })
    return { tools }
  })

  server.setRequestHandler(CallToolRequestSchema, async request => {
    const toolName = request.params.name
    logger.debug('Received tool call request', { name: toolName })

    const sessionId = process.env.HUMANLAYER_SESSION_ID
    if (!sessionId) {
      logger.error('HUMANLAYER_SESSION_ID not set in environment')
      throw new McpError(ErrorCode.InternalError, 'HUMANLAYER_SESSION_ID not set')
    }

    if (
      toolName === 'hl_run_shell_command' ||
      toolName === 'hl_write_file' ||
      toolName === 'hl_replace'
    ) {
      const args = request.params.arguments || {}
      return handleWithApproval(daemonClient, sessionId, toolName, args)
    }

    throw new McpError(ErrorCode.InvalidRequest, `Unknown tool: ${toolName}`)
  })

  const transport = new StdioServerTransport()
  try {
    await server.connect(transport)
    logger.info('Gemini MCP server connected and ready')
  } catch (error) {
    logger.error('Failed to start Gemini MCP server', error)
    throw error
  }
}

/**
 * Generic approval gate: request approval, poll until resolved, then execute.
 */
async function handleWithApproval(
  daemonClient: DaemonClient,
  sessionId: string,
  toolName: string,
  args: Record<string, unknown>,
): Promise<{ content: Array<{ type: string; text: string }> }> {
  logger.info('Processing approval request', { sessionId, toolName })

  try {
    await daemonClient.connect()

    const createResponse = await daemonClient.createApproval(sessionId, toolName, args)
    const approvalId = createResponse.approval_id
    logger.info('Created approval', { approvalId })

    // Poll until resolved
    let approved = false
    let comment = ''

    while (true) {
      try {
        const approval = await daemonClient.getApproval(approvalId)
        logger.debug('Approval status', { status: approval.status })

        if (approval.status !== 'pending') {
          approved = approval.status === 'approved'
          comment = approval.comment || ''
          break
        }

        await new Promise(resolve => setTimeout(resolve, 1000))
      } catch (error) {
        logger.error('Failed to get approval status', { error, approvalId })
        throw new McpError(ErrorCode.InternalError, 'Failed to get approval status')
      }
    }

    if (!approved) {
      logger.info('Approval denied', { approvalId, comment })
      return {
        content: [
          {
            type: 'text',
            text: `Action denied: ${comment || 'Request denied by human reviewer'}`,
          },
        ],
      }
    }

    logger.info('Approval granted, executing', { approvalId, toolName })

    // Execute the approved action
    const result = executeApprovedAction(toolName, args)
    return {
      content: [{ type: 'text', text: result }],
    }
  } catch (error) {
    if (error instanceof McpError) throw error
    logger.error('Failed to process approval', error)
    throw new McpError(
      ErrorCode.InternalError,
      `Failed to process approval: ${error instanceof Error ? error.message : String(error)}`,
    )
  } finally {
    daemonClient.close()
  }
}

/**
 * Execute the action after approval has been granted.
 */
function executeApprovedAction(toolName: string, args: Record<string, unknown>): string {
  switch (toolName) {
    case 'hl_run_shell_command': {
      const command = args.command as string
      logger.info('Executing shell command', { command })
      try {
        const output = execSync(command, {
          encoding: 'utf8',
          stdio: ['pipe', 'pipe', 'pipe'],
          timeout: 300_000, // 5 minute timeout
        })
        return output || '(no output)'
      } catch (err) {
        const execErr = err as { stdout?: string; stderr?: string; message?: string }
        const combined = [execErr.stdout, execErr.stderr].filter(Boolean).join('\n')
        return combined || execErr.message || 'Command failed'
      }
    }

    case 'hl_write_file': {
      const path = args.path as string
      const content = args.content as string
      logger.info('Writing file', { path })
      fs.writeFileSync(path, content, 'utf8')
      return `File written: ${path}`
    }

    case 'hl_replace': {
      const path = args.path as string
      const oldString = args.old_string as string
      const newString = args.new_string as string
      logger.info('Replacing in file', { path })

      if (!fs.existsSync(path)) {
        throw new McpError(ErrorCode.InvalidRequest, `File not found: ${path}`)
      }

      const fileContent = fs.readFileSync(path, 'utf8')
      if (!fileContent.includes(oldString)) {
        // old_string not found — return an error without touching the file
        return `Error: old_string not found in ${path}`
      }

      const updated = fileContent.replace(oldString, newString)
      fs.writeFileSync(path, updated, 'utf8')
      return `Replaced in ${path}`
    }

    default:
      throw new McpError(ErrorCode.InvalidRequest, `Unknown tool: ${toolName}`)
  }
}
