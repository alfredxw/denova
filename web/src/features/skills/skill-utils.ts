import { AGENTS, type AgentViewDefinition, type VisibleAgentKey } from '@/features/agents/agent-registry'
import type { FileNode } from '@/hooks/useWorkspace'
import {
  getSkillDocument, saveSkillDocument,
  type SkillCatalogTarget, type SkillDocument, type SkillFile, type SkillScope, type SkillScopeInfo, type SkillSummary,
} from '@/lib/api'
import { saveWithRevisionRecovery } from '@/lib/revision-conflict'
import { rebaseTextWithRecovery } from '@/lib/three-way-rebase'

export type SkillsMode = 'library' | 'editor' | 'create' | 'config' | 'install'
export type SkillContentViewMode = 'preview' | 'raw'

const skillNamePattern = /^[\p{L}\p{N}][\p{L}\p{N}\p{M}\u200c\u200d_-]{0,63}$/u

export const isValidSkillName = (name: string) =>
  skillNamePattern.test(name) && new TextEncoder().encode(name).length <= 240
export const skillEntryFile = 'SKILL.md'
export const skillScopes: SkillScope[] = ['user', 'workspace', 'builtin', 'shared']
export const skillAgentOptions = AGENTS.filter((agent) => agent.capabilityMode === 'tools')
export const skillCategoryOptions = ['general', 'writing', 'game', 'image', 'research', 'configuration'] as const
export const writingWorkflowCapability = 'writing-workflow'

export const keyOf = (skill: Pick<SkillSummary, 'scope' | 'name'>) => `${skill.scope}:${skill.name}`
export const skillFilePath = (scope: SkillScopeInfo | undefined, name: string) =>
  scope?.path ? `${scope.path.replace(/[\\/]+$/, '')}/${name}/SKILL.md` : ''
export const skillDisplayPath = (document: SkillDocument, filePath: string) =>
  filePath === skillEntryFile ? document.path : `${document.path.replace(/[\\/]SKILL\.md$/, '')}/${filePath}`

export function skillFilesForDocument(document: SkillDocument): SkillFile[] {
  const files = document.files || []
  if (files.some((file) => file.path === skillEntryFile)) return files
  return [{ path: skillEntryFile, size: new Blob([document.content]).size, entry: true, editable: document.editable, updated_at: document.updated_at }, ...files]
}

export const skillHasSupportingFiles = (document: SkillDocument) => skillFilesForDocument(document).some((file) => !file.entry)

export function skillFileTreeForDocument(document: SkillDocument): FileNode[] {
  const roots: FileNode[] = []
  const append = (nodes: FileNode[], parts: string[]) => {
    const [name, ...rest] = parts
    if (!name) return
    if (rest.length === 0) {
      if (!nodes.some((n) => n.name === name && n.type === 'file')) nodes.push({ name, type: 'file' })
      return
    }
    let dir = nodes.find((n) => n.name === name && n.type === 'dir')
    if (!dir) { dir = { name, type: 'dir', children: [] }; nodes.push(dir) }
    append(dir.children ?? (dir.children = []), rest)
  }
  for (const file of skillFilesForDocument(document)) append(roots, file.path.split('/').filter(Boolean))
  return roots
}

export function collectSkillFileTreeDirs(nodes: FileNode[], basePath = ''): string[] {
  return nodes.flatMap((node) => {
    if (node.type !== 'dir') return []
    const path = basePath ? `${basePath}/${node.name}` : node.name
    return [path, ...collectSkillFileTreeDirs(node.children || [], path)]
  })
}

export const isMarkdownSkillFile = (path: string) => /\.(?:md|markdown)$/i.test(path)
export const stripSkillMarkdownFrontmatter = (content: string) => content.replace(/^\uFEFF?---[ \t]*\r?\n[\s\S]*?\r?\n---[ \t]*(?:\r?\n|$)/, '')

export function parseAgentKeys(agentField?: string): VisibleAgentKey[] {
  const allowed = new Set<string>(skillAgentOptions.map((a) => a.key))
  return [...new Set((agentField || '').split(/[,;\s]+/).filter((part): part is VisibleAgentKey => allowed.has(part)))]
}

