import { describe, expect, it, vi } from 'vitest'

import type { SSEEvent } from '@/lib/api-client/types'
import {
  ProjectEventStreamHTTPError,
  SharedProjectEventHub,
  type ProjectEventStreamFactory,
} from './shared-worker-hub'
import type {
  WorkspaceEventClientMessage,
  WorkspaceEventPort,
  WorkspaceEventWorkerMessage,
} from './protocol'

describe('SharedProjectEventHub', () => {
  it('stops retrying a missing Project and allows an explicit subscription to recover', async () => {
    vi.useFakeTimers()
    const warning = vi.spyOn(console, 'warn').mockImplementation(() => {})
    const events = controlledStream<SSEEvent>()
    const openStream = vi.fn<ProjectEventStreamFactory>()
      .mockRejectedValueOnce(new ProjectEventStreamHTTPError(404, false))
      .mockResolvedValue(events.stream)
    const hub = new SharedProjectEventHub({ openStream })
    const port = new FakePort()
    hub.connect(port)
    try {
      port.receive({ type: 'subscribe', projectId: 'project-missing' })
      await vi.advanceTimersByTimeAsync(30_000)
      expect(openStream).toHaveBeenCalledTimes(1)

      port.receive({ type: 'subscribe', projectId: 'project-missing' })
      await flushMicrotasks()
      expect(openStream).toHaveBeenCalledTimes(2)
      events.enqueue(workspaceChangeSSE('project-missing', '/books/restored', 'notes.md'))
      await eventually(() => expect(workspaceChanges(port)).toHaveLength(1))
    } finally {
      port.receive({ type: 'unsubscribe' })
      warning.mockRestore()
      vi.useRealTimers()
    }
  })

  it('shares one stream across ports and closes it only after the last subscriber leaves', async () => {
    const events = controlledStream<SSEEvent>()
    const openStream = vi.fn<ProjectEventStreamFactory>(async () => events.stream)
    const hub = new SharedProjectEventHub({ openStream })
    const first = new FakePort()
    const second = new FakePort()

    hub.connect(first)
    first.receive({ type: 'subscribe', projectId: 'project-demo' })
    await eventually(() => expect(openStream).toHaveBeenCalledTimes(1))

    hub.connect(second)
    second.receive({ type: 'subscribe', projectId: 'project-demo' })
    await flushMicrotasks()
    expect(openStream).toHaveBeenCalledTimes(1)

    events.enqueue(workspaceChangeSSE('project-demo', '/books/demo', 'chapters/ch01.md'))
    await eventually(() => {
      expect(workspaceChanges(first)).toContainEqual(expect.objectContaining({
        changes: [{ path: 'chapters/ch01.md', type: 'updated' }],
      }))
      expect(workspaceChanges(second)).toContainEqual(expect.objectContaining({
        changes: [{ path: 'chapters/ch01.md', type: 'updated' }],
      }))
    })

    first.receive({ type: 'unsubscribe' })
    expect(events.cancel).not.toHaveBeenCalled()
    second.receive({ type: 'unsubscribe' })
    await eventually(() => expect(events.cancel).toHaveBeenCalledTimes(1))
  })

  it('opens independent streams for different Projects and resyncs a late same-Project subscriber', async () => {
    const demoEvents = controlledStream<SSEEvent>()
    const otherEvents = controlledStream<SSEEvent>()
    const openStream = vi.fn<ProjectEventStreamFactory>(async ({ projectId }) => (
      projectId === 'project-demo' ? demoEvents.stream : otherEvents.stream
    ))
    const hub = new SharedProjectEventHub({ openStream })
    const first = new FakePort()
    const second = new FakePort()
    const late = new FakePort()

    hub.connect(first)
    first.receive({ type: 'subscribe', projectId: 'project-demo' })
    demoEvents.enqueue(workspaceChangeSSE('project-demo', '/books/demo', 'chapters/ch01.md'))
    await eventually(() => expect(workspaceChanges(first)).toHaveLength(1))

    hub.connect(second)
    second.receive({ type: 'subscribe', projectId: 'project-other' })
    await eventually(() => expect(openStream).toHaveBeenCalledTimes(2))
    otherEvents.enqueue(workspaceChangeSSE('project-other', '/books/other', 'notes.md'))
    await eventually(() => expect(workspaceChanges(second)).toHaveLength(1))

    hub.connect(late)
    late.receive({ type: 'subscribe', projectId: 'project-demo' })
    await eventually(() => expect(workspaceChanges(late)).toEqual([{
      project_id: 'project-demo',
      source: 'shared-worker',
      resync: true,
      changes: [],
    }]))

    demoEvents.enqueue(workspaceChangeSSE('project-demo', '/books/demo', 'chapters/ch02.md'))
    await eventually(() => expect(workspaceChanges(first)).toHaveLength(2))
    expect(workspaceChanges(second)).toHaveLength(1)
    expect(workspaceChanges(late)).toHaveLength(2)

    first.receive({ type: 'unsubscribe' })
    second.receive({ type: 'unsubscribe' })
    late.receive({ type: 'unsubscribe' })
  })

  it('pauses on a cookie challenge and reconnects after an authenticated page subscribes', async () => {
    const events = controlledStream<SSEEvent>()
    const openStream = vi.fn<ProjectEventStreamFactory>()
      .mockRejectedValueOnce(new ProjectEventStreamHTTPError(401, true))
      .mockResolvedValueOnce(events.stream)
    const hub = new SharedProjectEventHub({ openStream })
    const port = new FakePort()

    hub.connect(port)
    port.receive({ type: 'subscribe', projectId: 'project-demo' })
    await eventually(() => expect(port.sent).toContainEqual({ type: 'remote-access-required' }))
    expect(openStream).toHaveBeenCalledTimes(1)

    port.receive({ type: 'subscribe', projectId: 'project-demo' })
    await eventually(() => expect(openStream).toHaveBeenCalledTimes(2))
    expect(openStream.mock.calls[1]?.[0].projectId).toBe('project-demo')

    port.receive({ type: 'unsubscribe' })
  })

  it('forwards wake signals to tighten the active stream watchdog', async () => {
    const events = controlledStream<SSEEvent>()
    const triggerWake = vi.fn()
    const openStream = vi.fn<ProjectEventStreamFactory>(async ({ onWakeReady }) => {
      onWakeReady?.(triggerWake)
      return events.stream
    })
    const hub = new SharedProjectEventHub({ openStream })
    const port = new FakePort()

    hub.connect(port)
    port.receive({ type: 'subscribe', projectId: 'project-demo' })
    await eventually(() => expect(openStream).toHaveBeenCalledTimes(1))

    port.receive({ type: 'wake' })
    expect(triggerWake).toHaveBeenCalledTimes(1)

    port.receive({ type: 'unsubscribe' })
  })
})

