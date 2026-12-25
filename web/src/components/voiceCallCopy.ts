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
      return t('音訊格式或送出速率異常，通話已結束。')
    case 'bad_message':
      return t('通話訊號異常，請重新開啟頁面再試。')
    case 'replaced':
      return t('這通通話已由另一個視窗或裝置接手。')
    case 'refused':
      return t('Claude Code 拒絕啟動語音通話。')
    case 'call_busy':
      return t('目前已有另一通進行中的通話，請先掛斷再打。')
    case 'bot_not_running':
      return t('Bot 尚未啟動，請先啟動後再通話。')
    case 'bot_dialog':
      return t('Bot 畫面上有待處理的對話框，請先處理後再通話。')
    case 'bot_draft':
      return t('Bot 的輸入框裡還有草稿，請先清空或送出後再通話。')
    case 'bot_auto_mode':
      return t('這個 bot 目前不會先詢問就執行動作，所以不能通話。請在 bot 畫面切回手動模式，或重新啟動 bot。')
    case 'bot_not_voice':
      return t('這顆 Bot 未啟用語音通話身份。')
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

export function formatCallClock(ms: number): string {
  const secs = Math.max(0, Math.floor(ms / 1000))
  const m = Math.floor(secs / 60)
  const s = secs % 60
  return `${String(m).padStart(2, '0')}:${String(s).padStart(2, '0')}`
}
