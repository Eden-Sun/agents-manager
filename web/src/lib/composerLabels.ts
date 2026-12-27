import { getLang, msg, t, tr } from './i18n'

export interface ComposerLabelState {
  disabled: boolean
  reason: string
  queued: boolean
  autoStart?: boolean
  supplement?: boolean
  starting?: boolean
  queueFull?: boolean
  startingRun?: boolean
}

export function composerPlaceholder(state: ComposerLabelState, o: { phone: boolean; starting: boolean; noFiles?: boolean; cold?: string | null }): string {
  if (state.disabled) return o.phone
    ? state.reason || t('目前無法送出訊息')
    : t('{reason}——可以先打，恢復後再送', { reason: state.reason || t('目前無法送出訊息') })
  if (state.supplement) return t('補充這一回合…')
  if (state.queued) {
    if (o.phone) return state.autoStart ? t('輸入訊息…') : t('下一則訊息…')
    if (o.starting) return t('先打下一則…（等 bot 起來後依序送出）')
    if (state.autoStart) return t('輸入訊息…（bot 沒在跑，送出會先啟動它）')
    return t('這回合還在跑，先打下一則…（送出會排隊）')
  }
  if (o.cold && !o.starting) return o.cold
  return o.phone || o.noFiles ? t('輸入訊息…') : t('輸入訊息…（檔案可直接拖放或貼上）')
}

export const ATTACHMENT_FAILED_NOTICE = msg('有附件上傳失敗：按卡片上的「重試」或把它移除，再送')

export function sendButtonLabel(state: ComposerLabelState, o: { phone: boolean; sending: boolean; uploading: boolean; failed?: boolean; retrying?: boolean }): string {
  if (o.sending) return o.retrying ? t('重試中…') : t('送出中…')
  if (o.uploading) return t('上傳中…')
  if (o.failed) return t('有附件上傳失敗')
  if (state.queued && state.startingRun) return o.phone ? t('排隊') : t('排隊送出')
  if (state.queued && state.autoStart) return o.phone ? t('啟動送出') : t('啟動並送出')
  if (state.supplement) return o.phone ? t('補充') : t('送出補充')
  if (state.queued) return o.phone ? t('排隊') : t('排隊送出')
  return t('送出')
}

export function phoneSendLabel(state: ComposerLabelState, o: { sending: boolean; uploading: boolean; failed?: boolean; retrying?: boolean }): { text: string; action: boolean } {
  const en = getLang() === 'en'
  if (o.sending) return { text: o.retrying ? (en ? 'Retrying' : t('重試中…')) : t('送出中…'), action: false }
  if (o.uploading) return { text: en ? 'Upload…' : t('上傳中…'), action: false }
  if (o.failed) return { text: t('上傳失敗'), action: false }
  if (state.queued && state.startingRun) return { text: t('排隊'), action: true }
  if (state.queued && state.autoStart) return en ? { text: 'Start', action: true } : { text: t('啟動送出'), action: false }
  if (state.supplement) return { text: en ? 'Add' : t('補充'), action: true }
  return { text: state.queued ? t('排隊') : t('送出'), action: true }
}

export function sendButtonTitle(state: ComposerLabelState, uploading: boolean, failed = false): string | undefined {
  if (uploading) return t('附件上傳中…')
  if (failed) return tr(ATTACHMENT_FAILED_NOTICE)
  if (state.disabled && state.queueFull) return state.reason || t('排隊已滿')
  if (state.queued && state.startingRun) return t('等 bot 起來後自動送出')
  if (state.queued && state.autoStart) return t('先啟動這顆 bot，起來後自動送出')
  if (state.supplement) return t('送進正在進行的這一回合，不另開回合')
  return state.queued ? t('這回合結束後自動送出') : undefined
}
