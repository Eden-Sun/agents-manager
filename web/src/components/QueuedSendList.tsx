import type { ReactNode } from 'react'
import { useT } from '../lib/i18n'
import { QueuedInsertButton } from './QueuedInsertButton'

export interface QueuedSendItem {
  turnId: string
  text: string
  attachmentCount: number
}

function itemDisplayText(item: QueuedSendItem, t: ReturnType<typeof useT>): string {
  if (!item.text) return t('（{n} 個附件）', { n: item.attachmentCount })
  if (item.attachmentCount) return t('{text}（附 {n} 個檔案）', { text: item.text, n: item.attachmentCount })
  return item.text
}

export function QueuedSendList({
  botId,
  items,
  limit,
  agyIdle,
  queuedEscOffered,
  showSendNow,
  busy = true,
  labelOverride,
  headAction,
  phone,
  isWithdrawing,
  onInterrupt,
  onWithdraw,
  onRestoredAttachments,
}: {
  botId: string
  items: QueuedSendItem[]
  limit: number
  agyIdle: boolean
  queuedEscOffered: boolean
  showSendNow: boolean
  busy?: boolean
  labelOverride?: string
  headAction?: ReactNode
  phone: boolean
  isWithdrawing: (turnId: string) => boolean
  onInterrupt: () => void
  onWithdraw: (turnId: string) => void
  onRestoredAttachments: (turnId: string) => void
}) {
  const t = useT()
  if (items.length === 0) return null

  if (items.length === 1) {
    const item = items[0]
    const withdrawing = isWithdrawing(item.turnId)
    return (
      <div className="composer-queued composer-queued-idle" role="status">
        <span className="composer-queued-label">
          {labelOverride ??
            (agyIdle
              ? t('已排隊，等 agy 能接收就補充進這一回合：')
              : queuedEscOffered
                ? t('Bot 還在執行，這則會等它停下來；要它現在停就按 ESC 中斷：')
                : busy
                  ? t('已排隊，Bot 這回合結束後會自動送出：')
                  : t('已排隊，馬上送出：'))}
        </span>
        <span className="composer-queued-text" title={item.text}>
          {itemDisplayText(item, t)}
        </span>
        {queuedEscOffered ? (
          <button
            type="button"
            className="mini-btn"
            title={t('送一個 Esc 請 Bot 中斷目前回覆，Bot 仍保持啟動')}
            onClick={onInterrupt}
          >
            {t('ESC 中斷')}
          </button>
        ) : null}
        {showSendNow ? (
          <QueuedInsertButton botId={botId} turnId={item.turnId} onRestored={() => onRestoredAttachments(item.turnId)} />
        ) : null}
        {headAction}
        <button
          type="button"
          className="mini-btn"
          disabled={withdrawing}
          title={t('撤回這則訊息並放回輸入框')}
          onClick={() => onWithdraw(item.turnId)}
        >
          {withdrawing ? t('撤回中…') : phone ? t('撤回') : t('撤回並放回')}
        </button>
      </div>
    )
  }

  const full = items.length >= limit
  const headLabel = labelOverride ?? (full
    ? busy
      ? t('已排隊 {n}/{limit}（已滿），Bot 這回合結束後依序送出：', { n: items.length, limit })
      : t('已排隊 {n}/{limit}（已滿），馬上依序送出：', { n: items.length, limit })
    : busy
      ? t('已排隊 {n}/{limit}，Bot 這回合結束後依序送出：', { n: items.length, limit })
      : t('已排隊 {n}/{limit}，馬上依序送出：', { n: items.length, limit }))

  return (
    <div className="composer-queued composer-queued-idle composer-queued-multi" role="status">
      <div className="composer-queued-head">
        <span className="composer-queued-label">{headLabel}</span>
        {headAction}
        {queuedEscOffered ? (
          <button
            type="button"
            className="mini-btn"
            title={t('送一個 Esc 請 Bot 中斷目前回覆，Bot 仍保持啟動')}
            onClick={onInterrupt}
          >
            {t('ESC 中斷')}
          </button>
        ) : null}
      </div>
      <ol className="composer-queued-list">
        {items.map((item, i) => {
          const withdrawing = isWithdrawing(item.turnId)
          return (
            <li className="composer-queued-item" key={item.turnId} data-turn-id={item.turnId}>
              <span className="composer-queued-idx" aria-hidden="true">{i + 1}</span>
              <span className="composer-queued-text" title={item.text}>
                {itemDisplayText(item, t)}
              </span>
              <span className="composer-queued-actions">
                {showSendNow ? (
                  <QueuedInsertButton botId={botId} turnId={item.turnId} onRestored={() => onRestoredAttachments(item.turnId)} />
                ) : null}
                <button
                  type="button"
                  className="mini-btn"
                  disabled={withdrawing}
                  title={t('撤回這則訊息並放回輸入框')}
                  onClick={() => onWithdraw(item.turnId)}
                >
                  {withdrawing ? t('撤回中…') : phone ? t('撤回') : t('撤回並放回')}
                </button>
              </span>
            </li>
          )
        })}
      </ol>
    </div>
  )
}
