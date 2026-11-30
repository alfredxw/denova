# Denova website

The public product website lives in `site/` in `alfredxw/denova` and publishes
to <https://alfredxw.github.io/denova/>. The templates, styles, and bilingual
copy preserve the design from `denova-platform/apps/community`. Maintain the
Pages site here. It is separate from the Denova WebUI and the platform's
identity, operations, and legacy preset-sharing APIs.

## Build and preview

Run `node site/build.mjs` with Node.js 24. No package installation or secrets
are required. The build uses screenshots in `img/`, the application icon, and
the public `denova-index` JSON. If GitHub does not return a star count, the
header omits it. The build generates localized home and resource pages,
`/presets/` redirects, and a sitemap.

Serve `site/dist` locally (for example, `python3 -m http.server 4173 --bind
127.0.0.1 --directory site/dist`) and open `/denova/`. All pages must work under
that path, including direct navigation to a resource detail page. The resource
list is readable without JavaScript. Gallery controls, resource filters, and
source URL copying run in the browser. GitHub discovery opens the public
package topic instead of querying the GitHub API from the website. Production
pages send privacy-preserving `$pageview` and CTA click counts directly to the
existing PostHog project (`source=site`, `schema_version=1`) while respecting
Do Not Track and stripping search terms, resource IDs, and URL fragments.

## Publish

Set **Settings → Pages → Source** to **GitHub Actions** in `alfredxw/denova`.
The `Denova Website` workflow uploads only `site/dist/denova`. It publishes on
website source or asset changes to `master`, on manual dispatch, and daily to
pick up catalog updates. A failed build leaves the previous deployment intact.
No custom domain or backend service is needed for the website. Existing
`denova-ai.com` API and preset URLs are not redirected by this deployment.
