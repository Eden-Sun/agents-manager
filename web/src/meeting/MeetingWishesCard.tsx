import { useState } from 'react'
import { useT } from '../lib/i18n'
import { useStore } from '../store/store'
import { meetingReasonMessage, meetingStateLabel } from './copy'
import { markMeetingWishesHandled, openMeetingSetup, openPendingWishesCard, sendMeetingWishToBot, useMeetingStore } from './store'
import type { Meeting } from './types'

export function MeetingWishesCard({ meeting, botName }: { meeting: Meeting; botName: string }) {
  const t = useT()
  const sendPrompt = useStore((s) => s.sendPrompt)
  const sentWishIds = useMeetingStore((s) => s.sentWishIds)
  const sendingWishId = useMeetingStore((s) => s.sendingWishId)
  const busy = useMeetingStore((s) => s.busy)

  const wishes = meeting.wishes ?? []
  const [edits, setEdits] = useState<Record<string, string>>({})

  const failed = meeting.state === 'failed'
  const hasWishes = !failed && wishes.length > 0
  const reason = meetingReasonMessage(meeting, t)

  const sendOne = async (wishId: string, fallbackText: string) => {
    const text = edits[wishId] ?? fallbackText
    await sendMeetingWishToBot(wishId, text, async (id, prompt) => {
      const ok = await sendPrompt(id, prompt)
      return ok !== false
    })
  }

  return (
    <div className="mtg-ended">
      <div className="vc-head">
        <span />
        <div className="vc-head-title">
          <span className="vc-bot-name">{meetingStateLabel(meeting.state, null, t)}</span>
          <span className="mtg-head-sub">{botName}</span>
        </div>
        <button
          type="button"
          className="mini-btn"
          aria-label={t('關閉')}
          disabled={busy}
          onClick={() => void markMeetingWishesHandled()}
        >
          ✕
        </button>
      </div>

      <div className="mtg-ended-body">
        <div className={`mtg-reason-box${failed ? ' failed' : ''}`} role={failed ? 'alert' : 'status'}>
          {reason}
        </div>

        {hasWishes ? (
          <section className="mtg-wishes" aria-label={t('會後待辦建議')}>
            <div className="mtg-wishes-head">
              <strong>{t('會後待辦建議')}</strong>
              <span className="mtg-wishes-hint">{t('以下事項尚未送出，確認或編輯後點按才會交給 Bot。')}</span>
            </div>
            <ul className="mtg-wishes-list">
              {wishes.map((w, idx) => {
                const sent = Boolean(sentWishIds[w.id])
                const sending = sendingWishId === w.id
                const value = edits[w.id] ?? w.text
                return (
                  <li key={w.id} className={`mtg-wish-item${sent ? ' sent' : ''}`}>
                    <textarea
                      aria-label={t('待辦項目 {n}', { n: idx + 1 })}
                      rows={2}
                      value={value}
                      disabled={sent || sending}
                      onChange={(e) => setEdits((d) => ({ ...d, [w.id]: e.target.value }))}
                    />
                    <div className="mtg-wish-actions">
                      {sent ? (
                        <span className="mtg-wish-sent">{t('已交給 {name}', { name: botName })}</span>
                      ) : (
                        <button
                          type="button"
                          className="btn primary"
                          data-k={`meeting-wish-send-${w.id}`}
                          disabled={sending || !value.trim()}
                          onClick={() => void sendOne(w.id, w.text)}
                        >
                          {sending ? t('送出中…') : t('交給 {name}', { name: botName })}
                        </button>
                      )}
                    </div>
                  </li>
                )
              })}
            </ul>
          </section>
        ) : null}
      </div>

      <div className="vc-controls mtg-form-actions">
        {failed && meeting.error?.code === 'meeting_wishes_open' ? (
          <button
            type="button"
            className="btn primary vc-ended-btn"
            data-k="meeting-open-wishes"
            onClick={() => void openPendingWishesCard()}
          >
            {t('前往上一場的待辦建議')}
          </button>
        ) : failed ? (
          <button
            type="button"
            className="btn primary vc-ended-btn"
            onClick={() => openMeetingSetup(meeting.bot_id, botName)}
          >
            {t('再試一次')}
          </button>
        ) : null}
        <button
          type="button"
          className="btn vc-ended-btn"
          data-k="meeting-dismiss"
          disabled={busy}
          onClick={() => void markMeetingWishesHandled()}
        >
          {hasWishes ? t('不用了') : t('關閉')}
        </button>
      </div>
    </div>
  )
}
