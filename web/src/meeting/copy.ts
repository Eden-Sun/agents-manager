import type { TFn } from '../lib/i18n'
import type { Meeting, MeetingState } from './types'

export function meetingStateLabel(state: MeetingState, participants: number | null, t: TFn): string {
  switch (state) {
    case 'briefing':
      return t('準備會前簡報中…')
    case 'ready':
      return t('簡報已備妥')
    case 'joining':
      return t('正在加入會議…')
    case 'in_meeting':
      return participants !== null ? t('已加入 · {n} 人', { n: participants }) : t('已加入')
    case 'leaving':
      return t('正在離開會議…')
    case 'ended':
      return t('已離開會議')
    case 'failed':
      return t('無法加入會議')
  }
}

export function meetingCodeMessage(
  code: string | null | undefined,
  t: TFn,
  failed = false,
  serverMessage?: string | null,
): string {
  switch (code ?? '') {
    case 'limit_passed':
      return t('這個時間上限已經超過或剩不到 1 分鐘，請選更長的時間。')
    case 'bad_link':
      return t('請輸入有效的 https:// 會議連結。')
    case 'bad_password':
      return t('請輸入有效的會議密碼。')
    case 'bad_name':
      return t('無法設定會議顯示名稱，請稍後再試。')
    case 'busy':
    case 'meeting_busy':
    case 'call_busy':
      return t('目前已有進行中的通話或會議，請先結束後再加入。')
    case 'no_browser':
      return t('這台電腦尚未安裝會議所需的瀏覽器元件，請先安裝後再試。')
    case 'browser_failed':
      return t('無法開啟會議視窗，請稍後再試。')
    case 'leftover_browser':
      return t('上一場會議的視窗尚未完全關閉，請稍候再試。')
    case 'page_failed':
      return t('無法載入會議頁面，請確認連結與網路後再試。')
    case 'form_changed':
      return t('會議頁面的加入表單與預期不同，目前無法自動填入。')
    case 'refused':
      return t('加入遭拒，請確認會議密碼是否正確。')
    case 'no_audio':
      return t('會議頁面沒有建立語音連線，請稍後再試。')
    case 'cancelled':
      return t('已取消加入會議。')
    case 'insecure_page':
      return t('會議頁面導向了不安全的非 https 網址，已中止加入。')
    case 'count_unreadable':
      return t('無法確認會議參與人數，已關閉聽取與發言並自動離開。')
    case 'participant_left':
    case 'user_left':
      return t('你已離開會議，Claude 也已自動離開。')
    case 'other_joined':
      return t('偵測到有其他人加入，已立即關閉聽取與發言並自動離開會議。')
    case 'page_reloaded':
      return t('會議頁面已重新載入，Claude 已自動離開會議。')
    case 'connection_lost':
      return t('會議連線中斷，已關閉聽取與發言並自動離開。')
    case 'browser_gone':
      return t('會議視窗已關閉，Claude 已離開會議。')
    case 'watchdog':
      return t('會議頁面失去回應，已關閉聽取與發言並自動離開。')
    case 'left':
    case 'left_by_user':
      return t('已離開會議。')
    case 'left_by_voice':
      return t('已依語音指示離開會議。')
    case 'time_over':
    case 'timeout':
      return t('已達會議時間上限，Claude 已自動離開。')
    case 'daemon_stopping':
      return t('系統正在重新啟動，已自動離開會議。')
    case 'guest_busy':
      return t('會議助理忙碌中，請稍候再試。')
    case 'guest_host_offline':
      return t('這顆 Bot 所在的電腦目前離線，請確認連線後再試。')
    case 'guest_cli_unsupported':
      return t('這台電腦上的 Claude 版本不支援會議模式，請先更新後再試。')
    case 'guest_not_restricted':
      return t('無法確認會議唯讀限制已生效，為安全起見未加入會議。')
    case 'guest_not_logged_in':
      return t('這台電腦上的 Claude 尚未登入，請先登入後再試。')
    case 'guest_dialog':
    case 'bot_screen_prompt':
      return t('這台電腦上的 Claude 正等待畫面確認，請處理後再試。')
    case 'guest_start_failed':
      return t('無法啟動會議助理，請稍後再試。')
    case 'guest_gone':
    case 'bot_stopped':
      return t('會議助理已中斷，Claude 已離開會議。')
    case 'briefing_empty':
      return t('整理出的會前簡報為空白，請自行填寫重點後再加入。')
    case 'briefing_too_long':
      return t('會前簡報內容過長，請精簡後再試。')
    case 'briefing_failed':
      return t('無法整理會前簡報，你可以直接填寫重點後加入，或稍後再試。')
    case 'wishes_failed':
      return t('已離開會議，但無法整理會後待辦建議。')
    case 'call_lost':
      return t('與會議助理的語音連線中斷，已自動離開會議。')
    case 'call_not_connected':
      return t('無法建立與會議助理的語音連線，請稍後再試。')
    case 'audio_failed':
      return t('會議語音連線失敗，請稍後再試。')
    case 'audio_missing':
      return t('找不到可用的會議語音裝置，請檢查音訊設定後再試。')
    case 'meeting_wishes_open':
      return t('上一場會議的待辦建議還沒處理完，請先確認或關閉後再加入新會議。')
    case 'invalid_meeting':
      return t('會議設定不完整或格式不正確，請確認連結、密碼與簡報內容。')
    case 'meeting_unsupported':
      return t('這顆 Bot 目前不支援加入會議。')
    case 'meeting_state':
      return t('會議狀態已變更，請重新整理後再試。')
    case 'meeting_cleanup':
    case 'cleanup_failed':
      return t('上一場會議仍在清理中，請稍候再試。')
    case 'meeting_unavailable':
      return t('會議功能目前無法使用，請稍後再試。')
    case 'invalid_cursor':
      return t('字幕同步位置無效，請重新開啟會議畫面。')
    default: {
      const msg = serverMessage?.trim()
      if (msg) return msg
      return failed ? t('無法加入會議，請稍後再試。') : t('已離開會議。')
    }
  }
}

export function meetingReasonMessage(meeting: Pick<Meeting, 'state' | 'error' | 'end_reason'>, t: TFn): string {
  const code = meeting.error?.code || meeting.end_reason || ''
  return meetingCodeMessage(code, t, meeting.state === 'failed', meeting.error?.message)
}

export function formatEndClock(endsAt: string | null): string | null {
  if (!endsAt) return null
  const ms = Date.parse(endsAt)
  if (Number.isNaN(ms)) return null
  const d = new Date(ms)
  return `${String(d.getHours()).padStart(2, '0')}:${String(d.getMinutes()).padStart(2, '0')}`
}

export function formatRemainingTime(endsAt: string | null, nowMs: number, t: TFn): string | null {
  if (!endsAt) return null
  const target = Date.parse(endsAt)
  if (Number.isNaN(target)) return null
  const secs = Math.max(0, Math.ceil((target - nowMs) / 1000))
  const m = Math.floor(secs / 60)
  const s = secs % 60
  return t('剩 {clock}', { clock: `${String(m).padStart(2, '0')}:${String(s).padStart(2, '0')}` })
}
