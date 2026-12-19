import { expect, test, type Page } from '../support/fixtures'
import { createAndOpenBook, createProjectFile } from '../support/api'

async function openProjectDrawer(page: Page) {
  await page.getByRole('button', { name: '文件', exact: true }).click()
  const drawer = page.getByRole('dialog', { name: '项目', exact: true })
  await expect(drawer).toBeVisible()
  return drawer
}

test('mobile outline keeps only the current volume open, locates the chapter, and honours explicit collapse', async ({ page, request }) => {
  test.setTimeout(90_000)
  const book = await createAndOpenBook(request, `Mobile Outline ${test.info().project.name}`)
  const volumes = [
    { key: 'v00001-第一卷-风起', label: '第一卷', count: 8 },
    { key: 'v00002-第二卷-云涌', label: '第二卷', count: 8 },
  ]
  const paths: string[] = []
  for (const volume of volumes) {
    for (let index = 1; index <= volume.count; index += 1) {
      const path = `chapters/${volume.key}/ch000${String(index).padStart(2, '0')}-第${index}章-章节${index}.md`
      paths.push(path)
      await createProjectFile(request, book.projectId, path, `# 第${index}章\n\n${volume.label}第${index}章的正文。\n`)
    }
  }
  const selectedPath = paths[paths.length - 1]!
  await page.setViewportSize({ width: 390, height: 844 })
  await page.goto('/')

  let drawer = await openProjectDrawer(page)
  const firstVolume = drawer.getByRole('button', { name: /第一卷/ })
  const secondVolume = drawer.getByRole('button', { name: /第二卷/ })
  await expect(firstVolume).toBeVisible()
  await expect(secondVolume).toBeVisible()

  // Explicitly collapse volume 1, expand volume 2, and select its last chapter.
  if ((await firstVolume.getAttribute('aria-expanded')) !== 'false') await firstVolume.click()
  if ((await secondVolume.getAttribute('aria-expanded')) !== 'true') await secondVolume.click()
  const selectedRow = drawer.locator(`[data-chapter-path="${selectedPath}"]`)
  await expect(selectedRow).toBeVisible()
  await selectedRow.locator('button').first().click()
  await expect(drawer).toBeHidden()
  await expect(page.getByText(`第二卷第8章的正文。`, { exact: true })).toBeVisible()

  // Reopening the drawer lands on the current volume/chapter; the other volume stays folded.
  drawer = await openProjectDrawer(page)
  const reopenedFirst = drawer.getByRole('button', { name: /第一卷/ })
  const reopenedSecond = drawer.getByRole('button', { name: /第二卷/ })
  await expect(reopenedFirst).toHaveAttribute('aria-expanded', 'false')
  await expect(reopenedSecond).toHaveAttribute('aria-expanded', 'true')
  const reopenedRow = drawer.locator(`[data-chapter-path="${selectedPath}"]`)
  await expect(reopenedRow).toBeVisible()
  await expect(reopenedSecond.locator('[data-outline-current-volume="true"]')).toBeVisible()

  const scroller = drawer.locator('[data-testid="virtuoso-scroller"], [data-virtuoso-scroller]').first()
  const drawerBox = await (await scroller.elementHandle())!.boundingBox()
  const rowBox = await reopenedRow.boundingBox()
  expect(drawerBox).not.toBeNull()
  expect(rowBox).not.toBeNull()
  expect(rowBox!.y).toBeGreaterThanOrEqual(drawerBox!.y - 1)
  expect(rowBox!.y + rowBox!.height).toBeLessThanOrEqual(drawerBox!.y + drawerBox!.height + 1)

  // Collapsing the current volume is not overridden on reopen and keeps the "current chapter here" marker.
  await reopenedSecond.click()
  await expect(reopenedSecond).toHaveAttribute('aria-expanded', 'false')
  await expect(reopenedRow).toBeHidden()
  await expect(reopenedSecond.locator('[data-outline-current-volume="true"]')).toBeVisible()
  await drawer.getByRole('button', { name: '关闭', exact: true }).click()
  await expect(drawer).toBeHidden()

  drawer = await openProjectDrawer(page)
  const collapsedSecond = drawer.getByRole('button', { name: /第二卷/ })
  await expect(collapsedSecond).toHaveAttribute('aria-expanded', 'false')
  await expect(drawer.locator(`[data-chapter-path="${selectedPath}"]`)).toBeHidden()
  await expect(collapsedSecond.locator('[data-outline-current-volume="true"]')).toBeVisible()

  // Expanding it again reveals and locates the chapter again, and survives a reload.
  await collapsedSecond.click()
  const expandedRow = drawer.locator(`[data-chapter-path="${selectedPath}"]`)
  await expect(expandedRow).toBeVisible()
  const expandedBox = await expandedRow.boundingBox()
  expect(expandedBox).not.toBeNull()
  expect(expandedBox!.y).toBeGreaterThanOrEqual(drawerBox!.y - 1)
  expect(expandedBox!.y + expandedBox!.height).toBeLessThanOrEqual(drawerBox!.y + drawerBox!.height + 1)
  await page.reload()
  drawer = await openProjectDrawer(page)
  await expect(drawer.getByRole('button', { name: /第二卷/ })).toHaveAttribute('aria-expanded', 'true')
  await expect(drawer.locator(`[data-chapter-path="${selectedPath}"]`)).toBeVisible()
})
