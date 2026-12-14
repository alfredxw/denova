import { Check, ChevronDown, History, ListChecks, PencilLine, Plus, Trash2 } from 'lucide-react'
import { useState, type FormEvent } from 'react'
import { useTranslation } from 'react-i18next'
import { Button } from '@/components/ui/button'
import { ConfirmDialog } from '@/components/common/ConfirmDialog'
import { Dialog, DialogContent, DialogDescription, DialogFooter, DialogHeader, DialogTitle } from '@/components/ui/dialog'
import { Field, FieldError, FieldLabel } from '@/components/ui/field'
import { Input } from '@/components/ui/input'
import { Popover, PopoverContent, PopoverTrigger } from '@/components/ui/popover'
import { Spinner } from '@/components/ui/spinner'
import { formatDateTime } from '@/i18n'
import { useIsMobile } from '@/hooks/useIsMobile'
import { cn } from '@/lib/utils'
import type { StorySummary } from '../types'

export interface StoryPickerProps {
  stories: StoryPickerItem[]
  currentStoryId: string
  onSelect: (storyId: string) => void
  onCreate: () => void
  onDeleteStories: (storyIds: string[]) => void | Promise<void>
  onRenameStory?: (storyId: string, title: string) => void | Promise<void>
  layout?: 'inline' | 'sidebar'
  variant?: 'default' | 'compact'
  hideCreate?: boolean
  onOpenHistory?: () => void
}

export type StoryPickerItem = Pick<StorySummary, 'id' | 'title' | 'updated_at'> & {
  turn_count?: number
  title_source?: StorySummary['title_source']
  gameName?: string
}

