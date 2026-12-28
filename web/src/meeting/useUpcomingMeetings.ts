import { useEffect, useRef, useState } from 'react'
import { pollGateOpen, usePollWhileVisible } from '../hooks/usePollWhileVisible'
import { MOCK_MODE, rawTransport } from '../api'
import { sameZonedDay, useUserTimeZone } from '../lib/userTime'
import type { MeetingRoleId } from './types'

export interface UpcomingItem {
  id: string
  title: string
  start: string
  end: string
  guest: boolean
  auto: boolean
  role?: MeetingRoleId
  failure?: string
}

export interface UpcomingSchedule {
  meetings: UpcomingItem[] | null
  valid_until?: string
}

export interface UpcomingApi {
  get: (botId: string) => Promise<UpcomingSchedule>
  update: (botId: string, itemId: string, body: { auto: boolean; role: MeetingRoleId }) => Promise<void>
}

function makeDemo(): UpcomingSchedule {
  const at = (minutes: number) => new Date(Date.now() + minutes * 60000).toISOString()
  return {
    meetings: [
      { id: '0', title: 'Q4 Cross-Team Architecture & Release Readiness Review', start: at(-5), end: at(40), guest: true, auto: false, role: 'a' },
      { id: '1', title: 'Planning', start: at(20), end: at(65), guest: false, auto: false, role: 'a' },
      { id: '2', title: 'Design Sync', start: at(180), end: at(225), guest: true, auto: true, role: 'b' },
    ],
  }
}

let mockSchedule: UpcomingSchedule | null = null

function getMockSchedule(): UpcomingSchedule {
  mockSchedule ??= makeDemo()
  return {
    ...mockSchedule,
    meetings: mockSchedule.meetings ? mockSchedule.meetings.map((m) => ({ ...m })) : null,
  }
}

const mockUpcomingApi: UpcomingApi = {
  async get() {
    return getMockSchedule()
  },
  async update(_botId, itemId, body) {
    const cur = getMockSchedule()
    if (!cur.meetings) return
    mockSchedule = {
      ...cur,
      meetings: cur.meetings.map((m) => (m.id === itemId ? { ...m, auto: body.auto, role: body.role, failure: undefined } : m)),
    }
  },
}

const httpUpcomingApi: UpcomingApi = {
  async get(botId) {
    return (await rawTransport.request('GET', `/bots/${encodeURIComponent(botId)}/meeting/upcoming`)) as UpcomingSchedule
  },
  async update(botId, itemId, body) {
    await rawTransport.request('PUT', `/bots/${encodeURIComponent(botId)}/meeting/upcoming/${encodeURIComponent(itemId)}`, body)
  },
}

let activeUpcomingApi: UpcomingApi = MOCK_MODE ? mockUpcomingApi : httpUpcomingApi

export function setUpcomingApiForTest(api: UpcomingApi | null): void {
  activeUpcomingApi = api ?? (MOCK_MODE ? mockUpcomingApi : httpUpcomingApi)
}

export function resetMockUpcomingForTest(): void {
  mockSchedule = null
}

export function isMeetingForToday(item: Pick<UpcomingItem, 'start' | 'end'>, now: number, zone: string): boolean {
  const start = Date.parse(item.start)
  const end = Date.parse(item.end)
  if (!(end > now)) return false
  return start <= now || sameZonedDay(start, now, zone)
}

export function useUpcomingMeetings(botId: string) {
  const zone = useUserTimeZone()
  const [schedule, setSchedule] = useState<UpcomingSchedule>(() => (MOCK_MODE && activeUpcomingApi === mockUpcomingApi ? getMockSchedule() : { meetings: null }))
  const [loaded, setLoaded] = useState(() => MOCK_MODE && activeUpcomingApi === mockUpcomingApi)
  const [now, setNow] = useState(Date.now)
  const [saving, setSaving] = useState('')
  const [error, setError] = useState(false)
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
    const changed = (e: Event) => {
      if ((e as CustomEvent).detail === botId && pollGateOpen(true)) void refresh()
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

  const update = async (item: UpcomingItem, nextAuto: boolean, nextRole: MeetingRoleId): Promise<boolean> => {
    setSaving(item.id)
    setError(false)
    try {
      await activeUpcomingApi.update(botId, item.id, { auto: nextAuto, role: nextRole })
      setSchedule((prev) =>
        prev.meetings
          ? { ...prev, meetings: prev.meetings.map((m) => (m.id === item.id ? { ...m, auto: nextAuto, role: nextRole, failure: undefined } : m)) }
          : prev,
      )
      window.dispatchEvent(new CustomEvent('meeting-upcoming', { detail: botId }))
      return true
    } catch {
      setError(true)
      return false
    } finally {
      setSaving('')
    }
  }

  const expired = Boolean(schedule?.valid_until && Date.parse(schedule.valid_until) <= now)
  const items = expired || !Array.isArray(schedule?.meetings) ? null : schedule.meetings.filter((m) => isMeetingForToday(m, now, zone))

  return { items, loaded, now, saving, error, update }
}
