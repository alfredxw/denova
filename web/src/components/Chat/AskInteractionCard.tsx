import { ChevronLeft, ChevronRight, Loader2, MessageCircleQuestion } from 'lucide-react'
import { useTranslation } from 'react-i18next'
import { InlineErrorNotice } from '@/components/common/inline-error-notice'
import { Button } from '@/components/ui/button'
import { Collapsible, CollapsibleContent, CollapsibleTrigger } from '@/components/ui/collapsible'
import { Textarea } from '@/components/ui/textarea'
import type { AgentAskResolveAction } from '@/lib/agent-ask'
import type { AgentAskInteraction, AgentAskQuestion, AgentAskResolution, AskChatMessage, ToolCallChatMessage } from '@/lib/api'
import { errorMessage } from '@/lib/error-diagnostics'
import { toolPresentationKind } from '@/lib/tool-presentation'
import { ToolInspectorButton } from './ToolInspector'
import { useVirtualizedMessageState } from './VirtualizedMessageState'

export type AskResolveAction = AgentAskResolveAction
export type AskInteractionMessage = AskChatMessage | ToolCallChatMessage
export type AskInteractionResolver = (message: AskInteractionMessage, action: AskResolveAction) => Promise<AgentAskResolution>

interface AskDraft {
  selectedOptionIDs: string[]
  customInput: string
}

const emptyAskDraft = (): AskDraft => ({ selectedOptionIDs: [], customInput: '' })

