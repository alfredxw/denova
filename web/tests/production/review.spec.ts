import { expect, test } from '../support/fixtures'
import { createAndOpenBook } from '../support/api'
import { openAgentChatWorkbench } from '../support/agent-chat'

test('restores a Book review tab from the production bundle without crashing', { tag: '@smoke' }, async ({ page, request }) => {
  const book = await createAndOpenBook(request, 'Production Review Book')
  const threadID = 'production-review'
  await page.route(`**/api/projects/${book.projectId}/snapshots/${threadID}/diff*`, route => route.fulfill({
    json: {
      version: { id: threadID, run_id: threadID, source: 'turn', message: 'Turn checkpoint', created_at: '2026-01-01T00:00:00Z', changed_paths: [] },
      comparison: 'parent', changes: [], files: [], files_complete: true, truncated: false,
    },
  }))
  await page.route(`**/api/projects/${book.projectId}/comments*`, route => route.fulfill({
    json: { project_id: book.projectId, workspace: book.workspace, comments: [] },
  }))
  await page.addInitScript(({ book, threadID }) => {
    localStorage.setItem('nova.agentchat.workbenches.v1', JSON.stringify({
      activeProjectId: book.projectId,
      projects: {
        [book.projectId]: {
          tabs: [{ kind: 'review', id: 'review-tab', projectId: book.projectId, workspace: book.workspace, group: 'primary', threadID }],
          activeTabIds: { primary: 'review-tab', secondary: null },
          focusedGroup: 'primary',
          secondaryVisible: false,
        },
      },
    }))
  }, { book, threadID })

  await page.goto('/')
  await openAgentChatWorkbench(page)
  await expect(page.locator(`[data-change-review-workspace="${threadID}"]`)).toBeVisible()
  await page.reload()
  await expect(page.locator(`[data-change-review-workspace="${threadID}"]`)).toBeVisible()
})
