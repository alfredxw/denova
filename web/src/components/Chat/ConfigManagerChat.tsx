import { useCallback, useEffect, useMemo, useState } from 'react'
import { Bot, LoaderCircle } from 'lucide-react'
import { useTranslation } from 'react-i18next'
import { WRITING_COMPOSER_SETTING_DEFAULTS } from '@/components/Chat/AgentPanel'
import { Button } from '@/components/ui/button'
import { WritingAgentWorkspace } from '@/features/agent-chat/WritingAgentWorkspace'
import { getAgentChatProjects, type AgentChatProject } from '@/features/agent-chat/api'
import { buildConfigurationAgentMessage, type ConfigurationPageContext, type ConfigurationPageOrigin } from '@/features/agent-chat/configuration-message'
import type { AgentQuickPromptScope } from '@/features/agent-quick-prompts/defaults'
import { usePersistedUserSettings } from '@/hooks/usePersistedUserSettings'

const EMPTY_STRINGS: string[] = []
const EMPTY_NEVER: never[] = []
const EMPTY_LABELS: Record<string, string> = {}
const noop = () => {}
const PRESET_SCOPES: Record<string, AgentQuickPromptScope> = {
  teller: 'preset-teller', event: 'preset-event', rule: 'preset-rule', 'actor-state': 'preset-actor-state', director: 'preset-director', image: 'preset-image',
}
const errText = (error: unknown) => (error instanceof Error ? error.message : String(error || 'Unknown error'))

/** Keeps Configuration Manager as a visible page surface while reusing the Project Agent runtime and settings. */
export function ConfigManagerChat({
  projectId, origin, resourceId, storyId, branchId, context,
  initialInstruction, initialInstructionKey, initialInstructionDisplayMessage,
  onInitialInstructionAccepted, onMutated, className = '', active = true,
}: {
  projectId: string; origin: ConfigurationPageOrigin; resourceId?: string; storyId?: string; branchId?: string
  context?: Record<string, string>; initialInstruction?: string; initialInstructionKey?: string; initialInstructionDisplayMessage?: string
  onInitialInstructionAccepted?: () => void; onMutated?: () => void; className?: string; active?: boolean
}) {
  const { t } = useTranslation()
  const [project, setProject] = useState<AgentChatProject | null>(null)
  const [loading, setLoading] = useState(Boolean(projectId.trim()))
  const [error, setError] = useState('')
  const [sessionRailVisible, setSessionRailVisible] = useState(false)
  const [acceptedKey, setAcceptedKey] = useState('')
  const composerSettings = usePersistedUserSettings({ workspace: project?.path || '', defaults: WRITING_COMPOSER_SETTING_DEFAULTS })

  const fetchProject = useCallback(async () => {
    const match = (await getAgentChatProjects()).find((c) => c.id === projectId)
    if (!match) throw new Error(`Project Agent is unavailable: ${projectId}`)
    return match
  }, [projectId])

  const retryProject = useCallback(async () => {
    setLoading(true); setError('')
    try { setProject(await fetchProject()) }
    catch (err) { console.error(`[ConfigManagerChat] retrying Project Agent failed project_id=${projectId} error=${errText(err)}`, err); setError(errText(err)) }
    finally { setLoading(false) }
  }, [fetchProject, projectId])

  useEffect(() => {
    let cancelled = false
    setAcceptedKey(''); setSessionRailVisible(false); setProject(null); setError(''); setLoading(Boolean(projectId.trim()))
    if (!projectId.trim()) return () => { cancelled = true }
    void fetchProject()
      .then((m) => { if (!cancelled) setProject(m) })
      .catch((err) => { if (cancelled) return; console.error(`[ConfigManagerChat] loading Project Agent failed project_id=${projectId} error=${errText(err)}`, err); setError(errText(err)) })
      .finally(() => { if (!cancelled) setLoading(false) })
    return () => { cancelled = true }
  }, [fetchProject, projectId])

  const pageContext = useMemo<ConfigurationPageContext>(() => ({ origin, resourceId, storyId, branchId, context }), [branchId, context, origin, resourceId, storyId])
  const quickPromptScope: AgentQuickPromptScope = origin === 'teller' ? (PRESET_SCOPES[context?.active_resource_kind || ''] ?? 'preset-teller') : origin
  const composerDraftScope = ['configuration', quickPromptScope, resourceId, storyId, branchId].filter((v): v is string => Boolean(v)).map(encodeURIComponent).join(':')
  const messageTransform = useCallback((message: string) => buildConfigurationAgentMessage(message, pageContext), [pageContext])
  const pendingAction = useMemo(() => {
    const message = initialInstruction?.trim() || '', id = initialInstructionKey?.trim() || ''
    return !message || !id || acceptedKey === id ? null : { id, message, displayMessage: initialInstructionDisplayMessage || message }
  }, [acceptedKey, initialInstruction, initialInstructionKey, initialInstructionDisplayMessage])
  const consumePendingAction = useCallback((id: string) => { setAcceptedKey(id); onInitialInstructionAccepted?.() }, [onInitialInstructionAccepted])

  if (loading) return <div role="status" className={`flex h-full items-center justify-center gap-2 text-xs text-[var(--nova-text-faint)] ${className}`}><LoaderCircle className="size-4 animate-spin" />{t('router.loading')}</div>
  if (!project || error) {
    return (
      <div className={`flex h-full flex-col items-center justify-center gap-3 px-6 text-center ${className}`}>
        <Bot className="size-5 text-[var(--nova-text-muted)]" />
        <div className="text-xs text-[var(--nova-text)]">{t('chat.sessionRail.loadFailed')}</div>
        {error && <div className="max-w-72 break-words text-[10px] text-[var(--nova-text-faint)]">{error}</div>}
        <Button type="button" variant="outline" size="xs" onClick={() => void retryProject()}>{t('common.retry')}</Button>
      </div>
    )
  }

  return (
    <div className={`h-full min-h-0 overflow-hidden ${className}`}>
      <WritingAgentWorkspace
        active={active} projectId={project.id} projectType={project.type} activeSessionPreferenceScope="configuration"
        quickPromptScope={quickPromptScope} composerDraftScope={composerDraftScope} workspace={project.path}
        composerSettings={composerSettings} tellers={EMPTY_NEVER} imagePresets={EMPTY_NEVER} selectedFile={null}
        references={EMPTY_STRINGS} loreReferences={EMPTY_STRINGS} loreReferenceLabels={EMPTY_LABELS} loreSuggestions={EMPTY_NEVER}
        styleScenes={EMPTY_STRINGS} textSelections={EMPTY_NEVER} fileSuggestions={EMPTY_STRINGS}
        onReferenceRemove={noop} onLoreReferenceRemove={noop} onStyleSceneRemove={noop} onTextSelectionRemove={noop}
        sessionRailVisible={sessionRailVisible} onSessionRailVisibleChange={setSessionRailVisible}
        pendingAction={pendingAction} onPendingActionConsumed={consumePendingAction} messageTransform={messageTransform} onSettled={onMutated}
      />
    </div>
  )
}
