import { useCallback, useEffect, useRef, useState } from 'react'
import { createPortal } from 'react-dom'
import { useLang, useT } from '../lib/i18n'
import './previewKeyboard.css'

function opensKeyboard(field: Element | null): field is HTMLElement {
  if (!(field instanceof HTMLElement) || field.closest('[inputmode="none" i]') || field.matches(':disabled, [readonly]')) return false
  if (field instanceof HTMLInputElement) return ['text', 'search', 'url', 'tel', 'email', 'password', 'number'].includes(field.type)
  return field instanceof HTMLTextAreaElement || field.isContentEditable
}

function isVisible(el: HTMLElement): boolean {
  for (let cur: HTMLElement | null = el; cur; cur = cur.parentElement) {
    if (cur.hidden || cur.hasAttribute('inert') || cur.getAttribute('aria-hidden') === 'true' || cur.classList.contains('sr-only')) return false
    const style = window.getComputedStyle(cur)
    if (style.display === 'none' || style.visibility === 'hidden') return false
  }
  if (typeof el.checkVisibility === 'function' && !el.checkVisibility({ checkOpacity: false, checkVisibilityCSS: true })) {
    return false
  }
  const rect = el.getBoundingClientRect()
  if ((rect.width > 0 || rect.height > 0) && (rect.right <= 0 || rect.left >= window.innerWidth)) {
    return false
  }
  return true
}

function findKeyboardTarget(): HTMLElement | null {
  for (const el of document.querySelectorAll<HTMLElement>('.composer textarea')) {
    if (opensKeyboard(el) && isVisible(el)) return el
  }
  for (const el of document.querySelectorAll<HTMLElement>('textarea, input, [contenteditable]')) {
    if (!el.closest('.preview-keyboard') && opensKeyboard(el) && isVisible(el)) return el
  }
  return null
}

export default function PreviewKeyboard({ frame, onHeight }: { frame: Element; onHeight: (height: number) => void }) {
  const t = useT()
  const english = useLang() === 'en'
  const [open, setOpen] = useState(false)
  const forcedRef = useRef(false)
  const height = window.innerWidth <= 640 ? 336 : window.innerWidth < window.innerHeight ? 360 : 400

  const apply = useCallback(
    (show: boolean) => {
      setOpen(show)
      onHeight(show ? height : 0)
      const next = show ? 'on' : 'off'
      if (frame.getAttribute('data-keyboard') !== next) {
        frame.setAttribute('data-keyboard', next)
      }
    },
    [frame, height, onHeight],
  )

  const dismiss = useCallback(() => {
    forcedRef.current = false
    if (opensKeyboard(document.activeElement)) {
      document.activeElement.blur()
    }
    apply(false)
  }, [apply])

  useEffect(() => {
    const syncFocus = () => {
      if (opensKeyboard(document.activeElement)) {
        forcedRef.current = false
        apply(true)
        return
      }
      apply(forcedRef.current)
    }
    const handleAttr = () => {
      const cmd = frame.getAttribute('data-keyboard')
      if (cmd === 'show') {
        const target = findKeyboardTarget()
        if (target) {
          forcedRef.current = false
          target.focus({ preventScroll: true })
          if (document.activeElement !== target) {
            forcedRef.current = true
          }
          apply(true)
        } else {
          forcedRef.current = true
          apply(true)
        }
        return
      }
      if (cmd === 'hide') {
        dismiss()
      }
    }
    const observer = new MutationObserver(handleAttr)
    observer.observe(frame, { attributes: true, attributeFilter: ['data-keyboard'] })
    const afterBlur = () => queueMicrotask(syncFocus)
    const onPointerDown = (e: Event) => {
      if (!forcedRef.current) return
      const target = e.target instanceof Element ? e.target : null
      if (target?.closest('.preview-keyboard')) return
      if (opensKeyboard(target)) return
      forcedRef.current = false
      apply(false)
    }
    const parentDoc = frame.ownerDocument && frame.ownerDocument !== document ? frame.ownerDocument : null
    const onParentPointerDown = (e: Event) => {
      if (!forcedRef.current) return
      const target = e.target instanceof Element ? e.target : null
      if (target?.closest('.mp-keyboard-toggle')) return
      forcedRef.current = false
      apply(false)
    }
    document.addEventListener('focusin', syncFocus)
    document.addEventListener('focusout', afterBlur)
    document.addEventListener('pointerdown', onPointerDown)
    document.addEventListener('mousedown', onPointerDown)
    parentDoc?.addEventListener('pointerdown', onParentPointerDown)
    parentDoc?.addEventListener('mousedown', onParentPointerDown)
    if (frame.getAttribute('data-keyboard') === 'show') {
      handleAttr()
    } else {
      syncFocus()
    }
    return () => {
      observer.disconnect()
      document.removeEventListener('focusin', syncFocus)
      document.removeEventListener('focusout', afterBlur)
      document.removeEventListener('pointerdown', onPointerDown)
      document.removeEventListener('mousedown', onPointerDown)
      parentDoc?.removeEventListener('pointerdown', onParentPointerDown)
      parentDoc?.removeEventListener('mousedown', onParentPointerDown)
      onHeight(0)
    }
  }, [apply, dismiss, frame, onHeight])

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
        <button type="button" tabIndex={-1} onClick={dismiss}>{t('完成')}</button>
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
