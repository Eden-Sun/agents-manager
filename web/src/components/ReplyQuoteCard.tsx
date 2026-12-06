import { useEffect } from 'react'
import { useT } from '../lib/i18n'
import { singleLine } from '../lib/replyQuote'
import { jumpToReplyTarget } from '../lib/replyJump'
import { useReplyQuotes } from '../lib/replyQuoteStore'
import { useStore } from '../store/store'
import { ReplyIcon } from './ReplyIcon'
import './replyQuote.css'

export function ReplyQuoteCard({ botId }: { botId: string }) {
  const t = useT()
  const quote = useReplyQuotes((s) => s.quotes[botId])
  const clearQuote = useReplyQuotes((s) => s.clearQuote)
  const botName = useStore((s) => s.bots.find((b) => b.id === botId)?.name ?? '')
  const loadEarlier = useStore((s) => s.loadEarlierMessages)
  const notify = useStore((s) => s.notify)

  useEffect(() => {
    if (!quote) return
    const onKey = (e: KeyboardEvent) => {
      if (e.key !== 'Escape') return
      const active = document.activeElement
      if (active instanceof HTMLTextAreaElement && active.dataset.draftKey === `bot:${botId}`) clearQuote(botId)
    }
    document.addEventListener('keydown', onKey)
    return () => document.removeEventListener('keydown', onKey)
  }, [quote, botId, clearQuote])

  if (!quote) return null
  const who = quote.who === 'user' ? t('你') : botName || t('Bot')
  const jump = () =>
    void jumpToReplyTarget({
      botId,
      messageId: quote.message_id,
      loadEarlier,
      notFound: () => notify('info', t('找不到這則原文，可能已經太舊')),
    })

  return (
    <div className="reply-quote-card" role="group" aria-label={t('引用的訊息')}>
      <button type="button" className="reply-quote-jump" onClick={jump} title={t('跳到原文')}>
        <span className="reply-quote-who"><ReplyIcon /> {who}{quote.when ? ` ${quote.when}` : ''}</span>
        <span className="reply-quote-sep">：</span>
        <span className="reply-quote-text">{singleLine(quote.quote, 160)}</span>
      </button>
      <button type="button" className="reply-quote-cancel" aria-label={t('取消引用')} onClick={() => clearQuote(botId)}>
        ✕
      </button>
    </div>
  )
}
