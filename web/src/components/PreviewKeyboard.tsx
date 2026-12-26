import { useEffect, useState } from 'react'
import { createPortal } from 'react-dom'
import { useLang, useT } from '../lib/i18n'
import './previewKeyboard.css'

function opensKeyboard(field: Element | null) {
  if (!(field instanceof HTMLElement) || field.closest('[inputmode="none" i]') || field.matches(':disabled, [readonly]')) return false
  if (field instanceof HTMLInputElement) return ['text', 'search', 'url', 'tel', 'email', 'password', 'number'].includes(field.type)
  return field instanceof HTMLTextAreaElement || field.isContentEditable
}

export default function PreviewKeyboard({ frame, onHeight }: { frame: Element; onHeight: (height: number) => void }) {
  const t = useT()
  const english = useLang() === 'en'
  const [open, setOpen] = useState(false)
  const height = window.innerWidth <= 640 ? 336 : window.innerWidth < window.innerHeight ? 360 : 400
  useEffect(() => {
    const sync = () => {
      const show = frame.getAttribute('data-keyboard') === 'on' && opensKeyboard(document.activeElement)
      setOpen(show)
      onHeight(show ? height : 0)
    }
    const observer = new MutationObserver(sync)
    observer.observe(frame, { attributes: true, attributeFilter: ['data-keyboard'] })
    const afterBlur = () => queueMicrotask(sync)
    document.addEventListener('focusin', sync)
    document.addEventListener('focusout', afterBlur)
    sync()
    return () => {
      observer.disconnect()
      document.removeEventListener('focusin', sync)
      document.removeEventListener('focusout', afterBlur)
    }
  }, [frame, height, onHeight])

  const rows = [
    [...'QWERTYUIOP'],
    [...'ASDFGHJKL'],
    ['⇧', ...'ZXCVBNM', '⌫'],
    ['123', '◎', english ? 'space' : '空白', english ? 'return' : '換行'],
  ]
  return createPortal(
    <div className={`preview-keyboard${open ? ' open' : ''}`} style={{ height }} onMouseDown={(e) => e.preventDefault()}>
      <div className="pk-bar">
        <div aria-hidden="true">
          {(english ? ['I', 'The', 'Thanks'] : ['我', '的', '是']).map(word => <span key={word}>{word}</span>)}
        </div>
        <button type="button" tabIndex={-1} onClick={() => (document.activeElement as HTMLElement)?.blur()}>{t('完成')}</button>
      </div>
      <div aria-hidden="true" className="pk-keys">
        {rows.map((row, i) => (
          <div key={i}>{row.map(key => <span key={key}>{key}</span>)}</div>
        ))}
      </div>
      <div aria-hidden="true" className="pk-home" />
    </div>,
    document.body,
  )
}
