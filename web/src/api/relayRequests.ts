import { rawTransport } from './index'

export type ActiveWorkerPhase = 'queued' | 'blocked' | 'running'

export interface ActiveWorker {
  id: string
  from_bot_id: string
  to_bot_id: string
  origin_from_bot_id: string | null
  to_run_id: string | null
  state: string
  phase: ActiveWorkerPhase
  title: string
  cluster: string | null
  created_at: string
  work_started_at: string | null
}

const PHASES: readonly string[] = ['queued', 'blocked', 'running']

function toActiveWorker(raw: unknown): ActiveWorker | null {
  if (!raw || typeof raw !== 'object') return null
  const r = raw as Record<string, unknown>
  if (typeof r.id !== 'string' || typeof r.from_bot_id !== 'string' || typeof r.to_bot_id !== 'string' || typeof r.phase !== 'string' || !PHASES.includes(r.phase)) return null
  return {
    id: r.id,
    from_bot_id: r.from_bot_id,
    to_bot_id: r.to_bot_id,
    origin_from_bot_id: typeof r.origin_from_bot_id === 'string' && r.origin_from_bot_id ? r.origin_from_bot_id : null,
    to_run_id: typeof r.to_run_id === 'string' ? r.to_run_id : null,
    state: typeof r.state === 'string' ? r.state : '',
    phase: r.phase as ActiveWorkerPhase,
    title: typeof r.title === 'string' ? r.title : '',
    cluster: typeof r.cluster === 'string' && r.cluster ? r.cluster : null,
    created_at: typeof r.created_at === 'string' ? r.created_at : '',
    work_started_at: typeof r.work_started_at === 'string' ? r.work_started_at : null,
  }
}

export async function fetchActiveWorkers(fromBotId: string): Promise<ActiveWorker[]> {
  const raw = await rawTransport.request('GET', `/relay-requests?from=${encodeURIComponent(fromBotId)}&active=1`)
  const list = raw && typeof raw === 'object' && Array.isArray((raw as { requests?: unknown }).requests) ? (raw as { requests: unknown[] }).requests : []
  return list.map(toActiveWorker).filter((x): x is ActiveWorker => x !== null)
}
