import { memo, useCallback, useEffect, useLayoutEffect, useRef, useState, type CSSProperties } from 'react'
import { Music2, Pause, Play, Volume2, VolumeX } from 'lucide-react'
import { useTranslation } from 'react-i18next'
import { CoverImage } from '@/components/cover-image'
import { Button } from '@/components/ui/button'
import { Slider } from '@/components/ui/slider'
import type { StageCharacterLayout } from '@/features/settings/types'
import { claimAudioFocus, releaseAudioFocus } from '@/features/speech/audio-focus'
import { projectFileAssetURL } from '@/lib/api-client/project-files'
import { clampNum, visibleStoryPresentation } from '../../story-helpers'
import type { PresentationMaterial, StoryPresentationSettings, TurnEvent } from '../../types'

export const StoryStageArtwork = memo(function StoryStageArtwork({ projectId, turn, previousTurnId, latest, settings, textHidden, scrimOpacity, characterLayout = 'center', characterSize = 0.7 }: {
  projectId: string; turn?: TurnEvent; previousTurnId?: string; latest: boolean; settings?: StoryPresentationSettings
  textHidden: boolean; characterLayout?: StageCharacterLayout; characterSize?: number; scrimOpacity: number
}) {
  const scene = `${turn?.id || ''}:${turn?.version_idx ?? 0}`
  const [continuity, setContinuity] = useState({ scene, turnId: turn?.id, latest, epoch: 0 })
  if (continuity.scene !== scene || continuity.latest !== latest) {
    const continues = latest && continuity.latest && previousTurnId !== undefined && previousTurnId === continuity.turnId
    setContinuity({ scene, turnId: turn?.id, latest, epoch: continuity.epoch + (continues ? 0 : 1) })
  }
  const { background, characters = [] } = visibleStoryPresentation(turn?.turn_result?.presentation, settings)
  const backgroundSlot = turn?.turn_result?.presentation ? 'turn' : `default:${background?.path}`
  if (!background && !characters.length) return null

  return (
    <div data-testid="story-stage-artwork" className="nova-story-artwork pointer-events-none absolute inset-0 overflow-hidden" aria-hidden="true">
      {background && <StageImage fallbackKey={`${continuity.epoch}:${backgroundSlot}`} projectId={projectId} material={background} layer="background" />}
      <div className="nova-stage-characters" data-layout={characterLayout} style={{ '--character-height': `${characterSize * 100}%` } as CSSProperties}>
        {characters.map((character, index) => {
          const side = characterLayout === 'sides' ? (characters.length === 1 || index % 2 === 1 ? 'right' : 'left') : characterLayout
          const count = characterLayout === 'sides' ? (side === 'left' ? Math.ceil(characters.length / 2) : Math.max(1, Math.floor(characters.length / 2))) : characters.length
          const sideIndex = characterLayout === 'sides' ? Math.floor(index / 2) : index
          return (
            <div key={character.item_id} className="nova-stage-character" data-side={side} style={{ '--cast-position': characters.length === 1 ? 0.5 : index / (characters.length - 1), '--side-position': count === 1 ? (side === 'right' ? 1 : 0) : sideIndex / (count - 1) } as CSSProperties}>
              <StageImage fallbackKey={String(continuity.epoch)} projectId={projectId} material={character} layer="character" />
            </div>
          )
        })}
      </div>
      <div data-testid="story-stage-scrim" className="absolute inset-0 bg-[var(--nova-surface-2)] transition-opacity duration-200 motion-reduce:transition-none" style={{ opacity: textHidden ? 0 : scrimOpacity }} />
    </div>
  )
})

type LoadedStageImage = { src: string; name: string; focus?: PresentationMaterial['focus'] }

