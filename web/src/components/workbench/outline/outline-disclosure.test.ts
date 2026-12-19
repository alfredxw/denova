import { act, createElement } from 'react'
import { afterAll, afterEach, beforeAll, beforeEach, describe, expect, it, vi } from 'vitest'
import type { ManuscriptPathRename } from '@/lib/api'
import {
  ancestorVolumeKeys,
  defaultCollapsedVolumes,
  outlineDisclosureStorageKey,
  parseStoredOutlineDisclosure,
  readStoredOutlineDisclosure,
  removeOutlineDisclosureSubtree,
  remapOutlineDisclosureKeys,
  useOutlineDisclosure,
  writeStoredOutlineDisclosure,
  type OutlineDisclosureController,
  type OutlineDisclosureOptions,
  type OutlineDisclosureStorage,
} from './outline-disclosure'

function createMemoryStorage(initial: Record<string, string> = {}) {
  const entries = new Map<string, string>(Object.entries(initial))
  const storage: OutlineDisclosureStorage = {
    getItem: (key) => entries.get(key) ?? null,
    setItem: (key, value) => { entries.set(key, value) },
  }
  return { storage, entries }
}

let createRoot: (typeof import('react-dom/client'))['createRoot'] | null = null
let cleanupDom: (() => void) | null = null

beforeAll(async () => {
  // @ts-expect-error jsdom does not ship bundled type declarations
  const { JSDOM } = await import('jsdom')
  const dom = new JSDOM('<!doctype html><html><body></body></html>', { url: 'http://localhost/' })
  const define = (key: string, value: unknown) => {
    Object.defineProperty(globalThis, key, { value, configurable: true, writable: true })
  }
  define('window', dom.window)
  define('document', dom.window.document)
  define('navigator', dom.window.navigator)
  define('HTMLElement', dom.window.HTMLElement)
  define('Element', dom.window.Element)
  define('Node', dom.window.Node)
  define('SVGElement', dom.window.SVGElement)
  define('MutationObserver', dom.window.MutationObserver)
  define('Event', dom.window.Event)
  define('CustomEvent', dom.window.CustomEvent)
  define('localStorage', dom.window.localStorage)
  define('getComputedStyle', dom.window.getComputedStyle.bind(dom.window))
  define('requestAnimationFrame', (callback: FrameRequestCallback) => setTimeout(() => callback(Date.now()), 0))
  define('cancelAnimationFrame', (handle: number) => clearTimeout(handle))
  ;(globalThis as { IS_REACT_ACT_ENVIRONMENT?: boolean }).IS_REACT_ACT_ENVIRONMENT = true
  createRoot = (await import('react-dom/client')).createRoot
  cleanupDom = () => dom.window.close()
})

afterAll(() => {
  cleanupDom?.()
  cleanupDom = null
})

function renderDisclosureHook(options: OutlineDisclosureOptions) {
  if (!createRoot) throw new Error('React DOM test renderer did not initialize')
  let controller: OutlineDisclosureController | null = null
  const container = document.createElement('div')
  document.body.appendChild(container)
  const root = createRoot(container)
  let currentOptions = options
  function Harness({ value }: { value: OutlineDisclosureOptions }) {
    controller = useOutlineDisclosure(value)
    return null
  }
  const render = (next: OutlineDisclosureOptions) => {
    currentOptions = next
    act(() => {
      root.render(createElement(Harness, { value: next }))
    })
  }
  render(options)
  return {
    get current() {
      if (!controller) throw new Error('Hook did not render')
      return controller
    },
    rerender(update: Partial<OutlineDisclosureOptions>) {
      render({ ...currentOptions, ...update })
    },
    unmount() {
      act(() => root.unmount())
      container.remove()
    },
  }
}

const RENAME_VOLUME: ManuscriptPathRename = {
  from: 'chapters/v00001-old',
  to: 'chapters/v00002-new',
  from_title: 'Old',
  to_title: 'New',
  directory: true,
}

