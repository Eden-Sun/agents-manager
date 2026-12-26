import type { TFn } from '../lib/i18n'
import type { VoiceCallPhase } from '../store/voiceCall'

export function voiceCallStateLabel(phase: VoiceCallPhase, t: TFn): string {
  switch (phase) {
    case 'connecting':
      return t('連線中…')
    case 'listening':
      return t('聆聽中')
    case 'thinking':
      return t('思考中…')
    case 'speaking':
      return t('回覆中')
    case 'unknown':
      return t('通話中（狀態不明）')
    case 'reconnecting':
      return t('重新連線中…')
    case 'ended':
      return t('通話已結束')
    default:
      return ''
  }
}

export function voiceCallEndedMessage(reason: string | null, t: TFn): string {
  switch (reason) {
    case 'hangup':
      return t('已掛斷通話。')
    case 'phone_lost':
      return t('與手機的連線中斷超過 10 秒，通話已結束。')
    case 'timeout':
      return t('已達 30 分鐘通話上限，通話已結束。')
    case 'bot_stopped':
      return t('Bot 已停止，通話結束。')
    case 'daemon_stopping':
      return t('daemon 正在重新啟動，通話已結束。')
    case 'audio_failed':
      return t('音訊連線失敗或麥克風中斷，請再試一次。')
    case 'call_lost':
      return t('Claude 端已結束通話。')
    case 'bad_audio':
      return t('手機送來的聲音資料不正常，通話已結束。可以直接重撥。')
    case 'bad_message':
      return t('通話訊號異常，請重新開啟頁面再試。')
    case 'replaced':
      return t('這通通話已由另一個視窗或裝置接手。')
    case 'refused':
      return t('Claude Code 沒有接受語音通話，Bot 照常運作。')
    case 'call_busy':
      return t('已有另一通通話進行中，請先結束後再打。')
    case 'bot_not_running':
      return t('Bot 尚未啟動，請先啟動後再通話。')
    case 'bot_dialog':
      return t('Bot 畫面上有待處理的對話框，請先處理後再通話。')
    case 'bot_draft':
      return t('Bot 的輸入框裡還有草稿，請先清空或送出後再通話。')
    case 'bot_needs_restart':
      return t('這顆 Bot 是在通話功能加入之前啟動的，還沒有通話用的音訊設定。重啟一次就能通話（只需要這一次），重啟會接回同一個對話。')
    case 'call_not_connected':
      return t('通話沒有接通，已經掛斷。可以再撥一次。')
    case 'bot_screen_prompt':
      return t('Claude Code 在 Bot 畫面上要你先確認（例如登入或同意），所以沒有接通。請到 Bot 畫面處理後再撥。')
    case 'call_ending':
      return t('上一通通話還沒在 Bot 畫面上結束，請等幾秒再撥。')
    case 'bot_not_supported':
      return t('這顆 Bot 不支援語音通話。')
    case 'audio_missing':
      return t('這台主機不支援語音通話的音訊。')
    case 'call_gone':
      return t('原本的通話已結束，無法重連。')
    case 'mic_insecure':
      return t('語音通話需要 HTTPS 連線才能使用麥克風。')
    case 'mic_unsupported':
      return t('這個瀏覽器不支援語音通話所需的麥克風功能。')
    case 'mic_denied':
      return t('麥克風權限被拒絕：請在瀏覽器網站設定允許麥克風後再試。')
    case 'mic_no_device':
      return t('找不到麥克風，接上或啟用後再試。')
    case 'mic_busy':
      return t('麥克風被其他程式佔用，關閉後再試。')
    case 'ticket_failed':
      return t('無法取得通話連線票證，請稍後再試。')
    default:
      return t('通話已結束。')
  }
}

export function phoneNotReadyCopy(reason: string | null, t: TFn): { title: string; body: string } {
  switch (reason) {
    case 'audio_missing':
      return {
        title: t('主機不支援語音通話音訊'),
        body: t('這台主機缺少 ALSA 音訊函式庫，無法使用語音通話。'),
      }
    default:
      return {
        title: t('語音通話目前無法使用'),
        body: t('這顆 Bot 目前無法啟動語音通話，請稍後再試。'),
      }
  }
}

export function formatCallClock(ms: number): string {
  const secs = Math.max(0, Math.floor(ms / 1000))
  const m = Math.floor(secs / 60)
  const s = secs % 60
  return `${String(m).padStart(2, '0')}:${String(s).padStart(2, '0')}`
}
