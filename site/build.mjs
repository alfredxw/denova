import { createHash } from 'node:crypto'
import { mkdir, readFile, rm, writeFile } from 'node:fs/promises'
import path from 'node:path'
import { fileURLToPath } from 'node:url'
import { loadCatalog } from './catalog.mjs'
import { homePage, screenshots } from './home.mjs'
import { escapeHtml, locales, pageUrl, redirectPage, setAssetFiles, siteUrl } from './pages.mjs'
import { resourcePage, resourcesPage } from './resource-pages.mjs'

const directory = fileURLToPath(new URL('.', import.meta.url))
const output = path.join(directory, 'dist', siteUrl.pathname.slice(1))
const assetSources = {
  'favicon.svg': '../web/public/favicon.svg',
  'github.svg': 'github.svg',
  'icons.svg': 'icons.svg',
  'lucide-license.txt': 'lucide-license.txt',
  'site.css': 'site.css',
  'home.css': 'home.css',
  'analytics.js': 'analytics.js',
  'gallery.js': 'gallery.js',
  'resources.css': 'resources.css',
  'resources.js': 'resources.js',
  ...Object.fromEntries(Object.keys(screenshots).map(name => [`${name}.png`, `../img/${name}.png`])),
}
const hashedExtensions = new Set(['.css', '.js', '.svg', '.png'])

async function loadAssets() {
  const manifest = new Map()
  const files = new Map()
  await Promise.all(Object.entries(assetSources).map(async ([name, source]) => {
    const content = await readFile(path.join(directory, source))
    const ext = path.extname(name)
    let emitted = name
    if (hashedExtensions.has(ext)) {
      const hash = createHash('sha256').update(content).digest('hex').slice(0, 10)
      emitted = `${name.slice(0, -ext.length)}.${hash}${ext}`
    }
    manifest.set(name, emitted)
    files.set(emitted, content)
  }))
  return { manifest, files }
}

async function loadGithubStars() {
  try {
    const response = await fetch('https://api.github.com/repos/alfredxw/denova', { signal: AbortSignal.timeout(5_000) })
    if (!response.ok) throw new Error(`HTTP ${response.status}`)
    const count = (await response.json()).stargazers_count
    if (!Number.isSafeInteger(count) || count < 0) throw new Error('Invalid star count')
    return count
  } catch (error) {
    console.warn(`Omitting GitHub star count: ${error.message}`)
    return null
  }
}

const [{ manifest, files }, entries, githubStars] = await Promise.all([loadAssets(), loadCatalog(), loadGithubStars()])
setAssetFiles(manifest)
const documents = new Map([['index.html', redirectPage('en-US', '')]])
const sitemap = []
for (const locale of locales) {
  documents.set(`${locale}/index.html`, homePage(locale, githubStars))
  documents.set(`${locale}/resources/index.html`, resourcesPage(locale, entries, githubStars))
  documents.set(`${locale}/presets/index.html`, redirectPage(locale, 'resources/'))
  sitemap.push(pageUrl(locale), pageUrl(locale, 'resources/'))
  for (const entry of entries) {
    const route = `resources/${entry.id}/`
    documents.set(`${locale}/${route}index.html`, resourcePage(locale, entry, githubStars))
    sitemap.push(pageUrl(locale, route))
  }
}
documents.set('sitemap.xml', `<?xml version="1.0" encoding="UTF-8"?>
<urlset xmlns="http://www.sitemaps.org/schemas/sitemap/0.9">
${sitemap.map(url => `  <url><loc>${escapeHtml(url)}</loc></url>`).join('\n')}
</urlset>
`)

await rm(output, { recursive: true, force: true })
await mkdir(path.join(output, 'assets'), { recursive: true })
for (const [file, html] of documents) {
  const destination = path.join(output, file)
  await mkdir(path.dirname(destination), { recursive: true })
  await writeFile(destination, html)
}
await Promise.all(Array.from(files, ([file, content]) => writeFile(path.join(output, 'assets', file), content)))
console.log(`Built ${documents.size} documents and ${files.size} assets in ${path.relative(process.cwd(), output)}`)
