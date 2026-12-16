import { analyticsAttrs, asset, discord, escapeHtml, github, icon, layout, messages, releases } from './pages.mjs'

export const screenshots = {
  ide: [2956, 1992], setting: [2966, 1996], review: [2968, 2000],
  interactive: [2972, 1994], 'story-teller': [2966, 1994], mobile: [1179, 2556],
}

function screenshot(name, alt) {
  const [width, height] = screenshots[name]
  const loading = name === 'ide' ? 'fetchpriority="high"' : 'loading="lazy"'
  return `<img src="${asset(`${name}.png`)}" alt="${escapeHtml(alt)}" width="${width}" height="${height}" ${loading} draggable="false">`
}

function capabilities(features) {
  return `<div class="capability-rail">${features.map(([symbol, title, body]) => `
    <article class="capability-item">
      <div class="feature-icon">${icon(symbol)}</div>
      <div><h3>${title}</h3><p>${body}</p></div>
    </article>`).join('')}
  </div>`
}

function story(home, section, name) {
  return `<section class="product-story product-story-${section}" aria-labelledby="${section}-heading">
    <div class="community-shell story-shell story-layout">
      <div class="story-copy">
        <span class="story-chapter">${home[`${section}Eyebrow`]}</span>
        <h2 id="${section}-heading">${home[`${section}Title`]}</h2>
        <div class="story-description">
          <p>${home[`${section}Body`]}</p>
          <ul>${[1, 2, 3].map(number => `<li>${home[`${section}Point${number}`]}</li>`).join('')}</ul>
          ${section === 'agent' ? `<p class="runtime-note">${home.agentRuntimeNote}</p>` : ''}
        </div>
      </div>
      <div class="story-window">${screenshot(name, home[`${section}Alt`])}</div>
    </div>
  </section>`
}

function gallery(home) {
  const views = [['interactive', 'Play'], ['story-teller', 'Director'], ['mobile', 'Mobile']]
  return `<div class="narrative-gallery" role="region" aria-label="${escapeHtml(home.galleryLabel)}">
    <div class="gallery-stage">
      ${views.map(([name, mode], index) => {
        const [width, height] = screenshots[name]
        const active = index === 0
        const position = index === 2 ? -1 : index
        return `<div class="gallery-slide" data-active="${active}" style="--image-ratio:${width}/${height};--position:${position}">
          <button type="button" class="gallery-card" aria-label="${escapeHtml(home[`mode${mode}Title`])}" aria-pressed="${active}" aria-controls="gallery-caption" disabled>
            ${screenshot(name, home[`mode${mode}Alt`])}
          </button>
        </div>`
      }).join('')}
    </div>
    <div class="gallery-details">
      <div class="gallery-caption" id="gallery-caption" aria-live="polite" aria-atomic="true">
        ${views.map(([, mode], index) => `<div class="gallery-caption-content"${index ? ' hidden' : ''}>
          <h3><span>0${index + 1}</span>${home[`mode${mode}Title`]}</h3>
          <p>${home[`mode${mode}Body`]}</p>
        </div>`).join('')}
      </div>
      <div class="gallery-navigation" hidden>
        <span class="gallery-hint">${home.galleryHint}</span>
        <button class="site-button outline" type="button" data-gallery-step="-1" aria-label="${escapeHtml(home.galleryPrevious)}">${icon('arrow-left')}</button>
        <button class="site-button outline" type="button" data-gallery-step="1" aria-label="${escapeHtml(home.galleryNext)}">${icon('arrow-right')}</button>
      </div>
    </div>
  </div>`
}

