import { useEffect, useRef, useState } from 'react'
import { pollGateOpen, usePollWhileVisible } from '../hooks/usePollWhileVisible'
import { MOCK_MODE, rawTransport } from '../api'
import { fmtTime, sameZonedDay, useUserTimeZone } from '../lib/userTime'
import type { MeetingRoleId } from './types'

export interface UpcomingItem {
  id: string
  title: string
  start: string
  end: string
  guest: boolean
  auto: boolean
  role?: MeetingRoleId
  auto_bot_id?: string
  failure?: string
  silent?: boolean
  skipped?: boolean
  join_at?: string
}

export interface UpcomingSchedule {
  meetings: UpcomingItem[] | null
  valid_until?: string
  replaced_bot_id?: string
}

export interface UpcomingChange {
  auto?: boolean
  role?: MeetingRoleId
  silent?: boolean
  skipped?: boolean
}

export interface UpcomingApi {
  get: (botId: string) => Promise<UpcomingSchedule>
  update: (botId: string, itemId: string, body: UpcomingChange) => Promise<UpcomingSchedule | void>
}

function makeDemo(): UpcomingSchedule {
  const at = (minutes: number) => new Date(Date.now() + minutes * 60000).toISOString()
  return {
    meetings: [
      { id: '0', title: 'Q4 Cross-Team Architecture & Release Readiness Review', start: at(-5), end: at(40), guest: true, auto: false, role: 'a' },
      { id: '1', title: 'Planning', start: at(20), end: at(65), guest: false, auto: false, role: 'a' },
      { id: '3', title: 'Weekly Retro', start: at(25), end: at(55), guest: true, auto: false, role: 'a' },
      { id: '2', title: 'Design Sync', start: at(180), end: at(225), guest: true, auto: true, role: 'b' },
    ],
  }
}

let mockSchedule: UpcomingSchedule | null = null
let mockTicks = new Map<string, { auto: boolean; role: MeetingRoleId; silent?: boolean }>()
let mockOwners = new Map<string, string>()
let mockSkipped = new Set<string>()

function seedMockOwners(): void {
  mockOwners = new Map([['2', '*']])
}

function getMockSchedule(botId: string): UpcomingSchedule {
  mockSchedule ??= makeDemo()
  if (mockOwners.size === 0) seedMockOwners()
  const base = mockSchedule.meetings ?? []
  return {
    meetings: base.map((m) => {
      const tick = mockTicks.get(`${botId}/${m.id}`)
      const owner = mockOwners.get(m.id)
      const auto = tick ? tick.auto : owner === '*' || owner === botId
      const autoBotId =
        !auto && owner && owner !== '*' && owner !== botId && mockTicks.get(`${owner}/${m.id}`)?.auto ? owner : undefined
      const joinAt = new Date(Date.parse(m.start) - 5 * 60000).toISOString()
      const skipped = mockSkipped.has(m.id)
      return { ...m, auto, role: tick?.role ?? m.role, auto_bot_id: autoBotId, failure: undefined, silent: tick?.silent, skipped, join_at: joinAt }
    }),
  }
}

const mockUpcomingApi: UpcomingApi = {
  async get(botId) {
    return getMockSchedule(botId)
  },
  async update(botId, itemId, body) {
    getMockSchedule(botId)
    let replacedBotId: string | undefined
    if (body.skipped !== undefined) {
      if (body.skipped) {
        mockSkipped.add(itemId)
        mockOwners.delete(itemId)
        for (const [key, tick] of mockTicks) {
          if (key.endsWith(`/${itemId}`)) mockTicks.set(key, { ...tick, auto: false, silent: false })
        }
      } else mockSkipped.delete(itemId)
      return getMockSchedule(botId)
    }
    if (body.auto && mockSkipped.has(itemId)) throw new Error('meeting_state')
    if (body.auto) {
      const prev = mockOwners.get(itemId)
      if (prev && prev !== '*' && prev !== botId && mockTicks.get(`${prev}/${itemId}`)?.auto) {
        const prevTick = mockTicks.get(`${prev}/${itemId}`)!
        mockTicks.set(`${prev}/${itemId}`, { ...prevTick, auto: false })
        replacedBotId = prev
      }
      mockOwners.set(itemId, botId)
    } else if (mockOwners.get(itemId) === botId) {
      mockOwners.delete(itemId)
    }
    mockTicks.set(`${botId}/${itemId}`, { auto: body.auto ?? false, role: body.role ?? 'a', ...(body.silent ? { silent: true } : {}) })
    const schedule = getMockSchedule(botId)
    return replacedBotId ? { ...schedule, replaced_bot_id: replacedBotId } : schedule
  },
}

