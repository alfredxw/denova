import { useCallback, useEffect, useRef, useState } from 'react'
import type { ManuscriptPathRename } from '@/lib/api'
import { remapManuscriptPath } from './manuscript-paths'

/**
 * Versioned preference prefix for persisted outline disclosure state.
 * Scope is the stable project id when present, otherwise the workspace path.
 */
export const OUTLINE_DISCLOSURE_STORAGE_PREFIX = 'nova.outline.disclosure.v1'

export interface OutlineDisclosureStorage {
  getItem: (key: string) => string | null
  setItem: (key: string, value: string) => void
}

export interface StoredOutlineDisclosure {
  collapsed: Set<string>
  explicitCollapsed: Set<string>
}

export interface OutlineDisclosureOptions {
  projectId: string
  workspace?: string
  mobile: boolean
  containerKeys: readonly string[]
  selectedFile: string | null
  manuscriptRenames?: { renames: readonly ManuscriptPathRename[]; nonce: number } | null
  /** Omit to use browser localStorage; pass null to simulate unavailable storage. */
  storage?: OutlineDisclosureStorage | null
}

/** Returns the versioned localStorage key scoped to a project or workspace. */
export function outlineDisclosureStorageKey(projectId: string, workspace?: string): string {
  const scope = projectId.trim() || workspace?.trim() || 'default'
  return `${OUTLINE_DISCLOSURE_STORAGE_PREFIX}:${scope}`
}

/** Parses persisted disclosure state; malformed or unknown payloads are ignored. */
export function parseStoredOutlineDisclosure(raw: string | null): StoredOutlineDisclosure | null {
  if (!raw) return null
  try {
    const parsed: unknown = JSON.parse(raw)
    if (!parsed || typeof parsed !== 'object' || Array.isArray(parsed)) return null
    const record = parsed as { collapsed?: unknown; explicitCollapsed?: unknown }
    if (!Array.isArray(record.collapsed)) return null
    const collapsed = new Set(record.collapsed.filter((key): key is string => typeof key === 'string' && key.length > 0))
    const explicitCollapsed = Array.isArray(record.explicitCollapsed)
      ? new Set(record.explicitCollapsed.filter((key): key is string => typeof key === 'string' && key.length > 0))
      : new Set(collapsed)
    return { collapsed, explicitCollapsed }
  } catch {
    return null
  }
}

function resolveOutlineDisclosureStorage(storage?: OutlineDisclosureStorage | null): OutlineDisclosureStorage | null {
  if (storage !== undefined) return storage
  try {
    return typeof window !== 'undefined' ? window.localStorage : null
  } catch (error) {
    console.warn('Failed to access outline disclosure storage', error)
    return null
  }
}

function serializeOutlineDisclosure(state: StoredOutlineDisclosure): string {
  return JSON.stringify({
    version: 1,
    collapsed: [...state.collapsed],
    explicitCollapsed: [...state.explicitCollapsed],
  })
}

export function readStoredOutlineDisclosure(
  projectId: string,
  workspace?: string,
  storage?: OutlineDisclosureStorage | null,
): StoredOutlineDisclosure | null {
  const target = resolveOutlineDisclosureStorage(storage)
  if (!target) return null
  try {
    return parseStoredOutlineDisclosure(target.getItem(outlineDisclosureStorageKey(projectId, workspace)))
  } catch (error) {
    console.warn('Failed to read outline disclosure state', error)
    return null
  }
}

export function writeStoredOutlineDisclosure(
  projectId: string,
  workspace: string | undefined,
  state: StoredOutlineDisclosure,
  storage?: OutlineDisclosureStorage | null,
): boolean {
  const target = resolveOutlineDisclosureStorage(storage)
  if (!target) return false
  try {
    target.setItem(outlineDisclosureStorageKey(projectId, workspace), serializeOutlineDisclosure(state))
    return true
  } catch (error) {
    console.warn('Failed to save outline disclosure state', error)
    return false
  }
}

/** Returns the container keys that contain the target path, shallowest first. */
export function ancestorVolumeKeys(containerKeys: readonly string[], path: string): string[] {
  if (!path) return []
  return containerKeys
    .filter((key) => key.length > 0 && (key === path || path.startsWith(`${key}/`)))
    .sort((left, right) => left.length - right.length || left.localeCompare(right))
}

/**
 * Computes the built-in default disclosure state.
 * Desktop keeps every volume expanded. Mobile only expands the selected
 * chapter's ancestor volumes, or collapses everything when no chapter is selected.
 */
