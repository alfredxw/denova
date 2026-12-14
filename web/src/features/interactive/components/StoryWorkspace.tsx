import { useGameStories } from '@/features/platform/game-story-context'
import { BUILTIN_GAME_ID } from '@/features/platform/api'
import { useState, type ReactNode } from 'react'
import { createPortal } from 'react-dom'
import { GripVertical, PanelRight } from 'lucide-react'
import { useTranslation } from 'react-i18next'
import { Panel } from 'react-resizable-panels'
import { useIsMobile } from '@/hooks/useIsMobile'
import { Button } from '@/components/ui/button'
import { MobilePaneHost } from '@/components/layout/mobile-pane-host'
import { CollapsiblePanelSeparator, CollapsibleResizablePanel, PanelMotionGroup } from '@/components/layout/panel-motion'
import { usePersistedPanelLayout } from '@/components/layout/use-persisted-panel-layout'
import { createStablePortalHost, StablePortalSlot } from '@/components/layout/stable-portal-slot'

/** Retains the story and its supporting console while moving between a phone drawer and desktop split. */
export function StoryWorkspace({ story, console: consoleContent, rightPanelVisible, onToggleRightPanel, mobileConsoleOpen, onMobileConsoleOpenChange }: {
  story: ReactNode
  console: ReactNode
  rightPanelVisible: boolean
  onToggleRightPanel?: () => void
  mobileConsoleOpen: boolean
  onMobileConsoleOpenChange: (open: boolean) => void
}) {
  const { t } = useTranslation()
  const gameStories = useGameStories()
  const selectedStory = gameStories?.picker.stories.find((s) => s.id === gameStories.picker.currentStoryId)
  const initialSetup = selectedStory?.title_source === 'pending' && selectedStory.turn_count === 0
  const externalSetup = gameStories && (gameStories.creating || !gameStories.picker.currentStoryId || initialSetup) && gameStories.selectedGameId !== BUILTIN_GAME_ID
  rightPanelVisible = rightPanelVisible && !externalSetup
  mobileConsoleOpen = mobileConsoleOpen && !externalSetup
  const isMobile = useIsMobile()
  const [storyHost] = useState(() => createStablePortalHost('flex h-full min-h-0 flex-col'))
  const [consoleHost] = useState(() => createStablePortalHost('flex h-full min-h-0 flex-col'))
  const storySlot = <StablePortalSlot host={storyHost} fallback={story} className="h-full min-h-0 w-full min-w-0 flex-1" />
  const consoleSlot = <StablePortalSlot host={consoleHost} fallback={consoleContent} className="h-full min-h-0 w-full min-w-0 flex-1" />
  const panelLayout = usePersistedPanelLayout({ storageKey: 'nova-interactive-horizontal', panelIds: ['story-stage', 'snapshot'] })
  const toggleLabel = t(rightPanelVisible ? 'storyStage.hideDirectorPanel' : 'storyStage.showDirectorPanel')

  return (
    <div className="relative flex h-full min-h-0 flex-1 flex-col">
      {!isMobile && !externalSetup && onToggleRightPanel && (
        <Button type="button" variant="ghost" size="icon-sm" className="nova-story-console-toggle absolute right-2 top-2 z-40" onClick={onToggleRightPanel} aria-label={toggleLabel} title={toggleLabel} aria-expanded={rightPanelVisible}>
          <PanelRight />
        </Button>
      )}
      {isMobile ? (
        <MobilePaneHost
          panes={[{ id: 'director-panel', title: t('directorPanel.title'), side: 'right', swipeToOpen: true, content: consoleSlot }]}
          closeLabel={t('common.close')}
          openPaneId={mobileConsoleOpen ? 'director-panel' : null}
          onOpenPaneChange={(id) => onMobileConsoleOpenChange(id === 'director-panel')}
          className="relative flex min-h-0 flex-1"
        >
          {storySlot}
        </MobilePaneHost>
      ) : (
        <PanelMotionGroup
          id="nova-interactive-horizontal"
          defaultLayout={panelLayout.defaultLayout}
          onLayoutChanged={(layout) => { if (rightPanelVisible) panelLayout.persistUserLayout(layout) }}
          orientation="horizontal"
          className="min-h-0 flex-1"
        >
          <Panel id="story-stage" minSize="240px" className="min-w-0">{storySlot}</Panel>
          <CollapsiblePanelSeparator
            visible={rightPanelVisible}
            aria-label={t('interactiveLayout.resizeDirectorPanel')}
            className="nova-resize-handle group -mx-1 flex w-3 cursor-col-resize items-center justify-center bg-transparent transition-colors"
            {...panelLayout.resizeHandleIntentProps}
          >
            <span className="flex h-9 w-2.5 items-center justify-center rounded-full border border-[var(--nova-border)] bg-[var(--nova-surface)] text-[var(--nova-text-faint)] shadow-[0_4px_14px_rgba(0,0,0,0.22)] transition-colors group-hover:border-[var(--nova-active)] group-data-[resize-handle-active]:border-[var(--nova-active)] group-data-[resize-handle-active]:text-[var(--nova-text)]">
              <GripVertical className="h-3.5 w-3.5" aria-hidden="true" />
            </span>
          </CollapsiblePanelSeparator>
          <CollapsibleResizablePanel id="snapshot" visible={rightPanelVisible} side="right" defaultSize="320px" minSize="240px" maxSize="45%" className="min-w-[240px]">
            {consoleSlot}
          </CollapsibleResizablePanel>
        </PanelMotionGroup>
      )}
      {storyHost && createPortal(story, storyHost)}
      {consoleHost && createPortal(consoleContent, consoleHost)}
    </div>
  )
}
