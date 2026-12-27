import { create } from 'zustand'
import type { Bot, Project } from '../api/types'
import { getMeetingSettingsApi } from './settingsApi'
import { DEFAULT_MEETING_NAME } from './types'

export const useMeetingEntry = create<{ project: string; name: string }>(() => ({ project: '', name: DEFAULT_MEETING_NAME }))

let epoch = 0

export function setMeetingEntry(project: string, name?: string): void {
  epoch += 1
  useMeetingEntry.setState(name === undefined ? { project } : { project, name })
}

export async function syncMeetingEntry(): Promise<void> {
  const mine = ++epoch
  try {
    const settings = await getMeetingSettingsApi().get()
    if (mine === epoch) useMeetingEntry.setState({ project: settings?.project ?? '', name: settings?.name ?? DEFAULT_MEETING_NAME })
  } catch {
  }
}

type LeadProject = Pick<Project, 'id' | 'mode'>
type LeadBot = Pick<Bot, 'id' | 'project_id' | 'managed_by' | 'parent_bot_id' | 'primary' | 'primary_position' | 'created_at' | 'role' | 'pending'>

const text = (a: string, b: string) => (a < b ? -1 : a > b ? 1 : 0)

export function projectLead<B extends LeadBot>(project: LeadProject | undefined, bots: B[]): B | null {
  if (!project) return null
  const expert = project.mode === 'expert'
  const place = (b: B) => (expert ? 0 : b.primary_position || Number.MAX_SAFE_INTEGER)
  const [lead] = bots
    .filter((b) => b.project_id === project.id && b.managed_by === 'user' && !b.parent_bot_id && !b.pending && (expert ? b.role === 'manager' : b.primary))
    .sort((a, b) => place(a) - place(b) || text(a.created_at, b.created_at) || text(a.id, b.id))
  return lead ?? null
}
