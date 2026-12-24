import type { ChatMessage, ToolPresentation, ToolPresentationKind } from './api-client/types'

export type ToolCallRenderer = 'generic' | 'image' | 'interactive_media' | 'todo' | 'interaction'
export type ToolResultRenderer = 'generic' | 'image' | 'interactive_media'

/** Exhaustive maps ensure vocabulary growth cannot silently fall back. */
const CALL_RENDERERS: Record<ToolPresentationKind, ToolCallRenderer> = {
  generic: 'generic', file: 'generic', search: 'generic', terminal: 'generic', web: 'generic', browser: 'generic',
  delegation: 'generic', script: 'generic', image: 'image', interactive_media: 'interactive_media', todo: 'todo', interaction: 'interaction',
}
const RESULT_RENDERERS: Record<ToolPresentationKind, ToolResultRenderer> = {
  generic: 'generic', file: 'generic', search: 'generic', terminal: 'generic', web: 'generic', browser: 'generic',
  todo: 'generic', interaction: 'generic', delegation: 'generic', script: 'generic', image: 'image', interactive_media: 'interactive_media',
}

const isToolPresentationKind = (v: unknown): v is ToolPresentationKind => typeof v === 'string' && Object.hasOwn(CALL_RENDERERS, v)

export function readToolPresentation(value: unknown): ToolPresentation | undefined {
  if (!value || typeof value !== 'object' || Array.isArray(value)) return undefined
  const raw = value as Record<string, unknown>
  return isToolPresentationKind(raw.call) && isToolPresentationKind(raw.result) ? { call: raw.call, result: raw.result } : undefined
}

export const toolPresentationKind = (message: ChatMessage, phase: 'call' | 'result'): ToolPresentationKind =>
  message.tool_presentation?.[phase] || 'generic'
export const toolCallRenderer = (message: ChatMessage): ToolCallRenderer => CALL_RENDERERS[toolPresentationKind(message, 'call')]
export const toolResultRenderer = (message: ChatMessage): ToolResultRenderer => RESULT_RENDERERS[toolPresentationKind(message, 'result')]