const httpUpcomingApi: UpcomingApi = {
  async get(botId) {
    return (await rawTransport.request('GET', `/bots/${encodeURIComponent(botId)}/meeting/upcoming`)) as UpcomingSchedule
  },
  async update(botId, itemId, body) {
    return (await rawTransport.request('PUT', `/bots/${encodeURIComponent(botId)}/meeting/upcoming/${encodeURIComponent(itemId)}`, body)) as UpcomingSchedule
  },
}

let activeUpcomingApi: UpcomingApi = MOCK_MODE ? mockUpcomingApi : httpUpcomingApi

export function setUpcomingApiForTest(api: UpcomingApi | null): void {
  activeUpcomingApi = api ?? (MOCK_MODE ? mockUpcomingApi : httpUpcomingApi)
}

export function resetMockUpcomingForTest(): void {
  mockSchedule = null
  mockTicks = new Map()
  mockOwners = new Map()
  mockSkipped = new Set()
}

export function joinTime(item: Pick<UpcomingItem, 'join_at'>): string {
  return item.join_at ? fmtTime(new Date(item.join_at), { hour: '2-digit', minute: '2-digit', hour12: false }) : ''
}

export function isMeetingForToday(item: Pick<UpcomingItem, 'start' | 'end'>, now: number, zone: string): boolean {
  const start = Date.parse(item.start)
  const end = Date.parse(item.end)
  if (!(end > now)) return false
  return start <= now || sameZonedDay(start, now, zone)
}

export function useUpcomingMeetings(botId: string) {
  const zone = useUserTimeZone()
  const [schedule, setSchedule] = useState<UpcomingSchedule>(() => (MOCK_MODE && activeUpcomingApi === mockUpcomingApi ? getMockSchedule(botId) : { meetings: null }))
  const [loaded, setLoaded] = useState(() => MOCK_MODE && activeUpcomingApi === mockUpcomingApi)
  const [now, setNow] = useState(Date.now)
  const [saving, setSaving] = useState('')
  const [error, setError] = useState(false)
  const [replacedBotId, setReplacedBotId] = useState<string | undefined>(undefined)
  const refreshRef = useRef<() => Promise<void>>(async () => {})
  usePollWhileVisible(() => refreshRef.current(), 60000, { onlineOnly: true, inFlightGuard: true })

  useEffect(() => {
    let generation = 0
    const refresh = async () => {
      const token = ++generation
      try {
        const res = await activeUpcomingApi.get(botId)
        if (token === generation) {
          setSchedule(res && typeof res === 'object' ? res : { meetings: null })
          setLoaded(true)
          setNow(Date.now())
        }
      } catch {
        if (token === generation) {
          setSchedule({ meetings: null })
          setLoaded(true)
        }
      }
    }
    const changed = () => {
      if (pollGateOpen(true)) void refresh()
    }
    refreshRef.current = refresh
    if (pollGateOpen(true)) void refresh()
    const clock = window.setInterval(() => setNow(Date.now()), 15000)
    window.addEventListener('meeting-upcoming', changed)
    return () => {
      generation++
      window.clearInterval(clock)
      window.removeEventListener('meeting-upcoming', changed)
    }
  }, [botId])

  const save = async (item: UpcomingItem, body: UpcomingChange): Promise<{ ok: boolean; replacedBotId?: string }> => {
    setSaving(item.id)
    setError(false)
    setReplacedBotId(undefined)
    try {
      const res = await activeUpcomingApi.update(botId, item.id, body)
      let replaced: string | undefined
      if (res && Array.isArray(res.meetings)) {
        setSchedule(res)
        replaced = res.replaced_bot_id
      } else {
        setSchedule((prev) =>
          prev.meetings
            ? { ...prev, meetings: prev.meetings.map((m) => (m.id === item.id
              ? { ...m, auto: body.skipped ? false : body.auto ?? m.auto, role: body.role ?? m.role, skipped: body.skipped ?? m.skipped, failure: undefined }
              : m)) }
            : prev,
        )
        replaced = res?.replaced_bot_id ?? (body.auto ? item.auto_bot_id : undefined)
      }
      if (replaced) setReplacedBotId(replaced)
      window.dispatchEvent(new CustomEvent('meeting-upcoming', { detail: botId }))
      return { ok: true, replacedBotId: replaced }
    } catch {
      setError(true)
      void refreshRef.current()
      return { ok: false }
    } finally {
      setSaving('')
    }
  }

  const update = (item: UpcomingItem, nextAuto: boolean, nextRole: MeetingRoleId, silent = false) =>
    save(item, { auto: nextAuto, role: nextRole, ...(silent ? { silent: true } : {}) })
  const skip = (item: UpcomingItem, skipped: boolean) => save(item, { skipped })

  const expired = Boolean(schedule?.valid_until && Date.parse(schedule.valid_until) <= now)
  const items = expired || !Array.isArray(schedule?.meetings) ? null : schedule.meetings.filter((m) => isMeetingForToday(m, now, zone))

  return { items, loaded, now, saving, error, update, skip, replacedBotId }
}
