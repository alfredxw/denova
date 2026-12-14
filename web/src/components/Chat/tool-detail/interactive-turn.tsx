import type { ReactNode } from 'react'
import type { TFunction } from 'i18next'
import { cn } from '@/lib/utils'
import {
  DetailPre,
  formatMaybeJSON,
  formatValue,
  inlinePreview,
  numberValue,
  parseRecord,
  recordArray,
  recordValue,
  stringArray,
  stringValue,
  type ToolDetailAdapter,
  type ToolDetailRenderProps,
} from './shared'

const OUTCOMES = ['critical_success', 'success', 'failure', 'critical_failure'] as const
const KNOWN_DIAGNOSTICS = new Set([
  'invalid_json', 'invalid_top_level', 'invalid_module', 'choice_count_mismatch', 'duplicate_choice',
  'empty_choice', 'story_context_required', 'initial_state_incomplete', 'invalid_plan_update_mode',
  'invalid_choice_count_config', 'choice_too_large', 'too_many_choices',
])

export const interactiveTurnToolDetailAdapters: Record<string, ToolDetailAdapter> = {
  prepare_interactive_turn: { layout: 'unified', render: renderPreparedTurn, summarize: summarizePreparedTurn },
  submit_interactive_turn: { layout: 'unified', render: renderSubmittedTurn, summarize: summarizeSubmittedTurn },
}

const localizedEnum = (value: string, group: string, t: TFunction) =>
  (value ? t(`chat.tool.detail.${group}.${value}`, { defaultValue: value }) : '')
const isPositiveOutcome = (v: string) => v === 'success' || v === 'critical_success'
const outcomeTone = (v: string) =>
  (isPositiveOutcome(v) ? 'text-[var(--nova-success)]' : v === 'failure' || v === 'critical_failure' ? 'text-[var(--nova-danger)]' : 'text-[var(--nova-text)]')
const formatNumber = (v: number) => (Number.isInteger(v) ? String(v) : String(Number(v.toFixed(2))))
const signedValue = (v: unknown) => { const n = typeof v === 'number' ? v : Number(v); return !Number.isFinite(n) ? String(v ?? '') : n > 0 ? `+${formatNumber(n)}` : formatNumber(n) }

function summarizePreparedTurn({ input, result, t }: ToolDetailRenderProps): string {
  const response = parseRecord(result) || {}
  const outcome = stringValue(response.outcome)
  const consequence = stringValue(response.result)
  const total = numberValue(response.total)
  const target = numberValue(response.target)
  if (outcome && consequence) return `${localizedEnum(outcome, 'outcome', t)} · ${inlinePreview(consequence, 96)}`
  if (outcome && total !== undefined && target !== undefined) return `${localizedEnum(outcome, 'outcome', t)} · ${formatNumber(total)} / ${formatNumber(target)}`
  const label = stringValue(response.label) || stringValue(recordValue(input.rule).label) || t('chat.tool.detail.ruleCheck')
  const diff = stringValue(input.difficulty)
  return [label, diff ? localizedEnum(diff, 'difficulty', t) : ''].filter(Boolean).join(' · ')
}

function summarizeSubmittedTurn({ input, result, t }: ToolDetailRenderProps): string {
  const receipt = parseRecord(result)
  const status = !receipt ? t('chat.tool.detail.turnSubmission') : receipt.ready === true ? t('chat.tool.detail.turnSubmitted') : t('chat.tool.detail.notReady')
  return [
    status,
    input.state_changes === undefined ? '' : t('chat.tool.detail.stateChangeCount', { count: recordArray(input.state_changes).length }),
    input.choices === undefined ? '' : t('chat.tool.detail.choiceCount', { count: stringArray(input.choices).length }),
    Object.keys(recordValue(input.plan_update)).length ? t('chat.tool.detail.planUpdated') : '',
  ].filter(Boolean).join(' · ')
}

