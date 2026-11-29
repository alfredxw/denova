import { expect, test } from '../support/fixtures'
import { createAndOpenBook, createProjectFile, createStartedStory, readProjectFile } from '../support/api'

const MOD_K = process.platform === 'darwin' ? 'Meta+k' : 'Control+k'

test('navigates across Writing, Lore, Game, hidden routes, and source editors via unified Command Palette', async ({ page, request }, testInfo) => {
  test.setTimeout(90_000)

  const book = await createAndOpenBook(request, 'Command palette book')
  const chapterPath = 'chapters/ch00001-港口风云.md'
  const sourcePath = 'notes/timeline.json'
  await createProjectFile(request, book.projectId, chapterPath, '# 港口风云\n\n温照野站在栈桥尽头。\n')
  await createProjectFile(request, book.projectId, sourcePath, '{\n  "era": "潮汐纪元"\n}\n')

  const createLoreRes = await request.post(`/api/projects/${encodeURIComponent(book.projectId)}/book/lore/items`, {
    data: {
      id: 'wen-zhaoye',
      name: '温照野',
      type: 'character',
      enabled: true,
      importance: 'major',
      brief_description: '港城巡夜司执事，擅长潮汐剑术。',
      keywords: ['星海剑客'],
      content: '常驻港城旧码头。',
    },
  })
  expect(createLoreRes.ok(), await createLoreRes.text()).toBe(true)

  const story = await createStartedStory(request, '钟楼夜话')

  // Hide Versions in sidebar customization before load so we can verify hidden destinations remain reachable.
  await page.addInitScript(() => {
    window.localStorage.setItem('nova.activity.hidden.workspace.v1', JSON.stringify(['versions']))
  })

  await page.goto('/')
  const sidebar = page.getByLabel('工作台侧边栏')
  await expect(sidebar).toBeVisible()
  await expect(sidebar.getByRole('button', { name: '版本管理', exact: true })).toHaveCount(0)

  // 1. Desktop visible trigger opens the command palette and closes cleanly.
  const desktopTrigger = page.getByTestId('workbench-command-trigger')
  await expect(desktopTrigger).toBeVisible()
  await desktopTrigger.click()
  const paletteDialog = page.getByRole('dialog', { name: '命令与快速跳转' })
  await expect(paletteDialog).toBeVisible()
  await page.keyboard.press('Escape')
  await expect(paletteDialog).toBeHidden()

  // 2. Cmd/Ctrl+K works while focused inside the Writing TipTap editor and restores focus on Esc.
  await sidebar.getByRole('button', { name: '写作', exact: true }).click()
  await page.getByText('港口风云', { exact: false }).first().click()
  const editor = page.locator('.ProseMirror:visible').first()
  await expect(editor).toContainText('温照野站在栈桥尽头')
  await editor.click()
  await page.keyboard.press(MOD_K)
  await expect(paletteDialog).toBeVisible()

  // IME composition guard: Enter while composing must not execute or close the palette.
  const paletteInput = paletteDialog.getByRole('combobox')
  await paletteInput.dispatchEvent('compositionstart')
  await paletteInput.dispatchEvent('keydown', { key: 'Enter', isComposing: true, keyCode: 229 })
  await expect(paletteDialog).toBeVisible()
  await paletteInput.dispatchEvent('compositionend')

  await page.keyboard.press('Escape')
  await expect(paletteDialog).toBeHidden()
  await expect.poll(() => page.evaluate(() => Boolean(document.activeElement?.closest('.ProseMirror')))).toBe(true)

  // 3. Unsaved Writing edits flush automatically when jumping to a Lore entry matched by alias keyword.
  await page.keyboard.type('潮声渐起。')
  await expect(editor).toContainText('潮声渐起。')
  await page.keyboard.press(MOD_K)
  await expect(paletteDialog).toBeVisible()
  await paletteInput.fill('@星海剑客')
  const paletteList = paletteDialog.getByTestId('command-palette-list')
  await expect(paletteList.getByText('温照野', { exact: true })).toBeVisible()
  await page.keyboard.press('Enter')
  await expect(paletteDialog).toBeHidden()

  // Verify navigation landed in Lore on 温照野 AND Writing draft was saved to disk.
  await expect(sidebar.getByRole('button', { name: '资料库', exact: true })).toHaveAttribute('aria-current', 'page')
  await expect(page.getByText('常驻港城旧码头。', { exact: false }).first()).toBeVisible()
  const savedChapter = await readProjectFile(request, book.projectId, chapterPath)
  expect(savedChapter.content).toContain('潮声渐起。')

  // 4. MRU instant flip: empty Cmd/Ctrl+K puts the previous chapter first so Enter jumps right back.
  await page.keyboard.press(MOD_K)
  await expect(paletteDialog).toBeVisible()
  const recentGroup = paletteDialog.locator('[data-command-group="recent"]')
  await expect(recentGroup).toBeVisible()
  await expect(recentGroup.locator('[cmdk-item]').first()).toContainText('港口风云')
  await page.screenshot({ path: testInfo.outputPath('command-palette-dark-desktop.png') })
  await page.keyboard.press('Enter')
  await expect(paletteDialog).toBeHidden()
  await expect(sidebar.getByRole('button', { name: '写作', exact: true })).toHaveAttribute('aria-current', 'page')
  await expect(editor).toContainText('潮声渐起。')

  // 5. Monaco source editor does not swallow Cmd/Ctrl+K as a chord prefix.
  await page.locator('[data-slot="writing-sidebar-view-switcher"]').getByRole('button', { name: '项目文件', exact: true }).click()
  const tree = page.locator('.nova-file-tree').filter({ visible: true })
  const notesDir = tree.locator('[data-item-path="notes/"][data-type="item"]')
  await expect(notesDir).toBeVisible()
  await notesDir.click()
  const timelineFile = tree.locator('[data-item-path="notes/timeline.json"][data-type="item"]')
  await expect(timelineFile).toBeVisible()
  await timelineFile.click()
  const monacoArea = page.locator('.monaco-editor:visible').first()
  await expect(monacoArea).toBeVisible()
  await monacoArea.click()
  await page.keyboard.press(MOD_K)
  await expect(paletteDialog).toBeVisible()
  await page.keyboard.press('Escape')
  await expect(paletteDialog).toBeHidden()

  // 6. Cold-start jump directly to a Game story without ever visiting Game first, plus Game-only context commands.
  await page.keyboard.press(MOD_K)
  await expect(paletteDialog).toBeVisible()
  await paletteInput.fill('钟楼夜话')
  await expect(paletteList.getByText('钟楼夜话', { exact: true })).toBeVisible()
  await page.keyboard.press('Enter')
  await expect(paletteDialog).toBeHidden()
  await expect(sidebar.getByRole('button', { name: '游戏', exact: true })).toHaveAttribute('aria-current', 'page')
  await expect(page.getByTestId('interactive-shell')).toBeVisible()
  expect(story.id).toBeTruthy()

  // Inside Game, focus the story composer and press Cmd/Ctrl+K; verify Game actions appear and Writing actions do not.
  const gameComposer = page.getByTestId('interactive-shell').getByRole('textbox').first()
  await expect(gameComposer).toBeVisible()
  await gameComposer.click()
  await page.keyboard.press(MOD_K)
  await expect(paletteDialog).toBeVisible()
  await paletteInput.fill('>')
  await expect(paletteList.getByText('新建游戏故事', { exact: true })).toBeVisible()
  await expect(paletteList.getByText('打开分支图谱', { exact: true })).toBeVisible()
  await expect(paletteList.getByText('保存当前文档', { exact: true })).toHaveCount(0)
  await expect(paletteList.getByText('AI 续写当前作品', { exact: true })).toHaveCount(0)

  // Open Branch Timeline directly from command palette.
  await paletteInput.fill('>分支图谱')
  await page.keyboard.press('Enter')
  await expect(paletteDialog).toBeHidden()
  await expect(page.getByTestId('branch-graph-canvas')).toBeVisible()

  // 7. Hidden sidebar destination (版本管理) remains discoverable and reachable via Cmd/Ctrl+K.
  await page.keyboard.press(MOD_K)
  await expect(paletteDialog).toBeVisible()
  await paletteInput.fill('/版本管理')
  const versionsRow = paletteList.locator('[cmdk-item]', { hasText: '版本管理' }).first()
  await expect(versionsRow).toContainText('已隐藏')
  await versionsRow.click()
  await expect(paletteDialog).toBeHidden()
  await expect(page.getByText('版本管理', { exact: false }).first()).toBeVisible()

  // 8. Unmatched prose fallback hands off the query into Writing global SearchPanel.
  await page.keyboard.press(MOD_K)
  await expect(paletteDialog).toBeVisible()
  await paletteInput.fill('栈桥尽头')
  const fallbackItem = paletteList.getByText('在作品全文中搜索「栈桥尽头」', { exact: true })
  await expect(fallbackItem).toBeVisible()
  await fallbackItem.click()
  await expect(paletteDialog).toBeHidden()
  await expect(sidebar.getByRole('button', { name: '写作', exact: true })).toHaveAttribute('aria-current', 'page')
  await expect(page.getByPlaceholder('搜索当前书籍...')).toHaveValue('栈桥尽头')
  await expect(page.getByText('温照野站在栈桥尽头', { exact: false }).first()).toBeVisible()
})

