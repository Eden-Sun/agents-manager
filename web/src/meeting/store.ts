import { create } from 'zustand'
import { MOCK_MODE } from '../api'
import { ApiError } from '../api/types'
import { getMeetingApi } from './api'
import { subscribeMockMeeting } from './mock'
import {
  isMeetingLive,
  normalizeCaption,
  normalizeMeeting,
  type JoinMeetingInput,
  type Meeting,
  type MeetingCaption,
  type MeetingSpeakMode,
} from './types'

export interface MeetingStoreError {
  code: string
  message: string
}

export interface MeetingRetryDraft {
  botId: string
  link: string
}

export interface MeetingStoreState {
  meeting: Meeting | null
  captions: MeetingCaption[]
  lastCaptionSeq: number
  hadJoined: boolean
  hasMet: boolean
  returnedNotice: boolean
  sheetOpen: boolean
  inJoinForm: boolean
  setupBotId: string | null
  setupBotName: string | null
  retryDraft: MeetingRetryDraft | null
  pendingGate: { listen?: boolean; speak?: MeetingSpeakMode } | null
  busy: boolean
  localError: MeetingStoreError | null
  statusError: MeetingStoreError | null
}

const INITIAL: MeetingStoreState = {
  meeting: null,
  captions: [],
  lastCaptionSeq: 0,
  hadJoined: false,
  hasMet: false,
  returnedNotice: false,
  sheetOpen: false,
  inJoinForm: false,
  setupBotId: null,
  setupBotName: null,
  retryDraft: null,
  pendingGate: null,
  busy: false,
  localError: null,
  statusError: null,
}

export const useMeetingStore = create<MeetingStoreState>(() => ({ ...INITIAL }))

function mergeCaptions(prev: MeetingCaption[], incoming: MeetingCaption[]): { captions: MeetingCaption[]; lastSeq: number } {
  if (incoming.length === 0) {
    return { captions: prev, lastSeq: prev.reduce((acc, c) => Math.max(acc, c.seq), 0) }
  }
  const bySeq = new Map<number, MeetingCaption>()
  for (const c of prev) bySeq.set(c.seq, c)
  for (const c of incoming) bySeq.set(c.seq, c)
  const merged = [...bySeq.values()].sort((a, b) => a.seq - b.seq)
  return { captions: merged, lastSeq: merged[merged.length - 1]?.seq ?? 0 }
}

function errorOf(e: unknown, fallbackCode: string): MeetingStoreError {
  if (e instanceof ApiError) {
    const body = e.body as { code?: unknown; error?: unknown; message?: unknown } | undefined
    const code =
      typeof body?.code === 'string' && body.code
        ? body.code
        : typeof body?.error === 'string' && body.error
          ? body.error
          : fallbackCode
    const message = typeof body?.message === 'string' && body.message ? body.message : ''
    return { code, message }
  }
  if (e && typeof e === 'object') {
    const rec = e as { code?: unknown; message?: unknown }
    const code = typeof rec.code === 'string' && rec.code ? rec.code : fallbackCode
    const message = typeof rec.message === 'string' && rec.message ? rec.message : ''
    return { code, message }
  }
  return { code: fallbackCode, message: '' }
}

