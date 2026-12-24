import { useCallback, useEffect, useLayoutEffect, useRef } from 'react'
import { useTranslation } from 'react-i18next'
import { toast } from '@/lib/toast'
import { useSpeechSettings } from '@/features/speech/hooks'
import { speechConfigError, speechPlayer } from '@/features/speech/player'
import { speechText } from '@/features/speech/text'
import { sanitizeStoredNarrative } from './story-helpers'
import type { InteractiveTurnPersistedEvent, Snapshot, StorySummary, TurnEvent } from './types'

/** Live persistence is the only automatic trigger; replay, hydration, and edits never enqueue audio. */
export function useStorySpeech({ owner, story, snapshot, active }: { owner: string; story?: StorySummary; snapshot: Snapshot | null; active: boolean }) {
  const { t } = useTranslation()
  const { settings } = useSpeechSettings()
  const mode = story?.speech_settings?.mode || 'all'
  const ignoreAsterisks = story?.speech_settings?.ignore_asterisks || false
  const seen = useRef(new Set<string>())
  const originals = useRef(new Map<string, string>())
  const latest = useRef({ owner, story, active, settings, mode, ignoreAsterisks })
  useLayoutEffect(() => { latest.current = { owner, story, active, settings, mode, ignoreAsterisks } })

  useEffect(() => { seen.current.clear(); originals.current.clear(); return () => speechPlayer.stopOwner(owner) }, [owner])
  useEffect(() => { if (!active) speechPlayer.stopOwner(owner) }, [active, owner])
  useEffect(() => { speechPlayer.stopOwner(owner) }, [owner, mode, ignoreAsterisks])
  useEffect(() => {
    for (const turn of snapshot?.turns || []) {
      seen.current.add(turn.id)
      if (originals.current.has(turn.id) && originals.current.get(turn.id) !== turn.narrative) speechPlayer.stopOwner(owner)
    }
  }, [snapshot, owner])

  const read = useCallback((turn: TurnEvent, enqueue = false) => {
    const cur = latest.current
    if (!cur.active) return
    const text = speechText(sanitizeStoredNarrative(turn.narrative), { mode: cur.mode, ignore_asterisks: cur.ignoreAsterisks })
    if (!text && !enqueue) toast.info(t('speech.status.empty'))
    originals.current.set(turn.id, turn.narrative)
    speechPlayer.read({ owner: cur.owner, turnId: turn.id, text, settings: cur.settings, enqueue })
  }, [t])

  const onPersisted = useCallback((event: InteractiveTurnPersistedEvent, options?: { replayed: boolean }) => {
    const cur = latest.current
    if (event.story_id !== cur.story?.id || event.branch_id !== snapshot?.branch_id || seen.current.has(event.turn.id)) return
    seen.current.add(event.turn.id)
    if (!options?.replayed && cur.active && cur.story?.speech_settings?.auto_read) read(event.turn, true)
  }, [read, snapshot?.branch_id])

  return { configured: !speechConfigError(settings), read, onPersisted, stop: () => speechPlayer.stopOwner(owner) }
}
