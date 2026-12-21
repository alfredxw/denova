import { requestJSON, sendJSON } from './client'
import { projectAPIPath } from './project-scope'
import type { CharacterCardImportResult, CharacterCardPreview, WorkspaceReplaceResult, WorkspaceSearchResult } from './types'

export const MISSING_WORKSPACE_REVISION = 'missing'

export const switchWorkspace = (path: string) => sendJSON<{ workspace: string; message: string }>('/api/workspace/switch', 'POST', { path })
export const getCurrentWorkspace = () => requestJSON<{ workspace: string; project_id: string; has_state: boolean }>('/api/workspace/current')
export const replaceWorkspace = (projectId: string, req: { query: string; replacement: string; regex: boolean }) =>
  sendJSON<WorkspaceReplaceResult>(projectAPIPath(projectId, 'workspace/replace'), 'POST', req)

export async function searchWorkspace(projectId: string, query: string, limit = 100, options: { regex?: boolean; textMentions?: boolean; signal?: AbortSignal } = {}): Promise<WorkspaceSearchResult[]> {
  const params = new URLSearchParams({ q: query, limit: String(limit) })
  if (options.regex) params.set('regex', '1')
  if (options.textMentions) params.set('text_mentions', '1')
  const data = await requestJSON<{ results: WorkspaceSearchResult[] }>(`${projectAPIPath(projectId, 'workspace/search')}?${params}`, { signal: options.signal })
  return Array.isArray(data.results) ? data.results : []
}

export function previewCharacterCard(file: File): Promise<CharacterCardPreview> {
  const form = new FormData()
  form.append('file', file)
  return requestJSON('/api/imports/character-card/preview', { method: 'POST', body: form, timeoutMs: 60_000 })
}

export interface ImportDuplicateReviewEntry { name: string; existing_id?: string; existing_version?: string; choice: 'override' | 'keep' }
export interface CharacterCardImportOptions {
  targetMode: 'current' | 'new_book'; projectId?: string; bookTitle?: string; userCharacterName?: string
  loreClassification?: 'heuristic' | 'semantic'; confirmOverrides?: boolean; reviewPlanId?: string; overrideReview?: ImportDuplicateReviewEntry[]
}

export function importCharacterCard(file: File, options: CharacterCardImportOptions): Promise<CharacterCardImportResult> {
  const form = new FormData()
  form.append('file', file)
  if (options.bookTitle) form.append('book_title', options.bookTitle)
  if (options.userCharacterName) form.append('user_character_name', options.userCharacterName)
  if (options.loreClassification) form.append('lore_classification', options.loreClassification)
  if (options.confirmOverrides) form.append('confirm_overrides', '1')
  // review_plan_id and override_review are always sent on a confirm so the server never falls back to automatic overrides.
  if (options.reviewPlanId) form.append('review_plan_id', options.reviewPlanId)
  form.append('override_review', JSON.stringify(options.overrideReview ?? []))
  const path = options.targetMode === 'new_book' ? '/api/books/import-character-card' : projectAPIPath(options.projectId || '', 'book/import-character-card')
  return requestJSON(path, { method: 'POST', body: form, timeoutMs: 0 })
}