function applyServerMeeting(next: Meeting | null): void {
  useMeetingStore.setState((s) => {
    if (!next) {
      if (s.inJoinForm && s.setupBotId) return { meeting: null, pendingGate: null }
      return { ...INITIAL }
    }
    const sameId = s.meeting?.id === next.id
    const pendingGate =
      s.pendingGate &&
      (s.pendingGate.listen === undefined || s.pendingGate.listen === next.listen) &&
      (s.pendingGate.speak === undefined || s.pendingGate.speak === next.speak)
        ? null
        : next.state !== 'in_meeting'
          ? null
          : s.pendingGate
    const prevHadJoined = sameId ? s.hadJoined : false
    const nextHadJoined = prevHadJoined || next.state === 'in_meeting'
    const prevHasMet = sameId ? s.hasMet : false
    const nextHasMet = prevHasMet || next.met === true || next.participants === 2
    const cameBack =
      sameId &&
      prevHasMet &&
      Boolean(s.meeting?.alone_until) &&
      !next.alone_until &&
      next.state === 'in_meeting' &&
      !next.listen &&
      next.speak === 'off'
    const nextReturnedNotice =
      next.state !== 'in_meeting' || next.alone_until || next.listen || next.speak !== 'off'
        ? false
        : sameId
          ? s.returnedNotice || cameBack
          : false
    const stayInJoinForm = s.inJoinForm && !isMeetingLive(next.state)
    const openOnEnd =
      sameId && isMeetingLive(s.meeting?.state) && (next.state === 'ended' || next.state === 'failed')
        ? true
        : s.sheetOpen
    const clearRetryDraft = (next.state === 'in_meeting' && next.ready) || next.state === 'ended'
    return {
      meeting: next,
      captions: sameId ? s.captions : [],
      lastCaptionSeq: sameId ? s.lastCaptionSeq : 0,
      hadJoined: nextHadJoined,
      hasMet: nextHasMet,
      returnedNotice: nextReturnedNotice,
      pendingGate,
      retryDraft: clearRetryDraft ? null : s.retryDraft,
      sheetOpen: openOnEnd,
      inJoinForm: stayInJoinForm,
      localError: next.state === 'failed' && !stayInJoinForm ? null : s.localError,
      statusError: sameId && next.state === 'in_meeting' ? s.statusError : null,
    }
  })
}

export function handleMeetingFrame(frame: { type: string; data?: unknown }): boolean {
  if (frame.type === 'meeting') {
    applyServerMeeting(normalizeMeeting(frame.data))
    return true
  }
  if (frame.type === 'meeting_caption') {
    const cap = normalizeCaption(frame.data)
    if (cap) {
      useMeetingStore.setState((s) => {
        const merged = mergeCaptions(s.captions, [cap])
        return { captions: merged.captions, lastCaptionSeq: Math.max(s.lastCaptionSeq, merged.lastSeq) }
      })
    }
    return true
  }
  return false
}

if (MOCK_MODE) {
  subscribeMockMeeting((frame) => {
    handleMeetingFrame(frame)
  })
}

export async function syncMeetingFromServer(): Promise<void> {
  try {
    const serverMeeting = await getMeetingApi().get()
    applyServerMeeting(serverMeeting)
    if (serverMeeting && isMeetingLive(serverMeeting.state)) {
      const after = useMeetingStore.getState().lastCaptionSeq
      const extra = await getMeetingApi().captions(after)
      if (extra.length > 0) {
        useMeetingStore.setState((s) => {
          const merged = mergeCaptions(s.captions, extra)
          return { captions: merged.captions, lastCaptionSeq: Math.max(s.lastCaptionSeq, merged.lastSeq) }
        })
      }
    }
  } catch {
  }
}

export function openMeetingSetup(botId: string, botName: string): void {
  const cur = useMeetingStore.getState()
  if (cur.meeting && cur.meeting.bot_id === botId && isMeetingLive(cur.meeting.state)) {
    useMeetingStore.setState({ sheetOpen: true, inJoinForm: false, setupBotId: botId, setupBotName: botName })
    return
  }
  const preservedDraft = cur.retryDraft?.botId === botId ? cur.retryDraft : null
  useMeetingStore.setState({
    ...INITIAL,
    sheetOpen: true,
    inJoinForm: true,
    setupBotId: botId,
    setupBotName: botName,
    retryDraft: preservedDraft,
  })
}

export function openMeetingSheet(): void {
  useMeetingStore.setState({ sheetOpen: true })
}

export function minimizeMeetingSheet(): void {
  const cur = useMeetingStore.getState()
  if (isMeetingLive(cur.meeting?.state)) {
    useMeetingStore.setState({ sheetOpen: false, inJoinForm: false })
  } else {
    useMeetingStore.setState({ ...INITIAL })
  }
}

