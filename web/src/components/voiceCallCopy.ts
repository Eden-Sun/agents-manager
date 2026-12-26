import type { TFn } from '../lib/i18n'
import type { VoiceCallPhase } from '../store/voiceCall'

export function voiceCallStateLabel(phase: VoiceCallPhase, t: TFn): string {
  switch (phase) {
    case 'switching':
      return t('切換語音模式中…')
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

export function voiceCallModeNotice(mode: string, t: TFn): { pill: string; title: string; body: string } | null {
  switch (mode) {
    case 'auto':
      return { pill: t('自動模式'), title: t('Bot 現在是自動模式'), body: t('用說的要求可能不會先問你就執行。如果不是你切換的，請立刻掛斷。') }
    case 'acceptEdits':
      return { pill: t('自動接受修改'), title: t('Bot 現在會自動接受檔案修改'), body: t('Bot 改檔案時不會先問你。如果不是你切換的，請立刻掛斷。') }
    default:
      return null
  }
}

export function jobsToStop(reason: string | null, detail: string | null): number {
  return reason === 'bot_background_jobs' && detail && /^[1-9]\d*$/.test(detail) ? Number(detail) : 0
}

export function voiceCallEndedMessage(reason: string | null, t: TFn, detail?: string | null): string {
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
      return t('Claude Code 拒絕啟動語音通話。')
    case 'call_busy':
      return t('已有另一通通話進行中，或有其他 Bot 仍在語音模式，請先結束後再打。')
    case 'bot_not_running':
      return t('Bot 尚未啟動，請先啟動後再通話。')
    case 'bot_working':
      return t('Bot 正在處理工作，請等它回到閒置後再通話。')
    case 'bot_background_jobs':
      return detail
        ? t('Bot 還有 {n} 個背景工作在執行。撥號會先停掉它們，沒做完的部分不會保留。', { n: detail })
        : t('Bot 還有背景工作在執行，結束後才能通話。')
    case 'bot_jobs_unreadable':
      return t('讀不到 Bot 有幾個背景工作，所以沒有撥號。請稍後再試。')
    case 'bot_mode_unreadable':
      return t('讀不到 Bot 現在的權限模式，所以沒有撥號。請到 Bot 畫面確認後再試。')
    case 'bot_no_conversation':
      return t('這顆 Bot 還沒有對話紀錄，請先送出一則訊息後再通話。')
    case 'bot_switching':
      return t('Bot 正在切換或切回一般模式，請稍候再試。')
    case 'login_missing':
      return t('尚未登入語音通話帳號，請先完成登入後再通話。')
    case 'login_unusable':
      return t('這顆 Bot 的 Claude Code 這次沒有使用語音帳號，所以沒有撥號。可以再試一次。')
    case 'switch_failed':
      return t('無法切換成語音模式，Bot 正自動切回一般模式。')
    case 'state_unreadable':
      return t('無法讀取語音模式狀態，請稍後再試。')
    case 'bot_dialog':
      return t('Bot 畫面上有待處理的對話框，請先處理後再通話。')
    case 'bot_draft':
      return t('Bot 的輸入框裡還有草稿，請先清空或送出後再通話。')
    case 'bot_auto_mode':
      return t('不是斷線：通話中只能用手動、自動或自動接受修改模式。Bot 換成了別的模式，或一直讀不到模式，所以通話自動結束。重撥會從手動模式開始。')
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

export function phoneNotReadyCopy(reason: string | null, t: TFn): { title: string; body: string; canLogin: boolean } {
  switch (reason) {
    case 'login_missing':
      return {
        title: t('尚未登入語音帳號'),
        body: t('語音通話使用獨立的 Claude 登入帳號，目前尚未登入或已登出。完成登入後即可直接撥號。'),
        canLogin: true,
      }
    case 'login_unusable':
      return {
        title: t('無法使用語音通話'),
        body: t('這顆 Bot 的 Claude Code 這次沒有使用語音帳號，所以沒有撥號。可以再試一次。'),
        canLogin: false,
      }
    case 'audio_missing':
      return {
        title: t('主機不支援語音通話音訊'),
        body: t('這台主機缺少 ALSA 音訊函式庫，無法使用語音通話。'),
        canLogin: false,
      }
    case 'state_unreadable':
      return {
        title: t('無法讀取語音模式狀態'),
        body: t('目前無法讀取這顆 Bot 的語音模式狀態。'),
        canLogin: false,
      }
    default:
      return {
        title: t('語音通話目前無法使用'),
        body: t('這顆 Bot 目前無法啟動語音通話，請稍後再試。'),
        canLogin: false,
      }
  }
}

export function formatCallClock(ms: number): string {
  const secs = Math.max(0, Math.floor(ms / 1000))
  const m = Math.floor(secs / 60)
  const s = secs % 60
  return `${String(m).padStart(2, '0')}:${String(s).padStart(2, '0')}`
}