function renderPreparedTurn({ input, result, t }: ToolDetailRenderProps): ReactNode {
  const response = parseRecord(result)
  const adjudication = recordValue(input.adjudication)
  const rule = recordValue(input.rule)
  const outcomes = recordValue(input.outcomes)
  const resolvedBonuses = response ? recordArray(response.bonus_details) : []
  const bonuses = resolvedBonuses.length ? resolvedBonuses : recordArray(input.bonuses)
  const stateRefs = recordArray(adjudication.state_refs)
  const selectedOutcome = stringValue(response?.outcome)
  const resultChanges = recordArray(response?.state_changes)
  const baseTarget = numberValue(response?.base_target)
  const formula = response ? rollFormula(response) : ''
  const resolvedDifficulty = response ? difficultySummary(response, input, t) : ''
  const ruleLabel = stringValue(rule.label) || stringValue(response?.label)

  return (
    <>
      <TurnDetailSection title={t('snapshot.ruleAudit.request')}>
        <p className="whitespace-pre-wrap font-medium text-[var(--nova-text)]">{stringValue(input.action)}</p>
        <InfoRows rows={[
          [t('snapshot.ruleAudit.intent'), stringValue(input.intent)],
          [t('chat.tool.detail.relevantState'), stringValue(input.state)],
          [t('chat.tool.detail.challenge'), stringValue(input.challenge)],
          [t('chat.tool.detail.cost'), stringValue(input.cost)],
        ]} />
      </TurnDetailSection>

      {response ? (
        <TurnDetailSection title={t('snapshot.ruleAudit.result')}>
          <div className="flex min-w-0 flex-wrap items-baseline justify-between gap-x-4 gap-y-1">
            <strong className={cn('text-sm font-semibold', outcomeTone(selectedOutcome))}>{localizedEnum(selectedOutcome, 'outcome', t)}</strong>
            {formula ? <code className="text-[11px] tabular-nums text-[var(--nova-text)]">{formula}</code> : null}
          </div>
          {stringValue(response.result) ? <p className="whitespace-pre-wrap text-[var(--nova-text)]">{stringValue(response.result)}</p> : null}
          <div className="flex flex-col gap-1">
            <InfoRows rows={[
              [t('snapshot.ruleAudit.difficulty'), resolvedDifficulty],
              [t('snapshot.field.base_target'), baseTarget !== undefined ? <TechnicalValue>{formatNumber(baseTarget)}</TechnicalValue> : null],
              [t('chat.tool.detail.rollMode'), localizedEnum(stringValue(response.roll_mode), 'rollModeValue', t)],
            ]} />
          </div>
        </TurnDetailSection>
      ) : null}

      <TurnDetailSection title={t('chat.tool.detail.rulingBasis')}>
        <InfoRows rows={[
          [t('snapshot.ruleAudit.reason'), stringValue(adjudication.reason)],
          [t('snapshot.ruleAudit.stakes'), stringValue(adjudication.stakes) || stringValue(response?.stakes)],
          [t('snapshot.ruleAudit.difficultyReason'), stringValue(adjudication.difficulty_reason)],
          [t('snapshot.ruleAudit.rollModeReason'), stringValue(adjudication.roll_mode_reason)],
          [t('chat.tool.detail.rule'), ruleLabel || stringValue(rule.template_id) ? (
            <>
              <span>{ruleLabel || t('chat.tool.detail.ruleCheck')}</span>
              {stringValue(rule.template_id) ? <TechnicalValue className="ml-1.5 text-[var(--nova-text-faint)]">{stringValue(rule.template_id)}</TechnicalValue> : null}
            </>
          ) : null],
          [t('chat.tool.detail.failurePolicy'), localizedEnum(stringValue(rule.failure_policy), 'failurePolicyValue', t)],
          [t('snapshot.ruleAudit.statePaths'), stateRefs.length ? (
            <div className="flex min-w-0 flex-wrap gap-x-2 gap-y-0.5">
              {stateRefs.map((ref, i) => (
                <TechnicalValue key={`${stringValue(ref.actor_id)}-${stringValue(ref.field_id)}-${i}`}>
                  {[stringValue(ref.actor_id), stringValue(ref.field_id)].filter(Boolean).join('.')}
                </TechnicalValue>
              ))}
            </div>
          ) : null],
          [t('snapshot.ruleAudit.bonuses'), bonuses.length ? <BonusList values={bonuses} t={t} /> : null],
        ]} />
      </TurnDetailSection>

      {Object.keys(outcomes).length ? (
        <TurnDetailSection title={t('chat.tool.detail.presetOutcomes')}>
          <div className="flex flex-col gap-1">
            {OUTCOMES.map((outcome) => {
              const selected = selectedOutcome === outcome
              return (
                <div key={outcome} className={cn('grid min-w-0 grid-cols-1 gap-x-3 gap-y-0.5 border-l-2 py-1 pl-2 sm:grid-cols-[7rem_minmax(0,1fr)]', selected ? (isPositiveOutcome(outcome) ? 'border-[var(--nova-success)]' : 'border-[var(--nova-danger)]') : 'border-transparent')}>
                  <span className={cn('font-medium', selected ? outcomeTone(outcome) : 'text-[var(--nova-text-faint)]')}>
                    {localizedEnum(outcome, 'outcome', t)}{selected ? ` · ${t('chat.tool.detail.selected')}` : ''}
                  </span>
                  <span className="min-w-0 whitespace-pre-wrap text-[var(--nova-text-muted)]">{stringValue(recordValue(outcomes[outcome]).result) || t('chat.tool.detail.none')}</span>
                </div>
              )
            })}
          </div>
        </TurnDetailSection>
      ) : null}

      {resultChanges.length ? <TurnDetailSection title={t('chat.tool.detail.stateChanges')}><StateChangeList values={resultChanges} t={t} /></TurnDetailSection> : null}
      {result.trim() && !response ? <TurnDetailSection title={t('chat.tool.detail.resultDetails')} tone="warning"><DetailPre className="text-[var(--nova-danger)]">{formatMaybeJSON(result)}</DetailPre></TurnDetailSection> : null}
    </>
  )
}

