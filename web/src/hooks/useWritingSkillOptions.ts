import { useMemo } from 'react'
import type { AgentSkillSettings } from '@/features/settings/types'
import { skillAvailableForAgent } from '@/features/agents/agent-registry'
import type { SkillSummary } from '@/lib/api'
import { useAgentSkillCatalog } from './useSkillCommands'

export const DEFAULT_WRITING_SKILL = 'novel-lite'
export const BUILTIN_WRITING_SKILLS = ['novel-lite', 'novel-standard'] as const
export const WRITING_WORKFLOW_CAPABILITY = 'writing-workflow'
export type WritingSkillOption = Pick<SkillSummary, 'name' | 'description' | 'scope' | 'path' | 'active' | 'agent' | 'capabilities'>

const SCOPE_RANK: Record<string, number> = { workspace: 3, user: 2, builtin: 1 }

export function resolveWritingSkillSelection(configured: string, options: WritingSkillOption[]): string {
  const selected = configured.trim()
  if (!options.length) return selected || DEFAULT_WRITING_SKILL
  if (selected && options.some((o) => o.name === selected)) return selected
  return options.find((o) => o.name === DEFAULT_WRITING_SKILL)?.name || options[0].name
}

export function useWritingSkillOptions(projectId: string, enabled = true): WritingSkillOption[] {
  const catalog = useAgentSkillCatalog(projectId, enabled).data
  return useMemo(() => writingSkillOptionsFromSnapshot(catalog?.skills.skills || [], catalog?.settings.effective?.agent_skills), [catalog])
}

export function writingSkillOptionsFromSnapshot(skills: SkillSummary[], agentSkills?: AgentSkillSettings): WritingSkillOption[] {
  return skills
    .filter((s) => s.active && skillAvailableForAgent(s, 'ide', agentSkills) && (s.capabilities || []).includes(WRITING_WORKFLOW_CAPABILITY))
    .sort((a, b) => {
      if (a.name === DEFAULT_WRITING_SKILL || b.name === DEFAULT_WRITING_SKILL) return a.name === DEFAULT_WRITING_SKILL ? -1 : 1
      if (a.scope !== b.scope && (a.scope === 'builtin' || b.scope === 'builtin')) return a.scope === 'builtin' ? -1 : 1
      return a.name !== b.name ? a.name.localeCompare(b.name) : (SCOPE_RANK[b.scope] || 0) - (SCOPE_RANK[a.scope] || 0)
    })
}
