import { readFile } from 'node:fs/promises'
import type { Download, Page } from '@playwright/test'
import { expect, test } from '../support/fixtures'
import { createAndOpenBook, createProjectFile, readProjectFile } from '../support/api'

async function readDownload(download: Download): Promise<{ filename: string; text: string }> {
  const filePath = await download.path()
  if (!filePath) throw new Error('Playwright download path was unavailable')
  return {
    filename: download.suggestedFilename(),
    text: await readFile(filePath, 'utf8'),
  }
}

async function triggerExportAndRead(page: Page, buttonName: string) {
  const dialog = page.getByRole('dialog')
  const [download] = await Promise.all([
    page.waitForEvent('download'),
    dialog.getByRole('button', { name: buttonName, exact: true }).click(),
  ])
  await expect(dialog).not.toBeVisible()
  return readDownload(download)
}

test('exports full book, volume, intermediate group, chapter directory, section leaf, and volume range from bookshelf', async ({ page, request }, testInfo) => {
  const book = await createAndOpenBook(request, 'Export Scope Book')
  const files: Record<string, string> = {
    'chapters/v00001-第一卷-风起/ch00001-第一章-开局.md': '# 第一章 开局\n\n卷一第一章正文。',
    'chapters/v00001-第一卷-风起/ch00002-第二章-追光.md': '# 第二章 追光\n\n卷一第二章正文。',
    'chapters/v00001-第一卷-风起/ch00003-第三章-破晓.md': '# 第三章 破晓\n\n卷一第三章正文。',
    'chapters/v00001-第一卷-风起/ch00004-第四章-空章.md': '',
    'chapters/v00002-第二卷-云涌/g01-上篇-初入/ch00001-第一章-远行.md': '# 第一章 远行\n\n上篇第一章正文。',
    'chapters/v00002-第二卷-云涌/g01-上篇-初入/ch00002-第二章-旧友.md': '# 第二章 旧友\n\n上篇第二章正文。',
    'chapters/v00002-第二卷-云涌/g02-下篇-归途/ch00003-第三章-重逢.md': '# 第三章 重逢\n\n下篇第三章正文。',
    'chapters/v00003-第三卷-星海/ch00001-第一章-启航/s00001-第一节-清晨.md': '# 第一节 清晨\n\n星海第一节正文。',
    'chapters/v00003-第三卷-星海/ch00001-第一章-启航/s00002-第二节-夜色.md': '# 第二节 夜色\n\n星海第二节正文。',
  }
  for (const [path, content] of Object.entries(files)) {
    await createProjectFile(request, book.projectId, path, content)
  }

  await page.setViewportSize({ width: 1280, height: 850 })
  await page.goto('/')
  await page.getByLabel('工作台侧边栏').getByRole('button', { name: '书籍管理', exact: true }).click()

  const openBookshelfExport = async () => {
    await page.getByRole('button', { name: '导出 TXT', exact: true }).first().click()
    const dialog = page.getByRole('dialog', { name: '导出 TXT', exact: true })
    await expect(dialog).toBeVisible()
    return dialog
  }

  // 1. Full book export (default).
  let dialog = await openBookshelfExport()
  await expect(dialog.getByText(/已跳过 1 项空白/)).toBeVisible()
  const full = await triggerExportAndRead(page, '导出 TXT')
  expect(full.filename).toBe(`${book.title}.txt`)
  expect(full.text).toContain('卷一第一章正文。')
  expect(full.text).toContain('上篇第二章正文。')
  expect(full.text).toContain('星海第二节正文。')
  expect(full.text).not.toContain('第四章 空章')

  // 2. Single volume export + full-row parent expand/collapse.
  dialog = await openBookshelfExport()
  await dialog.getByRole('radio', { name: '按目录', exact: true }).click()
  const vol2Toggle = dialog.getByRole('button', { name: /第二卷 云涌/ })
  await expect(vol2Toggle).toHaveAttribute('aria-expanded', 'true')
  await vol2Toggle.click()
  await expect(vol2Toggle).toHaveAttribute('aria-expanded', 'false')
  await vol2Toggle.click()
  await expect(vol2Toggle).toHaveAttribute('aria-expanded', 'true')
  await dialog.getByRole('radio', { name: '第一卷 风起', exact: true }).click()
  await page.screenshot({ path: testInfo.outputPath('export-outline-dark-desktop.png'), animations: 'disabled' })
  const vol1 = await triggerExportAndRead(page, '导出 TXT')
  expect(vol1.filename).toContain('第一卷 风起.txt')
  expect(vol1.text).toContain('卷一第一章正文。')
  expect(vol1.text).toContain('卷一第三章正文。')
  expect(vol1.text).not.toContain('上篇第一章正文。')

  // 3. Intermediate group node export.
  dialog = await openBookshelfExport()
  await dialog.getByRole('radio', { name: '按目录', exact: true }).click()
  await dialog.getByRole('radio', { name: 'g01 上篇 初入', exact: true }).click()
  const group = await triggerExportAndRead(page, '导出 TXT')
  expect(group.filename).toContain('g01 上篇 初入.txt')
  expect(group.text).toContain('上篇第一章正文。')
  expect(group.text).toContain('上篇第二章正文。')
  expect(group.text).not.toContain('下篇第三章正文。')

  // 4. Three-level chapter directory export (merges child sections).
  dialog = await openBookshelfExport()
  await dialog.getByRole('radio', { name: '按目录', exact: true }).click()
  await dialog.getByRole('radio', { name: '第一章 启航', exact: true }).click()
  const chapterDir = await triggerExportAndRead(page, '导出 TXT')
  expect(chapterDir.text.indexOf('星海第一节正文。')).toBeGreaterThan(-1)
  expect(chapterDir.text.indexOf('星海第一节正文。')).toBeLessThan(chapterDir.text.indexOf('星海第二节正文。'))
  expect(chapterDir.text).not.toContain('下篇第三章正文。')

  // 5. Single section leaf export.
  dialog = await openBookshelfExport()
  await dialog.getByRole('radio', { name: '按目录', exact: true }).click()
  await dialog.getByRole('radio', { name: '第二节 夜色', exact: true }).click()
  const section = await triggerExportAndRead(page, '导出 TXT')
  expect(section.filename).toContain('第二节 夜色.txt')
  expect(section.text).toContain('星海第二节正文。')
  expect(section.text).not.toContain('星海第一节正文。')

  // 6. Chapter range inside volume 1.
  dialog = await openBookshelfExport()
  await dialog.getByRole('radio', { name: '起止范围', exact: true }).click()
  await dialog.getByLabel('所在目录', { exact: true }).click()
  await page.getByRole('option', { name: '第一卷 风起', exact: true }).click()
  await dialog.getByLabel('起始', { exact: true }).click()
  await page.getByRole('option', { name: '第二章 追光', exact: true }).click()
  await dialog.getByLabel('结束', { exact: true }).click()
  await page.getByRole('option', { name: '第三章 破晓', exact: true }).click()
  await page.screenshot({ path: testInfo.outputPath('export-range-dark-desktop.png'), animations: 'disabled' })
  const range = await triggerExportAndRead(page, '导出 TXT')
  expect(range.filename).toContain('第二章 追光-第三章 破晓.txt')
  expect(range.text).not.toContain('卷一第一章正文。')
  expect(range.text).toContain('卷一第二章正文。')
  expect(range.text).toContain('卷一第三章正文。')
})

