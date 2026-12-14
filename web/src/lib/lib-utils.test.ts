import { afterEach, describe, expect, it, vi } from 'vitest'
import type { TFunction } from 'i18next'
import { APIError } from '@/lib/api-client'
import { agentCommandErrorCode, agentCommandErrorMessage, rememberAgentCommandID } from './agent-command'
import {
  localizeAgentRuntimeError, localizeAgentRuntimeReason, MODEL_CONTEXT_WINDOW_EXCEEDED_CODE,
  MODEL_IMAGE_INPUT_REJECTED_CODE, MODEL_OUTPUT_FILTERED_CODE, MODEL_OUTPUT_INCOMPLETE_CODE,
  MODEL_OUTPUT_TRUNCATED_CODE, MODEL_REQUEST_TOO_LARGE_CODE,
} from './agent-runtime-error'
import { chatAttachmentImageURL } from './chat-attachments'
import { diagnosticText, errorMessage } from './error-diagnostics'
import { parsePartialJson } from './partial-json'
import { isRevisionConflict, saveWithRevisionRecovery } from './revision-conflict'
import { rebaseJSONValue, rebaseJSONValueWithConflicts, rebaseText, rebaseTextWithConflicts } from './three-way-rebase'
import { decodeToolResultEnvelope } from './tool-result-envelope'
import { randomUUID } from './uuid'

afterEach(() => vi.unstubAllGlobals())

describe('three-way rebase & revision conflict recovery', () => {
  it('merges non-overlapping text/JSON edits and reports overlapping conflicts preferring local', () => {
    expect(rebaseText('# S\n\ndesc: old\n\nBody old.\n', '# S\n\ndesc: local\n\nBody old.\n', '# S\n\ndesc: old\n\nBody ext.\n'))
      .toBe('# S\n\ndesc: local\n\nBody ext.\n')
    const txt = rebaseTextWithConflicts('# D\n\nShared.\n', '# D\n\nLocal.\n', '# D\n\nAgent.\n')
    expect(txt.value).toBe('# D\n\nLocal.\n')
    expect(txt.conflicts).toEqual([{ path: [], baseline: 'Shared.\n', local: 'Local.\n', external: 'Agent.\n' }])

    expect(rebaseJSONValue(
      { theme: 'dark', agents: { ide: { profile: 'old' }, image: { profile: 'img-old' } } },
      { theme: 'dark', agents: { ide: { profile: 'local' }, image: { profile: 'img-old' } } },
      { theme: 'light', agents: { ide: { profile: 'old' }, image: { profile: 'img-ext' } } },
    )).toEqual({ theme: 'light', agents: { ide: { profile: 'local' }, image: { profile: 'img-ext' } } })

    const overlap = rebaseJSONValueWithConflicts({ a: { p: 'base' } }, { a: { p: 'local' } }, { a: { p: 'agent' } })
    expect(overlap.value).toEqual({ a: { p: 'local' } })
    expect(overlap.conflicts).toEqual([{ path: ['a', 'p'], baseline: 'base', local: 'local', external: 'agent' }])

    const del = rebaseJSONValueWithConflicts({ model: 'base', keep: true } as Record<string, unknown>, { keep: true }, { model: 'ext', keep: true })
    expect(del.value).toEqual({ keep: true })
    expect(del.conflicts).toEqual([{ path: ['model'], baseline: 'base', local: undefined, external: 'ext' }])
  })

  it('detects revision conflicts and retries async rebases without reinterpreting ordinary errors', async () => {
    expect(isRevisionConflict(new APIError('changed', { status: 409, code: 'workspace_changed' }))).toBe(false)
    expect(isRevisionConflict(new APIError('changed', { status: 409, code: 'revision_conflict' }))).toBe(true)

    const save = vi.fn<(draft: string, rev?: string) => Promise<string>>()
      .mockRejectedValueOnce(new APIError('c1', { status: 409 }))
      .mockRejectedValueOnce(new APIError('c2', { status: 412 }))
      .mockResolvedValueOnce('saved')
    const loadLatest = vi.fn().mockResolvedValueOnce({ value: 'e1', revision: 'r2' }).mockResolvedValueOnce({ value: 'e2', revision: 'r3' })
    const rebase = vi.fn(async (b: string, d: string, l: string) => `${d}[${b}->${l}]`)
    await expect(saveWithRevisionRecovery({ baseline: 'init', draft: 'loc', revision: 'r1', save, loadLatest, rebase })).resolves.toBe('saved')
    expect(save).toHaveBeenNthCalledWith(3, 'loc[init->e1][e1->e2]', 'r3')

    const err = new Error('offline'), load2 = vi.fn()
    await expect(saveWithRevisionRecovery({ baseline: 'i', draft: 'l', revision: 'r1', save: vi.fn().mockRejectedValue(err), loadLatest: load2, rebase })).rejects.toBe(err)
    expect(load2).not.toHaveBeenCalled()
  })
})