describe('outline disclosure storage', () => {
  it('isolates persisted state by project id, falling back to workspace', () => {
    expect(outlineDisclosureStorageKey('project-a', '/workspace/book')).toBe('nova.outline.disclosure.v1:project-a')
    expect(outlineDisclosureStorageKey('  ', '/workspace/book')).toBe('nova.outline.disclosure.v1:/workspace/book')
    expect(outlineDisclosureStorageKey('', undefined)).toBe('nova.outline.disclosure.v1:default')
  })

  it('parses valid state and ignores malformed payloads', () => {
    expect(parseStoredOutlineDisclosure(null)).toBeNull()
    expect(parseStoredOutlineDisclosure('{bad json')).toBeNull()
    expect(parseStoredOutlineDisclosure('[]')).toBeNull()
    expect(parseStoredOutlineDisclosure('{"version":1}')).toBeNull()

    const legacy = parseStoredOutlineDisclosure('{"collapsed":["chapters/v1","",42]}')
    expect(legacy).not.toBeNull()
    expect([...legacy!.collapsed]).toEqual(['chapters/v1'])
    expect([...legacy!.explicitCollapsed]).toEqual(['chapters/v1'])

    const parsed = parseStoredOutlineDisclosure('{"collapsed":["chapters/v1","chapters/v2"],"explicitCollapsed":["chapters/v1"]}')
    expect([...parsed!.collapsed].sort()).toEqual(['chapters/v1', 'chapters/v2'])
    expect([...parsed!.explicitCollapsed]).toEqual(['chapters/v1'])
  })

  it('round-trips through storage and degrades safely when storage is unavailable', () => {
    const { storage, entries } = createMemoryStorage()
    expect(writeStoredOutlineDisclosure('p1', '/w1', {
      collapsed: new Set(['chapters/v1']),
      explicitCollapsed: new Set(['chapters/v1']),
    }, storage)).toBe(true)
    expect(entries.size).toBe(1)
    const loaded = readStoredOutlineDisclosure('p1', '/w1', storage)
    expect([...loaded!.collapsed]).toEqual(['chapters/v1'])
    expect([...loaded!.explicitCollapsed]).toEqual(['chapters/v1'])

    expect(readStoredOutlineDisclosure('p1', '/w1', null)).toBeNull()
    expect(writeStoredOutlineDisclosure('p1', '/w1', { collapsed: new Set(), explicitCollapsed: new Set() }, null)).toBe(false)

    const throwing: OutlineDisclosureStorage = {
      getItem: () => { throw new Error('denied') },
      setItem: () => { throw new Error('denied') },
    }
    const warn = vi.spyOn(console, 'warn').mockImplementation(() => {})
    try {
      expect(readStoredOutlineDisclosure('p1', '/w1', throwing)).toBeNull()
      expect(writeStoredOutlineDisclosure('p1', '/w1', { collapsed: new Set(), explicitCollapsed: new Set() }, throwing)).toBe(false)
    } finally {
      warn.mockRestore()
    }
  })
})

describe('outline disclosure pure defaults and remapping', () => {
  const containers = ['chapters/v1', 'chapters/v1/s1', 'chapters/v2']

  it('returns only ancestor volumes shallowest first', () => {
    expect(ancestorVolumeKeys(containers, 'chapters/v1/s1/ch1.md')).toEqual(['chapters/v1', 'chapters/v1/s1'])
    expect(ancestorVolumeKeys(containers, 'chapters/v1/ch1.md')).toEqual(['chapters/v1'])
    expect(ancestorVolumeKeys(containers, 'chapters/loose.md')).toEqual([])
    expect(ancestorVolumeKeys(containers, '')).toEqual([])
  })

  it('keeps desktop expanded by default', () => {
    expect([...defaultCollapsedVolumes({ mobile: false, containerKeys: containers, selectedFile: 'chapters/v1/ch1.md' })]).toEqual([])
    expect([...defaultCollapsedVolumes({ mobile: false, containerKeys: containers, selectedFile: null })]).toEqual([])
  })

  it('collapses all volumes on mobile without selection and only expands selected ancestors', () => {
    expect([...defaultCollapsedVolumes({ mobile: true, containerKeys: containers, selectedFile: null })].sort())
      .toEqual([...containers].sort())
    expect([...defaultCollapsedVolumes({ mobile: true, containerKeys: containers, selectedFile: 'chapters/v1/s1/ch1.md' })]).toEqual(['chapters/v2'])
    expect([...defaultCollapsedVolumes({ mobile: true, containerKeys: containers, selectedFile: 'chapters/loose.md' })].sort())
      .toEqual([...containers].sort())
  })

  it('remaps keys across rename batches and removes deleted subtrees', () => {
    const remapped = remapOutlineDisclosureKeys(new Set(['chapters/v00001-old', 'chapters/keep']), [RENAME_VOLUME])
    expect([...remapped].sort()).toEqual(['chapters/keep', 'chapters/v00002-new'])
    expect([...remapOutlineDisclosureKeys(new Set(['chapters/v00001-old']), [])]).toEqual(['chapters/v00001-old'])

    const removed = removeOutlineDisclosureSubtree(new Set(['chapters/v1', 'chapters/v1/s1', 'chapters/v10', 'chapters/v2']), 'chapters/v1')
    expect([...removed].sort()).toEqual(['chapters/v10', 'chapters/v2'])
  })
})