test('exports directly from writing outline after flushing an unsaved editor draft', async ({ page, request }) => {
  const settings = await request.patch('/api/settings', { data: { layer: 'user', changes: { auto_save_enabled: false } } })
  expect(settings.ok()).toBe(true)

  const book = await createAndOpenBook(request, 'Outline Export Book')
  const ch1Path = 'chapters/v00001-第一卷/ch00001-第一章-启程.md'
  await createProjectFile(request, book.projectId, ch1Path, '旧版正文。')
  await createProjectFile(request, book.projectId, 'chapters/v00001-第一卷/ch00002-第二章-同行.md', '第二章正文。')

  await page.setViewportSize({ width: 1280, height: 850 })
  await page.goto('/')
  await page.getByLabel('工作台侧边栏').getByRole('button', { name: '写作', exact: true }).click()

  const chapterRow = page.getByRole('button', { name: /^第一章 启程/ })
  await chapterRow.click()
  const editor = page.locator('.editor-content .ProseMirror').filter({ visible: true })
  await expect(editor).toBeVisible()
  await editor.fill('尚未手动保存的导出正文。')
  expect((await readProjectFile(request, book.projectId, ch1Path)).content).toBe('旧版正文。')

  // Row context menu opens dialog pre-selected on that chapter and flushes draft.
  await chapterRow.click({ button: 'right' })
  await page.getByRole('menuitem', { name: '导出 TXT', exact: true }).click()
  const dialog = page.getByRole('dialog', { name: '导出 TXT', exact: true })
  await expect(dialog.getByRole('radio', { name: '第一章 启程', exact: true })).toBeChecked()
  const exported = await triggerExportAndRead(page, '导出 TXT')
  expect(exported.text).toContain('尚未手动保存的导出正文。')
  expect(exported.text).not.toContain('第二章正文。')

  // Manuscript header menu opens dialog defaulting to full book.
  await page.getByRole('button', { name: '正文目录操作', exact: true }).click()
  await page.getByRole('menuitem', { name: '导出 TXT', exact: true }).click()
  await expect(dialog.getByRole('radio', { name: '整本', exact: true })).toBeChecked()
  await dialog.getByRole('button', { name: '取消', exact: true }).click()
  await expect(dialog).not.toBeVisible()
})