export function AskInteractionCard({ message, onResolve }: { message: AskInteractionMessage; onResolve?: AskInteractionResolver }) {
  const { t } = useTranslation()
  const rawInteraction = message.ask || parseAskToolInput(message)
  const verification = rawInteraction?.verification
  const verificationLabels: Record<string, string> = {
    executed: t('chat.verification.executed'),
    not_executed: t('chat.verification.notExecuted'),
    unknown: t('chat.verification.unknown'),
  }
  const interaction = verification && rawInteraction ? {
    ...rawInteraction,
    allow_other: false,
    questions: rawInteraction.questions.map((q) => ({
      ...q, question: t('chat.verification.question'), recommended_option_id: undefined,
      options: q.options?.map((o) => ({ ...o, label: verificationLabels[o.id] || o.label, description: '' })),
    })),
  } : rawInteraction
  const title = t(verification ? 'chat.verification.title' : 'chat.ask.title')
  const slot = `ask:${interaction?.id}:${interaction?.status}`
  const [questionIndex, setQuestionIndex] = useVirtualizedMessageState(`${slot}:question`, 0)
  const [drafts, setDrafts] = useVirtualizedMessageState<Record<string, AskDraft>>(`${slot}:drafts`, () => Object.fromEntries((interaction?.questions || []).map((q) => [q.id, emptyAskDraft()])))
  const [localResolution, setLocalResolution] = useVirtualizedMessageState<AgentAskResolution | null>(`${slot}:resolution`, null)
  const [submitting, setSubmitting] = useVirtualizedMessageState(`${slot}:submitting`, false)
  const [error, setError] = useVirtualizedMessageState(`${slot}:error`, '')
  const [expanded, setExpanded] = useVirtualizedMessageState(`${slot}:expanded`, interaction?.status === 'pending')

  if (!interaction?.questions.length) return null

  const questions = interaction.questions
  const currentIndex = Math.min(questionIndex, questions.length - 1)
  const question = questions[currentIndex]
  const draft = drafts[question.id] || emptyAskDraft()
  const status = localResolution?.status || interaction.status
  const rawAnswers = localResolution?.answers || interaction.answers || []
  const resolvedAnswers = verification
    ? rawAnswers.map((a) => ({ ...a, question: t('chat.verification.question'), selected_options: a.selected_options?.map((o) => ({ ...o, label: verificationLabels[o.id] || o.label })) }))
    : rawAnswers
  const pending = status === 'pending'

  const updateDraft = (next: AskDraft) => { setDrafts((c) => ({ ...c, [question.id]: next })); setError('') }
  const chooseOption = (optionID: string, checked: boolean) => {
    const selectedOptionIDs = question.multi_select
      ? (checked ? Array.from(new Set([...draft.selectedOptionIDs, optionID])) : draft.selectedOptionIDs.filter((id) => id !== optionID))
      : (checked ? [optionID] : [])
    updateDraft({ ...draft, selectedOptionIDs })
  }
  const validateCurrent = () => { if (askDraftValid(question, draft)) return true; setError(t('chat.ask.answerRequired')); return false }

  const runResolve = async (action: AskResolveAction, failKey: string) => {
    if (!onResolve || submitting) return
    setSubmitting(true); setError('')
    try {
      const resolution = await onResolve(message, action)
      setLocalResolution(resolution)
      setExpanded(action.status === 'answered' && resolution.status === 'pending')
      if (action.status === 'answered' && resolution.status === 'pending') setError(t('chat.verification.stillPending'))
    } catch (err) {
      setError(errorMessage(err, t(failKey)))
    } finally {
      setSubmitting(false)
    }
  }

  const submit = async () => {
    if (!onResolve || submitting || !validateCurrent()) return
    const invalidIndex = questions.findIndex((item) => !askDraftValid(item, drafts[item.id] || emptyAskDraft()))
    if (invalidIndex >= 0) { setQuestionIndex(invalidIndex); setError(t('chat.ask.answerRequired')); return }
    await runResolve({
      status: 'answered',
      answers: questions.map((item) => {
        const d = drafts[item.id] || emptyAskDraft()
        return {
          question_id: item.id,
          ...(item.options?.length ? { selected_option_ids: d.selectedOptionIDs } : {}),
          ...(!item.options?.length || d.selectedOptionIDs.includes('other') ? { custom_input: d.customInput.trim() } : {}),
        }
      }),
    }, 'chat.ask.submitFailed')
  }

  return (
    <div className="flex justify-start">
      <Collapsible className="w-full" open={pending || expanded} onOpenChange={setExpanded}>
        <section className="w-full overflow-hidden rounded-lg border border-[var(--nova-border)] bg-[var(--nova-surface)] text-xs shadow-[var(--nova-shadow)]" aria-label={title}>
          <header className="flex min-w-0 items-center transition-colors hover:bg-[var(--nova-hover)]">
            <CollapsibleTrigger asChild disabled={pending}>
              <button type="button" className={`flex min-h-11 min-w-0 flex-1 items-center gap-2 px-3 py-2.5 text-left ${pending ? 'cursor-default' : 'cursor-pointer'}`}>
                <span className="flex h-7 w-7 shrink-0 items-center justify-center rounded-md border border-[var(--nova-border)] bg-[var(--nova-surface-2)] text-[var(--nova-text-muted)]">
                  <MessageCircleQuestion className="h-4 w-4" />
                </span>
                <span className="min-w-0 flex-1 font-medium text-[var(--nova-text)]">{title}</span>
                <span className="shrink-0 rounded-full border border-[var(--nova-border)] bg-[var(--nova-surface-2)] px-2 py-0.5 text-[11px] text-[var(--nova-text-faint)]">
                  {t(pending ? 'chat.ask.waiting' : status === 'answered' ? 'chat.ask.answered' : 'chat.ask.cancelled')}
                </span>
                {!pending && <ChevronRight className={`h-3.5 w-3.5 shrink-0 text-[var(--nova-text-faint)] transition-transform ${expanded ? 'rotate-90' : ''}`} />}
              </button>
            </CollapsibleTrigger>
            {(pending || expanded) && <ToolInspectorButton className="mr-2" />}
          </header>

          <CollapsibleContent>
            {pending ? (
              <div className="border-t border-[var(--nova-border)] bg-[var(--nova-surface-2)] px-3 py-3">
                {verification && (
                  <div className="mb-3 grid min-w-0 gap-2">
                    <p className="m-0 leading-5 text-[var(--nova-text-muted)]">{t('chat.verification.description')}</p>
                    <code className="break-all text-[var(--nova-text)]">{verification.tool}</code>
                    <pre className="max-h-48 overflow-auto whitespace-pre-wrap break-all rounded-md border border-[var(--nova-border)] bg-[var(--nova-surface)] p-2 text-[11px]">{JSON.stringify(verification.arguments, null, 2)}</pre>
                  </div>
                )}
                {questions.length > 1 && <div className="mb-2 text-[11px] text-[var(--nova-text-faint)]">{t('chat.ask.progress', { current: currentIndex + 1, total: questions.length })}</div>}
                <fieldset disabled={submitting} className="m-0 min-w-0 border-0 p-0">
                  <legend className="mb-2 block text-sm font-medium leading-5 text-[var(--nova-text)]">{question.question}</legend>
                  {question.options?.length ? (
                    <div className="grid gap-2">
                      {[...question.options, ...(interaction.allow_other === false ? [] : [{ id: 'other', label: t('chat.ask.other') }])].map((option) => {
                        const checked = draft.selectedOptionIDs.includes(option.id)
                        return (
                          <label key={option.id} className={`flex cursor-pointer items-start gap-2 rounded-md border px-2.5 py-2 transition-colors ${checked ? 'border-[var(--nova-text-muted)] bg-[var(--nova-hover)]' : 'border-[var(--nova-border)] bg-[var(--nova-surface)] hover:bg-[var(--nova-hover)]'}`}>
                            <input type={question.multi_select ? 'checkbox' : 'radio'} name={`ask-${interaction.id}-${question.id}`} checked={checked} onChange={(e) => chooseOption(option.id, e.target.checked)} className="mt-0.5 size-4 shrink-0 accent-[var(--nova-accent)]" />
                            <span className="min-w-0 flex-1">
                              <span className="flex flex-wrap items-center gap-1.5 text-[var(--nova-text)]">
                                {option.label}
                                {option.id === question.recommended_option_id && <span className="rounded-full bg-[var(--nova-hover)] px-1.5 py-0.5 text-[10px] text-[var(--nova-text-muted)]">{t('chat.ask.recommended')}</span>}
                              </span>
                              {'description' in option && option.description && <span className="mt-0.5 block leading-4 text-[var(--nova-text-faint)]">{option.description}</span>}
                            </span>
                          </label>
                        )
                      })}
                    </div>
                  ) : null}
                  {(!question.options?.length || draft.selectedOptionIDs.includes('other')) && (
                    <Textarea value={draft.customInput} onChange={(e) => updateDraft({ ...draft, customInput: e.target.value })} placeholder={question.options?.length ? t('chat.ask.otherPlaceholder') : t('chat.ask.freePlaceholder')} aria-label={question.options?.length ? t('chat.ask.other') : question.question} className="mt-2 min-h-20 resize-y bg-[var(--nova-surface)] text-sm" />
                  )}
                </fieldset>
                {error && <InlineErrorNotice message={error} />}
                <div className="mt-3 flex flex-wrap items-center justify-between gap-2">
                  <Button type="button" size="sm" variant="ghost" disabled={!onResolve || submitting} onClick={() => void runResolve({ status: 'cancelled', ...(verification ? { reason: 'task_aborted' as const } : {}) }, 'chat.ask.cancelFailed')}>
                    {t(verification ? 'chat.runtime.abort' : 'chat.ask.cancel')}
                  </Button>
                  <div className="flex items-center gap-2">
                    {currentIndex > 0 && <Button type="button" size="sm" variant="outline" disabled={submitting} onClick={() => { setQuestionIndex(currentIndex - 1); setError('') }}><ChevronLeft className="h-3.5 w-3.5" />{t('chat.ask.back')}</Button>}
                    {currentIndex < questions.length - 1 ? (
                      <Button type="button" size="sm" disabled={submitting} onClick={() => { if (validateCurrent()) setQuestionIndex(currentIndex + 1) }}>{t('chat.ask.next')}<ChevronRight className="h-3.5 w-3.5" /></Button>
                    ) : (
                      <Button type="button" size="sm" disabled={!onResolve || submitting} onClick={() => void submit()}>{submitting && <Loader2 className="h-3.5 w-3.5 animate-spin" />}{t(submitting ? 'chat.ask.submitting' : 'chat.ask.submit')}</Button>
                    )}
                  </div>
                </div>
              </div>
            ) : (
              <div className="grid gap-2 border-t border-[var(--nova-border)] bg-[var(--nova-surface-2)] px-3 py-3">
                {status === 'answered' ? resolvedAnswers.map((answer) => {
                  const summary = verification
                    ? answer.selected_options?.map((o) => verificationLabels[o.id] || o.label).join(' · ')
                    : [...(answer.selected_options || []).map((o) => o.id === 'other' ? t('chat.ask.other') : o.label), ...(answer.custom_input ? [answer.custom_input] : [])].join(' · ')
                  return (
                    <div key={answer.question_id} className="rounded-md border border-[var(--nova-border)] bg-[var(--nova-surface)] px-2.5 py-2">
                      <div className="text-[var(--nova-text-faint)]">{verification ? t('chat.verification.question') : answer.question}</div>
                      <div className="mt-1 text-[var(--nova-text)]">{summary}</div>
                    </div>
                  )
                }) : <div className="text-[var(--nova-text-muted)]">{t('chat.ask.cancelledDescription')}</div>}
              </div>
            )}
          </CollapsibleContent>
        </section>
      </Collapsible>
    </div>
  )
}