export function updateSkillConfigContent(
  content: string, name: string, description: string, agents: VisibleAgentKey[], category: string, capabilities: string[],
) {
  const match = content.match(/^---\r?\n([\s\S]*?)\r?\n---(\r?\n?[\s\S]*)$/)
  if (!match) return content
  const newline = content.includes('\r\n') ? '\r\n' : '\n'
  const seen = new Set<string>()
  const normalizedCategory = category.trim() || 'general'
  const normalizedCapabilities = [...new Set(capabilities.map((v) => v.trim()).filter(Boolean))]
  const replacements: Record<string, string | null> = {
    name: `name: ${JSON.stringify(name)}`,
    description: `description: ${JSON.stringify(description)}`,
    category: `category: ${JSON.stringify(normalizedCategory)}`,
    capabilities: normalizedCapabilities.length > 0 ? `capabilities: ${JSON.stringify(normalizedCapabilities)}` : null,
    agent: agents.length > 0 ? `agent: ${JSON.stringify(agents.join(','))}` : null,
  }
  const lines = match[1].split(/\r?\n/)
  const nextLines: string[] = []
  for (let i = 0; i < lines.length; i += 1) {
    const key = lines[i].match(/^([A-Za-z_][A-Za-z0-9_-]*)\s*:/)?.[1]
    if (key && key in replacements) {
      seen.add(key)
      if (replacements[key]) nextLines.push(replacements[key]!)
      if (key === 'capabilities') while (i + 1 < lines.length && /^\s+/.test(lines[i + 1])) i += 1
      continue
    }
    nextLines.push(lines[i])
  }
  if (!seen.has('name')) nextLines.unshift(replacements.name!)
  for (const key of ['description', 'category', 'capabilities', 'agent'] as const) {
    if (!seen.has(key) && replacements[key]) nextLines.push(replacements[key]!)
  }
  return `---${newline}${nextLines.join(newline)}${newline}---${match[2]}`
}

export function saveSkillWithRecovery(opts: {
  target: SkillCatalogTarget
  document: SkillDocument
  baseline: string
  draft: string
  saveTarget: { scope: SkillScope; name: string }
  resource: 'skill_document' | 'skill_config'
  rebaseScope: string
  rebaseID: string
}) {
  let recoveryBaselineRevision = opts.document.revision
  let latestRevision: string | undefined
  return saveWithRevisionRecovery({
    baseline: opts.baseline,
    draft: opts.draft,
    revision: opts.document.revision,
    save: (content, revision) => saveSkillDocument(opts.target, opts.document.scope, opts.document.name, content, opts.saveTarget, revision),
    loadLatest: async () => {
      const latest = await getSkillDocument(opts.target, opts.document.scope, opts.document.name)
      latestRevision = latest.revision
      return { value: latest.content, revision: latest.revision }
    },
    rebase: async (baseline, local, external) => {
      const merged = await rebaseTextWithRecovery({
        resource: opts.resource,
        scope: opts.rebaseScope,
        id: opts.rebaseID,
        baseline: { revision: recoveryBaselineRevision, value: baseline },
        local: { revision: recoveryBaselineRevision, value: local },
        external: { revision: latestRevision, value: external },
      })
      recoveryBaselineRevision = latestRevision || recoveryBaselineRevision
      return merged
    },
  })
}

export const scopeLabel = (scope: SkillScope, t: (key: string) => string) => t(`skills.scope.${scope}`)
export const skillCategory = (skill: Pick<SkillSummary, 'category'>) => skill.category?.trim() || 'general'
export function skillCategoryLabel(category: string, t: (key: string) => string) {
  const normalized = category.trim() || 'general'
  return skillCategoryOptions.includes(normalized as typeof skillCategoryOptions[number]) ? t(`skills.category.${normalized}`) : normalized
}
export const skillHasCapability = (skill: Pick<SkillSummary, 'capabilities'>, capability: string) =>
  (skill.capabilities || []).some((c) => c.trim() === capability)
export const preferredBuiltinOverrideScope = (scopes: SkillScopeInfo[]) =>
  scopes.find((s) => s.scope === 'user' && s.writable) ?? scopes.find((s) => s.scope === 'workspace' && s.writable) ?? null

export function groupSkillAgents(agentOptions: AgentViewDefinition[]) {
  return agentOptions.reduce<Array<{ group: string; agents: AgentViewDefinition[] }>>((groups, agent) => {
    const last = groups[groups.length - 1]
    if (last?.group === agent.groupKey) last.agents.push(agent)
    else groups.push({ group: agent.groupKey, agents: [agent] })
    return groups
  }, [])
}
