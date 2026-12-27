import { MOCK_MODE, rawTransport } from '../api'
import { mockMeetingClient } from './mock'
import { normalizeCaption, normalizeMeeting, type JoinMeetingInput, type Meeting, type MeetingCaption } from './types'

export interface MeetingApiClient {
  requestBriefing: (botId: string) => Promise<void>
  join: (botId: string, input: JoinMeetingInput) => Promise<Meeting | null>
  get: () => Promise<Meeting | null>
  setGates: (listen: boolean, speak: boolean) => Promise<Meeting | null>
  setLimit: (minutes: number) => Promise<Meeting | null>
  leave: () => Promise<Meeting | null>
  captions: (after: number) => Promise<MeetingCaption[]>
  markWishesHandled: (id: string, index?: number) => Promise<Meeting | null>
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
  async requestBriefing(botId) {
    await rawTransport.request('POST', `/bots/${encodeURIComponent(botId)}/meeting/briefing`)
  },
  async join(botId, input) {
    const res = await rawTransport.request('POST', `/bots/${encodeURIComponent(botId)}/meeting`, {
      link: input.link,
      password: input.password,
      minutes: input.minutes,
      briefing: input.briefing,
    })
    return extractMeeting(res)
  },
  async get() {
    const res = await rawTransport.request('GET', '/meeting')
    return extractMeeting(res)
  },
  async setGates(listen, speak) {
    const res = await rawTransport.request('POST', '/meeting/gates', { listen, speak })
    return extractMeeting(res)
  },
  async setLimit(minutes) {
    const res = await rawTransport.request('POST', '/meeting/limit', { minutes })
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
  async markWishesHandled(id, index) {
    const body = index === undefined ? { id } : { id, index }
    const res = await rawTransport.request('POST', '/meeting/wishes/handled', body)
    return extractMeeting(res)
  },
}

let activeClient: MeetingApiClient = MOCK_MODE ? mockMeetingClient : httpMeetingClient

export function getMeetingApi(): MeetingApiClient {
  return activeClient
}

export function setMeetingApiForTest(client: MeetingApiClient | null): void {
  activeClient = client ?? (MOCK_MODE ? mockMeetingClient : httpMeetingClient)
}
