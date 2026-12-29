import { useEffect, useRef, useState } from 'react'
import { ChevronLeft, ChevronRight, ImagePlus, Loader2 } from 'lucide-react'
import { useTranslation } from 'react-i18next'
import { ImagePreviewDialog } from '@/components/common/ImagePreviewDialog'
import type { AssistantChatMessage, ChapterIllustration, InteractiveImage, InteractiveImageError, ToolCallChatMessage, ToolResultChatMessage } from '@/lib/api'
import { ContextCopyButton } from './ContextCopyButton'
import { ToolInspectorButton } from './ToolInspector'
import { chatAssetURL } from './message-content'
import { ToolStatusIcon } from './message-tool'

type InteractiveImageMessage = AssistantChatMessage | ToolCallChatMessage | ToolResultChatMessage

export function ChapterIllustrationBlock({ projectId, message, onInsert }: { projectId: string; message: ToolCallChatMessage | ToolResultChatMessage; onInsert?: (illustration: ChapterIllustration) => void }) {
  const { t } = useTranslation()
  const ill = message.illustration
  if (!ill) return null
  const status = message.status || 'running'
  const isMarkdown = /\.(md|markdown)$/i.test(ill.chapter_path || '')
  const imageSrc = chatAssetURL(projectId, ill.image_path)
  const imageTitle = ill.alt_text || t('chat.illustration.previewAlt')

  return (
    <div className="flex justify-start">
      <div className="w-full overflow-hidden rounded-lg border border-[var(--nova-border)] bg-[var(--nova-surface)] text-xs shadow-[var(--nova-shadow)]">
        <ImagePreviewDialog src={imageSrc} title={imageTitle} alt={imageTitle} path={ill.image_path}>
          <button type="button" className="group relative block w-full overflow-hidden bg-black/90 text-left focus-visible:outline-none focus-visible:ring-2 focus-visible:ring-[var(--nova-accent)]" aria-label={t('chat.illustration.openPreview')}>
            <img src={imageSrc} alt={imageTitle} className="max-h-80 w-full object-contain" loading="lazy" decoding="async" />
            <span className="absolute left-3 top-3 inline-flex items-center gap-1.5 rounded-md border border-white/15 bg-black/45 px-2 py-1 text-[11px] font-medium text-white opacity-90 backdrop-blur">
              <ToolStatusIcon status={status} />{t('chat.illustration.title')}
            </span>
          </button>
        </ImagePreviewDialog>
        <div className="flex min-w-0 flex-col gap-2 border-t border-[var(--nova-border)] bg-[var(--nova-surface-2)] px-3 py-2 sm:flex-row sm:items-center">
          <code className="min-w-0 flex-1 truncate rounded border border-[var(--nova-border)] bg-[var(--nova-surface)] px-2 py-1 font-mono text-[10px] text-[var(--nova-text-muted)]">{ill.image_path}</code>
          <div className="flex min-w-0 items-center justify-end gap-2">
            {!isMarkdown && <span className="min-w-0 truncate text-[11px] text-[var(--nova-text-faint)]">{t('chat.illustration.markdownOnly')}</span>}
            {onInsert ? (
              <button type="button" disabled={!(status === 'success' && isMarkdown)} onClick={() => onInsert(ill)} className="inline-flex h-7 shrink-0 items-center gap-1 rounded-md border border-[var(--nova-border)] bg-[var(--nova-surface)] px-2 text-[11px] font-medium text-[var(--nova-text-muted)] transition hover:bg-[var(--nova-hover)] hover:text-[var(--nova-text)] disabled:cursor-not-allowed disabled:opacity-45">
                <ImagePlus className="h-3.5 w-3.5" />{status === 'running' ? t('chat.illustration.generating') : t('chat.illustration.insert')}
              </button>
            ) : (
              <ContextCopyButton
                content={status === 'success' && isMarkdown && ill.markdown ? ill.markdown : ''}
                label={status === 'running' ? t('chat.illustration.generating') : t('chat.illustration.copyReference')}
                copiedLabel={t('chat.illustration.referenceCopied')} failedLabel={t('chat.illustration.referenceCopyFailed')} showLabel
              />
            )}
            <ToolInspectorButton />
          </div>
        </div>
      </div>
    </div>
  )
}

export function InteractiveImageBlock({ projectId, message, onCancel }: { projectId: string; message: InteractiveImageMessage; onCancel?: () => void }) {
  return (
    <div className="flex justify-start">
      <div className="relative w-full">
        <InteractiveImageStrip message={message} projectId={projectId} onCancel={onCancel} />
        <ToolInspectorButton className="absolute right-2 top-5 bg-background/80" />
      </div>
    </div>
  )
}

