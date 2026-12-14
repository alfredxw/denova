import type { BranchSummary, StoryIndex } from '@/features/interactive/types'
import { requestJSON } from '@/lib/api-client/client'
import { assertProjectScope, projectAPIPath } from '@/lib/api-client/project-scope'

export interface NarrativeMention {
  turn_id: string; timestamp: string; source_revision: string; matches: { line: number; preview: string }[]; truncated: boolean
}
export interface NarrativeMentionPage {
  branch_id: string; scanned_turns: number; before_cursor?: string; has_more: boolean; hits: NarrativeMention[]
}
export interface NarrativeSource { turn_id: string; timestamp: string; narrative: string }

/** Read projections are always bound to the Lore item's Project, not foreground navigation. */
async function storyRead<T>(projectId: string, suffix: string, signal?: AbortSignal): Promise<T> {
  const result = await requestJSON<T & { project_id: string }>(projectAPIPath(projectId, `interactive/stories${suffix}`), { signal })
  assertProjectScope(projectId, result.project_id, 'Lore narrative response')
  return result
}

export const getMentionStories = (projectId: string, signal?: AbortSignal) => storyRead<StoryIndex>(projectId, '', signal)
export const getMentionBranches = async (projectId: string, storyId: string, signal?: AbortSignal) =>
  (await storyRead<{ branches: BranchSummary[] }>(projectId, `/${encodeURIComponent(storyId)}/branches`, signal)).branches
export const findNarrativeMentions = async (projectId: string, storyId: string, branch: string, q: string, before: string, signal?: AbortSignal) =>
  (await storyRead<{ page: NarrativeMentionPage }>(projectId, `/${encodeURIComponent(storyId)}/mentions?${new URLSearchParams({ branch, q, before })}`, signal)).page
export const readNarrativeSource = async (projectId: string, storyId: string, branch: string, turn_id: string, revision: string, signal?: AbortSignal) =>
  (await storyRead<{ source: NarrativeSource }>(projectId, `/${encodeURIComponent(storyId)}/narrative?${new URLSearchParams({ branch, turn_id, revision })}`, signal)).source
