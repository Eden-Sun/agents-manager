import { useEffect, useState } from 'react'
import { MOCK_MODE, rawTransport } from '../api'
import { useT } from '../lib/i18n'
import { fmtTime, useUserTimeZone } from '../lib/userTime'
import { useStore } from '../store/store'
import { meetingCodeMessage } from './copy'
import { projectLead, useMeetingEntry } from './entry'
import './meeting.css'

interface Item {
  id: string
  title: string
  start: string
  end: string
  guest: boolean
  auto: boolean
  failure?: string
}

interface Schedule {
  meetings: Item[] | null
  valid_until?: string
}

function demo(): Schedule {
  const at = (minutes: number) => new Date(Date.now() + minutes * 60000).toISOString()
  return { meetings: ['Review', 'Planning', 'Design'].map((title, i) => ({
    id: String(i), title, start: at(i * 10), end: at(45), guest: i !== 1, auto: i !== 1,
    failure: i === 0 ? 'call_busy' : undefined,
  })) }
}

export function UpcomingMeetings({ botId }: { botId: string }) {
  const project = useMeetingEntry(s => s.project)
  const lead = useStore(s => projectLead(s.projects.find(p => p.id === project), s.bots)?.id)
  return lead === botId ? <Card key={botId} botId={botId} /> : null
}

function Card({ botId }: { botId: string }) {
  const t = useT()
  useUserTimeZone()
  const name = useMeetingEntry(s => s.name)
  const path = `/bots/${encodeURIComponent(botId)}/meeting/upcoming`
  const [schedule, setSchedule] = useState<Schedule>(() => MOCK_MODE ? demo() : { meetings: null })
  const [now, setNow] = useState(Date.now)
  const [saving, setSaving] = useState('')
  const [error, setError] = useState(false)
  useEffect(() => {
    let generation = 0
    const refresh = async () => {
      if (MOCK_MODE) return
      const token = ++generation
      try {
        const res = await rawTransport.request('GET', path) as Schedule
        if (token === generation) {
          setSchedule(res)
          setNow(Date.now())
        }
      } catch {
        if (token === generation) setSchedule({ meetings: null })
      }
    }
    const changed = (e: Event) => {
      if ((e as CustomEvent).detail === botId) void refresh()
    }
    void refresh()
    const clock = window.setInterval(() => setNow(Date.now()), 15000)
    const poll = window.setInterval(refresh, 60000)
    window.addEventListener('meeting-upcoming', changed)
    return () => {
      generation++
      window.clearInterval(clock)
      window.clearInterval(poll)
      window.removeEventListener('meeting-upcoming', changed)
    }
  }, [botId, path])
  const toggle = async (item: Item) => {
    setSaving(item.id)
    setError(false)
    try {
      if (MOCK_MODE) {
        setSchedule({ meetings: schedule.meetings!.map(m => m === item ? { ...m, auto: !m.auto, failure: undefined } : m) })
      } else {
        await rawTransport.request('PUT', path + '/' + encodeURIComponent(item.id), { auto: !item.auto })
        window.dispatchEvent(new CustomEvent('meeting-upcoming', { detail: botId }))
      }
    } catch {
      setError(true)
    } finally {
      setSaving('')
    }
  }
  if (schedule.valid_until && Date.parse(schedule.valid_until) <= now) return null
  const rows = schedule.meetings?.filter(m => Date.parse(m.start) <= now + 1800000 && Date.parse(m.end) > now)
  if (!rows?.length) return null
  return <div className="upcoming-meetings">
    {rows.slice(0, 3).map(item => {
      const time = fmtTime(new Date(item.start), { hour: '2-digit', minute: '2-digit', hour12: false })
      const reason = item.failure && meetingCodeMessage(item.failure, t, name, true)
      return <label key={item.id}>
        <time dateTime={item.start}>{time}</time>
        <span title={item.title}>{item.title}</span>
        <span className="upcoming-choice">
          <input type="checkbox" checked={item.auto} disabled={!!saving} onChange={() => void toggle(item)} />
          {item.auto ? t('{time} 自動加入', { time }) : t('自動加入')}
        </span>
        {!item.guest && <small>{t('訪客連結還沒開，請先到會議裡打開')}</small>}
        {reason && <small>{reason}</small>}
      </label>
    })}
    {rows.length > 3 && <span>{t('另有 {n} 場會議', { n: rows.length - 3 })}</span>}
    {error && <small role="alert">{t('無法更新自動加入設定')}</small>}
  </div>
}
