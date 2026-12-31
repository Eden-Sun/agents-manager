import { useStore } from '../store/store'
import { MOCK_MODE, rawTransport } from '../api'
import { ApiError } from '../api/types'
import { DEFAULT_MEETING_NAME, DEFAULT_MEETING_ROLES, type MeetingRole } from './types'

export interface MeetingSettingsValue {
  name: string
  project: string
  roles: [MeetingRole, MeetingRole]
  output_gain_db?: number
  lead_minutes: number
  auto_join_new?: boolean
}

export type MeetingSettingsChange = {
  name?: string
  project?: string
  roles?: [MeetingRole, MeetingRole]
  output_gain_db?: number
  lead_minutes?: number
  auto_join_new?: boolean
}

export interface MeetingSettingsApi {
  get: () => Promise<MeetingSettingsValue | null>
  save: (change: MeetingSettingsChange) => Promise<{ ok: true; settings: MeetingSettingsValue } | { ok: false; message: string }>
}

const DEFAULT_LEAD_MINUTES = 5

function defaultRoles(): [MeetingRole, MeetingRole] {
  return [{ ...DEFAULT_MEETING_ROLES[0] }, { ...DEFAULT_MEETING_ROLES[1] }]
}

function cloneSettings(s: MeetingSettingsValue): MeetingSettingsValue {
  return { ...s, roles: [{ ...s.roles[0] }, { ...s.roles[1] }] }
}

function parseSettings(raw: unknown): MeetingSettingsValue {
  const rec = raw && typeof raw === 'object' ? (raw as Record<string, unknown>) : null
  const inner = rec?.meeting && typeof rec.meeting === 'object' ? (rec.meeting as Record<string, unknown>) : rec
  const roles = defaultRoles()
  if (Array.isArray(inner?.roles)) {
    for (const item of inner.roles) {
      if (!item || typeof item !== 'object') continue
      const r = item as Record<string, unknown>
      if (r.id !== 'a' && r.id !== 'b') continue
      const idx: 0 | 1 = r.id === 'a' ? 0 : 1
      const n = typeof r.name === 'string' && r.name.trim() ? r.name.trim() : roles[idx].name
      const st = typeof r.style === 'string' ? r.style.trim() : roles[idx].style
      roles[idx] = { id: r.id, name: n, style: st }
    }
  } else if (typeof inner?.name === 'string' && inner.name.trim()) {
    roles[0].name = inner.name.trim()
  }
  const name = roles[0].name || DEFAULT_MEETING_NAME
  const gain = inner?.output_gain_db
  const lead = typeof inner?.lead_minutes === 'number' ? inner.lead_minutes : DEFAULT_LEAD_MINUTES
  return { name, project: typeof inner?.project === 'string' ? inner.project : '', roles, output_gain_db: gain === 3 || gain === 6 ? gain : 0, lead_minutes: lead, auto_join_new: inner?.auto_join_new === true }
}

let mockSettings: MeetingSettingsValue | undefined

const mockClient: MeetingSettingsApi = {
  async get() {
    mockSettings ??= { name: DEFAULT_MEETING_NAME, project: useStore.getState().projects[0]?.id ?? '', roles: defaultRoles(), lead_minutes: DEFAULT_LEAD_MINUTES }
    return cloneSettings(mockSettings)
  },
  async save(change) {
    const cur = mockSettings ?? { name: DEFAULT_MEETING_NAME, project: '', roles: defaultRoles(), lead_minutes: DEFAULT_LEAD_MINUTES }
    const roles: [MeetingRole, MeetingRole] = change.roles
      ? [{ ...change.roles[0] }, { ...change.roles[1] }]
      : [{ ...cur.roles[0], ...(change.name ? { name: change.name } : {}) }, { ...cur.roles[1] }]
    mockSettings = {
      name: roles[0].name,
      project: change.project !== undefined ? change.project : cur.project,
      roles,
      output_gain_db: change.output_gain_db !== undefined ? change.output_gain_db : (cur.output_gain_db ?? 0),
      lead_minutes: change.lead_minutes ?? cur.lead_minutes,
      auto_join_new: change.auto_join_new ?? cur.auto_join_new ?? false,
    }
    return { ok: true, settings: cloneSettings(mockSettings) }
  },
}

const httpClient: MeetingSettingsApi = {
  async get() {
    try {
      const res = await rawTransport.request('GET', '/settings/meeting')
      return parseSettings(res)
    } catch (e) {
      if (e instanceof ApiError && (e.status === 404 || e.status === 501)) return null
      throw e
    }
  },
  async save(change) {
    try {
      const res = await rawTransport.request('PUT', '/settings/meeting', { meeting: change })
      return { ok: true, settings: parseSettings(res) }
    } catch (e) {
      const msg = e instanceof ApiError && typeof (e.body as { message?: unknown })?.message === 'string'
        ? (e.body as { message: string }).message
        : e instanceof Error
          ? e.message
          : ''
      return { ok: false, message: msg }
    }
  },
}

let activeClient: MeetingSettingsApi = MOCK_MODE ? mockClient : httpClient

export function getMeetingSettingsApi(): MeetingSettingsApi {
  return activeClient
}

export function setMeetingSettingsApiForTest(client: MeetingSettingsApi | null): void {
  activeClient = client ?? (MOCK_MODE ? mockClient : httpClient)
}

export function resetMockMeetingSettingsForTest(): void {
  mockSettings = { name: DEFAULT_MEETING_NAME, project: '', roles: defaultRoles(), lead_minutes: DEFAULT_LEAD_MINUTES }
}