function StageImage({ projectId, material, layer, fallbackKey }: { projectId: string; material: PresentationMaterial; layer: 'background' | 'character'; fallbackKey: string }) {
  const src = projectFileAssetURL(projectId, material.path)
  const focusX = material.focus?.x, focusY = material.focus?.y
  const [state, setState] = useState<{ fallbackKey: string; loaded?: LoadedStageImage; previous?: LoadedStageImage }>({ fallbackKey })
  if (state.fallbackKey !== fallbackKey) setState({ fallbackKey, loaded: state.loaded?.src === src ? state.loaded : undefined, previous: undefined })
  const latestMetaRef = useRef({ name: material.name, focus: material.focus })
  latestMetaRef.current = { name: material.name, focus: material.focus }
  useEffect(() => {
    let cancelled = false
    const img = new Image()
    img.onload = () => {
      void (typeof img.decode === 'function' ? img.decode() : Promise.resolve())
        .then(() => {
          if (cancelled) return
          const nextLoaded: LoadedStageImage = { src, name: latestMetaRef.current.name, focus: latestMetaRef.current.focus }
          setState((c) => ({
            ...c,
            previous: layer === 'background' && c.loaded && c.loaded.src !== src ? c.loaded : undefined,
            loaded: nextLoaded,
          }))
        })
        .catch(() => { if (!cancelled) console.warn('[story-presentation] image decoding failed', { path: material.path }) })
    }
    img.onerror = () => console.warn('[story-presentation] image loading failed', { path: material.path })
    img.src = src
    return () => { cancelled = true; img.onload = null; img.onerror = null; img.src = '' }
  }, [layer, src, material.path])

  useEffect(() => {
    if (!state.previous) return
    const timer = window.setTimeout(() => setState((c) => (c.previous ? { ...c, previous: undefined } : c)), 320)
    return () => window.clearTimeout(timer)
  }, [state.previous])

  if (!state.loaded) return null
  const activeFocus = state.loaded.src === src ? (focusX !== undefined && focusY !== undefined ? { x: focusX, y: focusY } : undefined) : state.loaded.focus
  if (layer === 'background') {
    return (
      <>
        {state.previous && (
          <CoverImage
            key={`prev:${state.previous.src}`}
            src={state.previous.src}
            alt={state.previous.name}
            focus={state.previous.focus}
            decoding="sync"
            draggable={false}
            className="absolute inset-0 h-full w-full"
          />
        )}
        <CoverImage
          key={state.loaded.src}
          data-stage-layer={layer}
          src={state.loaded.src}
          alt={state.loaded.src === src ? material.name : state.loaded.name}
          focus={activeFocus}
          decoding="sync"
          draggable={false}
          className="absolute inset-0 h-full w-full animate-in fade-in duration-300 motion-reduce:animate-none"
        />
      </>
    )
  }
  return <img data-stage-layer={layer} src={state.loaded.src} alt={state.loaded.src === src ? material.name : state.loaded.name} decoding="sync" draggable={false} className="h-full w-auto max-w-full object-contain object-bottom animate-in fade-in duration-200 motion-reduce:animate-none" />
}

type PlaybackStatus = 'paused' | 'loading' | 'playing' | 'blocked' | 'error'
const readAmbientVolume = () => { try { return clampNum(localStorage.getItem('denova:ambient-volume'), 0, 1, 0.25) } catch { return 0.25 } }

