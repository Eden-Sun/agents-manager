import { create } from 'zustand'
import { MOCK_MODE } from '../api'
import { ApiError } from '../api/types'
import { getMeetingApi } from './api'
import { subscribeMockMeeting } from './mock'
import {
  isMeetingLive,
  meetingHadJoined,
  normalizeCaption,
  normalizeMeeting,
  openWishesCount,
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
  briefing: string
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
  sentWishIds: Record<string, true>
  sendingWishId: string | null
  dismissingWishIndex: number | null
  wishesDone: boolean
  localError: MeetingStoreError | null
  statusError: MeetingStoreError | null
  wishesError: MeetingStoreError | null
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
  sentWishIds: {},
  sendingWishId: null,
  dismissingWishIndex: null,
  wishesDone: false,
  localError: null,
  statusError: null,
  wishesError: null,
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
      if (s.wishesDone && s.sheetOpen) return { meeting: null, pendingGate: null }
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
    const stayInJoinForm =
      s.inJoinForm &&
      s.setupBotId === next.bot_id &&
      (next.state === 'briefing' ||
        next.state === 'ready' ||
        (next.state === 'failed' && !meetingHadJoined(next, sameId ? s.captions.length : 0, nextHadJoined)))
    const openOnEnd =
      sameId && isMeetingLive(s.meeting?.state) && (next.state === 'ended' || next.state === 'failed')
        ? true
        : s.sheetOpen
    const hadOpenWishes = sameId && openWishesCount(s.meeting) > 0
    const nowOpenWishes = openWishesCount(next) > 0
    const nextWishesDone = sameId ? (s.wishesDone || (hadOpenWishes && !nowOpenWishes && s.sheetOpen)) : false
    const clearRetryDraft = next.state === 'in_meeting' || next.state === 'ended'
    return {
      meeting: next,
      captions: sameId ? s.captions : [],
      lastCaptionSeq: sameId ? s.lastCaptionSeq : 0,
      hadJoined: nextHadJoined,
      hasMet: nextHasMet,
      returnedNotice: nextReturnedNotice,
      pendingGate,
      retryDraft: clearRetryDraft ? null : s.retryDraft,
      sentWishIds: sameId ? s.sentWishIds : {},
      sheetOpen: openOnEnd,
      inJoinForm: stayInJoinForm,
      wishesDone: nextWishesDone,
      localError: next.state === 'failed' && !stayInJoinForm ? null : s.localError,
      statusError: sameId && next.state === 'in_meeting' ? s.statusError : null,
      wishesError: sameId ? s.wishesError : null,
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

function triggerBriefingRequest(botId: string): void {
  void getMeetingApi().requestBriefing(botId).catch((e: unknown) => {
    const err = errorOf(e, 'briefing_failed')
    if (err.code === 'meeting_wishes_open') {
      useMeetingStore.setState({ localError: err })
      return
    }
    useMeetingStore.setState((s) =>
      s.inJoinForm && s.setupBotId === botId
        ? {
            meeting: {
              id: s.meeting?.id ?? 'briefing-failed',
              bot_id: botId,
              state: 'failed',
              participants: null,
              listen: false,
              speak: 'off',
              joined_at: null,
              alone_until: null,
              briefing: s.meeting?.briefing ?? '',
              error: { code: err.code, message: err.message },
            },
          }
        : {},
    )
  })
}

export function openMeetingSetup(botId: string, botName: string): void {
  const cur = useMeetingStore.getState()
  if (cur.meeting && (cur.meeting.state === 'ended' || cur.meeting.state === 'failed') && openWishesCount(cur.meeting) > 0) {
    useMeetingStore.setState({ sheetOpen: true, inJoinForm: false, localError: null, wishesError: null })
    return
  }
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
  if (!preservedDraft?.briefing.trim()) {
    triggerBriefingRequest(botId)
  }
}

export function retryMeetingBriefing(botId: string): void {
  useMeetingStore.setState((s) => ({
    localError: null,
    meeting: {
      id: s.meeting?.id ?? 'briefing-retry',
      bot_id: botId,
      state: 'briefing',
      participants: null,
      listen: false,
      speak: 'off',
      joined_at: null,
      alone_until: null,
      briefing: s.meeting?.briefing ?? '',
      error: null,
    },
  }))
  triggerBriefingRequest(botId)
}

export async function openPendingWishesCard(): Promise<void> {
  useMeetingStore.setState({ localError: null, inJoinForm: false, setupBotId: null, setupBotName: null, wishesError: null })
  await syncMeetingFromServer()
  useMeetingStore.setState({ sheetOpen: true })
}

export function openMeetingSheet(): void {
  useMeetingStore.setState({ sheetOpen: true, wishesError: null })
}

export function minimizeMeetingSheet(): void {
  const cur = useMeetingStore.getState()
  if (isMeetingLive(cur.meeting?.state) || openWishesCount(cur.meeting) > 0) {
    useMeetingStore.setState({ sheetOpen: false, inJoinForm: false, wishesError: null })
  } else {
    useMeetingStore.setState({ ...INITIAL })
  }
}

export function closeCompletedWishesCard(): void {
  useMeetingStore.setState({ ...INITIAL })
}

export async function joinMeetingAction(botId: string, input: JoinMeetingInput): Promise<boolean> {
  const retryDraft: MeetingRetryDraft = {
    botId,
    link: input.link,
    briefing: input.briefing,
  }
  useMeetingStore.setState({ busy: true, localError: null, statusError: null, retryDraft })
  try {
    const m = await getMeetingApi().join(botId, input)
    useMeetingStore.setState({ inJoinForm: false })
    if (m) applyServerMeeting(m)
    useMeetingStore.setState({ busy: false, sheetOpen: true, inJoinForm: false })
    return true
  } catch (e) {
    useMeetingStore.setState({ busy: false, localError: errorOf(e, '') })
    return false
  }
}

function canToggleGates(m: Meeting | null): m is Meeting {
  return Boolean(m && m.state === 'in_meeting' && !m.alone_until && (m.participants === null || m.participants === 2))
}

export async function setMeetingGates(nextListen: boolean, nextSpeak: MeetingSpeakMode): Promise<void> {
  const cur = useMeetingStore.getState()
  const m = cur.meeting
  if (!canToggleGates(m)) return
  useMeetingStore.setState({ pendingGate: { listen: nextListen, speak: nextSpeak }, localError: null, statusError: null })
  try {
    const updated = await getMeetingApi().setGates(nextListen, nextSpeak)
    if (updated) applyServerMeeting(updated)
  } catch (e) {
    useMeetingStore.setState({ pendingGate: null, statusError: errorOf(e, 'meeting_state') })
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

export async function dismissSingleMeetingWish(index: number): Promise<boolean> {
  const cur = useMeetingStore.getState()
  const m = cur.meeting
  if (!m) return false
  useMeetingStore.setState({ dismissingWishIndex: index, wishesError: null })
  try {
    const updated = await getMeetingApi().markWishesHandled(m.id, index)
    if (updated) {
      applyServerMeeting(updated)
      const remaining = openWishesCount(updated)
      useMeetingStore.setState({
        dismissingWishIndex: null,
        wishesDone: remaining === 0,
      })
    } else {
      const nextHandled = Array.from(new Set([...(m.wishes_handled ?? []), index])).sort((a, b) => a - b)
      const nextMeeting: Meeting = { ...m, wishes_handled: nextHandled }
      const remaining = openWishesCount(nextMeeting)
      useMeetingStore.setState({
        meeting: nextMeeting,
        dismissingWishIndex: null,
        wishesDone: remaining === 0,
      })
    }
    return true
  } catch (e) {
    useMeetingStore.setState({ dismissingWishIndex: null, wishesError: errorOf(e, 'meeting_state') })
    return false
  }
}

export async function markAllMeetingWishesHandled(): Promise<boolean> {
  const cur = useMeetingStore.getState()
  const m = cur.meeting
  const hasOpen = openWishesCount(m) > 0
  if (!m || !hasOpen) {
    useMeetingStore.setState({ ...INITIAL })
    return true
  }
  useMeetingStore.setState({ busy: true, wishesError: null })
  try {
    const updated = await getMeetingApi().markWishesHandled(m.id)
    if (updated) {
      applyServerMeeting(updated)
    } else {
      useMeetingStore.setState({ meeting: { ...m, wishes: [], wishes_handled: [] } })
    }
    useMeetingStore.setState({ busy: false, wishesDone: true })
    return true
  } catch (e) {
    useMeetingStore.setState({ busy: false, wishesError: errorOf(e, 'meeting_state') })
    return false
  }
}

export async function sendMeetingWishToBot(
  wishId: string,
  wishIndex: number,
  text: string,
  sendPrompt: (botId: string, text: string) => Promise<boolean>,
): Promise<{ ok: boolean; error?: MeetingStoreError }> {
  const cur = useMeetingStore.getState()
  const m = cur.meeting
  const trimmed = text.trim()
  if (!m || !trimmed) return { ok: false }
  useMeetingStore.setState({ sendingWishId: wishId, wishesError: null })
  try {
    const ok = await sendPrompt(m.bot_id, trimmed)
    if (!ok) {
      useMeetingStore.setState({ sendingWishId: null })
      return { ok: false }
    }
    const nextSent = { ...useMeetingStore.getState().sentWishIds, [wishId]: true as const }
    useMeetingStore.setState({ sentWishIds: nextSent })
    try {
      const updated = await getMeetingApi().markWishesHandled(m.id, wishIndex)
      if (updated) {
        applyServerMeeting(updated)
        const remaining = openWishesCount(updated)
        useMeetingStore.setState({
          sendingWishId: null,
          wishesDone: remaining === 0,
        })
      } else {
        const latest = useMeetingStore.getState().meeting ?? m
        const nextHandled = Array.from(new Set([...(latest.wishes_handled ?? []), wishIndex])).sort((a, b) => a - b)
        const nextMeeting: Meeting = { ...latest, wishes_handled: nextHandled }
        const remaining = openWishesCount(nextMeeting)
        useMeetingStore.setState({
          meeting: nextMeeting,
          sendingWishId: null,
          wishesDone: remaining === 0,
        })
      }
    } catch (e) {
      const err = errorOf(e, 'meeting_state')
      useMeetingStore.setState({ sendingWishId: null, wishesError: err })
      return { ok: true, error: err }
    }
    return { ok: true }
  } catch (e) {
    useMeetingStore.setState({ sendingWishId: null })
    return { ok: false, error: errorOf(e, '') }
  }
}

export function resetMeetingStoreForTest(): void {
  useMeetingStore.setState({ ...INITIAL })
}
