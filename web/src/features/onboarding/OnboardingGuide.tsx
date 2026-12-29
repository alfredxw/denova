import { useCallback, useEffect, useMemo, useState, type CSSProperties } from 'react'
import { Check, ChevronRight, Compass, Loader2, X } from 'lucide-react'
import { useTranslation } from 'react-i18next'
import { Button } from '@/components/ui/button'
import { useConversationState } from '@/features/agent-chat/conversation-state-store'
import { fetchSettings } from '@/features/settings/api'
import { hasUsableLanguageModel } from '@/features/settings/model-profiles'
import { GLOBAL_SETTINGS_TARGET, subscribeSettingsTarget } from '@/features/settings/query'
import { hasCompletedAgentTurn } from '@/lib/agent-message-view'
import type { AgentUIMessage } from '@/lib/agent-ui'
import type { RightPanel, WorkspaceMode } from '@/stores/workspace-store'
import { ONBOARDING_OPEN_EVENT } from './events'

type CoreStepId = 'model' | 'book' | 'agent'
export type OnboardingNavigationTarget = 'settings-model' | 'books' | 'writing' | 'writing-agent' | 'interactive' | 'lore' | 'teller' | 'versions' | 'skills' | 'agents' | 'automations'

interface OnboardingGuideProps {
  /** Startup data must settle before an empty workspace can trigger onboarding. */
  workspaceReady: boolean; mode: WorkspaceMode; rightPanel: RightPanel; settingsOpen: boolean
  workspace: string; booksCount: number; currentBookName: string
  conversationKey?: string
  messages?: AgentUIMessage[]; isStreaming?: boolean
  onNavigate: (target: OnboardingNavigationTarget, prompt?: string) => void
}
interface StoredState { version: 1; skipped?: boolean; completed?: boolean }
interface AnchorRect { top: number; left: number; width: number; height: number }

const STORAGE_KEY = 'nova:onboarding:v1'
const TOUR_STEPS: ReadonlyArray<{ id: string; anchor?: string; target?: OnboardingNavigationTarget }> = [
  { id: 'settings', target: 'settings-model' }, { id: 'books' }, { id: 'writing' }, { id: 'agent', target: 'writing-agent' },
  { id: 'interactive', anchor: 'activity-story' }, { id: 'lore' }, { id: 'teller' }, { id: 'versions' }, { id: 'skills' }, { id: 'agents' }, { id: 'automations' },
]
const CORE_STEPS: Record<CoreStepId, { index: number; target: OnboardingNavigationTarget; anchorId: string }> = {
  model: { index: 1, target: 'settings-model', anchorId: 'settings' }, book: { index: 2, target: 'books', anchorId: 'books' }, agent: { index: 3, target: 'writing-agent', anchorId: 'agent' },
}
const firstCoreStep = (modelReady: boolean, workspace: string): CoreStepId => !modelReady ? 'model' : !workspace ? 'book' : 'agent'
const resolveAnchor = (id: string, fallback: string | undefined, mode: WorkspaceMode, rightPanel: RightPanel, settingsOpen: boolean) =>
  id === 'settings' ? (settingsOpen ? 'settings-model' : 'activity-settings')
    : id === 'books' ? (mode === 'books' ? 'books-create' : 'activity-books')
      : id === 'agent' ? (mode === 'ide' && rightPanel === 'ai' ? 'agent-input' : 'activity-writing') : fallback ?? `activity-${id}`

const readStored = (): StoredState => {
  try { const p = typeof window !== 'undefined' ? JSON.parse(window.localStorage.getItem(STORAGE_KEY) || '{}') as Partial<StoredState> : {}; return { version: 1, skipped: p.skipped === true, completed: p.completed === true } }
  catch { return { version: 1 } }
}
function measureAnchor(anchor: string): AnchorRect | null {
  if (window.matchMedia('(max-width: 767px)').matches) return null
  for (const el of document.querySelectorAll<HTMLElement>(`[data-onboarding-anchor="${anchor}"]`)) {
    const { top, left, width, height } = el.getBoundingClientRect()
    if (width > 0 && height > 0) return { top, left, width, height }
  }
  return null
}
function anchoredCardStyle(rect: AnchorRect | null): CSSProperties | undefined {
  if (!rect || typeof window === 'undefined') return undefined
  const width = Math.min(360, window.innerWidth - 24), left = Math.min(window.innerWidth - width - 12, Math.max(12, rect.left)), below = rect.top + rect.height + 14
  return { top: below + 190 < window.innerHeight ? below : Math.max(12, rect.top - 204), left, width }
}