export function defaultCollapsedVolumes({
  mobile,
  containerKeys,
  selectedFile,
}: {
  mobile: boolean
  containerKeys: readonly string[]
  selectedFile: string | null
}): Set<string> {
  if (!mobile) return new Set()
  const collapsed = new Set(containerKeys)
  if (!selectedFile) return collapsed
  for (const key of ancestorVolumeKeys(containerKeys, selectedFile)) collapsed.delete(key)
  return collapsed
}

/** Remaps persisted volume keys across manuscript rename/renumber batches. */
export function remapOutlineDisclosureKeys(
  keys: ReadonlySet<string>,
  renames: readonly ManuscriptPathRename[],
): Set<string> {
  if (renames.length === 0 || keys.size === 0) return new Set(keys)
  const next = new Set<string>()
  for (const key of keys) next.add(remapManuscriptPath(key, renames))
  return next
}

/** Removes a deleted path and everything beneath it from a key set. */
export function removeOutlineDisclosureSubtree(keys: ReadonlySet<string>, path: string): Set<string> {
  if (!path || keys.size === 0) return new Set(keys)
  const next = new Set<string>()
  for (const key of keys) {
    if (key === path || key.startsWith(`${path}/`)) continue
    next.add(key)
  }
  return next
}

function sameKeySet(left: ReadonlySet<string>, right: ReadonlySet<string>): boolean {
  if (left === right) return true
  if (left.size !== right.size) return false
  for (const key of left) {
    if (!right.has(key)) return false
  }
  return true
}

interface DisclosureSnapshot {
  collapsed: Set<string>
  explicit: Set<string>
}

type DisclosureSource = 'default' | 'stored' | 'user'

function computeInitialSnapshot(
  options: Pick<OutlineDisclosureOptions, 'projectId' | 'workspace' | 'mobile' | 'containerKeys' | 'selectedFile'>,
  storage?: OutlineDisclosureStorage | null,
): { snapshot: DisclosureSnapshot; source: DisclosureSource } {
  const stored = readStoredOutlineDisclosure(options.projectId, options.workspace, storage)
  if (stored) {
    return {
      snapshot: { collapsed: stored.collapsed, explicit: stored.explicitCollapsed },
      source: 'stored',
    }
  }
  return {
    snapshot: {
      collapsed: defaultCollapsedVolumes({
        mobile: options.mobile,
        containerKeys: options.containerKeys,
        selectedFile: options.selectedFile,
      }),
      explicit: new Set(),
    },
    source: 'default',
  }
}

export interface OutlineDisclosureController {
  collapsedVolumes: ReadonlySet<string>
  isExplicitlyCollapsed: (key: string) => boolean
  toggleVolume: (key: string) => void
  setAllCollapsed: (collapsed: boolean, keys: readonly string[]) => void
  expandForReveal: (keys: readonly string[], options?: { includeExplicit?: boolean }) => void
  applyPathRenames: (renames: readonly ManuscriptPathRename[]) => void
  forgetSubtree: (path: string) => void
}

/**
 * Replaces the old ephemeral collapsed-volume state. Defaults are viewport-specific,
 * persisted state wins when present, and only explicit user actions write storage.
 */
