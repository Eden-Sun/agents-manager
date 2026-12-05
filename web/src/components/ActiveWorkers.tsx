import { useEffect, useId, useRef, useState } from 'react'
import { fetchActiveWorkers, type ActiveWorker, type ActiveWorkerPhase } from '../api/relayRequests'
import { useT } from '../lib/i18n'
import { useStore } from '../store/store'
import './activeWorkers.css'

const COLLAPSE_KEY = 'am-active-workers-collapsed'
const POLL_MS = 30_000
const MERGE_MS = 1000
const MINUTE_MS = 60_000
const OLD_MIN = 30
const RANK: Record<ActiveWorkerPhase, number> = { blocked: 0, running: 1, queued: 2 }

function readCollapsed(): boolean {
  try {
    return localStorage.getItem(COLLAPSE_KEY) !== '0'
  } catch {
    return true
  }
}

function writeCollapsed(v: boolean) {
  try {
    localStorage.setItem(COLLAPSE_KEY, v ? '1' : '0')
  } catch {
  }
}

function sinceOf(w: ActiveWorker): number {
  return Date.parse(w.work_started_at ?? w.created_at) || 0
}

function minutesSince(ms: number, now: number): number {
  return Math.max(0, Math.floor((now - ms) / MINUTE_MS))
}

export function ActiveWorkers({ botId }: { botId: string }) {
  const t = useT()
  const bots = useStore((s) => s.bots)
  const manager = bots.find((b) => b.id === botId)?.role === 'manager'
  const selectBot = useStore((s) => s.selectBot)
  const rev = useStore((s) => s.activeWorkersRev)
  const [loaded, setLoaded] = useState<{ botId: string; items: ActiveWorker[] } | null>(null)
  const [collapsed, setCollapsed] = useState(readCollapsed)
  const [now, setNow] = useState(() => Date.now())
  const refresh = useRef<() => void>(() => {})
  const listId = useId()

  useEffect(() => {
    if (!manager) return
    let alive = true
    let applied = 0
    let issued = 0
    let merge: ReturnType<typeof setTimeout> | undefined
    const load = () => {
      if (!alive || document.visibilityState === 'hidden') return
      const seq = ++issued
      fetchActiveWorkers(botId)
        .then((items) => {
          if (alive && seq > applied) {
            applied = seq
            setLoaded({ botId, items })
          }
        })
        .catch(() => {})
    }
    const soon = () => {
      if (merge === undefined) merge = setTimeout(() => { merge = undefined; load() }, MERGE_MS)
    }
    const onVisible = () => {
      if (document.visibilityState === 'visible') load()
    }
    refresh.current = soon
    load()
    const poll = setInterval(load, POLL_MS)
    document.addEventListener('visibilitychange', onVisible)
    return () => {
      alive = false
      clearInterval(poll)
      clearTimeout(merge)
      document.removeEventListener('visibilitychange', onVisible)
      refresh.current = () => {}
    }
  }, [botId, manager])

  useEffect(() => {
    if (rev > 0) refresh.current()
  }, [rev])

  useEffect(() => {
    if (!manager) return
    const id = setInterval(() => setNow(Date.now()), MINUTE_MS)
    return () => clearInterval(id)
  }, [manager])

  const items = loaded && loaded.botId === botId ? loaded.items : null
  if (!manager || !items || items.length === 0) return null

  const sorted = [...items].sort((a, b) => RANK[a.phase] - RANK[b.phase] || sinceOf(a) - sinceOf(b))
  const oldest = items.reduce((a, b) => (sinceOf(b) < sinceOf(a) ? b : a))
  const queued = items.filter((w) => w.phase === 'queued').length
  const blocked = items.filter((w) => w.phase === 'blocked').length
  const nameOf = (id: string) => bots.find((b) => b.id === id)?.name ?? id
  const whoOf = (w: ActiveWorker) => (w.phase === 'queued' && w.cluster !== null ? t('{name} 群集', { name: w.cluster }) : nameOf(w.to_bot_id))
  const phaseLabel = (p: ActiveWorkerPhase) => (p === 'queued' ? t('排隊中') : p === 'blocked' ? t('等回答') : t('執行中'))
  const oldestMin = minutesSince(sinceOf(oldest), now)
  const summary = [
    t('使用中 {n}', { n: items.length }),
    whoOf(oldest),
    t('{n} 分', { n: oldestMin }),
    queued > 0 ? t('排隊 {n}', { n: queued }) : null,
    blocked > 0 ? t('等回答 {n}', { n: blocked }) : null,
  ]
    .filter(Boolean)
    .join(' · ')

  return (
    <div className="active-workers">
      <button
        type="button"
        className={`aw-summary${oldestMin >= OLD_MIN ? ' aw-old' : ''}`}
        aria-expanded={!collapsed}
        aria-controls={listId}
        title={oldestMin >= OLD_MIN ? `${t('使用中的 worker')} · ${t('已超過 {n} 分鐘', { n: OLD_MIN })}` : t('使用中的 worker')}
        onClick={() => {
          const next = !collapsed
          setCollapsed(next)
          writeCollapsed(next)
        }}
      >
        <span aria-hidden="true">{collapsed ? '▸' : '▾'}</span> <span className="aw-summary-text">{summary}</span>
      </button>
      {collapsed ? null : (
        <ul className="aw-list" id={listId}>
          {sorted.map((w) => {
            const since = sinceOf(w)
            const mins = minutesSince(since, now)
            const old = mins >= OLD_MIN
            const queuedCluster = w.phase === 'queued' && w.cluster !== null
            const who = whoOf(w)
            const timeLabel = t('{n} 分', { n: mins })
            const label = [phaseLabel(w.phase), who, w.title, timeLabel, old ? t('已超過 {n} 分鐘', { n: OLD_MIN }) : null].filter(Boolean).join(' · ')
            const inner = (
              <>
                <span className={`aw-lamp aw-${w.phase}`} aria-hidden="true" />
                <span className="aw-phase">{phaseLabel(w.phase)}</span>
                <span className="aw-name">{who}</span>
                <span className="aw-title" title={w.title}>{w.title}</span>
                <span className={`aw-time${old ? ' aw-old' : ''}`}>{timeLabel}</span>
              </>
            )
            return (
              <li key={w.id} className={`aw-row aw-${w.phase}`}>
                {queuedCluster ? (
                  <div className="aw-jump aw-static" aria-label={label} title={label}>{inner}</div>
                ) : (
                  <button
                    type="button"
                    className="aw-jump"
                    aria-label={label}
                    title={t('跳到 {name} 的對話', { name: who })}
                    onClick={() => selectBot(w.to_bot_id)}
                  >
                    {inner}
                  </button>
                )}
              </li>
            )
          })}
        </ul>
      )}
    </div>
  )
}
