import { Fragment, useEffect, useId, useState, type KeyboardEvent, type MouseEvent, type ReactNode } from 'react'
import { ArrowDownFromLine, ArrowUpFromLine, AtSign, Columns2, Copy, CopyPlus, Download, FilePlus2, FolderOpen, FolderSearch, MoreHorizontal, Pencil, Trash2, type LucideIcon } from 'lucide-react'
import { useTranslation } from 'react-i18next'
import { Button } from '@/components/ui/button'
import { Checkbox } from '@/components/ui/checkbox'
import { ContextMenu, ContextMenuContent, ContextMenuItem, ContextMenuSeparator, ContextMenuTrigger } from '@/components/ui/context-menu'
import { Dialog, DialogContent, DialogDescription, DialogFooter, DialogHeader, DialogTitle } from '@/components/ui/dialog'
import { Input } from '@/components/ui/input'
import { DeleteConfirmDialog } from '@/components/Sidebar/DeleteConfirmDialog'
import { FileTreeMenuShortcut } from '@/components/file-tree/FileTreeMenu'
import { writeClipboardText } from '@/components/file-tree/paths'
import { fileTreeMenuPlatformPresentation } from '@/components/file-tree/platform'
import { absoluteProjectPath, nextProjectFileDuplicatePath } from '@/features/project-explorer/operations'
import { revealProjectFile } from '@/lib/api-client/project-files'
import { toast } from '@/lib/toast'
import { workspaceFileName } from '@/lib/workspace-path'

export interface OutlineFileMenuOperations {
  projectId: string; workspace?: string; getExistingPaths: () => readonly string[]; onCopyItem?: (from: string, to: string) => Promise<void>
}
export interface OutlineFileActionHandlers {
  onOpenInReference?: (path: string) => void; onReferenceFile?: (path: string) => void; onRevealFile?: (path: string) => void | Promise<void>
  onRenameItem?: (path: string, newName: string) => Promise<void>; onDeleteItem?: (path: string) => Promise<void>
  onDeleteWithRenumber?: (path: string, renumber: boolean) => Promise<void>; onCreateChapter?: (volumePath: string) => void
  onInsertBefore?: (anchorPath: string) => void; onInsertAfter?: (anchorPath: string) => void; onExportTxt?: (targetPath: string) => void
}
type MenuAction = { label: string; Icon: LucideIcon; shortcut?: ReactNode; danger?: boolean; onSelect: () => void }
type MaybeAction = MenuAction | false | '' | null | undefined