class FakePort implements WorkspaceEventPort {
  onmessage: ((event: MessageEvent<WorkspaceEventClientMessage>) => void) | null = null
  onmessageerror: (() => void) | null = null
  sent: WorkspaceEventWorkerMessage[] = []

  postMessage(message: WorkspaceEventWorkerMessage) {
    this.sent.push(message)
  }

  start() {}

  close() {}

  receive(message: WorkspaceEventClientMessage) {
    this.onmessage?.({ data: message } as MessageEvent<WorkspaceEventClientMessage>)
  }
}

function workspaceChanges(port: FakePort) {
  return port.sent.flatMap(message => message.type === 'workspace-change' ? [message.event] : [])
}

function workspaceChangeSSE(projectId: string, workspace: string, path: string): SSEEvent {
  return {
    event: 'workspace-change',
    data: JSON.stringify({
      project_id: projectId,
      workspace,
      source: 'watcher',
      changes: [{ path, type: 'updated' }],
      paths: [path],
    }),
  }
}

function controlledStream<T>() {
  let controller!: ReadableStreamDefaultController<T>
  const cancel = vi.fn()
  const stream = new ReadableStream<T>({
    start(nextController) {
      controller = nextController
    },
    cancel,
  })
  return {
    stream,
    cancel,
    enqueue(value: T) {
      controller.enqueue(value)
    },
  }
}

async function eventually(assertion: () => void) {
  for (let attempt = 0; attempt < 20; attempt += 1) {
    try {
      assertion()
      return
    } catch (error) {
      if (attempt === 19) throw error
      await flushMicrotasks()
    }
  }
}

async function flushMicrotasks() {
  await Promise.resolve()
  await Promise.resolve()
}
