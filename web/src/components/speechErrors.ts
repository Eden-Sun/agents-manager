import type { useT } from '../lib/i18n'
import { ApiError } from '../api/types'

type T = ReturnType<typeof useT>

export function speechReason(error: unknown): string | null {
  if (!(error instanceof ApiError)) return null
  const r = error.body?.reason ?? error.body?.error
  return typeof r === 'string' ? r : null
}

export function speechFailText(t: T, error: unknown): string {
  switch (speechReason(error)) {
    case 'speech_disabled':
      return t('語音朗讀已在設定中關閉')
    case 'speech_key_unavailable':
      return t('沒有可用的 OpenAI API key，請到設定填入')
    case 'speech_rate_limited':
      return t('OpenAI 暫時限流，稍後再試')
    case 'speech_no_credits':
      return t('OpenAI 沒有餘額，請儲值後再試')
    case 'speech_timeout':
      return t('OpenAI 產生語音逾時')
    case 'nothing_to_speak':
      return t('這則只有程式碼或連結，沒有可以念的內容')
    case 'not_assistant_message':
    case 'message_not_found':
      return t('找不到可以朗讀的回覆')
    case 'speech_upstream_error':
      return t('OpenAI 產生語音失敗')
  }
  if (error instanceof ApiError && error.status === 404) return t('這個 daemon 版本還不支援語音朗讀（等更新後再試）')
  return t('沒辦法播放語音；手機上請先點一下頁面再試')
}
