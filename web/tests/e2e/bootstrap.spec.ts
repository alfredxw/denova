import { expect, test } from '../support/fixtures'
import { createAndOpenBook } from '../support/api'

test('mounts the application without runtime errors', { tag: '@smoke' }, async ({ page }) => {
  const response = await page.goto('/')

  expect(response?.ok()).toBe(true)
  // The Suspense fallback also carries data-nova-app-shell. Wait for the
  // hydrated workbench so errors during the lazy App import cannot pass.
  await expect(page.getByLabel('工作台侧边栏')).toBeVisible()
  await expect(page.locator('[data-slot=loading-state]:visible')).toHaveCount(0)
})

test('restores writing and game after a full page reload', { tag: '@smoke' }, async ({ page, request }) => {
  await createAndOpenBook(request, 'Startup Reload Book')
  await page.goto('/')
  const sidebar = page.getByLabel('工作台侧边栏')
  await expect(sidebar).toBeVisible()

  for (const destination of ['写作', '游戏']) {
    const button = sidebar.getByRole('button', { name: destination, exact: true })
    await button.click()
    await expect(button).toHaveAttribute('aria-current', 'page')
    await expect(page.locator('[data-slot=loading-state]:visible')).toHaveCount(0)

    await page.reload()
    await expect(sidebar).toBeVisible()
    await expect(button).toHaveAttribute('aria-current', 'page')
    await expect(sidebar.locator('[aria-current="page"]')).toHaveCount(1)
    await expect(page.locator('[data-slot=loading-state]:visible')).toHaveCount(0)
  }
})

test('handles captive-portal HTML errors and preserves mounted workbench during mid-session re-auth across themes and viewports', async ({ page, request, browserDiagnostics }) => {
  await createAndOpenBook(request, 'Reauth Preserved Book')
  browserDiagnostics.allow(/401 \(Unauthorized\)/)
  browserDiagnostics.allow(/status of 401/)

  // 1. Captive-portal 200 OK HTML on /api/auth/status surfaces connection error + Retry instead of bogus login.
  let interceptPortal = true
  await page.route('**/api/auth/status', async (route) => {
    if (interceptPortal) {
      await route.fulfill({ status: 200, contentType: 'text/html; charset=utf-8', body: '<!doctype html><html><body>Wi-Fi Portal</body></html>' })
      return
    }
    await route.continue()
  })
  await page.setViewportSize({ width: 390, height: 844 })
  await page.goto('/')
  await expect(page.getByText('无法连接 Denova')).toBeVisible()
  await expect(page.getByText('收到非预期的非 JSON 响应')).toBeVisible()
  await expect(page.getByLabel('密码')).toHaveCount(0)
  expect(await page.evaluate(() => document.documentElement.scrollWidth)).toBeLessThanOrEqual(390)

  // Recover via Retry button once captive portal clears.
  interceptPortal = false
  await page.getByRole('button', { name: '重试' }).click()
  await expect(page.locator('.nova-mobile-topbar')).toHaveCount(1)
  await page.unroute('**/api/auth/status')

  // 2. Mid-session 401 opens re-auth dialog overlay without unmounting the workbench (verified in dark + light, narrow + wide).
  await page.setViewportSize({ width: 1280, height: 800 })
  await expect(page.getByLabel('工作台侧边栏')).toBeVisible()
  await page.evaluate(() => { (window as unknown as { __draftMarker?: string }).__draftMarker = 'kept-in-memory' })

  let requireAuth = true
  await page.route('**/api/auth/status', async (route) => {
    if (requireAuth) {
      await route.fulfill({ status: 200, contentType: 'application/json', body: JSON.stringify({ local: false, authenticated: false }) })
      return
    }
    await route.continue()
  })
  await page.route('**/api/auth/login', async (route) => {
    requireAuth = false
    await route.fulfill({ status: 200, contentType: 'application/json', body: JSON.stringify({ local: false, authenticated: true }) })
  })
  // Trigger a mid-session 401 response through a real fetchAPI UI request (opening Message Center).
  await page.route('**/api/messages', async (route) => {
    if (requireAuth) {
      await route.fulfill({ status: 401, headers: { 'X-Denova-Auth': 'required' }, contentType: 'application/json', body: JSON.stringify({ error: 'auth required' }) })
      return
    }
    await route.continue()
  })
  await page.getByRole('button', { name: '打开消息中心' }).click()
  const dialog = page.getByRole('dialog', { name: '登录 Denova' })
  await expect(dialog).toBeVisible()
  await expect(dialog.getByText('当前登录状态已过期或凭据已变更。请重新登录以继续工作，未保存的内容将被保留。')).toBeVisible()
  // Underlying workbench remains mounted in DOM behind the modal.
  await expect(page.getByLabel('工作台侧边栏')).toBeAttached()

  // Verify layout bounds in wide dark, narrow light, and wide light themes.
  for (const check of [
    { width: 1280, height: 800, theme: 'dark' },
    { width: 390, height: 844, theme: 'light' },
    { width: 1280, height: 800, theme: 'light' },
  ]) {
    await page.setViewportSize({ width: check.width, height: check.height })
    await page.evaluate((th) => { document.documentElement.dataset.theme = th }, check.theme)
    const box = await dialog.boundingBox()
    expect(box).not.toBeNull()
    expect(box!.x).toBeGreaterThanOrEqual(0)
    expect(box!.x + box!.width).toBeLessThanOrEqual(check.width)
    expect(box!.y).toBeGreaterThanOrEqual(0)
    expect(box!.y + box!.height).toBeLessThanOrEqual(check.height)
    expect(await page.evaluate(() => document.documentElement.scrollWidth)).toBeLessThanOrEqual(check.width)
  }

  // Signing back in closes the dialog while preserving mounted state.
  await dialog.getByLabel('用户名').fill('reader')
  await dialog.getByLabel('密码').fill('secret')
  await dialog.getByRole('button', { name: '登录' }).click()
  await expect(dialog).toBeHidden()
  await expect(page.getByLabel('工作台侧边栏')).toBeVisible()
  expect(await page.evaluate(() => (window as unknown as { __draftMarker?: string }).__draftMarker)).toBe('kept-in-memory')
  await page.unroute('**/api/messages')
  await page.unroute('**/api/auth/login')
  await page.unroute('**/api/auth/status')
})