export function homePage(locale, githubStars) {
  const { home, metadata } = messages[locale]
  const tryOnline = locale === 'zh-CN'
    ? 'https://socialistic.ai/zh/skill/denova-b35399?utm_source=github&utm_medium=host_page&utm_campaign=20261213-chinese-novel-gen-skill-authors&utm_content=hyperlink'
    : 'https://socialistic.ai/en/skill/denova-b35399?utm_source=github&utm_medium=host_page&utm_campaign=20261213-chinese-novel-gen-skill-authors&utm_content=hyperlink'
  return layout({
    locale,
    title: metadata.siteName,
    description: metadata.communityDescription,
    githubStars,
    content: `<main id="main-content" class="home-page">
      <section class="home-hero community-shell">
        <div class="hero-copy">
          <div class="hero-badge"><span></span>${home.eyebrow}</div>
          <h1>${home.title}</h1>
          <p>${home.body}</p>
          <div class="hero-actions">
            <a class="hero-primary" href="${releases}" target="_blank" rel="noreferrer"${analyticsAttrs('download_click', 'hero', locale)}>${icon('download')} ${home.download}</a>
            <a class="hero-secondary" href="${tryOnline}" target="_blank" rel="noreferrer">${icon('external-link')} ${home.tryOnline}</a>
            <a class="hero-secondary" href="${github}" target="_blank" rel="noreferrer"${analyticsAttrs('github_click', 'hero', locale)}><img src="${asset('github.svg')}" width="17" height="17" alt="">GitHub</a>
          </div>
          <div class="hero-platforms">${home.platforms}</div>
        </div>
        <div class="product-stage" aria-label="${escapeHtml(home.productPreview)}">
          <div class="product-window">${screenshot('ide', home.productAlt)}</div>
        </div>
      </section>
      <section class="home-proof community-shell" aria-labelledby="capabilities-heading">
        <div class="section-heading">
          <span>${home.capabilitiesEyebrow}</span>
          <h2 id="capabilities-heading">${home.capabilitiesTitle}</h2>
          <p>${home.capabilitiesBody}</p>
        </div>
        ${capabilities(['book-open', 'bot', 'wand-sparkles', 'git-branch'].map((symbol, index) => [
          symbol, home[`feature${index + 1}Title`], home[`feature${index + 1}Body`],
        ]))}
      </section>
      ${story(home, 'world', 'setting')}
      ${story(home, 'agent', 'review')}
      <section id="games" class="product-story narrative-section" aria-labelledby="narrative-heading">
        <div class="community-shell story-shell story-heading">
          <div><span class="story-chapter">${home.narrativeEyebrow}</span><h2 id="narrative-heading">${home.narrativeTitle}</h2></div>
          <div class="story-description"><p>${home.narrativeBody}</p></div>
        </div>
        <div class="community-shell story-shell">${gallery(home)}</div>
      </section>
      <section id="tools" class="home-tools community-shell" aria-labelledby="tools-heading">
        <div class="section-heading">
          <span>${home.toolsEyebrow}</span>
          <h2 id="tools-heading">${home.toolsTitle}</h2>
          <p>${home.toolsBody}</p>
        </div>
        ${capabilities([['images', 'image'], ['automation', 'clock'], ['resources', 'boxes'], ['extensions', 'puzzle']].map(([name, symbol]) => [
          symbol, home.tools[name].title, home.tools[name].body,
        ]))}
      </section>
      <section class="community-section community-shell" aria-labelledby="community-heading">
        <div class="community-intro">
          <span>${home.communityEyebrow}</span>
          <h2 id="community-heading">${home.communityTitle}</h2>
          <p>${home.communityBody}</p>
          <a href="${discord}" class="text-link" target="_blank" rel="noreferrer"${analyticsAttrs('discord_click', 'community', locale)}>${home.communityAction} ${icon('arrow-right')}</a>
        </div>
        <div class="community-portal">
          <a class="discord-card" href="${discord}" target="_blank" rel="noreferrer" aria-label="${escapeHtml(home.joinDiscord)}"${analyticsAttrs('discord_click', 'community_card', locale)}>
            <span class="discord-card-mark" aria-hidden="true">#</span>
            <span class="discord-card-content">
              <span class="discord-card-kicker"><span aria-hidden="true"></span>${home.discordKicker}</span>
              <strong>${home.discordTitle}</strong>
              <span class="discord-card-body">${home.discordBody}</span>
              <span class="discord-card-topics" aria-hidden="true">
                <span>${home.discordTopicWorkflows}</span><span>${home.discordTopicAgents}</span><span>${home.discordTopicShowcase}</span>
              </span>
              <span class="discord-card-action">${home.joinDiscord} ${icon('external-link')}</span>
            </span>
          </a>
        </div>
      </section>
      <section class="home-closing">
        <div class="community-shell home-closing-inner">
          <span>${home.closingEyebrow}</span>
          <h2>${home.closingTitle}</h2>
          <p>${home.closingBody}</p>
          <div class="hero-actions">
            <a class="hero-primary" href="${releases}" target="_blank" rel="noreferrer"${analyticsAttrs('download_click', 'closing', locale)}>${icon('download')} ${home.download}</a>
            <a class="hero-secondary" href="${discord}" target="_blank" rel="noreferrer"${analyticsAttrs('discord_click', 'closing', locale)}>${home.closingCommunity} ${icon('arrow-right')}</a>
          </div>
          <p class="release-note">${home.releaseNote} <a href="${github}/releases" target="_blank" rel="noreferrer">${home.releaseNotes}</a></p>
        </div>
      </section>
    </main>`,
  })
}
