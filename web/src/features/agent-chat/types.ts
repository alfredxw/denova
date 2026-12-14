import type { ToolNavigationIntent } from '@/components/Chat/tool-navigation'
import type { EditorFlushHandler } from '@/components/Editor/useEditorDraftPersistence'
import type { WorkspaceChangeMetadata } from '@/features/changes/types'
import type { DocumentReviewController, DocumentReviewNavigationIntent } from '@/features/document-review/controller'
import type { DocumentReviewTarget } from '@/features/document-review/types'
import type { AgentChatProjectType } from './api'

export type AgentChatPageId = 'reader' | 'lore' | 'versions'
export const AGENT_CHAT_PAGE_IDS: readonly AgentChatPageId[] = ['reader', 'lore', 'versions']
const BOOK_PAGES: readonly AgentChatPageId[] = ['reader', 'lore']
const VERSION_ONLY_PAGES: readonly AgentChatPageId[] = ['versions']

export const agentChatPageIdsForProjectType = (projectType: AgentChatProjectType): readonly AgentChatPageId[] =>
  projectType === 'book' ? BOOK_PAGES : VERSION_ONLY_PAGES

export interface AgentChatDocumentReviewNavigation extends DocumentReviewNavigationIntent {
  projectId: string
  target: DocumentReviewTarget
}

export interface AgentChatPageRenderContext {
  projectType: AgentChatProjectType
  navigationIntent: AgentChatDocumentReviewNavigation | null
  toolNavigationIntent: ToolNavigationIntent | null
  documentReview: DocumentReviewController
  refreshSignal: number
  onFlushHandlerChange: (handler: EditorFlushHandler | null) => void
  openPage: (pageId: AgentChatPageId) => void
  onWorkspaceChanged: (paths: string[], metadata: WorkspaceChangeMetadata) => void | Promise<void>
}

export interface TerminalCommandProfile { id: string; name: string }
export type TerminalProfileId = string
export type AgentChatGroupId = 'primary' | 'secondary'
export const AGENT_CHAT_GROUP_IDS: readonly AgentChatGroupId[] = ['primary', 'secondary']

interface AgentChatTabCommon {
  id: string
  projectId: string
  workspace: string
  customTitle?: string
  pinned?: boolean
  group: AgentChatGroupId
}

export interface AgentChatAgentTab extends AgentChatTabCommon {
  kind: 'agent'
  sessionId: string
  draft?: boolean
  pendingTitle?: string
}

export interface AgentChatSubAgentTab extends AgentChatTabCommon {
  kind: 'subagent'
  parentTabId: string
  parentSessionId: string
  sessionKey: string
  title: string
  customTitle?: never
  pinned?: never
}

export interface AgentChatTerminalTab extends AgentChatTabCommon {
  kind: 'terminal'
  profileId: TerminalProfileId
  profileName?: string
  title: string
  terminalSessionId?: string
}

export interface AgentChatPageTab extends AgentChatTabCommon { kind: 'page'; pageId: AgentChatPageId }
export interface AgentChatFilesTab extends AgentChatTabCommon { kind: 'files'; selectedPath?: string }
export interface AgentChatReviewTab extends AgentChatTabCommon { kind: 'review'; threadID: string; groupID?: string }

export interface AgentChatReviewRenderContext {
  openFile: (path: string) => void
  onWorkspaceChanged: (paths: string[]) => void | Promise<void>
}

export type AgentChatTab = AgentChatAgentTab | AgentChatSubAgentTab | AgentChatTerminalTab | AgentChatFilesTab | AgentChatPageTab | AgentChatReviewTab
