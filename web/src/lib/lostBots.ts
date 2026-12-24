import type { LostBot, LostHost } from '../api/lostBots'
import { ApiError } from '../api/types'

const SKIP_KEY = 'am.lostBotsSkipped'
const PRETICKED = new Set(['manager', 'deputy', 'advisor', 'specialist'])

type Skipped = Record<string, { lost_at: string; run_ids: string[] }>

export function defaultPicked(bots: LostBot[]): Set<string> {
  return new Set(bots.filter((b) => PRETICKED.has(b.role ?? '')).map((b) => b.bot_id))
}

function readSkipped(): Skipped {
  try {
    const v: unknown = JSON.parse(localStorage.getItem(SKIP_KEY) ?? '{}')
    return typeof v === 'object' && v !== null ? (v as Skipped) : {}
  } catch {
    return {}
  }
}

export function isSkipped(wave: LostHost): boolean {
  const seen = new Set(readSkipped()[wave.host]?.run_ids ?? [])
  return wave.bots.every((b) => seen.has(b.run_id))
}

export function skipWave(wave: LostHost): void {
  try {
    const all = readSkipped()
    all[wave.host] = { lost_at: wave.lost_at, run_ids: wave.bots.map((b) => b.run_id) }
    localStorage.setItem(SKIP_KEY, JSON.stringify(all))
  } catch {
    return
  }
}

export type RestartOutcome = { state: 'queued' | 'starting' | 'ok' } | { state: 'failed'; reason: string }

export async function restartSequentially(
  botIds: string[],
  start: (botId: string) => Promise<void>,
  report: (botId: string, outcome: RestartOutcome) => void,
): Promise<void> {
  for (const id of botIds) report(id, { state: 'queued' })
  for (const id of botIds) {
    report(id, { state: 'starting' })
    try {
      await start(id)
      report(id, { state: 'ok' })
    } catch (e) {
      report(id, alreadyRunning(e) ? { state: 'ok' } : { state: 'failed', reason: failureReason(e) })
    }
  }
}

function alreadyRunning(e: unknown): boolean {
  return e instanceof ApiError && e.status === 409 && e.body.reason === 'active run already exists'
}

function failureReason(e: unknown): string {
  if (e instanceof ApiError && typeof e.body.resume_reason === 'string') return `${e.message} (${e.body.resume_reason})`
  return e instanceof Error ? e.message : String(e)
}
