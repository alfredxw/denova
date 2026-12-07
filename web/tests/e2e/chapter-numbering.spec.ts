import { expect, test } from '../support/fixtures'
import { createAndOpenBook, createProjectFile, readProjectFile } from '../support/api'

test('inserts, deletes with auto-renumber, and manually renumbers chapters with backup restore', async ({ page, request }, testInfo) => {
  const disableAutoSave = await request.patch('/api/settings', {
    data: { layer: 'user', changes: { auto_save_enabled: false, theme: 'dark' } },
  })
  expect(disableAutoSave.ok()).toBe(true)

  const book = await createAndOpenBook(request, 'Chapter Numbering E2E')
  await createProjectFile(request, book.projectId, 'chapters/ch00001-序章-风暴.md', '# 序章 风暴\n\n序幕内容。\n')
  await createProjectFile(request, book.projectId, 'chapters/ch00002-第1章-启程.md', '# 第1章 启程\n\n第一章正文。\n')
  await createProjectFile(request, book.projectId, 'chapters/ch00003-第2章-相遇与非常非常长用来检查截断效果的副标题测试.md', '# 第2章 相遇\n\n第二章正文。\n')
  await createProjectFile(request, book.projectId, 'chapters/ch00004-第3章-决战.md', '# 第3章 决战\n\n第三章正文。\n')

  await page.setViewportSize({ width: 1280, height: 850 })
  await page.goto('/')
  const sidebar = page.getByLabel('工作台侧边栏')
  await sidebar.getByRole('button', { name: '写作', exact: true }).click()

  const outline = page.getByRole('navigation', { name: '作品大纲' })
  const ch2Row = outline.locator('[data-chapter-path="chapters/ch00003-第2章-相遇与非常非常长用来检查截断效果的副标题测试.md"]')
  await expect(ch2Row).toBeVisible()

  // Open chapter 2 in the primary editor and keep an unsaved edit before inserting above it.
  await ch2Row.getByRole('button').first().click()
  const editor = page.locator('.editor-content .ProseMirror').filter({ visible: true })
  await expect(editor).toContainText('第二章正文。')
  await editor.click()
  await page.keyboard.press('End')
  await page.keyboard.type('补充句子。')

  // Insert chapter before 第2章 via context menu (dark theme screenshot).
  await ch2Row.click({ button: 'right' })
  await page.getByRole('menuitem', { name: '在上方插入章节', exact: true }).click()
  const insertDialog = page.getByRole('dialog', { name: '在上方插入章节', exact: true })
  await expect(insertDialog.getByText('后续 2 章将自动顺延编号，并先保存版本备份。')).toBeVisible()
  await insertDialog.getByLabel('标题', { exact: true }).fill('夜雨过渡')
  await page.screenshot({ path: testInfo.outputPath('insert-chapter-dark.png') })
  await insertDialog.getByRole('button', { name: '插入', exact: true }).click()
  await expect(insertDialog).not.toBeVisible()

  // Verify reading order, prologue untouched, heading synced, and unsaved edit flushed.
  const summaryURL = `/api/projects/${book.projectId}/book/summary`
  await expect.poll(async () => {
    const summary = (await (await request.get(summaryURL)).json()).summary
    return summary.chapters.map((chapter: { display_title: string }) => chapter.display_title)
  }).toEqual([
    '序章 风暴',
    '第1章 启程',
    '第2章 夜雨过渡',
    '第3章 相遇与非常非常长用来检查截断效果的副标题测试',
    '第4章 决战',
  ])

  const shifted = await readProjectFile(request, book.projectId, 'chapters/ch00004-第3章-相遇与非常非常长用来检查截断效果的副标题测试.md')
  expect(shifted.content).toContain('# 第3章 相遇')
  expect(shifted.content).toContain('补充句子。')

  // Remapped tab for old 第2章 should now show 第3章 and updated heading when switched back.
  await page.getByRole('tab', { name: /第3章 相遇/ }).click()
  await expect(editor).toContainText('第3章 相遇')
  await expect(editor).toContainText('补充句子。')

  // Delete inserted 第2章 with auto-renumber checked (default).
  const insertedRow = outline.locator('[data-chapter-path="chapters/ch00003-第2章-夜雨过渡.md"]')
  await insertedRow.click({ button: 'right' })
  await page.getByRole('menuitem', { name: '删除', exact: true }).click()
  const deleteDialog = page.getByRole('alertdialog')
  const renumberCheckbox = deleteDialog.getByRole('checkbox', { name: '删除后自动重编号剩余章节' })
  await expect(renumberCheckbox).toBeChecked()
  await page.screenshot({ path: testInfo.outputPath('delete-renumber-dark.png') })
  await deleteDialog.getByRole('button', { name: '删除', exact: true }).click()
  await expect(deleteDialog).not.toBeVisible()

  await expect.poll(async () => {
    const summary = (await (await request.get(summaryURL)).json()).summary
    return summary.chapters.map((chapter: { path: string }) => chapter.path)
  }).toEqual([
    'chapters/ch00001-序章-风暴.md',
    'chapters/ch00002-第1章-启程.md',
    'chapters/ch00003-第2章-相遇与非常非常长用来检查截断效果的副标题测试.md',
    'chapters/ch00004-第3章-决战.md',
  ])

  // Delete 第1章 with auto-renumber UNCHECKED to create a gap, then use manual renumber dialog in light theme + narrow width.
  const ch1Row = outline.locator('[data-chapter-path="chapters/ch00002-第1章-启程.md"]')
  await ch1Row.click({ button: 'right' })
  await page.getByRole('menuitem', { name: '删除', exact: true }).click()
  const deleteDialog2 = page.getByRole('alertdialog')
  await deleteDialog2.getByRole('checkbox', { name: '删除后自动重编号剩余章节' }).click()
  await expect(deleteDialog2.getByRole('checkbox', { name: '删除后自动重编号剩余章节' })).not.toBeChecked()
  await deleteDialog2.getByRole('button', { name: '删除', exact: true }).click()
  await expect(deleteDialog2).not.toBeVisible()

  await expect.poll(async () => {
    const summary = (await (await request.get(summaryURL)).json()).summary
    return summary.chapters.map((chapter: { display_title: string }) => chapter.display_title)
  }).toEqual([
    '序章 风暴',
    '第2章 相遇与非常非常长用来检查截断效果的副标题测试',
    '第3章 决战',
  ])

  // Switch to light theme and inspect renumber dialog at wide and narrow viewports.
  const themeRes = await request.patch('/api/settings', { data: { layer: 'user', changes: { theme: 'light' } } })
  expect(themeRes.ok()).toBe(true)
  await page.reload()
  await page.getByRole('button', { name: '正文目录操作', exact: true }).click()
  await page.getByRole('menuitem', { name: '重新编号', exact: true }).click()
  const renumberDialog = page.getByRole('dialog', { name: '重新编号', exact: true })
  await expect(renumberDialog.getByText('将调整 2 项编号')).toBeVisible()
  await expect(renumberDialog.getByText('同步标题').first()).toBeVisible()
  await page.screenshot({ path: testInfo.outputPath('renumber-light-wide.png') })

  await page.setViewportSize({ width: 390, height: 844 })
  await page.screenshot({ path: testInfo.outputPath('renumber-light-narrow.png') })
  expect(await renumberDialog.evaluate((el) => el.scrollWidth <= el.clientWidth + 1)).toBe(true)

  await renumberDialog.getByRole('button', { name: '备份并应用', exact: true }).click()
  await expect(renumberDialog).not.toBeVisible()

  await expect.poll(async () => {
    const summary = (await (await request.get(summaryURL)).json()).summary
    return summary.chapters.map((chapter: { display_title: string }) => chapter.display_title)
  }).toEqual([
    '序章 风暴',
    '第1章 相遇与非常非常长用来检查截断效果的副标题测试',
    '第2章 决战',
  ])

  // Opening renumber again shows the empty already-sequential state.
  await page.setViewportSize({ width: 1280, height: 850 })
  await page.getByRole('button', { name: '正文目录操作', exact: true }).click()
  await page.getByRole('menuitem', { name: '重新编号', exact: true }).click()
  await expect(renumberDialog.getByText('当前编号已连续，无需调整。')).toBeVisible()
  await expect(renumberDialog.getByRole('button', { name: '备份并应用', exact: true })).toBeDisabled()
  await page.screenshot({ path: testInfo.outputPath('renumber-empty-light.png') })
  await renumberDialog.getByRole('button', { name: '取消', exact: true }).click()

  // Verify version backup exists and restores cleanly.
  const history = await (await request.get(`/api/projects/${book.projectId}/snapshots`)).json()
  const insertBackup = history.snapshots.find((version: { message: string }) => version.message === '插入章节并顺延编号前的备份')
  expect(insertBackup).toBeTruthy()
  const restored = await request.post(`/api/projects/${book.projectId}/snapshots/${insertBackup.id}/restore`, { data: {} })
  expect(restored.ok(), await restored.text()).toBe(true)
  await expect.poll(async () => {
    const summary = (await (await request.get(summaryURL)).json()).summary
    return summary.chapters.map((chapter: { display_title: string }) => chapter.display_title)
  }).toEqual([
    '序章 风暴',
    '第1章 启程',
    '第2章 相遇与非常非常长用来检查截断效果的副标题测试',
    '第3章 决战',
  ])
})

