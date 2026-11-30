import { categoriesFor, localize, sourceLink } from './catalog.mjs'
import { analyticsAttrs, escapeHtml, icon, layout, messages, pagePath } from './pages.mjs'

const registry = 'https://github.com/alfredxw/denova-index'
const discoveryUrl = 'https://github.com/topics/denova-package'
const catalogName = entry => entry.discovery === 'github_topic' ? 'GitHub Topic' : 'denova-index'
const badge = label => `<span class="resource-badge">${escapeHtml(label)}</span>`

function tags(locale, entry) {
  const { resources } = messages[locale]
  const href = pagePath(locale, 'resources/')
  return `<div class="resource-tags" aria-label="${resources.tagsLabel}">${entry.tags.map(tag => `<a data-tag="${escapeHtml(tag)}" href="${href}?${new URLSearchParams({ tag })}">#${escapeHtml(tag)}</a>`).join('')}</div>`
}

export function resourcesPage(locale, entries, githubStars) {
  const { resources } = messages[locale]
  const href = pagePath(locale, 'resources/')
  const cards = entries.toSorted((left, right) => Number(Boolean(right.featured)) - Number(Boolean(left.featured)) || right.updated_at.localeCompare(left.updated_at)).map(entry => {
    const categories = categoriesFor(entry.kinds)
    const detail = pagePath(locale, `resources/${entry.id}/`)
    const search = [...Object.values(entry.name), ...Object.values(entry.description), entry.author, ...entry.tags].join(' ')
    return `<article class="resource-card" data-categories="${categories.join(' ')}" data-search="${escapeHtml(search)}">
      <div class="resource-card-top">${icon('package-open')}<span>${catalogName(entry)}</span></div>
      <h2><a href="${detail}">${escapeHtml(localize(entry.name, locale))}</a></h2>
      <p class="resource-card-description">${escapeHtml(localize(entry.description, locale))}</p>
      <div class="resource-card-kinds">${categories.map(category => badge(resources.categories[category])).join('')}</div>
      ${tags(locale, entry)}
      <footer><span>${escapeHtml(entry.author)} · ${escapeHtml(entry.updated_at)}</span><a href="${detail}">${resources.details} ${icon('arrow-right')}</a></footer>
    </article>`
  })
  return layout({
    locale,
    route: 'resources/',
    title: `${resources.title} · Denova`,
    description: resources.body,
    githubStars,
    content: `<main id="main-content" class="resource-center community-shell">
      <header class="resource-center-heading">
        <div><h1>${resources.title}</h1><p>${resources.body}</p></div>
        <a href="${registry}/issues/new?template=package.yml" target="_blank" rel="noreferrer">${resources.submit} ${icon('external-link')}</a>
      </header>
      <nav class="resource-sources" aria-label="${resources.sourcesLabel}">
        <a href="${href}" aria-current="page">${resources.indexSource}</a>
        <a href="${discoveryUrl}" target="_blank" rel="noreferrer">${resources.githubSource} ${icon('external-link')}</a>
      </nav>
      <p class="resource-source-help">${resources.indexHelp}</p>
      <div class="resource-layout">
        <nav class="resource-categories" aria-label="${resources.categoriesLabel}" hidden>
          ${Object.entries(resources.categories).map(([category, label]) => `<a data-category="${category}" href="${category === 'all' ? href : `${href}?category=${category}`}">${label}</a>`).join('')}
        </nav>
        <div class="resource-results">
          <form action="${href}" class="resource-search" data-resource-filters role="search" hidden>
            <input type="hidden" name="category" disabled>
            <input type="hidden" name="tag" disabled>
            <label class="resource-search-query">
              <span class="sr-only">${resources.searchLabel}</span>${icon('search')}
              <input type="search" name="q" placeholder="${escapeHtml(resources.searchPlaceholder)}" maxlength="100">
            </label>
            <button class="site-button" type="submit">${resources.searchAction}</button>
          </form>
          <div class="resource-result-summary">
            <span data-resource-count="${escapeHtml(resources.found)}" role="status">${resources.found.replace('{count}', cards.length)}</span>
            <a data-clear-filters href="${href}" hidden>${resources.clear}</a>
            <a data-remove-tag href="${href}" aria-label="${escapeHtml(resources.removeTag)}" hidden></a>
          </div>
          <section class="resource-grid" aria-label="${resources.resultsLabel}">${cards.join('')}</section>
          <section class="resource-empty" data-resource-empty${cards.length ? ' hidden' : ''}>
            ${icon('package-open')}<h2>${resources.emptyTitle}</h2><p>${resources.emptyBody}</p>
          </section>
        </div>
      </div>
    </main>`,
  })
}

export function resourcePage(locale, entry, githubStars) {
  const { resources } = messages[locale]
  const title = localize(entry.name, locale)
  const description = localize(entry.description, locale)
  const source = entry.source
  const href = sourceLink(source)
  const detailSections = [[resources.usage, entry.usage], [resources.compatibility, entry.compatibility]]
    .map(([heading, value]) => [heading, localize(value, locale)])
    .filter(([, value]) => value)
    .map(([heading, value]) => `<section><h2>${heading}</h2><p>${escapeHtml(value)}</p></section>`)
  return layout({
    locale,
    route: `resources/${entry.id}/`,
    title: `${title} · Denova`,
    description,
    githubStars,
    content: `<main id="main-content" class="resource-detail community-shell">
      <a class="resource-detail-back" href="${pagePath(locale, 'resources/')}">${icon('arrow-left')}${resources.back}</a>
      <div class="resource-detail-layout">
        <article class="resource-detail-body">
          <header>
            <span class="resource-origin">${catalogName(entry)} · ${escapeHtml(entry.author)} · ${escapeHtml(entry.updated_at)}</span>
            <h1>${escapeHtml(title)}</h1>
            <p>${escapeHtml(description)}</p>
          </header>
          <section>
            <h2>${resources.contents}</h2>
            <div class="resource-detail-kinds">${entry.kinds.map(kind => {
              const label = kind.split('.').reduce((value, key) => Object.hasOwn(value ?? {}, key) ? value[key] : undefined, resources.kinds)
              return badge(typeof label === 'string' ? label : kind)
            }).join('')}</div>
          </section>
          ${detailSections.join('')}
          ${tags(locale, entry)}
        </article>
        <aside class="resource-import" aria-labelledby="resource-import-heading">
          <h2 id="resource-import-heading">${resources.importTitle}</h2>
          <p>${source.kind === 'github' ? resources.importGithub : resources.importZip}</p>
          <dl>
            <div><dt>${resources.sourceUrl}</dt><dd>${escapeHtml(source.url)}</dd></div>
            ${source.kind === 'github' ? `
            <div><dt>${resources.ref}</dt><dd>${escapeHtml(source.ref || resources.defaultBranch)}</dd></div>
            <div><dt>${resources.directory}</dt><dd>${escapeHtml(source.path || resources.rootDirectory)}</dd></div>` : ''}
          </dl>
          <button class="site-button outline" type="button" data-copy="${escapeHtml(source.url)}" data-copied="${escapeHtml(resources.copied)}" data-copy-failed="${escapeHtml(resources.copyFailed)}" hidden>${icon('copy')}${resources.copySource}</button>
          <span class="resource-copy-status" data-copy-status role="status"></span>
          <a class="site-button ghost" href="${escapeHtml(href)}" target="_blank" rel="noreferrer"${analyticsAttrs('resource_source_click', 'resource_detail', locale)}>${resources.viewSource} ${icon('external-link')}</a>
          <p class="resource-import-note">${resources.importNote}</p>
        </aside>
      </div>
    </main>`,
  })
}
