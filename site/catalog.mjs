export const catalogUrl = 'https://alfredxw.github.io/denova-index/index.json'

export async function loadCatalog() {
  const response = await fetch(catalogUrl, { signal: AbortSignal.timeout(30_000) })
  if (!response.ok) throw new Error(`Unable to read resource catalog: HTTP ${response.status}`)
  const catalog = await response.json()
  if (catalog.schema_version !== 1 || !Array.isArray(catalog.entries)) {
    throw new Error('Unsupported resource catalog format')
  }
  const ids = new Set()
  for (const entry of catalog.entries) {
    if (typeof entry.id !== 'string' || !/^[\w-]+(?:\.[\w-]+)*$/u.test(entry.id) || ids.has(entry.id.toLowerCase())) {
      throw new Error(`Invalid or duplicate resource ID: ${entry.id}`)
    }
    ids.add(entry.id.toLowerCase())
  }
  return catalog.entries
}

export function localize(text, locale) {
  return text?.[locale] || text?.['en-US'] || text?.['zh-CN'] || Object.values(text ?? {})[0] || ''
}

export function categoriesFor(kinds) {
  return [
    kinds.some(kind => kind.startsWith('preset.')) && 'presets',
    kinds.includes('style.reference') && 'styles',
    kinds.includes('skill') && 'skills',
    kinds.some(kind => ['lore.collection', 'game.openings', 'project.cover', 'project.creator'].includes(kind)) && 'content',
    kinds.includes('extension.plugin') && 'plugins',
    kinds.includes('extension.game') && 'games',
  ].filter(Boolean)
}

export function sourceLink(source) {
  const url = new URL(source.url)
  if (url.protocol !== 'https:' || url.username || url.password) {
    throw new Error('Resource source must be a credential-free HTTPS URL')
  }
  if (source.kind === 'https_zip') return url.href
  if (source.kind !== 'github' || !/^https:\/\/github\.com\/[\w.-]+\/[\w.-]+\/?$/u.test(url.href)) {
    throw new Error('Invalid GitHub package source')
  }
  if (!source.ref) return url.href
  const segments = ['tree', source.ref, ...(source.path || '').split('/').filter(Boolean)]
  return `${url.href.replace(/\/$/u, '')}/${segments.map(encodeURIComponent).join('/')}`
}
