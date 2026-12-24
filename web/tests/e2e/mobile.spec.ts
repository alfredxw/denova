import { expect, test } from '../support/fixtures'
import { createAndOpenBook, createProjectFile } from '../support/api'

async function expectInsideViewport(page: import('@playwright/test').Page) {
  const width = page.viewportSize()!.width
  expect(await page.evaluate(() => document.documentElement.scrollWidth)).toBeLessThanOrEqual(width)
  const shell = page.locator('[data-nova-mobile-shell="true"]')
  await expect(shell).toBeVisible()
  const bounds = await shell.boundingBox()
  expect(bounds!.width).toBeLessThanOrEqual(width)
}

test('mobile destinations, files sheet, and Writing editor fit within viewport', async ({ page, request }) => {
  test.setTimeout(60_000)
  const book = await createAndOpenBook(request, `Mobile Book ${test.info().project.name}`)
  await createProjectFile(request, book.projectId, 'chapters/mobile-chapter.md', '# Mobile Chapter\n\nThe station clock stopped at noon.\n')
  await page.setViewportSize({ width: 390, height: 844 })
  await page.goto('/')

  await expect(page.locator('.nova-mobile-topbar')).toHaveCount(1)
  await page.getByRole('button', { name: '文件', exact: true }).click()
  const files = page.getByRole('dialog', { name: '项目', exact: true })
  await expect(files).toBeVisible()
  await page.keyboard.press('Escape')
  await expect(files).toBeHidden()

  for (const destination of ['资料库', '游戏', '工作台', '版本管理', '设置']) {
    await page.getByRole('button', { name: '导航菜单', exact: true }).click()
    const drawer = page.getByRole('dialog', { name: '导航菜单', exact: true })
    await drawer.getByRole('button', { name: destination, exact: true }).click()
    await expect(drawer).toBeHidden()
    await expect(page.locator('[data-slot=loading-state]:visible')).toHaveCount(0)
    await expectInsideViewport(page)
  }
})
