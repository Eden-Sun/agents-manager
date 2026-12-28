import { ApiError } from '../api/types'
import { t } from './i18n'

export interface DeployCommit {
  sha: string
  subject: string
}

export interface DeployRunning {
  kind: string
  sha?: string
  resource?: string
  owner?: string
}

export interface DeployLastAttempt {
  sha: string
  started_at: string | null
  finished_at: string | null
  outcome: string
  stage: string | null
  reason: string | null
  detail: string | null
}

export interface DeployCandidate {
  sha: string
  state: string
}

export interface DeployAutoDecision {
  checked_at: string | null
  next_check_at: string | null
  outcome: string
  stage: string | null
  detail: string | null
  message: string | null
  head_sha: string | null
  live_sha: string | null
  target_sha: string | null
  candidates: DeployCandidate[]
  stale: boolean
}

export interface DeployStatus {
  live_sha: string
  target_sha: string
  target_short: string
  behind: number
  code_commits: number
  code_changed: boolean
  commits: DeployCommit[]
  commits_truncated: boolean
  running: DeployRunning | null
  working: { bot_id: string; name: string }[]
  log_path: string
  kick_ready: boolean
  error: string | null
  last_attempt: DeployLastAttempt | null
  auto_decision: DeployAutoDecision | null
}

export function deployVisible(s: DeployStatus | null): boolean {
  if (!s) return false
  return s.running !== null || (s.code_changed && s.behind > 0)
}

export function runningText(r: DeployRunning): string {
  switch (r.kind) {
    case 'requested':
      return t('部署中{sha}：建置中或等換版窗口', { sha: r.sha ? t('（{sha}）', { sha: r.sha.slice(0, 8) }) : '' })
    case 'lease':
      return t('{owner}正握著 {resource} 窗口（重建或換版進行中）', { owner: r.owner || t('有人'), resource: r.resource ?? '' })
    default:
      return t('有部署在跑')
  }
}

export interface LastAttemptWarning {
  text: string
  sameTarget: boolean
}

export function lastAttemptWarning(s: DeployStatus, fmtWhen: (ms: number) => string): LastAttemptWarning | null {
  const a = s.last_attempt
  if (!a || (a.outcome !== 'rolled_back' && a.outcome !== 'rollback_failed')) return null
  const ms = Date.parse(a.finished_at ?? a.started_at ?? '')
  const when = Number.isFinite(ms) ? fmtWhen(ms) : t('時間不明')
  const reason = a.reason || a.detail || t('原因不明，見 daemon-swap.log')
  const short = a.sha.slice(0, 8)
  const text =
    a.outcome === 'rolled_back'
      ? t('上一次換上 {sha} 已回滾：{reason}（{when}）', { sha: short, reason, when })
      : t('上一次換上 {sha} 回滾失敗：{reason}（{when}），要人工處理', { sha: short, reason, when })
  const target = s.target_sha
  const sameTarget = target.length >= 7 && (a.sha.startsWith(target) || target.startsWith(a.sha))
  return { text, sameTarget }
}

export interface DeployWhy {
  text: string
  stale: boolean
}

const short = (sha: string | null | undefined): string => (sha ?? '').slice(0, 8)

