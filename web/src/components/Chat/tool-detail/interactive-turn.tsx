import type { ReactNode } from 'react'
import type { TFunction } from 'i18next'
import { cn } from '@/lib/utils'
import { DetailPre, formatMaybeJSON, formatValue, inlinePreview, numberValue, parseRecord, recordArray, recordValue, stringArray, stringValue, type ToolDetailAdapter, type ToolDetailRenderProps } from './shared'

const OUTCOMES = ['critical_success', 'success', 'failure', 'critical_failure'] as const
const KNOWN_DIAGNOSTICS = new Set([
  'invalid_json', 'invalid_top_level', 'invalid_module', 'choice_count_mismatch', 'duplicate_choice', 'empty_choice',
  'story_context_required', 'initial_state_incomplete', 'invalid_plan_update_mode', 'invalid_choice_count_config', 'choice_too_large', 'too_many_choices',
])

export const interactiveTurnToolDetailAdapters: Record<string, ToolDetailAdapter> = {
  prepare_interactive_turn: { layout: 'unified', render: renderPreparedTurn, summarize: summarizePreparedTurn },
  submit_interactive_turn: { layout: 'unified', render: renderSubmittedTurn, summarize: summarizeSubmittedTurn },
}

const enumLabel = (value: string, group: string, t: TFunction) => (value ? t(`chat.tool.detail.${group}.${value}`, { defaultValue: value }) : '')
const isPositive = (v: string) => v === 'success' || v === 'critical_success'
const outcomeTone = (v: string) => (isPositive(v) ? 'text-[var(--nova-success)]' : v === 'failure' || v === 'critical_failure' ? 'text-[var(--nova-danger)]' : 'text-[var(--nova-text)]')
const fmtNum = (v: number) => (Number.isInteger(v) ? String(v) : String(Number(v.toFixed(2))))
const signedVal = (v: unknown) => { const n = typeof v === 'number' ? v : Number(v); return !Number.isFinite(n) ? String(v ?? '') : n > 0 ? `+${fmtNum(n)}` : fmtNum(n) }

function summarizePreparedTurn({ input, result, t }: ToolDetailRenderProps): string {
  const res = parseRecord(result) || {}
  const outcome = stringValue(res.outcome)
  const consequence = stringValue(res.result)
  const total = numberValue(res.total)
  const target = numberValue(res.target)
  if (outcome && consequence) return `${enumLabel(outcome, 'outcome', t)} · ${inlinePreview(consequence, 96)}`
  if (outcome && total !== undefined && target !== undefined) return `${enumLabel(outcome, 'outcome', t)} · ${fmtNum(total)} / ${fmtNum(target)}`
  const label = stringValue(res.label) || stringValue(recordValue(input.rule).label) || t('chat.tool.detail.ruleCheck')
  const diff = stringValue(input.difficulty)
  return [label, diff ? enumLabel(diff, 'difficulty', t) : ''].filter(Boolean).join(' · ')
}

function summarizeSubmittedTurn({ input, result, t }: ToolDetailRenderProps): string {
  const receipt = parseRecord(result)
  return [
    !receipt ? t('chat.tool.detail.turnSubmission') : receipt.ready === true ? t('chat.tool.detail.turnSubmitted') : t('chat.tool.detail.notReady'),
    input.state_changes === undefined ? '' : t('chat.tool.detail.stateChangeCount', { count: recordArray(input.state_changes).length }),
    input.choices === undefined ? '' : t('chat.tool.detail.choiceCount', { count: stringArray(input.choices).length }),
    Object.keys(recordValue(input.plan_update)).length ? t('chat.tool.detail.planUpdated') : '',
  ].filter(Boolean).join(' · ')
}

