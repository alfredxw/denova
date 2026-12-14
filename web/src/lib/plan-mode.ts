const MAX_APPROVED_PLAN_CHARS = 16_000

const truncatePlanContext = (content: string) => {
  const trimmed = content.trim()
  const chars = Array.from(trimmed)
  return chars.length <= MAX_APPROVED_PLAN_CHARS ? trimmed : `${chars.slice(0, MAX_APPROVED_PLAN_CHARS).join('').trimEnd()}\n\n[truncated to ${MAX_APPROVED_PLAN_CHARS} chars]`
}

export const planDisplayContent = (content: string) => content.trim()
export const formatPlanDiscussionMessage = (planContent: string) => `我想继续讨论这份计划：\n<proposed_plan>\n${truncatePlanContext(planContent)}\n</proposed_plan>\n\n调整点：`
export const formatApprovedPlanExecutionMessage = (planContent: string, originalRequest?: string) => [
  '[Plan approved]',
  originalRequest?.trim() ? `原始请求与用户补充：\n${originalRequest.trim()}` : '',
  `已批准计划：\n<approved_plan>\n${truncatePlanContext(planContent)}\n</approved_plan>`,
  '请严格按已批准计划执行。若执行中发现计划与真实代码冲突，请先说明冲突并请求确认，不要自行扩大范围。',
].filter(Boolean).join('\n\n')