function renderSubmittedTurn({ input, result, t }: ToolDetailRenderProps): ReactNode {
  const receipt = parseRecord(result)
  const changes = recordArray(input.state_changes)
  const choices = stringArray(input.choices)
  const planUpdate = recordValue(input.plan_update)
  const hasModules = input.state_changes !== undefined || input.choices !== undefined || Object.keys(planUpdate).length > 0
  return (
    <>
      {receipt && receipt.ready !== true ? <SubmissionIssues receipt={receipt} t={t} /> : null}
      {receipt?.ready === true && !hasModules ? <p className="font-medium text-[var(--nova-success)]">{t('chat.tool.detail.ready')}</p> : null}
      {input.state_changes !== undefined ? <TurnDetailSection title={t('chat.tool.detail.stateChanges')} count={changes.length}><StateChangeList values={changes} t={t} empty={t('chat.tool.detail.none')} /></TurnDetailSection> : null}
      {input.choices !== undefined ? (
        <TurnDetailSection title={t('chat.tool.detail.choices')} count={choices.length}>
          {choices.length ? (
            <ol className="m-0 flex list-decimal flex-col gap-1 pl-5 marker:text-[var(--nova-text-faint)]">
              {choices.map((choice, i) => <li key={`${choice}-${i}`} className="pl-1 text-[var(--nova-text)]">{choice}</li>)}
            </ol>
          ) : <span className="text-[var(--nova-text-faint)]">{t('chat.tool.detail.none')}</span>}
        </TurnDetailSection>
      ) : null}
      {Object.keys(planUpdate).length ? <TurnDetailSection title={t('chat.tool.detail.planUpdate')}><PlanUpdateDetail value={planUpdate} t={t} /></TurnDetailSection> : null}
      {result.trim() && !receipt ? <TurnDetailSection title={t('chat.tool.detail.resultDetails')} tone="warning"><DetailPre className="text-[var(--nova-danger)]">{formatMaybeJSON(result)}</DetailPre></TurnDetailSection> : null}
    </>
  )
}

