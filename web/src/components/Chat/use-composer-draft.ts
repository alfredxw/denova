import { useCallback, useEffect, useMemo, useRef, useState, useSyncExternalStore, type SetStateAction } from 'react'

const STORAGE_PREFIX = 'denova.composerDraft.v1:'
const MAX_SAVED_LENGTH = 128 * 1024
const PERSIST_DEBOUNCE_MS = 250
type DraftSnapshot = { text: string; savedText: string; saveFailed?: boolean }

function createDraft(key: string, persistent: boolean) {
  const storageKey = STORAGE_PREFIX + key
  const subs = new Set<() => void>()
  const read = (): DraftSnapshot => { try { const text = window.localStorage.getItem(storageKey) ?? ''; return { text, savedText: text } } catch { return { text: '', savedText: '' } } }
  let snapshot: DraftSnapshot = persistent ? read() : { text: '', savedText: '' }
  let persistTimer: number | null = null
  let pendingPersist: { text: string; savedText: string } | null = null
  const publish = (next: DraftSnapshot) => { snapshot = next; subs.forEach((n) => n()) }
  const persistNow = (text: string, savedText: string) => {
    try {
      if (savedText.length > MAX_SAVED_LENGTH) throw new Error('Composer draft exceeds the storage limit')
      if (savedText) window.localStorage.setItem(storageKey, savedText)
      else window.localStorage.removeItem(storageKey)
      return true
    } catch (err) {
      if (!snapshot.saveFailed) console.warn('[use-composer-draft] Failed to save composer text', err)
      publish({ text, savedText, saveFailed: true })
      return false
    }
  }
  const flushPersist = () => {
    if (persistTimer !== null) { window.clearTimeout(persistTimer); persistTimer = null }
    if (!pendingPersist) return
    const pending = pendingPersist
    pendingPersist = null
    persistNow(pending.text, pending.savedText)
  }
  if (typeof window !== 'undefined' && key) {
    window.addEventListener('pagehide', flushPersist)
    window.addEventListener('beforeunload', flushPersist)
  }
  return {
    getSnapshot: () => snapshot,
    subscribe: (notify: () => void) => { subs.add(notify); return () => { subs.delete(notify) } },
    flush: flushPersist,
    refresh() {
      flushPersist()
      const saved = read()
      if (!snapshot.saveFailed && saved.text !== snapshot.savedText) publish(saved)
    },
    write(text: string, persist: boolean, savedText = text, immediate = false) {
      if (!savedText.trim()) savedText = ''
      if (persist) {
        if (savedText.length > MAX_SAVED_LENGTH) {
          flushPersist()
          persistNow(text, savedText)
          return
        }
        if (immediate || !savedText) {
          if (persistTimer !== null) { window.clearTimeout(persistTimer); persistTimer = null }
          pendingPersist = null
          if (!persistNow(text, savedText)) return
        } else {
          pendingPersist = { text, savedText }
          if (persistTimer !== null) window.clearTimeout(persistTimer)
          persistTimer = window.setTimeout(flushPersist, PERSIST_DEBOUNCE_MS)
        }
      }
      publish({ text, savedText })
    },
  }
}

const drafts = new Map<string, ReturnType<typeof createDraft>>()

/** One text buffer per composer destination. A receipt can only consume the snapshot it submitted. */
export function useComposerDraft(key: string | undefined, persistent: boolean) {
  const draft = useMemo(() => {
    if (!key) return createDraft('', false)
    let entry = drafts.get(key)
    if (!entry) { entry = createDraft(key, persistent); drafts.set(key, entry) }
    return entry
  }, [key, persistent])
  const snapshot = useSyncExternalStore(draft.subscribe, draft.getSnapshot)
  const previous = useRef({ draft, persistent })
  const [restored, setRestored] = useState<typeof draft | null>(null)

  useEffect(() => {
    if (persistent && previous.current.draft === draft && !previous.current.persistent) {
      const { text, savedText } = draft.getSnapshot()
      if (text) draft.write(text, true, savedText)
    } else if (persistent) draft.refresh()
    previous.current = { draft, persistent }
  }, [draft, persistent])

  useEffect(() => {
    if (!key || !persistent) return
    const onStorage = (e: StorageEvent) => { if (e.key === STORAGE_PREFIX + key || e.key === null) draft.refresh() }
    window.addEventListener('storage', onStorage)
    return () => window.removeEventListener('storage', onStorage)
  }, [draft, key, persistent])

  useEffect(() => {
    if (!persistent || !draft.getSnapshot().text) return
    setRestored(draft)
    const timer = window.setTimeout(() => setRestored(null), 3000)
    return () => { window.clearTimeout(timer); setRestored(null) }
  }, [draft, persistent])

  const setText = useCallback((update: SetStateAction<string>, savedText?: string) => {
    const cur = draft.getSnapshot()
    const text = typeof update === 'function' ? update(cur.text) : update
    const nextSaved = savedText ?? (typeof update === 'function' ? update(cur.savedText) : text)
    if (text === cur.text && nextSaved === cur.savedText) return
    setRestored(null)
    draft.write(text, persistent, nextSaved)
  }, [draft, persistent])

  const accept = () => {
    if (persistent) draft.refresh()
    if (draft.getSnapshot() !== snapshot) return false
    if (snapshot.text) draft.write('', persistent)
    return true
  }

  return {
    text: snapshot.text, setText, accept,
    status: snapshot.saveFailed ? 'saveFailed' as const : restored === draft && snapshot.text ? 'restored' as const : undefined,
  }
}