export function useOutlineDisclosure({
  projectId,
  workspace,
  mobile,
  containerKeys,
  selectedFile,
  manuscriptRenames,
  storage,
}: OutlineDisclosureOptions): OutlineDisclosureController {
  const storageKey = outlineDisclosureStorageKey(projectId, workspace)
  const [initial] = useState(() => ({
    key: storageKey,
    ...computeInitialSnapshot({ projectId, workspace, mobile, containerKeys, selectedFile }, storage),
  }))
  const [collapsedVolumes, setCollapsedVolumes] = useState<Set<string>>(() => initial.snapshot.collapsed)
  const collapsedRef = useRef(collapsedVolumes)
  const explicitRef = useRef(initial.snapshot.explicit)
  const sourceRef = useRef<DisclosureSource>(initial.source)
  const persistedRef = useRef(initial.source === 'stored')
  const identityRef = useRef(storageKey)
  const projectRef = useRef({ projectId, workspace })
  projectRef.current = { projectId, workspace }
  const storageRef = useRef(storage)
  storageRef.current = storage

  const applyCollapsed = useCallback((next: Set<string>) => {
    collapsedRef.current = next
    setCollapsedVolumes(next)
  }, [])

  const writeState = useCallback((next: StoredOutlineDisclosure) => {
    persistedRef.current = true
    writeStoredOutlineDisclosure(projectRef.current.projectId, projectRef.current.workspace, next, storageRef.current)
  }, [])

  const commitUserState = useCallback((collapsed: Set<string>, explicit: Set<string>) => {
    sourceRef.current = 'user'
    explicitRef.current = explicit
    applyCollapsed(collapsed)
    writeState({ collapsed, explicitCollapsed: explicit })
  }, [applyCollapsed, writeState])

  useEffect(() => {
    if (identityRef.current === storageKey) return
    identityRef.current = storageKey
    const next = computeInitialSnapshot({ projectId, workspace, mobile, containerKeys, selectedFile }, storageRef.current)
    sourceRef.current = next.source
    persistedRef.current = next.source === 'stored'
    explicitRef.current = next.snapshot.explicit
    applyCollapsed(next.snapshot.collapsed)
  }, [applyCollapsed, containerKeys, mobile, projectId, selectedFile, storageKey, workspace])

  useEffect(() => {
    if (sourceRef.current !== 'default') return
    const next = defaultCollapsedVolumes({ mobile, containerKeys, selectedFile })
    if (sameKeySet(collapsedRef.current, next)) return
    applyCollapsed(next)
  }, [applyCollapsed, containerKeys, mobile, selectedFile])

  const applyPathRenames = useCallback((renames: readonly ManuscriptPathRename[]) => {
    if (renames.length === 0) return
    const collapsed = remapOutlineDisclosureKeys(collapsedRef.current, renames)
    const explicit = remapOutlineDisclosureKeys(explicitRef.current, renames)
    if (sameKeySet(collapsed, collapsedRef.current) && sameKeySet(explicit, explicitRef.current)) return
    explicitRef.current = explicit
    applyCollapsed(collapsed)
    if (persistedRef.current) writeState({ collapsed, explicitCollapsed: explicit })
  }, [applyCollapsed, writeState])

  useEffect(() => {
    if (!manuscriptRenames?.renames.length) return
    applyPathRenames(manuscriptRenames.renames)
  }, [applyPathRenames, manuscriptRenames?.nonce, manuscriptRenames?.renames])

  const isExplicitlyCollapsed = useCallback((key: string) => explicitRef.current.has(key), [])

  const toggleVolume = useCallback((key: string) => {
    const collapsed = new Set(collapsedRef.current)
    const explicit = new Set(explicitRef.current)
    if (collapsed.has(key)) {
      collapsed.delete(key)
      explicit.delete(key)
    } else {
      collapsed.add(key)
      explicit.add(key)
    }
    commitUserState(collapsed, explicit)
  }, [commitUserState])

  const setAllCollapsed = useCallback((collapsed: boolean, keys: readonly string[]) => {
    if (collapsed) {
      const nextCollapsed = new Set<string>()
      const nextExplicit = new Set<string>()
      for (const key of keys) {
        if (!key) continue
        nextCollapsed.add(key)
        nextExplicit.add(key)
      }
      commitUserState(nextCollapsed, nextExplicit)
      return
    }
    commitUserState(new Set(), new Set())
  }, [commitUserState])

  const expandForReveal = useCallback((keys: readonly string[], options?: { includeExplicit?: boolean }) => {
    if (keys.length === 0) return
    const includeExplicit = Boolean(options?.includeExplicit)
    const collapsed = new Set(collapsedRef.current)
    const explicit = new Set(explicitRef.current)
    let changed = false
    for (const key of keys) {
      if (!collapsed.has(key)) continue
      if (!includeExplicit && explicit.has(key)) continue
      collapsed.delete(key)
      if (includeExplicit) explicit.delete(key)
      changed = true
    }
    if (!changed) return
    explicitRef.current = explicit
    applyCollapsed(collapsed)
  }, [applyCollapsed])

  const forgetSubtree = useCallback((path: string) => {
    if (!path) return
    const collapsed = removeOutlineDisclosureSubtree(collapsedRef.current, path)
    const explicit = removeOutlineDisclosureSubtree(explicitRef.current, path)
    if (sameKeySet(collapsed, collapsedRef.current) && sameKeySet(explicit, explicitRef.current)) return
    explicitRef.current = explicit
    applyCollapsed(collapsed)
    if (persistedRef.current) writeState({ collapsed, explicitCollapsed: explicit })
  }, [applyCollapsed, writeState])

  return {
    collapsedVolumes,
    isExplicitlyCollapsed,
    toggleVolume,
    setAllCollapsed,
    expandForReveal,
    applyPathRenames,
    forgetSubtree,
  }
}
