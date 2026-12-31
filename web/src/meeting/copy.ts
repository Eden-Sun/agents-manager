import { voiceCallEndedMessage } from '../components/voiceCallCopy'
import type { TFn } from '../lib/i18n'
import { meetingAssistantName, type Meeting, type MeetingState } from './types'

export interface MeetingStateParts {
  prefix: string
  title?: string
  suffix?: string
}

const TITLE_MARK = '\u0000'

export function meetingStateParts(
  state: MeetingState,
  participants: number | null,
  t: TFn,
  title?: string | null,
): MeetingStateParts {
  const cleanTitle = title?.trim() || ''
  if (cleanTitle && state === 'joining') {
    const [prefix = '', suffix = ''] = t('正在加入「{title}」…', { title: TITLE_MARK }).split(TITLE_MARK)
    return { prefix, title: cleanTitle, suffix }
  }
  if (cleanTitle && state === 'in_meeting') {
    const raw =
      participants !== null
        ? t('已加入「{title}」 · {n} 人', { title: TITLE_MARK, n: participants })
        : t('已加入「{title}」', { title: TITLE_MARK })
    const [prefix = '', suffix = ''] = raw.split(TITLE_MARK)
    return { prefix, title: cleanTitle, suffix }
  }
  return { prefix: meetingStateLabel(state, participants, t) }
}

