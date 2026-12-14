import { useEffect, useMemo, useState } from 'react'
import { FilePlus2, FolderPlus, Plus } from 'lucide-react'
import { useTranslation } from 'react-i18next'
import { Button } from '@/components/ui/button'
import { Dialog, DialogContent, DialogDescription, DialogFooter, DialogHeader, DialogTitle } from '@/components/ui/dialog'
import { DropdownMenu, DropdownMenuContent, DropdownMenuGroup, DropdownMenuItem, DropdownMenuTrigger } from '@/components/ui/dropdown-menu'
import { Field, FieldGroup, FieldLabel } from '@/components/ui/field'
import { Input } from '@/components/ui/input'
import { Select, SelectContent, SelectGroup, SelectItem, SelectTrigger, SelectValue } from '@/components/ui/select'
import { fetchProjectSettings } from '@/features/settings/api'
import type { ChapterStructure, ChapterSummary, InsertPosition, ManuscriptInsertInput, ManuscriptMutationResult } from '@/lib/api'
import type { ChapterOutlineVolume } from './ChapterOutlineList'
import { allocateChapterPath, allocateVolumePath, InvalidManuscriptFormatError } from './manuscript-paths'
import '@/components/file-tree/FileTreeMenu.css'

export interface ManuscriptCreateRequest {
  kind: 'chapter' | 'volume' | 'section'
  parentPath?: string
  anchorPath?: string
  anchorTitle?: string
  position?: InsertPosition
}

export function ManuscriptCreateMenu({ structure, onSelect }: { structure: ChapterStructure; onSelect: (request: ManuscriptCreateRequest) => void }) {
  const { t } = useTranslation()
  return (
    <DropdownMenu>
      <DropdownMenuTrigger asChild><Button type="button" variant="ghost" size="icon-xs" aria-label={t('planning.create.openMenu')}><Plus /></Button></DropdownMenuTrigger>
      <DropdownMenuContent align="end" className="nova-file-tree-menu-surface nova-file-tree-menu-radix">
        <DropdownMenuGroup>
          {structure !== 'chapters' && <DropdownMenuItem className="nova-file-tree-menu-item" onSelect={() => onSelect({ kind: 'volume' })}><FolderPlus />{t('planning.create.volume')}</DropdownMenuItem>}
          <DropdownMenuItem className="nova-file-tree-menu-item" onSelect={() => onSelect({ kind: 'chapter' })}><FilePlus2 />{t('planning.create.chapter')}</DropdownMenuItem>
          {structure === 'sections' && <DropdownMenuItem className="nova-file-tree-menu-item" onSelect={() => onSelect({ kind: 'section' })}><FilePlus2 />{t('bookStructure.section')}</DropdownMenuItem>}
        </DropdownMenuGroup>
      </DropdownMenuContent>
    </DropdownMenu>
  )
}

interface ManuscriptCreateDialogProps {
  projectId: string
  structure: ChapterStructure
  request: ManuscriptCreateRequest | null
  chapters: ChapterSummary[]
  containers: ChapterOutlineVolume[]
  defaultParentPath: string
  onOpenChange: (open: boolean) => void
  onCreateItem?: (path: string, type: 'file' | 'dir') => Promise<void>
  onInsertItem?: (input: ManuscriptInsertInput) => Promise<ManuscriptMutationResult>
  onCreated: (path: string, type: 'file' | 'dir', result?: ManuscriptMutationResult) => void | Promise<void>
}

