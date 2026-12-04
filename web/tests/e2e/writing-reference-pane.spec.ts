import { expect, test } from '../support/fixtures'
import { createAndOpenBook, createProjectFile, readProjectFile, saveProjectFile } from '../support/api'

test('supports side-by-side reference pane, auto-yielding outline, Lore pinning, live sync, and safe swap', async ({ page, request }) => {
  test.setTimeout(180_000)

  const book = await createAndOpenBook(request, 'Split reference pane E2E')
  const outlinePath = 'setting/outline.md'
  const ch1Path = 'chapters/ch01-渡口密谈.md'
  const ch2Path = 'chapters/ch02-雨夜截杀.md'

  await createProjectFile(request, book.projectId, outlinePath, '# 长期大纲\n\n第一卷核心线索：半枚铜鱼符。\n')
  await createProjectFile(request, book.projectId, ch1Path, '# 渡口密谈\n\n掌柜推过半枚铜鱼符。\n')
  await createProjectFile(request, book.projectId, ch2Path, '# 雨夜截杀\n\n林清霜把油纸伞偏了半寸。\n')

  const loreEndpoint = `/api/projects/${encodeURIComponent(book.projectId)}/book/lore/items`
  const createLin = await request.post(loreEndpoint, {
    data: {
      id: 'lin-qingshuang',
      name: '林清霜',
      type: 'character',
      enabled: true,
      importance: 'major',
      brief_description: '江南药铺女东家。',
      content: '常暗中调查 [[玄渊司]] 的旧案。',
    },
  })
  expect(createLin.ok(), await createLin.text()).toBe(true)

  const createXuanyuan = await request.post(loreEndpoint, {
    data: {
      id: 'xuanyuan-si',
      name: '玄渊司',
      type: 'faction',
      enabled: true,
      importance: 'major',
      brief_description: '直属枢密院的暗察机构。',
      content: '外勤称青衣候，配备三棱破甲短弩。',
    },
  })
  expect(createXuanyuan.ok(), await createXuanyuan.text()).toBe(true)

  // Start at 1280x860 desktop width where Outline + Center + Agent makes center < 680px.
  await page.setViewportSize({ width: 1280, height: 860 })
  await page.goto('/')
  await page.getByLabel('工作台侧边栏').getByRole('button', { name: '写作', exact: true }).click()
  await page.getByRole('button', { name: /雨夜截杀/ }).click()

  const editor = page.locator('.ProseMirror:visible').first()
  await expect(editor).toContainText('林清霜把油纸伞偏了半寸')

  const outlineToggle = page.getByRole('button', { name: /隐藏目录|显示目录/ })
  await expect(outlineToggle).toHaveAttribute('aria-pressed', 'true')

  // 1. Toggle Reference Pane via top-right button => opens outline.md by default and auto-collapses outline on tight width.
  await page.getByTestId('toggle-reference-pane').click()
  const refPane = page.getByTestId('writing-reference-pane')
  await expect(refPane).toBeVisible()
  await expect(refPane).toContainText('第一卷核心线索：半枚铜鱼符')
  await expect(outlineToggle).toHaveAttribute('aria-pressed', 'false')

  // Verify no horizontal overflow and comfortable primary editor width.
  const layoutCheck = await page.evaluate(() => {
    const editorBox = document.querySelector('.ProseMirror')?.getBoundingClientRect()
    const refBox = document.querySelector('[data-testid="writing-reference-pane"]')?.getBoundingClientRect()
    return {
      overflow: document.documentElement.scrollWidth > window.innerWidth + 1,
      editorWidth: editorBox?.width ?? 0,
      refWidth: refBox?.width ?? 0,
    }
  })
  expect(layoutCheck.overflow).toBe(false)
  expect(layoutCheck.editorWidth).toBeGreaterThanOrEqual(260)
  expect(layoutCheck.refWidth).toBeGreaterThanOrEqual(240)

  // 2. Closing via shortcut restores the auto-collapsed outline sidebar cleanly.
  await page.keyboard.press('ControlOrMeta+Backslash')
  await expect(refPane).toBeHidden()
  await expect(outlineToggle).toHaveAttribute('aria-pressed', 'true')

  // 3. Pin a Lore entity from Prose Lore Lens -> navigate [[玄渊司]] -> Back returns to 林清霜.
  const mention = editor.locator('[data-lore-lens-id="lin-qingshuang"]').first()
  await mention.hover()
  const lensCard = page.getByTestId('lore-lens-card')
  await expect(lensCard).toBeVisible()
  await lensCard.getByRole('button', { name: '固定到对照屏', exact: true }).click()

  await expect(refPane).toBeVisible()
  await expect(refPane).toContainText('江南药铺女东家')
  await refPane.getByRole('button', { name: '玄渊司' }).first().click()
  await expect(refPane).toContainText('外勤称青衣候，配备三棱破甲短弩')
  await refPane.getByRole('button', { name: '后退', exact: true }).click()
  await expect(refPane).toContainText('江南药铺女东家')

  // 4. Switch reference pane via quick picker to outline.md (NOT open in tabs) and verify external update live refresh.
  await refPane.getByTestId('reference-pane-picker').click()
  await page.getByRole('option', { name: /长期大纲/ }).click()
  await expect(refPane).toContainText('第一卷核心线索：半枚铜鱼符')

  await saveProjectFile(request, book.projectId, outlinePath, '# 长期大纲\n\n第一卷核心线索：半枚铜鱼符（已更新）。\n')
  await expect(refPane).toContainText('半枚铜鱼符（已更新）', { timeout: 10_000 })

  // 5. Same-file mirror: select ch02 in reference pane, edit and save in primary editor -> reference mirrors saved text cleanly.
  await refPane.getByTestId('reference-pane-picker').click()
  await page.getByRole('option', { name: /雨夜截杀/ }).click()
  await expect(refPane).toContainText('同章只读镜像')
  await editor.click()
  await editor.press('ControlOrMeta+End')
  await editor.press('Enter')
  await editor.pressSequentially('第一支弩箭破开雨帘。')
  await page.getByRole('button', { name: '保存', exact: true }).click()
  await expect(refPane).toContainText('第一支弩箭破开雨帘')

  // 6. Swap with primary editor flushes unsaved edits first and exchanges the two files.
  await refPane.getByTestId('reference-pane-picker').click()
  await page.getByRole('option', { name: /长期大纲/ }).click()
  await expect(refPane).toContainText('半枚铜鱼符（已更新）')

  await editor.click()
  await editor.press('ControlOrMeta+End')
  await editor.press('Enter')
  await editor.pressSequentially('互换前未保存草稿。')

  await refPane.getByRole('button', { name: '互换主副屏编辑', exact: true }).click()
  await expect(page.locator('.ProseMirror:visible').first()).toContainText('半枚铜鱼符（已更新）')
  await expect(refPane).toContainText('互换前未保存草稿')
  const savedCh2 = await readProjectFile(request, book.projectId, ch2Path)
  expect(savedCh2.content).toContain('互换前未保存草稿')
})

