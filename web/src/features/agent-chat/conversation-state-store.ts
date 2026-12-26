import { useSyncExternalStore } from 'react'
import type { AgentChatConversationState } from './AgentChatConversationTab'

export interface ConversationMeta {
  sessionId: string
  isStreaming: boolean
}

const EMPTY_STATE: AgentChatConversationState = { sessionId: '', messages: [], isStreaming: false }
const EMPTY_META: ConversationMeta = { sessionId: '', isStreaming: false }

const states = new Map<string, AgentChatConversationState>()
const metas = new Map<string, ConversationMeta>()
const stateListeners = new Map<string, Set<() => void>>()
const metaListeners = new Map<string, Set<() => void>>()

function subscribeKey(map: Map<string, Set<() => void>>, key: string, listener: () => void) {
  if (!key) return () => {}
  let set = map.get(key)
  if (!set) {
    set = new Set()
    map.set(key, set)
  }
  set.add(listener)
  return () => {
    const current = map.get(key)
    if (!current) return
    current.delete(listener)
    if (current.size === 0) map.delete(key)
  }
}

function notifyKey(map: Map<string, Set<() => void>>, key: string) {
  const set = map.get(key)
  if (!set) return
  for (const listener of set) listener()
}

/**
 * Publishes live conversation state into a keyed external store so root layouts
 * do not re-render on every 80ms streaming flush. Meta subscribers are notified
 * only when sessionId or isStreaming actually changes.
 */
export function publishConversationState(key: string, next: AgentChatConversationState) {
  if (!key) return
  const prev = states.get(key)
  if (
    prev
    && prev.sessionId === next.sessionId
    && prev.messages === next.messages
    && prev.isStreaming === next.isStreaming
    && prev.onResolveAsk === next.onResolveAsk
  ) {
    return
  }
  states.set(key, next)
  notifyKey(stateListeners, key)

  const prevMeta = metas.get(key)
  if (!prevMeta || prevMeta.sessionId !== next.sessionId || prevMeta.isStreaming !== next.isStreaming) {
    metas.set(key, { sessionId: next.sessionId, isStreaming: next.isStreaming })
    notifyKey(metaListeners, key)
  }
}

export function clearConversationState(key: string) {
  if (!key) return
  const hadState = states.delete(key)
  const hadMeta = metas.delete(key)
  if (hadState) notifyKey(stateListeners, key)
  if (hadMeta) notifyKey(metaListeners, key)
}

export function readConversationState(key: string): AgentChatConversationState {
  return (key && states.get(key)) || EMPTY_STATE
}

export function subscribeConversationState(key: string, listener: () => void): () => void {
  return subscribeKey(stateListeners, key, listener)
}

export function subscribeConversationMeta(key: string, listener: () => void): () => void {
  return subscribeKey(metaListeners, key, listener)
}

export function useConversationState(key: string, enabled = true): AgentChatConversationState {
  const activeKey = enabled ? key : ''
  return useSyncExternalStore(
    (cb) => subscribeKey(stateListeners, activeKey, cb),
    () => (activeKey && states.get(activeKey)) || EMPTY_STATE,
    () => EMPTY_STATE,
  )
}

export function useConversationMeta(key: string): ConversationMeta {
  return useSyncExternalStore(
    (cb) => subscribeKey(metaListeners, key, cb),
    () => (key && metas.get(key)) || EMPTY_META,
    () => EMPTY_META,
  )
}
