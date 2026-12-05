import type { Bot } from '../api/types'

export function activeWorkersTick(s: { bots: Bot[]; selectedBotId: string | null; activeWorkersRev: number }, botId: string): Partial<{ activeWorkersRev: number }> {
  const project = s.bots.find((b) => b.id === s.selectedBotId)?.project_id
  if (!project || s.bots.find((b) => b.id === botId)?.project_id !== project) return {}
  return { activeWorkersRev: s.activeWorkersRev + 1 }
}