function SubmissionIssues({ receipt, t }: { receipt: Record<string, unknown>; t: TFunction }) {
  const sep = t('chat.tool.detail.listSeparator')
  const planDetail = recordValue(receipt.plan_update_detail)
  const retryModules = stringArray(receipt.retry_modules)
  const missingModules = stringArray(receipt.missing_modules)
  return (
    <TurnDetailSection title={t('chat.tool.detail.needsAttention')} tone="warning">
      <InfoRows rows={[
        ...Object.entries(recordValue(receipt.module_status)).map(([m, s]): [string, ReactNode] => [localizedEnum(m, 'module', t), localizedEnum(String(s), 'moduleStatus', t)]),
        [t('chat.tool.detail.retry'), retryModules.map(v => localizedEnum(v, 'module', t)).join(sep)],
        [t('chat.tool.detail.missingModules'), missingModules.map(v => localizedEnum(v, 'module', t)).join(sep)],
      ]} />
      {recordArray(receipt.diagnostics).map((d, i) => {
        const code = stringValue(d.code)
        return (
          <div key={`${code}-${i}`} className="flex min-w-0 flex-col gap-0.5 text-[var(--nova-danger)]">
            <span>{KNOWN_DIAGNOSTICS.has(code) ? t(`chat.tool.detail.diagnostic.${code}`) : t('chat.tool.detail.diagnostic.generic')}</span>
            {stringValue(d.path) ? <TechnicalValue className="text-[var(--nova-text-faint)]">{stringValue(d.path)}</TechnicalValue> : null}
          </div>
        )
      })}
      {receipt.diagnostics_truncated === true ? <p className="text-[var(--nova-warning)]">{t('chat.tool.detail.diagnosticsTruncated')}</p> : null}
      {Object.keys(planDetail).length ? (
        <div className="flex min-w-0 flex-col gap-1 border-l-2 border-[var(--nova-border)] pl-2">
          <InfoRows rows={[
            [t('chat.tool.detail.acceptedSections'), stringArray(planDetail.accepted_sections).join(sep)],
            [t('chat.tool.detail.rejectedSections'), stringArray(planDetail.rejected_sections).join(sep)],
            [t('chat.tool.detail.retrySections'), stringArray(planDetail.retry_sections).join(sep)],
          ]} />
          {planDetail.retained_draft === true ? <span>{t('chat.tool.detail.planDraftRetained')}</span> : null}
        </div>
      ) : null}
    </TurnDetailSection>
  )
}

function PlanUpdateDetail({ value, t }: { value: Record<string, unknown>; t: TFunction }) {
  const mode = stringValue(value.mode)
  const markdown = stringValue(value.markdown)
  const sections = recordArray(value.sections)
  return (
    <div className="flex min-w-0 flex-col gap-2">
      {mode ? <InfoRow label={t('chat.tool.detail.updateMode')}>{localizedEnum(mode, 'planMode', t)}</InfoRow> : null}
      {markdown ? <p className="whitespace-pre-wrap text-[var(--nova-text)]">{markdown}</p> : null}
      {sections.map((section, i) => (
        <div key={`${stringValue(section.heading)}-${i}`} className="flex min-w-0 flex-col gap-0.5">
          <TechnicalValue className="font-medium text-[var(--nova-text)]">{stringValue(section.heading) || `#${i + 1}`}</TechnicalValue>
          <p className="whitespace-pre-wrap">{stringValue(section.markdown)}</p>
        </div>
      ))}
      {!mode && !markdown && !sections.length ? <DetailPre>{formatValue(value)}</DetailPre> : null}
    </div>
  )
}

function StateChangeList({ values, t, empty }: { values: Record<string, unknown>[]; t: TFunction; empty?: string }) {
  if (!values.length) return empty ? <span className="text-[var(--nova-text-faint)]">{empty}</span> : null
  return (
    <div className="flex min-w-0 flex-col gap-1.5">
      {values.map((change, i) => {
        const op = stringValue(change.op) || (change.change !== undefined ? 'delta' : 'replace')
        const target = [stringValue(change.actor_id), stringValue(change.field_id), ...stringArray(change.subpath)].filter(Boolean).join('.') || stringValue(change.name)
        const val = change.value !== undefined ? (op === 'delta' ? signedValue(change.value) : formatValue(change.value)) : change.change !== undefined ? signedValue(change.change) : ''
        return (
          <div key={`${target}-${i}`} className="grid min-w-0 grid-cols-[4.5rem_minmax(0,1fr)] gap-x-2 gap-y-0.5">
            <span className="text-[11px] text-[var(--nova-text-faint)]">{localizedEnum(op, 'stateOperation', t)}</span>
            <div className="min-w-0">
              <DetailPre><TechnicalValue className="text-[var(--nova-text)]">{target || `#${i + 1}`}</TechnicalValue>{val ? ` = ${val}` : ''}</DetailPre>
              {stringValue(change.template_id) ? <div>{t('chat.tool.detail.template')}: <TechnicalValue>{stringValue(change.template_id)}</TechnicalValue></div> : null}
              {stringValue(change.role) ? <div>{t('chat.tool.detail.role')}: {stringValue(change.role)}</div> : null}
              {stringValue(change.description) ? <p className="whitespace-pre-wrap">{stringValue(change.description)}</p> : null}
              {change.initial_state !== undefined ? <DetailPre className="text-[var(--nova-text-muted)]">{formatValue(change.initial_state)}</DetailPre> : null}
              {stringValue(change.reason) ? <p className="whitespace-pre-wrap text-[var(--nova-text-faint)]">{stringValue(change.reason)}</p> : null}
            </div>
          </div>
        )
      })}
    </div>
  )
}

