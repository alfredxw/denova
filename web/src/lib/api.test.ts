import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest'
import { projectSkillTarget, saveSkillDocument } from './api'
import { createProjectAgentChatClient } from '@/hooks/agent-chat-client'
import { apiRoute, installApiMock, jsonResponse } from '@/test/api-mock'

let apiMock: ReturnType<typeof installApiMock>

describe('api', () => {
  beforeEach(() => {
    apiMock = installApiMock()
  })

  afterEach(() => vi.unstubAllGlobals())

  it('answers and cancels only the exact project session Ask identity', async () => {
    const requests: Array<{ path: string; body: unknown }> = []
    apiMock.use(
      apiRoute.post('/api/projects/project-demo/agent-chat/session/asks/:askID/answer', async ({ request }) => {
        requests.push({ path: new URL(request.url).pathname, body: await request.json() })
        return jsonResponse({ schema: 'ask.result.v1', id: 'ask/1', status: 'answered' })
      }),
      apiRoute.post('/api/projects/project-demo/agent-chat/session/asks/:askID/cancel', async ({ request }) => {
        requests.push({ path: new URL(request.url).pathname, body: await request.json() })
        return jsonResponse({ schema: 'ask.result.v1', id: 'ask/1', status: 'cancelled' })
      }),
    )

    const client = createProjectAgentChatClient('project-demo', 'session-a')
    await client.answerSessionAsk('session-a', 'ask/1', [{ question_id: 'q1', selected_option_ids: ['safe'] }])
    await client.cancelSessionAsk('session-a', 'ask/1')

    expect(requests).toEqual([
      { path: '/api/projects/project-demo/agent-chat/session/asks/ask%2F1/answer', body: { session_id: 'session-a', answers: [{ question_id: 'q1', selected_option_ids: ['safe'] }] } },
      { path: '/api/projects/project-demo/agent-chat/session/asks/ask%2F1/cancel', body: { session_id: 'session-a', reason: 'user_cancelled' } },
    ])
  })

  it('supports project-scoped recovery, message pagination, command execution, and compaction removal', async () => {
    let recoveryBody: unknown
    let pagePath = ''
    let deleteCompactionPath = ''
    apiMock.use(
      apiRoute.get('/api/projects/project-demo/agent-chat/chat/active', () => jsonResponse({ active: false })),
      apiRoute.post('/api/projects/project-demo/agent-chat/chat/recovery', async ({ request }) => {
        recoveryBody = await request.json()
        return jsonResponse({
          task_id: 'recovery-task-1',
          status: 'running',
          stream_cursor: 0,
          cursor: 7,
          recovery_action: {
            kind: 'follow_up',
            command_id: 'follow-command-1',
            operation_id: 'operation-1',
          },
        }, { status: 202 })
      }),
      apiRoute.get('/api/projects/project-demo/agent-chat/session/messages', ({ request }) => {
        const url = new URL(request.url)
        pagePath = url.pathname + url.search
        return jsonResponse({
          messages: [{ id: 'message-older', role: 'user', parts: [{ type: 'text', text: '更早消息' }] }],
          page: { next_before: '25', has_more: true, total: 125 },
        })
      }),
      apiRoute.post('/api/projects/project-demo/agent-chat/command', async ({ request }) => {
        const body = await request.json() as { command?: string }
        return jsonResponse({ result: `executed:${body.command || ''}` })
      }),
      apiRoute.delete('/api/projects/project-demo/agent-chat/chat/context-compaction/active', ({ request }) => {
        const url = new URL(request.url)
        deleteCompactionPath = url.pathname + url.search
        return jsonResponse({ removed: true })
      }),
    )

    const client = createProjectAgentChatClient('project-demo', 'session-ui')
    await expect(client.getActiveChatTask('session-ui')).resolves.toEqual({ active: false })

    const action = {
      kind: 'follow_up' as const,
      command_id: 'follow-command-1',
      operation_id: 'operation-1',
    }
    await expect(client.recoverChatAgentRuntime(action, 'session-ui')).resolves.toMatchObject({ task_id: 'recovery-task-1' })
    expect(recoveryBody).toEqual({ session_id: 'session-ui', action })

    await expect(client.getMessagesPage('session-ui', { limit: 50, before: '75' })).resolves.toEqual({
      messages: [{ id: 'message-older', role: 'user', parts: [{ type: 'text', text: '更早消息' }] }],
      nextBefore: '25',
      hasMore: true,
      total: 125,
    })
    expect(pagePath).toBe('/api/projects/project-demo/agent-chat/session/messages?session_id=session-ui&limit=50&before=75')

    await expect(client.executeCommand('status')).resolves.toBe('executed:status')
    await expect(client.removeContextCompaction?.()).resolves.toBe(true)
    expect(deleteCompactionPath).toMatch(/^\/api\/projects\/project-demo\/agent-chat\/chat\/context-compaction\/active\?session_id=session-ui&command_id=/)
  })

  it('保存 Skill 配置时可提交目标 scope、名称和基础 revision', async () => {
    let requestBody: unknown
    apiMock.use(
      apiRoute.put('/api/projects/project-demo/skills/document', async ({ request }) => {
        requestBody = await request.json()
        return jsonResponse({
          name: 'beat-plan',
          description: 'Beat planning',
          scope: 'workspace',
          path: '/books/demo/.nova/skills/beat-plan/SKILL.md',
          editable: true,
          active: true,
          content: '---\nname: beat-plan\ndescription: Beat planning\n---\n',
          revision: 'skill-r2',
        })
      }),
    )

    await expect(saveSkillDocument(projectSkillTarget('project-demo'), 'user', 'draft-plan', 'content', { scope: 'workspace', name: 'beat-plan' }, 'skill-r1')).resolves.toMatchObject({
      scope: 'workspace',
      name: 'beat-plan',
    })
    expect(requestBody).toEqual({
      scope: 'user',
      name: 'draft-plan',
      content: 'content',
      target_scope: 'workspace',
      target_name: 'beat-plan',
      base_revision: 'skill-r1',
    })
  })
})
