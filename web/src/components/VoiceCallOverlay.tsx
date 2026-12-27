import { useCallback, useEffect, useRef, useState } from 'react'
import { useT } from '../lib/i18n'
import { isImeEnter } from '../lib/ime'
import { useDialogFocus } from '../hooks/useDialogFocus'
import { useHoldToConfirm } from '../hooks/useHoldToConfirm'
import { useStore } from '../store/store'
import {
  closePhoneNotReady,
  dismissVoiceCallEnded,
  hangupVoiceCall,
  isVoiceCallLive,
  minimizeVoiceCallSheet,
  openVoiceCallSheet,
  startVoiceCall,
  toggleVoiceCallMute,
  useVoiceCallStore,
  type VoiceCallPhase,
} from '../store/voiceCall'
import { callSpeaker, formatCallClock, phoneNotReadyCopy, voiceCallCanRedial, voiceCallEndedMessage, voiceCallFixCommands, voiceCallStateLabel } from './voiceCallCopy'
import { inVoiceCallBarSlot, useVoiceCallBarSlot } from '../store/voiceCallBarSlot'
import { useCallTalkLive } from '../store/callTalkLive'
import { CallTalkLines } from './CallTalkLines'
import './voiceCall.css'

const MIC_ON_ICON = (
  <svg width="20" height="20" viewBox="0 0 24 24" fill="none" stroke="currentColor" strokeWidth="2" strokeLinecap="round" strokeLinejoin="round" aria-hidden="true">
    <path d="M12 2a3 3 0 0 0-3 3v7a3 3 0 0 0 6 0V5a3 3 0 0 0-3-3z" />
    <path d="M19 10v2a7 7 0 0 1-14 0v-2" />
    <line x1="12" y1="19" x2="12" y2="22" />
  </svg>
)

const MIC_OFF_ICON = (
  <svg width="20" height="20" viewBox="0 0 24 24" fill="none" stroke="currentColor" strokeWidth="2" strokeLinecap="round" strokeLinejoin="round" aria-hidden="true">
    <line x1="2" y1="2" x2="22" y2="22" />
    <path d="M18.89 13.23A7.12 7.12 0 0 0 19 12v-2" />
    <path d="M5 10v2a7 7 0 0 0 12 5" />
    <path d="M15 9.34V5a3 3 0 0 0-5.68-1.33" />
    <path d="M9 9v3a3 3 0 0 0 5.12 2.12" />
    <line x1="12" y1="19" x2="12" y2="22" />
  </svg>
)

const HANGUP_ICON = (
  <svg width="20" height="20" viewBox="0 0 24 24" fill="none" stroke="currentColor" strokeWidth="2" strokeLinecap="round" strokeLinejoin="round" aria-hidden="true">
    <path d="M10.68 13.31a16 16 0 0 0 3.41 2.6l1.27-1.27a2 2 0 0 1 2.11-.45 12.84 12.84 0 0 0 2.81.7 2 2 0 0 1 1.72 2v3a2 2 0 0 1-2.18 2 19.79 19.79 0 0 1-8.63-3.07 19.42 19.42 0 0 1-3.33-2.67m-2.67-3.34a19.79 19.79 0 0 1-3.07-8.63A2 2 0 0 1 4.11 2h3a2 2 0 0 1 2 1.72 12.84 12.84 0 0 0 .7 2.81 2 2 0 0 1-.45 2.11L8.09 9.91" />
    <line x1="23" y1="1" x2="1" y2="23" />
  </svg>
)

const MINIMIZE_ICON = (
  <svg width="20" height="20" viewBox="0 0 24 24" fill="none" stroke="currentColor" strokeWidth="2" strokeLinecap="round" strokeLinejoin="round" aria-hidden="true">
    <path d="m6 9 6 6 6-6" />
  </svg>
)

function phaseGlyph(phase: VoiceCallPhase): string {
  switch (phase) {
    case 'connecting':
    case 'reconnecting':
      return '◌'
    case 'listening':
      return '●'
    case 'thinking':
      return '⋯'
    case 'speaking':
      return '◉'
    case 'unknown':
      return '?'
    case 'ended':
      return '■'
    default:
      return ''
  }
}

function isTopDialog(sheet: HTMLElement | null): boolean {
  const dialog = sheet?.closest<HTMLElement>('[aria-modal="true"], dialog[open]')
  if (!dialog) return false
  const modals = document.querySelectorAll<HTMLElement>('[aria-modal="true"], dialog[open]')
  return modals.length > 0 && modals[modals.length - 1] === dialog
}

