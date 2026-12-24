import { useEffect, useState } from 'react'
import { fetchLostBots, resumeBot, type LostBot, type LostHost } from '../api/lostBots'
import { useT } from '../lib/i18n'
import { defaultPicked, isSkipped, restartSequentially, skipWave, type RestartOutcome } from '../lib/lostBots'
import { useStore, type StoreState } from '../store/store'
import { Modal } from './Modal'
import './hostBackBanner.css'

const REFETCH_DEBOUNCE_MS = 600

function isActive(s: StoreState, botId: string): boolean {
  const state = s.runs[botId]?.state
  return state === 'starting' || state === 'running' || state === 'stopping'
}

function changeKey(s: StoreState): string {
  const hosts = s.hosts.filter((h) => h.connected).map((h) => h.name)
  const bots = s.bots.filter((b) => isActive(s, b.id)).map((b) => b.id)
  return `${s.ready}|${s.connected}|${hosts.join(',')}|${bots.join(',')}`
}

interface Session {
  host: string
  bots: LostBot[]
  picked: Set<string>
  results: Record<string, RestartOutcome>
  running: boolean
  open: boolean
}

export function HostBackBanner() {
  const t = useT()
  const key = useStore(changeKey)
  const ready = useStore((s) => s.ready)
  const hosts = useStore((s) => s.hosts)
  const runs = useStore((s) => s.runs)
  const [waves, setWaves] = useState<LostHost[]>([])
  const [session, setSession] = useState<Session | null>(null)
  const [, setSkipTick] = useState(0)

  useEffect(() => {
    if (!ready) return
    let stale = false
    const timer = setTimeout(() => {
      fetchLostBots().then(
        (next) => {
          if (!stale) setWaves(next)
        },
        (e: unknown) => console.warn('lost-bots read failed', e),
      )
    }, REFETCH_DEBOUNCE_MS)
    return () => {
      stale = true
      clearTimeout(timer)
    }
  }, [key, ready])

  const stillDown = (botId: string) => {
    const state = runs[botId]?.state
    return state !== 'starting' && state !== 'running' && state !== 'stopping'
  }
  const online = (host: string) => host === 'local' || hosts.some((h) => h.name === host && h.connected)
  const offered = waves
    .filter((w) => w.connected && online(w.host) && w.host !== session?.host)
    .map((w) => ({ ...w, bots: w.bots.filter((b) => stillDown(b.bot_id)) }))
    .filter((w) => w.bots.length > 0 && !isSkipped(w))

  const listed = session ? session.bots.filter((b) => session.results[b.bot_id] || stillDown(b.bot_id)) : []
  const chosen = listed.filter((b) => session?.picked.has(b.bot_id) && session.results[b.bot_id]?.state !== 'ok')

  const open = (wave: LostHost) => setSession({ host: wave.host, bots: wave.bots, picked: defaultPicked(wave.bots), results: {}, running: false, open: true })
  const patch = (change: (s: Session) => Partial<Session>) => setSession((s) => (s ? { ...s, ...change(s) } : s))
  const pick = (ids: string[]) => patch(() => ({ picked: new Set(ids) }))

  const restart = async () => {
    const ids = chosen.map((b) => b.bot_id)
    patch(() => ({ running: true }))
    await restartSequentially(ids, resumeBot, (id, outcome) => patch((s) => ({ results: { ...s.results, [id]: outcome } })))
    patch(() => ({ running: false }))
  }

  const outcomes = Object.values(session?.results ?? {})
  const done = outcomes.filter((o) => o.state === 'ok' || o.state === 'failed').length
  const failed = outcomes.filter((o) => o.state === 'failed').length

  const projects = [...new Map(listed.map((b) => [b.project_id, b.project_label])).entries()]

  const outcomeText = (o: RestartOutcome) =>
    o.state === 'failed' ? t('失敗：{reason}', { reason: o.reason }) : o.state === 'queued' ? t('等待中') : o.state === 'starting' ? t('啟動中…') : t('成功')

  return (
    <>
      {offered.map((w) => (
        <div key={w.host} className="host-back" role="status">
          <strong>{t('{host} 重新連線，{n} 顆 bot 沒在跑', { host: w.host === 'local' ? t('本機') : w.host, n: w.bots.length })}</strong>
          <button type="button" className="btn primary" disabled={session?.running} onClick={() => open(w)}>
            {t('選擇重啟')}
          </button>
          <button
            type="button"
            className="btn"
            onClick={() => {
              skipWave(w)
              setSkipTick((n) => n + 1)
            }}
          >
            {t('略過')}
          </button>
        </div>
      ))}
      {session && !session.open ? (
        <div className="host-back" role="status">
          <strong>
            {session.running
              ? t('{host} 重啟中 {done}/{total}', { host: session.host, done, total: outcomes.length })
              : t('{host} 重啟完成，失敗 {n} 顆', { host: session.host, n: failed })}
          </strong>
          <button type="button" className="btn" onClick={() => patch(() => ({ open: true }))}>
            {t('查看')}
          </button>
          {session.running ? null : (
            <button type="button" className="btn" onClick={() => setSession(null)}>
              {t('關閉')}
            </button>
          )}
        </div>
      ) : null}
      {session?.open ? (
        <Modal
          open
          title={t('重啟 {host} 上的 bot', { host: session.host })}
          onClose={() => (session.running || failed > 0 ? patch(() => ({ open: false })) : setSession(null))}
        >
          <div className="host-back-tools">
            <button type="button" className="btn" disabled={session.running} onClick={() => pick(listed.map((b) => b.bot_id))}>
              {t('全選')}
            </button>
            <button type="button" className="btn" disabled={session.running} onClick={() => pick([])}>
              {t('全不選')}
            </button>
          </div>
          {projects.map(([id, label]) => (
            <fieldset key={id} className="host-back-group">
              <legend>{label}</legend>
              {listed
                .filter((b) => b.project_id === id)
                .map((b) => {
                  const result = session.results[b.bot_id]
                  return (
                    <label key={b.bot_id} className="host-back-row">
                      <input
                        type="checkbox"
                        checked={session.picked.has(b.bot_id)}
                        disabled={session.running || result?.state === 'ok'}
                        onChange={(e) => {
                          const next = new Set(session.picked)
                          if (e.target.checked) next.add(b.bot_id)
                          else next.delete(b.bot_id)
                          patch(() => ({ picked: next }))
                        }}
                      />
                      <span className="host-back-name">{b.name}</span>
                      <span className="host-back-meta">{b.role ? `${b.kind} · ${b.role}` : b.kind}</span>
                      {result ? <span className={`host-back-result ${result.state}`} role="status">{outcomeText(result)}</span> : null}
                    </label>
                  )
                })}
            </fieldset>
          ))}
          <div className="host-back-foot">
            <button
              type="button"
              className="btn primary"
              disabled={session.running || chosen.length === 0}
              onClick={(e) => {
                e.currentTarget.closest<HTMLElement>('[role="dialog"]')?.focus()
                void restart()
              }}
            >
              {session.running ? t('{host} 重啟中 {done}/{total}', { host: session.host, done, total: outcomes.length }) : t('重新啟動 {n} 顆', { n: chosen.length })}
            </button>
          </div>
        </Modal>
      ) : null}
    </>
  )
}