test('inserts after chapter and toggles continuous vs per-volume renumbering in volumes structure', async ({ page, request }, testInfo) => {
  const created = await request.post('/api/books/create', {
    data: { title: `Volumes Renumber E2E ${Date.now()}`, author: 'Denova E2E', structure: 'volumes' },
  })
  expect(created.ok(), await created.text()).toBe(true)
  const { project_id: projectId, workspace } = await created.json() as { project_id: string; workspace: string }
  expect((await request.post('/api/workspace/switch', { data: { path: workspace } })).ok()).toBe(true)

  await createProjectFile(request, projectId, 'chapters/v00001-第一卷-启程/ch00001-第一章-出发.md', '# 第一章 出发\n\n甲。\n')
  await createProjectFile(request, projectId, 'chapters/v00002-第二卷-归途/ch00002-第一章-重逢.md', '# 第一章 重逢\n\n乙。\n')

  await page.setViewportSize({ width: 1280, height: 850 })
  await page.goto('/')
  const sidebar = page.getByLabel('工作台侧边栏')
  await sidebar.getByRole('button', { name: '写作', exact: true }).click()

  const outline = page.getByRole('navigation', { name: '作品大纲' })
  const vol1Ch1 = outline.locator('[data-chapter-path="chapters/v00001-第一卷-启程/ch00001-第一章-出发.md"]')
  await expect(vol1Ch1).toBeVisible()

  // Insert after 第一章 in Volume 1; per-volume Chinese numeral style matches automatically.
  await vol1Ch1.click({ button: 'right' })
  await page.getByRole('menuitem', { name: '在下方插入章节', exact: true }).click()
  const dialog = page.getByRole('dialog', { name: '在下方插入章节', exact: true })
  await dialog.getByLabel('标题', { exact: true }).fill('同行')
  await dialog.getByRole('button', { name: '插入', exact: true }).click()
  await expect(dialog).not.toBeVisible()

  const summaryURL = `/api/projects/${projectId}/book/summary`
  await expect.poll(async () => {
    const summary = (await (await request.get(summaryURL)).json()).summary
    return summary.chapters.map((chapter: { display_title: string }) => chapter.display_title)
  }).toEqual(['第一章 出发', '第二章 同行', '第一章 重逢'])

  // Open manual renumber dialog and switch from per-volume to continuous numbering.
  await page.getByRole('button', { name: '正文目录操作', exact: true }).click()
  await page.getByRole('menuitem', { name: '重新编号', exact: true }).click()
  const renumberDialog = page.getByRole('dialog', { name: '重新编号', exact: true })
  await expect(renumberDialog.getByText('当前编号已连续，无需调整。')).toBeVisible()
  await renumberDialog.getByRole('radio', { name: '全书连续编号', exact: true }).click()
  await expect(renumberDialog.getByText('第三章 重逢')).toBeVisible()
  await page.screenshot({ path: testInfo.outputPath('volumes-renumber-mode.png') })
  await renumberDialog.getByRole('button', { name: '备份并应用', exact: true }).click()
  await expect(renumberDialog).not.toBeVisible()

  await expect.poll(async () => {
    const summary = (await (await request.get(summaryURL)).json()).summary
    return summary.chapters.map((chapter: { display_title: string }) => chapter.display_title)
  }).toEqual(['第一章 出发', '第二章 同行', '第三章 重逢'])

  const ch3 = await readProjectFile(request, projectId, 'chapters/v00002-第二卷-归途/ch00003-第三章-重逢.md')
  expect(ch3.content).toContain('# 第三章 重逢')
})
