import { RotateCcw, X, ZoomIn, ZoomOut } from 'lucide-react'
import { useRef, useState, type KeyboardEvent as ReactKeyboardEvent, type ReactNode, type WheelEvent as ReactWheelEvent } from 'react'
import { useTranslation } from 'react-i18next'
import { TransformComponent, TransformWrapper, type ReactZoomPanPinchRef } from 'react-zoom-pan-pinch'
import { Button } from '@/components/ui/button'
import { Dialog, DialogClose, DialogContent, DialogDescription, DialogTitle, DialogTrigger } from '@/components/ui/dialog'

const MIN_ZOOM = 0.25, MAX_ZOOM = 5, CONTROL_STEP = Math.log(1.25), DOUBLE_CLICK_STEP = Math.log(2), WHEEL_STEP = 0.004, PAN_STEP = 80
const clamp = (v: number, min: number, max: number) => Math.min(max, Math.max(min, v))
const roundZoom = (v: number) => Math.round(v * 100) / 100
const BTN = 'text-white hover:bg-white/15 hover:text-white disabled:opacity-35'
const ARROW_DELTAS: Record<string, [number, number]> = { ArrowLeft: [PAN_STEP, 0], ArrowRight: [-PAN_STEP, 0], ArrowUp: [0, PAN_STEP], ArrowDown: [0, -PAN_STEP] }

export function ImagePreviewDialog({ src, title, alt, children }: { src: string; title: string; alt?: string; path?: string; children: ReactNode }) {
  const { t } = useTranslation()
  const transformRef = useRef<ReactZoomPanPinchRef>(null)
  const [open, setOpen] = useState(false)
  const [zoom, setZoom] = useState(1)
  const description = alt || title

  const handleWheelZoom = (e: ReactWheelEvent<HTMLDivElement>) => {
    const tf = transformRef.current, content = tf?.instance.contentComponent
    if (!tf || !content) return
    e.stopPropagation()
    const { scale, positionX, positionY } = tf.state
    const next = clamp(scale * Math.exp(-e.deltaY * WHEEL_STEP), MIN_ZOOM, MAX_ZOOM), rect = content.getBoundingClientRect()
    tf.setTransform(positionX - ((e.clientX - rect.left) / scale) * (next - scale), positionY - ((e.clientY - rect.top) / scale) * (next - scale), next, 0)
  }

  const handleKeyDown = (e: ReactKeyboardEvent<HTMLDivElement>) => {
    const tf = !e.altKey && !e.ctrlKey && !e.metaKey ? transformRef.current : null
    if (!tf) return
    const delta = ARROW_DELTAS[e.key]
    if (e.key === '+' || e.key === '=') tf.zoomIn(CONTROL_STEP, 0)
    else if (e.key === '-') tf.zoomOut(CONTROL_STEP, 0)
    else if (e.key === '0') tf.resetTransform(0)
    else if (delta && tf.instance.bounds) {
      const { positionX, positionY, scale } = tf.state, b = tf.instance.bounds
      tf.setTransform(clamp(positionX + delta[0], b.minPositionX, b.maxPositionX), clamp(positionY + delta[1], b.minPositionY, b.maxPositionY), scale, 0)
    } else return
    e.preventDefault(); e.stopPropagation()
  }

  return (
    <Dialog open={open} onOpenChange={(next) => { setOpen(next); if (next) setZoom(1) }}>
      <DialogTrigger asChild>{children}</DialogTrigger>
      <DialogContent showCloseButton={false} onKeyDown={handleKeyDown} className="overflow-hidden rounded-xl border border-white/10 bg-black p-0 text-white shadow-2xl"
        style={{ top: 'clamp(1rem, 2.5vw, 2rem)', left: 'clamp(1rem, 2.5vw, 2rem)', width: 'calc(100vw - clamp(1rem, 2.5vw, 2rem) * 2)', height: 'calc(100vh - clamp(1rem, 2.5vw, 2rem) * 2)', maxWidth: 'none', transform: 'none', translate: 'none' }}>
        <DialogTitle className="sr-only">{title}</DialogTitle>
        <DialogDescription className="sr-only">{description} {t('common.imageViewer.instructions')}</DialogDescription>
        <TransformWrapper ref={transformRef} key={open ? src : 'closed'} initialScale={1} minScale={MIN_ZOOM} maxScale={MAX_ZOOM} centerOnInit centerZoomedOut
          wheel={{ disabled: true }} panning={{ allowLeftClickPan: true, allowMiddleClickPan: false, allowRightClickPan: false, velocityDisabled: false }}
          pinch={{ allowPanning: true }} doubleClick={{ mode: 'toggle', step: DOUBLE_CLICK_STEP, animationTime: 0 }} zoomAnimation={{ disabled: true }}
          onInit={(r) => setZoom(roundZoom(r.state.scale))} onTransform={(_, s) => setZoom(roundZoom(s.scale))}>
          {({ zoomIn, zoomOut, resetTransform }) => (
            <>
              <div className="absolute right-3 top-3 z-10 flex items-center gap-1 rounded-lg border border-white/15 bg-black/55 p-1 text-white shadow-lg backdrop-blur">
                <Button type="button" variant="ghost" size="icon-sm" className={BTN} disabled={zoom <= MIN_ZOOM} onClick={() => zoomOut(CONTROL_STEP, 0)} aria-label={t('common.imageViewer.zoomOut')} title={`${t('common.imageViewer.zoomOut')} (-)`}><ZoomOut className="h-4 w-4" /></Button>
                <span className="min-w-12 select-none text-center font-mono text-[11px] text-white/80" aria-live="polite">{Math.round(zoom * 100)}%</span>
                <Button type="button" variant="ghost" size="icon-sm" className={BTN} disabled={zoom >= MAX_ZOOM} onClick={() => zoomIn(CONTROL_STEP, 0)} aria-label={t('common.imageViewer.zoomIn')} title={`${t('common.imageViewer.zoomIn')} (+)`}><ZoomIn className="h-4 w-4" /></Button>
                <Button type="button" variant="ghost" size="icon-sm" className={BTN} disabled={zoom === 1} onClick={() => resetTransform(0)} aria-label={t('common.imageViewer.resetZoom')} title={`${t('common.imageViewer.resetZoom')} (0)`}><RotateCcw className="h-4 w-4" /></Button>
                <DialogClose asChild><Button type="button" variant="ghost" size="icon-sm" className="text-white hover:bg-white/15 hover:text-white" aria-label={t('common.close')} title={`${t('common.close')} (Esc)`}><X className="h-4 w-4" /></Button></DialogClose>
              </div>
              <TransformComponent wrapperClass="h-full w-full cursor-grab bg-black p-4 active:cursor-grabbing sm:p-8" contentClass="h-full w-full items-center justify-center" wrapperStyle={{ width: '100%', height: '100%' }} contentStyle={{ width: '100%', height: '100%' }}
                wrapperProps={{ 'aria-label': description, 'data-testid': 'image-preview-viewport', onWheel: handleWheelZoom, role: 'region', tabIndex: 0 } as Record<string, unknown>}>
                <img referrerPolicy="no-referrer" src={src} alt={description} draggable={false} className="block max-h-full max-w-full rounded-lg object-contain shadow-2xl" />
              </TransformComponent>
            </>
          )}
        </TransformWrapper>
      </DialogContent>
    </Dialog>
  )
}
