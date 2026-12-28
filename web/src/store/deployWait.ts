import { create } from 'zustand'
import { BLOCKER_WHY, toDeployWait, type DeployWait } from '../api/deployWait'
import { t, tr } from '../lib/i18n'
import type { DeployStatus } from '../lib/deployNow'

export const useDeployWait = create<{ wait: DeployWait | null; deployStatus: DeployStatus | null }>(() => ({ wait: null, deployStatus: null }))

export function setDeployStatus(s: DeployStatus | null) {
  useDeployWait.setState({ deployStatus: s })
}

export function applyDeployWaitSnapshot(raw: unknown) {
  if (raw === undefined) return
  useDeployWait.setState({ wait: toDeployWait(raw) })
}

export function setDeployWait(w: DeployWait | null) {
  useDeployWait.setState({ wait: w })
}

export const heldByPhone = (w: DeployWait | null): boolean =>
  w !== null && w.phase === 'waiting' && !w.dismissed && !w.user_escalated && w.blockers.some((b) => b.why === 'phone')

export function deployWaitNotice(w: DeployWait, now = Date.now()): string {
  const blockers = w.blockers.map((b) => `${b.why === 'phone' ? t('手機') : b.name}${t('（{why}）', { why: tr(BLOCKER_WHY[b.why] ?? b.why) })}`).join(t('、'))
  const since = Date.parse(w.since)
  const waited = Math.max(0, Math.floor((Number.isFinite(since) ? now - since : w.waited_secs * 1000) / 60_000))
  const intro = blockers
    ? t('更新 {commit} 已等 {mins} 分鐘，還在等：{blockers}。', { commit: w.commit.slice(0, 8), mins: waited, blockers })
    : t('更新 {commit} 已等 {mins} 分鐘。', { commit: w.commit.slice(0, 8), mins: waited })
  const deadline = w.escalates_at ? Date.parse(w.escalates_at) : NaN
  const when = Number.isFinite(deadline) ? (() => {
    const local = new Date(deadline + 8 * 60 * 60 * 1000)
    const clock = `${String(local.getUTCHours()).padStart(2, '0')}:${String(local.getUTCMinutes()).padStart(2, '0')}`
    const mins = Math.max(0, Math.ceil((deadline - now) / 60_000))
    return deadline > now
      ? t('約 {time}（UTC+8，{mins} 分鐘後）起，工作中的 bot 就不再擋住更新。', { time: clock, mins })
      : t('{time}（UTC+8）起，工作中的 bot 已不再擋住更新。', { time: clock })
  })() : ''
  return [intro, when, t('可在側欄上方選「現在換版」或「先等」。')].filter(Boolean).join(' ')
}

export function onDeployWaitFrame(data: unknown): { kind: 'info' | 'error'; text: string; topCenter?: boolean } | null {
  const d = typeof data === 'object' && data !== null ? (data as Record<string, unknown>) : {}
  const w = toDeployWait(d.wait)
  if (!w) return null
  const prev = useDeployWait.getState().wait
  useDeployWait.setState({ wait: w })
  if (d.first === true) return { kind: 'error', text: deployWaitNotice(w), topCenter: true }
  if ((prev?.id === w.id && prev.phase === w.phase) || (!w.notified && !w.user_escalated)) return null
  const commit = w.commit.slice(0, 8)
  if (w.phase === 'swapping') return { kind: 'info', text: t('正在更新到 {commit}', { commit }) }
  if (w.phase === 'done') return { kind: 'info', text: t('已更新到 {commit}', { commit }) }
  if (w.phase === 'abandoned') return { kind: 'error', text: t('這次沒有更新到 {commit}：等不到時機，或更新後退回了舊版。', { commit }) }
  return null
}
