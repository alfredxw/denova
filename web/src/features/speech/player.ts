import type { SpeechSettings } from '@/features/settings/types'
import i18n from '@/i18n'
import { APIError, fetchAPI, responseAPIError } from '@/lib/api-client'
import { randomUUID } from '@/lib/uuid'
import { claimAudioFocus, releaseAudioFocus } from './audio-focus'
import { speechChunks } from './text'

export type SpeechStatus = 'idle' | 'loading' | 'playing' | 'paused' | 'stopped' | 'ended' | 'error' | 'blocked' | 'empty'
export interface SpeechState { status: SpeechStatus; owner: string; turnId: string; segment: number; total: number; queued: number; error: string; rate: number; volume: number }
interface SpeechTask { owner: string; turnId: string; text: string; preview?: SpeechSettings; chunks: string[]; urls: Map<number, string> }

function validSpeechURL(raw: string): boolean {
  try {
    const url = new URL(raw)
    return ['http:', 'https:'].includes(url.protocol) && Boolean(url.hostname) && !url.username && !url.password && !url.hash
  } catch { return false }
}

export function speechConfigError(settings?: SpeechSettings): string {
  if (!settings) return 'speech.error.unconfigured'
  const provider = (settings.provider ?? '').trim().toLowerCase()
  if (provider === 'bailian') {
    const baseURL = settings.base_url?.trim() ?? ''
    if (!baseURL || !settings.model.trim() || !settings.voice.trim()) return 'speech.error.unconfigured'
    return validSpeechURL(baseURL) ? '' : 'speech.error.url'
  }
  if (provider !== '' && provider !== 'openai') return 'speech.error.provider'
  const endpoint = settings.endpoint?.trim() ?? ''
  if (!endpoint || !settings.model.trim() || !settings.voice.trim()) return 'speech.error.unconfigured'
  return validSpeechURL(endpoint) ? '' : 'speech.error.url'
}
function readPref(key: string, fallback: number, min: number, max: number): number {
  try { const raw = localStorage.getItem(key), v = raw === null ? fallback : Number(raw); return Number.isFinite(v) ? Math.min(max, Math.max(min, v)) : fallback } catch { return fallback }
}

/** One player per page, shared by Game and settings preview; replacement releases every blob URL. */
export class SpeechPlayer {
  private state: SpeechState = { status: 'idle', owner: '', turnId: '', segment: 0, total: 0, queued: 0, error: '', rate: readPref('denova:speech-rate', 1, 0.5, 2), volume: readPref('denova:speech-volume', 1, 0, 1) }
  private listeners = new Set<() => void>(); private audio?: HTMLAudioElement; private task?: SpeechTask; private queue: SpeechTask[] = []
  private abort?: AbortController; private requestID?: string; private epoch = 0; private index = 0; private paused = false

  getSnapshot = () => this.state
  subscribe = (fn: () => void) => { this.listeners.add(fn); return () => { this.listeners.delete(fn) } }
  private publish(change: Partial<SpeechState>) { this.state = { ...this.state, ...change, queued: this.queue.length }; this.listeners.forEach(fn => fn()) }
  private release(task?: SpeechTask) { task?.urls.forEach(url => URL.revokeObjectURL(url)) }

  private halt() {
    releaseAudioFocus(this.pause); this.epoch++; this.abort?.abort(); this.abort = undefined
    if (this.requestID) { void fetchAPI(`/api/speech/${this.requestID}`, { method: 'DELETE', keepalive: true, suppressBackendUnavailableToast: true }).catch(() => console.warn('[speech] Could not deliver synthesis cancellation')); this.requestID = undefined }
    if (this.audio) { this.audio.onended = null; this.audio.onerror = null; this.audio.pause(); this.audio.removeAttribute('src'); this.audio.load() }
  }
  private resetQueue(clearTask = false) { this.halt(); if (clearTask) { this.release(this.task); this.task = undefined } this.queue.forEach(t => this.release(t)); this.queue = []; this.paused = false }

  clear = () => { this.resetQueue(true); this.publish({ status: 'idle', owner: '', turnId: '', segment: 0, total: 0, error: '' }) }
  stop = () => { this.resetQueue(); this.publish({ status: 'stopped', error: '' }) }
  stopOwner(owner: string) { if (this.state.owner === owner) this.clear() }

  read(input: { owner: string; turnId: string; text: string; settings?: SpeechSettings; preview?: boolean; enqueue?: boolean }) {
    if (!input.text.trim() && input.enqueue && this.task) return
    if (!input.enqueue && this.task?.owner === input.owner && this.task.turnId === input.turnId && this.task.text === input.text) { this.replay(); return }
    if (!input.enqueue) this.clear()
    const error = speechConfigError(input.settings)
    if (!input.text.trim() || error) { if (!this.task) this.publish({ owner: input.owner, turnId: input.turnId, status: input.text.trim() ? 'error' : 'empty', error }); return }
    const task: SpeechTask = { ...input, preview: input.preview ? input.settings : undefined, chunks: speechChunks(input.text), urls: new Map() }
    if (this.task && !['idle', 'ended', 'stopped', 'empty'].includes(this.state.status)) { this.queue.push(task); this.publish({}); return }
    this.begin(task)
  }