describe('useOutlineDisclosure', () => {
  const containers = ['chapters/v1', 'chapters/v1/s1', 'chapters/v2']
  let harnesses: ReturnType<typeof renderDisclosureHook>[] = []

  beforeEach(() => {
    harnesses = []
  })

  afterEach(() => {
    for (const harness of harnesses) harness.unmount()
    harnesses = []
  })

  function mount(options: OutlineDisclosureOptions) {
    const harness = renderDisclosureHook(options)
    harnesses.push(harness)
    return harness
  }

  it('keeps desktop default expanded, persists explicit toggles, and restores them', () => {
    const { storage, entries } = createMemoryStorage()
    const base: OutlineDisclosureOptions = {
      projectId: 'p1',
      workspace: '/w1',
      mobile: false,
      containerKeys: containers,
      selectedFile: 'chapters/v1/ch1.md',
      storage,
    }
    const harness = mount(base)
    expect([...harness.current.collapsedVolumes]).toEqual([])
    expect(entries.size).toBe(0)

    act(() => harness.current.toggleVolume('chapters/v2'))
    expect([...harness.current.collapsedVolumes]).toEqual(['chapters/v2'])
    expect(harness.current.isExplicitlyCollapsed('chapters/v2')).toBe(true)
    expect(entries.size).toBe(1)

    const restored = mount(base)
    expect([...restored.current.collapsedVolumes]).toEqual(['chapters/v2'])
    expect(restored.current.isExplicitlyCollapsed('chapters/v2')).toBe(true)

    act(() => restored.current.toggleVolume('chapters/v2'))
    expect([...restored.current.collapsedVolumes]).toEqual([])
    expect(restored.current.isExplicitlyCollapsed('chapters/v2')).toBe(false)
  })

  it('collapses all mobile volumes when no chapter is selected and updates when containers load', () => {
    const { storage, entries } = createMemoryStorage()
    const harness = mount({
      projectId: 'p1',
      workspace: '/w1',
      mobile: true,
      containerKeys: [],
      selectedFile: null,
      storage,
    })
    expect([...harness.current.collapsedVolumes]).toEqual([])

    harness.rerender({ containerKeys: containers })
    expect([...harness.current.collapsedVolumes].sort()).toEqual([...containers].sort())
    expect(harness.current.isExplicitlyCollapsed('chapters/v1')).toBe(false)
    expect(entries.size).toBe(0)

    act(() => harness.current.toggleVolume('chapters/v2'))
    expect([...harness.current.collapsedVolumes].sort()).toEqual(['chapters/v1', 'chapters/v1/s1'])
    expect(harness.current.isExplicitlyCollapsed('chapters/v2')).toBe(false)
    expect(entries.size).toBe(1)

    const restored = mount({
      projectId: 'p1',
      workspace: '/w1',
      mobile: true,
      containerKeys: containers,
      selectedFile: null,
      storage,
    })
    expect([...restored.current.collapsedVolumes].sort()).toEqual(['chapters/v1', 'chapters/v1/s1'])
  })

  it('expands only selected ancestor volumes by default on mobile', () => {
    const { storage, entries } = createMemoryStorage()
    const harness = mount({
      projectId: 'p1',
      workspace: '/w1',
      mobile: true,
      containerKeys: containers,
      selectedFile: 'chapters/v1/s1/ch1.md',
      storage,
    })
    expect([...harness.current.collapsedVolumes]).toEqual(['chapters/v2'])
    expect(harness.current.isExplicitlyCollapsed('chapters/v2')).toBe(false)
    expect(entries.size).toBe(0)
  })

  it('prefers saved state and tracks explicit collapse separately from mobile defaults', () => {
    const { storage } = createMemoryStorage({
      'nova.outline.disclosure.v1:p1': JSON.stringify({
        version: 1,
        collapsed: ['chapters/v1', 'chapters/v2'],
        explicitCollapsed: ['chapters/v1'],
      }),
    })
    const harness = mount({
      projectId: 'p1',
      workspace: '/w1',
      mobile: true,
      containerKeys: containers,
      selectedFile: 'chapters/v1/ch1.md',
      storage,
    })
    expect([...harness.current.collapsedVolumes].sort()).toEqual(['chapters/v1', 'chapters/v2'])
    expect(harness.current.isExplicitlyCollapsed('chapters/v1')).toBe(true)
    expect(harness.current.isExplicitlyCollapsed('chapters/v2')).toBe(false)

    act(() => harness.current.toggleVolume('chapters/v1'))
    expect(harness.current.collapsedVolumes.has('chapters/v1')).toBe(false)
    expect(harness.current.isExplicitlyCollapsed('chapters/v1')).toBe(false)
  })

  it('collapses and expands all volumes as explicit user actions', () => {
    const { storage, entries } = createMemoryStorage()
    const harness = mount({
      projectId: 'p1',
      workspace: '/w1',
      mobile: false,
      containerKeys: containers,
      selectedFile: null,
      storage,
    })
    act(() => harness.current.setAllCollapsed(true, containers))
    expect([...harness.current.collapsedVolumes].sort()).toEqual([...containers].sort())
    expect(harness.current.isExplicitlyCollapsed('chapters/v1')).toBe(true)
    expect(entries.size).toBe(1)

    act(() => harness.current.setAllCollapsed(false, containers))
    expect([...harness.current.collapsedVolumes]).toEqual([])
    expect(harness.current.isExplicitlyCollapsed('chapters/v1')).toBe(false)
  })

  it('does not persist automatic reveal and respects explicit collapses', () => {
    const { storage, entries } = createMemoryStorage()
    const harness = mount({
      projectId: 'p1',
      workspace: '/w1',
      mobile: true,
      containerKeys: containers,
      selectedFile: 'chapters/v1/ch1.md',
      storage,
    })
    act(() => harness.current.toggleVolume('chapters/v1'))
    expect(harness.current.isExplicitlyCollapsed('chapters/v1')).toBe(true)
    const savedBeforeReveal = entries.get('nova.outline.disclosure.v1:p1')

    act(() => harness.current.expandForReveal(['chapters/v1']))
    expect(harness.current.collapsedVolumes.has('chapters/v1')).toBe(true)
    expect(entries.get('nova.outline.disclosure.v1:p1')).toBe(savedBeforeReveal)

    act(() => harness.current.expandForReveal(['chapters/v1'], { includeExplicit: true }))
    expect(harness.current.collapsedVolumes.has('chapters/v1')).toBe(false)
    expect(harness.current.isExplicitlyCollapsed('chapters/v1')).toBe(false)
    expect(entries.get('nova.outline.disclosure.v1:p1')).toBe(savedBeforeReveal)
  })

  it('remaps persisted key sets when manuscript paths are renamed', () => {
    const { storage, entries } = createMemoryStorage({
      'nova.outline.disclosure.v1:p1': JSON.stringify({
        version: 1,
        collapsed: ['chapters/v00001-old', 'chapters/keep'],
        explicitCollapsed: ['chapters/v00001-old'],
      }),
    })
    const harness = mount({
      projectId: 'p1',
      workspace: '/w1',
      mobile: false,
      containerKeys: ['chapters/v00001-old', 'chapters/keep'],
      selectedFile: null,
      manuscriptRenames: { renames: [RENAME_VOLUME], nonce: 1 },
      storage,
    })
    expect([...harness.current.collapsedVolumes].sort()).toEqual(['chapters/keep', 'chapters/v00002-new'])
    expect(harness.current.isExplicitlyCollapsed('chapters/v00001-old')).toBe(false)
    expect(harness.current.isExplicitlyCollapsed('chapters/v00002-new')).toBe(true)
    const raw = entries.get('nova.outline.disclosure.v1:p1')!
    expect(raw).toContain('chapters/v00002-new')
    expect(raw).not.toContain('chapters/v00001-old')

    harness.rerender({
      manuscriptRenames: {
        renames: [{ ...RENAME_VOLUME, from: 'chapters/v00002-new', to: 'chapters/v00003-next' }],
        nonce: 2,
      },
    })
    expect([...harness.current.collapsedVolumes].sort()).toEqual(['chapters/keep', 'chapters/v00003-next'])
  })

  it('forgets deleted subtrees and falls back safely on corrupt storage', () => {
    const { storage, entries } = createMemoryStorage({
      'nova.outline.disclosure.v1:p1': '{not-json',
    })
    const harness = mount({
      projectId: 'p1',
      workspace: '/w1',
      mobile: true,
      containerKeys: containers,
      selectedFile: 'chapters/v1/s1/ch1.md',
      storage,
    })
    expect([...harness.current.collapsedVolumes]).toEqual(['chapters/v2'])

    act(() => harness.current.toggleVolume('chapters/v1'))
    expect([...harness.current.collapsedVolumes].sort()).toEqual(['chapters/v1', 'chapters/v2'])
    expect(entries.get('nova.outline.disclosure.v1:p1')).toContain('"version":1')

    act(() => harness.current.forgetSubtree('chapters/v1'))
    expect([...harness.current.collapsedVolumes]).toEqual(['chapters/v2'])
    expect(entries.get('nova.outline.disclosure.v1:p1')).not.toContain('chapters/v1')
  })
})
