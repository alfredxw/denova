import type { AgentApprovalMode } from '@/features/agent-approval/modes'
import type {
  AntigravityRuntimeSettings, ClaudeRuntimeSettings, CodexRuntimeSettings,
  EngineCapabilities, EngineDescriptor, GrokRuntimeSettings, RuntimeSelection,
} from '@/features/agent-runtime/types'
import type { ThinkingLevel } from '@/features/settings/thinking-levels'

export type ConversationConfigMode = 'writing' | 'agent_chat' | 'interactive' | 'automation'

/** Stable identity understood by the backend adapters for every conversation surface. */
export interface ConversationConfigBinding {
  mode: ConversationConfigMode
  project_id?: string
  session_id?: string
  story_id?: string
  branch_id?: string
  origin?: string
  resource_id?: string
  run_id?: string
}

/** Fully resolved runtime selection persisted with one conversation. */
export interface ConversationConfigSnapshot {
  runtime?: RuntimeSelection
  runtime_capabilities?: EngineCapabilities
  runtime_status?: EngineDescriptor['status']
  agent_kind: string
  custom_agent_id?: string
  profile_id: string
  thinking_level: ThinkingLevel
  approval_mode: AgentApprovalMode
  revision: number
}

/** Missing snapshots preserve the original Native UI while it initializes. */
export function supportsRuntimeOperation(snapshot: ConversationConfigSnapshot | null, capability: keyof EngineCapabilities): boolean {
  return snapshot?.runtime_capabilities?.[capability] ?? (!snapshot?.runtime || snapshot.runtime.kind === 'native')
}

export interface ConversationConfigChanges {
  runtime?: RuntimeSelection
  /** Complete model selection for the current engine; never switches engines. */
  codex?: CodexRuntimeSettings
  claude?: ClaudeRuntimeSettings
  grok?: GrokRuntimeSettings
  antigravity?: AntigravityRuntimeSettings
  custom_agent_id?: string
  profile_id?: string
  thinking_level?: ThinkingLevel
  approval_mode?: AgentApprovalMode
}

export interface ConversationConfigController {
  binding?: ConversationConfigBinding
  snapshot: ConversationConfigSnapshot | null
  initialized: boolean
  loading: boolean
  saving: boolean
  error: string | null
  patch: (changes: ConversationConfigChanges) => Promise<boolean>
  reload: () => Promise<ConversationConfigSnapshot | null>
}
