import { fetchOutbox, MOCK_MODE, outboxFileUrl, rawTransport } from '../api'
import { mockMeetingClient } from './mock'
import { normalizeCaption, normalizeMeeting, type Meeting, type MeetingCaption, type MeetingSpeakMode, type StagedSlides } from './types'
import type { SlidesCancel, SlidesProgress } from './slides'

export type MeetingPresentationAction = 'start' | 'qa' | 'end'

export interface MeetingApiClient {
  prepare: (botId: string, open: boolean) => Promise<void>
  get: () => Promise<Meeting | null>
  setGates: (listen: boolean, speak: MeetingSpeakMode, seen: Pick<Meeting, 'id' | 'gate'>) => Promise<Meeting | null>
  leave: () => Promise<Meeting | null>
  setPresentation: (action: MeetingPresentationAction, qaSeconds?: number) => Promise<Meeting | null>
  captions: (after: number) => Promise<MeetingCaption[]>
  slides: (command: string, label?: string, seen?: SlidesSeen) => Promise<unknown>
  slidesPagesBegin: (meetingId: string) => Promise<unknown>
  slidesPagesPut: (n: number, jpeg: Blob, seen: SlidesSeen) => Promise<unknown>
  slidesPagesFinish: (seen: SlidesSeen) => Promise<number>
  convertSlides: (files: File[], onProgress: SlidesProgress, cancel: SlidesCancel) => Promise<Blob[]>
  outboxFiles: (botId: string) => Promise<{ name: string; size: number }[]>
  outboxFileBlob: (botId: string, name: string) => Promise<Blob>
  stagedSlides: () => Promise<StagedSlides | null>
  stagedSlidesFile: (id: string) => Promise<Blob>
  deleteStagedSlides: () => Promise<void>
  repeat: (seen: Pick<Meeting, 'id'>, seq: number) => Promise<Meeting | null>
}

export interface SlidesSeen {
  meetingId: string
  deck: number
}

function slidesQuery(meetingId: string, deck = 0): string {
  const q = new URLSearchParams({ meeting_id: meetingId })
  if (deck > 0) q.set('deck', String(deck))
  return `?${q.toString()}`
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
  async slides(command, label, seen) {
    const res = await rawTransport.request('POST', `/meeting/slides${seen ? slidesQuery(seen.meetingId, seen.deck) : ''}`, { command, label: label ?? '' })
    return res && typeof res === 'object' && 'result' in res ? (res as { result: unknown }).result : null
  },
  async slidesPagesBegin(meetingId) {
    return rawTransport.request('POST', `/meeting/slides/pages/begin${slidesQuery(meetingId)}`, {})
  },
  async slidesPagesPut(n, jpeg, seen) {
    await rawTransport.upload(`/meeting/slides/pages/${n}${slidesQuery(seen.meetingId, seen.deck)}`, jpeg)
  },
  async slidesPagesFinish(seen) {
    const res = await rawTransport.request('POST', `/meeting/slides/pages/finish${slidesQuery(seen.meetingId, seen.deck)}`, {})
    const pages = res && typeof res === 'object' ? (res as { pages?: unknown }).pages : null
    return typeof pages === 'number' ? pages : 0
  },
  async convertSlides(files, onProgress, cancel) {
    const { convertFilesToSlides } = await import('./slides')
    return convertFilesToSlides(files, onProgress, cancel)
  },
  async stagedSlides() {
    const res = await rawTransport.request('GET', '/meeting/staged-slides')
    const staged = res && typeof res === 'object' ? (res as { staged?: unknown }).staged : null
    return staged && typeof staged === 'object' ? (staged as StagedSlides) : null
  },
  async stagedSlidesFile(id) {
    const url = await rawTransport.blobUrl(`/meeting/staged-slides/file?id=${encodeURIComponent(id)}`)
    try {
      return await (await fetch(url)).blob()
    } finally {
      URL.revokeObjectURL(url)
    }
  },
  async deleteStagedSlides() {
    await rawTransport.request('DELETE', '/meeting/staged-slides')
  },
  async outboxFiles(botId) {
    const { files } = await fetchOutbox(botId)
    return files
      .filter((f) => /\.(pdf|png|jpe?g|webp)$/i.test(f.name))
      .map((f) => ({ name: f.name, size: f.size }))
  },
  async outboxFileBlob(botId, name) {
    const url = await outboxFileUrl(botId, name)
    const res = await fetch(url)
    if (!res.ok) throw Object.assign(new Error('outbox file'), { status: res.status })
    return res.blob()
  },
}

let activeClient: MeetingApiClient = MOCK_MODE ? mockMeetingClient : httpMeetingClient

export function getMeetingApi(): MeetingApiClient {
  return activeClient
}

export function setMeetingApiForTest(client: MeetingApiClient | null): void {
  activeClient = client ?? (MOCK_MODE ? mockMeetingClient : httpMeetingClient)
}
