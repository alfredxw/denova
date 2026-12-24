import { useState, type ComponentProps, type ReactNode } from 'react'
import { Bot, type LucideIcon } from 'lucide-react'
import { useTranslation } from 'react-i18next'
import { ConfigManagerChat } from '@/components/Chat/ConfigManagerChat'
import { ConfigManagerToggle } from '@/components/Chat/ConfigManagerToggle'
import { ConfirmDialog } from '@/components/common/ConfirmDialog'
import { LoadingState } from '@/components/common/LoadingState'
import { AutosaveStatusIndicator } from '@/components/forms/autosave-status'
import { FeaturePageShell } from '@/components/layout/feature-page-shell'
import { ResourceWorkspace } from '@/components/layout/resource-workspace'
import { SidebarVisibilityToggle } from '@/components/layout/sidebar-visibility-toggle'

type ResizeConfig = NonNullable<ComponentProps<typeof ResourceWorkspace>['leftResize']>
type RightResizeConfig = NonNullable<ComponentProps<typeof ResourceWorkspace>['rightResize']>

export interface ResourceManagerShellProps {
  icon: LucideIcon
  title: string
  titleAs?: 'h2' | 'span'
  subtitle?: string
  error?: string | null
  errorTitle?: string
  className?: string
  topbarClassName?: string
  onSaveShortcut?: () => void | Promise<unknown>
  headerContent?: ReactNode
  autosave?: ComponentProps<typeof AutosaveStatusIndicator> | null
  actions?: ReactNode
  loading?: boolean
  loadingLabel?: string
  sidebarVisible?: boolean
  onSidebarVisibleChange?: (visible: boolean) => void
  sidebar: {
    id: string
    title: string
    icon: ReactNode
    content: ReactNode
    mobileClassName?: string
    resize: ResizeConfig
  }
  agent?: {
    available: boolean
    open: boolean
    onOpenChange: (open: boolean) => void
    toggleLabel: string
    panelId: string
    panelTitle: string
    panelMobileClassName?: string
    wrapSurface?: boolean
    resize: RightResizeConfig
    chat: ComponentProps<typeof ConfigManagerChat>
  }
  contentViews?: ComponentProps<typeof ResourceWorkspace>['contentViews']
  confirm?: ComponentProps<typeof ConfirmDialog> | null
  children: ReactNode
}

/** Shared master-detail shell for resource management views (Skills, Automations, Agents). */
export function ResourceManagerShell({
  icon, title, titleAs, subtitle, error, errorTitle, className = 'bg-[var(--nova-bg)] text-[var(--nova-text)]',
  topbarClassName, onSaveShortcut, headerContent, autosave, actions, loading, loadingLabel,
  sidebarVisible: controlledSidebarVisible, onSidebarVisibleChange, sidebar, agent, contentViews, confirm, children,
}: ResourceManagerShellProps) {
  const { t } = useTranslation()
  const [internalSidebarVisible, setInternalSidebarVisible] = useState(true)
  const sidebarVisible = controlledSidebarVisible ?? internalSidebarVisible
  const toggleSidebar = () => {
    const next = !sidebarVisible
    onSidebarVisibleChange ? onSidebarVisibleChange(next) : setInternalSidebarVisible(next)
  }

  const agentOpen = Boolean(agent?.available && agent.open)
  const chatNode = agent && agentOpen ? (
    agent.wrapSurface ? (
      <div className="h-full min-h-0 bg-[var(--nova-surface)]">
        <ConfigManagerChat {...agent.chat} />
      </div>
    ) : (
      <ConfigManagerChat {...agent.chat} />
    )
  ) : null

  return (
    <FeaturePageShell
      mobileHeader={agentOpen ? 'hidden' : 'toolbar'}
      icon={icon}
      title={title}
      titleAs={titleAs}
      leadingContent={<SidebarVisibilityToggle visible={sidebarVisible} onToggle={toggleSidebar} />}
      subtitle={subtitle}
      error={error}
      errorTitle={errorTitle}
      onSaveShortcut={onSaveShortcut}
      className={className}
      topbarClassName={topbarClassName}
      headerContent={headerContent}
      actions={(
        <>
          {autosave && <AutosaveStatusIndicator {...autosave} />}
          {actions}
          {agent?.available && (
            <ConfigManagerToggle open={agent.open} label={agent.toggleLabel} onToggle={() => agent.onOpenChange(!agent.open)} />
          )}
        </>
      )}
    >
      {loading ? (
        <LoadingState label={loadingLabel ?? t('common.loading')} className="min-h-0 flex-1" />
      ) : (
        <ResourceWorkspace
          title={title}
          contentViews={contentViews}
          secondaryView={agent ? {
            label: t('workbench.mobile.agent'),
            available: agent.available,
            open: agent.open,
            onOpenChange: agent.onOpenChange,
          } : undefined}
          left={{
            id: sidebar.id,
            title: sidebar.title,
            side: 'left',
            icon: sidebar.icon,
            content: sidebar.content,
            desktopClassName: 'min-h-0 border-r border-[var(--nova-border)]',
            desktopVisible: sidebarVisible,
            mobileClassName: sidebar.mobileClassName,
          }}
          right={agent && agentOpen && chatNode ? {
            id: agent.panelId,
            title: agent.panelTitle,
            side: 'right',
            icon: <Bot className="size-4" />,
            content: chatNode,
            desktopClassName: 'min-h-0 border-l border-[var(--nova-border)]',
            mobileClassName: agent.panelMobileClassName,
          } : undefined}
          className="flex-1 text-xs"
          mainClassName="min-h-0 min-w-0"
          leftResize={sidebar.resize}
          rightResize={agent?.resize}
        >
          {() => children}
        </ResourceWorkspace>
      )}
      {confirm && <ConfirmDialog {...confirm} />}
    </FeaturePageShell>
  )
}
