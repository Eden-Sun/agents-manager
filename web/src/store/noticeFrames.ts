import { arr, bool, isRec, pick, str } from '../api/normalize'
import { t } from '../lib/i18n'

export type FrameNotice = { kind: 'info' | 'error'; text: string }

const seenScheduleNotices = new Set<string>()
const seenHerdrRecoveryNotices = new Set<string>()

export function scheduleNotice(data: unknown): FrameNotice | null {
  if (!isRec(data)) return null
  const occ = str(pick(data, 'occurrence_id'))
  const status = str(pick(data, 'status'))
  const key = `${occ}:${String(pick(data, 'attempt_no') ?? 1)}:${status}`
  if (!occ || seenScheduleNotices.has(key)) return null
  seenScheduleNotices.add(key)
  if (seenScheduleNotices.size > 500) seenScheduleNotices.clear()
  const code = str(pick(data, 'schedule_code'))
  const name = `${code ? `${code} ` : ''}${str(pick(data, 'schedule_name')) || t('排程')}`
  const error = str(pick(data, 'error'))
  const outcome = str(pick(data, 'outcome'))
  if (status === 'unknown') return { kind: 'error', text: t('排程「{name}」上次結果不明，請先到 Bot 對話確認；確認後可重新啟用', { name }) }
  if (outcome && outcome !== 'success') {
    return { kind: 'error', text: t('排程「{name}」任務結果：{result}', { name, result: outcome === 'refused' ? t('拒絕執行') : outcome === 'failed' ? t('失敗') : t('結果不明，請查看回覆') }) }
  }
  if (status === 'done') return { kind: 'info', text: t('排程「{name}」已完成', { name }) }
  if (status === 'failed') return { kind: 'error', text: error ? t('排程「{name}」失敗：{reason}', { name, reason: error }) : t('排程「{name}」失敗', { name }) }
  return null
}

export function herdrRecoveryNotice(data: unknown): FrameNotice | null {
  if (!isRec(data)) return null
  const recoveryId = str(pick(data, 'recovery_id'))
  if (!recoveryId || seenHerdrRecoveryNotices.has(recoveryId)) return null
  seenHerdrRecoveryNotices.add(recoveryId)
  if (seenHerdrRecoveryNotices.size > 500) seenHerdrRecoveryNotices.clear()
  const resumed = arr(pick(data, 'resumed'))
  const failed = arr(pick(data, 'failed'))
  const children = arr(pick(data, 'children_lost'))
  const names = (rows: unknown[]) => rows.map((row) => isRec(row) ? str(pick(row, 'name')) : '').filter(Boolean)
  const failedNames = names(failed)
  const childNames = names(children)
  const suffix = bool(pick(data, 'limited'))
    ? t('短時間內重連次數過多，已達自動接回上限。')
    : str(pick(data, 'skipped')) ? t('連線狀態再次改變，部分接回已略過。') : ''
  const detail = [
    failedNames.length ? t('失敗：{names}', { names: failedNames.join(t('、')) }) : '',
    childNames.length ? t('遺失 child：{names}', { names: childNames.join(t('、')) }) : '',
    suffix,
  ].filter(Boolean).join(t('；'))
  const text = t('herdr 意外重啟：接回 {resumed} 顆頂層 bot，{failed} 顆失敗，{children} 個 child pane 遺失。{detail}', { resumed: resumed.length, failed: failed.length, children: children.length, detail })
  return { kind: failed.length || bool(pick(data, 'limited')) ? 'error' : 'info', text: text.slice(0, 500) }
}
