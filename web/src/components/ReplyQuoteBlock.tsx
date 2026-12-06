import { useT } from '../lib/i18n'
import { jumpToReplyTarget } from '../lib/replyJump'
import type { ReplyQuote } from '../api/types'
import { useStore } from '../store/store'
import { ReplyIcon } from './ReplyIcon'
import './replyQuote.css'

export function ReplyQuoteBlock({ botId, quote }: { botId: string; quote: ReplyQuote }) {
  const t = useT()
  const botName = useStore((s) => s.bots.find((b) => b.id === botId)?.name ?? '')
  const loadEarlier = useStore((s) => s.loadEarlierMessages)
  const notify = useStore((s) => s.notify)
  const who = quote.who === 'user' ? t('你') : botName || t('Bot')
  return (
    <button
      type="button"
      className="reply-quote-block"
      title={t('跳到原文')}
      onClick={(e) => {
        e.stopPropagation()
        void jumpToReplyTarget({
          botId,
          messageId: quote.message_id,
          loadEarlier,
          notFound: () => notify('info', t('找不到這則原文，可能已經太舊')),
        })
      }}
    >
      <span className="reply-quote-who"><ReplyIcon /> {who}{quote.when ? ` ${quote.when}` : ''}</span>
      <span className="reply-quote-text">{quote.quote}</span>
    </button>
  )
}
