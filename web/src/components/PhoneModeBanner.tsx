import { useState } from 'react'
import { useT } from '../lib/i18n'
import { useStore } from '../store/store'
import {
  isVoiceCallLive,
  leaveBotPhoneMode,
  openVoiceCallSheet,
  startVoiceCall,
  useVoiceCallStore,
} from '../store/voiceCall'
import './voiceCall.css'

export function PhoneModeBanner({ botId }: { botId: string }) {
  const t = useT()
  const bot = useStore((s) => s.bots.find((b) => b.id === botId) ?? null)
  const selectBot = useStore((s) => s.selectBot)
  const closeShellView = useStore((s) => s.closeShellView)
  const setRightTab = useStore((s) => s.setRightTab)
  const callBotId = useVoiceCallStore((s) => s.botId)
  const phase = useVoiceCallStore((s) => s.phase)
  const leaving = useVoiceCallStore((s) => s.leavingBotId === botId)
  const [confirmKey, setConfirmKey] = useState<string | null>(null)

  const phone = bot?.phone
  if (!bot || !phone || phone.mode === 'off') return null

  const live = isVoiceCallLive(phase)
  const onThisBot = live && callBotId === botId
  const onOtherBot = live && callBotId !== botId
  const currentKey = `${botId}:${phone.mode}:${phone.waiting ?? ''}`
  const confirming = confirmKey === currentKey
  const redialBlocked = phone.mode === 'on' && (phone.waiting === 'permission' || phone.waiting === 'draft')

  const tone =
    phone.mode === 'stuck'
      ? 'danger'
      : phone.mode === 'on' && phone.waiting === 'permission'
        ? 'danger'
        : phone.mode === 'switching' ||
            phone.mode === 'returning' ||
            (phone.mode === 'on' && (phone.waiting === 'work' || phone.waiting === 'draft'))
          ? 'warn'
          : 'accent'

  const glyph =
    phone.mode === 'stuck'
      ? '!'
      : phone.mode === 'switching' || phone.mode === 'returning'
        ? '◌'
        : phone.mode === 'on' && phone.waiting === 'permission'
          ? '⚠'
          : phone.mode === 'on' && phone.waiting === 'draft'
            ? '✎'
            : phone.mode === 'on' && phone.waiting === 'work'
              ? '⋯'
              : '●'

  let title = ''
  let desc = ''
  if (phone.mode === 'switching') {
    title = t('正在切換成語音模式…')
    desc = t('會保留目前對話並以獨立語音帳號重啟（約 4–6 秒），完成後自動撥號。')
  } else if (phone.mode === 'returning') {
    title = t('正在切回一般模式…')
    desc = t('通話已結束，正以原本帳號恢復對話；稍候即可照常使用。')
  } else if (phone.mode === 'stuck') {
    title = t('切回一般模式失敗')
    desc = t('對話內容安全保留在磁碟上，請重試切回。')
  } else if (phone.mode === 'on' && onThisBot) {
    title = t('語音模式使用中（通話中）')
    desc = t('通話結束後會自動切回一般模式。')
  } else if (phone.mode === 'on' && phone.waiting === 'work') {
    title = t('語音模式：等待 Bot 完成工作')
    desc = t('正在完成剛剛語音交代的工作，結束後會自動切回一般模式。')
  } else if (phone.mode === 'on' && phone.waiting === 'permission') {
    title = t('語音模式：等待畫面確認')
    desc = t('Bot 畫面上有權限或對話框待處理，處理完後會自動切回一般模式。')
  } else if (phone.mode === 'on' && phone.waiting === 'draft') {
    title = t('語音模式：等待處理終端草稿')
    desc = t('終端輸入框裡還有未送出的草稿，送出或清空後會自動切回一般模式。')
  } else {
    title = t('語音模式待命中')
    desc = t('可直接再撥號（不需重新切換），或切回一般模式。')
  }

  const needsConfirm = phone.mode === 'on' && phone.waiting !== null
  const onLeaveClick = () => {
    if (needsConfirm) {
      setConfirmKey(currentKey)
      return
    }
    void leaveBotPhoneMode(botId)
  }

  const openTerminal = () => {
    closeShellView()
    selectBot(botId)
    setRightTab('terminal')
  }

  const confirmText =
    phone.waiting === 'draft'
      ? t('確定要強制離開語音模式嗎？終端輸入框裡未送出的草稿會遺失，尚未完成的工作也會被中斷。')
      : phone.waiting === 'permission'
        ? t('確定要強制離開語音模式嗎？畫面上等待確認的操作與尚未完成的工作會被中斷。')
        : t('確定要強制離開語音模式嗎？尚未完成的工作會被中斷。')

  return (
    <div
      className={`phone-mode-banner tone-${tone}`}
      role={tone === 'danger' ? 'alert' : 'status'}
      data-k="phone-mode-banner"
      data-mode={phone.mode}
      data-waiting={phone.waiting ?? ''}
    >
      <div className="phone-mode-main">
        <span className="phone-mode-glyph" aria-hidden="true">{glyph}</span>
        <div className="phone-mode-copy">
          <div className="phone-mode-title">{title}</div>
          <div className="phone-mode-desc">{desc}</div>
          {phone.mode === 'stuck' && phone.detail ? (
            <div className="phone-mode-detail">{phone.detail}</div>
          ) : null}
        </div>
        <div className="phone-mode-actions">
          {phone.mode === 'on' && onThisBot ? (
            <button type="button" className="mini-btn primary" onClick={openVoiceCallSheet}>
              {t('回到通話畫面')}
            </button>
          ) : null}
          {phone.mode === 'on' && !onThisBot && redialBlocked ? (
            <button type="button" className="mini-btn primary" onClick={openTerminal}>
              {t('打開終端')}
            </button>
          ) : null}
          {phone.mode === 'on' && !onThisBot && !redialBlocked ? (
            <button
              type="button"
              className="mini-btn primary"
              disabled={onOtherBot || leaving}
              onClick={() => void startVoiceCall(bot.id, bot.name)}
            >
              {t('再撥一通')}
            </button>
          ) : null}
          {phone.mode === 'stuck' ? (
            <button
              type="button"
              className="mini-btn primary"
              disabled={leaving}
              onClick={() => void leaveBotPhoneMode(botId)}
            >
              {leaving ? t('切回中…') : t('重試切回')}
            </button>
          ) : null}
          {phone.mode === 'switching' ? (
            <button
              type="button"
              className="mini-btn"
              disabled={leaving}
              onClick={() => void leaveBotPhoneMode(botId)}
            >
              {leaving ? t('切回中…') : t('取消並切回')}
            </button>
          ) : null}
          {phone.mode === 'on' && !confirming ? (
            <button
              type="button"
              className={`mini-btn${needsConfirm ? ' danger' : ''}`}
              disabled={leaving}
              onClick={onLeaveClick}
            >
              {leaving ? t('切回中…') : needsConfirm ? t('強制離開') : t('離開語音模式')}
            </button>
          ) : null}
        </div>
      </div>
      {confirming ? (
        <div className="phone-mode-confirm" role="group" aria-label={t('確認強制離開語音模式')}>
          <span className="phone-mode-confirm-text">{confirmText}</span>
          <div className="phone-mode-confirm-actions">
            <button type="button" className="mini-btn" disabled={leaving} onClick={() => setConfirmKey(null)}>
              {t('取消')}
            </button>
            <button
              type="button"
              className="mini-btn danger"
              disabled={leaving}
              onClick={() => {
                setConfirmKey(null)
                void leaveBotPhoneMode(botId)
              }}
            >
              {leaving ? t('切回中…') : t('確定強制離開')}
            </button>
          </div>
        </div>
      ) : null}
    </div>
  )
}

export function PhoneComposerNotice({ botId }: { botId: string }) {
  const t = useT()
  const mode = useStore((s) => s.bots.find((b) => b.id === botId)?.phone?.mode ?? 'off')
  if (mode === 'off') return null
  return (
    <div className="phone-composer-note" role="status" data-k="phone-composer-note">
      {mode === 'stuck'
        ? t('語音模式尚未切回：現在送出的訊息會先排隊，切回一般模式後自動送出。')
        : t('語音模式進行中：現在送出的訊息會先排隊，切回一般模式後自動送出。')}
    </div>
  )
}
