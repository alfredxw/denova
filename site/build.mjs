import { copyFile, mkdir, rm, writeFile } from 'node:fs/promises'
import path from 'node:path'
import { fileURLToPath } from 'node:url'
import { loadCatalog } from './catalog.mjs'
import { homePage, screenshots } from './home.mjs'
import { escapeHtml, locales, pageUrl, redirectPage, siteUrl } from './pages.mjs'
import { resourcePage, resourcesPage } from './resource-pages.mjs'

const directory = fileURLToPath(new URL('.', import.meta.url))
const output = path.join(directory, 'dist', siteUrl.pathname.slice(1))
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

const [entries, githubStars] = await Promise.all([loadCatalog(), loadGithubStars()])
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
const assets = {
  'favicon.svg': '../web/public/favicon.svg',
  'github.svg': 'github.svg',
  'icons.svg': 'icons.svg',
  'lucide-license.txt': 'lucide-license.txt',
  'site.css': 'site.css',
  'home.css': 'home.css',
  'gallery.js': 'gallery.js',
  'resources.css': 'resources.css',
  'resources.js': 'resources.js',
  ...Object.fromEntries(Object.keys(screenshots).map(name => [`${name}.png`, `../img/${name}.png`])),
}
await Promise.all(Object.entries(assets).map(([file, source]) => copyFile(path.join(directory, source), path.join(output, 'assets', file))))
console.log(`Built ${documents.size} documents and ${Object.keys(assets).length} assets in ${path.relative(process.cwd(), output)}`)