export const StoryAmbientPlayback = memo(function StoryAmbientPlayback({ projectId, material, turnId, previousTurnId, active }: {
  projectId: string; material?: PresentationMaterial; turnId?: string; previousTurnId?: string; active: boolean
}) {
  const { t } = useTranslation()
  const [status, setStatus] = useState<PlaybackStatus>('paused'), [volume, setVolume] = useState(readAmbientVolume), [muted, setMuted] = useState(false)
  const audio = useRef<HTMLAudioElement | null>(null), wanted = useRef(false), playAttempt = useRef(0), prefs = useRef({ volume, muted }), prevTurn = useRef(turnId)
  const src = material?.path ? projectFileAssetURL(projectId, material.path) : ''

  const pause = useCallback(() => { playAttempt.current++; wanted.current = false; audio.current?.pause(); releaseAudioFocus(pause); setStatus('paused') }, [])
  const play = useCallback(async () => {
    const el = audio.current
    if (!el) return
    const attempt = ++playAttempt.current
    wanted.current = true; claimAudioFocus(pause); setStatus('loading')
    if (el.error) el.load()
    try {
      await el.play()
      if (el === audio.current && attempt === playAttempt.current) wanted.current ? setStatus('playing') : el.pause()
    } catch (error) {
      if (el !== audio.current || attempt !== playAttempt.current || !wanted.current) return
      wanted.current = false; releaseAudioFocus(pause)
      const blocked = error instanceof DOMException && error.name === 'NotAllowedError'
      setStatus(blocked ? 'blocked' : 'error')
      console.warn('[story-ambient] playback failed', { reason: blocked ? 'autoplay blocked' : 'media unavailable' })
    }
  }, [pause])

  useLayoutEffect(() => { prefs.current = { volume, muted }; if (audio.current) { audio.current.volume = volume; audio.current.muted = muted } }, [volume, muted])
  useLayoutEffect(() => { if (!active || (prevTurn.current !== turnId && prevTurn.current !== previousTurnId)) pause(); prevTurn.current = turnId }, [active, turnId, previousTurnId, pause])
  useEffect(() => {
    if (!src) { pause(); return }
    const el = new Audio()
    el.preload = 'none'; el.loop = true; el.volume = prefs.current.volume; el.muted = prefs.current.muted; el.src = src
    audio.current = el
    el.onplaying = () => (wanted.current ? setStatus('playing') : el.pause())
    el.onwaiting = () => { if (wanted.current) setStatus('loading') }
    el.onpause = () => setStatus('paused')
    el.onerror = () => { wanted.current = false; releaseAudioFocus(pause); setStatus('error') }
    if (wanted.current) void play(); else setStatus('paused')
    return () => { playAttempt.current++; el.onplaying = el.onwaiting = el.onpause = el.onerror = null; el.pause(); el.removeAttribute('src'); el.load(); audio.current = null; releaseAudioFocus(pause) }
  }, [src, pause, play])
  useEffect(() => { window.addEventListener('pagehide', pause); return () => window.removeEventListener('pagehide', pause) }, [pause])

  if (!material || !active) return null
  const running = status === 'playing' || status === 'loading'
  return (
    <div className="flex min-w-0 flex-wrap items-center gap-2 rounded-md border border-border bg-card px-3 py-2 text-xs text-foreground" data-testid="story-ambient-playback" data-status={status}>
      <Music2 className="size-4 shrink-0 text-muted-foreground" aria-hidden="true" />
      <div className="flex min-w-0 flex-1 flex-col gap-1" role="status" aria-live="polite">
        <span className="truncate" title={material.name}>{material.name}</span>
        <span className="text-muted-foreground">{t(`storyStage.ambient.${status}`)}</span>
      </div>
      <Button variant="ghost" size="icon-sm" aria-label={t(running ? 'storyStage.ambient.pause' : 'storyStage.ambient.play')} onClick={() => (running ? pause() : void play())}>{running ? <Pause /> : <Play />}</Button>
      <Button variant="ghost" size="icon-sm" aria-label={t('storyStage.ambient.mute')} aria-pressed={muted} onClick={() => setMuted(!muted)}>{muted || volume === 0 ? <VolumeX /> : <Volume2 />}</Button>
      <Slider className="min-w-16 max-w-24 flex-1" aria-label={t('storyStage.ambient.volume')} aria-valuetext={`${Math.round(volume * 100)}%`} value={[volume]} min={0} max={1} step={0.05} onValueChange={([v]) => { setVolume(v); try { localStorage.setItem('denova:ambient-volume', String(v)) } catch { /* ignore */ } }} />
    </div>
  )
})
