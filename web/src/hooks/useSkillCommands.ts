import { useEffect, useMemo } from 'react'
import { useQuery, type QueryClient } from '@tanstack/react-query'
import { skillAvailableForAgent, type VisibleAgentKey } from '@/features/agents/agent-registry'
import { projectSettingsTarget, settingsQueryKeys, settingsQueryOptions } from '@/features/settings/query'
import type { LayeredSettings } from '@/features/settings/types'
import { getSkills, projectSkillTarget, type SkillSnapshot, type SkillSummary } from '@/lib/api'
import { queryClient } from '@/lib/query-client'

const skillCatalogKeys = {
  skills: () => ['agent-skill-catalog', 'skills'] as const,
  skillsForProject: (projectId: string) => ['agent-skill-catalog', 'skills', projectId] as const,
}
const subscriptions = new WeakMap<QueryClient, { consumers: number; onUpdate: (e: Event) => void }>()

/** Shares the Skills/settings catalog across mounted conversations via one QueryClient subscription. */
export function useAgentSkillCatalog(projectId: string, enabled = true) {
  const scope = projectId.trim()
  const active = enabled && Boolean(scope)
  const skills = useQuery({ queryKey: skillCatalogKeys.skillsForProject(scope), queryFn: () => getSkills(projectSkillTarget(scope)), enabled: active }, queryClient)
  const settings = useQuery({
    ...(scope ? settingsQueryOptions(projectSettingsTarget(scope)) : { queryKey: settingsQueryKeys.project(''), queryFn: (): Promise<LayeredSettings> => Promise.reject(new Error('Project ID is required')) }),
    enabled: active,
  }, queryClient)

  useEffect(() => {
    if (!enabled) return
    let sub = subscriptions.get(queryClient)
    if (sub) { sub.consumers += 1 }
    else {
      sub = {
        consumers: 1,
        onUpdate: (event) => {
          const targetKey = (event as CustomEvent<{ targetKey?: string }>).detail?.targetKey
          const pid = targetKey?.startsWith('project:') ? targetKey.slice(8) : ''
          void queryClient.invalidateQueries({ queryKey: pid ? skillCatalogKeys.skillsForProject(pid) : skillCatalogKeys.skills() })
        },
      }
      subscriptions.set(queryClient, sub)
      window.addEventListener('nova:skills-updated', sub.onUpdate)
    }
    return () => {
      sub.consumers -= 1
      if (sub.consumers <= 0) { window.removeEventListener('nova:skills-updated', sub.onUpdate); subscriptions.delete(queryClient) }
    }
  }, [enabled])

  const data = useMemo<{ settings: LayeredSettings; skills: SkillSnapshot } | undefined>(
    () => (active && skills.data && settings.data ? { skills: skills.data, settings: settings.data } : undefined),
    [active, settings.data, skills.data],
  )
  return { data }
}

export function useSkillCommands({ agentKey, projectId, enabled = true }: {
  agentKey: VisibleAgentKey; projectId: string; enabled?: boolean
}): Array<Pick<SkillSummary, 'name' | 'description'>> {
  const catalog = useAgentSkillCatalog(projectId, enabled).data
  return useMemo(() => {
    const cap = catalog?.settings.resolved_agent_tool_manifests?.[agentKey]?.find((e) => e.capability === 'skills')
    if (!catalog || cap?.allowed !== true || cap.availability === 'unavailable') return []
    return catalog.skills.skills
      .filter((s) => s.active && skillAvailableForAgent(s, agentKey, catalog.settings.effective?.agent_skills))
      .map((s) => ({ name: s.name, description: s.description }))
  }, [agentKey, catalog])
}