/** File actions shared by the discoverable trigger and the native context-menu gesture. */
export function OutlineFileActions({
  path, children, triggerPlacement = 'center', showTrigger = true, fileOperations,
  onOpenInReference, onReferenceFile, onRevealFile, onRenameItem, onDeleteItem, onDeleteWithRenumber,
  deleteRenumberLabel, onCreateChapter, createChapterLabel, onInsertBefore, insertBeforeLabel, onInsertAfter, insertAfterLabel, onExportTxt,
}: OutlineFileActionHandlers & {
  path: string; children: ReactNode; triggerPlacement?: 'center' | 'top'; showTrigger?: boolean; fileOperations?: OutlineFileMenuOperations
  deleteRenumberLabel?: string; createChapterLabel?: string; insertBeforeLabel?: string; insertAfterLabel?: string
}) {
  const { t } = useTranslation()
  const [renameOpen, setRenameOpen] = useState(false)
  const [deleteOpen, setDeleteOpen] = useState(false)
  const [renumberAfterDelete, setRenumberAfterDelete] = useState(true)
  const renumberCheckboxId = useId()
  const canDelete = Boolean(onDeleteWithRenumber || onDeleteItem)
  useEffect(() => { if (deleteOpen) setRenumberAfterDelete(true) }, [deleteOpen])

  const platform = fileTreeMenuPlatformPresentation()
  const runOp = (label: string, op: Promise<unknown>, toastKey: string, withDesc = true) => {
    void op.catch((cause) => {
      console.error(`[OutlineFileActions] ${label} failed`, { path, cause })
      toast.error(t(toastKey), withDesc ? { description: cause instanceof Error ? cause.message : String(cause) } : undefined)
    })
  }
  const copyPath = (relative: boolean) =>
    runOp('copying outline file path', writeClipboardText(relative || !fileOperations?.workspace ? path : absoluteProjectPath(fileOperations.workspace, path)), 'files.tree.copyPathFailed', false)
  const item = (key: string, Icon: LucideIcon, onSelect: () => void, extra?: Pick<MenuAction, 'shortcut' | 'danger'>): MenuAction => ({ label: t(key), Icon, onSelect, ...extra })

  const rawGroups: MaybeAction[][] = [
    [
      onCreateChapter && item(createChapterLabel || 'planning.create.inVolume', FilePlus2, () => onCreateChapter(path)),
      onInsertBefore && item(insertBeforeLabel || 'bookStructure.insertChapterBefore', ArrowUpFromLine, () => onInsertBefore(path)),
      onInsertAfter && item(insertAfterLabel || 'bookStructure.insertChapterAfter', ArrowDownFromLine, () => onInsertAfter(path)),
    ],
    [
      onOpenInReference && item('sidebar.openInReference', Columns2, () => onOpenInReference(path)),
      onReferenceFile && item('sidebar.referenceToChat', AtSign, () => onReferenceFile(path)),
      onExportTxt && item('home.exportTxt', Download, () => onExportTxt(path)),
    ],
    [
      fileOperations?.workspace ? item('sidebar.copyPath', Copy, () => copyPath(false), { shortcut: platform.copyPath }) : false,
      fileOperations && item('sidebar.copyRelativePath', Copy, () => copyPath(true), { shortcut: platform.copyRelativePath }),
      fileOperations?.onCopyItem && item('sidebar.duplicate', CopyPlus, () => runOp('duplicating outline file', fileOperations.onCopyItem!(path, nextProjectFileDuplicatePath(fileOperations.getExistingPaths(), path)), 'files.operation.failed')),
      onRevealFile && item('sidebar.revealInProjectFiles', FolderSearch, () => { void onRevealFile(path) }),
      fileOperations?.projectId ? item(platform.revealKey, FolderOpen, () => runOp('revealing outline file', revealProjectFile(fileOperations.projectId, path), 'files.tree.revealFailed')) : false,
    ],
    [
      onRenameItem && item('sidebar.renameFile', Pencil, () => setRenameOpen(true)),
      canDelete && item('sidebar.delete', Trash2, () => setDeleteOpen(true), { shortcut: platform.delete, danger: true }),
    ],
  ]
  const groups = rawGroups.map((g) => g.filter((a): a is MenuAction => Boolean(a))).filter((g) => g.length > 0)
  if (groups.length === 0) return <>{children}</>

  const handleKeyDown = (e: KeyboardEvent<HTMLDivElement>) => {
    const cmd = e.metaKey || e.ctrlKey
    if (cmd && e.altKey && e.key.toLowerCase() === 'c' && fileOperations && (e.shiftKey || fileOperations.workspace)) { e.preventDefault(); e.stopPropagation(); copyPath(e.shiftKey) }
    else if ((e.key === 'Delete' || (e.key === 'Backspace' && cmd)) && canDelete) { e.preventDefault(); e.stopPropagation(); setDeleteOpen(true) }
  }
  const openFromTrigger = (e: MouseEvent<HTMLButtonElement>) => {
    e.preventDefault(); e.stopPropagation()
    const r = e.currentTarget.getBoundingClientRect()
    e.currentTarget.dispatchEvent(new window.MouseEvent('contextmenu', { bubbles: true, cancelable: true, clientX: r.right, clientY: r.bottom }))
  }

  return (
    <>
      <ContextMenu>
        <ContextMenuTrigger asChild>
          <div className="group relative min-w-0" onKeyDown={handleKeyDown}>
            {children}
            {showTrigger && (
              <button type="button" aria-label={t('sidebar.moreActions')} aria-haspopup="menu" onPointerDown={(e) => e.stopPropagation()} onClick={openFromTrigger} className={`pointer-events-none absolute right-1 z-10 flex h-6 w-6 items-center justify-center rounded text-[var(--nova-text-faint)] opacity-0 transition-opacity hover:bg-[var(--nova-hover)] hover:text-[var(--nova-text)] focus-visible:pointer-events-auto focus-visible:opacity-100 group-hover:pointer-events-auto group-hover:opacity-100 max-md:pointer-events-auto max-md:opacity-100 ${triggerPlacement === 'top' ? 'top-1' : 'top-1/2 -translate-y-1/2'}`}>
                <MoreHorizontal className="h-3.5 w-3.5" />
              </button>
            )}
          </div>
        </ContextMenuTrigger>
        <ContextMenuContent className="nova-file-tree-menu-surface nova-file-tree-menu-radix">
          {groups.map((group, idx) => (
            <Fragment key={idx}>
              {idx > 0 && <ContextMenuSeparator className="nova-file-tree-menu-separator" />}
              {group.map(({ label, Icon, shortcut, danger, onSelect }) => (
                <ContextMenuItem key={label} className="nova-file-tree-menu-item" variant={danger ? 'destructive' : 'default'} onSelect={onSelect}>
                  <Icon className="h-3.5 w-3.5" />{label}{shortcut && <FileTreeMenuShortcut>{shortcut}</FileTreeMenuShortcut>}
                </ContextMenuItem>
              ))}
            </Fragment>
          ))}
        </ContextMenuContent>
      </ContextMenu>
      {onRenameItem && renameOpen && <RenameOutlineItemDialog path={path} onOpenChange={setRenameOpen} onSubmit={(name) => onRenameItem(path, name)} />}
      {canDelete && deleteOpen && (
        <DeleteConfirmDialog
          open={deleteOpen} path={path} onOpenChange={setDeleteOpen}
          detailContent={onDeleteWithRenumber ? (
            <label htmlFor={renumberCheckboxId} className="flex cursor-pointer items-center gap-2 text-xs text-[var(--nova-text-muted)] select-none">
              <Checkbox id={renumberCheckboxId} checked={renumberAfterDelete} onCheckedChange={(c) => setRenumberAfterDelete(c === true)} />
              <span>{t(deleteRenumberLabel || 'bookStructure.deleteRenumberChapters')}</span>
            </label>
          ) : undefined}
          onConfirm={() => (onDeleteWithRenumber ? onDeleteWithRenumber(path, renumberAfterDelete) : onDeleteItem!(path))}
        />
      )}
    </>
  )
}

