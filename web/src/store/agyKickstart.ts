import { isRec, pick, str } from '../api/normalize'
import { hostLabel } from '../components/toolsHelpers'
import { t } from '../lib/i18n'

function taipei(iso: string): string {
  const at = new Date(iso)
  if (Number.isNaN(at.getTime())) return ''
  const parts = new Intl.DateTimeFormat('en-US', {
    timeZone: 'Asia/Taipei',
    month: '2-digit',
    day: '2-digit',
    hour: '2-digit',
    minute: '2-digit',
    hourCycle: 'h23',
  }).formatToParts(at)
  const part = (type: string) => parts.find((p) => p.type === type)?.value ?? ''
  return `${part('month')}/${part('day')} ${part('hour')}:${part('minute')} (+8)`
}

export function agyKickstartNotice(data: unknown): { kind: 'info' | 'error'; text: string } | null {
  if (!isRec(data)) return null
  const host = str(pick(data, 'host'))
  const identity = str(pick(data, 'identity'))
  const mode = str(pick(data, 'mode'))
  if (!host || !identity) return null
  const who = `${identity}@${hostLabel(host)}`
  if (mode === 'failed') {
    const error = str(pick(data, 'error')) || t('原因不明')
    return { kind: 'error', text: t('AGY（{who}）7d 額度已重置，自動開窗失敗：{error}', { who, error }).slice(0, 500) }
  }
  const next = str(pick(data, 'next_reset'))
  const when = next && taipei(next) ? t('（下次重置 {time}）', { time: taipei(next) }) : ''
  if (mode === 'released') return { kind: 'info', text: t('AGY（{who}）7d 額度已重置，已叫醒排隊中的工作{when}', { who, when }) }
  if (mode === 'kicked') return { kind: 'info', text: t('AGY（{who}）7d 額度已重置，已自動開始使用{when}', { who, when }) }
  return null
}