test('renders cleanly in light theme, collapsed rail, and narrow mobile viewport', async ({ page, request }, testInfo) => {
  test.setTimeout(60_000)
  const book = await createAndOpenBook(request, 'Command palette light mobile')
  await createProjectFile(request, book.projectId, 'chapters/ch00001-长标题章节测试用于验证窄屏截断不会溢出布局.md', '# 长标题章节\n\n正文内容。\n')
  const settingsRes = await request.patch('/api/settings', {
    data: { layer: 'user', changes: { language: 'en-US', theme: 'light' } },
  })
  expect(settingsRes.ok(), await settingsRes.text()).toBe(true)

  await page.goto('/')
  const sidebar = page.getByLabel('Workbench sidebar')
  await expect(sidebar).toBeVisible()

  // Collapse the activity rail and verify the icon-only quick jump trigger remains usable.
  await page.locator('[data-activity-bar-toggle="true"]').click()
  const trigger = page.getByTestId('workbench-command-trigger')
  await expect(trigger).toBeVisible()
  await trigger.click()
  const paletteDialog = page.getByRole('dialog', { name: 'Command & Quick Switcher' })
  await expect(paletteDialog).toBeVisible()
  await page.screenshot({ path: testInfo.outputPath('command-palette-light-collapsed.png') })
  await page.keyboard.press('Escape')
  await expect(paletteDialog).toBeHidden()

  // Switch to narrow mobile viewport (390px) and ensure dialog stays within viewport bounds.
  await page.setViewportSize({ width: 390, height: 844 })
  await page.getByRole('button', { name: 'Navigation', exact: true }).click()
  await page.getByRole('button', { name: 'Quick Jump', exact: true }).click()
  await expect(paletteDialog).toBeVisible()
  const bounds = await paletteDialog.boundingBox()
  expect(bounds).not.toBeNull()
  expect(bounds!.x).toBeGreaterThanOrEqual(0)
  expect(bounds!.x + bounds!.width).toBeLessThanOrEqual(390)
  expect(bounds!.y).toBeGreaterThanOrEqual(0)
  expect(bounds!.y + bounds!.height).toBeLessThanOrEqual(844)
  await page.screenshot({ path: testInfo.outputPath('command-palette-light-mobile.png') })
})