export function meetingStateLabel(
  state: MeetingState,
  participants: number | null,
  t: TFn,
  title?: string | null,
): string {
  const cleanTitle = title?.trim() || ''
  switch (state) {
    case 'joining':
      return cleanTitle ? t('正在加入「{title}」…', { title: cleanTitle }) : t('正在加入會議…')
    case 'in_meeting':
      if (cleanTitle) {
        return participants !== null
          ? t('已加入「{title}」 · {n} 人', { title: cleanTitle, n: participants })
          : t('已加入「{title}」', { title: cleanTitle })
      }
      return participants !== null ? t('已加入會議 · {n} 人', { n: participants }) : t('已加入會議')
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
  name: string,
  failed = false,
  serverMessage?: string | null,
): string {
  switch (code ?? '') {
    case 'repeat_speak_off':
      return t('發言是關的，沒有請它重說。')
    case 'repeat_waiting':
      return t('已經在等它重說。')
    case 'repeat_not_latest':
      return t('只能重說最新的一句。')
    case 'repeat_not_needed':
      return t('這一句已經播出。')
    case 'repeat_speaking':
      return t('它正在說話，請等一下再按。')
    case 'repeat_reconnecting':
      return t('聲音正在重新接上，請稍後再按。')
    case 'repeat_unavailable':
      return t('請它重說的聲音還沒準備好。')
    case 'meeting_turn_timeout':
      return t('Bot 在 90 秒後仍忙碌，無法接通語音。')
    case 'forbidden':
      return t('沒有權限執行這項會議操作。')
    case 'not_found':
      return t('找不到這項會議操作。')
    case 'meeting_not_due':
      return t('尚未核准或未到加入時間。')
    case 'bad_link':
      return t('請輸入有效的 https:// 會議連結。')
    case 'bad_password':
      return t('請輸入有效的會議密碼。')
    case 'bad_name':
      return t('無法設定會議顯示名稱，請稍後再試。')
    case 'busy':
    case 'meeting_busy':
      return t('目前已有進行中的會議，請先結束後再加入。')
    case 'call_busy':
      return t('這台主機已有進行中的通話，請先結束後再加入。')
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
      return t('加入遭拒，請確認會議是否開放訪客、密碼是否正確，或是否卡在等候室。')
    case 'guest_disabled':
      return t('訪客無法加入，請開放訪客或手動處理')
    case 'no_audio':
      return t('會議頁面沒有建立語音連線，請稍後再試。')
    case 'cancelled':
      return t('已取消加入會議。')
    case 'insecure_page':
      return t('會議頁面導向了不安全的非 https 網址，已中止加入。')
    case 'participant_left':
    case 'user_left':
      return t('{name} 獨處 3 分鐘後已自動離開。', { name })
    case 'nobody_came':
      return t('10 分鐘內沒有人加入，{name} 已離開。', { name })
    case 'page_reloaded':
      return t('會議頁面已重新載入，{name} 已自動離開會議。', { name })
    case 'connection_lost':
      return t('會議連線中斷，已關閉聽取與發言並自動離開。')
    case 'browser_gone':
      return t('會議視窗已關閉，{name} 已離開會議。', { name })
    case 'watchdog':
      return t('會議頁面失去回應，已關閉聽取與發言並自動離開。')
    case 'left':
    case 'left_by_user':
      return t('已離開會議。')
    case 'left_by_voice':
      return t('已依語音指示離開會議。')
    case 'time_over':
    case 'timeout':
      return t('已達會議時間上限，{name} 已自動離開。', { name })
    case 'daemon_stopping':
      return t('系統正在重新啟動，已自動離開會議。')
    case 'mac_host_offline':
      return t('這顆 Bot 所在的電腦目前離線，請確認連線後再試。')
    case 'bot_screen_prompt':
      return t('這台電腦上的 Claude 正等待畫面確認，請處理後再試。')
    case 'bot_stopped':
      return t('Bot 已停止，{name} 已離開會議。', { name })
    case 'bot_not_running':
    case 'bot_dialog':
    case 'bot_draft':
    case 'bot_needs_restart':
    case 'bot_not_supported':
    case 'call_ending':
      return voiceCallEndedMessage(code ?? null, t)
    case 'hangup':
      return t('與 Bot 的通話已掛斷，{name} 已離開會議。', { name })
    case 'call_lost':
      return t('與 {name} 的語音連線中斷，已自動離開會議。', { name })
    case 'call_not_connected':
      return t('無法接通 {name} 的語音，請稍後再試。', { name })
    case 'audio_failed':
    case 'bad_audio':
      return t('會議語音連線失敗，請稍後再試。')
    case 'audio_missing':
      return t('找不到可用的會議語音裝置，請檢查音訊設定後再試。')
    case 'mac_helper_failed':
    case 'mac_input_refused':
      return t('這台 Mac 的會議聲音沒有準備好，請再試一次。')
    case 'mac_blackhole_missing':
      return t('這台 Mac 還沒安裝 BlackHole 2ch 聲音元件，請先安裝後再試。')
    case 'mac_microphone_denied':
      return t('這台 Mac 還沒允許使用麥克風，請到「系統設定 → 隱私權與安全性 → 麥克風」開啟後再試。')
    case 'mac_system_audio_denied':
      return t('這台 Mac 還沒允許錄製系統聲音，請到「系統設定 → 隱私權與安全性 → 螢幕與系統錄音」開啟後再試。')
    case 'mac_macos_too_old':
    case 'mac_not_apple_silicon':
      return t('這台 Mac 不支援會議語音：需要 Apple 晶片與 macOS 14.2 以上。')
    case 'mac_input_busy':
      return t('這台 Mac 上有別的程式正在用麥克風，請等它用完再試。')
    case 'mac_input_changed':
      return t('有人在這台 Mac 上換了預設麥克風，{name} 已離開會議。', { name })
    case 'mac_device_lost':
    case 'mac_link_lost':
      return t('與這台 Mac 的聲音連線中斷，{name} 已離開會議。', { name })
    case 'invalid_meeting':
      return t('會議設定不完整或格式不正確，請確認連結與密碼。')
    case 'meeting_unsupported':
      return t('這顆 Bot 目前不支援加入會議。')
    case 'meeting_other_bot':
      return t('只有這個專案的總管或專家可以加入會議。')
    case 'unsupported_type':
      return t('不支援這種檔案')
    case 'decode_failed':
      return t('檔案無法轉成圖片')
    case 'pdf_password':
      return t('PDF 需要密碼，無法開啟')
    case 'pdf_broken':
      return t('PDF 無法開啟或已損壞')
    case 'too_many_pages':
      return t('最多 100 頁')
    case 'file_too_large':
      return t('檔案超過 50 MB')
    case 'slides_staged_by_other':
      return t('另一顆 Bot 已經備好簡報。')
    case 'slides_none':
      return t('檔案已過期或不存在')
    case 'slides_disabled':
      return t('簡報分享沒有開啟。')
    case 'slides_other_project':
      return t('這份投影片屬於另一個專案')
    case 'staged_slides_changed':
      return t('簡報已更新，請確認檔名後再按「開始分享」')
    case 'deck_changed':
      return t('簡報已換過一組，請重新上傳')
    case 'meeting_changed':
      return t('會議的情況剛剛變了，這次沒有打開任何開關。請看現在的狀態再按一次。')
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

export function meetingReasonMessage(meeting: Pick<Meeting, 'state' | 'error' | 'end_reason' | 'name'>, t: TFn): string {
  const code = meeting.error?.code || meeting.end_reason || ''
  return meetingCodeMessage(code, t, meetingAssistantName(meeting), meeting.state === 'failed', meeting.error?.message)
}

export function formatAloneCountdown(aloneUntil: string | null, nowMs: number): string | null {
  if (!aloneUntil) return null
  const target = Date.parse(aloneUntil)
  if (Number.isNaN(target)) return null
  const secs = Math.max(0, Math.ceil((target - nowMs) / 1000))
  const m = Math.floor(secs / 60)
  const s = secs % 60
  return `${m}:${String(s).padStart(2, '0')}`
}
