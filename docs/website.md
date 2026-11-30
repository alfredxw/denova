# Denova website

The public product website is built from `site/` and published to
<https://alfredxw.github.io/denova/>. It is separate from the Denova WebUI and
the platform's identity, operations, and legacy preset-sharing APIs.

## Build and preview

Run `node site/build.mjs` with Node.js 24. No package installation or secrets
are required. The build uses existing screenshots in `img/`, the application
icon, and the public `denova-index` JSON. It generates localized home pages,
resource listings and detail pages, `/presets/` redirects, and a sitemap.

Serve `site/dist` locally (for example, `python3 -m http.server 4173 --bind
127.0.0.1 --directory site/dist`) and open `/denova/`. All pages must work under
that path, including direct navigation to a resource detail page. The resource
list is readable without JavaScript; search and category filters run locally.
To browse submissions not yet in the index, follow the GitHub topic link.

## Publish

Set **Settings → Pages → Source** to **GitHub Actions** in `alfredxw/denova`.
The `Denova Website` workflow uploads only `site/dist/denova`. It publishes on
website source or asset changes to `master`, on manual dispatch, and daily to
pick up catalog updates. A failed build leaves the previous deployment intact.
No custom domain or backend service is needed for the website. Existing
`denova-ai.com` API and preset URLs are not redirected by this deployment.
