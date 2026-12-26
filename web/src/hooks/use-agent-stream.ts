import { useCallback, useEffect, useMemo, useRef, useState } from 'react'
import { applyTimelineBatch, TimelineStreamProjection } from '@/lib/agent-stream-projection'
import type { AgentSendOptions, AgentTimelineItem, AgentTimelineTransport, TimelineRetryInfo, TimelineStreamEvent } from '@/lib/agent-ui'
import { createRafUpdateBatcher } from '@/lib/streaming/raf-update-batcher'
import { randomUUID } from '@/lib/uuid'

type Status = 'ready' | 'submitted' | 'streaming' | 'error'
export type AgentStreamCompletion = 'terminal' | 'disconnected' | null
export type AgentTurnEvent = Extract<TimelineStreamEvent, { event: 'turn.event' }>['data']
type MessageUpdate = AgentTimelineItem[] | ((current: AgentTimelineItem[]) => AgentTimelineItem[])
interface Connection { controller: AbortController; projection: TimelineStreamProjection; reader?: ReadableStreamDefaultReader<TimelineStreamEvent> }

/** Owns the browser's display connection while product hooks own command admission & recovery. */
export function useAgentStream(options: {
  transport: AgentTimelineTransport; throttle: number
  onTurnEvent: (event: AgentTurnEvent) => void; onError: (error: Error) => void; onFinish: () => void
}) {
  const callbacks = useRef(options); callbacks.current = options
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
  const batcher = useMemo(() => createRafUpdateBatcher<AgentTimelineItem[]>(setMessages, { minIntervalMs: options.throttle }), [setMessages, options.throttle])

  const finalizeActive = useCallback((active: Connection) => {
    active.projection.finish()
    batcher.flush()
    setMessages((cur) => applyTimelineBatch(cur, active.projection.takeBatch()))
    setRetryInfo(null)
  }, [batcher, setMessages])

  const disconnect = useCallback(() => {
    const active = connection.current
    connection.current = null
    if (!active) return
    active.controller.abort()
    void active.reader?.cancel().catch(() => {})
    finalizeActive(active)
  }, [finalizeActive])

  const stop = useCallback(() => { disconnect(); setCompletion('disconnected'); setStatus('ready') }, [disconnect])

  const connect = useCallback(async (
    mode: 'submit' | 'resume',
    request: (active: Connection) => Promise<ReadableStream<TimelineStreamEvent> | null>,
  ): Promise<boolean> => {
    disconnect()
    const active: Connection = { controller: new AbortController(), projection: new TimelineStreamProjection() }
    connection.current = active
    const resetDisplay = (nextStatus: Status) => { setCompletion(null); setError(undefined); setRetryInfo(null); setStatus(nextStatus) }
    if (mode === 'submit') resetDisplay('submitted')
    try {
      const stream = await request(active)
      if (connection.current !== active) { await stream?.cancel(); return true }
      if (!stream) { setStatus('ready'); return true }
      active.reader = stream.getReader()
      if (mode === 'resume') resetDisplay('streaming')
      let nextCompletion: AgentStreamCompletion = 'disconnected'
      let drainScheduled = false
      const scheduleDrain = () => {
        if (drainScheduled) return
        drainScheduled = true
        batcher.enqueue((cur) => {
          drainScheduled = false
          const batch = active.projection.takeBatch()
          return batch.retractIDs.length || batch.updates.size || batch.patches.size
            ? applyTimelineBatch(cur, batch)
            : cur
        })
      }
      while (connection.current === active) {
        const { done, value } = await active.reader.read()
        if (done || connection.current !== active) break
        setStatus('streaming')
        const { terminal, turnEvent } = active.projection.consume(value)
        setRetryInfo(active.projection.retry)
        scheduleDrain()
        if (turnEvent) {
          callbacks.current.onTurnEvent(turnEvent)
          if (turnEvent.event === 'error' && turnEvent.data?.terminal === true) {
            const d = turnEvent.data
            const msg = (typeof d.message === 'string' && d.message.trim()) || (typeof d.error === 'string' && d.error.trim()) || 'Agent request failed'
            throw new Error(msg)
          }
        }
        if (terminal) nextCompletion = 'terminal'
      }
      if (connection.current === active) { setCompletion(nextCompletion); setStatus('ready') }
      return true
    } catch (cause) {
      if (connection.current !== active || active.controller.signal.aborted) return true
      const failure = cause instanceof Error ? cause : new Error(String(cause))
      console.warn('[use-agent-stream.ts] Agent display stream failed', failure)
      setError(failure); setStatus('error')
      callbacks.current.onError(failure)
      return false
    } finally {
      if (connection.current === active) {
        finalizeActive(active)
        connection.current = null
        if (mode === 'submit' || active.reader) callbacks.current.onFinish()
      }
      void active.reader?.cancel().catch(() => {})
    }
  }, [batcher, disconnect, finalizeActive])

  const sendMessage = useCallback((message: Omit<AgentTimelineItem, 'id'> & { id?: string }, request: Omit<AgentSendOptions, 'messages' | 'abortSignal'> = {}) => {
    const user: AgentTimelineItem = { ...message, id: message.id || randomUUID() }
    setMessages((cur) => [...cur, user])
    return connect('submit', (active) => options.transport.sendMessages({ ...request, messages: [user], abortSignal: active.controller.signal }))
  }, [connect, options.transport, setMessages])

  const resumeStream = useCallback(() => connect('resume', (active) => options.transport.reconnectToStream({}, active.controller.signal)), [connect, options.transport])

  useEffect(() => () => {
    const active = connection.current
    connection.current = null
    active?.controller.abort()
    void active?.reader?.cancel().catch(() => {})
    batcher.discard()
  }, [batcher, options.transport])

  return { messages, setMessages, sendMessage, resumeStream, stop, status, error, completion, retryInfo }
}
