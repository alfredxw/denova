import type { RuleCheck, RuleComputedStateChange, RuleNarrativeStateRef, RuleOutcomeStateChangeBinding, RuleStateBinding, RuleStateBindingModifier, RuleStateChangeFormula, RuleStateFormulaTerm, StoryDirectorTRPGSystem } from '../../types'

export const RULE_FAILURE_POLICY_OPTIONS = ['fail_forward', 'success_at_cost', 'blocked', 'hard_failure'] as const
const ROUNDING_OPTIONS = ['none', 'floor', 'ceil', 'nearest'] as const
const ACTOR_TARGET = ['actor', 'target'] as const

const DEFAULT_RULE_TEMPLATES: RuleCheck[] = [{
  id: 'balanced-dice-check',
  label: '均衡 d20 检定',
  dice: '1d20',
  modifier: 0,
  failure_policy: 'fail_forward',
  difficulty_guidance: '默认 normal。角色有明确能力、合适工具、合理计划或环境优势时降一档；时间压力、敌对环境、信息不足、受伤或连续失败后升一档。',
  state_effect_guidance: '失败优先落到可承接的状态变化：资源消耗、警戒度、关系损伤、位置暴露、时间压力或后续劣势；避免因一次失败直接卡死剧情。',
  trigger: '玩家行动存在风险、不确定性和有意义的失败后果时使用；没有风险、结果显然、或玩家方案已直接解决问题时不要检定。',
  must_check_examples: ['在守卫逼近时强行撬锁。', '试图说服立场摇摆的关键 NPC。', '冒险穿越正在崩塌的桥。'],
  skip_check_examples: ['观察没有风险的空房间。', '和友善同伴闲聊。', '使用正确钥匙打开普通门。'],
  success_hint: '成功时让行动达成核心目标，并给出清楚收益、线索、位置或关系推进。',
  failure_hint: '失败时保留剧情推进空间，但写清楚代价、阻碍、资源消耗、关系变化或新的危险选择。',
}]

export const defaultRuleTemplates = (): RuleCheck[] =>
  DEFAULT_RULE_TEMPLATES.map((t) => ({ ...t, must_check_examples: [...(t.must_check_examples || [])], skip_check_examples: [...(t.skip_check_examples || [])] }))

export function normalizeTRPGSystem(value: StoryDirectorTRPGSystem | undefined): StoryDirectorTRPGSystem {
  const source = value?.rule_templates?.length ? value.rule_templates.slice(0, 1) : defaultRuleTemplates()
  return { rule_templates: source.map((item, index) => normalizeRuleTemplate(item, index)).slice(0, 1) }
}