export function VoiceCallOverlay() {
  const t = useT()
  const botId = useVoiceCallStore((s) => s.botId)
  const botName = useVoiceCallStore((s) => s.botName)
  const phase = useVoiceCallStore((s) => s.phase)
  const muted = useVoiceCallStore((s) => s.muted)
  const attention = useVoiceCallStore((s) => s.attention)
  const toolsBlocked = useVoiceCallStore((s) => s.toolsBlocked)
  const endingSoonSecs = useVoiceCallStore((s) => s.endingSoonSecs)
  const endedReason = useVoiceCallStore((s) => s.endedReason)
  const endedDetail = useVoiceCallStore((s) => s.endedDetail)
  const stillRecording = useVoiceCallStore((s) => s.stillRecording)
  const macInput = useVoiceCallStore((s) => s.macInput)
  const startedAt = useVoiceCallStore((s) => s.startedAt)
  const reconnectUntil = useVoiceCallStore((s) => s.reconnectUntil)
  const sheetOpen = useVoiceCallStore((s) => s.sheetOpen)
  const notReadyBotId = useVoiceCallStore((s) => s.notReadyBotId)
  const notReadyBot = useStore((s) => (notReadyBotId ? s.bots.find((b) => b.id === notReadyBotId) ?? null : null))
  const platform = useStore((s) => s.platform)
  const restartBot = useStore((s) => s.restartBot)
  const restartBusy = useStore((s) => (botId ? s.busy[`restart:${botId}`] === true : false))
  const selectBot = useStore((s) => s.selectBot)
  const closeShellView = useStore((s) => s.closeShellView)
  const setRightTab = useStore((s) => s.setRightTab)

  const callId = useVoiceCallStore((s) => s.callId)
  const talk = useCallTalkLive(botId, callId)
  const working = useStore((s) => (botId ? s.runs[botId]?.agent_status === 'working' : false))
  const said = talk?.lines ?? []
  const lastSaid = said[said.length - 1]

  const live = isVoiceCallLive(phase)
  const barSlot = useVoiceCallBarSlot()
  const sheetRef = useRef<HTMLDivElement>(null)
  const cancelBtnRef = useRef<HTMLButtonElement>(null)
  const minimizeBtnRef = useRef<HTMLButtonElement>(null)
  const notReadyRef = useRef<HTMLDivElement>(null)
  const swallowRef = useRef<{ pointerId: number | null; until: number }>({ pointerId: null, until: 0 })
  const hangupByHold = useCallback((pointerId: number | null) => {
    if (pointerId !== null) swallowRef.current = { pointerId, until: 0 }
    hangupVoiceCall()
  }, [])
  const sheetHangupHold = useHoldToConfirm(hangupByHold)
  const barHangupHold = useHoldToConfirm(hangupByHold)
  useEffect(() => {
    const onLift = (e: PointerEvent) => {
      const s = swallowRef.current
      if (s.pointerId === null || e.pointerId !== s.pointerId) return
      swallowRef.current = { pointerId: null, until: Date.now() + 400 }
    }
    const disarm = () => {
      swallowRef.current = { pointerId: null, until: 0 }
    }
    const onVis = () => {
      if (document.hidden) disarm()
    }
    const swallow = (e: MouseEvent) => {
      const s = swallowRef.current
      if (s.pointerId === null && Date.now() > s.until) return
      e.preventDefault()
      e.stopPropagation()
    }
    window.addEventListener('pointerdown', disarm, true)
    window.addEventListener('pointerup', onLift, true)
    window.addEventListener('pointercancel', onLift, true)
    window.addEventListener('click', swallow, true)
    document.addEventListener('visibilitychange', onVis)
    return () => {
      window.removeEventListener('pointerdown', disarm, true)
      window.removeEventListener('pointerup', onLift, true)
      window.removeEventListener('pointercancel', onLift, true)
      window.removeEventListener('click', swallow, true)
      document.removeEventListener('visibilitychange', onVis)
      disarm()
    }
  }, [])
  const notReadyOpen = Boolean(notReadyBot?.voiceCall && !notReadyBot.voiceCall.ready)
  useDialogFocus(sheetOpen, sheetRef, {
    initialFocus: () => (phase === 'ended' ? cancelBtnRef.current : minimizeBtnRef.current),
  })
  useDialogFocus(notReadyOpen, notReadyRef)
  const [now, setNow] = useState(() => Date.now())

  useEffect(() => {
    if (!sheetOpen || phase !== 'ended') return
    const sheet = sheetRef.current
    const safeBtn = cancelBtnRef.current
    if (!sheet || !safeBtn || !isTopDialog(sheet)) return
    const active = document.activeElement
    if (active && active !== document.body && sheet.contains(active)) return
    safeBtn.focus()
  }, [sheetOpen, phase])

  useEffect(() => {
    if (!sheetOpen || phase !== 'ended') return
    const onKey = (e: KeyboardEvent) => {
      if (e.key !== 'Escape' || e.defaultPrevented || isImeEnter(e)) return
      const sheet = sheetRef.current
      const dialog = sheet?.closest<HTMLElement>('[aria-modal="true"], dialog[open]')
      if (!dialog || !isTopDialog(sheet)) return
      const targetDialog = e.target instanceof Element
        ? e.target.closest<HTMLElement>('[aria-modal="true"], dialog[open], [role="dialog"]')
        : null
      if (targetDialog && targetDialog !== dialog && !dialog.contains(targetDialog)) return
      const activeDialog = document.activeElement instanceof Element
        ? document.activeElement.closest<HTMLElement>('[aria-modal="true"], dialog[open], [role="dialog"]')
        : null
      if (activeDialog && activeDialog !== dialog && !dialog.contains(activeDialog)) return
      e.preventDefault()
      dismissVoiceCallEnded()
    }
    window.addEventListener('keydown', onKey)
    return () => window.removeEventListener('keydown', onKey)
  }, [sheetOpen, phase])

  useEffect(() => {
    if (!live) return
    const id = setInterval(() => setNow(Date.now()), 500)
    return () => clearInterval(id)
  }, [live])

  if (phase === 'idle' && !notReadyOpen) return null

  const elapsed = startedAt ? formatCallClock(Math.max(0, now - startedAt)) : '00:00'
  const reconnectLeft = reconnectUntil ? Math.max(0, Math.ceil((reconnectUntil - now) / 1000)) : 10
  const stateLabel =
    phase === 'reconnecting'
      ? t('重新連線中（剩 {secs} 秒）', { secs: reconnectLeft })
      : voiceCallStateLabel(phase, t)

  const jumpToBot = () => {
    if (botId) {
      closeShellView()
      selectBot(botId)
      setRightTab('chat')
    }
    minimizeVoiceCallSheet()
  }

  const restartForCalls = async () => {
    if (botId && (await restartBot(botId))) dismissVoiceCallEnded()
  }

  const notReadyCopy = notReadyOpen && notReadyBot?.voiceCall ? phoneNotReadyCopy(notReadyBot.voiceCall.reason, t, platform) : null
  const showEndedDetail = Boolean(endedDetail)
  const needsRestart = endedReason === 'bot_needs_restart'
  const fixCommands = voiceCallFixCommands(endedReason)
  const needsScreen = stillRecording || endedReason === 'bot_screen_prompt' || endedReason === 'bot_dialog'

  return (
    <>
      {live ? inVoiceCallBarSlot(barSlot,
        <div className={`vc-bar vc-phase-${phase}${attention ? ' has-attention' : ''}${lastSaid ? ' has-caption' : ''}`} role="status" aria-live="polite">
          <button type="button" className="vc-bar-main" onClick={openVoiceCallSheet}>
            <span className="vc-bar-dot" aria-hidden="true">{phaseGlyph(phase)}</span>
            <span className="vc-bar-name">{botName ?? botId}</span>
            <span className="vc-bar-state">{stateLabel}</span>
            {lastSaid ? (
              <span className="vc-bar-caption" aria-live="off" title={t('語音辨識，可能聽錯')}>
                {callSpeaker(lastSaid, t)}: {lastSaid.text}
              </span>
            ) : null}
            {muted ? <span className="vc-pill muted">{t('已靜音')}</span> : null}
            {attention ? <span className="vc-pill attention">{t('需確認')}</span> : null}
            <span className="vc-bar-clock">{elapsed}</span>
          </button>
          <div className="vc-bar-actions">
            {attention ? (
              <button type="button" className="mini-btn primary" onClick={jumpToBot}>
                {t('去看畫面')}
              </button>
            ) : null}
            <button type="button" className={`vc-bar-icon-btn hangup${barHangupHold.holding ? ' holding' : ''}`} aria-label={t('掛斷通話（按住 1 秒）')} title={t('掛斷通話（按住 1 秒）')} {...barHangupHold.bind}>
              {barHangupHold.holding ? (
                <svg className="vc-hold-ring" viewBox="0 0 44 44" aria-hidden="true">
                  <circle cx="22" cy="22" r="19" fill="none" strokeWidth="3" transform="rotate(-90 22 22)" />
                </svg>
              ) : null}
              {HANGUP_ICON}
              {barHangupHold.showHint ? <span className="vc-hold-bubble">{t('按住才會掛斷')}</span> : null}
              <span className="vc-sr-only" aria-live="polite">{barHangupHold.showHint ? t('按住才會掛斷') : ''}</span>
            </button>
            <button
              type="button"
              className={`vc-bar-icon-btn mute${muted ? ' on' : ''}`}
              aria-pressed={muted}
              aria-label={muted ? t('取消靜音') : t('靜音')}
              title={muted ? t('取消靜音') : t('靜音')}
              onClick={toggleVoiceCallMute}
            >
              {muted ? MIC_OFF_ICON : MIC_ON_ICON}
            </button>
          </div>
        </div>,
      ) : null}

      {sheetOpen ? (
        <div className="vc-backdrop" role="dialog" aria-modal="true" aria-label={t('{name} 語音通話', { name: botName ?? '' })}>
          <div ref={sheetRef} className={`vc-sheet vc-phase-${phase}${attention ? ' has-attention' : ''}`}>
            <div className="vc-head">
              <div className="vc-head-title">
                <span className="vc-bot-name">{botName ?? botId}</span>
              </div>
            </div>

            <div className={`vc-talk-zone${said.length > 0 ? ' has-talk' : ''}`}>
              {phase === 'ended' ? (
                <div className="vc-ended-box">
                  <p className="vc-ended-reason">{voiceCallEndedMessage(endedReason, t, platform)}</p>
                  {fixCommands ? <pre className="vc-ended-detail vc-fix-commands">{fixCommands}</pre> : null}
                  {stillRecording ? (
                    <p className="vc-ended-reason" role="alert">{t('Mac 上的 Claude 還佔著麥克風。請點「前往 Bot 畫面」停止這顆 Bot（或在終端機按 ctrl+x 再按 h），停下後麥克風會自動換回原本的。')}</p>
                  ) : null}
                  {macInput === 'other' ? (
                    <p className="vc-ended-reason" role="alert">{t('Mac 原本的麥克風已經不在，輸入裝置改成另一個麥克風了；要用別的請到 Mac 的「聲音」設定裡選。')}</p>
                  ) : null}
                  {macInput === 'none' ? (
                    <p className="vc-ended-reason" role="alert">{t('Mac 原本的麥克風已不在，也找不到其他麥克風，目前暫時停在通話用音訊（BlackHole）；接上麥克風後會自動切回。')}</p>
                  ) : null}
                  {showEndedDetail ? <pre className="vc-ended-detail">{endedDetail}</pre> : null}
                </div>
              ) : null}
              {said.length > 0 ? (
                <CallTalkLines key={callId} lines={said} />
              ) : (
                <div className="vc-talk-orb-wrap">
                  <div className={`vc-orb vc-orb-large vc-phase-${phase}${muted ? ' muted' : ''}`} aria-hidden="true">
                    <span className="vc-orb-glyph">{phaseGlyph(phase)}</span>
                  </div>
                </div>
              )}
            </div>

            <div className="vc-notices">
              {endingSoonSecs !== null && live ? (
                <div className="vc-banner warn" role="status">
                  <span aria-hidden="true">⚠</span>
                  <span>{t('通話將在約 {secs} 秒後達 30 分鐘上限。', { secs: endingSoonSecs })}</span>
                </div>
              ) : null}
              {attention && live ? (
                <div className="vc-banner attention" role="alert">
                  <div className="vc-banner-text">
                    <strong>{t('需要到畫面處理確認')}</strong>
                    <span>{t('Bot 畫面上有權限或確認對話框正在等待；語音無法核准，請切換到 Bot 畫面操作。')}</span>
                  </div>
                  <button type="button" className="btn primary" onClick={jumpToBot}>
                    {t('前往 Bot 畫面')}
                  </button>
                </div>
              ) : null}
              {toolsBlocked && live ? (
                <p className="vc-subtext vc-tools-note" role="status">{t('可以正常對話，但需要操作工具的要求目前會被拒絕。')}</p>
              ) : null}
              {phase === 'reconnecting' ? (
                <p className="vc-subtext">{t('重連期間麥克風暫停送出音訊，10 秒內會自動恢復。')}</p>
              ) : null}
              {live && working ? (
                <p className="vc-subtext vc-late-note">{t('Claude 正在做事，這段時間說的話會晚一點才出現。')}</p>
              ) : said.length > 0 ? (
                <p className="vc-subtext">{t('語音辨識，可能聽錯')}</p>
              ) : null}
            </div>

            <div className="vc-status-line" role="status" aria-live="polite">
              <span className={`vc-orb vc-orb-small vc-phase-${phase}${muted ? ' muted' : ''}`} aria-hidden="true">
                <span className="vc-orb-glyph">{phaseGlyph(phase)}</span>
              </span>
              <span className="vc-state-text">{stateLabel}</span>
              {muted && live ? <span className="vc-pill muted">{t('已靜音')}</span> : null}
              {startedAt ? <span className="vc-clock">{elapsed}</span> : null}
            </div>

            <div className="vc-controls">
              {live ? (
                <>
                  <button type="button" className={`vc-ctrl-btn hangup${sheetHangupHold.holding ? ' holding' : ''}`} aria-label={t('掛斷通話（按住 1 秒）')} title={t('掛斷通話（按住 1 秒）')} {...sheetHangupHold.bind}>
                    <span className="vc-hold-icon-wrap">
                      {sheetHangupHold.holding ? (
                        <svg className="vc-hold-ring" viewBox="0 0 44 44" aria-hidden="true">
                          <circle cx="22" cy="22" r="19" fill="none" strokeWidth="3" transform="rotate(-90 22 22)" />
                        </svg>
                      ) : null}
                      {HANGUP_ICON}
                    </span>
                    <span>{sheetHangupHold.showHint ? t('按住才會掛斷') : t('掛斷')}</span>
                    <span className="vc-sr-only" aria-live="polite">{sheetHangupHold.showHint ? t('按住才會掛斷') : ''}</span>
                  </button>
                  <button ref={minimizeBtnRef} type="button" className="vc-ctrl-btn minimize" onClick={minimizeVoiceCallSheet}>
                    {MINIMIZE_ICON}
                    <span>{t('縮小')}</span>
                  </button>
                  <button
                    type="button"
                    className={`vc-ctrl-btn mute${muted ? ' on' : ''}`}
                    aria-pressed={muted}
                    onClick={toggleVoiceCallMute}
                  >
                    {muted ? MIC_OFF_ICON : MIC_ON_ICON}
                    <span>{muted ? t('取消靜音') : t('靜音')}</span>
                  </button>
                </>
              ) : (
                <>
                  {needsRestart ? (
                    <button
                      type="button"
                      className="btn primary vc-ended-btn"
                      data-k="voice-call-restart"
                      disabled={restartBusy}
                      onClick={() => void restartForCalls()}
                    >
                      {restartBusy ? t('重啟中…') : t('重啟 Bot')}
                    </button>
                  ) : needsScreen ? (
                    <button type="button" className="btn primary vc-ended-btn" onClick={() => { jumpToBot(); dismissVoiceCallEnded() }}>
                      {t('前往 Bot 畫面')}
                    </button>
                  ) : botId && botName && voiceCallCanRedial(endedReason) ? (
                    <button type="button" className="btn primary vc-ended-btn" onClick={() => void startVoiceCall(botId, botName)}>
                      {t('重撥')}
                    </button>
                  ) : null}
                  <button ref={cancelBtnRef} type="button" className="btn vc-ended-btn" onClick={dismissVoiceCallEnded}>
                    {t('關閉')}
                  </button>
                </>
              )}
            </div>
          </div>
        </div>
      ) : null}

      {notReadyOpen && notReadyCopy ? (
        <div className="vc-backdrop" role="dialog" aria-modal="true" aria-label={notReadyCopy.title}>
          <div ref={notReadyRef} className="vc-sheet vc-not-ready-sheet" data-k="phone-not-ready-dialog">
            <div className="vc-head">
              <div className="vc-head-title">
                <span className="vc-bot-name">{notReadyBot?.name ?? ''}</span>
              </div>
            </div>
            <div className="vc-body">
              <div className="vc-orb vc-orb-warn" aria-hidden="true">
                <span className="vc-orb-glyph">⚠</span>
              </div>
              <div className="vc-status-line">
                <span className="vc-state-text">{notReadyCopy.title}</span>
              </div>
              <p className="vc-subtext">{notReadyCopy.body}</p>
            </div>
            <div className="vc-controls">
              <button type="button" className="btn vc-ended-btn" onClick={closePhoneNotReady}>
                {t('關閉')}
              </button>
            </div>
          </div>
        </div>
      ) : null}
    </>
  )
}
