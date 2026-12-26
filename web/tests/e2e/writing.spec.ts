import { expect, test } from '../support/fixtures'
import { createAndOpenBook, createProjectFile, getProjectLoreItems, readProjectFile, saveProjectFile } from '../support/api'

test('edits and persists a chapter through the Writing workbench', { tag: '@smoke' }, async ({ page, request }) => {
  const book = await createAndOpenBook(request, 'Writing E2E Book')
  const chapterPath = 'chapters/e2e-chapter.md'
  await createProjectFile(request, book.projectId, chapterPath, '# 起点\n\n最初的段落。')

  await page.goto('/')
  await page.getByLabel('工作台侧边栏').getByRole('button', { name: '写作', exact: true }).click()
  await page.getByRole('button', { name: /^e2e chapter\b/ }).click()

  const editor = page.locator('.editor-content .ProseMirror')
  await expect(editor).toBeVisible()
  await editor.click()
  await page.keyboard.press(process.platform === 'darwin' ? 'Meta+A' : 'Control+A')
  await page.keyboard.insertText('第一章\n\nPlaywright 已完成真实保存。')
  await page.keyboard.press(process.platform === 'darwin' ? 'Meta+S' : 'Control+S')

  await expect.poll(async () => (await readProjectFile(request, book.projectId, chapterPath)).content)
    .toContain('Playwright 已完成真实保存。')
})

test('keeps external conflict banner frozen across follow-up disk edits and loads the latest workspace revision', async ({ page, request }) => {
  const book = await createAndOpenBook(request, 'Writing Conflict E2E Book')
  const chapterPath = 'chapters/conflict-chapter.md'
  const base = '第一段原始内容。\n\n第二段保持不变。\n\n第三段原始结尾。'
  const r2 = '第一段 AI 改写内容。\n\n第二段保持不变。\n\n第三段原始结尾。'
  const r3 = '第一段 AI 改写内容。\n\n第二段保持不变。\n\n第三段 AI 追加结尾。'
  await createProjectFile(request, book.projectId, chapterPath, base)

  await page.goto('/')
  await page.getByLabel('工作台侧边栏').getByRole('button', { name: '写作', exact: true }).click()
  await page.getByRole('button', { name: /^conflict chapter\b/ }).click()

  const editor = page.locator('.editor-content .ProseMirror')
  await expect(editor).toContainText('第一段原始内容。')

  // Edit paragraph 1 locally, then apply an overlapping external edit before autosave fires.
  await editor.locator('p').first().click()
  await page.keyboard.insertText('用户本地修改-')
  await saveProjectFile(request, book.projectId, chapterPath, r2)

  const banner = page.locator('[data-editor-conflict-banner="true"]')
  await expect(banner).toBeVisible()
  await expect(banner).toContainText('检测到并发编辑')

  // Apply a second non-overlapping external edit (R3) while the conflict banner is still open.
  await saveProjectFile(request, book.projectId, chapterPath, r3)

  // Wait past the 1500ms autosave delay and also press Cmd/Ctrl+S: neither may dismiss the banner or overwrite R3.
  await page.waitForTimeout(2000)
  await page.keyboard.press(process.platform === 'darwin' ? 'Meta+S' : 'Control+S')
  await expect(banner).toBeVisible()
  const onDisk = await readProjectFile(request, book.projectId, chapterPath)
  expect(onDisk.content).toBe(r3)

  // Clicking "Load workspace version" must load the latest R3 content, not stale R2.
  await banner.getByRole('button', { name: '载入工作区版本' }).click()
  await expect(banner).toBeHidden()
  await expect(editor).toContainText('第一段 AI 改写内容。')
  await expect(editor).toContainText('第三段 AI 追加结尾。')
})

test('global search and replace updates chapters without corrupting managed Lore or Game JSON stores', async ({ page, request }) => {
  const book = await createAndOpenBook(request, 'Search Replace Isolation E2E Book')
  const chapterPath = 'chapters/replace-chapter.md'
  await createProjectFile(request, book.projectId, chapterPath, '# 第一章\n\n他说："items" 都在这里。')

  const loreRes = await request.post(`/api/projects/${encodeURIComponent(book.projectId)}/book/lore/items`, {
    data: { name: '林川', type: 'character', content: '随身携带 "items" 清单。' },
  })
  expect(loreRes.ok(), await loreRes.text()).toBe(true)

  await page.goto('/')
  await page.getByLabel('工作台侧边栏').getByRole('button', { name: '写作', exact: true }).click()
  await page.locator('[data-slot="writing-sidebar-view-switcher"]').getByRole('button', { name: '全局搜索', exact: true }).click()

  await expect(page.getByText('输入关键词搜索正文、大纲和文本文件')).toBeVisible()

  await page.getByPlaceholder('搜索当前书籍...').fill('"')
  await expect(page.getByText('chapters/replace-chapter.md')).toBeVisible()
  await expect(page.getByText('setting/lore/items.json')).toHaveCount(0)
  await expect(page.getByText('interactive/story/index.json')).toHaveCount(0)

  await page.getByRole('button', { name: '替换', exact: true }).click()
  await page.getByPlaceholder('替换为...').fill('“')
  await page.getByRole('button', { name: '全部替换', exact: true }).click()

  const dialog = page.getByRole('alertdialog')
  await expect(dialog).toBeVisible()
  await expect(dialog).toContainText('不含设定集与互动游戏托管数据')
  await dialog.getByRole('button', { name: '全部替换', exact: true }).click()

  await expect.poll(async () => (await readProjectFile(request, book.projectId, chapterPath)).content)
    .toContain('他说：“items“ 都在这里。')

  const loreItems = await getProjectLoreItems(request, book.projectId)
  expect(loreItems).toContainEqual(expect.objectContaining({ name: '林川', content: '随身携带 "items" 清单。' }))

  const storiesRes = await request.get('/api/interactive/stories')
  expect(storiesRes.ok(), await storiesRes.text()).toBe(true)
})
