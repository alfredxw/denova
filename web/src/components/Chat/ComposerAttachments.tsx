import {
  createContext,
  useCallback,
  useContext,
  useEffect,
  useRef,
  useState,
  type ClipboardEvent,
  type DragEvent,
  type ReactNode,
} from 'react'
import { toast } from '@/lib/toast'
import { useTranslation } from 'react-i18next'
import { FileTextIcon, ImageIcon, Music2Icon, PaperclipIcon, VideoIcon, XIcon } from 'lucide-react'
import { Button } from '@/components/ui/button'
import { cn } from '@/lib/utils'
import { ImagePreviewDialog } from '@/components/common/ImagePreviewDialog'
import {
  chatAttachmentImageURL,
  MAX_CHAT_ATTACHMENT_BYTES,
  MAX_CHAT_ATTACHMENT_FILES,
  MAX_CHAT_ATTACHMENTS_BYTES,
  type ChatAttachmentDescriptor,
  type ChatAttachmentScope,
} from '@/lib/chat-attachments'

interface ComposerAttachment {
  id: string
  file: File
  previewURL: string
}

const attachmentDrafts = new Map<string, File[]>()
const MAX_ATTACHMENT_DRAFTS = 8
const PREVIEWABLE_IMAGE_TYPES = new Set(['image/jpeg', 'image/png', 'image/gif', 'image/webp'])

interface AttachmentPreviewScopeValue {
  projectId: string
  scope?: ChatAttachmentScope
}

interface AttachmentPreviewScopeProviderProps {
  projectId?: string
  scope?: ChatAttachmentScope
  children: ReactNode
}

const AttachmentPreviewScopeContext = createContext<AttachmentPreviewScopeValue>({ projectId: '' })

export function AttachmentPreviewScopeProvider({
  projectId = '',
  scope,
  children,
}: AttachmentPreviewScopeProviderProps): ReactNode {
  return <AttachmentPreviewScopeContext.Provider value={{ projectId, scope }}>{children}</AttachmentPreviewScopeContext.Provider>
}