export function autoDecisionWhy(s: DeployStatus, waiting: boolean | 'phone', fmtWhen: (ms: number) => string): DeployWhy | null {
  const d = s.auto_decision
  if (!d) return null
  const stale = d.stale
  if (waiting === 'phone') return { text: t('已建好，有人正在用手機，放下 3 分鐘後自動換版'), stale }
  if (waiting) return { text: t('已建好，等換版時機（bot 正在送訊息）'), stale }
  const head = d.candidates[0]
  const target = short(d.target_sha) || short(s.target_sha)
  const next = d.next_check_at ? Date.parse(d.next_check_at) : NaN
  const again = Number.isFinite(next) ? t('，{time} 再檢查', { time: fmtWhen(next) }) : ''
  let text: string
  switch (d.outcome) {
    case 'waiting_ci':
      text =
        head?.state === 'pending'
          ? t('最新的 commit {sha} 的 ubuntu-ci 還在跑，等它有結果再換', { sha: short(head.sha) })
          : t('最新的 commit {sha} 還沒有 ubuntu-ci 結果，等它有結果再換', { sha: short(head?.sha) })
      break
    case 'ci_failed':
      text = t('最新的 commit {sha} 的 ubuntu-ci 失敗，往回也沒有綠燈的 commit，等後面有通過的 commit', { sha: short(head?.sha) })
      break
    case 'deploying':
      text = t('正在建置或換版 {sha}', { sha: target })
      break
    case 'build_failed':
      text = t('建置 {sha} 失敗（{stage}），下一輪會再試', { sha: target, stage: d.stage ?? '' })
      break
    case 'rejected':
      text = t('往回的候選都是換上去被回滾過的版本，已跳過，不再自動挑它們')
      break
    case 'lookback_exhausted':
      text = t('往回看了 {n} 顆都沒有綠燈的 commit，還沒走到線上版本（綠燈的可能在更早的地方）', { n: d.candidates.length })
      break
    case 'no_code_change':
      text = t('線上之後沒有會進 binary 的差異，不用換版')
      break
    case 'check_failed':
      text = t('檢查失敗：{detail}，這輪不動', { detail: d.detail ?? d.message ?? '' })
      break
    default:
      text = t('kick 回報的狀態「{outcome}」：{message}', { outcome: d.outcome, message: d.message ?? '' })
  }
  return { text: text + again, stale }
}

const COMMIT_PREFIX_RE = /^[a-z][a-z0-9_-]*(\([^)]*\))?!?:\s*/i

export function cleanCommitSubject(subject: string): string {
  const plain = subject.replace(/[\r\n\t]+/g, ' ').trim()
  const stripped = plain.replace(COMMIT_PREFIX_RE, '').trim()
  return stripped || plain
}

export function fallbackCommitsList(status: Pick<DeployStatus, 'commits' | 'commits_truncated' | 'behind'>, max = 5): { items: string[]; more: number } {
  const cleaned = status.commits.map((c) => cleanCommitSubject(c.subject)).filter(Boolean)
  const items = cleaned.slice(0, max)
  const extraListed = Math.max(0, cleaned.length - max)
  const truncated = status.commits_truncated ? Math.max(0, status.behind - status.commits.length) : 0
  return { items, more: extraListed + truncated }
}

export function candidateStateOf(d: DeployAutoDecision | null, commitSha: string): string | null {
  if (!d || !commitSha) return null
  return d.candidates.find((c) => c.sha.startsWith(commitSha) || commitSha.startsWith(c.sha))?.state ?? null
}

export function candidateLabel(state: string): string {
  switch (state) {
    case 'success':
      return t('通過')
    case 'pending':
      return t('跑中')
    case 'failure':
    case 'error':
      return t('失敗')
    case 'rejected':
      return t('被回滾過')
    default:
      return t('沒有狀態')
  }
}

export interface DeployNotice {
  level: 'info' | 'error'
  text: string
}

export function deployNowNotice(result: { short?: string; log_path?: string } | null, error: unknown): DeployNotice {
  if (result) {
    return {
      level: 'info',
      text: t('已送出部署 {short}，見左上角「部署中」', { short: result.short ?? '' }),
    }
  }
  if (error instanceof ApiError) {
    const b = error.body as Record<string, unknown>
    const msg = typeof b.message === 'string' && b.message ? b.message : error.message
    if (error.status === 409 && b.reason === 'deploy_in_progress') return { level: 'error', text: t('沒有再開一趟：{msg}', { msg }) }
    if (error.status === 409 && b.reason === 'nothing_to_deploy') return { level: 'info', text: t('不用部署：{msg}', { msg }) }
    if (error.status === 409 && b.reason === 'target_older_than_live') return { level: 'error', text: t('部署已拒絕：{msg}', { msg }) }
    if (error.status === 403) return { level: 'error', text: t('不能從這裡部署：{msg}', { msg }) }
    return { level: 'error', text: t('立即部署沒有開始：{msg}', { msg }) }
  }
  return { level: 'error', text: t('立即部署沒有開始：{msg}', { msg: error instanceof Error ? error.message : String(error) }) }
}
