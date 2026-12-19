import { expect, test, type Page } from '../support/fixtures'
import { createAndOpenBook, createProjectFile } from '../support/api'

async function openChapter(page: Page, chapterName: RegExp) {
  await page.getByRole('button', { name: '文件', exact: true }).click()
  const drawer = page.getByRole('dialog', { name: '项目', exact: true })
  await expect(drawer).toBeVisible()
  const chapter = drawer.getByRole('button', { name: chapterName }).first()
  if (!(await chapter.isVisible())) {
    const volume = drawer.getByRole('button', { name: /第.*卷/ }).first()
    if (await volume.isVisible()) await volume.click()
  }
  await chapter.click()
  await expect(drawer).toBeHidden()
}

function longChapter(paragraphs: number) {
  return Array.from({ length: paragraphs }, (_, index) => `第 ${index + 1} 段：这是一段用于验证滚动位置与章节切换的正文。`).join('\n\n')
}

async function swipeUpAtChapterEnd(page: Page, distance = 80) {
  await dispatchTouchSwipe(page, distance, 'up')
}

async function swipeDownAtChapterStart(page: Page, distance = 80) {
  await dispatchTouchSwipe(page, distance, 'down')
}

async function dispatchTouchSwipe(page: Page, distance: number, direction: 'up' | 'down') {
  await page.locator('[data-editor-scroll="true"]:visible').evaluate((element, payload) => {
    const rect = element.getBoundingClientRect()
    const x = rect.left + Math.min(rect.width / 2, 120)
    const startY = payload.direction === 'up' ? rect.bottom - 60 : rect.top + 60
    const endY = payload.direction === 'up' ? startY - payload.distance : startY + payload.distance
    const point = (y: number) => ({ identifier: 1, target: element, clientX: x, clientY: y, pageX: x, pageY: y })
    const list = (y: number) => {
      const points = [point(y)] as Array<ReturnType<typeof point>> & { item?: (index: number) => ReturnType<typeof point> }
      points.item = (index: number) => points[index]!
      return points
    }
    for (const [type, y] of [['touchstart', startY], ['touchmove', endY], ['touchend', endY]] as const) {
      const event = new Event(type, { bubbles: true, cancelable: true })
      const touches = type === 'touchend' ? [] : list(y)
      Object.assign(event, { touches, targetTouches: touches, changedTouches: list(y) })
      element.dispatchEvent(event)
    }
  }, { distance, direction })
}

async function scrollToEnd(page: Page) {
  await page.locator('[data-editor-scroll="true"]:visible').evaluate((element) => {
    element.scrollTop = element.scrollHeight
    element.dispatchEvent(new Event('scroll', { bubbles: true }))
  })
}

test('mobile reading opens chapters in both directions past the boundaries', async ({ page, request }) => {
  test.setTimeout(90_000)
  const book = await createAndOpenBook(request, `Mobile Continuous Reading ${test.info().project.name}`)
  const first = `第一章开头标记\n\n${longChapter(45)}`
  const second = `第二章开头标记\n\n${longChapter(45)}`
  const third = `第三章开头标记\n\n${longChapter(8)}`
  await createProjectFile(request, book.projectId, 'chapters/ch00001-第一章.md', first)
  await createProjectFile(request, book.projectId, 'chapters/ch00002-第二章.md', second)
  await createProjectFile(request, book.projectId, 'chapters/ch00003-第三章.md', third)

  await page.setViewportSize({ width: 390, height: 844 })
  await page.goto('/')
  await openChapter(page, /第一章/)
  await expect(page.locator('.tiptap:visible')).toContainText('第一章开头标记')
  await page.locator('[data-editor-scroll="true"]:visible').waitFor({ state: 'visible' })

  await scrollToEnd(page)
  const hint = page.locator('[data-testid="next-chapter-hint"]:visible')
  await expect(hint).toBeVisible()
  await expect(hint).toContainText('继续下滑打开下一章')
  await expect(hint).toContainText('第二章')

  await swipeUpAtChapterEnd(page, 80)
  await expect(page.getByRole('tab', { name: /第二章/, exact: false })).toHaveAttribute('aria-selected', 'true')
  await expect(page.locator('.tiptap:visible')).toContainText('第二章开头标记')
  await expect(page.locator('[data-editor-scroll="true"]:visible')).toHaveJSProperty('scrollTop', 0)
  const firstParagraphTop = await page.locator('.tiptap:visible').evaluate((editor) => editor.getBoundingClientRect().top)
  const scrollTop = await page.locator('[data-editor-scroll="true"]:visible').evaluate((element) => element.getBoundingClientRect().top)
  expect(firstParagraphTop).toBeGreaterThanOrEqual(scrollTop - 1)
  expect(firstParagraphTop - scrollTop).toBeLessThan(320)

  // The new chapter advertises chapter 3, and the manual button remains a fallback.
  await scrollToEnd(page)
  const nextHint = page.locator('[data-testid="next-chapter-hint"]:visible')
  await expect(nextHint).toContainText('第三章')
  await nextHint.getByRole('button', { name: '打开下一章', exact: true }).click()
  await expect(page.getByRole('tab', { name: /第三章/, exact: false })).toHaveAttribute('aria-selected', 'true')
  await expect(page.locator('.tiptap:visible')).toContainText('第三章开头标记')
  await expect(page.locator('[data-testid="next-chapter-hint"]:visible')).toHaveCount(0)

  // At the top of chapter 3, the previous-chapter hint appears and pulling down opens chapter 2 at its bottom.
  await page.locator('[data-editor-scroll="true"]:visible').evaluate((element) => {
    element.scrollTop = 0
    element.dispatchEvent(new Event('scroll', { bubbles: true }))
  })
  const previousHint = page.locator('[data-testid="previous-chapter-hint"]:visible')
  await expect(previousHint).toBeVisible()
  await expect(previousHint).toContainText('继续上滑打开上一章')
  await expect(previousHint).toContainText('第二章')
  await swipeDownAtChapterStart(page, 80)
  await expect(page.getByRole('tab', { name: /第二章/, exact: false })).toHaveAttribute('aria-selected', 'true')
  await expect(page.locator('.tiptap:visible')).toContainText('第二章开头标记')
  await expect.poll(async () => page.locator('[data-editor-scroll="true"]:visible').evaluate((element) => (
    element.scrollHeight > element.clientHeight
    && element.scrollHeight - element.scrollTop - element.clientHeight <= 8
  ))).toBe(true)
  await page.locator('[data-editor-scroll="true"]:visible').evaluate((element) => {
    element.scrollTop = 0
    element.dispatchEvent(new Event('scroll', { bubbles: true }))
  })
  const firstChapterHint = page.locator('[data-testid="previous-chapter-hint"]:visible')
  await expect(firstChapterHint).toContainText('第一章')
  await firstChapterHint.getByRole('button', { name: '打开上一章', exact: true }).click()
  await expect(page.getByRole('tab', { name: /第一章/, exact: false })).toHaveAttribute('aria-selected', 'true')
  await expect(page.locator('.tiptap:visible')).toContainText('第一章开头标记')
  await expect(page.locator('[data-testid="previous-chapter-hint"]:visible')).toHaveCount(0)
})