export function OnboardingGuide({ mode, rightPanel, settingsOpen, workspace, workspaceReady, booksCount, currentBookName, conversationKey, messages, isStreaming, onNavigate }: OnboardingGuideProps) {
  const { t } = useTranslation()
  const [stored, setStored] = useState<StoredState>(readStored), [open, setOpen] = useState(false), [loadingSettings, setLoadingSettings] = useState(true), [modelReady, setModelReady] = useState(false)
  const [phase, setPhase] = useState<'core' | 'tour'>('core'), [coreStep, setCoreStep] = useState<CoreStepId>('model'), [tourIndex, setTourIndex] = useState(0), [anchorRect, setAnchorRect] = useState<AnchorRect | null>(null)
  const subscribed = useConversationState(conversationKey ?? '', Boolean(conversationKey && open && phase === 'core'))
  const effectiveMessages = messages ?? subscribed.messages
  const effectiveStreaming = isStreaming ?? subscribed.isStreaming
  const completedAgentTurn = useMemo(() => (open && phase === 'core' ? hasCompletedAgentTurn(effectiveMessages, effectiveStreaming) : false), [effectiveMessages, effectiveStreaming, open, phase])

  const persist = (patch: Partial<StoredState>, nextOpen: boolean) => {
    const next: StoredState = { version: 1, ...patch }
    if (typeof window !== 'undefined') window.localStorage.setItem(STORAGE_KEY, JSON.stringify(next))
    setStored(next); setOpen(nextOpen)
  }
  const refreshModelState = useCallback(() => {
    setLoadingSettings(true)
    fetchSettings().then(s => setModelReady(hasUsableLanguageModel(s.effective)))
      .catch(error => { console.warn('[onboarding] load settings failed', error); setModelReady(false) }).finally(() => setLoadingSettings(false))
  }, [])

  useEffect(() => {
    refreshModelState()
    return subscribeSettingsTarget(GLOBAL_SETTINGS_TARGET, s => { setModelReady(hasUsableLanguageModel(s.effective)); setLoadingSettings(false) })
  }, [refreshModelState])
  useEffect(() => {
    const openGuide = () => { persist({}, true); setPhase('core'); setCoreStep(firstCoreStep(modelReady, workspace)); setTourIndex(0); refreshModelState() }
    window.addEventListener(ONBOARDING_OPEN_EVENT, openGuide); return () => window.removeEventListener(ONBOARDING_OPEN_EVENT, openGuide)
  }, [modelReady, refreshModelState, workspace])
  useEffect(() => {
    if (!workspaceReady || open || loadingSettings || stored.skipped || stored.completed) return
    if (!modelReady || !workspace || booksCount === 0) { setCoreStep(firstCoreStep(modelReady, workspace)); setPhase('core'); setOpen(true) }
  }, [booksCount, loadingSettings, modelReady, open, stored.completed, stored.skipped, workspace, workspaceReady])
  useEffect(() => {
    if (!open || phase !== 'core') return
    if (!modelReady) setCoreStep('model')
    else if (!workspace) setCoreStep('book')
    else if (completedAgentTurn) { setPhase('tour'); setTourIndex(0) }
    else setCoreStep('agent')
  }, [completedAgentTurn, modelReady, open, phase, workspace])

  const currentStep = useMemo(() => {
    if (phase === 'tour') {
      const s = TOUR_STEPS[Math.min(tourIndex, TOUR_STEPS.length - 1)]
      return { id: s.id, title: t(`onboarding.tour.${s.id}.title`), body: t(`onboarding.tour.${s.id}.body`), anchor: resolveAnchor(s.id, s.anchor, mode, rightPanel, settingsOpen), actionLabel: t('onboarding.action.openModule'), target: (s.target ?? s.id) as OnboardingNavigationTarget, progress: t('onboarding.progress', { current: tourIndex + 1, total: TOUR_STEPS.length }) }
    }
    const m = CORE_STEPS[coreStep]
    return { id: coreStep, title: t(`onboarding.step.${coreStep}.title`), body: t(`onboarding.step.${coreStep}.body`, coreStep === 'agent' ? { book: currentBookName || t('workbench.untitled') } : undefined), anchor: resolveAnchor(m.anchorId, undefined, mode, rightPanel, settingsOpen), actionLabel: t(`onboarding.step.${coreStep}.action`), target: m.target, progress: t('onboarding.progress', { current: m.index, total: 3 }) }
  }, [coreStep, currentBookName, mode, phase, rightPanel, settingsOpen, t, tourIndex])

  useEffect(() => {
    if (!open) return
    let frame = 0
    const update = () => {
      frame = 0
      const next = measureAnchor(currentStep.anchor)
      setAnchorRect((cur) => {
        if (cur === next) return cur
        if (cur && next && cur.top === next.top && cur.left === next.left && cur.width === next.width && cur.height === next.height) return cur
        return next
      })
    }
    const schedule = () => { if (!frame) frame = requestAnimationFrame(update) }
    const id = window.setInterval(update, 500)
    update(); window.addEventListener('resize', schedule, { passive: true }); window.addEventListener('scroll', schedule, { capture: true, passive: true })
    return () => { if (frame) cancelAnimationFrame(frame); window.removeEventListener('resize', schedule); window.removeEventListener('scroll', schedule, true); window.clearInterval(id) }
  }, [currentStep.anchor, open])

  if (!open || loadingSettings) return null
  const skip = () => persist({ skipped: true }, false), isLastTour = tourIndex >= TOUR_STEPS.length - 1
  return (
    <>
      {anchorRect && <div aria-hidden="true" className="pointer-events-none fixed z-50 rounded-[calc(var(--nova-radius)+4px)] border border-[var(--nova-accent)] bg-[var(--nova-accent)]/10 shadow-[0_0_0_9999px_rgba(0,0,0,0.18)] transition-[top,left,width,height] duration-200 ease-out motion-reduce:transition-none" style={{ top: anchorRect.top - 6, left: anchorRect.left - 6, width: anchorRect.width + 12, height: anchorRect.height + 12 }} />}
      <section role="dialog" aria-live="polite" aria-label={t('onboarding.title')} style={anchoredCardStyle(anchorRect)}
        className={`fixed z-50 w-[min(360px,calc(100vw-1.5rem))] rounded-[var(--nova-radius)] border border-[var(--nova-border)] bg-[var(--nova-surface)]/95 p-3 text-xs text-[var(--nova-text)] shadow-[var(--nova-shadow)] backdrop-blur-xl transition-[top,left] duration-200 ease-out motion-reduce:transition-none ${anchorRect ? '' : 'bottom-3 left-1/2 -translate-x-1/2'}`}>
        <div className="mb-2 flex items-start gap-2">
          <span className="mt-0.5 flex h-7 w-7 shrink-0 items-center justify-center rounded-[9px] border border-[var(--nova-border)] bg-[var(--nova-surface-2)] text-[var(--nova-text-muted)]"><Compass className="h-3.5 w-3.5" /></span>
          <div className="min-w-0 flex-1">
            <div className="flex items-center gap-2"><span className="font-medium">{currentStep.title}</span><span className="ml-auto shrink-0 text-[11px] text-[var(--nova-text-faint)]">{currentStep.progress}</span></div>
            <p className="mt-1 leading-5 text-[var(--nova-text-muted)]">{currentStep.body}</p>
          </div>
          <button type="button" onClick={skip} aria-label={t('onboarding.skip')} className="nova-nav-item -mr-1 -mt-1 flex h-6 w-6 shrink-0 items-center justify-center rounded-[8px] text-[var(--nova-text-faint)] hover:text-[var(--nova-text)]"><X className="h-3.5 w-3.5" /></button>
        </div>
        <div className="flex items-center justify-between gap-2 border-t border-[var(--nova-border-soft)] pt-2">
          <Button type="button" variant="ghost" size="xs" className="text-[var(--nova-text-muted)]" onClick={skip}>{t(phase === 'tour' ? 'onboarding.skipTour' : 'onboarding.skip')}</Button>
          <div className="flex items-center gap-2">
            <Button type="button" size="xs" className="border border-[var(--nova-border)] bg-[var(--nova-active)] text-[var(--nova-text)] hover:bg-[var(--nova-hover)]"
              onClick={() => onNavigate(currentStep.target, phase === 'core' && currentStep.target === 'writing-agent' ? t('onboarding.firstPrompt', { book: currentBookName || t('workbench.untitled') }) : undefined)}>
              {currentStep.actionLabel}
            </Button>
            {phase === 'tour' && (
              <Button type="button" size="xs" variant="ghost" className="text-[var(--nova-text-muted)]" onClick={() => isLastTour ? persist({ completed: true }, false) : setTourIndex(i => i + 1)}>
                {isLastTour ? <><Check className="h-3.5 w-3.5" />{t('onboarding.finish')}</> : <>{t('onboarding.next')}<ChevronRight className="h-3.5 w-3.5" /></>}
              </Button>
            )}
            {phase === 'core' && currentStep.id !== 'agent' && <span className="inline-flex items-center gap-1 text-[11px] text-[var(--nova-text-faint)]"><Loader2 className="h-3 w-3 animate-spin" />{t('onboarding.waiting')}</span>}
          </div>
        </div>
      </section>
    </>
  )
}
