export const THINKING_LEVELS = ['default', 'off', 'low', 'medium', 'high', 'xhigh', 'max'] as const
export type ThinkingLevel = (typeof THINKING_LEVELS)[number]
export type ThinkingLevelSelection = '' | ThinkingLevel
export const THINKING_LEVEL_SELECTIONS: readonly ThinkingLevelSelection[] = ['', ...THINKING_LEVELS]

const ALIASES: Record<string, ThinkingLevel> = {
  auto: 'default', 'model-default': 'default', 'provider-default': 'default',
  none: 'off', disabled: 'off', minimal: 'low', light: 'low',
  'extra-high': 'xhigh', 'extra-high-effort': 'xhigh', maximum: 'max',
}

export function normalizeThinkingLevel(value: string | null | undefined): ThinkingLevel | null {
  const normalized = value?.trim().toLowerCase().replace(/[\s_]+/g, '-').replace(/-+/g, '-') ?? ''
  const resolved = ALIASES[normalized] ?? normalized
  return THINKING_LEVELS.includes(resolved as ThinkingLevel) ? resolved as ThinkingLevel : null
}
