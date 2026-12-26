import { useEffect, useId, useRef, useState } from 'react'
import { fetchActiveWorkers, type ActiveWorker, type ActiveWorkerPhase } from '../api/relayRequests'
import { useAgyWaiting } from '../hooks/useAgyWaiting'
import { backgroundDetail, backgroundSinceAge, backgroundStuckDetail, cronLabel } from '../lib/backgroundJobs'
import { backgroundGroupOf, type BackgroundGroup } from '../lib/activeWorkersBackground'
import { useT } from '../lib/i18n'
import { useStore } from '../store/store'
import './activeWorkers.css'

const COLLAPSE_KEY = 'am-active-workers-collapsed'
const POLL_MS = 30_000
const MERGE_MS = 1000
const MINUTE_MS = 60_000
const OLD_MIN = 30
const STUCK_MIN = 60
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

export function ActiveWorkers({ botId, countsFirst = false }: { botId: string; countsFirst?: boolean }) {
  const t = useT()
  const bots = useStore((s) => s.bots)
  const runs = useStore((s) => s.runs)
  const ownKind = bots.find((b) => b.id === botId)?.kind ?? 'claude'
  const selectBot = useStore((s) => s.selectBot)
  const rev = useStore((s) => s.activeWorkersRev)
  const waiting = useAgyWaiting(botId)
  const [loaded, setLoaded] = useState<{ botId: string; items: ActiveWorker[] } | null>(null)
  const [collapsed, setCollapsed] = useState(readCollapsed)
  const [now, setNow] = useState(() => Date.now())
  const refresh = useRef<() => void>(() => {})
  const listId = useId()

  useEffect(() => {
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
  }, [botId])

  useEffect(() => {
    if (rev > 0) refresh.current()
  }, [rev])

  useEffect(() => {
    const id = setInterval(() => setNow(Date.now()), MINUTE_MS)
    return () => clearInterval(id)
  }, [])

  const items = loaded && loaded.botId === botId ? loaded.items : []
  const own: BackgroundGroup | null = waiting ? null : backgroundGroupOf(runs[botId])
  if (items.length === 0 && !own) return null

  interface Block { key: string; primary: ActiveWorker; subs: ActiveWorker[]; bg: BackgroundGroup | null; clusterRow: boolean }
  const byRankSince = (a: ActiveWorker, b: ActiveWorker) => RANK[a.phase] - RANK[b.phase] || sinceOf(a) - sinceOf(b)
  const blocks: Block[] = []
  const byBot = new Map<string, Block>()
  for (const w of items) {
    const clusterRow = w.phase === 'queued' && w.cluster !== null
    if (clusterRow) {
      blocks.push({ key: w.id, primary: w, subs: [], bg: null, clusterRow: true })
      continue
    }
    let block = byBot.get(w.to_bot_id)
    if (!block) {
      block = { key: w.to_bot_id, primary: w, subs: [], bg: backgroundGroupOf(runs[w.to_bot_id]), clusterRow: false }
      byBot.set(w.to_bot_id, block)
      blocks.push(block)
      continue
    }
    const all = [block.primary, ...block.subs, w].sort(byRankSince)
    block.primary = all[0]
    block.subs = all.slice(1).sort((a, b) => sinceOf(a) - sinceOf(b))
  }
  const sorted = [...blocks].sort((a, b) => byRankSince(a.primary, b.primary))
  const oldest = items.length > 0 ? items.reduce((a, b) => (sinceOf(b) < sinceOf(a) ? b : a)) : null
  const queued = items.filter((w) => w.phase === 'queued').length
  const blocked = items.filter((w) => w.phase === 'blocked').length
  const botBlocks = blocks.filter((b) => !b.clusterRow)
  const bgBotIds = new Set(botBlocks.map((b) => b.primary.to_bot_id))
  const bgTotal = (own?.n ?? 0) + [...bgBotIds].reduce((sum, id) => sum + (backgroundGroupOf(runs[id])?.n ?? 0), 0)
  const nameOf = (id: string) => bots.find((b) => b.id === id)?.name ?? id
  const whoOf = (w: ActiveWorker) => (w.phase === 'queued' && w.cluster !== null ? t('{name} 群集', { name: w.cluster }) : nameOf(w.to_bot_id))
  const phaseLabel = (p: ActiveWorkerPhase) => (p === 'queued' ? t('排隊中') : p === 'blocked' ? t('等回答') : t('執行中'))
  const ownSinceMin = own?.since ? minutesSince(Date.parse(own.since), now) : null
  const oldestMin = oldest ? minutesSince(sinceOf(oldest), now) : null
  const blockSince = (b: (typeof blocks)[number]) => Math.min(sinceOf(b.primary), ...b.subs.map(sinceOf))
  const oldestBotBlock = botBlocks.length > 0 ? botBlocks.reduce((a, b) => (blockSince(b) < blockSince(a) ? b : a)) : null
  const summaryWho = oldestBotBlock ? whoOf(oldestBotBlock.primary) : oldest ? whoOf(oldest) : null
  const summaryMin = oldestBotBlock ? minutesSince(blockSince(oldestBotBlock), now) : oldestMin
  const summaryOld = (oldestMin !== null && oldestMin >= OLD_MIN) || (ownSinceMin !== null && ownSinceMin >= OLD_MIN)
  const oldestAge = t('{n} 分', { n: summaryMin ?? 0 })
  const countParts = [
    botBlocks.length > 0 && queued > 0 ? t('排隊 {n}', { n: queued }) : null,
    blocked > 0 ? t('等回答 {n}', { n: blocked }) : null,
    bgTotal > 0 ? t('背景 {n}', { n: bgTotal }) : null,
  ]
  const summary = (oldest
    ? [
        botBlocks.length > 0 ? t('使用中 {n}', { n: botBlocks.length }) : t('排隊 {n}', { n: queued }),
        ...(countsFirst ? [...countParts, oldestAge, summaryWho] : [summaryWho, oldestAge, ...countParts]),
      ]
    : [
        t('背景 {n} 件', { n: own?.n ?? 0 }),
        ownSinceMin !== null ? t('{n} 分', { n: ownSinceMin }) : null,
      ]
  )
    .filter(Boolean)
    .join(' · ')

  const viaOf = (w: ActiveWorker) => (w.origin_from_bot_id !== null && w.from_bot_id !== botId ? t('經 {name} 轉派', { name: nameOf(w.from_bot_id) }) : null)
  const taskList = (group: BackgroundGroup, withAge: boolean) => {
    const age = backgroundSinceAge(group.since, now)
    return group.tasks.length === 0 ? null : (
      <ul className="aw-bg-list">
        {group.tasks.map((task, i) => (
          <li key={i} className="aw-bg-task" title={task}>
            <span className="aw-bg-tag">{t('背景')}</span>
            <span className="aw-bg-desc">{task}</span>
            {withAge && age && i === 0 ? <span className="aw-time">{age}</span> : null}
          </li>
        ))}
      </ul>
    )
  }

  const ownAge = own ? backgroundSinceAge(own.since, now) : null
  const ownOld = ownSinceMin !== null && ownSinceMin >= STUCK_MIN
  const ownCron = cronLabel(runs[botId])

  return (
    <div className="active-workers">
      <button
        type="button"
        className={`aw-summary${summaryOld ? ' aw-old' : ''}`}
        aria-expanded={!collapsed}
        aria-controls={listId}
        title={summaryOld ? `${t('使用中的 worker')} · ${t('已超過 {n} 分鐘', { n: OLD_MIN })}` : t('使用中的 worker')}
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
          {sorted.map((block) => {
            const w = block.primary
            const bg = block.bg
            const since = sinceOf(w)
            const mins = minutesSince(since, now)
            const old = mins >= OLD_MIN
            const queuedCluster = block.clusterRow
            const who = whoOf(w)
            const timeLabel = t('{n} 分', { n: mins })
            const via = viaOf(w)
            const subLabel = (q: ActiveWorker) => {
              const qmins = minutesSince(sinceOf(q), now)
              return [phaseLabel(q.phase), viaOf(q), q.title, t('{n} 分', { n: qmins }), qmins >= OLD_MIN ? t('已超過 {n} 分鐘', { n: OLD_MIN }) : null].filter(Boolean).join(' ')
            }
            const label = [phaseLabel(w.phase), who, via, w.title, timeLabel, old ? t('已超過 {n} 分鐘', { n: OLD_MIN }) : null, ...block.subs.map(subLabel)].filter(Boolean).join(' · ')
            const inner = (
              <>
                <span className="aw-main">
                  <span className={`aw-lamp aw-${w.phase}`} aria-hidden="true" />
                  <span className="aw-phase">{phaseLabel(w.phase)}</span>
                  <span className="aw-name">{who}</span>
                  {via ? <span className="aw-via">{via}</span> : null}
                  <span className="aw-title" title={w.title}>{w.title}</span>
                  {bg ? <span className={`aw-bgbadge${bg.stuck ? ' aw-stuck' : ''}`}>{t('背景 {n}', { n: bg.n })}</span> : null}
                  <span className={`aw-time${old ? ' aw-old' : ''}`}>{timeLabel}</span>
                </span>
                {block.subs.map((q) => {
                  const qmins = minutesSince(sinceOf(q), now)
                  const qvia = viaOf(q)
                  return (
                    <span className="aw-sub" key={q.id}>
                      <span className="aw-sub-tag">{phaseLabel(q.phase)}</span>
                      {qvia ? <span className="aw-via">{qvia}</span> : null}
                      <span className="aw-sub-title" title={q.title}>{q.title}</span>
                      <span className={`aw-time${qmins >= OLD_MIN ? ' aw-old' : ''}`}>{t('{n} 分', { n: qmins })}</span>
                    </span>
                  )
                })}
              </>
            )
            return (
              <li key={block.key} className={`aw-row aw-${w.phase}`}>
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
                {bg ? taskList(bg, true) : null}
              </li>
            )
          })}
          {own ? (
            <li key="own-background" className={`aw-row aw-bg${own.stuck ? ' aw-stuck' : ''}`}>
              <div
                className="aw-jump aw-static"
                aria-label={[t('背景'), nameOf(botId), t('{n} 件', { n: own.n }), ownAge, own.stuck ? t('可能卡住') : null].filter(Boolean).join(' · ')}
                title={[own.stuck ? backgroundStuckDetail(ownAge ?? t('超過 1 小時'), false) : backgroundDetail(ownKind, own.n), ownCron].filter(Boolean).join(' ')}
              >
                <span className="aw-main">
                  <span className="aw-lamp aw-bg" aria-hidden="true" />
                  <span className="aw-phase">{t('背景')}</span>
                  <span className="aw-name">{nameOf(botId)}</span>
                  <span className="aw-title">{own.stuck ? t('可能卡住') : t('{n} 件', { n: own.n })}</span>
                  {ownAge ? <span className={`aw-time${ownOld ? ' aw-old' : ''}`}>{ownAge}</span> : null}
                </span>
              </div>
              {taskList(own, false)}
            </li>
          ) : null}
        </ul>
      )}
    </div>
  )
}
