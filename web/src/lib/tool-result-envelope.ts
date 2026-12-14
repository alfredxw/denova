export type ToolResultSeverity = 'success' | 'warning' | 'error'
export type ToolResultContinuation = { kind: 'offset'; value: string; byteOffset?: string } | { kind: 'cursor'; value: string }

export interface ToolResultEnvelope {
  schema: string; status: string; severity: ToolResultSeverity; truncated: boolean
  exitCode?: number; continuation?: ToolResultContinuation; recovery?: string; retryStrategy?: string
}

const MAX_ENVELOPE_CHARS = 64 * 1024
const SUPPORTED_SCHEMAS = new Set(['process.result.v1', 'resource.read.v1', 'workspace.search.v1', 'web_fetch.v1', 'web_search.v1', 'browser.result.v1'])

const asRecord = (v: unknown): Record<string, unknown> => (v && typeof v === 'object' && !Array.isArray(v) ? (v as Record<string, unknown>) : {})
const asString = (v: unknown) => (typeof v === 'string' ? v : '')
const asNumber = (v: unknown) => (typeof v === 'number' && Number.isFinite(v) ? v : undefined)

function parseRecord(value: string): Record<string, unknown> | null {
  try {
    const parsed = JSON.parse(value)
    return parsed && typeof parsed === 'object' && !Array.isArray(parsed) ? (parsed as Record<string, unknown>) : null
  } catch { return null }
}

/** Decodes the bounded metadata envelope placed in a tool JSON result or its first line. */
export function decodeToolResultEnvelope(result: string): ToolResultEnvelope | null {
  const body = result.trimStart()
  if (!body) return null
  const firstLine = body.includes('\n') ? body.slice(0, body.indexOf('\n')) : body
  const metadata = (body.length <= MAX_ENVELOPE_CHARS ? parseRecord(body) : null)
    ?? (firstLine && firstLine.length <= MAX_ENVELOPE_CHARS ? parseRecord(firstLine) : null)
  if (!metadata) return null
  const schema = asString(metadata.schema)
  if (!SUPPORTED_SCHEMAS.has(schema)) return null

  const status = asString(metadata.status) || 'success'
  const limits = asRecord(metadata.limits)
  const truncated = metadata.output_truncated === true || limits.truncated === true
  const nextOffset = asNumber(limits.next_offset)
  const nextByteOffset = asNumber(limits.next_byte_offset)
  const nextCursor = asString(limits.next_cursor)
  const continuation: ToolResultContinuation | undefined = nextOffset !== undefined
    ? { kind: 'offset', value: String(nextOffset), ...(nextByteOffset !== undefined ? { byteOffset: String(nextByteOffset) } : {}) }
    : nextCursor ? { kind: 'cursor', value: nextCursor } : undefined

  return {
    schema, status, truncated, continuation,
    severity: resultSeverity(schema, status, truncated, continuation !== undefined),
    exitCode: asNumber(metadata.exit_code),
    recovery: asString(asRecord(metadata.recovery).suggestion) || asString(metadata.suggested_action) || undefined,
    retryStrategy: asString(metadata.retry_strategy) || undefined,
  }
}

function resultSeverity(schema: string, status: string, truncated: boolean, hasContinuation: boolean): ToolResultSeverity {
  if (schema === 'web_fetch.v1' || schema === 'web_search.v1') return status === 'success' && !truncated ? 'success' : 'warning'
  if (schema === 'process.result.v1') {
    if (status === 'failed') return 'warning'
    if (status === 'timed_out' || status === 'cancelled') return 'error'
    return truncated ? 'warning' : 'success'
  }
  if (schema === 'browser.result.v1') return status === 'completed' || status === 'success' ? 'success' : 'error'
  if (status === 'failed' || status === 'error' || status === 'cancelled' || status === 'timed_out') return 'error'
  if (status === 'partial' && (schema === 'resource.read.v1' || (schema === 'workspace.search.v1' && hasContinuation))) return 'success'
  return status === 'partial' || truncated ? 'warning' : 'success'
}
