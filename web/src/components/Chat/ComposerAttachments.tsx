import { createContext, useCallback, useContext, useEffect, useRef, useState, type ClipboardEvent, type DragEvent, type ReactNode } from 'react'
import { FileTextIcon, ImageIcon, Music2Icon, PaperclipIcon, VideoIcon, XIcon } from 'lucide-react'
import { useTranslation } from 'react-i18next'
import { ImagePreviewDialog } from '@/components/common/ImagePreviewDialog'
import { Button } from '@/components/ui/button'
import {
  chatAttachmentImageURL, MAX_CHAT_ATTACHMENT_BYTES, MAX_CHAT_ATTACHMENT_FILES, MAX_CHAT_ATTACHMENTS_BYTES,
  type ChatAttachmentDescriptor, type ChatAttachmentScope,
} from '@/lib/chat-attachments'
import { toast } from '@/lib/toast'
import { cn } from '@/lib/utils'

interface ComposerAttachment { id: string; file: File; previewURL: string }

const attachmentDrafts = new Map<string, File[]>()
const MAX_ATTACHMENT_DRAFTS = 8
const PREVIEWABLE_IMAGE_TYPES = new Set(['image/jpeg', 'image/png', 'image/gif', 'image/webp'])
const AttachmentPreviewScopeContext = createContext<{ projectId: string; scope?: ChatAttachmentScope }>({ projectId: '' })

const isPreviewableImage = (mediaType?: string) => PREVIEWABLE_IMAGE_TYPES.has((mediaType || '').toLowerCase().trim())
const formatBytes = (bytes: number) => (bytes >= 1024 * 1024 ? `${Math.round(bytes / (1024 * 1024))} MB` : `${Math.round(bytes / 1024)} KB`)
const attachmentItemID = (index: number) => (typeof crypto.randomUUID === 'function' ? crypto.randomUUID() : `${Date.now()}-${index}`)
const draftItems = (key: string): ComposerAttachment[] => (key ? (attachmentDrafts.get(key) || []).map((file, i) => ({ id: attachmentItemID(i), file, previewURL: URL.createObjectURL(file) })) : [])

function rememberAttachmentDraft(key: string, files: File[]) {
  if (!key) return
  attachmentDrafts.delete(key)
  if (files.length) attachmentDrafts.set(key, [...files])
  while (attachmentDrafts.size > MAX_ATTACHMENT_DRAFTS) {
    const oldest = attachmentDrafts.keys().next().value
    if (oldest === undefined) break
    attachmentDrafts.delete(oldest)
  }
}

export function AttachmentPreviewScopeProvider({ projectId = '', scope, children }: { projectId?: string; scope?: ChatAttachmentScope; children: ReactNode }): ReactNode {
  return <AttachmentPreviewScopeContext.Provider value={{ projectId, scope }}>{children}</AttachmentPreviewScopeContext.Provider>
}

export function useComposerAttachments(enabled = true, draftKey?: string) {
  const { t } = useTranslation()
  const key = draftKey?.trim() || ''
  const [items, setItems] = useState<ComposerAttachment[]>(() => draftItems(key))
  const inputRef = useRef<HTMLInputElement>(null)
  const itemsRef = useRef(items)
  const draftKeyRef = useRef(key)

  useEffect(() => () => { itemsRef.current.forEach((i) => URL.revokeObjectURL(i.previewURL)) }, [])
  useEffect(() => {
    if (draftKeyRef.current === key) return
    itemsRef.current.forEach((i) => URL.revokeObjectURL(i.previewURL))
    const next = draftItems(key)
    draftKeyRef.current = key; itemsRef.current = next; setItems(next)
    if (inputRef.current) inputRef.current.value = ''
  }, [key])

  const commit = useCallback((next: ComposerAttachment[]) => {
    itemsRef.current = next; setItems(next)
    rememberAttachmentDraft(key, next.map((i) => i.file))
  }, [key])

  const addFiles = useCallback((files: File[]) => {
    if (!enabled || !files.length) return
    const next = [...itemsRef.current]
    let totalBytes = next.reduce((s, i) => s + i.file.size, 0)
    const known = new Set(next.map((i) => i.file))
    let rejectedCount = false, rejectedTotal = false
    for (const file of files) {
      if (known.has(file)) continue
      if (file.size > MAX_CHAT_ATTACHMENT_BYTES) { toast.error(t('chat.attachment.fileTooLarge', { name: file.name, maximum: formatBytes(MAX_CHAT_ATTACHMENT_BYTES) })); continue }
      if (next.length >= MAX_CHAT_ATTACHMENT_FILES) { rejectedCount = true; continue }
      if (totalBytes + file.size > MAX_CHAT_ATTACHMENTS_BYTES) { rejectedTotal = true; continue }
      known.add(file); totalBytes += file.size
      next.push({ id: attachmentItemID(next.length), file, previewURL: URL.createObjectURL(file) })
    }
    commit(next)
    if (rejectedCount) toast.error(t('chat.attachment.tooMany', { maximum: MAX_CHAT_ATTACHMENT_FILES }))
    if (rejectedTotal) toast.error(t('chat.attachment.totalTooLarge', { maximum: formatBytes(MAX_CHAT_ATTACHMENTS_BYTES) }))
  }, [commit, enabled, t])

  const remove = useCallback((id: string) => {
    const removed = itemsRef.current.find((i) => i.id === id)
    if (removed) URL.revokeObjectURL(removed.previewURL)
    commit(itemsRef.current.filter((i) => i.id !== id))
  }, [commit])

  const clear = useCallback(() => {
    itemsRef.current.forEach((i) => URL.revokeObjectURL(i.previewURL))
    commit([])
    if (inputRef.current) inputRef.current.value = ''
  }, [commit])

  const openPicker = useCallback(() => { if (enabled) inputRef.current?.click() }, [enabled])
  const handleFileTransfer = useCallback((e: ClipboardEvent<HTMLElement> | DragEvent<HTMLElement>, list: FileList) => {
    if (!enabled) return
    const files = Array.from(list)
    if (!files.length) return
    e.preventDefault()
    addFiles(files)
  }, [addFiles, enabled])

  return {
    files: items.map((i) => i.file), items, addFiles, clear, openPicker, remove,
    input: <input ref={inputRef} type="file" multiple hidden aria-label={t('chat.attachment.add')} onChange={(e) => { addFiles(Array.from(e.currentTarget.files || [])); e.currentTarget.value = '' }} />,
    dropProps: {
      onPaste: (e: ClipboardEvent<HTMLElement>) => handleFileTransfer(e, e.clipboardData.files),
      onDragOver: (e: DragEvent<HTMLElement>) => { if (enabled && Array.from(e.dataTransfer.types).includes('Files')) { e.preventDefault(); e.dataTransfer.dropEffect = 'copy' } },
      onDrop: (e: DragEvent<HTMLElement>) => handleFileTransfer(e, e.dataTransfer.files),
    },
  }
}

