import type { Run } from '../api/types'
import { t } from './i18n'

export const AGY_REPORT_OLD_MS = 10 * 60_000

export interface AgyWaiting {
  tasks: number
  reportedAt: number | null
  insertable: boolean
  held: string | null
}

export function agyWaiting(run: Run | null | undefined, inFlight: boolean, now: number = Date.now(), queuedSend = false): AgyWaiting | null {
  const waiting = run?.agy_waiting
  if (!run || !waiting || !inFlight || run.state !== 'running' || run.agent_status !== 'idle') return null
  const at = waiting.reported_at ? Date.parse(waiting.reported_at) : NaN
  return {
    tasks: waiting.tasks,
    reportedAt: now - at >= AGY_REPORT_OLD_MS ? at : null,
    insertable: !queuedSend,
    held: queuedSend ? heldLabel(waiting.held) : null,
  }
}

function heldLabel(held: string | null | undefined): string | null {
  switch (held) {
    case 'working':
      return t('訊息先排隊：agy 好像又開始工作了')
    case 'terminal_input':
      return t('訊息先排隊：終端裡有草稿或選單要先處理')
    case 'terminal_unreadable':
      return t('訊息先排隊：讀不到終端畫面')
    case 'hooks_unavailable':
      return t('訊息先排隊：收不到這台主機的 agy 事件')
    case 'transcript_unreadable':
      return t('訊息先排隊：讀不到 agy 的對話紀錄')
    default:
      return null
  }
}

export function agyWaitingLabel(tasks: number, queued: number): string {
  const head = t('agy 閒置・背景工作 {n} 個', { n: tasks })
  return queued > 0 ? `${head} · ${t('{n} 則訊息排隊', { n: queued })}` : head
}
