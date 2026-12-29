import type { CallTalkLine } from '../lib/callTalk'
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
    case 'held':
      return t('通話保留中')
    case 'ending':
      return t('結束中…')
    case 'ended':
      return t('通話已結束')
    default:
      return ''
  }
}

function unsupportedServerCopy(platform: string, t: TFn): { title: string; body: string } | null {
  const title = t('這台電腦上的 Bot 還不能通話')
  switch (platform) {
    case 'macos':
      return { title, body: t('AG Man 跑在 Mac 上時，還不支援和同一台電腦上的 Bot 通話。已連線的 Apple 晶片 Mac 上的 Claude Bot 可以通話。') }
    case 'windows':
      return { title, body: t('AG Man 跑在 Windows 上時，還不支援和這台電腦上的 Bot 通話。') }
    default:
      return null
  }
}

export function voiceCallEndedMessage(reason: string | null, t: TFn, platform = ''): string {
  switch (reason) {
    case 'hangup':
      return t('已掛斷通話。')
    case 'phone_lost':
      return t('與手機的連線中斷，通話已結束。')
    case 'hold_expired':
      return t('通話已因離開超過 10 分鐘而結束')
    case 'timeout':
      return t('已達 30 分鐘通話上限，通話已結束。')
    case 'bot_stopped':
      return t('Bot 已停止，通話結束。')
    case 'daemon_stopping':
      return t('系統正在重新啟動，通話已結束。')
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
      return t('這台主機已有進行中的通話或會議，請先結束後再打。')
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
      return unsupportedServerCopy(platform, t)?.body ?? t('這台主機不支援語音通話的音訊。')
    case 'call_gone':
      return t('原本的通話已結束，無法重連。')
    case 'mac_not_apple_silicon':
      return t('這台 Mac 是舊款 Intel 機型，語音通話只支援 Apple 晶片（M 系列）的 Mac，請改用文字對話。')
    case 'mac_helper_failed':
      return t('Mac 上的通話功能沒有啟動成功，Bot 照常運作。可以再撥一次；一直失敗就先用文字對話。')
    case 'mac_host_offline':
      return t('這顆 Bot 所在的 Mac 目前沒有連線，連上之後再撥。')
    case 'mac_blackhole_missing':
      return t('這台 Mac 還沒安裝通話需要的聲音元件（BlackHole 2ch）。請在 Mac 的終端機執行下面兩行（需輸入 Mac 密碼），完成後再重撥：')
    case 'mac_microphone_denied':
      return t('這台 Mac 還沒允許使用麥克風。請到 Mac 的「系統設定 → 隱私權與安全性 → 麥克風」，開啟用來執行 Bot 的終端機程式，再重撥。')
    case 'mac_system_audio_denied':
      return t('這台 Mac 還沒允許錄製系統聲音，所以手機聽不到回應。請到 Mac 的「系統設定 → 隱私權與安全性 → 螢幕與系統錄音」，開啟用來執行 Bot 的終端機程式，再重撥。')
    case 'mac_macos_too_old':
      return t('這台 Mac 的 macOS 版本太舊，語音通話需要 macOS 14.2 以上。請先更新系統，目前可改用文字對話。')
    case 'mac_input_busy':
      return t('那台 Mac 上有別的程式正在用麥克風（例如會議或錄音），為了不打斷它，這通沒有撥。等它用完再撥。')
    case 'mac_input_refused':
      return t('那台 Mac 不讓 AG Man 切換預設麥克風，所以沒有撥。可以再試一次。')
    case 'mac_input_changed':
      return t('有人在那台 Mac 上換了預設麥克風，通話已結束，並保留那個新的選擇。')
    case 'mac_device_lost':
      return t('這台 Mac 的通話聲音裝置中斷了，通話已結束。可以再撥一次；若持續發生，請重新確認 Mac 上的 BlackHole 音訊設定。')
    case 'mac_link_lost':
      return t('與這台 Mac 的聲音連線中斷，通話已結束。確認網路正常後可以重撥。')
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

export function voiceCallCanRedial(reason: string | null): boolean {
  return reason !== 'mac_not_apple_silicon' && reason !== 'mac_macos_too_old'
}

export function voiceCallFixCommands(reason: string | null): string | null {
  return reason === 'mac_blackhole_missing' ? 'brew install --cask blackhole-2ch\nsudo killall coreaudiod' : null
}

export function phoneNotReadyCopy(reason: string | null, t: TFn, platform = ''): { title: string; body: string } {
  switch (reason) {
    case 'audio_missing':
      return unsupportedServerCopy(platform, t) ?? {
        title: t('主機不支援語音通話音訊'),
        body: t('這台主機缺少 ALSA 音訊函式庫，無法使用語音通話。'),
      }
    case 'mac_host_offline':
      return {
        title: t('Mac 目前沒有連線'),
        body: voiceCallEndedMessage(reason, t),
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

export function callSpeaker(line: Pick<CallTalkLine, 'who' | 'speaker'>, t: TFn): string {
  if (line.who === 'user') return line.speaker ? t('{name}（與會者）', { name: line.speaker }) : t('你')
  return line.who === 'agm' ? 'AG Man' : 'Claude'
}
