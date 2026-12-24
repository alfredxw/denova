import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest'
import {
  applyProjectFileOperations, getGlobalAgentRunTraces, preserveAutosaveConflict, projectFileAssetURL,
  projectSkillTarget, readOptionalProjectFile, readProjectFile, resolveProjectFileTree, revealProjectFile,
  saveProjectFile, saveSkillDocument,
} from './api'
import { createProjectAgentChatClient } from '@/hooks/agent-chat-client'
import { apiRoute, installApiMock, jsonResponse } from '@/test/api-mock'

let apiMock: ReturnType<typeof installApiMock>

describe('api endpoints and project scope transport', () => {
  beforeEach(() => { apiMock = installApiMock(); window.localStorage.clear() })
  afterEach(() => vi.unstubAllGlobals())

  it('handles project-scoped Ask, recovery, pagination, commands, compaction removal, run traces, and skill saves', async () => {
    const reqs: Array<{ path: string; body?: unknown }> = []
    let pagePath = '', deleteCompactionPath = '', tracePath = ''
    apiMock.use(
      apiRoute.post('/api/projects/project-demo/agent-chat/session/asks/:askID/answer', async ({ request }) => {
        reqs.push({ path: new URL(request.url).pathname, body: await request.json() })
        return jsonResponse({ schema: 'ask.result.v1', id: 'ask/1', status: 'answered' })
      }),
      apiRoute.post('/api/projects/project-demo/agent-chat/session/asks/:askID/cancel', async ({ request }) => {
        reqs.push({ path: new URL(request.url).pathname, body: await request.json() })
        return jsonResponse({ schema: 'ask.result.v1', id: 'ask/1', status: 'cancelled' })
      }),
      apiRoute.get('/api/projects/project-demo/agent-chat/chat/active', () => jsonResponse({ active: false })),
      apiRoute.post('/api/projects/project-demo/agent-chat/chat/recovery', async ({ request }) => {
        reqs.push({ path: 'recovery', body: await request.json() })
        return jsonResponse({ task_id: 'recovery-task-1', status: 'running', stream_cursor: 0, cursor: 7, recovery_action: { kind: 'follow_up', command_id: 'c1', operation_id: 'op1' } }, { status: 202 })
      }),
      apiRoute.get('/api/projects/project-demo/agent-chat/session/messages', ({ request }) => {
        const u = new URL(request.url); pagePath = u.pathname + u.search
        return jsonResponse({ messages: [{ id: 'm1', role: 'user', parts: [{ type: 'text', text: 'older' }] }], page: { next_before: '25', has_more: true, total: 125 } })
      }),
      apiRoute.post('/api/projects/project-demo/agent-chat/command', async ({ request }) => jsonResponse({ result: `executed:${((await request.json()) as { command?: string }).command || ''}` })),
      apiRoute.delete('/api/projects/project-demo/agent-chat/chat/context-compaction/active', ({ request }) => {
        const u = new URL(request.url); deleteCompactionPath = u.pathname + u.search; return jsonResponse({ removed: true })
      }),
      apiRoute.get('/api/agent-runs', ({ request }) => {
        const u = new URL(request.url); tracePath = u.pathname + u.search; return jsonResponse({ runs: [], issues: [] })
      }),
      apiRoute.put('/api/projects/project-demo/skills/document', async ({ request }) => {
        reqs.push({ path: 'skill', body: await request.json() })
        return jsonResponse({ name: 'beat-plan', description: 'Beat', scope: 'workspace', path: 'p', editable: true, active: true, content: 'c', revision: 'r2' })
      }),
    )

    const client = createProjectAgentChatClient('project-demo', 'session-ui')
    await client.answerSessionAsk('session-a', 'ask/1', [{ question_id: 'q1', selected_option_ids: ['safe'] }])
    await client.cancelSessionAsk('session-a', 'ask/1')
    await expect(client.getActiveChatTask('session-ui')).resolves.toEqual({ active: false })
    const action = { kind: 'follow_up' as const, command_id: 'c1', operation_id: 'op1' }
    await expect(client.recoverChatAgentRuntime(action, 'session-ui')).resolves.toMatchObject({ task_id: 'recovery-task-1' })
    await expect(client.getMessagesPage('session-ui', { limit: 50, before: '75' })).resolves.toMatchObject({ nextBefore: '25', hasMore: true, total: 125 })
    await expect(client.executeCommand('status')).resolves.toBe('executed:status')
    await expect(client.removeContextCompaction?.()).resolves.toBe(true)
    await getGlobalAgentRunTraces(25, { projectId: 'project-a', runId: 'run-42' })
    await expect(saveSkillDocument(projectSkillTarget('project-demo'), 'user', 'draft-plan', 'content', { scope: 'workspace', name: 'beat-plan' }, 'r1')).resolves.toMatchObject({ scope: 'workspace', name: 'beat-plan' })

    expect(reqs).toEqual([
      { path: '/api/projects/project-demo/agent-chat/session/asks/ask%2F1/answer', body: { session_id: 'session-ui', answers: [{ question_id: 'q1', selected_option_ids: ['safe'] }] } },
      { path: '/api/projects/project-demo/agent-chat/session/asks/ask%2F1/cancel', body: { session_id: 'session-ui', reason: 'user_cancelled' } },
      { path: 'recovery', body: { session_id: 'session-ui', action } },
      { path: 'skill', body: { scope: 'user', name: 'draft-plan', content: 'content', target_scope: 'workspace', target_name: 'beat-plan', base_revision: 'r1' } },
    ])
    expect(pagePath).toBe('/api/projects/project-demo/agent-chat/session/messages?session_id=session-ui&limit=50&before=75')
    expect(deleteCompactionPath).toMatch(/^\/api\/projects\/project-demo\/agent-chat\/chat\/context-compaction\/active\?session_id=session-ui&command_id=/)
    expect(tracePath).toBe('/api/agent-runs?limit=25&project_id=project-a&run_id=run-42')
  })

  it('encodes project files, shares optional missing reads, preserves partial operations, and rejects scope mismatches', async () => {
    const reqs: Array<{ method: string; path: string; body?: unknown }> = []
    let optionalHits = 0
    apiMock.use(
      apiRoute.post('/api/projects/project%20one/files/resolve', async ({ request }) => {
        const u = new URL(request.url); reqs.push({ method: 'POST', path: u.pathname + u.search, body: await request.json() })
        return jsonResponse({ project_id: 'project one', results: [{ id: 'src', path: 'src', ok: true, directories: [{ path: 'src', revision: 'r1', entries: null, children_state: 'complete' }] }] })
      }),
      apiRoute.get('/api/projects/project%20one/files/file', ({ request }) => {
        const u = new URL(request.url)
        if (u.searchParams.get('optional') === 'true') { optionalHits += 1; return jsonResponse({ project_id: 'project one', path: 'opt.json', found: false }) }
        if (u.searchParams.get('path') === 'wrong.md') return jsonResponse({ project_id: 'other', path: 'wrong.md', content: 'x', revision: 'r1', kind: 'text', mime_type: 'text/markdown', size: 1, editable: true })
        reqs.push({ method: 'GET', path: u.pathname + u.search })
        return jsonResponse({ project_id: 'project one', path: 'src/main file.ts', content: 'before', revision: 'r1', kind: 'text', mime_type: 'text/typescript', size: 6, editable: true })
      }),
      apiRoute.put('/api/projects/project%20one/files/file', async ({ request }) => {
        reqs.push({ method: 'PUT', path: new URL(request.url).pathname, body: await request.json() })
        return jsonResponse({ project_id: 'project one', path: 'src/main file.ts', revision: 'r2', changed: true })
      }),
      apiRoute.post('/api/projects/p1/files/operations', async ({ request }) => {
        expect(await request.json()).toEqual({ operations: [{ id: '1', kind: 'create', path: 'a.txt', type: 'file' }, { id: '2', kind: 'delete', path: 'missing.txt' }] })
        return jsonResponse({ project_id: 'p1', results: [{ id: '1', kind: 'create', ok: true, path: 'a.txt' }, { id: '2', kind: 'delete', ok: false, path: 'missing.txt', code: 'not_found', error: 'Missing' }] })
      }),
      apiRoute.post('/api/projects/p1/files/reveal', async ({ request }) => {
        expect(await request.json()).toEqual({ path: 'chapters/one.md' })
        return jsonResponse({ project_id: 'p1', path: 'chapters/one.md' })
      }),
    )

    await expect(resolveProjectFileTree('project one', { targets: [{ id: 'src', path: 'src' }], include_ignored: true })).resolves.toMatchObject({ results: [{ directories: [{ entries: [] }] }] })
    const doc = await readProjectFile('project one', 'src/main file.ts')
    await saveProjectFile('project one', doc.path, 'after', doc.revision)
    expect(reqs).toEqual([
      { method: 'POST', path: '/api/projects/project%20one/files/resolve', body: { targets: [{ id: 'src', path: 'src' }], include_ignored: true } },
      { method: 'GET', path: '/api/projects/project%20one/files/file?path=src%2Fmain+file.ts' },
      { method: 'PUT', path: '/api/projects/project%20one/files/file', body: { path: 'src/main file.ts', content: 'after', base_revision: 'r1' } },
    ])
    expect(projectFileAssetURL('project one', 'art/cover image.png', 'sha256:1')).toBe('/api/projects/project%20one/files/asset?path=art%2Fcover+image.png&revision=sha256%3A1')
    await expect(Promise.all([readOptionalProjectFile('project one', 'opt.json'), readOptionalProjectFile('project one', 'opt.json')])).resolves.toEqual([null, null])
    expect(optionalHits).toBe(1)
    await expect(readProjectFile('project one', 'wrong.md')).rejects.toThrow('Project file response scope mismatch')
    await expect(applyProjectFileOperations('p1', [{ id: '1', kind: 'create', path: 'a.txt', type: 'file' }, { id: '2', kind: 'delete', path: 'missing.txt' }])).resolves.toHaveLength(2)
    await expect(revealProjectFile('p1', 'chapters/one.md')).resolves.toBeUndefined()
  })

  it('persists autosave conflicts to the server journal and falls back to browser storage when offline', async () => {
    const record = {
      resource: 'workspace_file', scope: '/books/demo', id: 'chapters/ch01.md',
      base: { revision: 'r1', value: 'base' }, local: { value: 'local' }, external: { revision: 'r2', value: 'external' },
      merged: { revision: 'r2', value: 'local' }, strategy: 'merge_non_overlap_prefer_local', conflict_paths: [[]],
    }
    apiMock.use(apiRoute.post('/api/autosave-conflicts', async ({ request }) => {
      expect(await request.json()).toEqual(record)
      return jsonResponse({ id: 'conflict-1', path: '/data/conflicts/conflict-1.json' })
    }))
    await expect(preserveAutosaveConflict(record)).resolves.toEqual({ id: 'conflict-1', path: '/data/conflicts/conflict-1.json', storage: 'server' })

    apiMock.use(apiRoute.post('/api/autosave-conflicts', () => new Response('offline', { status: 503 })))
    const saved = await preserveAutosaveConflict(record)
    expect(saved.storage).toBe('browser')
    expect(JSON.parse(window.localStorage.getItem(`nova:autosave-conflict:${saved.id}`) || '')).toMatchObject(record)
  })
})
