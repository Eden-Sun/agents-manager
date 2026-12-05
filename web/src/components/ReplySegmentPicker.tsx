import { useEffect, useMemo } from 'react'
import { useT } from '../lib/i18n'
import { clampQuote, segmentMessage, wholeMessageQuote, type QuoteSegmentKind } from '../lib/replyQuote'
import './replyQuote.css'

export function ReplySegmentPicker({ content, onPick, onClose }: { content: string; onPick: (text: string) => void; onClose: () => void }) {
  const t = useT()
  const items = useMemo(() => {
    const kindLabel = (kind: QuoteSegmentKind) => (kind === 'list' ? t('清單項') : kind === 'row' ? t('表格列') : kind === 'code' ? t('程式碼') : t('段落'))
    return [
      { key: 'whole', label: t('整則'), text: wholeMessageQuote(content) },
      ...segmentMessage(content).map((seg, i) => ({ key: `s${i}`, label: kindLabel(seg.kind), text: clampQuote(seg.text) })),
    ]
  }, [content, t])

  useEffect(() => {
    const onKey = (e: KeyboardEvent) => {
      if (e.key === 'Escape') onClose()
    }
    document.addEventListener('keydown', onKey)
    return () => document.removeEventListener('keydown', onKey)
  }, [onClose])

  return (
    <div className="reply-picker-backdrop" onClick={onClose}>
      <div className="reply-picker" role="dialog" aria-label={t('選要引用的段落')} onClick={(e) => e.stopPropagation()}>
        <div className="reply-picker-head">
          <strong>{t('選要引用的段落')}</strong>
          <button type="button" className="reply-picker-close" aria-label={t('關閉')} onClick={onClose}>
            ×
          </button>
        </div>
        <ul className="reply-picker-list">
          {items.map((item) => (
            <li key={item.key}>
              <button type="button" className="reply-picker-item" onClick={() => onPick(item.text)}>
                <span className="reply-picker-kind">{item.label}</span>
                <span className="reply-picker-text">{item.text}</span>
              </button>
            </li>
          ))}
        </ul>
      </div>
    </div>
  )
}