export function normalizeRuleTemplate(item: Partial<RuleCheck>, index = 0): RuleCheck {
  const id = String(item.id || `rule-${index + 1}`).trim()
  return {
    id,
    label: item.label == null ? id : String(item.label),
    dice: '1d20',
    modifier: num(item.modifier, 0),
    failure_policy: opt(item.failure_policy, RULE_FAILURE_POLICY_OPTIONS, 'fail_forward'),
    difficulty_guidance: String(item.difficulty_guidance || ''),
    state_effect_guidance: String(item.state_effect_guidance || ''),
    trigger: String(item.trigger || ''),
    must_check_examples: Array.from(new Set((Array.isArray(item.must_check_examples) ? item.must_check_examples : []).map((v) => String(v || '').trim()).filter(Boolean))).slice(0, 8),
    skip_check_examples: Array.from(new Set((Array.isArray(item.skip_check_examples) ? item.skip_check_examples : []).map((v) => String(v || '').trim()).filter(Boolean))).slice(0, 8),
    success_hint: String(item.success_hint || ''),
    failure_hint: String(item.failure_hint || ''),
    state_bindings: mapRecords<RuleStateBinding>(item.state_bindings, 12, (s, i) => {
      const bindId = String(s.id || `binding-${i + 1}`).trim()
      if (!bindId) return null
      return {
        id: bindId,
        label: String(s.label || bindId),
        trigger: String(s.trigger || ''),
        actor_template_id: String(s.actor_template_id || '').trim(),
        target_template_id: String(s.target_template_id || '').trim(),
        modifiers: mapRecords<RuleStateBindingModifier>(s.modifiers, 24, (m) => {
          const fieldId = nfkc(m.field_id)
          return fieldId ? {
            source: opt(m.source, ACTOR_TARGET, 'actor'),
            field_id: fieldId,
            value_path: valuePath(m.value_path),
            effect: opt(m.effect, ['advantage', 'resistance'] as const, 'advantage'),
            scale: num(m.scale, 1),
            offset: num(m.offset, 0),
            min: optNum(m.min),
            max: optNum(m.max),
            rounding: opt(m.rounding, ROUNDING_OPTIONS, 'nearest'),
            required: m.required !== false,
          } : null
        }),
        narrative_state_refs: mapRecords<RuleNarrativeStateRef>(s.narrative_state_refs, 24, (r) => ({
          source: opt(r.source, ['actor', 'target', 'scene'] as const, 'actor'),
          field_id: nfkc(r.field_id),
          usage: opt(r.usage, ['check_decision', 'difficulty', 'outcome_design', 'prose'] as const, 'outcome_design'),
          guidance: String(r.guidance || ''),
        })),
        outcome_state_changes: mapRecords<RuleOutcomeStateChangeBinding>(s.outcome_state_changes, 24, (o) => {
          const state_changes = mapRecords<RuleComputedStateChange>(o.state_changes, 24, (c) => {
            const fieldId = nfkc(c.field_id)
            return fieldId ? {
              source: opt(c.source, ACTOR_TARGET, 'actor'),
              field_id: fieldId,
              change_formula: normalizeFormula(c.change_formula),
              reason: String(c.reason || ''),
            } : null
          })
          return state_changes?.length ? {
            outcome: opt(o.outcome, ['critical_success', 'success', 'failure', 'critical_failure'] as const, 'success'),
            state_changes,
          } : null
        }),
      }
    }),
  }
}

function normalizeFormula(value: unknown): RuleStateChangeFormula {
  const s = value && typeof value === 'object' && !Array.isArray(value) ? value as Partial<RuleStateChangeFormula> : {}
  return {
    base: num(s.base, 0),
    terms: mapRecords<RuleStateFormulaTerm>(s.terms, 24, (t) => {
      const fieldId = nfkc(t.field_id)
      return fieldId ? { source: opt(t.source, ACTOR_TARGET, 'actor'), field_id: fieldId, value_path: valuePath(t.value_path), scale: num(t.scale, 1), offset: num(t.offset, 0) } : null
    }),
    min: optNum(s.min),
    max: optNum(s.max),
    rounding: opt(s.rounding, ROUNDING_OPTIONS, 'nearest'),
  }
}

function mapRecords<T>(value: unknown, limit: number, fn: (source: Partial<T>, index: number) => T | null): T[] | undefined {
  if (!Array.isArray(value)) return undefined
  const out = value.slice(0, limit)
    .map((item, i) => (item && typeof item === 'object' && !Array.isArray(item) ? fn(item as Partial<T>, i) : null))
    .filter((item): item is T => Boolean(item))
  return out.length ? out : undefined
}

const nfkc = (v: unknown) => String(v || '').normalize('NFKC').trim()
const num = (v: unknown, fallback: number) => (Number.isFinite(Number(v)) ? Number(v) : fallback)
const optNum = (v: unknown) => (Number.isFinite(Number(v)) ? Number(v) : undefined)
const opt = <T extends string>(v: unknown, options: readonly T[], fallback: T): T =>
  (options.includes(String(v || '').trim() as T) ? String(v || '').trim() as T : fallback)
const valuePath = (v: unknown) => {
  if (!Array.isArray(v)) return undefined
  const out = v.slice(0, 24).map(nfkc).filter(Boolean)
  return out.length ? out : undefined
}