function renderPreparedTurn({ input, result, t }: ToolDetailRenderProps): ReactNode {
  const res = parseRecord(result)
  const adj = recordValue(input.adjudication)
  const rule = recordValue(input.rule)
  const outcomes = recordValue(input.outcomes)
  const bonuses = (res ? recordArray(res.bonus_details) : []).length ? recordArray(res!.bonus_details) : recordArray(input.bonuses)
  const stateRefs = recordArray(adj.state_refs)
  const selectedOutcome = stringValue(res?.outcome)
  const resultChanges = recordArray(res?.state_changes)
  const baseTarget = numberValue(res?.base_target)
  const formula = res ? rollFormula(res) : ''
  const ruleLabel = stringValue(rule.label) || stringValue(res?.label)

  return (
    <>
      <TurnSection title={t('snapshot.ruleAudit.request')}>
        <p className="whitespace-pre-wrap font-medium text-[var(--nova-text)]">{stringValue(input.action)}</p>
        <InfoRows rows={[[t('snapshot.ruleAudit.intent'), stringValue(input.intent)], [t('chat.tool.detail.relevantState'), stringValue(input.state)], [t('chat.tool.detail.challenge'), stringValue(input.challenge)], [t('chat.tool.detail.cost'), stringValue(input.cost)]]} />
      </TurnSection>
      {res && (
        <TurnSection title={t('snapshot.ruleAudit.result')}>
          <div className="flex min-w-0 flex-wrap items-baseline justify-between gap-x-4 gap-y-1">
            <strong className={cn('text-sm font-semibold', outcomeTone(selectedOutcome))}>{enumLabel(selectedOutcome, 'outcome', t)}</strong>
            {formula && <code className="text-[11px] tabular-nums text-[var(--nova-text)]">{formula}</code>}
          </div>
          {stringValue(res.result) && <p className="whitespace-pre-wrap text-[var(--nova-text)]">{stringValue(res.result)}</p>}
          <div className="flex flex-col gap-1">
            <InfoRows rows={[
              [t('snapshot.ruleAudit.difficulty'), difficultySummary(res, input, t)],
              [t('snapshot.field.base_target'), baseTarget !== undefined ? <TechCode>{fmtNum(baseTarget)}</TechCode> : null],
              [t('chat.tool.detail.rollMode'), enumLabel(stringValue(res.roll_mode), 'rollModeValue', t)],
            ]} />
          </div>
        </TurnSection>
      )}
      <TurnSection title={t('chat.tool.detail.rulingBasis')}>
        <InfoRows rows={[
          [t('snapshot.ruleAudit.reason'), stringValue(adj.reason)],
          [t('snapshot.ruleAudit.stakes'), stringValue(adj.stakes) || stringValue(res?.stakes)],
          [t('snapshot.ruleAudit.difficultyReason'), stringValue(adj.difficulty_reason)],
          [t('snapshot.ruleAudit.rollModeReason'), stringValue(adj.roll_mode_reason)],
          [t('chat.tool.detail.rule'), ruleLabel || stringValue(rule.template_id) ? <><span>{ruleLabel || t('chat.tool.detail.ruleCheck')}</span>{stringValue(rule.template_id) && <TechCode className="ml-1.5 text-[var(--nova-text-faint)]">{stringValue(rule.template_id)}</TechCode>}</> : null],
          [t('chat.tool.detail.failurePolicy'), enumLabel(stringValue(rule.failure_policy), 'failurePolicyValue', t)],
          [t('snapshot.ruleAudit.statePaths'), stateRefs.length ? <div className="flex min-w-0 flex-wrap gap-x-2 gap-y-0.5">{stateRefs.map((r, i) => <TechCode key={`${stringValue(r.actor_id)}-${stringValue(r.field_id)}-${i}`}>{[stringValue(r.actor_id), stringValue(r.field_id)].filter(Boolean).join('.')}</TechCode>)}</div> : null],
          [t('snapshot.ruleAudit.bonuses'), bonuses.length ? (
            <div className="flex min-w-0 flex-col gap-1">
              {bonuses.map((b, i) => {
                const src = [stringValue(b.actor_id), stringValue(b.field_id)].filter(Boolean).join('.')
                const reason = stringValue(b.kind) === 'story' && stringValue(b.reason) === 'Story-wide roll modifier.' ? t('chat.tool.detail.storyRollModifier') : stringValue(b.reason)
                return <div key={`${reason}-${i}`} className="grid min-w-0 grid-cols-[2.5rem_minmax(0,1fr)] gap-x-2"><TechCode className="text-right text-[var(--nova-text)]">{signedVal(b.value)}</TechCode><span className="min-w-0 break-words">{reason}{src && <TechCode className="ml-1.5 text-[var(--nova-text-faint)]">{src}</TechCode>}</span></div>
              })}
            </div>
          ) : null],
        ]} />
      </TurnSection>
      {Object.keys(outcomes).length > 0 && (
        <TurnSection title={t('chat.tool.detail.presetOutcomes')}>
          <div className="flex flex-col gap-1">
            {OUTCOMES.map((outcome) => {
              const sel = selectedOutcome === outcome
              return (
                <div key={outcome} className={cn('grid min-w-0 grid-cols-1 gap-x-3 gap-y-0.5 border-l-2 py-1 pl-2 sm:grid-cols-[7rem_minmax(0,1fr)]', sel ? (isPositive(outcome) ? 'border-[var(--nova-success)]' : 'border-[var(--nova-danger)]') : 'border-transparent')}>
                  <span className={cn('font-medium', sel ? outcomeTone(outcome) : 'text-[var(--nova-text-faint)]')}>{enumLabel(outcome, 'outcome', t)}{sel ? ` · ${t('chat.tool.detail.selected')}` : ''}</span>
                  <span className="min-w-0 whitespace-pre-wrap text-[var(--nova-text-muted)]">{stringValue(recordValue(outcomes[outcome]).result) || t('chat.tool.detail.none')}</span>
                </div>
              )
            })}
          </div>
        </TurnSection>
      )}
      {resultChanges.length > 0 && <TurnSection title={t('chat.tool.detail.stateChanges')}><StateChangeList values={resultChanges} t={t} /></TurnSection>}
      {result.trim() && !res && <TurnSection title={t('chat.tool.detail.resultDetails')} tone="warning"><DetailPre className="text-[var(--nova-danger)]">{formatMaybeJSON(result)}</DetailPre></TurnSection>}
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
      {receipt && receipt.ready !== true && <SubmissionIssues receipt={receipt} t={t} />}
      {receipt?.ready === true && !hasModules && <p className="font-medium text-[var(--nova-success)]">{t('chat.tool.detail.ready')}</p>}
      {input.state_changes !== undefined && <TurnSection title={t('chat.tool.detail.stateChanges')} count={changes.length}><StateChangeList values={changes} t={t} empty={t('chat.tool.detail.none')} /></TurnSection>}
      {input.choices !== undefined && (
        <TurnSection title={t('chat.tool.detail.choices')} count={choices.length}>
          {choices.length
            ? <ol className="m-0 flex list-decimal flex-col gap-1 pl-5 marker:text-[var(--nova-text-faint)]">{choices.map((c, i) => <li key={`${c}-${i}`} className="pl-1 text-[var(--nova-text)]">{c}</li>)}</ol>
            : <span className="text-[var(--nova-text-faint)]">{t('chat.tool.detail.none')}</span>}
        </TurnSection>
      )}
      {Object.keys(planUpdate).length > 0 && (
        <TurnSection title={t('chat.tool.detail.planUpdate')}>
          {(() => {
            const mode = stringValue(planUpdate.mode), markdown = stringValue(planUpdate.markdown), sections = recordArray(planUpdate.sections)
            return (
              <div className="flex min-w-0 flex-col gap-2">
                {mode && <InfoRows rows={[[t('chat.tool.detail.updateMode'), enumLabel(mode, 'planMode', t)]]} />}
                {markdown && <p className="whitespace-pre-wrap text-[var(--nova-text)]">{markdown}</p>}
                {sections.map((s, i) => <div key={`${stringValue(s.heading)}-${i}`} className="flex min-w-0 flex-col gap-0.5"><TechCode className="font-medium text-[var(--nova-text)]">{stringValue(s.heading) || `#${i + 1}`}</TechCode><p className="whitespace-pre-wrap">{stringValue(s.markdown)}</p></div>)}
                {!mode && !markdown && !sections.length && <DetailPre>{formatValue(planUpdate)}</DetailPre>}
              </div>
            )
          })()}
        </TurnSection>
      )}
      {result.trim() && !receipt && <TurnSection title={t('chat.tool.detail.resultDetails')} tone="warning"><DetailPre className="text-[var(--nova-danger)]">{formatMaybeJSON(result)}</DetailPre></TurnSection>}
    </>
  )
}

