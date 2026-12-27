import { useEffect, useState, type FormEvent } from 'react'
import { useT } from '../lib/i18n'
import {
  joinMeetingAction,
  minimizeMeetingSheet,
  openPendingWishesCard,
  retryMeetingBriefing,
  useMeetingStore,
} from './store'
import { isHttpsLink } from './types'
import { meetingCodeMessage, meetingReasonMessage } from './copy'

const PRESET_MINUTES = [15, 30, 60] as const

export function MeetingJoinSheet({ botId, botName }: { botId: string; botName: string }) {
  const t = useT()
  const meeting = useMeetingStore((s) => s.meeting)
  const retryDraft = useMeetingStore((s) => s.retryDraft)
  const busy = useMeetingStore((s) => s.busy)
  const localError = useMeetingStore((s) => s.localError)

  const initialDraft = retryDraft?.botId === botId ? retryDraft : null
  const [link, setLink] = useState(() => initialDraft?.link ?? '')
  const [password, setPassword] = useState('')
  const [minutes, setMinutes] = useState(() => initialDraft?.minutes ?? 30)
  const [briefingEdit, setBriefingEdit] = useState<string | null>(() => (initialDraft?.briefing ? initialDraft.briefing : null))
  const [formError, setFormError] = useState<string | null>(null)

  const loadingBriefing = meeting?.bot_id === botId && meeting.state === 'briefing'
  const briefingFailed = meeting?.bot_id === botId && (meeting.state === 'failed' || Boolean(meeting.error))
  const serverBriefing = meeting?.bot_id === botId ? meeting.briefing : undefined
  const briefing = briefingEdit ?? serverBriefing ?? ''
  const hasLink = link.trim().length > 0
  const hasPassword = password.trim().length > 0
  const hasBriefing = briefing.trim().length > 0

  useEffect(() => () => setPassword(''), [])

  const disabledReason = loadingBriefing
    ? t('正在整理會前簡報，完成後即可加入。')
    : !hasBriefing
      ? t('請先填寫會前簡報。')
      : !hasLink && !hasPassword
        ? t('請先輸入會議連結與密碼。')
        : !hasLink
          ? t('請先輸入會議連結。')
          : !hasPassword
            ? t('請先輸入會議密碼。')
            : null

  const joinDisabled = busy || loadingBriefing || !hasPassword || !hasBriefing

  const onSubmit = async (e: FormEvent) => {
    e.preventDefault()
    if (loadingBriefing) return
    if (!hasBriefing) {
      setFormError(t('請先填寫會前簡報。'))
      return
    }
    if (!hasPassword) {
      setFormError(t('請輸入有效的會議密碼。'))
      return
    }
    const trimmed = link.trim()
    if (!isHttpsLink(trimmed)) {
      setFormError(t('請輸入有效的 https:// 會議連結。'))
      return
    }
    setFormError(null)
    const clampedMinutes = Math.min(120, Math.max(5, Math.round(Number(minutes) || 30)))
    const ok = await joinMeetingAction(botId, {
      link: trimmed,
      password,
      minutes: clampedMinutes,
      briefing,
    })
    if (ok) {
      setPassword('')
    }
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
            {loadingBriefing ? (
              <span className="mtg-briefing-status">{t('正在整理會前簡報…')}</span>
            ) : briefingFailed ? (
              <button
                type="button"
                className="mini-btn mtg-retry-briefing"
                data-k="meeting-retry-briefing"
                onClick={() => retryMeetingBriefing(botId)}
              >
                {t('重新整理簡報')}
              </button>
            ) : null}
          </span>
          <textarea
            name="meeting-briefing"
            rows={5}
            placeholder={loadingBriefing ? t('正在從 {name} 整理專案背景與專有名詞…', { name: botName }) : t('可補充角色、限制與專有名詞')}
            value={briefing}
            onChange={(e) => {
              setBriefingEdit(e.target.value)
              if (formError) setFormError(null)
            }}
          />
        </label>

        {briefingFailed && meeting ? (
          <div className="mtg-inline-warn" role="status" data-k="meeting-briefing-error">
            <span>{meetingReasonMessage(meeting, t)}</span>
          </div>
        ) : null}

        {formError || localError ? (
          <div className="mtg-inline-error" role="alert">
            <span>{formError ?? meetingCodeMessage(localError?.code, t, true, localError?.message)}</span>
            {localError?.code === 'meeting_wishes_open' ? (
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

      {disabledReason ? (
        <p className="mtg-join-hint" role="status" data-k="meeting-join-hint">
          {disabledReason}
        </p>
      ) : null}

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
        <button type="submit" className="btn primary vc-ended-btn" data-k="meeting-submit" disabled={joinDisabled}>
          {busy ? t('加入中…') : t('加入')}
        </button>
      </div>
    </form>
  )
}