let preparing: Promise<unknown> = Promise.resolve()
let prepareTurn = 0

export function prepareMeetingBrowser(botId: string, open: boolean): void {
  const turn = ++prepareTurn
  const send = () => getMeetingApi().prepare(botId, open).catch(() => undefined)
  preparing = open ? preparing.then(() => (turn === prepareTurn ? send() : undefined)) : Promise.all([preparing, send()])
}

export async function joinMeetingAction(botId: string, input: JoinMeetingInput): Promise<boolean> {
  const retryDraft: MeetingRetryDraft = {
    botId,
    link: input.link,
  }
  useMeetingStore.setState({ busy: true, localError: null, statusError: null, retryDraft })
  try {
    const m = await getMeetingApi().join(botId, input)
    useMeetingStore.setState({ inJoinForm: false })
    if (m && useMeetingStore.getState().meeting?.id !== m.id) applyServerMeeting(m)
    useMeetingStore.setState({ busy: false, sheetOpen: true, inJoinForm: false })
    return true
  } catch (e) {
    useMeetingStore.setState({ busy: false, localError: errorOf(e, '') })
    return false
  }
}

function canToggleGates(m: Meeting | null): m is Meeting {
  return Boolean(m && m.state === 'in_meeting' && m.ready && !m.alone_until && (m.participants === null || m.participants === 2))
}

const speakModes: MeetingSpeakMode[] = ['off', 'called', 'free']

export async function setMeetingGates(nextListen: boolean, nextSpeak: MeetingSpeakMode): Promise<void> {
  const cur = useMeetingStore.getState()
  const m = cur.meeting
  if (!canToggleGates(m)) return
  useMeetingStore.setState({ pendingGate: { listen: nextListen, speak: nextSpeak }, localError: null, statusError: null })
  try {
    const updated = await getMeetingApi().setGates(nextListen, nextSpeak, m)
    if (updated) applyServerMeeting(updated)
  } catch (e) {
    const present = e instanceof ApiError ? normalizeMeeting((e.body as { meeting?: unknown } | undefined)?.meeting) : null
    if (present) applyServerMeeting(present)
    const error = errorOf(e, 'meeting_state')
    const opens = (nextListen && !m.listen) || speakModes.indexOf(nextSpeak) > speakModes.indexOf(m.speak)
    useMeetingStore.setState({ pendingGate: null, statusError: present && !opens ? null : error })
  }
}

export async function toggleMeetingListen(): Promise<void> {
  const m = useMeetingStore.getState().meeting
  if (!canToggleGates(m)) return
  await setMeetingGates(!m.listen, m.speak)
}

export async function setMeetingSpeakMode(mode: MeetingSpeakMode): Promise<void> {
  const m = useMeetingStore.getState().meeting
  if (!canToggleGates(m)) return
  await setMeetingGates(m.listen, mode)
}

export async function toggleMeetingSpeakDefault(): Promise<void> {
  const m = useMeetingStore.getState().meeting
  if (!canToggleGates(m)) return
  const next: MeetingSpeakMode = m.speak === 'off' ? 'called' : 'off'
  await setMeetingGates(m.listen, next)
}

export async function leaveMeetingAction(): Promise<boolean> {
  const cur = useMeetingStore.getState()
  if (!cur.meeting || !isMeetingLive(cur.meeting.state)) return false
  useMeetingStore.setState({ busy: true, statusError: null })
  try {
    const updated = await getMeetingApi().leave()
    if (updated) applyServerMeeting(updated)
    useMeetingStore.setState({ busy: false })
    return true
  } catch (e) {
    useMeetingStore.setState({ busy: false, statusError: errorOf(e, 'meeting_state') })
    return false
  }
}

export function resetMeetingStoreForTest(): void {
  useMeetingStore.setState({ ...INITIAL })
}