function SubmissionIssues({ receipt, t }: { receipt: Record<string, unknown>; t: TFunction }) {
  const sep = t('chat.tool.detail.listSeparator')
  const planDetail = recordValue(receipt.plan_update_detail)
  return (
    <TurnSection title={t('chat.tool.detail.needsAttention')} tone="warning">
      <InfoRows rows={[
        ...Object.entries(recordValue(receipt.module_status)).map(([m, s]): [string, ReactNode] => [enumLabel(m, 'module', t), enumLabel(String(s), 'moduleStatus', t)]),
        [t('chat.tool.detail.retry'), stringArray(receipt.retry_modules).map((v) => enumLabel(v, 'module', t)).join(sep)],
        [t('chat.tool.detail.missingModules'), stringArray(receipt.missing_modules).map((v) => enumLabel(v, 'module', t)).join(sep)],
      ]} />
      {recordArray(receipt.diagnostics).map((d, i) => {
        const code = stringValue(d.code)
        return (
          <div key={`${code}-${i}`} className="flex min-w-0 flex-col gap-0.5 text-[var(--nova-danger)]">
            <span>{KNOWN_DIAGNOSTICS.has(code) ? t(`chat.tool.detail.diagnostic.${code}`) : t('chat.tool.detail.diagnostic.generic')}</span>
            {stringValue(d.path) && <TechCode className="text-[var(--nova-text-faint)]">{stringValue(d.path)}</TechCode>}
          </div>
        )
      })}
      {receipt.diagnostics_truncated === true && <p className="text-[var(--nova-warning)]">{t('chat.tool.detail.diagnosticsTruncated')}</p>}
      {Object.keys(planDetail).length > 0 && (
        <div className="flex min-w-0 flex-col gap-1 border-l-2 border-[var(--nova-border)] pl-2">
          <InfoRows rows={[[t('chat.tool.detail.acceptedSections'), stringArray(planDetail.accepted_sections).join(sep)], [t('chat.tool.detail.rejectedSections'), stringArray(planDetail.rejected_sections).join(sep)], [t('chat.tool.detail.retrySections'), stringArray(planDetail.retry_sections).join(sep)]]} />
          {planDetail.retained_draft === true && <span>{t('chat.tool.detail.planDraftRetained')}</span>}
        </div>
      )}
    </TurnSection>
  )
}

