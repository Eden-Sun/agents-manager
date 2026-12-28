import type { Dict } from '../../lib/i18n/types'

export default {
  '已切換語音模型為 Gemini': 'Voice model switched to Gemini',
  '已切換語音模型為 OpenAI': 'Voice model switched to OpenAI',
  '切換語音模型失敗，請稍後再試': 'Could not switch voice model; try again later',
  '選擇語音模型': 'Choose voice model',
  '（Live 失敗：{reason}）': '(Live failed: {reason})',
  '語音通話進行中，無法同時使用語音輸入': 'A voice call is active; cannot use voice input at the same time',
  '回到語音通話畫面': 'Return to voice call',
  '已有進行中的通話': 'Another voice call is already active',
  '語音通話': 'Voice call',
  '語音通話（{reason}）': 'Voice call ({reason})',
  '主機不支援語音通話音訊': 'Host audio not supported for voice calls',
  '這台主機缺少 ALSA 音訊函式庫，無法使用語音通話。':
    'This host is missing the ALSA audio library, so voice calls cannot be used.',
  '這台電腦上的 Bot 還不能通話': 'Bots on this computer cannot be called yet',
  'AG Man 跑在 Mac 上時，還不支援和同一台電腦上的 Bot 通話。已連線的 Apple 晶片 Mac 上的 Claude Bot 可以通話。':
    'When AG Man runs on a Mac, calling Bots on that same computer is not supported yet. Claude Bots on a connected Apple silicon Mac can be called.',
  'AG Man 跑在 Windows 上時，還不支援和這台電腦上的 Bot 通話。':
    'When AG Man runs on Windows, calling Bots on this computer is not supported yet.',
  '語音通話目前無法使用': 'Voice call currently unavailable',
  '這顆 Bot 目前無法啟動語音通話，請稍後再試。': 'This Bot cannot start a voice call right now; try again later.',
  '聆聽中': 'Listening',
  '思考中…': 'Thinking...',
  '回覆中': 'Speaking',
  '通話中（狀態不明）': 'On call (status unknown)',
  '重新連線中…': 'Reconnecting...',
  '重新連線中（剩 {secs} 秒）': 'Reconnecting ({secs}s left)',
  '通話已結束': 'Call ended',
  '已靜音': 'Muted',
  '需確認': 'Attention',
  '去看畫面': 'View screen',
  '取消靜音': 'Unmute',
  '靜音': 'Mute',
  '滑動掛斷': 'Slide to end',
  '向左滑到底掛斷': '← Slide to end',
  '滑到底掛斷': 'Slide to end →',
  '確定掛斷': 'End call',
  '{name} 語音通話': '{name} voice call',
  '縮小': 'Minimize',
  '通話將在約 {secs} 秒後達 30 分鐘上限。': 'Call will reach the 30-minute limit in about {secs} seconds.',
  '需要到畫面處理確認': 'Action needed on screen',
  'Bot 畫面上有權限或確認對話框正在等待；語音無法核准，請切換到 Bot 畫面操作。':
    'A permission or confirmation prompt is waiting on the Bot screen. Voice cannot approve it; switch to the Bot screen to handle it.',
  '前往 Bot 畫面': 'Go to Bot screen',
  '重連期間麥克風暫停送出音訊，10 秒內會自動恢復。': 'Microphone is paused while reconnecting; will resume within 10 seconds.',
  '重撥': 'Call again',
  '已掛斷通話。': 'Call ended.',
  '與手機的連線中斷超過 10 秒，通話已結束。': 'Phone connection dropped for over 10 seconds; call ended.',
  '已達 30 分鐘通話上限，通話已結束。': 'Reached the 30-minute call limit; call ended.',
  'Bot 已停止，通話結束。': 'Bot stopped; call ended.',
  '系統正在重新啟動，通話已結束。': 'The system is restarting; call ended.',
  '音訊連線失敗或麥克風中斷，請再試一次。': 'Audio connection failed or microphone interrupted; please try again.',
  'Claude 端已結束通話。': 'Claude ended the call.',
  '手機送來的聲音資料不正常，通話已結束。可以直接重撥。':
    'The sound data from the phone was not usable, so the call ended. You can call again.',
  '通話訊號異常，請重新開啟頁面再試。': 'Call signaling error; reload and try again.',
  '這通通話已由另一個視窗或裝置接手。': 'This call was taken over by another window or device.',
  'Bot 尚未啟動，請先啟動後再通話。': 'Bot is not running; start it before calling.',
  'Bot 畫面上有待處理的對話框，請先處理後再通話。': 'A dialog is waiting on the Bot screen; handle it before calling.',
  'Bot 的輸入框裡還有草稿，請先清空或送出後再通話。': 'The Bot input still has a draft; clear or send it before calling.',
  '可以正常對話，但需要操作工具的要求目前會被拒絕。': 'Conversation works, but spoken requests that need tools are currently refused.',
  '這顆 Bot 不支援語音通話。': 'This Bot does not support voice calls.',
  '這台主機不支援語音通話的音訊。': 'This host does not support voice call audio.',
  '原本的通話已結束，無法重連。': 'The previous call already ended and cannot be resumed.',
  '語音通話需要 HTTPS 連線才能使用麥克風。': 'Voice call requires an HTTPS connection to use the microphone.',
  '這個瀏覽器不支援語音通話所需的麥克風功能。': 'This browser does not support microphone capture for voice calls.',
  '麥克風權限被拒絕：請在瀏覽器網站設定允許麥克風後再試。': 'Microphone permission denied; allow microphone access in browser site settings and try again.',
  '找不到麥克風，接上或啟用後再試。': 'No microphone found; connect or enable one and try again.',
  '麥克風被其他程式佔用，關閉後再試。': 'Microphone is in use by another app; close it and try again.',
  '無法取得通話連線票證，請稍後再試。': 'Could not obtain a call ticket; please try again shortly.',
  '通話已結束。': 'Call ended.',
  '這顆 Bot 是在通話功能加入之前啟動的，還沒有通話用的音訊設定。重啟一次就能通話（只需要這一次），重啟會接回同一個對話。':
    'This Bot was started before calls existed, so it lacks the audio setting for calls. Restart it once (only this one time) and it can take calls; the restart continues the same conversation.',
  '通話沒有接通，已經掛斷。可以再撥一次。': 'The call did not connect and was hung up. You can call again.',
  'Claude Code 在 Bot 畫面上要你先確認（例如登入或同意），所以沒有接通。請到 Bot 畫面處理後再撥。':
    'Claude Code asks you to confirm something on the Bot screen first (a login or a consent, for example), so the call did not connect. Handle it on the Bot screen, then call again.',
  '上一通通話還沒在 Bot 畫面上結束，請等幾秒再撥。': 'The previous call has not ended on the Bot screen yet; wait a few seconds and call again.',
  'Claude Code 沒有接受語音通話，Bot 照常運作。': 'Claude Code did not accept the voice call; the Bot keeps working as before.',
  '這台主機已有進行中的通話或會議，請先結束後再打。': 'This machine already has an active call or meeting; end it before calling.',
  '重啟 Bot': 'Restart Bot',
  '這台 Mac 是舊款 Intel 機型，語音通話只支援 Apple 晶片（M 系列）的 Mac，請改用文字對話。':
    'This is an older Intel Mac. Voice calls work only on Macs with Apple silicon (M series); please use text chat instead.',
  'Mac 上的通話功能沒有啟動成功，Bot 照常運作。可以再撥一次；一直失敗就先用文字對話。':
    'Voice calling did not start on the Mac; the Bot keeps working as before. You can call again; if it keeps failing, use text chat for now.',
  'Mac 目前沒有連線': 'Mac not connected',
  '這顆 Bot 所在的 Mac 目前沒有連線，連上之後再撥。': "This Bot's Mac is not connected right now; call again once it is.",
  '這台 Mac 還沒安裝通話需要的聲音元件（BlackHole 2ch）。請在 Mac 的終端機執行下面兩行（需輸入 Mac 密碼），完成後再重撥：':
    'This Mac does not have the audio component that calls need (BlackHole 2ch). Run these two lines in a terminal on the Mac (it asks for the Mac password), then call again:',
  '這台 Mac 還沒允許使用麥克風。請到 Mac 的「系統設定 → 隱私權與安全性 → 麥克風」，開啟用來執行 Bot 的終端機程式，再重撥。':
    'This Mac has not allowed use of the microphone yet. On the Mac, open System Settings → Privacy & Security → Microphone, turn on the terminal app that runs the Bot, then call again.',
  '這台 Mac 還沒允許錄製系統聲音，所以手機聽不到回應。請到 Mac 的「系統設定 → 隱私權與安全性 → 螢幕與系統錄音」，開啟用來執行 Bot 的終端機程式，再重撥。':
    'This Mac has not allowed recording of system audio yet, so your phone cannot hear the replies. On the Mac, open System Settings → Privacy & Security → Screen & System Audio Recording, turn on the terminal app that runs the Bot, then call again.',
  '這台 Mac 的 macOS 版本太舊，語音通話需要 macOS 14.2 以上。請先更新系統，目前可改用文字對話。':
    'The macOS version on this Mac is too old; voice calls need macOS 14.2 or later. Update the system first; until then you can use text chat.',
  '那台 Mac 上有別的程式正在用麥克風（例如會議或錄音），為了不打斷它，這通沒有撥。等它用完再撥。':
    'Another app on that Mac is using the microphone (a meeting or a recording, for example). The call was not placed so as not to interrupt it; call again when it is done.',
  '那台 Mac 不讓 AG Man 切換預設麥克風，所以沒有撥。可以再試一次。': 'That Mac did not let AG Man switch the default microphone, so the call was not placed. You can try again.',
  '有人在那台 Mac 上換了預設麥克風，通話已結束，並保留那個新的選擇。': 'Someone changed the default microphone on that Mac, so the call ended; their choice was kept.',
  '這台 Mac 的通話聲音裝置中斷了，通話已結束。可以再撥一次；若持續發生，請重新確認 Mac 上的 BlackHole 音訊設定。':
    'The call audio device on this Mac was interrupted, so the call ended. You can call again; if it keeps happening, check the BlackHole audio setup on the Mac.',
  '與這台 Mac 的聲音連線中斷，通話已結束。確認網路正常後可以重撥。':
    'The audio connection to this Mac was lost, so the call ended. Call again once the network is working.',
  'Mac 上的 Claude 還佔著麥克風。請點「前往 Bot 畫面」停止這顆 Bot（或在終端機按 ctrl+x 再按 h），停下後麥克風會自動換回原本的。':
    'Claude on the Mac is still holding the microphone. Tap “Go to Bot screen” and stop this Bot (or press ctrl+x then h in the terminal); once it stops, the microphone switches back by itself.',
  'Mac 原本的麥克風已經不在，輸入裝置改成另一個麥克風了；要用別的請到 Mac 的「聲音」設定裡選。':
    "The Mac's earlier microphone is gone, so its input is now another microphone; pick a different one in the Mac's Sound settings if you want.",
  'Mac 原本的麥克風已不在，也找不到其他麥克風，目前暫時停在通話用音訊（BlackHole）；接上麥克風後會自動切回。':
    'The original microphone on the Mac is gone and no other was found, so its input stays on the call audio (BlackHole) for now; it switches back by itself once a microphone is connected.',
  '通話內容': 'What was said',
  '更早的 {n} 句': 'Earlier lines ({n})',
  '中斷，約 {clock}': 'cut short, about {clock}',
  '語音辨識，可能聽錯': 'Recognised speech, may be wrong',
  'Claude 把通話聲音轉成的文字；不是你打的字，也不會當成指令送出':
    'Text Claude made from the sound of the call; you did not type it and it is not sent as an instruction',
  '還沒有說話內容': 'Nothing said yet',
  '沒有說話內容': 'Nothing was said',
  'Claude 正在做事，這段時間說的話會晚一點才出現。': 'Claude is working, so what is said now shows up a little later.',
  '另有 {n} 張': '{n} more',
  '通話中收到的圖片': 'Image received during call',
  '{name}（與會者）': '{name} (participant)',
} satisfies Dict