export function useComposerAttachments(enabled = true, draftKey?: string) {
  const { t } = useTranslation()
  const normalizedDraftKey = draftKey?.trim() || ''
  const [items, setItems] = useState<ComposerAttachment[]>(() => draftItems(normalizedDraftKey))
  const inputRef = useRef<HTMLInputElement>(null)
  const itemsRef = useRef(items)
  const draftKeyRef = useRef(normalizedDraftKey)

  useEffect(() => () => {
    for (const item of itemsRef.current) URL.revokeObjectURL(item.previewURL)
  }, [])

  useEffect(() => {
    if (draftKeyRef.current === normalizedDraftKey) return
    for (const item of itemsRef.current) URL.revokeObjectURL(item.previewURL)
    const next = draftItems(normalizedDraftKey)
    draftKeyRef.current = normalizedDraftKey
    itemsRef.current = next
    setItems(next)
    if (inputRef.current) inputRef.current.value = ''
  }, [normalizedDraftKey])

  const addFiles = useCallback((files: File[]) => {
    if (!enabled || files.length === 0) return
    const next = [...itemsRef.current]
    let totalBytes = next.reduce((sum, item) => sum + item.file.size, 0)
    const known = new Set(next.map(({ file }) => file))
    let rejectedForCount = false
    let rejectedForTotal = false
    for (const file of files) {
      if (known.has(file)) continue
      if (file.size > MAX_CHAT_ATTACHMENT_BYTES) {
        toast.error(t('chat.attachment.fileTooLarge', { name: file.name, maximum: formatBytes(MAX_CHAT_ATTACHMENT_BYTES) }))
        continue
      }
      if (next.length >= MAX_CHAT_ATTACHMENT_FILES) {
        rejectedForCount = true
        continue
      }
      if (totalBytes + file.size > MAX_CHAT_ATTACHMENTS_BYTES) {
        rejectedForTotal = true
        continue
      }
      known.add(file)
      totalBytes += file.size
      next.push({
        id: attachmentItemID(next.length),
        file,
        previewURL: URL.createObjectURL(file),
      })
    }
    itemsRef.current = next
    setItems(next)
    rememberAttachmentDraft(normalizedDraftKey, next.map((item) => item.file))
    if (rejectedForCount) toast.error(t('chat.attachment.tooMany', { maximum: MAX_CHAT_ATTACHMENT_FILES }))
    if (rejectedForTotal) toast.error(t('chat.attachment.totalTooLarge', { maximum: formatBytes(MAX_CHAT_ATTACHMENTS_BYTES) }))
  }, [enabled, normalizedDraftKey, t])

  const remove = useCallback((id: string) => {
    const removed = itemsRef.current.find((item) => item.id === id)
    if (removed) URL.revokeObjectURL(removed.previewURL)
    const next = itemsRef.current.filter((item) => item.id !== id)
    itemsRef.current = next
    setItems(next)
    rememberAttachmentDraft(normalizedDraftKey, next.map((item) => item.file))
  }, [normalizedDraftKey])

  const clear = useCallback(() => {
    for (const item of itemsRef.current) URL.revokeObjectURL(item.previewURL)
    itemsRef.current = []
    setItems([])
    rememberAttachmentDraft(normalizedDraftKey, [])
    if (inputRef.current) inputRef.current.value = ''
  }, [normalizedDraftKey])

  const openPicker = useCallback(() => {
    if (enabled) inputRef.current?.click()
  }, [enabled])

  const onPaste = useCallback((event: ClipboardEvent<HTMLElement>) => {
    if (!enabled) return
    const files = Array.from(event.clipboardData.files)
    if (!files.length) return
    event.preventDefault()
    addFiles(files)
  }, [addFiles, enabled])

  const onDragOver = useCallback((event: DragEvent<HTMLElement>) => {
    if (!enabled || !Array.from(event.dataTransfer.types).includes('Files')) return
    event.preventDefault()
    event.dataTransfer.dropEffect = 'copy'
  }, [enabled])

  const onDrop = useCallback((event: DragEvent<HTMLElement>) => {
    if (!enabled) return
    const files = Array.from(event.dataTransfer.files)
    if (!files.length) return
    event.preventDefault()
    addFiles(files)
  }, [addFiles, enabled])

  return {
    files: items.map((item) => item.file),
    items,
    addFiles,
    clear,
    input: (
      <input
        ref={inputRef}
        type="file"
        multiple
        hidden
        aria-label={t('chat.attachment.add')}
        onChange={(event) => {
          addFiles(Array.from(event.currentTarget.files || []))
          event.currentTarget.value = ''
        }}
      />
    ),
    openPicker,
    remove,
    dropProps: { onPaste, onDragOver, onDrop },
  }
}

