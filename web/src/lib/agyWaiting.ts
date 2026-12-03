import type { Run } from '../api/types'
import { t } from './i18n'

export const AGY_REPORT_STALE_MS = 10 * 60_000

export interface AgyWaiting {
  tasks: number
  staleSince: number | null
  insertable: boolean
}

export function agyWaiting(run: Run | null | undefined, inFlight: boolean, now: number = Date.now(), queuedSend = false): AgyWaiting | null {
  const waiting = run?.agy_waiting
  if (!run || !waiting || !inFlight || run.state !== 'running' || run.agent_status !== 'idle') return null
  const at = waiting.reported_at ? Date.parse(waiting.reported_at) : NaN
  const stale = !waiting.on_screen && !Number.isNaN(at) && now - at >= AGY_REPORT_STALE_MS
  return { tasks: waiting.tasks, staleSince: stale ? at : null, insertable: !stale && !queuedSend }
}

export function agyWaitingLabel(tasks: number, queued: number): string {
  const head = t('agy 閒置・背景工作 {n} 個', { n: tasks })
  return queued > 0 ? `${head} · ${t('{n} 則訊息排隊', { n: queued })}` : head
}