describe('agent commands, runtime errors, and diagnostics', () => {
  const t = ((k: string) => k) as unknown as TFunction

  it('bounds command retry IDs and localizes runtime error codes with log IDs', () => {
    const map = new Map<string, string>()
    const create = vi.fn().mockReturnValueOnce('c1').mockReturnValueOnce('c2').mockReturnValueOnce('c3')
    expect([rememberAgentCommandID(map, 'r1', create, 2), rememberAgentCommandID(map, 'r1', create, 2), rememberAgentCommandID(map, 'r2', create, 2), rememberAgentCommandID(map, 'r3', create, 2)]).toEqual(['c1', 'c1', 'c2', 'c3'])
    expect([...map.entries()]).toEqual([['r2', 'c2'], ['r3', 'c3']])

    expect(agentCommandErrorCode({ code: 'agent_runtime.operation_paused' })).toBe('agent_runtime.operation_paused')
    expect(agentCommandErrorCode(null)).toBe('')
    const capErr = new APIError('unsupported', { status: 400, code: 'agent_runtime.capability_unsupported', requestID: 'rid-1' })
    expect(agentCommandErrorMessage(capErr, t)).toContain('agentRuntime.capabilityUnsupported')
    expect(agentCommandErrorMessage(capErr, t)).toContain('rid-1')
    expect(agentCommandErrorMessage({ code: 'agent_runtime.command_conflict' }, t)).toContain('chat.runtime.invalidCommand')
    expect(agentCommandErrorMessage({ code: 'agent_runtime.operation_paused' }, t)).toContain('chat.runtime.pausedTurn')
    expect(agentCommandErrorMessage({ code: 'agent_runtime.busy' }, t)).toContain('chat.runtime.busy')
  })

  it('localizes runtime reasons/model codes and redacts secrets/paths in diagnostics', () => {
    const mismatch = 'agent Definition does not match the active transcript: behavior_key changed'
    expect(localizeAgentRuntimeError({ message: mismatch }, 'fb', t)).toBe('chat.runtime.configurationChanged')
    expect(localizeAgentRuntimeReason(mismatch, 'fb', t)).toBe('chat.runtime.configurationChanged')
    expect(localizeAgentRuntimeError({ error_key: 'agentRuntime.interrupted', message: 'internal' }, 'fb', t)).toBe('agentRuntime.interrupted')
    for (const [code, key] of [
      [MODEL_IMAGE_INPUT_REJECTED_CODE, 'common.modelImageInputRejected'],
      [MODEL_REQUEST_TOO_LARGE_CODE, 'common.modelRequestTooLarge'],
      [MODEL_OUTPUT_TRUNCATED_CODE, 'common.modelOutputTruncated'],
      [MODEL_CONTEXT_WINDOW_EXCEEDED_CODE, 'common.modelContextWindowExceeded'],
      [MODEL_OUTPUT_FILTERED_CODE, 'common.modelOutputFiltered'],
      [MODEL_OUTPUT_INCOMPLETE_CODE, 'common.modelOutputIncomplete'],
    ]) {
      expect(localizeAgentRuntimeError({ code, message: 'internal' }, 'fb', t)).toContain(key)
      expect(localizeAgentRuntimeReason(code, 'fb', t)).toBe(key)
    }
    const providerCause = 'Grok session/prompt: Grok ACP error -32000: model overloaded'
    expect(localizeAgentRuntimeError({ error_key: 'agentRuntime.operationFailed', details: { detail: providerCause } }, 'fb', t)).toContain(providerCause)
    expect(diagnosticText('prompt: private chapter')).toBe('prompt: [redacted]')

    const msg = errorMessage({ error: 'Approval failed', code: 'c1', request_id: 'r1', run_id: 'run1', details: { detail: 'open C:\\Users\\alice\\draft.md: denied; api_key=secret', operation: 'op1', backend_version: '0.5.0', platform: 'win' }, payload: { doc: 'private' } })
    for (const kept of ['Approval failed', 'denied', 'op1', 'c1', 'r1', 'run1', '0.5.0', 'win']) expect(msg).toContain(kept)
    for (const secret of ['alice', 'secret', 'private']) expect(msg).not.toContain(secret)
    expect(diagnosticText('Authorization: Bearer tok')).not.toContain('tok')
  })
})

