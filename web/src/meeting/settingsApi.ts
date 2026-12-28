import { useStore } from '../store/store'
import { MOCK_MODE, rawTransport } from '../api'
import { ApiError } from '../api/types'
import { DEFAULT_MEETING_NAME, DEFAULT_MEETING_STYLE } from './types'

export interface MeetingSettingsValue {
  name: string
  project: string
  style: string
}

export type MeetingSettingsChange = Partial<MeetingSettingsValue>

export interface MeetingSettingsApi {
  get: () => Promise<MeetingSettingsValue | null>
  save: (change: MeetingSettingsChange) => Promise<{ ok: true; settings: MeetingSettingsValue } | { ok: false; message: string }>
}

function parseSettings(raw: unknown): MeetingSettingsValue {
  const rec = raw && typeof raw === 'object' ? (raw as Record<string, unknown>) : null
  const inner = rec?.meeting && typeof rec.meeting === 'object' ? (rec.meeting as Record<string, unknown>) : rec
  const name = typeof inner?.name === 'string' && inner.name.trim() ? inner.name.trim() : DEFAULT_MEETING_NAME
  const style = typeof inner?.style === 'string' ? inner.style.trim() : DEFAULT_MEETING_STYLE
  return { name, project: typeof inner?.project === 'string' ? inner.project : '', style }
}

let mockSettings: MeetingSettingsValue | undefined

const mockClient: MeetingSettingsApi = {
  async get() {
    mockSettings ??= { name: DEFAULT_MEETING_NAME, project: useStore.getState().projects[0]?.id ?? '', style: DEFAULT_MEETING_STYLE }
    return { ...mockSettings }
  },
  async save(change) {
    mockSettings = { name: DEFAULT_MEETING_NAME, project: '', style: DEFAULT_MEETING_STYLE, ...mockSettings, ...change }
    return { ok: true, settings: { ...mockSettings } }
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
  mockSettings = { name: DEFAULT_MEETING_NAME, project: '', style: DEFAULT_MEETING_STYLE }
}
