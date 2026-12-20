import { expect, test, type APIRequestContext, type Page } from '../support/fixtures'
import { createAndOpenBook, createProjectFile } from '../support/api'

async function openProjectDrawer(page: Page) {
  await page.getByRole('button', { name: '文件', exact: true }).click()
  const drawer = page.getByRole('dialog', { name: '项目', exact: true })
  await expect(drawer).toBeVisible()
  const outlineTab = drawer.getByRole('button', { name: '作品目录', exact: true })
  if (await outlineTab.count()) await outlineTab.click()
  return drawer
}

async function chapterConfirmations(request: APIRequestContext, projectId: string) {
  const response = await request.get(`/api/projects/${encodeURIComponent(projectId)}/book/summary`)
  expect(response.ok()).toBe(true)
  const body = await response.json() as { summary: { chapters: Array<{ path: string; confirmed: boolean }> } }
  return Object.fromEntries(body.summary.chapters.map(chapter => [chapter.path, chapter.confirmed]))
}

test('mobile outline aligns chapter actions and supports volume and book confirmation', async ({ page, request }) => {
  test.setTimeout(90_000)
  const book = await createAndOpenBook(request, `Mobile Chapter Bulk ${test.info().project.name}`)
  const volumeOne = [
    'chapters/v00001-第一卷-风起/ch00001-第1章-甲.md',
    'chapters/v00001-第一卷-风起/ch00002-第2章-乙.md',
  ]
  const volumeTwo = [
    'chapters/v00002-第二卷-云涌/ch00001-第3章-丙.md',
    'chapters/v00002-第二卷-云涌/ch00002-第4章-丁.md',
  ]
  for (const path of [...volumeOne, ...volumeTwo]) {
    await createProjectFile(request, book.projectId, path, `# ${path}\n\n正文内容。\n`)
  }
  await page.setViewportSize({ width: 390, height: 844 })
  await page.goto('/')
  const drawer = await openProjectDrawer(page)

  const bookBulk = drawer.locator('[data-chapter-bulk-confirm="book"]')
  await expect(bookBulk).toBeVisible()
  const firstVolumeRow = drawer.getByRole('button', { name: /第一卷/ }).locator('xpath=ancestor::*[@data-outline-volume-key][1]')
  await expect(firstVolumeRow).toBeVisible()
  const firstVolumeButton = firstVolumeRow.getByRole('button', { name: /第一卷/ })
  if ((await firstVolumeButton.getAttribute('aria-expanded')) === 'false') await firstVolumeButton.click()
  const chapterRow = drawer.locator(`[data-chapter-path="${volumeOne[0]}"]`)
  await expect(chapterRow).toBeVisible()

  const confirmButton = chapterRow.getByRole('button', { name: '确认成章', exact: true })
  const moreButton = chapterRow.locator('xpath=..').getByRole('button', { name: '更多操作', exact: true })
  const [confirmBox, moreBox] = await Promise.all([confirmButton.boundingBox(), moreButton.boundingBox()])
  expect(confirmBox).not.toBeNull()
  expect(moreBox).not.toBeNull()
  expect(Math.abs(confirmBox!.y - moreBox!.y)).toBeLessThanOrEqual(1)
  expect(confirmBox!.x + confirmBox!.width).toBeLessThanOrEqual(moreBox!.x - 2)

  const volumeBulk = firstVolumeRow.locator('[data-chapter-bulk-confirm="volume"]')
  await volumeBulk.click()
  await expect(volumeBulk).toHaveAttribute('aria-label', '本卷全部标回初稿')
  await expect.poll(() => chapterConfirmations(request, book.projectId)).toEqual({
    [volumeOne[0]]: true, [volumeOne[1]]: true, [volumeTwo[0]]: false, [volumeTwo[1]]: false,
  })
  await expect(chapterRow).toContainText('已完成')

  await bookBulk.click()
  await expect(bookBulk).toHaveAttribute('aria-label', '全书标回初稿')
  await expect.poll(() => chapterConfirmations(request, book.projectId)).toEqual({
    [volumeOne[0]]: true, [volumeOne[1]]: true, [volumeTwo[0]]: true, [volumeTwo[1]]: true,
  })
  await bookBulk.click()
  await expect(bookBulk).toHaveAttribute('aria-label', '确认全书章节')
  await expect.poll(() => chapterConfirmations(request, book.projectId)).toEqual({
    [volumeOne[0]]: false, [volumeOne[1]]: false, [volumeTwo[0]]: false, [volumeTwo[1]]: false,
  })
  await expect(chapterRow).toContainText('初稿')
})