function RenameOutlineItemDialog({ path, onOpenChange, onSubmit }: { path: string; onOpenChange: (open: boolean) => void; onSubmit: (value: string) => Promise<void> }) {
  const { t } = useTranslation()
  const [value, setValue] = useState(() => workspaceFileName(path))
  const [error, setError] = useState('')
  const [submitting, setSubmitting] = useState(false)
  const submit = async () => {
    const trimmed = value.trim()
    if (!trimmed || submitting) return
    setSubmitting(true); setError('')
    try { await onSubmit(trimmed); onOpenChange(false) }
    catch (e) { setError(e instanceof Error ? e.message : String(e)) }
    finally { setSubmitting(false) }
  }
  return (
    <Dialog open onOpenChange={onOpenChange}>
      <DialogContent className="border-[var(--nova-border)] bg-[var(--nova-surface)] text-[var(--nova-text)]">
        <DialogHeader>
          <DialogTitle>{t('sidebar.rename')}</DialogTitle>
          <DialogDescription className="text-[var(--nova-text-muted)]">{path ? t('sidebar.currentTarget', { path }) : t('sidebar.renameDescription')}</DialogDescription>
        </DialogHeader>
        <div className="space-y-2">
          <label className="text-xs text-[var(--nova-text-muted)]" htmlFor="file-operation-input">{t('sidebar.newName')}</label>
          <Input id="file-operation-input" value={value} autoFocus onChange={(e) => setValue(e.target.value)} onKeyDown={(e) => { if (e.key === 'Enter') { e.preventDefault(); void submit() } }} className="border-[var(--nova-border)] bg-[var(--nova-surface-2)] text-[var(--nova-text)]" />
          {error && <div className="text-xs text-[var(--nova-danger)]">{error}</div>}
        </div>
        <DialogFooter>
          <Button variant="outline" onClick={() => onOpenChange(false)} disabled={submitting}>{t('common.cancel')}</Button>
          <Button onClick={() => void submit()} disabled={!value.trim() || submitting}>{t('common.confirm')}</Button>
        </DialogFooter>
      </DialogContent>
    </Dialog>
  )
}
