import { randomUUID } from '@/lib/uuid'
import { useCallback, useEffect, useMemo, useRef, useState } from 'react'
import type {
  AgentSendOptions,
  AgentTimelineItem,
  AgentTimelineTransport,
  TimelineRetryInfo,
  TimelineStreamEvent,
} from '@/lib/agent-ui'
import { applyTimelineBatch, TimelineStreamProjection } from '@/lib/agent-stream-projection'
import { createRafUpdateBatcher } from '@/lib/streaming/raf-update-batcher'

type Status = 'ready' | 'submitted' | 'streaming' | 'error'
/** Only a protocol terminal event certifies that the display reached its end. */
export type AgentStreamCompletion = 'terminal' | 'disconnected' | null
type MessageUpdate = AgentTimelineItem[] | ((current: AgentTimelineItem[]) => AgentTimelineItem[])
export type AgentTurnEvent = Extract<TimelineStreamEvent, { event: 'turn.event' }>['data']

interface StreamOptions {
  transport: AgentTimelineTransport
  throttle: number
  onTurnEvent: (event: AgentTurnEvent) => void
  onError: (error: Error) => void
  onFinish: () => void
}

interface Connection {
  controller: AbortController
  projection: TimelineStreamProjection
  reader?: ReadableStreamDefaultReader<TimelineStreamEvent>
}

/** Owns only the browser's display connection. Command admission, cancellation
 * of execution and durable recovery remain in the existing product hooks. */
export function useAgentStream(options: StreamOptions) {
  const callbacks = useRef(options)
  callbacks.current = options
  const [messages, publishMessages] = useState<AgentTimelineItem[]>([])
  const currentMessages = useRef(messages)
  const [status, setStatus] = useState<Status>('ready')
  const [completion, setCompletion] = useState<AgentStreamCompletion>(null)
  const [error, setError] = useState<Error>()
  const [retryInfo, setRetryInfo] = useState<TimelineRetryInfo | null>(null)
  const connection = useRef<Connection | null>(null)

  const setMessages = useCallback((update: MessageUpdate) => {
    const next = typeof update === 'function' ? update(currentMessages.current) : update
    currentMessages.current = next
    publishMessages(next)
  }, [])

  const batcher = useMemo(() => createRafUpdateBatcher<AgentTimelineItem[]>(setMessages, {
    minIntervalMs: options.throttle,
  }), [setMessages, options.throttle])

  const disconnect = useCallback(() => {
    const active = connection.current
    connection.current = null
    if (active) {
      active.controller.abort()
      void active.reader?.cancel().catch(() => {})
      active.projection.finish()
      batcher.flush()
      setMessages(current => applyTimelineBatch(current, active.projection.takeBatch()))
      setRetryInfo(null)
    }
  }, [batcher, setMessages])

  const stop = useCallback(() => {
    disconnect()
    setCompletion('disconnected')
    setStatus('ready')
  }, [disconnect])

  const connect = useCallback(async (
    mode: 'submit' | 'resume',
    request: (active: Connection) => Promise<ReadableStream<TimelineStreamEvent> | null>,
  ): Promise<boolean> => {
    disconnect()
    const active: Connection = { controller: new AbortController(), projection: new TimelineStreamProjection() }
    connection.current = active
    // A reconnect belongs to an accepted task. Preserve its display status
    // until attachment resolves so recovery cannot mistake it for a new POST.
    if (mode === 'submit') {
      setCompletion(null)
      setError(undefined)
      setRetryInfo(null)
      setStatus('submitted')
    }
    try {
      const stream = await request(active)
      if (connection.current !== active) {
        await stream?.cancel()
        return true
      }
      if (!stream) { setStatus('ready'); return true }
      active.reader = stream.getReader()
      if (mode === 'resume') {
        setCompletion(null)
        setError(undefined)
        setRetryInfo(null)
        setStatus('streaming')
      }
      let nextCompletion: AgentStreamCompletion = 'disconnected'
      while (connection.current === active) {
        const { done, value } = await active.reader.read()
        if (done || connection.current !== active) break
        setStatus('streaming')
        const { terminal, turnEvent } = active.projection.consume(value)
        setRetryInfo(active.projection.retry)
        const batch = active.projection.takeBatch()
        if (batch.retractIDs.length || batch.updates.size || batch.patches.size) {
          batcher.enqueue(current => applyTimelineBatch(current, batch))
        }
        if (turnEvent) {
          callbacks.current.onTurnEvent(turnEvent)
          if (turnEvent.event === 'error' && turnEvent.data?.terminal === true) {
            const msg = typeof turnEvent.data?.message === 'string' && turnEvent.data.message.trim()
              ? turnEvent.data.message
              : typeof turnEvent.data?.error === 'string' && turnEvent.data.error.trim()
                ? turnEvent.data.error
                : 'Agent request failed'
            throw new Error(msg)
          }
        }
        if (terminal) {
          nextCompletion = 'terminal'
        }
      }
      if (connection.current === active) {
        setCompletion(nextCompletion)
        setStatus('ready')
      }
      return true
    } catch (cause) {
      if (connection.current !== active || active.controller.signal.aborted) return true
      const failure = cause instanceof Error ? cause : new Error(String(cause))
      console.warn('[use-agent-stream.ts] Agent display stream failed', failure)
      setError(failure)
      setStatus('error')
      callbacks.current.onError(failure)
      return false
    } finally {
      if (connection.current === active) {
        active.projection.finish()
        batcher.flush()
        setMessages(current => applyTimelineBatch(current, active.projection.takeBatch()))
        setRetryInfo(null)
        connection.current = null
        // Failed attachments have no response to finish. Their owner refreshes
        // the active projection instead of firing completion side effects.
        if (mode === 'submit' || active.reader) callbacks.current.onFinish()
      }
      void active.reader?.cancel().catch(() => {})
    }
  }, [batcher, disconnect, setMessages])

  const sendMessage = useCallback((
    message: Omit<AgentTimelineItem, 'id'> & { id?: string },
    request: Omit<AgentSendOptions, 'messages' | 'abortSignal'> = {},
  ) => {
    const user: AgentTimelineItem = { ...message, id: message.id || randomUUID() }
    setMessages(current => [...current, user])
    return connect('submit', active => options.transport.sendMessages({
      ...request,
      messages: [user],
      abortSignal: active.controller.signal,
    }))
  }, [connect, options.transport, setMessages])

  const resumeStream = useCallback(
    () => connect('resume', active => options.transport.reconnectToStream({}, active.controller.signal)),
    [connect, options.transport],
  )

  useEffect(() => () => {
    const active = connection.current
    connection.current = null
    active?.controller.abort()
    void active?.reader?.cancel().catch(() => {})
    batcher.discard()
  }, [batcher, options.transport])

  return { messages, setMessages, sendMessage, resumeStream, stop, status, error, completion, retryInfo }
}
