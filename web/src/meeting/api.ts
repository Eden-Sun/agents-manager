import { MOCK_MODE, rawTransport } from '../api'
import { mockMeetingClient } from './mock'
import { normalizeCaption, normalizeMeeting, type Meeting, type MeetingCaption, type MeetingSpeakMode } from './types'

export type MeetingPresentationAction = 'start' | 'qa' | 'end'

export interface MeetingApiClient {
  prepare: (botId: string, open: boolean) => Promise<void>
  get: () => Promise<Meeting | null>
  setGates: (listen: boolean, speak: MeetingSpeakMode, seen: Pick<Meeting, 'id' | 'gate'>) => Promise<Meeting | null>
  leave: () => Promise<Meeting | null>
  setPresentation: (action: MeetingPresentationAction, qaSeconds?: number) => Promise<Meeting | null>
  captions: (after: number) => Promise<MeetingCaption[]>
  slides: (command: string, label?: string) => Promise<unknown>
  repeat: (seen: Pick<Meeting, 'id'>, seq: number) => Promise<Meeting | null>
}

function extractMeeting(res: unknown): Meeting | null {
  if (res && typeof res === 'object' && 'meeting' in res) {
    return normalizeMeeting((res as { meeting: unknown }).meeting)
  }
  return normalizeMeeting(res)
}

function extractCaptions(res: unknown): MeetingCaption[] {
  const list = Array.isArray(res)
    ? res
    : res && typeof res === 'object' && Array.isArray((res as { captions?: unknown }).captions)
      ? (res as { captions: unknown[] }).captions
      : []
  return list.map(normalizeCaption).filter((c): c is MeetingCaption => c !== null)
}

const httpMeetingClient: MeetingApiClient = {
  async prepare(botId, open) {
    await rawTransport.request('POST', `/bots/${encodeURIComponent(botId)}/meeting/prepare`, { open })
  },
  async get() {
    const res = await rawTransport.request('GET', '/meeting')
    return extractMeeting(res)
  },
  async setGates(listen, speak, seen) {
    const res = await rawTransport.request('POST', '/meeting/gates', { meeting_id: seen.id, gate: seen.gate ?? 0, listen, speak })
    return extractMeeting(res)
  },
  async setPresentation(action, qaSeconds) {
    const res = await rawTransport.request('POST', '/meeting/presentation', qaSeconds === undefined ? { action } : { action, qa_seconds: qaSeconds })
    return extractMeeting(res)
  },
  async repeat(seen, seq) {
    const res = await rawTransport.request('POST', '/meeting/repeat', { meeting_id: seen.id, seq })
    return extractMeeting(res)
  },
  async leave() {
    const res = await rawTransport.request('POST', '/meeting/leave')
    return extractMeeting(res)
  },
  async captions(after) {
    const res = await rawTransport.request('GET', `/meeting/captions?after=${Math.max(0, Math.floor(after))}`)
    return extractCaptions(res)
  },
  async slides(command, label) {
    const res = await rawTransport.request('POST', '/meeting/slides', { command, label: label ?? '' })
    return res && typeof res === 'object' && 'result' in res ? (res as { result: unknown }).result : null
  },
}

let activeClient: MeetingApiClient = MOCK_MODE ? mockMeetingClient : httpMeetingClient

export function getMeetingApi(): MeetingApiClient {
  return activeClient
}

export function setMeetingApiForTest(client: MeetingApiClient | null): void {
  activeClient = client ?? (MOCK_MODE ? mockMeetingClient : httpMeetingClient)
}