test('opens reference pane from Alt+Click, Command Palette, and mobile Sheet drawer without overflow', async ({ page, request }) => {
  test.setTimeout(180_000)

  const book = await createAndOpenBook(request, 'Reference pane entries E2E')
  await createProjectFile(request, book.projectId, 'setting/outline.md', '# 全书大纲\n\n卷一：暗潮涌动。\n')
  await createProjectFile(request, book.projectId, 'chapters/ch01-开篇.md', '# 开篇\n\n长夜将尽。\n')
  await createProjectFile(request, book.projectId, 'chapters/ch02-续章.md', '# 续章\n\n黎明破晓。\n')

  await page.setViewportSize({ width: 1440, height: 900 })
  await page.goto('/')
  await page.getByLabel('工作台侧边栏').getByRole('button', { name: '写作', exact: true }).click()
  await page.getByRole('button', { name: /续章/ }).click()
  await expect(page.locator('.ProseMirror:visible').first()).toContainText('黎明破晓')

  // Alt+Click chapter 1 in Outline opens it directly in the Reference Pane without replacing chapter 2.
  await page.getByRole('button', { name: /开篇/ }).click({ modifiers: ['Alt'] })
  const refPane = page.getByTestId('writing-reference-pane')
  await expect(refPane).toBeVisible()
  await expect(refPane).toContainText('长夜将尽')
  await expect(page.locator('.ProseMirror:visible').first()).toContainText('黎明破晓')

  // Command Palette opens outline in Reference Pane.
  await page.keyboard.press('ControlOrMeta+KeyK')
  const cmdInput = page.getByPlaceholder(/跳转章节|Jump to chapters/)
  await expect(cmdInput).toBeVisible()
  await cmdInput.fill('在对照屏打开长期大纲')
  await page.getByRole('option', { name: /在对照屏打开长期大纲/ }).first().click()
  await expect(refPane).toContainText('卷一：暗潮涌动')

  // Switch to light theme and confirm zero horizontal overflow on wide desktop.
  await page.evaluate(() => {
    document.documentElement.dataset.theme = 'light'
  })
  const desktopOverflow = await page.evaluate(() => document.documentElement.scrollWidth > window.innerWidth + 1)
  expect(desktopOverflow).toBe(false)

  // Narrow mobile viewport degrades reference pane cleanly into a Sheet drawer.
  await page.setViewportSize({ width: 390, height: 844 })
  await expect(page.getByRole('dialog')).toBeVisible()
  await expect(page.getByTestId('writing-reference-pane')).toContainText('卷一：暗潮涌动')
  const mobileOverflow = await page.evaluate(() => document.documentElement.scrollWidth > window.innerWidth + 1)
  expect(mobileOverflow).toBe(false)
})
