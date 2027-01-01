import { rawTransport } from './index'
import { ApiError } from './types'
import { L } from './mockText'
import type { DeployAutoDecision, DeployCommit, DeployLastAttempt, DeployRunning, DeployStatus } from '../lib/deployNow'

export interface DeploySnapshot {
  status: DeployStatus | null
  offline: boolean
}

const str = (v: unknown): string => (typeof v === 'string' ? v : '')
const num = (v: unknown): number => (typeof v === 'number' && Number.isFinite(v) ? v : 0)

function toDecision(raw: unknown): DeployAutoDecision | null {
  if (typeof raw !== 'object' || raw === null) return null
  const o = raw as Record<string, unknown>
  const outcome = str(o.outcome)
  if (!outcome) return null
  const nul = (v: unknown): string | null => str(v) || null
  const candidates = Array.isArray(o.candidates)
    ? o.candidates
        .map((c) => (typeof c === 'object' && c !== null ? (c as Record<string, unknown>) : null))
        .filter((c): c is Record<string, unknown> => c !== null)
        .map((c) => ({ sha: str(c.sha), state: str(c.state) }))
        .filter((c) => c.sha !== '' && c.state !== '')
    : []
  return {
    checked_at: nul(o.checked_at),
    next_check_at: nul(o.next_check_at),
    outcome,
    stage: nul(o.stage),
    detail: nul(o.detail),
    message: nul(o.message),
    head_sha: nul(o.head_sha),
    live_sha: nul(o.live_sha),
    target_sha: nul(o.target_sha),
    candidates,
    stale: o.stale === true,
  }
}

function toStatus(raw: unknown): DeployStatus | null {
  if (typeof raw !== 'object' || raw === null) return null
  const o = raw as Record<string, unknown>
  const commits: DeployCommit[] = Array.isArray(o.commits)
    ? o.commits
        .map((c) => (typeof c === 'object' && c !== null ? (c as Record<string, unknown>) : null))
        .filter((c): c is Record<string, unknown> => c !== null)
        .map((c) => ({ sha: str(c.sha), subject: str(c.subject) }))
    : []
  const r = typeof o.running === 'object' && o.running !== null ? (o.running as Record<string, unknown>) : null
  const running: DeployRunning | null = r
    ? {
        kind: str(r.kind),
        sha: str(r.sha) || undefined,
        resource: str(r.resource) || undefined,
        owner: str(r.owner) || undefined,
      }
    : null
  const la = typeof o.last_attempt === 'object' && o.last_attempt !== null ? (o.last_attempt as Record<string, unknown>) : null
  const nul = (v: unknown): string | null => str(v) || null
  const last_attempt: DeployLastAttempt | null =
    la && str(la.sha) && str(la.outcome)
      ? {
          sha: str(la.sha),
          started_at: nul(la.started_at),
          finished_at: nul(la.finished_at),
          outcome: str(la.outcome),
          stage: nul(la.stage),
          reason: nul(la.reason),
          detail: nul(la.detail),
        }
      : null
  const working = Array.isArray(o.working)
    ? o.working
        .map((w) => (typeof w === 'object' && w !== null ? (w as Record<string, unknown>) : null))
        .filter((w): w is Record<string, unknown> => w !== null)
        .map((w) => ({ bot_id: str(w.bot_id), name: str(w.name) || str(w.bot_id) }))
    : []
  return {
    live_sha: str(o.live_sha),
    target_sha: str(o.target_sha),
    target_short: str(o.target_short) || str(o.target_sha).slice(0, 8),
    behind: num(o.behind),
    code_commits: num(o.code_commits),
    code_changed: o.code_changed === true,
    commits,
    commits_truncated: o.commits_truncated === true,
    running,
    working,
    log_path: str(o.log_path),
    kick_ready: o.kick_ready !== false,
    error: str(o.error) || null,
    last_attempt,
    auto_decision: toDecision(o.auto_decision),
  }
}

const MOCK_SHA = {
  head: '9f3c2a1d0b7e4c5f8a6d2e1f0c9b8a7d6e5f4c3b',
  mid: '5e8d7c6a1b2c3d4e5f6a7b8c9d0e1f2a3b4c5d6e',
  old: '2b4a6c8f0e1d2c3b4a5f6e7d8c9b0a1f2e3d4c5b',
}

const mockKind = (): string | null => {
  if (typeof location === 'undefined') return null
  return new URLSearchParams(location.search).get('mock_deploy') ?? sessionStorage.getItem('mock_deploy')
}