function BonusList({ values, t }: { values: Record<string, unknown>[]; t: TFunction }) {
  return (
    <div className="flex min-w-0 flex-col gap-1">
      {values.map((bonus, i) => {
        const source = [stringValue(bonus.actor_id), stringValue(bonus.field_id)].filter(Boolean).join('.')
        const reason = stringValue(bonus.kind) === 'story' && stringValue(bonus.reason) === 'Story-wide roll modifier.'
          ? t('chat.tool.detail.storyRollModifier') : stringValue(bonus.reason)
        return (
          <div key={`${stringValue(bonus.reason)}-${i}`} className="grid min-w-0 grid-cols-[2.5rem_minmax(0,1fr)] gap-x-2">
            <TechnicalValue className="text-right text-[var(--nova-text)]">{signedValue(bonus.value)}</TechnicalValue>
            <span className="min-w-0 break-words">{reason}{source ? <TechnicalValue className="ml-1.5 text-[var(--nova-text-faint)]">{source}</TechnicalValue> : null}</span>
          </div>
        )
      })}
    </div>
  )
}

function TurnDetailSection({ title, count, tone = 'normal', children }: { title: string; count?: number; tone?: 'normal' | 'warning'; children: ReactNode }) {
  return (
    <section className="flex min-w-0 flex-col gap-1.5">
      <h4 className={cn('flex items-baseline gap-1.5 text-[11px] font-medium tracking-wide', tone === 'warning' ? 'text-[var(--nova-warning)]' : 'text-[var(--nova-text-faint)]')}>
        <span>{title}</span>
        {count !== undefined ? <span className="font-mono font-normal tabular-nums">{count}</span> : null}
      </h4>
      <div className="flex min-w-0 flex-col gap-1.5">{children}</div>
    </section>
  )
}

function InfoRow({ label, children }: { label: string; children: ReactNode }) {
  return (
    <div className="grid min-w-0 grid-cols-1 gap-x-3 gap-y-0.5 sm:grid-cols-[7rem_minmax(0,1fr)]">
      <span className="text-[11px] text-[var(--nova-text-faint)]">{label}</span>
      <div className="min-w-0 whitespace-pre-wrap">{children}</div>
    </div>
  )
}

function InfoRows({ rows }: { rows: Array<[string, ReactNode]> }) {
  return <>{rows.map(([label, value]) => (value ? <InfoRow key={label} label={label}>{value}</InfoRow> : null))}</>
}

function TechnicalValue({ children, className }: { children: ReactNode; className?: string }) {
  return <code className={cn('font-mono text-[11px] [overflow-wrap:anywhere]', className)}>{children}</code>
}

function rollFormula(response: Record<string, unknown>) {
  const rolls = Array.isArray(response.rolls) ? response.rolls.map(String) : []
  const total = numberValue(response.total)
  const target = numberValue(response.target)
  if (!rolls.length || total === undefined || target === undefined) return ''
  const kept = numberValue(response.kept_roll)
  const bonus = numberValue(response.bonus_total)
  return `${stringValue(response.dice) || '1d20'} [${rolls.join(', ')}]${rolls.length > 1 && kept !== undefined ? ` → ${formatNumber(kept)}` : ''}${bonus === undefined ? '' : ` ${signedValue(bonus)}`} = ${formatNumber(total)} / ${formatNumber(target)}`
}

function difficultySummary(response: Record<string, unknown>, input: Record<string, unknown>, t: TFunction) {
  const requested = stringValue(response.requested_difficulty) || stringValue(input.difficulty)
  const effective = stringValue(response.difficulty) || requested
  if (!effective) return ''
  if (!requested || requested === effective) return localizedEnum(effective, 'difficulty', t)
  const shift = numberValue(response.difficulty_shift)
  return `${localizedEnum(requested, 'difficulty', t)} → ${localizedEnum(effective, 'difficulty', t)}${shift ? ` · ${t('chat.tool.detail.difficultyShift', { value: signedValue(shift) })}` : ''}`
}
