import type { ToolStatus } from '../api/types'
import { t } from './i18n'

export type AgyQuotaError = NonNullable<ToolStatus['quota_error']>

/** 格子與展開列共用：只有 agy 預設帳號（不是 identity）才看 daemon 的 quota_error。 */
export function agyOwnQuotaError(entry: { kind: string; identity?: string | null }, tools: { agy?: ToolStatus } | undefined): AgyQuotaError | null {
  if (entry.kind !== 'agy' || entry.identity) return null
  return tools?.agy?.quota_error ?? null
}

/** 沒有讀數的格子該顯示的佔位字（回傳的是原文 key，交給 t 翻）。未安裝、未登入、不支援先於錯誤。 */
export type GaugePlaceholderKey = '未安裝' | '未登入' | '不支援' | '需驗證' | '查詢失敗' | '尚無用量資料' | '查詢中…'

export function gaugePlaceholderKey(s: { missing: boolean; loggedOut: boolean; loggedIn?: boolean; unsupported: boolean; quotaError: AgyQuotaError | null }): GaugePlaceholderKey {
  if (s.missing) return '未安裝'
  if (s.loggedOut) return '未登入'
  if (s.unsupported) return '不支援'
  if (s.quotaError) return s.quotaError.reason === 'verify' ? '需驗證' : '查詢失敗'
  if (s.loggedIn) return '尚無用量資料'
  return '查詢中…'
}

export function agyQuotaErrorText(err: AgyQuotaError): string {
  switch (err.reason) {
    case 'verify':
      return t('Google 要求先驗證這個帳號；在該主機執行 agy，依畫面在瀏覽器完成驗證，或改登入別的帳號')
    case 'timeout':
      return t('探測逾時（agy 一直沒有回應）')
    case 'unreadable':
      return t('agy /usage 的輸出讀不懂')
    case 'exit':
      return t('agy 執行失敗')
    case 'pane':
      return t('這台主機的 herdr pane 開不起來')
    case 'not_connected':
      return t('主機尚未連線')
    default:
      return err.message || t('原因不明')
  }
}
