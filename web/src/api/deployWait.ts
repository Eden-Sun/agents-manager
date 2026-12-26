import { rawTransport } from './index'
import { msg } from '../lib/i18n'

export type DeployWaitPhase = 'waiting' | 'swapping' | 'done' | 'abandoned'

export interface DeployWaitBlocker {
  bot_id: string | null
  name: string
  why: string
}

export interface DeployWait {
  id: string
  commit: string
  since: string
  waited_secs: number
  blockers: DeployWaitBlocker[]
  escalates_at: string | null
  user_escalated: boolean
  interrupt_call: boolean
  dismissed: boolean
  notified: boolean
  phase: DeployWaitPhase
  rev: number
  summary: string
}

type Rec = Record<string, unknown>
const rec = (v: unknown): Rec => (typeof v === 'object' && v !== null ? (v as Rec) : {})
const str = (v: unknown) => (typeof v === 'string' ? v : '')
const PHASES: DeployWaitPhase[] = ['waiting', 'swapping', 'done', 'abandoned']

export function toDeployWait(raw: unknown): DeployWait | null {
  const o = rec(raw)
  const id = str(o.id)
  if (!id) return null
  const phase = PHASES.includes(o.phase as DeployWaitPhase) ? (o.phase as DeployWaitPhase) : 'waiting'
  const blockers = Array.isArray(o.blockers)
    ? o.blockers.map(rec).map((b) => ({ bot_id: str(b.bot_id) || null, name: str(b.name) || '?', why: str(b.why) }))
    : []
  return {
    id,
    commit: str(o.commit),
    since: str(o.since),
    waited_secs: typeof o.waited_secs === 'number' ? o.waited_secs : 0,
    blockers,
    escalates_at: str(o.escalates_at) || null,
    user_escalated: o.user_escalated === true,
    interrupt_call: o.interrupt_call === true,
    dismissed: o.dismissed === true,
    notified: o.notified_at !== null,
    phase,
    rev: typeof o.rev === 'number' ? o.rev : 0,
    summary: str(o.summary),
  }
}

export async function escalateDeployWait(id: string, interruptCall?: boolean): Promise<DeployWait | null> {
  const body = interruptCall ? { id, interrupt_call: true } : { id }
  return toDeployWait(await rawTransport.request('POST', '/deploy/wait/escalate', body))
}

export async function dismissDeployWait(id: string): Promise<DeployWait | null> {
  return toDeployWait(await rawTransport.request('POST', '/deploy/wait/dismiss', { id }))
}

export const BLOCKER_WHY: Record<string, string> = {
  working: msg('工作中'),
  delivering: msg('正在送訊息'),
  call: msg('通話中'),
  unreadable: msg('暫時確認不了狀態'),
  lease: msg('另一個更新正在進行'),
  phone: msg('使用中'),
}
