import { t } from './i18n'

export type SlotHolderKind = 'user' | 'start' | 'daemon' | 'agm' | 'bot' | 'unknown'

export interface SlotHolder {
  kind: SlotHolderKind
  botName: string | null
}

const KINDS: readonly SlotHolderKind[] = ['user', 'start', 'daemon', 'agm', 'bot']

export function slotHolderFrom(body: Record<string, unknown>): SlotHolder | null {
  const h = body.holder
  if (!h || typeof h !== 'object') return null
  const rec = h as Record<string, unknown>
  const kind = KINDS.find((k) => k === rec.kind) ?? 'unknown'
  return { kind, botName: typeof rec.bot_name === 'string' && rec.bot_name ? rec.bot_name : null }
}

export function queueSlotNotice(holder: SlotHolder | null, attachmentCount: number, limit?: number): string {
  const note = attachmentCount > 0 ? t('；{n} 個附件要重新加', { n: attachmentCount }) : ''
  switch (holder?.kind) {
    case 'agm':
      return t('AGM 的交辦正在排隊，送出後才能排下一則；你這一則留在輸入框{note}', { note })
    case 'bot':
      return holder.botName
        ? t('「{name}」的訊息正在排隊，送出後才能排下一則；你這一則留在輸入框{note}', { name: holder.botName, note })
        : t('另一顆 bot 的訊息正在排隊，送出後才能排下一則；你這一則留在輸入框{note}', { note })
    case 'start':
      return t('上一則訊息還在等這顆 bot 啟動，送出後才能排下一則；你這一則留在輸入框{note}', { note })
    case 'daemon':
      return t('daemon 的通知正在排隊，送出後才能排下一則；你這一則留在輸入框{note}', { note })
    default:
      if (typeof limit === 'number' && limit > 1) {
        return t('排隊已滿（最多 {limit} 則），這一則已退回輸入框{note}', { limit, note })
      }
      return t('已有一則訊息排隊中，這一則已退回輸入框{note}', { note })
  }
}
