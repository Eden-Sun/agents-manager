import type { Bot, PatchProjectInput, Project } from '../api/types'

export const DEPUTY_DEFAULT_AFTER_SEC = 180

export interface DeputyMenuAction {
  kind: 'set' | 'clear'
  replacesBotId: string | null
  patch: PatchProjectInput
}

export function deputyMenuAction(
  bot: Pick<Bot, 'id' | 'project_id' | 'role' | 'parent_bot_id'>,
  project: Pick<Project, 'id' | 'mode' | 'deputy'> | undefined,
): DeputyMenuAction | null {
  if (!project || project.mode !== 'expert' || project.id !== bot.project_id) return null
  if (bot.role !== 'specialist' || bot.parent_bot_id != null) return null
  const current = project.deputy ?? null
  if (current?.bot_id === bot.id) return { kind: 'clear', replacesBotId: null, patch: { deputy: null } }
  return {
    kind: 'set',
    replacesBotId: current?.bot_id ?? null,
    patch: { deputy: { bot_id: bot.id, after_sec: current?.after_sec ?? DEPUTY_DEFAULT_AFTER_SEC } },
  }
}