function askDraftValid(question: AgentAskQuestion, draft: AskDraft) {
  if (!question.options?.length) return Boolean(draft.customInput.trim())
  if (!draft.selectedOptionIDs.length || (!question.multi_select && draft.selectedOptionIDs.length !== 1)) return false
  return !draft.selectedOptionIDs.includes('other') || Boolean(draft.customInput.trim())
}

function parseAskToolInput(message: AskInteractionMessage): AgentAskInteraction | undefined {
  if (message.role !== 'tool_call' || toolPresentationKind(message, 'call') !== 'interaction' || !message.id) return undefined
  try {
    const input = JSON.parse(message.args || '') as { questions?: unknown }
    if (!Array.isArray(input.questions)) return undefined
    const questions = input.questions.flatMap((value): AgentAskQuestion[] => {
      if (!value || typeof value !== 'object' || Array.isArray(value)) return []
      const raw = value as Record<string, unknown>
      const id = typeof raw.id === 'string' ? raw.id.trim() : ''
      const question = typeof raw.prompt === 'string' ? raw.prompt.trim() : ''
      if (!id || !question) return []
      const options = Array.isArray(raw.options) ? raw.options.flatMap((opt) => {
        if (!opt || typeof opt !== 'object' || Array.isArray(opt)) return []
        const item = opt as Record<string, unknown>
        const optID = typeof item.value === 'string' ? item.value.trim() : ''
        const label = typeof item.label === 'string' ? item.label.trim() : ''
        return optID && label ? [{ id: optID, label, ...(typeof item.description === 'string' && item.description.trim() ? { description: item.description.trim() } : {}), recommended: item.recommended === true }] : []
      }) : []
      const recommended = options.find((o) => o.recommended)?.id
      return [{ id, question, ...(options.length ? { options: options.map(({ recommended: _, ...o }) => o) } : {}), ...(raw.multiple === true ? { multi_select: true } : {}), ...(recommended ? { recommended_option_id: recommended } : {}) }]
    })
    return questions.length ? { schema: 'ask.pending.v1', id: message.id, tool_call_id: message.id, agent_kind: message.agent_kind || 'ide', status: 'pending', questions } : undefined
  } catch { return undefined }
}