export function ManuscriptCreateDialog({ projectId, structure, request, chapters, containers, defaultParentPath, onOpenChange, onCreateItem, onInsertItem, onCreated }: ManuscriptCreateDialogProps) {
  const { t } = useTranslation()
  const [title, setTitle] = useState('')
  const [parentPath, setParentPath] = useState('')
  const [error, setError] = useState('')
  const [submitting, setSubmitting] = useState(false)
  const kind = request?.kind || 'chapter'
  const position: InsertPosition = request?.position || 'append'
  const isAnchored = Boolean(request?.anchorPath && (position === 'before' || position === 'after'))
  const root = kind === 'volume' || (kind === 'chapter' && structure === 'chapters') || isAnchored
  const parents = containers.filter((item) => item.key.split('/').length - 1 === (kind === 'section' ? 2 : 1))
  const dialogTitleKey = isAnchored
    ? kind === 'section'
      ? (position === 'before' ? 'bookStructure.insertSectionBefore' : 'bookStructure.insertSectionAfter')
      : (position === 'before' ? 'bookStructure.insertChapterBefore' : 'bookStructure.insertChapterAfter')
    : (kind === 'section' ? 'bookStructure.section' : kind === 'volume' ? 'planning.create.volume' : 'planning.create.chapter')

  const shiftCount = useMemo(() => {
    if (!request || kind === 'volume' || !onInsertItem) return 0
    const ordered = kind === 'section'
      ? chapters.filter((ch) => ch.path.slice(0, ch.path.lastIndexOf('/')) === parentPath).map((ch) => ch.path)
      : structure === 'sections'
        ? containers.filter((item) => item.key.split('/').length === 3).map((item) => item.key)
        : chapters.map((ch) => ch.path)
    if (ordered.length === 0) return 0
    if (isAnchored && request.anchorPath) {
      const idx = ordered.indexOf(request.anchorPath)
      return idx < 0 ? 0 : Math.max(0, ordered.length - (position === 'before' ? idx : idx + 1))
    }
    if (!parentPath || kind === 'section' || structure === 'chapters') return 0
    const volumes = containers.filter((item) => item.key.split('/').length === 2).map((item) => item.key)
    const idx = volumes.indexOf(parentPath)
    if (idx < 0 || idx === volumes.length - 1) return 0
    const following = new Set(volumes.slice(idx + 1))
    return ordered.filter((path) => following.has(path.split('/').slice(0, 2).join('/'))).length
  }, [chapters, containers, isAnchored, kind, onInsertItem, parentPath, position, request, structure])

  useEffect(() => {
    if (!request) return
    setTitle(''); setError('')
    setParentPath(
      isAnchored ? (request.anchorPath ? request.anchorPath.slice(0, request.anchorPath.lastIndexOf('/')) : '')
        : root ? 'chapters'
          : request.parentPath || parents.find((item) => defaultParentPath === item.key || defaultParentPath.startsWith(`${item.key}/`))?.key || parents[0]?.key || '',
    )
    // Only reset inputs when opening a fresh request, not on background snapshot refreshes.
    // eslint-disable-next-line react-hooks/exhaustive-deps
  }, [request])

  const submit = async () => {
    if (!title.trim() || !parentPath || submitting) return
    setSubmitting(true); setError('')
    try {
      const type = kind === 'volume' || (kind === 'chapter' && structure === 'sections') ? 'dir' : 'file'
      if (kind !== 'volume' && onInsertItem) {
        const result = await onInsertItem({ kind, title: title.trim(), parent_path: isAnchored ? undefined : parentPath, anchor_path: isAnchored ? request?.anchorPath : undefined, position })
        onOpenChange(false)
        if (result.created_path) await onCreated(result.created_path, type, result)
        return
      }
      if (!onCreateItem) return
      const settings = await fetchProjectSettings(projectId)
      let path: string
      if (kind === 'volume') {
        path = allocateVolumePath({ volumePaths: containers.filter((item) => item.key.split('/').length === 2).map((item) => item.key), title, format: settings.effective.volume_dir_format })
      } else {
        const existing = kind === 'section'
          ? chapters.filter((ch) => ch.path.slice(0, ch.path.lastIndexOf('/')) === parentPath)
          : structure === 'sections'
            ? containers.filter((item) => item.key.split('/').length === 3).flatMap((item) => ['md', 'txt'].map((ext) => ({ path: `${item.key}.${ext}`, index: item.index || 0 })))
            : chapters
        path = allocateChapterPath({
          chapters: existing, title, volumePath: parentPath,
          format: kind === 'section' ? 's{order:05}-{chapter}-{title}.md' : settings.effective.chapter_filename_format,
          chapterLabel: (order) => t(kind === 'section' ? 'bookStructure.sectionOrdinal' : 'planning.create.chapterOrdinal', { order }),
        })
        if (type === 'dir') path = path.replace(/\.(md|txt)$/i, '')
      }
      await onCreateItem(path, type)
      onOpenChange(false)
      await onCreated(path, type)
    } catch (cause) {
      console.error('Creating manuscript item failed', { projectId, kind, position, cause })
      setError(cause instanceof InvalidManuscriptFormatError ? t('planning.create.invalidFormat') : cause instanceof Error ? cause.message : String(cause))
    } finally { setSubmitting(false) }
  }

  return (
    <Dialog open={request !== null} onOpenChange={(open) => { if (!submitting) onOpenChange(open) }}>
      <DialogContent>
        <DialogHeader>
          <DialogTitle>{t(dialogTitleKey)}</DialogTitle>
          <DialogDescription className={isAnchored && request?.anchorTitle ? 'truncate' : 'sr-only'}>
            {isAnchored && request?.anchorTitle ? request.anchorTitle : t('bookStructure.manuscript')}
          </DialogDescription>
        </DialogHeader>
        <FieldGroup>
          <Field>
            <FieldLabel htmlFor="manuscript-title">{t('bookStructure.itemTitle')}</FieldLabel>
            <Input id="manuscript-title" value={title} autoFocus disabled={submitting} onChange={(e) => setTitle(e.target.value)} onKeyDown={(e) => { if (e.key === 'Enter') { e.preventDefault(); void submit() } }} />
          </Field>
          {!root ? (
            <Field>
              <FieldLabel>{t('bookStructure.parent')}</FieldLabel>
              <Select value={parentPath} onValueChange={setParentPath} disabled={submitting}>
                <SelectTrigger className="w-full" aria-label={t('bookStructure.parent')}><SelectValue /></SelectTrigger>
                <SelectContent><SelectGroup>{parents.map((p) => <SelectItem key={p.key} value={p.key}>{p.breadcrumb || p.label}</SelectItem>)}</SelectGroup></SelectContent>
              </Select>
              {parents.length === 0 ? <p className="text-sm text-muted-foreground">{t('bookStructure.noParent')}</p> : null}
            </Field>
          ) : null}
          {shiftCount > 0 ? <p className="text-xs text-muted-foreground">{t(kind === 'section' ? 'bookStructure.insertShiftSections' : 'bookStructure.insertShiftChapters', { count: shiftCount })}</p> : null}
          {error ? <p role="alert" className="text-sm text-destructive">{error}</p> : null}
        </FieldGroup>
        <DialogFooter>
          <Button variant="outline" disabled={submitting} onClick={() => onOpenChange(false)}>{t('common.cancel')}</Button>
          <Button disabled={!title.trim() || !parentPath || submitting} onClick={() => void submit()}>{t(submitting ? 'common.saving' : isAnchored ? 'bookStructure.insertAction' : 'common.create')}</Button>
        </DialogFooter>
      </DialogContent>
    </Dialog>
  )
}