function InlineAttachmentChip({ filename, mediaType, previewURL, canOpenPreview, previewLabel, removeLabel, onRemove, className }: {
  filename?: string; mediaType: string; previewURL: string; canOpenPreview: boolean; previewLabel: string; removeLabel?: string; onRemove?: () => void; className: string
}) {
  const isImage = mediaType.startsWith('image/'), isVideo = mediaType.startsWith('video/')
  const FallbackIcon = isImage ? ImageIcon : isVideo ? VideoIcon : mediaType.startsWith('audio/') ? Music2Icon : mediaType.startsWith('application/') || mediaType.startsWith('text/') ? FileTextIcon : PaperclipIcon
  const label = filename || (isImage ? 'Image' : 'Attachment')
  const body = (
    <>
      <div className="flex size-5 shrink-0 items-center justify-center overflow-hidden rounded bg-background">
        {isImage && previewURL ? <img alt={filename || 'Image'} className="size-full rounded object-cover" height={20} src={previewURL} width={20} />
          : isVideo && previewURL ? <video className="size-full object-cover" muted src={previewURL} />
            : <FallbackIcon className="size-3 text-muted-foreground" />}
      </div>
      <div className="min-w-0 flex-1"><span className="block truncate">{label}</span></div>
    </>
  )
  return (
    <div className={cn('group relative flex h-8 cursor-pointer select-none items-center gap-1.5 rounded-md border border-border px-1.5 font-medium text-sm transition-all hover:bg-accent hover:text-accent-foreground dark:hover:bg-accent/50', className)}>
      {canOpenPreview
        ? <ImagePreviewDialog src={previewURL} title={label} alt={label}><button type="button" className="flex min-w-0 flex-1 items-center gap-1.5 text-left" aria-label={previewLabel}>{body}</button></ImagePreviewDialog>
        : <div className="flex min-w-0 flex-1 items-center gap-1.5">{body}</div>}
      {onRemove && (
        <Button aria-label={removeLabel || 'Remove'} className="size-5 rounded p-0 opacity-0 transition-opacity group-hover:opacity-100 [&>svg]:size-2.5" onClick={(e) => { e.stopPropagation(); onRemove() }} type="button" variant="ghost">
          <XIcon /><span className="sr-only">{removeLabel || 'Remove'}</span>
        </Button>
      )}
    </div>
  )
}

export function ComposerAttachmentTray({ items, onRemove }: { items: ComposerAttachment[]; onRemove: (id: string) => void }) {
  const { t } = useTranslation()
  if (!items.length) return null
  return (
    <div className="mb-2 flex max-w-full flex-wrap items-start gap-2">
      {items.map((item) => (
        <InlineAttachmentChip
          key={item.id} filename={item.file.name} mediaType={item.file.type || 'application/octet-stream'} previewURL={item.previewURL}
          canOpenPreview={isPreviewableImage(item.file.type)} previewLabel={t('chat.attachment.preview', { name: item.file.name })}
          removeLabel={t('chat.attachment.remove', { name: item.file.name })} onRemove={() => onRemove(item.id)}
          className="max-w-[min(18rem,100%)] border-[var(--nova-border)] bg-[var(--nova-surface-2)] text-xs text-[var(--nova-text)]"
        />
      ))}
    </div>
  )
}

export function SentMessageAttachments({ attachments }: { attachments?: ChatAttachmentDescriptor[] }) {
  const { t } = useTranslation()
  const { projectId, scope } = useContext(AttachmentPreviewScopeContext)
  if (!attachments?.length) return null
  return (
    <div data-testid="sent-message-attachments" className="mb-1.5 flex max-w-full flex-wrap items-start gap-1.5 border-b border-current/10 pb-1.5">
      {attachments.map((att, index) => {
        const previewURL = projectId && scope && att.id && isPreviewableImage(att.media_type) ? chatAttachmentImageURL(projectId, scope, att.id) : ''
        return (
          <InlineAttachmentChip
            key={`${att.id || att.name}:${index}`} filename={att.name} mediaType={att.media_type || 'application/octet-stream'}
            previewURL={previewURL} canOpenPreview={Boolean(previewURL)} previewLabel={t('chat.attachment.preview', { name: att.name })}
            className="h-8 max-w-[min(18rem,100%)] border-current/15 bg-black/5 text-[11px] text-current dark:bg-white/5"
          />
        )
      })}
    </div>
  )
}
