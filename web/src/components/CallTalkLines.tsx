import { useLayoutEffect, useRef, useState } from 'react'
import type { CallTalkLine } from '../lib/callTalk'
import { msgTimeTitle } from '../lib/msgTime'
import { useT } from '../lib/i18n'
import { callSpeaker } from './voiceCallCopy'
import './callTalk.css'

const FIRST = 60
const MORE = 200

export function CallTalkLines({ lines, className }: { lines: CallTalkLine[]; className?: string }) {
  const t = useT()
  const box = useRef<HTMLDivElement>(null)
  const stick = useRef(true)
  const fromEnd = useRef<number | null>(null)
  const [shown, setShown] = useState(FIRST)
  const hidden = Math.max(0, lines.length - shown)
  const last = lines[lines.length - 1]

  useLayoutEffect(() => {
    const el = box.current
    if (!el) return
    if (fromEnd.current !== null) {
      el.scrollTop = el.scrollHeight - fromEnd.current
      fromEnd.current = null
    } else if (stick.current) {
      el.scrollTop = el.scrollHeight
    }
  }, [last?.id, last?.text, lines.length, shown])

  const earlier = () => {
    const el = box.current
    if (el) fromEnd.current = el.scrollHeight - el.scrollTop
    setShown((n) => n + MORE)
  }

  return (
    <div
      ref={box}
      className={`call-lines${className ? ` ${className}` : ''}`}
      role="group"
      tabIndex={0}
      aria-label={t('通話內容')}
      onScroll={(e) => {
        const el = e.currentTarget
        stick.current = el.scrollHeight - el.scrollTop - el.clientHeight < 24
      }}
    >
      {hidden > 0 ? (
        <button type="button" className="mini-btn call-earlier" onClick={earlier}>
          {t('更早的 {n} 句', { n: hidden })}
        </button>
      ) : null}
      {lines.slice(hidden).map((l) => (
        <p key={l.id} className={`call-line ${l.who}`} title={l.at ? msgTimeTitle(l.at) : undefined}>
          <span className="call-who">{callSpeaker(l, t)}</span>
          <span className="call-text">{l.text}</span>
        </p>
      ))}
    </div>
  )
}
