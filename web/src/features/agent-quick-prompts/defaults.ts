import type { TFunction } from 'i18next'
import type { AgentQuickPromptSettings } from '@/features/settings/types'

export type AgentQuickPromptScope =
  | 'writing' | 'skills' | 'agents' | 'automation' | 'lore' | 'extensions'
  | 'preset-teller' | 'preset-event' | 'preset-rule' | 'preset-actor-state' | 'preset-director' | 'preset-image'

export interface AgentQuickPromptDefaults {
  title: string
  scopeLabel: string
  prompts: AgentQuickPromptSettings[]
}

const WRITING_ITEMS = [
  ['writing-next-group', 'chat.quick.nextGroup'],
  ['writing-next-chapter', 'chat.quick.writeNextChapter'],
  ['writing-brainstorm', 'chat.quick.brainstorm'],
  ['writing-humanize', 'chat.quick.humanize'],
  ['writing-align-style', 'chat.quick.alignStyle'],
  ['writing-review', 'chat.quick.reviewChapter'],
] as const

const CONFIG_GROUPS: Record<Exclude<AgentQuickPromptScope, 'writing' | `preset-${string}`>, readonly (readonly [string, string])[]> = {
  extensions: [['develop', 'platform.quickDevelop'], ['repair', 'platform.quickRepair'], ['check', 'platform.quickCheck']],
  skills: [['create', 'chat.quick.config.skills.create'], ['improve', 'chat.quick.config.skills.improve'], ['review', 'chat.quick.config.skills.review']],
  agents: [['purpose', 'chat.quick.config.agents.purpose'], ['capabilities', 'chat.quick.config.agents.capabilities'], ['review', 'chat.quick.config.agents.review']],
  automation: [['create', 'chat.quick.config.automation.create'], ['schedule', 'chat.quick.config.automation.schedule'], ['review', 'chat.quick.config.automation.review']],
  lore: [['complete', 'chat.quick.config.lore.complete'], ['conflicts', 'chat.quick.config.lore.conflicts'], ['organize', 'chat.quick.config.lore.organize']],
}

const makePrompt = (id: string, name: string, prompt: string): AgentQuickPromptSettings => ({
  id, name, prompt, behavior: 'fill', enabled: true,
})

export function agentQuickPromptDefaults(t: TFunction, scope: AgentQuickPromptScope): AgentQuickPromptDefaults {
  // Quick prompts become user-visible drafts, so their names and content follow the user's language.
  const scopeLabel = t(`chat.quick.scope.${scope}`)
  if (scope === 'writing') {
    return { title: t('chat.quickActions'), scopeLabel, prompts: WRITING_ITEMS.map(([id, key]) => makePrompt(id, t(key), t(`${key}Prompt`))) }
  }
  if (scope.startsWith('preset-')) {
    const actions = ['create', 'improve', 'review'] as const
    return {
      title: t('chat.quickConfig'),
      scopeLabel,
      prompts: actions.map((action) => makePrompt(
        `${scope}-${action}`,
        t(`chat.quick.config.${action}Preset`, { resource: scopeLabel }),
        t(`chat.quick.config.${action}PresetPrompt`, { resource: scopeLabel }),
      )),
    }
  }
  const items = CONFIG_GROUPS[scope as keyof typeof CONFIG_GROUPS]
  return {
    title: t('chat.quickConfig'),
    scopeLabel,
    prompts: items.map(([suffix, key]) => makePrompt(`${scope}-${suffix}`, t(key), t(`${key}Prompt`))),
  }
}