  private begin(task: SpeechTask) {
    this.halt(); this.release(this.task); this.task = task; this.index = 0; this.paused = false; claimAudioFocus(this.pause)
    this.publish({ owner: task.owner, turnId: task.turnId, segment: 1, total: task.chunks.length, error: '' }); void this.loadSegment()
  }

  private async loadSegment() {
    const task = this.task; if (!task) return
    const epoch = ++this.epoch, index = this.index, abort = new AbortController(); this.abort = abort
    this.publish({ status: this.paused ? 'paused' : 'loading', segment: index + 1, error: '' })
    try {
      let url = task.urls.get(index)
      if (!url) {
        this.requestID = randomUUID()
        const res = await fetchAPI('/api/speech', { method: 'POST', signal: abort.signal, suppressBackendUnavailableToast: true, headers: { 'Content-Type': 'application/json', 'X-Denova-Locale': i18n.language }, body: JSON.stringify({ id: this.requestID, input: task.chunks[index], ...(task.preview ? { preview: task.preview } : {}) }) })
        if (!res.ok) throw await responseAPIError(res)
        const blob = await res.blob()
        if (epoch !== this.epoch) return
        if (!blob.size) throw new Error('speech.error.audio')
        task.urls.set(index, url = URL.createObjectURL(blob))
      }
      if (epoch !== this.epoch) return
      this.abort = undefined
      const audio = this.audio ||= new Audio()
      Object.assign(audio, { src: url, playbackRate: this.state.rate, preservesPitch: true, volume: this.state.volume })
      audio.onended = () => {
        if (epoch !== this.epoch) return
        if (this.index + 1 < task.chunks.length) { this.index++; void this.loadSegment() }
        else if (this.queue.length) this.begin(this.queue.shift()!)
        else { releaseAudioFocus(this.pause); this.publish({ status: 'ended' }) }
      }
      audio.onerror = () => {
        if (epoch !== this.epoch) return
        const bad = task.urls.get(index); if (bad) URL.revokeObjectURL(bad)
        task.urls.delete(index); releaseAudioFocus(this.pause); this.publish({ status: 'error', error: 'speech.error.audio' })
      }
      if (!this.paused) await this.play(epoch)
    } catch (error) {
      if (epoch !== this.epoch || abort.signal.aborted) return
      releaseAudioFocus(this.pause)
      const code = error instanceof APIError ? error.code : error instanceof Error ? error.message : '', key = code?.startsWith('speech.error.') ? code : 'speech.error.network'
      console.warn('[speech] Synthesis failed', { reason: key, segment: index + 1 }); this.publish({ status: 'error', error: key })
    } finally { if (epoch === this.epoch) { this.abort = undefined; this.requestID = undefined } }
  }

  private async play(epoch = this.epoch) {
    try { await this.audio?.play(); if (epoch === this.epoch) { if (this.paused) this.audio?.pause(); else this.publish({ status: 'playing', error: '' }) } }
    catch (error) { if (epoch !== this.epoch) return; releaseAudioFocus(this.pause); const blocked = (error instanceof Error || error instanceof DOMException) && error.name === 'NotAllowedError'; this.publish({ status: blocked ? 'blocked' : 'error', error: blocked ? '' : 'speech.error.audio' }) }
  }

  pause = () => { releaseAudioFocus(this.pause); this.paused = true; this.audio?.pause(); this.publish({ status: 'paused' }) }
  resume = () => { this.paused = false; claimAudioFocus(this.pause); if (this.abort) this.publish({ status: 'loading' }); else if (this.state.status === 'error' || !this.audio?.getAttribute('src')) void this.loadSegment(); else void this.play() }
  replay = () => { if (!this.task) return; this.resetQueue(); claimAudioFocus(this.pause); this.index = 0; void this.loadSegment() }
  setRate = (rate: number) => this.setPref('rate', Math.min(2, Math.max(0.5, rate)))
  setVolume = (volume: number) => this.setPref('volume', Math.min(1, Math.max(0, volume)))
  private setPref(key: 'rate' | 'volume', value: number) {
    if (this.audio) this.audio[key === 'rate' ? 'playbackRate' : 'volume'] = value
    try { localStorage.setItem(`denova:speech-${key}`, String(value)) } catch { /* ignore */ }
    this.publish({ [key]: value })
  }
}

export const speechPlayer = new SpeechPlayer()
if (typeof window !== 'undefined') window.addEventListener('pagehide', () => speechPlayer.clear())
