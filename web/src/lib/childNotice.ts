import type { Message } from '../api/types'
import { msg, t, tr } from './i18n'

export const CHILD_ALERT_MARK = '[daemon 自動通知，不是 bot_request]'
export const RESULT_NOTICE_MARK = '[daemon 請求結果通知'

export function isDaemonNotice(content: string): boolean {
  return content.startsWith(CHILD_ALERT_MARK) || content.startsWith(RESULT_NOTICE_MARK)
}

export interface ChildNotice { name: string; status: 'done' | 'blocked' }

export function childNotice(msg: Message): ChildNotice | null {
  if (msg.role !== 'user' || !msg.relay_from || msg.relay_unverified || !msg.turn_id || !msg.content.startsWith(CHILD_ALERT_MARK)) return null
  const line = msg.content.slice(CHILD_ALERT_MARK.length).split('\n', 1)[0]
  const done = /^子 agent (.+) 已完成一個回合。$/.exec(line)
  if (done) return { name: done[1], status: 'done' }
  const blocked = /^子 agent (.+) 的回合停在 blocked，在等人回答。$/.exec(line)
  return blocked ? { name: blocked[1], status: 'blocked' } : null
}

export function childNoticeTurns(messages: readonly Message[]): Set<string> {
  const turns = new Set<string>()
  const userTurns = new Set<string>()
  for (const msg of messages) {
    if (!msg.turn_id || msg.role !== 'user') continue
    if (childNotice(msg)) turns.add(msg.turn_id)
    else userTurns.add(msg.turn_id)
  }
  for (const id of userTurns) turns.delete(id)
  return turns
}

export type ChildNoticeRow = { kind: 'message'; message: Message } | {
  kind: 'notices'; id: string; messages: Message[]; notices: ChildNotice[]; turnIds: Set<string>
}

export function groupChildNotices(messages: readonly Message[]): ChildNoticeRow[] {
  const turns = childNoticeTurns(messages)
  const rows: ChildNoticeRow[] = []
  for (const msg of messages) {
    const notice = msg.turn_id && turns.has(msg.turn_id) ? childNotice(msg) : null
    if (!notice || !msg.turn_id) {
      rows.push({ kind: 'message', message: msg })
      continue
    }
    let row = rows.at(-1)
    if (row?.kind !== 'notices') {
      row = { kind: 'notices', id: msg.id, messages: [], notices: [], turnIds: new Set() }
      rows.push(row)
    }
    row.messages.push(msg)
    if (!row.turnIds.has(msg.turn_id)) row.notices.push(notice)
    row.turnIds.add(msg.turn_id)
  }
  return rows
}

export function childNoticeLabel(notices: readonly ChildNotice[]): string {
  const parts = (['done', 'blocked'] as const).flatMap((status) => {
    const names = [...new Set(notices.filter((n) => n.status === status).map((n) => n.name))]
    return names.length
      ? [status === 'done'
        ? t('child {names} 回報完成', { names: names.join(tr(msg('、'))) })
        : t('child {names} 在等人回答', { names: names.join(tr(msg('、'))) })]
      : []
  })
  const count = notices.length > 1 ? t('（{n}）', { n: notices.length }) : ''
  return t('↳ {parts}{count}', { parts: parts.join(tr(msg('；'))), count })
}
