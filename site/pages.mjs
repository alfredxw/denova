import enUS from './messages/en-US.json' with { type: 'json' }
import zhCN from './messages/zh-CN.json' with { type: 'json' }

export const messages = { 'en-US': enUS, 'zh-CN': zhCN }
export const locales = Object.keys(messages)
export const siteUrl = new URL('https://alfredxw.github.io/denova/')
export const github = 'https://github.com/alfredxw/denova'
export const releases = `${github}/releases/latest`
export const discord = 'https://discord.gg/BM6dRmyvvZ'
let assetFiles = new Map()
export function setAssetFiles(files) {
  assetFiles = new Map(files)
}
export const asset = file => {
  const resolved = assetFiles.get(file)
  if (assetFiles.size && !resolved) throw new Error(`Unknown asset: ${file}`)
  return `${siteUrl.pathname}assets/${resolved ?? file}`
}
export const pagePath = (locale, route = '') => `${siteUrl.pathname}${locale}/${route}`
export const pageUrl = (locale, route = '') => new URL(pagePath(locale, route), siteUrl).href
const entities = { '&': '&amp;', '<': '&lt;', '>': '&gt;', '"': '&quot;', "'": '&#39;' }
export const escapeHtml = value => String(value).replace(/[&<>"']/gu, character => entities[character])
export const analyticsAttrs = (event, location, locale) =>
  ` data-analytics-event="${event}" data-analytics-location="${location}" data-analytics-locale="${locale}"`

export function icon(name) {
  return `<svg class="icon" width="24" height="24" viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="2" stroke-linecap="round" stroke-linejoin="round" aria-hidden="true"><use href="${asset('icons.svg')}#${name}"></use></svg>`
}

function siteHeader(locale, route, githubStars) {
  const { language, common, nav } = messages[locale]
  const alternate = locales.find(other => other !== locale)
  const stars = githubStars === null ? '' : new Intl.NumberFormat('en-US', { notation: 'compact', maximumFractionDigits: 1 }).format(githubStars)
  const githubLabel = stars ? nav.githubStars.replace('{count, number}', new Intl.NumberFormat(locale).format(githubStars)) : nav.github
  return `<header class="site-header">
    <a href="#main-content" class="site-skip-link">${common.skipToContent}</a>
    <div class="community-shell site-header-inner">
      <a href="${pagePath(locale)}" class="site-brand"><img src="${asset('favicon.svg')}" width="28" height="28" alt="">Denova</a>
      <nav class="site-nav" aria-label="${common.primaryNavigation}">
        <a href="${pagePath(locale)}"${!route ? ' aria-current="page"' : ''}>${nav.home}</a>
        <a href="${pagePath(locale, 'resources/')}"${route ? ' aria-current="page"' : ''}>${nav.resources}</a>
        <a class="site-nav-external" href="${discord}" target="_blank" rel="noreferrer"${analyticsAttrs('discord_click', 'header', locale)}>${nav.community} ${icon('external-link')}</a>
        <a class="site-nav-external site-github" href="${github}" target="_blank" rel="noreferrer" aria-label="${escapeHtml(githubLabel)}"${analyticsAttrs('github_click', 'header', locale)}>
          <span>${nav.github}</span>
          ${stars ? `<span class="site-github-count" aria-hidden="true">${icon('star')}${stars}</span>` : ''}
        </a>
      </nav>
      <div class="site-actions">
        <a class="site-language" href="${pagePath(alternate, route)}" lang="${alternate}" hreflang="${alternate}">${icon('globe')}${messages[alternate].language}</a>
        <a class="site-download" href="${releases}" target="_blank" rel="noreferrer"${analyticsAttrs('download_click', 'header', locale)}>${icon('download')}<span>${nav.download}</span></a>
      </div>
    </div>
  </header>`
}

function siteFooter(locale, route) {
  const { common, footer, home, nav } = messages[locale]
  const alternate = locales.find(other => other !== locale)
  return `<footer class="site-footer">
    <div class="community-shell site-footer-inner">
      <div class="site-footer-top">
        <a href="${pagePath(locale)}" class="footer-brand">
          <img src="${asset('favicon.svg')}" width="30" height="30" alt="">
          <div><strong>Denova</strong><p>${footer.tagline}</p></div>
        </a>
        <nav class="footer-columns" aria-label="${common.footerNavigation}">
          <div>
            <p>${footer.product}</p>
            <a href="${pagePath(locale, 'resources/')}">${nav.resources}</a>
            <a href="${releases}" target="_blank" rel="noreferrer"${analyticsAttrs('download_click', 'footer', locale)}>${nav.download}</a>
            <a href="${github}" target="_blank" rel="noreferrer"${analyticsAttrs('github_click', 'footer', locale)}>GitHub</a>
            <a href="${github}/releases" target="_blank" rel="noreferrer">${footer.releases}</a>
          </div>
          <div>
            <p>${footer.community}</p>
            <a href="${discord}" target="_blank" rel="noreferrer"${analyticsAttrs('discord_click', 'footer', locale)}>${home.joinDiscord}</a>
          </div>
          <div>
            <p>${footer.project}</p>
            <a href="${github}/issues" target="_blank" rel="noreferrer">${footer.issues}</a>
            <a href="${github}/blob/master/LICENSE" target="_blank" rel="noreferrer">${footer.licenseLink}</a>
            <a class="footer-language" href="${pagePath(alternate, route)}" lang="${alternate}" hreflang="${alternate}">${messages[alternate].language}</a>
          </div>
        </nav>
      </div>
      <div class="site-footer-bottom"><span>© ${new Date().getUTCFullYear()} Denova</span><span>${footer.license}</span></div>
    </div>
  </footer>`
}

export function layout({ locale, route = '', title, description, content, githubStars = null }) {
  const stylesheet = route ? 'resources.css' : 'home.css'
  const script = route ? 'resources.js' : 'gallery.js'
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
  <link rel="stylesheet" href="${asset(stylesheet)}">
  <script type="module" src="${asset('analytics.js')}" data-analytics-host="${siteUrl.hostname}" data-analytics-base="${siteUrl.pathname.replace(/\/$/u, '')}"></script>
  <script type="module" src="${asset(script)}"></script>
</head>
<body>
  ${siteHeader(locale, route, githubStars)}
  ${content}
  ${siteFooter(locale, route)}
</body>
</html>
`
}

export function redirectPage(locale, route) {
  const href = pagePath(locale, route)
  const label = route ? messages[locale].nav.resources : 'Denova'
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
