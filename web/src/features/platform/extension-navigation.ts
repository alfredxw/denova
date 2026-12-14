import { create } from 'zustand'
import { createAgentChatSession, getAgentChatProjects, notifyAgentChatProjectUpdated } from '@/features/agent-chat/api'
import { readAgentChatActiveSession } from '@/features/agent-chat/session-preferences'
import { requestAgentChatSessionNavigation } from '@/features/agent-chat/session-navigation'
import { openResourceDestination } from '@/features/market/resource-navigation'
import { queryClient } from '@/lib/query-client'
import { useWorkspaceStore } from '@/stores/workspace-store'
import { management, sourceManifestPath, type DevelopmentSource, type GitHubSource, type PackageKind } from './api'
import { useDevelopmentContext } from './development-context'

export const useGameCreationRequest = create<{ gameId: string | null }>(() => ({ gameId: null }))

export function startExtensionGame(gameId: string) {
  useGameCreationRequest.setState({ gameId })
  useWorkspaceStore.getState().setMode('interactive')
  console.info('[extensions] Opening new story setup', { gameId })
}

export function openInstalledExtension(kind: PackageKind, id: string) {
  openResourceDestination({ section: 'extensions', extensionKey: `installed:${kind}:${id}` })
}

export async function openExtensionSource(source: DevelopmentSource) {
  const project = (await getAgentChatProjects()).find((p) => p.id === source.projectId)
  if (!project) throw new Error('Extension source Project is unavailable')
  const preferred = readAgentChatActiveSession(project.id)
  const sessionId = project.sessions.find((s) => s.id === preferred)?.id ?? project.sessions[0]?.id ?? (await createAgentChatSession(project.id, '')).id
  useDevelopmentContext.getState().select(project.id, source.developmentId)
  requestAgentChatSessionNavigation({ projectId: project.id, sessionId, sourcePath: sourceManifestPath(source) })
  useWorkspaceStore.getState().setMode('agentchat')
}

export async function importExtensionSource(source: GitHubSource) {
  const imported = await management<DevelopmentSource>('/packages/github/import', 'POST', source)
  notifyAgentChatProjectUpdated(imported.projectId)
  await queryClient.invalidateQueries({ queryKey: ['platform', 'development'] })
  await openExtensionSource(imported)
}
