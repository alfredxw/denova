import { useMemo } from 'react'
import { Check, Clock3, FileText, Inbox, Plus, Route, X } from 'lucide-react'
import { useTranslation } from 'react-i18next'
import { EmptyState } from '@/components/common/EmptyState'
import { ResourceDirectory } from '@/components/resource-directory/ResourceDirectory'
import type { ResourceDirectorySection } from '@/components/resource-directory/types'
import { Button } from '@/components/ui/button'
import type { AutomationActiveRun, AutomationInboxItem, AutomationTask } from '@/lib/api'
import {
  automationTaskKey, automationTaskProjectID, findAutomationTaskByTarget, isAutomationTaskRunning,
  type AutomationProjectOption,
} from './automation-helpers'

export function AutomationTaskCatalog({ tasks, projects, activeRuns, activeId, onSelect, onCreate, onCreateForProject }: {
  tasks: AutomationTask[]; projects: AutomationProjectOption[]; activeRuns: AutomationActiveRun[]; activeId: string
  onSelect: (task: AutomationTask) => void; onCreate: () => void; onCreateForProject: (project: AutomationProjectOption) => void
}) {
  const { t } = useTranslation()
  const taskByKey = useMemo(() => new Map(tasks.map((task) => [automationTaskKey(task), task])), [tasks])
  const sections = useMemo<ResourceDirectorySection[]>(() => projects.map((project) => {
    const ordered = tasks
      .filter((task) => automationTaskProjectID(task) === project.id)
      .sort((a, b) => Number(isAutomationTaskRunning(b, activeRuns)) - Number(isAutomationTaskRunning(a, activeRuns)))
    const runningCount = ordered.filter((task) => isAutomationTaskRunning(task, activeRuns)).length
    return {
      id: project.id, label: project.name, description: project.path, icon: FileText,
      onCreate: project.status === 'available' ? () => onCreateForProject(project) : undefined,
      createLabel: t('automations.project.createTask', { project: project.name }),
      items: ordered.map((task) => {
        const running = isAutomationTaskRunning(task, activeRuns)
        return {
          id: automationTaskKey(task), title: task.name, icon: FileText,
          summary: t(running ? 'automations.running' : task.enabled ? 'automations.enabled' : 'automations.disabled'),
          status: running ? { label: t('automations.running'), tone: 'success' as const } : undefined,
        }
      }),
      headerMeta: runningCount > 0 ? <span className="shrink-0 text-[10px] text-[var(--nova-success)]">{t('automations.group.running', { count: runningCount })}</span> : undefined,
    }
  }), [activeRuns, onCreateForProject, projects, t, tasks])

  return (
    <div className="flex h-full min-h-0 flex-col bg-[var(--nova-surface-2)]">
      <ResourceDirectory
        sections={sections}
        activeId={activeId}
        onSelect={(id) => { const task = taskByKey.get(id); if (task) onSelect(task) }}
        showSearch={false}
        headerContent={
          <Button type="button" size="sm" variant="secondary" onClick={onCreate} className="nova-nav-item w-full border border-[var(--nova-border)] bg-[var(--nova-active)]">
            <Plus data-icon="inline-start" /><span className="min-w-0 truncate">{t('automations.newTask')}</span>
          </Button>
        }
        emptyContent={projects.length === 0 ? <EmptyState variant="compact" icon={Clock3} title={t('automations.empty')} className="text-[var(--nova-text-faint)]" /> : undefined}
      />
    </div>
  )
}

export function InboxPanel({ items, tasks, onRead, onDismiss, onOpenRun }: {
  items: AutomationInboxItem[]; tasks: AutomationTask[]
  onRead: (item: AutomationInboxItem) => void; onDismiss: (item: AutomationInboxItem) => void; onOpenRun: (runId: string) => void
}) {
  const { t } = useTranslation()
  const taskNames = useMemo(() => new Map(items.map((item) => [
    item.id, findAutomationTaskByTarget(tasks, item.task_id, item.workspace, item.project_id)?.name || item.task_id,
  ])), [items, tasks])
  if (items.length === 0) return <EmptyState variant="page" icon={Inbox} title={t('automations.inbox.empty')} className="min-h-0 flex-1 text-[var(--nova-text-faint)]" />

  return (
    <div className="min-h-0 flex-1 overflow-y-auto px-6 py-5">
      <div className="mx-auto flex max-w-5xl flex-col gap-3">
        {items.map((item) => (
          <div key={item.id} className="rounded-[var(--nova-radius)] border border-[var(--nova-border)] bg-[var(--nova-surface)] p-3 text-xs">
            <div className="flex items-start gap-3">
              <Inbox className={`mt-0.5 h-4 w-4 shrink-0 ${item.read_at ? 'text-[var(--nova-text-faint)]' : 'text-[var(--nova-text)]'}`} />
              <div className="min-w-0 flex-1">
                <div className="flex flex-wrap items-center gap-2">
                  <span className="font-medium text-[var(--nova-text)]">{item.title}</span>
                  <span className="rounded border border-[var(--nova-border)] px-1.5 py-0.5 text-[10px] text-[var(--nova-text-faint)]">{t(`automations.inbox.status.${item.status}`)}</span>
                  <span className="text-[11px] text-[var(--nova-text-faint)]">{taskNames.get(item.id) || item.task_id}</span>
                  <span className="ml-auto text-[11px] text-[var(--nova-text-faint)]">{new Date(item.created_at).toLocaleString()}</span>
                </div>
                <div className="mt-1 whitespace-pre-wrap leading-5 text-[var(--nova-text-muted)]">{item.summary}</div>
                {item.evidence.length > 0 && (
                  <div className="mt-2 flex flex-col gap-1">
                    {item.evidence.slice(0, 3).map((ev, index) => (
                      <div key={`${item.id}-${index}`} className="rounded-[var(--nova-radius)] border border-[var(--nova-border)] bg-[var(--nova-surface-2)] px-2 py-1 text-[11px] text-[var(--nova-text-muted)]">
                        <span className="font-medium">{ev.source}</span><span className="mx-1 text-[var(--nova-text-faint)]">·</span><span>{ev.title}</span>
                        {ev.ref && <span className="ml-1 text-[var(--nova-text-faint)]">{ev.ref}</span>}
                        {ev.snippet && <div className="mt-0.5 line-clamp-2 text-[var(--nova-text-faint)]">{ev.snippet}</div>}
                      </div>
                    ))}
                  </div>
                )}
              </div>
            </div>
            <div className="mt-3 flex flex-wrap justify-end gap-2">
              {!item.read_at && <button type="button" onClick={() => onRead(item)} className="nova-nav-item inline-flex items-center gap-1.5 rounded-[var(--nova-radius)] px-2 py-1 text-[var(--nova-text-muted)]"><Check className="h-3.5 w-3.5" />{t('automations.inbox.markRead')}</button>}
              {item.run_id && <button type="button" onClick={() => onOpenRun(item.run_id || '')} className="nova-nav-item inline-flex items-center gap-1.5 rounded-[var(--nova-radius)] px-2 py-1 text-[var(--nova-text-muted)]"><Route className="h-3.5 w-3.5" />{t('automations.runs.viewTimeline')}</button>}
              {item.status !== 'dismissed' && <button type="button" onClick={() => onDismiss(item)} className="nova-nav-item inline-flex items-center gap-1.5 rounded-[var(--nova-radius)] px-2 py-1 text-[var(--nova-text-muted)]"><X className="h-3.5 w-3.5" />{t('automations.inbox.dismiss')}</button>}
            </div>
          </div>
        ))}
      </div>
    </div>
  )
}