function InlineAttachmentChip({
  filename,
  mediaType,
  previewURL,
  canOpenPreview,
  previewLabel,
  removeLabel,
  onRemove,
  className,
}: {
  filename?: string
  mediaType: string
  previewURL: string
  canOpenPreview: boolean
  previewLabel: string
  removeLabel?: string
  onRemove?: () => void
  className: string
}) {
  const isImage = mediaType.startsWith('image/')
  const isVideo = mediaType.startsWith('video/')
  const FallbackIcon = isImage
    ? ImageIcon
    : isVideo
      ? VideoIcon
      : mediaType.startsWith('audio/')
        ? Music2Icon
        : mediaType.startsWith('application/') || mediaType.startsWith('text/')
          ? FileTextIcon
          : PaperclipIcon
  const label = filename || (isImage ? 'Image' : 'Attachment')
  const body = (
    <>
      <div className="flex size-5 shrink-0 items-center justify-center overflow-hidden rounded bg-background">
        {isImage && previewURL ? (
          <img alt={filename || 'Image'} className="size-full rounded object-cover" height={20} src={previewURL} width={20} />
        ) : isVideo && previewURL ? (
          <video className="size-full object-cover" muted src={previewURL} />
        ) : (
          <FallbackIcon className="size-3 text-muted-foreground" />
        )}
      </div>
      <div className="min-w-0 flex-1">
        <span className="block truncate">{label}</span>
      </div>
    </>
  )
  return (
    <div className={cn('group relative flex h-8 cursor-pointer select-none items-center gap-1.5 rounded-md border border-border px-1.5 font-medium text-sm transition-all hover:bg-accent hover:text-accent-foreground dark:hover:bg-accent/50', className)}>
      {canOpenPreview ? (
        <ImagePreviewDialog src={previewURL} title={label} alt={label}>
          <button type="button" className="flex min-w-0 flex-1 items-center gap-1.5 text-left" aria-label={previewLabel}>
            {body}
          </button>
        </ImagePreviewDialog>
      ) : (
        <div className="flex min-w-0 flex-1 items-center gap-1.5">{body}</div>
      )}
      {onRemove ? (
        <Button
          aria-label={removeLabel || 'Remove'}
          className="size-5 rounded p-0 opacity-0 transition-opacity group-hover:opacity-100 [&>svg]:size-2.5"
          onClick={(event) => {
            event.stopPropagation()
            onRemove()
          }}
          type="button"
          variant="ghost"
        >
          <XIcon />
          <span className="sr-only">{removeLabel || 'Remove'}</span>
        </Button>
      ) : null}
    </div>
  )
}

export function ComposerAttachmentTray({ items, onRemove }: {
  items: ComposerAttachment[]
  onRemove: (id: string) => void
}) {
  const { t } = useTranslation()
  if (!items.length) return null
  return (
    <div className="mb-2 flex max-w-full flex-wrap items-start gap-2">
      {items.map((item) => (
        <InlineAttachmentChip
          key={item.id}
          filename={item.file.name}
          mediaType={item.file.type || 'application/octet-stream'}
          previewURL={item.previewURL}
          canOpenPreview={isPreviewableImage(item.file.type)}
          previewLabel={t('chat.attachment.preview', { name: item.file.name })}
          removeLabel={t('chat.attachment.remove', { name: item.file.name })}
          onRemove={() => onRemove(item.id)}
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
      {attachments.map((attachment, index) => {
        const previewURL = projectId && scope && attachment.id && isPreviewableImage(attachment.media_type)
          ? chatAttachmentImageURL(projectId, scope, attachment.id)
          : ''
        return (
          <InlineAttachmentChip
            key={`${attachment.id || attachment.name}:${index}`}
            filename={attachment.name}
            mediaType={attachment.media_type || 'application/octet-stream'}
            previewURL={previewURL}
            canOpenPreview={Boolean(previewURL)}
            previewLabel={t('chat.attachment.preview', { name: attachment.name })}
            className="h-8 max-w-[min(18rem,100%)] border-current/15 bg-black/5 text-[11px] text-current dark:bg-white/5"
          />
        )
      })}
    </div>
  )
}

function isPreviewableImage(mediaType?: string): boolean {
  return PREVIEWABLE_IMAGE_TYPES.has((mediaType || '').toLowerCase().trim())
}

function formatBytes(bytes: number) {
  return bytes >= 1024 * 1024 ? `${Math.round(bytes / (1024 * 1024))} MB` : `${Math.round(bytes / 1024)} KB`
}

function draftItems(key: string): ComposerAttachment[] {
  if (!key) return []
  return (attachmentDrafts.get(key) || []).map((file, index) => ({
    id: attachmentItemID(index),
    file,
    previewURL: URL.createObjectURL(file),
  }))
}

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

function attachmentItemID(index: number) {
  return typeof crypto.randomUUID === 'function' ? crypto.randomUUID() : `${Date.now()}-${index}`
}
