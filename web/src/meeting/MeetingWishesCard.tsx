import { useEffect, useState } from 'react'
import { useT } from '../lib/i18n'
import { isImeEnter } from '../lib/ime'
import { useStore } from '../store/store'
import { meetingCodeMessage, meetingReasonMessage, meetingStateLabel } from './copy'
import {
  closeCompletedWishesCard,
  dismissSingleMeetingWish,
  markAllMeetingWishesHandled,
  minimizeMeetingSheet,
  openMeetingSetup,
  openPendingWishesCard,
  sendMeetingWishToBot,
  useMeetingStore,
} from './store'
import { meetingHadJoined, openWishesCount, type Meeting } from './types'

function autoRows(text: string): number {
  const lines = text.split('\n').reduce((sum, line) => sum + Math.max(1, Math.ceil(line.length / 26)), 0)
  return Math.max(2, Math.min(10, lines))
}

export function MeetingWishesCard({ meeting, botName }: { meeting: Meeting; botName: string }) {
  const t = useT()
  const sendPrompt = useStore((s) => s.sendPrompt)
  const sentWishIds = useMeetingStore((s) => s.sentWishIds)
  const sendingWishId = useMeetingStore((s) => s.sendingWishId)
  const dismissingWishIndex = useMeetingStore((s) => s.dismissingWishIndex)
  const captionsCount = useMeetingStore((s) => s.captions.length)
  const hadJoinedInSession = useMeetingStore((s) => s.hadJoined)
  const wishesDone = useMeetingStore((s) => s.wishesDone)
  const wishesError = useMeetingStore((s) => s.wishesError)
  const busy = useMeetingStore((s) => s.busy)

  const wishes = meeting.wishes ?? []
  const handledSet = new Set(meeting.wishes_handled ?? [])
  const [edits, setEdits] = useState<Record<string, string>>({})
  const [rowErrors, setRowErrors] = useState<Record<string, string>>({})
  const [confirmDiscardAll, setConfirmDiscardAll] = useState(false)

  const failed = meeting.state === 'failed'
  const hadJoined = meetingHadJoined(meeting, captionsCount, hadJoinedInSession)
  const openCount = openWishesCount(meeting)
  const hasWishesList = wishes.length > 0
  const hasOpenWishes = openCount > 0
  const title = failed ? (hadJoined ? t('會議中斷') : t('無法加入會議')) : meetingStateLabel(meeting.state, null, t)
  const reason = meetingReasonMessage(meeting, t)

  useEffect(() => {
    const onKey = (e: KeyboardEvent) => {
      if (e.key !== 'Escape' || e.defaultPrevented || isImeEnter(e)) return
      e.preventDefault()
      if (wishesDone) {
        closeCompletedWishesCard()
      } else {
        minimizeMeetingSheet()
      }
    }
    window.addEventListener('keydown', onKey)
    return () => window.removeEventListener('keydown', onKey)
  }, [wishesDone])

  const sendOne = async (wishId: string, wishIndex: number, fallbackText: string) => {
    const text = edits[wishId] ?? fallbackText
    setRowErrors((prev) => {
      if (!prev[wishId]) return prev
      const next = { ...prev }
      delete next[wishId]
      return next
    })
    setConfirmDiscardAll(false)
    const res = await sendMeetingWishToBot(wishId, wishIndex, text, async (id, prompt) => {
      const ok = await sendPrompt(id, prompt, [], false, true, undefined, true)
      return ok !== false
    })
    if (!res.ok) {
      const msg = res.error?.message || (res.error?.code ? meetingCodeMessage(res.error.code, t, true, res.error.message) : t('無法交給 {name}，請稍後再試。', { name: botName }))
      setRowErrors((prev) => ({ ...prev, [wishId]: msg }))
    }
  }

  return (
    <div className="mtg-ended">
      <div className="vc-head mtg-head-center">
        <div className="vc-head-title">
          <span className="vc-bot-name" data-k="meeting-ended-title">{title}</span>
          <span className="mtg-head-sub">{botName}</span>
        </div>
      </div>

      <div className="mtg-ended-body">
        <div className={`mtg-reason-box${failed ? ' failed' : ''}`} role={failed ? 'alert' : 'status'}>
          {reason}
        </div>

        {wishesDone ? (
          <div className="mtg-wishes-done" role="status" data-k="meeting-wishes-done">
            <strong>{t('都處理完了')}</strong>
          </div>
        ) : hasWishesList ? (
          <section className="mtg-wishes" aria-label={t('會後待辦建議')}>
            <div className="mtg-wishes-head">
              <strong>{t('會後待辦建議')}</strong>
              <span className="mtg-wishes-hint">{t('以下事項尚未送出，確認或編輯後點按才會交給 Bot。')}</span>
            </div>
            <ul className="mtg-wishes-list">
              {wishes.map((w, idx) => {
                const sent = Boolean(sentWishIds[w.id])
                const handled = sent || handledSet.has(w.index)
                const sending = sendingWishId === w.id
                const dismissing = dismissingWishIndex === w.index
                const value = edits[w.id] ?? w.text
                const rowErr = rowErrors[w.id]
                return (
                  <li key={w.id} className={`mtg-wish-item${handled ? ' sent' : ''}`} data-k={`meeting-wish-row-${w.id}`}>
                    <textarea
                      aria-label={t('待辦項目 {n}', { n: idx + 1 })}
                      rows={autoRows(value)}
                      value={value}
                      disabled={handled || sending || dismissing}
                      onChange={(e) => {
                        setEdits((d) => ({ ...d, [w.id]: e.target.value }))
                        if (rowErr) {
                          setRowErrors((prev) => {
                            const next = { ...prev }
                            delete next[w.id]
                            return next
                          })
                        }
                      }}
                    />
                    {!handled && rowErr ? (
                      <p className="mtg-wish-row-error" role="alert" data-k={`meeting-wish-error-${w.id}`}>
                        {rowErr}
                      </p>
                    ) : null}
                    <div className="mtg-wish-actions">
                      {handled ? (
                        <>
                          <span className="mtg-wish-sent">
                            {sent ? t('已交給 {name}', { name: botName }) : t('已處理')}
                          </span>
                          {sent && !handledSet.has(w.index) ? (
                            <button
                              type="button"
                              className="btn mtg-wish-btn"
                              data-k={`meeting-wish-retry-mark-${w.id}`}
                              disabled={dismissing || busy}
                              onClick={() => void dismissSingleMeetingWish(w.index)}
                            >
                              {t('重試儲存')}
                            </button>
                          ) : null}
                        </>
                      ) : (
                        <>
                          <button
                            type="button"
                            className="btn mtg-wish-btn"
                            data-k={`meeting-wish-dismiss-${w.id}`}
                            disabled={sending || dismissing || busy}
                            onClick={() => {
                              setConfirmDiscardAll(false)
                              setRowErrors((prev) => {
                                if (!prev[w.id]) return prev
                                const next = { ...prev }
                                delete next[w.id]
                                return next
                              })
                              void dismissSingleMeetingWish(w.index)
                            }}
                          >
                            {t('不用了')}
                          </button>
                          <button
                            type="button"
                            className="btn primary mtg-wish-btn"
                            data-k={`meeting-wish-send-${w.id}`}
                            disabled={sending || dismissing || busy || !value.trim()}
                            onClick={() => void sendOne(w.id, w.index, w.text)}
                          >
                            {sending ? t('送出中…') : t('交給 {name}', { name: botName })}
                          </button>
                        </>
                      )}
                    </div>
                  </li>
                )
              })}
            </ul>
          </section>
        ) : null}

        {wishesError ? (
          <div className="mtg-inline-error" role="alert" data-k="meeting-wishes-error">
            <span>
              {wishesError.code === 'meeting_cleanup'
                ? t('無法儲存，請再試一次')
                : meetingCodeMessage(wishesError.code, t, true, wishesError.message || t('無法更新待辦狀態，請稍後再試。'))}
            </span>
          </div>
        ) : null}
      </div>

      <div className="vc-controls mtg-form-actions">
        {wishesDone ? (
          <button
            type="button"
            className="btn primary vc-ended-btn"
            data-k="meeting-close-done"
            onClick={closeCompletedWishesCard}
          >
            {t('關閉')}
          </button>
        ) : hasOpenWishes ? (
          <>
            <button
              type="button"
              className="btn vc-ended-btn"
              data-k="meeting-later"
              disabled={busy}
              onClick={minimizeMeetingSheet}
            >
              {t('稍後再處理')}
            </button>
            <button
              type="button"
              className={`btn vc-ended-btn${confirmDiscardAll ? ' danger' : ''}`}
              data-k="meeting-dismiss-all"
              disabled={busy}
              onClick={() => {
                if (!confirmDiscardAll) {
                  setConfirmDiscardAll(true)
                  return
                }
                setConfirmDiscardAll(false)
                void markAllMeetingWishesHandled()
              }}
            >
              {confirmDiscardAll ? t('確定全部不用了') : t('全部不用了')}
            </button>
          </>
        ) : (
          <>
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
                data-k="meeting-retry"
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
              onClick={() => void markAllMeetingWishesHandled()}
            >
              {t('關閉')}
            </button>
          </>
        )}
      </div>
    </div>
  )
}
