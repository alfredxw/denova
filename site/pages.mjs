import { categoriesFor, localize, sourceLink } from './catalog.mjs'
import { messages } from './messages.mjs'

export const siteUrl = new URL('https://alfredxw.github.io/denova/')
export const locales = Object.keys(messages)
const github = 'https://github.com/alfredxw/denova'
const releases = `${github}/releases/latest`
const discord = 'https://discord.gg/BM6dRmyvvZ'
const catalogRepository = 'https://github.com/alfredxw/denova-index'
const asset = file => `${siteUrl.pathname}assets/${file}`
const pagePath = (locale, route = '') => `${siteUrl.pathname}${locale}/${route}`
export const pageUrl = (locale, route = '') => new URL(pagePath(locale, route), siteUrl).href
const entities = { '&': '&amp;', '<': '&lt;', '>': '&gt;', '"': '&quot;', "'": '&#39;' }
export const escapeHtml = value => String(value).replace(/[&<>"']/gu, character => entities[character])

export const screenshots = {
  ide: [2956, 1992], setting: [2966, 1996], review: [2968, 2000],
  interactive: [2972, 1994], 'story-teller': [2966, 1994], mobile: [1179, 2556],
}

function screenshot(name, alt) {
  const [width, height] = screenshots[name]
  const loading = name === 'ide' ? 'fetchpriority="high"' : 'loading="lazy"'
  return `<img src="${asset(`${name}.png`)}" alt="${escapeHtml(alt)}" width="${width}" height="${height}" ${loading}>`
}

function layout(locale, route, title, description, content) {
  const text = messages[locale]
  const language = locales.find(other => other !== locale)
  const current = route ? 'resources' : 'home'
  return `<!doctype html>
<html lang="${locale}">
<head>
  <meta charset="utf-8">
  <meta name="viewport" content="width=device-width, initial-scale=1">
  <title>${escapeHtml(title)}</title>
  <meta name="description" content="${escapeHtml(description)}">
  <link rel="canonical" href="${pageUrl(locale, route)}">
  ${locales.map(other => `<link rel="alternate" hreflang="${other}" href="${pageUrl(other, route)}">`).join('\n  ')}
  <link rel="alternate" hreflang="x-default" href="${pageUrl('en-US', route)}">
  <meta property="og:title" content="${escapeHtml(title)}">
  <meta property="og:description" content="${escapeHtml(description)}">
  <meta property="og:url" content="${pageUrl(locale, route)}">
  <meta property="og:image" content="${new URL(asset('ide.png'), siteUrl).href}">
  <link rel="icon" href="${asset('favicon.svg')}" type="image/svg+xml">
  <link rel="stylesheet" href="${asset('site.css')}">
  ${route ? `<script type="module" src="${asset('resources.js')}"></script>` : ''}
</head>
<body>
  <a class="skip" href="#main-content">${text.skip}</a>
  <header class="site-header">
    <div class="shell header-inner">
      <a href="${pagePath(locale)}" class="brand"><img src="${asset('favicon.svg')}" width="30" height="30" alt="">Denova</a>
      <nav>
        <a href="${pagePath(locale)}"${current === 'home' ? ' aria-current="page"' : ''}>${text.home}</a>
        <a href="${pagePath(locale, 'resources/')}"${current === 'resources' ? ' aria-current="page"' : ''}>${text.resources}</a>
        <a href="${discord}">Discord</a>
        <a href="${github}">GitHub</a>
      </nav>
      <div class="actions">
        <a href="${pagePath(language, route)}" lang="${language}" hreflang="${language}">${messages[language].language}</a>
        <a class="button primary" href="${releases}">${text.download}</a>
      </div>
    </div>
  </header>
  ${content}
  <footer class="shell site-footer">
    <a class="brand" href="${pagePath(locale)}">Denova</a>
    <a href="${github}/blob/master/LICENSE">${text.license}</a>
    <a href="${discord}">${text.discord}</a>
  </footer>
</body>
</html>
`
}

export function homePage(locale) {
  const text = messages[locale]
  const features = entries => entries.map(([title, body]) => `<article><h3>${title}</h3><p>${body}</p></article>`).join('')
  return layout(locale, '', text.siteTitle, text.intro, `
  <main id="main-content" class="shell home">
    <section class="hero">
      <p class="eyebrow">${text.platform}</p>
      <h1>${text.hero}</h1>
      <p>${text.intro}</p>
      <div class="actions">
        <a class="button primary" href="${releases}">${text.download}</a>
        <a class="button" href="${github}">GitHub</a>
      </div>
      <div class="product-window">${screenshot('ide', text.heroAlt)}</div>
    </section>
    <section>
      <h2>${text.capabilitiesTitle}</h2>
      <div class="feature-grid">${features(text.capabilities)}</div>
    </section>
    ${[['setting', text.lore], ['review', text.review]].map(([image, [title, body, alt]]) => `
    <section class="showcase">
      <div><h2>${title}</h2><p>${body}</p></div>
      ${screenshot(image, alt)}
    </section>`).join('')}
    <section>
      <h2>${text.narrativeTitle}</h2>
      <p>${text.narrativeBody}</p>
      <div class="gallery">${['interactive', 'story-teller', 'mobile'].map((image, index) => `
        <figure>${screenshot(image, text.gallery[index])}<figcaption>${text.gallery[index]}</figcaption></figure>`).join('')}
      </div>
    </section>
    <section>
      <h2>${text.toolsTitle}</h2>
      <div class="feature-grid">${features(text.tools)}</div>
      <a class="button" href="${pagePath(locale, 'resources/')}">${text.resources} →</a>
    </section>
    <section class="closing">
      <h2>${text.communityTitle}</h2>
      <p>${text.communityBody}</p>
      <div class="actions">
        <a class="button primary" href="${releases}">${text.download}</a>
        <a class="button" href="${discord}">${text.discord}</a>
      </div>
    </section>
  </main>`)
}

export function resourcesPage(locale, entries) {
  const text = messages[locale]
  const cards = entries.toSorted((left, right) => Number(Boolean(right.featured)) - Number(Boolean(left.featured))).map(entry => {
    const categories = categoriesFor(entry.kinds)
    return `<article class="resource-card" data-categories="${categories.join(' ')}">
      ${entry.featured ? `<span class="tag">${text.featured}</span>` : ''}
      <h2><a href="${pagePath(locale, `resources/${entry.id}/`)}">${escapeHtml(localize(entry.name, locale))}</a></h2>
      <p>${escapeHtml(localize(entry.description, locale))}</p>
      <p class="resource-author">${escapeHtml(entry.author)}</p>
      <ul class="tags">${[...categories.map(category => text.categories[category]), ...entry.tags].map(tag => `<li class="tag">${escapeHtml(tag)}</li>`).join('')}</ul>
    </article>`
  })
  return layout(locale, 'resources/', `${text.resourcesTitle} · Denova`, text.resourcesBody, `
  <main id="main-content" class="shell subpage">
    <h1>${text.resourcesTitle}</h1>
    <p>${text.resourcesBody}</p>
    <div class="actions">
      <a class="button" href="https://github.com/topics/denova-package">${text.discover}</a>
      <a class="button" href="${catalogRepository}/issues/new?template=package.yml">${text.submit}</a>
    </div>
    <form class="resource-filters" data-resource-filters role="search" hidden>
      <label>${text.search}<input type="search" name="q" maxlength="100"></label>
      <label>${text.category}<select name="category">${Object.entries(text.categories).map(([key, label]) => `<option value="${key}">${label}</option>`).join('')}</select></label>
    </form>
    <div class="resource-grid">${cards.join('')}</div>
    <p data-resource-empty role="status"${cards.length ? ' hidden' : ''}>${text.empty}</p>
  </main>`)
}

export function resourcePage(locale, entry) {
  const text = messages[locale]
  const title = localize(entry.name, locale)
  const description = localize(entry.description, locale)
  const href = sourceLink(entry.source)
  const detailSections = [[text.usage, entry.usage], [text.compatibility, entry.compatibility]]
    .filter(([, value]) => value)
    .map(([heading, value]) => `<section><h2>${heading}</h2><p class="resource-prose">${escapeHtml(localize(value, locale))}</p></section>`)
  return layout(locale, `resources/${entry.id}/`, `${title} · Denova`, description, `
  <main id="main-content" class="shell subpage">
    <a href="${pagePath(locale, 'resources/')}">← ${text.resources}</a>
    <h1>${escapeHtml(title)}</h1>
    <p class="resource-author">${escapeHtml(entry.author)}</p>
    <p>${escapeHtml(description)}</p>
    ${detailSections.join('')}
    <section class="source-panel">
      <h2>${text.source}</h2>
      <code>${escapeHtml(entry.source.url)}</code>
      ${entry.source.ref ? `<p>${text.ref}: <code>${escapeHtml(entry.source.ref)}</code></p>` : ''}
      ${entry.source.path ? `<p>${text.directory}: <code>${escapeHtml(entry.source.path)}</code></p>` : ''}
      <div class="actions">
        <a class="button primary" href="${escapeHtml(href)}">${text.viewSource}</a>
        <button class="button" type="button" data-copy="${escapeHtml(entry.source.url)}" data-copied="${text.copied}" data-copy-failed="${text.copyFailed}" hidden>${text.copy}</button>
        <span data-copy-status role="status"></span>
      </div>
    </section>
  </main>`)
}

export function redirectPage(locale, route) {
  const href = pagePath(locale, route)
  const label = route ? messages[locale].resources : 'Denova'
  return `<!doctype html>
<html lang="${locale}">
<head>
  <meta charset="utf-8">
  <meta name="viewport" content="width=device-width, initial-scale=1">
  <meta http-equiv="refresh" content="0; url=${href}">
  <link rel="canonical" href="${pageUrl(locale, route)}">
  <link rel="icon" href="${asset('favicon.svg')}" type="image/svg+xml">
  <title>${label}</title>
</head>
<body><a href="${href}">${label}</a></body>
</html>
`
}