const mockDecision = (): DeployAutoDecision | null => {
  const kind = mockKind()
  const now = Date.now()
  const iso = (ms: number) => new Date(ms).toISOString()
  const base = { stage: null, detail: null, message: null, head_sha: MOCK_SHA.head, live_sha: null, target_sha: null }
  if (kind === 'waiting_ci') {
    return {
      ...base,
      checked_at: iso(now - 2 * 60_000),
      next_check_at: iso(now + 3 * 60_000),
      outcome: 'waiting_ci',
      candidates: [
        { sha: MOCK_SHA.head, state: 'pending' },
        { sha: MOCK_SHA.mid, state: 'none' },
        { sha: MOCK_SHA.old, state: 'success' },
      ],
      stale: false,
    }
  }
  if (kind === 'ci_failed') {
    return {
      ...base,
      checked_at: iso(now - 2 * 60_000),
      next_check_at: iso(now + 3 * 60_000),
      outcome: 'ci_failed',
      candidates: [
        { sha: MOCK_SHA.head, state: 'failure' },
        { sha: MOCK_SHA.mid, state: 'failure' },
        { sha: MOCK_SHA.old, state: 'error' },
      ],
      stale: false,
    }
  }
  if (kind === 'stale') {
    return {
      ...base,
      checked_at: iso(now - 40 * 60_000),
      next_check_at: null,
      outcome: 'waiting_ci',
      candidates: [{ sha: MOCK_SHA.head, state: 'pending' }],
      stale: true,
    }
  }
  return null
}

const mock = (): DeployStatus => ({
  live_sha: '74b6142e',
  target_sha: '9f3c2a1d0b7e4c5f8a6d2e1f0c9b8a7d6e5f4c3b',
  target_short: '9f3c2a1d',
  behind: 4,
  code_commits: 2,
  code_changed: true,
  commits: [
    { sha: '9f3c2a1', subject: L('docs(spec): 補 §18.2 立即部署', 'docs(spec): add §18.2 deploy now') },
    { sha: '5e8d7c6', subject: 'fix(daemon): keep queued prompts across a restart window' },
    { sha: '2b4a6c8', subject: 'fix(web): contain clipboard and DOM exceptions' },
    { sha: '1a3b5c7', subject: L('docs: 截圖更新', 'docs: refresh screenshots') },
  ],
  commits_truncated: false,
  running: null,
  working: [{ bot_id: 'mock-b1', name: 'agents-manager-xrjw1x' }],
  log_path: '~/.config/agents-manager/supervisor/AGM/daemon-update.log',
  kick_ready: true,
  error: null,
  last_attempt: {
    sha: '9f3c2a1d0b7e4c5f8a6d2e1f0c9b8a7d6e5f4c3b',
    started_at: '2026-11-30T02:00:00.000Z',
    finished_at: '2026-11-30T02:03:00.000Z',
    outcome: 'rolled_back',
    stage: 'supervisor',
    reason: L('supervisor status 不健康或未知（stopped）', 'supervisor status unhealthy or unknown (stopped)'),
    detail: null,
  },
  auto_decision: mockDecision(),
})
let mockStarted = false
let mockReads = 0

export async function fetchDeployStatus(): Promise<DeploySnapshot> {
  if (rawTransport.mock) {
    const m = mock()
    const kind = mockKind()
    mockReads += 1
    if (kind === 'offline' && mockReads > 2) return { status: null, offline: true }
    if (kind === 'clean' || kind === 'offline' || kind === 'no_commits') m.last_attempt = null
    if (kind === 'no_commits') m.commits = []
    if (kind === 'kick_outdated') m.kick_ready = false
    return { status: mockStarted ? { ...m, running: { kind: 'requested', sha: m.target_sha } } : m, offline: false }
  }
  try {
    return { status: toStatus(await rawTransport.request('GET', '/deploy/status')), offline: false }
  } catch (e) {
    return { status: null, offline: !(e instanceof ApiError) }
  }
}

export interface DeployStarted {
  started: boolean
  sha: string
  short: string
  log_path: string
}

export async function startDeployNow(sha: string): Promise<DeployStarted> {
  if (rawTransport.mock) {
    mockStarted = true
    return { started: true, sha, short: sha.slice(0, 8), log_path: mock().log_path }
  }
  const raw = (await rawTransport.request('POST', '/deploy/now', { sha })) as Record<string, unknown>
  return { started: raw.started === true, sha: str(raw.sha), short: str(raw.short), log_path: str(raw.log_path) }
}