function StateChangeList({ values, t, empty }: { values: Record<string, unknown>[]; t: TFunction; empty?: string }) {
  if (!values.length) return empty ? <span className="text-[var(--nova-text-faint)]">{empty}</span> : null
  return (
    <div className="flex min-w-0 flex-col gap-1.5">
      {values.map((c, i) => {
        const op = stringValue(c.op) || (c.change !== undefined ? 'delta' : 'replace')
        const target = [stringValue(c.actor_id), stringValue(c.field_id), ...stringArray(c.subpath)].filter(Boolean).join('.') || stringValue(c.name)
        const val = c.value !== undefined ? (op === 'delta' ? signedVal(c.value) : formatValue(c.value)) : c.change !== undefined ? signedVal(c.change) : ''
        return (
          <div key={`${target}-${i}`} className="grid min-w-0 grid-cols-[4.5rem_minmax(0,1fr)] gap-x-2 gap-y-0.5">
            <span className="text-[11px] text-[var(--nova-text-faint)]">{enumLabel(op, 'stateOperation', t)}</span>
            <div className="min-w-0">
              <DetailPre><TechCode className="text-[var(--nova-text)]">{target || `#${i + 1}`}</TechCode>{val ? ` = ${val}` : ''}</DetailPre>
              {stringValue(c.template_id) && <div>{t('chat.tool.detail.template')}: <TechCode>{stringValue(c.template_id)}</TechCode></div>}
              {stringValue(c.role) && <div>{t('chat.tool.detail.role')}: {stringValue(c.role)}</div>}
              {stringValue(c.description) && <p className="whitespace-pre-wrap">{stringValue(c.description)}</p>}
              {c.initial_state !== undefined && <DetailPre className="text-[var(--nova-text-muted)]">{formatValue(c.initial_state)}</DetailPre>}
              {stringValue(c.reason) && <p className="whitespace-pre-wrap text-[var(--nova-text-faint)]">{stringValue(c.reason)}</p>}
            </div>
          </div>
        )
      })}
    </div>
  )
}

