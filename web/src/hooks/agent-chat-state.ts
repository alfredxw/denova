import { agentViewContent, buildAgentMessageViews, isPlanProtocolToolName, type AgentMessageView, type AgentPartRef } from '@/lib/agent-message-view'
import type { AgentTimelineItem, AgentUIMessage } from '@/lib/agent-ui'
import { createAgentDataMessage, type AgentDataPartKind } from '@/lib/agent-ui-message'
import type { IDEContext, TextSelection } from '@/lib/api'
import type { UserMessageReference } from '@/lib/api-client/types'

const CHAT_PLAN_MODES_STORAGE_KEY = 'nova.chat.plan_modes.v1'
const boundedDetail = (v: string) => { const s = v.trim(); return s.length > 512 ? `${s.slice(0, 512)}…` : s }
const samePartRef = (a: AgentPartRef, b: AgentPartRef) => a.messageId === b.messageId && a.partIndex === b.partIndex && a.partId === b.partId && a.type === b.type

export function buildUserMessageReferences(
  prepared: { references: string[]; loreReferences: string[]; styleScenes: string[]; textSelections: TextSelection[] },
  options: { loreReferenceLabels?: Record<string, string>; reviewFeedbackDisplay?: { comments: Array<{ id: string; body: string; path?: string; review_path?: string; review_line?: number }> } },
): UserMessageReference[] {
  return [
    ...prepared.references.map((label): UserMessageReference => ({ kind: 'file', label })),
    ...prepared.loreReferences.map((id): UserMessageReference => ({ kind: 'lore', id, label: options.loreReferenceLabels?.[id] || id })),
    ...prepared.styleScenes.map((label): UserMessageReference => ({ kind: 'style', label })),
    ...prepared.textSelections.map((s): UserMessageReference => ({ kind: 'selection', label: s.fileName, start_line: s.startLine, end_line: s.endLine, detail: boundedDetail(s.content) })),
    ...(options.reviewFeedbackDisplay?.comments ?? []).map((c): UserMessageReference => ({
      kind: 'review_comment', id: c.id, label: c.review_path || c.path || c.id,
      ...(c.review_line !== undefined ? { start_line: c.review_line, end_line: c.review_line } : {}),
      detail: boundedDetail(c.body),
    })),
  ]
}

export function normalizeIDEContext(context?: IDEContext) {
  if (!context?.currentFile && !context?.openFiles?.length) return undefined
  return { current_file: context.currentFile || undefined, open_files: context.openFiles?.length ? context.openFiles : undefined }
}

export function appendDataMessage(
  setUIMessages: (updater: (messages: AgentUIMessage[]) => AgentUIMessage[]) => void,
  type: `data-agent-${string}`,
  data: Record<string, unknown>,
) {
  const partKind = type.replace(/^data-/, '') as AgentDataPartKind
  const rawID = typeof data.id === 'string' && data.id.trim() ? data.id.trim() : ''
  const itemID = partKind === 'agent-ask' && rawID ? (rawID.startsWith('ask:') ? rawID : `ask:${rawID}`) : (rawID || `${type}-${Date.now()}`)
  setUIMessages((messages) => {
    const nextItem = createAgentDataMessage({ id: itemID, type: partKind, data })
    if (rawID) {
      const existing = messages.findIndex((item) => item.kind === nextItem.kind && (item.id === itemID || item.data?.id === rawID))
      if (existing >= 0) return messages.map((item, i) => (i !== existing ? item : { ...item, ...nextItem, id: item.id, data }))
    }
    return [...messages, nextItem]
  })
}

export function agentBypassCommand(input: string): string | null {
  if (!input.startsWith('/')) return null
  const cmd = input.slice(1).split(' ')[0]
  return ['compact', 'status', 'help'].includes(cmd) ? cmd : null
}

export function parseInlineReferences(input: string): string[] {
  const matches = Array.from(input.matchAll(/(?:^|\s)@([^\s@]+)/g), (m) => m[1]).filter((v) => !v.startsWith('资料:'))
  return Array.from(new Set(matches))
}

export function parseInlineStyleScenes(input: string): string[] {
  return Array.from(new Set(Array.from(input.matchAll(/(?:^|\s)#([^\s#]+)/g), (m) => m[1])))
}

export function readChatPlanModes(): Record<string, boolean> {
  if (typeof window === 'undefined') return {}
  try {
    const parsed = JSON.parse(window.localStorage.getItem(CHAT_PLAN_MODES_STORAGE_KEY) || '')
    if (!parsed || typeof parsed !== 'object' || Array.isArray(parsed)) return {}
    return Object.fromEntries(Object.entries(parsed).filter(([, v]) => typeof v === 'boolean')) as Record<string, boolean>
  } catch { return {} }
}

export function writeChatPlanModes(value: Record<string, boolean>) {
  if (typeof window !== 'undefined') window.localStorage.setItem(CHAT_PLAN_MODES_STORAGE_KEY, JSON.stringify(value))
}

export function planModeForSession(planModes: Record<string, boolean>, sessionId: string, defaultValue: boolean) {
  return planModes[sessionId || 'default'] ?? defaultValue
}

export function findAgentMessageView(messages: AgentUIMessage[], ref: AgentPartRef): AgentMessageView | undefined {
  return buildAgentMessageViews(messages).find((view) => samePartRef(view.ref, ref))
}

export function collectPlanUserContext(messages: AgentUIMessage[], target: AgentPartRef) {
  const views = buildAgentMessageViews(messages)
  const planIndex = views.findIndex((view) => samePartRef(view.ref, target))
  const end = planIndex >= 0 ? planIndex : views.length
  let start = 0
  for (let i = end - 1; i >= 0; i -= 1) if (views[i].kind === 'proposed-plan') { start = i + 1; break }
  const userMessages = views.slice(start, end).filter((v) => v.kind === 'user').map((v) => agentViewContent(v).trim()).filter(Boolean)
  return userMessages.length <= 1 ? userMessages[0] || '' : [`原始请求：\n${userMessages[0]}`, `用户补充：\n${userMessages.slice(1).join('\n\n')}`].join('\n\n')
}

export function filterInternalPlanUIMessages(messages: AgentTimelineItem[]) {
  return messages.filter((item) => !(item.kind === 'tool' && isPlanProtocolToolName(item.tool_name || '')))
}

export function markPlanUIMessageAction(messages: AgentTimelineItem[], target: AgentPartRef, action: 'answered' | 'approved' | 'continue' | 'exited') {
  return messages.map((item) => {
    if (item.kind !== 'proposed_plan') return item
    const data = item.data && typeof item.data === 'object' && !Array.isArray(item.data) ? item.data : {}
    const partId = typeof data.id === 'string' && data.id ? data.id : item.id
    if (!samePartRef({ messageId: item.id, partId, partIndex: 0, type: item.kind }, target)) return item
    return { ...item, status: 'success' as const, streaming: false, data: { ...data, plan_action: action, status: 'success' } }
  })
}

export function isAbortError(error: unknown) {
  return error instanceof DOMException && error.name === 'AbortError'
}