export function StoryPicker({
  stories, currentStoryId, onSelect, onCreate, onDeleteStories, onRenameStory,
  layout = 'inline', variant = 'default', hideCreate = false, onOpenHistory,
}: StoryPickerProps) {
  const { t } = useTranslation()
  const isMobile = useIsMobile()
  const sidebar = layout === 'sidebar'
  const titleMenu = isMobile && layout === 'inline'
  const [open, setOpen] = useState(false)
  const [selectingForDelete, setSelectingForDelete] = useState(false)
  const [deleteSelection, setDeleteSelection] = useState<Set<string>>(() => new Set())
  const [deleteDialogOpen, setDeleteDialogOpen] = useState(false)
  const [renameStory, setRenameStory] = useState<StoryPickerItem | null>(null)
  const [renameTitle, setRenameTitle] = useState('')
  const [renameError, setRenameError] = useState('')
  const [renaming, setRenaming] = useState(false)

  const selectedStories = stories.filter((s) => deleteSelection.has(s.id))
  const currentStory = stories.find((s) => s.id === currentStoryId)
  const titleChars = Array.from(currentStory?.title || '')
  const triggerLabel = variant === 'compact' && titleChars.length > 6
    ? `${titleChars.slice(0, 6).join('')}…`
    : (currentStory?.title || t('storyPicker.placeholder'))
  const allSelected = stories.length > 0 && selectedStories.length === stories.length
  const close = () => setOpen(false)

  const cancelDeleteSelection = () => { setDeleteSelection(new Set()); setSelectingForDelete(false) }

  const toggleDelete = (id: string) => setDeleteSelection((cur) => {
    const next = new Set(cur)
    if (next.has(id)) next.delete(id); else next.add(id)
    return next
  })

  const submitRename = async (event: FormEvent<HTMLFormElement>) => {
    event.preventDefault()
    if (!renameStory || !onRenameStory || renaming) return
    const title = renameTitle.trim()
    if (!title) { setRenameError(t('storyPicker.renameRequired')); return }
    if (title === renameStory.title.trim()) { setRenameStory(null); return }
    setRenameError(''); setRenaming(true)
    try {
      await onRenameStory(renameStory.id, title)
      setRenameStory(null)
    } catch (error) {
      console.error('[story-picker] Failed to rename story', { storyId: renameStory.id, error })
      setRenameError(t('storyPicker.renameFailed'))
    } finally {
      setRenaming(false)
    }
  }

  const createButton = hideCreate || titleMenu ? null : (
    <Button type="button" variant="ghost" size={variant === 'compact' ? 'icon-sm' : 'xs'} className="nova-nav-item" aria-label={t('chat.new')} title={t('chat.new')} onClick={onCreate}>
      <Plus data-icon={variant === 'compact' ? undefined : 'inline-start'} />
      {variant !== 'compact' && <span className="max-lg:sr-only">{t('chat.new')}</span>}
    </Button>
  )

  const selector = (
    <Popover modal open={open} onOpenChange={setOpen}>
      <PopoverTrigger asChild>
        <Button
          type="button" variant="outline" size="sm"
          className={cn('nova-field w-full min-w-0 justify-between px-3 py-0.5 text-xs font-normal text-[var(--nova-text)] focus:ring-0', titleMenu && 'nova-mobile-story-title')}
          aria-label={t('storyPicker.placeholder')} aria-expanded={open} title={currentStory?.title}
        >
          <span className="min-w-0 flex-1 truncate text-left">{triggerLabel}</span>
          <ChevronDown data-icon="inline-end" className={cn('shrink-0 text-[var(--nova-text-faint)] transition-transform', open && 'rotate-180')} />
        </Button>
      </PopoverTrigger>
      <PopoverContent
        align="start" sideOffset={6} collisionPadding={8}
        className="max-h-[min(70dvh,28rem,var(--radix-popover-content-available-height))] w-[min(calc(100vw-2rem),22rem)] max-w-[calc(100vw-2rem)] gap-0 overflow-hidden rounded-[var(--nova-radius)] border border-[var(--nova-border)] bg-[var(--nova-surface-2)] p-1 text-[var(--nova-text)] shadow-[var(--nova-shadow)]"
      >
        <div aria-label={t('storyPicker.placeholder')} className="flex min-h-0 flex-col gap-1 overflow-y-auto">
          {stories.length === 0 ? (
            <div className="px-2 py-2 text-xs text-[var(--nova-text-faint)]">{t('storyPicker.empty')}</div>
          ) : stories.map((story) => {
            if (selectingForDelete) {
              const checked = deleteSelection.has(story.id)
              return (
                <button
                  key={story.id} type="button" aria-pressed={checked} onClick={() => toggleDelete(story.id)}
                  className={`flex w-full min-w-0 items-center gap-2 rounded-[var(--nova-radius)] px-2 py-1.5 text-left text-xs leading-5 transition-colors ${checked ? 'bg-[var(--nova-danger-bg)] text-[var(--nova-text)]' : 'text-[var(--nova-text-muted)] hover:bg-[var(--nova-hover)] hover:text-[var(--nova-text)]'}`}
                >
                  <span aria-hidden="true" className={`flex size-3.5 shrink-0 items-center justify-center rounded-[4px] border ${checked ? 'border-[var(--nova-danger)] bg-[var(--nova-danger)] text-white' : 'border-[var(--nova-border-strong)] bg-[var(--nova-surface)]'}`}>
                    {checked ? <Check className="size-2.5" strokeWidth={3} /> : null}
                  </span>
                  <span className="min-w-0 flex-1 truncate">{story.title}</span>
                </button>
              )
            }
            const selected = story.id === currentStoryId
            const lastTurnTime = story.updated_at ? formatDateTime(story.updated_at) : ''
            return (
              <button
                key={story.id} type="button" aria-label={story.title} aria-current={selected ? 'true' : undefined}
                onClick={() => { close(); onSelect(story.id) }}
                className={`flex w-full min-w-0 flex-col gap-0.5 rounded-[var(--nova-radius)] px-2 py-1.5 text-left text-xs leading-5 transition-colors ${selected ? 'bg-[var(--nova-active)] text-[var(--nova-text)]' : 'text-[var(--nova-text-muted)] hover:bg-[var(--nova-hover)] hover:text-[var(--nova-text)]'}`}
              >
                <span className="flex min-w-0 items-center gap-2">
                  <span className="min-w-0 flex-1 truncate">{story.title}</span>
                  {selected ? <Check className="size-3.5 shrink-0 text-[var(--nova-text-faint)]" /> : null}
                </span>
                <span className="flex min-w-0 items-center gap-2 text-[11px] leading-4 text-[var(--nova-text-faint)]">
                  <span className="min-w-0 truncate">{story.gameName ?? t('storyPicker.turnCount', { count: story.turn_count ?? 0 })}</span>
                  {lastTurnTime ? <><span aria-hidden="true">·</span><span className="min-w-0 truncate">{t('storyPicker.lastTurn', { time: lastTurnTime })}</span></> : null}
                </span>
              </button>
            )
          })}
        </div>

        <div className="shrink-0">
          {selectingForDelete ? (
            <div className="mt-1 flex flex-col gap-1 border-t border-[var(--nova-border)] bg-[var(--nova-surface-2)] pt-1">
              <div className="flex items-center justify-between gap-2 px-2 py-0.5 text-[11px] text-[var(--nova-text-faint)]">
                <span>{t('storyPicker.selectedCount', { count: selectedStories.length })}</span>
                <Button type="button" variant="ghost" size="xs" className="-mr-1" onClick={() => setDeleteSelection(allSelected ? new Set() : new Set(stories.map((s) => s.id)))}>
                  {t(allSelected ? 'storyPicker.clearSelection' : 'storyPicker.selectAll')}
                </Button>
              </div>
              <div className="flex gap-1">
                <Button type="button" variant="ghost" size="xs" className="flex-1" onClick={cancelDeleteSelection}>{t('common.cancel')}</Button>
                <Button type="button" variant="destructive" size="xs" className="flex-1" disabled={selectedStories.length === 0} onClick={() => { close(); setDeleteDialogOpen(true) }}>
                  <Trash2 data-icon="inline-start" />{t('storyPicker.deleteSelected', { count: selectedStories.length })}
                </Button>
              </div>
            </div>
          ) : (
            <div className="mt-1 flex flex-col gap-0.5 border-t border-[var(--nova-border)] bg-[var(--nova-surface-2)] pt-1">
              {titleMenu && !hideCreate && <Button variant="ghost" className="w-full justify-start" onClick={() => { close(); onCreate() }}><Plus />{t('chat.new')}</Button>}
              {onOpenHistory && <Button variant="ghost" className="w-full justify-start" onClick={() => { close(); onOpenHistory() }} aria-label={t('storyStage.turnNavigator.label')}><History />{t('storyStage.mobile.history')}</Button>}
              {currentStory && onRenameStory ? (
                <Button type="button" variant="ghost" size="xs" className="w-full justify-start gap-1.5 px-2 text-[var(--nova-text-muted)]" onClick={() => { close(); setRenameTitle(currentStory.title); setRenameError(''); setRenameStory(currentStory) }}>
                  <PencilLine data-icon="inline-start" />{t('storyPicker.renameCurrent')}
                </Button>
              ) : null}
              {stories.length > 0 && (
                <Button type="button" variant="ghost" size="xs" className="w-full justify-start gap-1.5 px-2 text-[var(--nova-text-faint)] hover:bg-[var(--nova-danger-bg)] hover:text-[var(--nova-danger)]" onClick={() => {
                  const init = stories.some((s) => s.id === currentStoryId) ? currentStoryId : stories[0]?.id
                  setDeleteSelection(new Set(init ? [init] : []))
                  setSelectingForDelete(true)
                }}>
                  <ListChecks data-icon="inline-start" />{t('storyPicker.batchDelete')}
                </Button>
              )}
            </div>
          )}
        </div>
      </PopoverContent>
    </Popover>
  )

  return (
    <>
      {sidebar ? (
        <div className="flex min-w-0 flex-col gap-1.5">
          <div className="flex items-center justify-between gap-2">
            <span className="shrink-0 text-[11px] font-medium text-[var(--nova-text-faint)]">{t('storyPicker.label')}</span>
            {createButton}
          </div>
          <div className="min-w-0 w-full">{selector}</div>
        </div>
      ) : (
        <div data-layout="inline" className="flex w-full min-w-0 flex-wrap items-center gap-1.5 sm:w-auto sm:flex-nowrap">
          <span className="shrink-0 text-[11px] font-medium text-[var(--nova-text-faint)]">{t('storyPicker.label')}</span>
          <div className="min-w-0 flex-1 basis-40 sm:w-[190px] sm:flex-none">{selector}</div>
          {createButton}
        </div>
      )}

      <ConfirmDialog
        open={deleteDialogOpen} onOpenChange={setDeleteDialogOpen}
        title={t('storyPicker.confirmDeleteTitle', { count: selectedStories.length })}
        description={t('storyPicker.confirmDeleteDescription')} confirmLabel={t('common.delete')} tone="danger"
        details={selectedStories.map((s) => s.title)}
        onConfirm={async () => {
          const ids = selectedStories.map((s) => s.id)
          if (!ids.length) return false
          await onDeleteStories(ids)
          cancelDeleteSelection()
        }}
      />

      <Dialog open={Boolean(renameStory)} onOpenChange={(next) => { if (!next && !renaming) { setRenameStory(null); setRenameError('') } }}>
        <DialogContent showCloseButton={false} className="max-w-md">
          <form className="grid gap-4" onSubmit={(e) => void submitRename(e)}>
            <DialogHeader>
              <DialogTitle>{t('storyPicker.renameTitle')}</DialogTitle>
              <DialogDescription>{t('storyPicker.renameDescription')}</DialogDescription>
            </DialogHeader>
            <Field data-invalid={Boolean(renameError)}>
              <FieldLabel htmlFor="story-rename-title">{t('storyPicker.renameLabel')}</FieldLabel>
              <Input id="story-rename-title" value={renameTitle} maxLength={80} autoFocus aria-invalid={Boolean(renameError)} disabled={renaming} onChange={(e) => { setRenameTitle(e.target.value); if (renameError) setRenameError('') }} />
              <FieldError>{renameError}</FieldError>
            </Field>
            <DialogFooter>
              <Button type="button" variant="outline" disabled={renaming} onClick={() => setRenameStory(null)}>{t('common.cancel')}</Button>
              <Button type="submit" disabled={renaming}>
                {renaming ? <Spinner /> : <PencilLine data-icon="inline-start" />}
                {t(renaming ? 'storyPicker.renameSaving' : 'storyPicker.renameSave')}
              </Button>
            </DialogFooter>
          </form>
        </DialogContent>
      </Dialog>
    </>
  )
}
