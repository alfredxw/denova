import { runtimeRoot } from '../../scripts/e2e-paths.mjs'
import { mkdtemp } from 'node:fs/promises'
import path from 'node:path'
import { expect, test } from '../support/fixtures'
import { createAgentChatSession, registerAgentChatProject } from '../support/api'
import {
  expectAgentChatReply,
  openAgentChatSession,
  openAgentChatWorkbench,
  openWritingAgent,
  submitAgentChatMessage,
} from '../support/agent-chat'

const turn1Reply = '角色设定已确定：主角林川是一名失忆的星图师。'
const turn2Reply = '悬疑向大纲：林川在旧天文台发现缺失的日记页。'
const comedyReply = '轻喜剧版本：星图师林川因为迷路闯进了甜品大赛。'

test('branches from a completed chat reply in AgentChat with isolated history, model context, reload, and mobile menu', async ({ page, request }) => {
  const projectPath = await mkdtemp(path.join(runtimeRoot, 'branch-agent-chat-'))
  const project = await registerAgentChatProject(request, projectPath)
  const session = await createAgentChatSession(request, project.id, '角色设定讨论')

  await page.goto('/')
  await openAgentChatWorkbench(page)
  const composer = await openAgentChatSession(page, project.id, session.title)

  // Turn 1 + Turn 2 live streaming (no reload between turns).
  await submitAgentChatMessage(page, composer, '先讨论主角设定。 E2E_BRANCH_TURN_1')
  await expectAgentChatReply(page, turn1Reply)

  await submitAgentChatMessage(page, composer, '继续写悬疑向大纲。 E2E_BRANCH_TURN_2')
  await expectAgentChatReply(page, turn2Reply)

  // Click "Create branch from here" on Turn 1's reply (not Turn 2).
  const turn1Row = page.locator('.group.is-assistant').filter({ hasText: turn1Reply }).filter({ visible: true }).first()
  await turn1Row.hover()
  const branchButton = turn1Row.getByRole('button', { name: '从此处创建分支', exact: true })
  await expect(branchButton).toBeVisible()
  await branchButton.click()

  // New branched tab opens in the same workbench with Turn 1 only.
  const branchTitle = '角色设定讨论（分支）'
  const branchRow = page
    .locator('[data-slot="agent-chat-conversation-row"]')
    .filter({ hasText: branchTitle })
    .first()
  await expect(branchRow).toBeVisible()
  await expect(branchRow).toHaveAttribute('aria-current', 'page')
  await expectAgentChatReply(page, turn1Reply)
  await expect(page.getByText(turn2Reply, { exact: true }).filter({ visible: true })).toHaveCount(0)

  // Continue chatting in the branch and prove the model received Turn 1 context without Turn 2.
  const branchComposer = page.getByPlaceholder(/输入消息/).filter({ visible: true })
  await submitAgentChatMessage(page, branchComposer, '改写轻喜剧版本。 E2E_BRANCH_COMEDY')
  await expectAgentChatReply(page, comedyReply)

  // Original session keeps Turn 1 + Turn 2 and never shows the branch's new messages.
  const originalRow = page.getByRole('button', { name: `${session.title} · 就绪`, exact: true })
  await expect(originalRow).toBeVisible()
  await originalRow.click()
  await expect(originalRow).toHaveAttribute('aria-current', 'page')
  await expectAgentChatReply(page, turn1Reply)
  await expectAgentChatReply(page, turn2Reply)
  await expect(page.getByText(comedyReply, { exact: true }).filter({ visible: true })).toHaveCount(0)

  // Reload and reopen the branch from the session list.
  await page.reload()
  await openAgentChatWorkbench(page)
  const reloadedProject = page.locator(`[data-slot="agent-chat-project-toggle"][data-project-id="${project.id}"]`)
  await expect(reloadedProject).toBeVisible()
  if (await reloadedProject.getAttribute('aria-expanded') !== 'true') await reloadedProject.click()
  const reloadedBranchRow = page.getByRole('button', { name: `${branchTitle} · 就绪`, exact: true })
  await expect(reloadedBranchRow).toBeVisible()
  await reloadedBranchRow.click()
  await expect(reloadedBranchRow).toHaveAttribute('aria-current', 'page')
  await expectAgentChatReply(page, turn1Reply)
  await expectAgentChatReply(page, comedyReply)
  await expect(page.getByText(turn2Reply, { exact: true }).filter({ visible: true })).toHaveCount(0)

  // Verify light theme keeps branch action visible and accessible, then verify narrow/mobile menu.
  await page.evaluate(() => {
    document.documentElement.classList.remove('dark')
    document.documentElement.classList.add('light')
  })
  const comedyRow = page.locator('.group.is-assistant').filter({ hasText: comedyReply }).filter({ visible: true }).first()
  await comedyRow.hover()
  await expect(comedyRow.getByRole('button', { name: '从此处创建分支', exact: true })).toBeVisible()

  // Narrow viewport switches message actions to the overflow popover menu.
  await page.setViewportSize({ width: 390, height: 844 })
  const mobileRow = page.locator('.group.is-assistant').filter({ hasText: comedyReply }).filter({ visible: true }).first()
  const moreButton = mobileRow.getByRole('button', { name: '消息操作', exact: true })
  await expect(moreButton).toBeVisible()
  await moreButton.click()
  const mobileBranchButton = page.getByRole('button', { name: '从此处创建分支', exact: true }).filter({ visible: true })
  await expect(mobileBranchButton).toBeVisible()
  await mobileBranchButton.click()

  // Branching from the branch produces "角色设定讨论（分支 2）" without stacking suffixes.
  await expect(page.getByText('角色设定讨论（分支 2）').first()).toBeVisible()
  await expectAgentChatReply(page, comedyReply)
})

test('branches from a completed reply in the Writing Agent dock', async ({ page }) => {
  await page.goto('/')
  const composer = await openWritingAgent(page)

  await submitAgentChatMessage(page, composer, '在写作侧栏先确定角色设定。 E2E_BRANCH_TURN_1')
  await expectAgentChatReply(page, turn1Reply)

  await submitAgentChatMessage(page, composer, '在写作侧栏走悬疑路线。 E2E_BRANCH_TURN_2')
  await expectAgentChatReply(page, turn2Reply)

  const rightDock = page.getByTestId('right')
  const turn1Row = rightDock.locator('.group.is-assistant').filter({ hasText: turn1Reply }).filter({ visible: true }).first()
  await turn1Row.hover()
  const branchButton = turn1Row.getByRole('button', { name: '从此处创建分支', exact: true })
  await expect(branchButton).toBeVisible()
  await branchButton.click()

  // Writing dock switches immediately to the branched session inheriting only Turn 1.
  await expect(rightDock.getByText(turn2Reply, { exact: true }).filter({ visible: true })).toHaveCount(0)
  await expect(rightDock.getByText(turn1Reply, { exact: true }).filter({ visible: true })).toBeVisible()

  const branchComposer = rightDock.getByPlaceholder(/输入消息/).filter({ visible: true })
  await submitAgentChatMessage(page, branchComposer, '写作侧栏试写轻喜剧分支。 E2E_BRANCH_COMEDY')
  await expect(rightDock.getByText(comedyReply, { exact: true }).filter({ visible: true })).toBeVisible()
})