export function InteractiveImageStrip({ message, projectId, onCancel }: { message: InteractiveImageMessage; projectId: string; onCancel?: () => void }) {
  const { t } = useTranslation()
  const parsedResult = parseResult(message.role === 'assistant' ? undefined : message.result)
  const images = readInteractiveImages(message, parsedResult)
  const error = message.interactive_image_error || (parsedResult?.schema === 'interactive_image_error.v1' ? parsedResult as unknown as InteractiveImageError : undefined)
  const errorText = error ? (error.message?.trim() || error.error?.trim() || t('chat.interactiveImage.failed')) : ''
  const status = message.interactive_image_status || (message.role === 'assistant' ? undefined : message.status)
  const [index, setIndex] = useState(Math.max(0, images.length - 1))
  const prevLenRef = useRef(images.length)

  useEffect(() => {
    const prev = prevLenRef.current
    prevLenRef.current = images.length
    setIndex((cur) => (images.length > prev ? images.length - 1 : Math.min(Math.max(0, images.length - 1), Math.max(0, cur))))
  }, [images.length])

  const generatingRow = status === 'running' ? (
    <div className="mt-3 flex items-center gap-2 px-1 text-xs text-[var(--nova-text-faint)]">
      <Loader2 className="h-3.5 w-3.5 animate-spin" />
      <span>{t('chat.interactiveImage.generating')}</span>
      {onCancel && (
        <button
          type="button"
          onClick={onCancel}
          className="ml-1 inline-flex h-6 items-center rounded-md border border-[var(--nova-border)] bg-[var(--nova-surface)] px-2 text-[11px] font-medium text-[var(--nova-text-muted)] transition hover:bg-[var(--nova-hover)] hover:text-[var(--nova-text)]"
        >
          {t('common.cancel')}
        </button>
      )}
    </div>
  ) : null

  const errorBanner = error ? (
    <div className="mt-3 rounded-md border border-[var(--nova-danger-border)] bg-[var(--nova-danger-bg)] px-3 py-2 text-xs text-[var(--nova-danger)]">{errorText}</div>
  ) : null

  if (!images.length) {
    if (generatingRow) return generatingRow
    if (errorBanner) return errorBanner
    return null
  }

  const safeIndex = Math.min(index, images.length - 1)
  const image = images[safeIndex]
  const title = image.alt_text || t('chat.interactiveImage.previewAlt')
  const src = chatAssetURL(projectId, image.image_path)

  return (
    <div className="mt-3 max-w-full">
      <ImagePreviewDialog src={src} title={title} alt={title} path={image.image_path}>
        <div role="button" tabIndex={0} className="group relative block w-full overflow-hidden rounded-lg border border-[var(--nova-border)] bg-black/90 text-left shadow-[var(--nova-shadow)] focus-visible:outline-none focus-visible:ring-2 focus-visible:ring-[var(--nova-accent)]" aria-label={t('chat.interactiveImage.openPreview')}>
          <img src={src} alt={title} className="max-h-[440px] w-full object-contain" loading="lazy" decoding="async" />
          {images.length > 1 && (
            <span className="absolute bottom-2 right-2 inline-flex items-center gap-1 rounded-md border border-white/10 bg-black/35 px-1 py-0.5 text-[10px] text-white/70 opacity-45 backdrop-blur transition group-hover:opacity-90">
              {([
                { dir: -1, disabled: safeIndex <= 0, label: t('chat.interactiveImage.prevVersion'), Icon: ChevronLeft },
                { dir: 1, disabled: safeIndex >= images.length - 1, label: t('chat.interactiveImage.nextVersion'), Icon: ChevronRight },
              ] as const).map(({ dir, disabled, label, Icon }, i) => (
                <span key={dir} className="contents">
                  {i === 1 && <span className="min-w-7 text-center font-mono leading-5">{safeIndex + 1}/{images.length}</span>}
                  <button
                    type="button" aria-label={label} disabled={disabled}
                    className={`flex h-5 w-5 items-center justify-center rounded border border-transparent ${disabled ? 'opacity-30' : 'hover:border-white/15 hover:bg-white/10'}`}
                    onClick={(e) => { e.preventDefault(); e.stopPropagation(); setIndex((c) => Math.min(images.length - 1, Math.max(0, c + dir))) }}
                  >
                    <Icon className="h-3 w-3" />
                  </button>
                </span>
              ))}
            </span>
          )}
        </div>
      </ImagePreviewDialog>
      {generatingRow || errorBanner}
    </div>
  )
}

function parseResult(result?: string): Record<string, unknown> | null {
  if (!result) return null
  try { const v = JSON.parse(result); return v && typeof v === 'object' ? v as Record<string, unknown> : null } catch { return null }
}

function readInteractiveImages(message: InteractiveImageMessage, parsed: Record<string, unknown> | null): InteractiveImage[] {
  if (message.interactive_images?.length) return message.interactive_images.filter((i) => Boolean(i.image_path))
  if (message.interactive_image?.image_path) return [message.interactive_image]
  if (parsed?.schema === 'interactive_image.v1' && typeof parsed.image_path === 'string' && parsed.image_path) return [parsed as unknown as InteractiveImage]
  return []
}