test('renders empty state and long titles cleanly in English light theme on a 320px viewport', async ({ page, request }, testInfo) => {
  const settings = await request.patch('/api/settings', { data: { layer: 'user', changes: { language: 'en-US', theme: 'light' } } })
  expect(settings.ok()).toBe(true)

  await createAndOpenBook(request, 'Empty Export Book')
  await page.setViewportSize({ width: 1280, height: 850 })
  await page.goto('/')
  await page.getByLabel('Workbench sidebar').getByRole('button', { name: 'Books', exact: true }).click()
  await page.getByRole('button', { name: 'Export TXT', exact: true }).first().click()
  const dialog = page.getByRole('dialog', { name: 'Export TXT', exact: true })
  await expect(dialog.getByText('There are no non-empty chapters to export.')).toBeVisible()
  await expect(dialog.getByRole('button', { name: 'Export TXT', exact: true })).toBeDisabled()
  await page.setViewportSize({ width: 320, height: 760 })
  expect(await dialog.evaluate((el) => el.scrollWidth <= el.clientWidth + 1)).toBe(true)
  await page.screenshot({ path: testInfo.outputPath('export-empty-light-320.png'), animations: 'disabled' })
  await dialog.getByRole('button', { name: 'Cancel', exact: true }).click()

  const longBook = await createAndOpenBook(request, 'Chronicles of the Endless Horizon Across Forgotten Galaxies')
  await createProjectFile(
    request,
    longBook.projectId,
    'chapters/v00001-Volume-1-An-Extraordinarily-Long-Volume-Name-For-Overflow-Check/ch00001-Chapter-1-Walking-Into-The-Storm-Without-A-Lantern.md',
    'Long prose paragraph.',
  )
  await createProjectFile(
    request,
    longBook.projectId,
    'chapters/v00001-Volume-1-An-Extraordinarily-Long-Volume-Name-For-Overflow-Check/ch00002-Chapter-2-Returning-Before-Daybreak-With-Quiet-Resolve.md',
    'Second prose paragraph.',
  )
  await page.setViewportSize({ width: 1280, height: 850 })
  await page.reload()
  await page.getByLabel('Workbench sidebar').getByRole('button', { name: 'Books', exact: true }).click()
  await page.getByRole('button', { name: 'Export TXT', exact: true }).first().click()
  await expect(dialog).toBeVisible()
  await page.setViewportSize({ width: 320, height: 760 })
  await dialog.getByRole('radio', { name: 'By outline', exact: true }).click()
  expect(await dialog.evaluate((el) => el.scrollWidth <= el.clientWidth + 1)).toBe(true)
  await page.screenshot({ path: testInfo.outputPath('export-outline-light-320.png'), animations: 'disabled' })

  await dialog.getByRole('radio', { name: 'Range', exact: true }).click()
  expect(await dialog.evaluate((el) => el.scrollWidth <= el.clientWidth + 1)).toBe(true)
  await page.screenshot({ path: testInfo.outputPath('export-range-light-320.png'), animations: 'disabled' })
})