const TurnSection = ({ title, count, tone = 'normal', children }: { title: string; count?: number; tone?: 'normal' | 'warning'; children: ReactNode }) => (
  <section className="flex min-w-0 flex-col gap-1.5">
    <h4 className={cn('flex items-baseline gap-1.5 text-[11px] font-medium tracking-wide', tone === 'warning' ? 'text-[var(--nova-warning)]' : 'text-[var(--nova-text-faint)]')}>
      <span>{title}</span>{count !== undefined && <span className="font-mono font-normal tabular-nums">{count}</span>}
    </h4>
    <div className="flex min-w-0 flex-col gap-1.5">{children}</div>
  </section>
)

const InfoRows = ({ rows }: { rows: Array<[string, ReactNode]> }) => (
  <>{rows.map(([label, value]) => value ? (
    <div key={label} className="grid min-w-0 grid-cols-1 gap-x-3 gap-y-0.5 sm:grid-cols-[7rem_minmax(0,1fr)]">
      <span className="text-[11px] text-[var(--nova-text-faint)]">{label}</span>
      <div className="min-w-0 whitespace-pre-wrap">{value}</div>
    </div>
  ) : null)}</>
)

const TechCode = ({ children, className }: { children: ReactNode; className?: string }) => (
  <code className={cn('font-mono text-[11px] [overflow-wrap:anywhere]', className)}>{children}</code>
)

function rollFormula(res: Record<string, unknown>) {
  const rolls = Array.isArray(res.rolls) ? res.rolls.map(String) : []
  const total = numberValue(res.total), target = numberValue(res.target)
  if (!rolls.length || total === undefined || target === undefined) return ''
  const kept = numberValue(res.kept_roll), bonus = numberValue(res.bonus_total)
  return `${stringValue(res.dice) || '1d20'} [${rolls.join(', ')}]${rolls.length > 1 && kept !== undefined ? ` → ${fmtNum(kept)}` : ''}${bonus === undefined ? '' : ` ${signedVal(bonus)}`} = ${fmtNum(total)} / ${fmtNum(target)}`
}

function difficultySummary(res: Record<string, unknown>, input: Record<string, unknown>, t: TFunction) {
  const req = stringValue(res.requested_difficulty) || stringValue(input.difficulty)
  const eff = stringValue(res.difficulty) || req
  if (!eff) return ''
  if (!req || req === eff) return enumLabel(eff, 'difficulty', t)
  const shift = numberValue(res.difficulty_shift)
  return `${enumLabel(req, 'difficulty', t)} → ${enumLabel(eff, 'difficulty', t)}${shift ? ` · ${t('chat.tool.detail.difficultyShift', { value: signedVal(shift) })}` : ''}`
}
