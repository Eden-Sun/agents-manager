import { create } from 'zustand'
import type { Bot, Project } from '../api/types'
import { getMeetingSettingsApi } from './settingsApi'
import { DEFAULT_MEETING_NAME, DEFAULT_MEETING_ROLES, type MeetingRole } from './types'

export const useMeetingEntry = create<{ project: string; name: string; roles: [MeetingRole, MeetingRole] }>(() => ({
  project: '',
  name: DEFAULT_MEETING_NAME,
  roles: [{ ...DEFAULT_MEETING_ROLES[0] }, { ...DEFAULT_MEETING_ROLES[1] }],
}))

let epoch = 0

export function setMeetingEntry(project: string, name: string = DEFAULT_MEETING_NAME, roles?: [MeetingRole, MeetingRole]): void {
  epoch += 1
  const nextRoles: [MeetingRole, MeetingRole] = roles
    ? [{ ...roles[0] }, { ...roles[1] }]
    : [{ ...useMeetingEntry.getState().roles[0], name }, { ...useMeetingEntry.getState().roles[1] }]
  useMeetingEntry.setState({ project, name: nextRoles[0].name, roles: nextRoles })
}

export async function syncMeetingEntry(): Promise<void> {
  const mine = ++epoch
  try {
    const settings = await getMeetingSettingsApi().get()
    if (mine === epoch) {
      const roles: [MeetingRole, MeetingRole] = settings?.roles
        ? [{ ...settings.roles[0] }, { ...settings.roles[1] }]
        : [{ ...DEFAULT_MEETING_ROLES[0], name: settings?.name ?? DEFAULT_MEETING_NAME }, { ...DEFAULT_MEETING_ROLES[1] }]
      useMeetingEntry.setState({ project: settings?.project ?? '', name: roles[0].name, roles })
    }
  } catch {
  }
}

type LeadProject = Pick<Project, 'id' | 'mode'>
type LeadBot = Pick<Bot, 'id' | 'project_id' | 'managed_by' | 'parent_bot_id' | 'primary' | 'primary_position' | 'created_at' | 'role' | 'pending' | 'voiceCall'>

const text = (a: string, b: string) => (a < b ? -1 : a > b ? 1 : 0)

export function isMeetingEntryBot<B extends LeadBot>(project: LeadProject | undefined, bots: B[], botId: string): boolean {
  if (!project) return false
  if (project.mode === 'expert') {
    return bots.some(
      (b) =>
        b.id === botId &&
        b.project_id === project.id &&
        b.managed_by === 'user' &&
        !b.parent_bot_id &&
        !b.pending &&
        (b.role === 'manager' || b.role === 'specialist'),
    )
  }
  return projectLead(project, bots)?.id === botId
}

export function projectCanCallForMeeting<B extends LeadBot>(project: LeadProject | undefined, bots: B[]): boolean {
  return bots.some((b) => Boolean(b.voiceCall) && isMeetingEntryBot(project, bots, b.id))
}

export function projectLead<B extends LeadBot>(project: LeadProject | undefined, bots: B[]): B | null {
  if (!project) return null
  const expert = project.mode === 'expert'
  const place = (b: B) => (expert ? 0 : b.primary_position || Number.MAX_SAFE_INTEGER)
  const [lead] = bots
    .filter((b) => b.project_id === project.id && b.managed_by === 'user' && !b.parent_bot_id && !b.pending && (expert ? b.role === 'manager' : b.primary))
    .sort((a, b) => place(a) - place(b) || text(a.created_at, b.created_at) || text(a.id, b.id))
  return lead ?? null
}
