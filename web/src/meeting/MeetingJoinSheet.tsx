import { useEffect, useState, type FormEvent } from 'react'
import { useT } from '../lib/i18n'
import { joinMeetingAction, minimizeMeetingSheet, openPendingWishesCard, useMeetingStore } from './store'
import { isHttpsLink } from './types'
import { meetingCodeMessage, meetingReasonMessage } from './copy'

const PRESET_MINUTES = [15, 30, 60] as const

export function MeetingJoinSheet({ botId, botName }: { botId: string; botName: string }) {
  const t = useT()
  const meeting = useMeetingStore((s) => s.meeting)
  const busy = useMeetingStore((s) => s.busy)
  const localErrorCode = useMeetingStore((s) => s.localErrorCode)

  const [link, setLink] = useState('')
  const [password, setPassword] = useState('')
  const [minutes, setMinutes] = useState(30)
  const [briefingEdit, setBriefingEdit] = useState<string | null>(null)
  const [formError, setFormError] = useState<string | null>(null)

  const loadingBriefing = meeting?.bot_id === botId && meeting.state === 'briefing'
  const briefingFailed = meeting?.bot_id === botId && meeting.error?.code === 'briefing_failed'
  const serverBriefing = meeting?.bot_id === botId ? meeting.briefing : undefined
  const briefing = briefingEdit ?? serverBriefing ?? ''
  const hasPassword = password.trim().length > 0

  useEffect(() => () => setPassword(''), [])

  const onSubmit = async (e: FormEvent) => {
    e.preventDefault()
    if (!hasPassword) {
      setFormError(t('會議密碼不正確或缺少密碼，請重新輸入後再試。'))
      return
    }
    const trimmed = link.trim()
    if (!isHttpsLink(trimmed)) {
      setFormError(t('請輸入有效的 https:// 會議連結。'))
      return
    }
    setFormError(null)
    const clampedMinutes = Math.min(120, Math.max(5, Math.round(Number(minutes) || 30)))
    const pw = password
    setPassword('')
    await joinMeetingAction(botId, {
      link: trimmed,
      password: pw,
      minutes: clampedMinutes,
      briefing,
    })
  }

  return (
    <form className="mtg-form" onSubmit={(e) => void onSubmit(e)} noValidate>
      <div className="vc-head mtg-head-center">
        <div className="vc-head-title">
          <span className="vc-bot-name">{t('加入會議')}</span>
          <span className="mtg-head-sub">{botName}</span>
        </div>
      </div>

      <div className="mtg-notice" role="note">
        {t('Claude 只回答，不會動手做事。目前只支援你和 Claude 兩個人。')}
      </div>

      <div className="mtg-form-body">
        <label className="mtg-field">
          <span className="mtg-label">{t('會議連結')}</span>
          <input
            type="url"
            name="meeting-link"
            autoComplete="off"
            spellCheck={false}
            placeholder="https://…"
            value={link}
            onChange={(e) => {
              setLink(e.target.value)
              if (formError) setFormError(null)
            }}
            required
          />
        </label>

        <div className="mtg-row-two">
          <label className="mtg-field mtg-field-grow">
            <span className="mtg-label">{t('會議密碼（不會儲存）')}</span>
            <input
              type="password"
              name="meeting-password"
              autoComplete="off"
              value={password}
              onChange={(e) => {
                setPassword(e.target.value)
                if (formError) setFormError(null)
              }}
              required
            />
          </label>

          <label className="mtg-field mtg-field-mins">
            <span className="mtg-label">{t('時間上限（分）')}</span>
            <input
              type="number"
              name="meeting-minutes"
              min={5}
              max={120}
              value={minutes}
              onChange={(e) => setMinutes(Number(e.target.value))}
            />
          </label>
        </div>

        <div className="mtg-presets" role="group" aria-label={t('快速選擇時間上限')}>
          {PRESET_MINUTES.map((m) => (
            <button
              key={m}
              type="button"
              className={`mini-btn${minutes === m ? ' active' : ''}`}
              aria-pressed={minutes === m}
              onClick={() => setMinutes(m)}
            >
              {t('{n} 分鐘', { n: m })}
            </button>
          ))}
        </div>

        <label className="mtg-field mtg-field-briefing">
          <span className="mtg-label-row">
            <span className="mtg-label">{t('會前簡報（加入前可編輯）')}</span>
            {loadingBriefing ? <span className="mtg-briefing-status">{t('正在整理會前簡報…')}</span> : null}
          </span>
          <textarea
            name="meeting-briefing"
            rows={5}
            placeholder={loadingBriefing ? t('正在從 {name} 整理專案背景與專有名詞…', { name: botName }) : t('可補充角色、限制與專有名詞')}
            value={briefing}
            onChange={(e) => {
              setBriefingEdit(e.target.value)
            }}
          />
        </label>

        {briefingFailed ? (
          <p className="mtg-inline-warn" role="status">
            {meetingReasonMessage({ state: 'ready', error: { code: 'briefing_failed', message: '' } }, t)}
          </p>
        ) : null}

        {formError || localErrorCode ? (
          <div className="mtg-inline-error" role="alert">
            <span>{formError ?? meetingCodeMessage(localErrorCode, t, true)}</span>
            {localErrorCode === 'meeting_wishes_open' ? (
              <button
                type="button"
                className="btn primary mtg-inline-action"
                data-k="meeting-open-wishes"
                onClick={() => void openPendingWishesCard()}
              >
                {t('前往上一場的待辦建議')}
              </button>
            ) : null}
          </div>
        ) : null}
      </div>

      <div className="vc-controls mtg-form-actions">
        <button
          type="button"
          className="btn vc-ended-btn"
          onClick={() => {
            setPassword('')
            minimizeMeetingSheet()
          }}
        >
          {t('取消')}
        </button>
        <button type="submit" className="btn primary vc-ended-btn" data-k="meeting-submit" disabled={busy || !hasPassword}>
          {busy ? t('加入中…') : t('加入')}
        </button>
      </div>
    </form>
  )
}