describe('partial JSON, tool result envelopes, attachments, and UUIDs', () => {
  it('repairs partial streamed JSON and ignores non-JSON', () => {
    expect(parsePartialJson('{"path":"a.md","line":12}')).toEqual({ path: 'a.md', line: 12 })
    expect(parsePartialJson('{"path":"chapters/ch01')).toEqual({ path: 'chapters/ch01' })
    expect(parsePartialJson('{"items":["a","b')).toEqual({ items: ['a', 'b'] })
    expect(parsePartialJson('{"content":"line1\\')).toEqual({ content: 'line1' })
    expect(parsePartialJson('{"content":"text\\u4e')).toEqual({ content: 'text' })
    expect(parsePartialJson('{"path":"a.md","content":')).toEqual({ path: 'a.md' })
    expect(parsePartialJson('{"ok":tr')).toEqual({ ok: true })
    expect(parsePartialJson('{"ok":fal')).toEqual({ ok: false })
    expect(parsePartialJson('{"v":nu')).toEqual({ v: null })
    expect(parsePartialJson('{"n":12.')).toEqual({ n: 12 })
    expect(parsePartialJson('{"n":1e')).toEqual({})
    expect(parsePartialJson('not json')).toBeUndefined()
  })

  it('decodes tool result envelopes with severity and continuation offsets', () => {
    expect(decodeToolResultEnvelope(JSON.stringify({ schema: 'resource.read.v1', status: 'partial', limits: { truncated: true, next_offset: 1, next_byte_offset: 65536 } })))
      .toMatchObject({ severity: 'success', truncated: true, continuation: { kind: 'offset', value: '1', byteOffset: '65536' } })
    expect(decodeToolResultEnvelope(JSON.stringify({ schema: 'workspace.search.v1', status: 'partial', limits: { truncated: true } }))?.severity).toBe('warning')
  })

  it('encodes chat attachment URLs and generates v4 UUIDs over secure and HTTP contexts', () => {
    expect(chatAttachmentImageURL('project one', { kind: 'session', id: 'session/one' }, 'att_1')).toBe('/api/projects/project%20one/attachments/att_1?scope=session&scope_id=session%2Fone')
    const native = vi.fn(() => 'b3afae52-9047-49de-8d27-b5b968d91538')
    vi.stubGlobal('crypto', { randomUUID: native })
    expect(randomUUID()).toBe('b3afae52-9047-49de-8d27-b5b968d91538')
    for (const [byte, expected] of [[0x00, '00000000-0000-4000-8000-000000000000'], [0xff, 'ffffffff-ffff-4fff-bfff-ffffffffffff']] as const) {
      vi.stubGlobal('crypto', { getRandomValues: (bytes: Uint8Array) => bytes.fill(byte) })
      expect(randomUUID()).toBe(expected)
    }
  })
})
