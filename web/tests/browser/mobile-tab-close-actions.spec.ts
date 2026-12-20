import { expect, test, type Page } from '../support/fixtures'
import { createAndOpenBook, createProjectFile } from '../support/api'

async function openChapterTab(page: Page, title: RegExp) {
  await page.getByRole('button', { name: '文件', exact: true }).click()
  const drawer = page.getByRole('dialog', { name: '项目', exact: true })
  await expect(drawer).toBeVisible()
  await drawer.getByRole('button', { name: '项目文件', exact: true }).click()
  await drawer.getByRole('treeitem', { name: title }).click()
  await expect(drawer).toBeHidden()
}

test('mobile tab actions close tabs to the left, right, or all at once', async ({ page, request }) => {
  test.setTimeout(90_000)
  const book = await createAndOpenBook(request, `Mobile Tab Close ${test.info().project.name}`)
  for (const [index, label] of [[1, '甲'], [2, '乙'], [3, '丙']] as const) {
    await createProjectFile(request, book.projectId, `chapters/ch0000${index}-第${index}章-${label}.md`, `# 第${index}章 ${label}\n\n第${index}章正文。\n`)
  }
  await page.setViewportSize({ width: 390, height: 844 })
  await page.goto('/')
  const strip = page.locator('[data-writing-content-layer] [data-slot="workbench-tab-strip"]')
  const tab = (title: RegExp) => strip.getByRole('tab', { name: title })
  const openActions = () => strip.getByRole('button', { name: '当前标签页操作', exact: true }).click()

  await openChapterTab(page, /^第1章/)
  await openChapterTab(page, /^第2章/)
  await openChapterTab(page, /^第3章/)
  await expect(strip.getByRole('tab')).toHaveCount(3)
  await expect(tab(/^第3章/)).toHaveAttribute('aria-selected', 'true')
  await openActions()
  await expect(page.getByRole('menuitem', { name: '关闭左侧', exact: true })).toBeEnabled()
  await expect(page.getByRole('menuitem', { name: '关闭右侧', exact: true })).toBeDisabled()
  await expect(page.getByRole('menuitem', { name: '全部关闭', exact: true })).toBeEnabled()
  await page.getByRole('menuitem', { name: '关闭左侧', exact: true }).click()
  await expect(strip.getByRole('tab')).toHaveCount(1)
  await expect(tab(/^第3章/)).toHaveAttribute('aria-selected', 'true')

  await openChapterTab(page, /^第1章/)
  await openChapterTab(page, /^第2章/)
  await expect(strip.getByRole('tab')).toHaveCount(3)
  await tab(/^第3章/).click()
  await expect(tab(/^第3章/)).toHaveAttribute('aria-selected', 'true')
  await openActions()
  await expect(page.getByRole('menuitem', { name: '关闭左侧', exact: true })).toBeDisabled()
  await page.getByRole('menuitem', { name: '关闭右侧', exact: true }).click()
  await expect(strip.getByRole('tab')).toHaveCount(1)
  await expect(tab(/^第3章/)).toHaveAttribute('aria-selected', 'true')

  await openChapterTab(page, /^第1章/)
  await openChapterTab(page, /^第2章/)
  await expect(strip.getByRole('tab')).toHaveCount(3)
  await openActions()
  await page.getByRole('menuitem', { name: '全部关闭', exact: true }).click()
  await expect(strip.getByRole('tab')).toHaveCount(0)
})
