import { useEffect, useLayoutEffect, useRef, useState } from 'react'
import type { CallTalkLine } from '../lib/callTalk'
import { callTalkParagraphs } from '../lib/callTalkParagraphs'
import { msgTimeTitle } from '../lib/msgTime'
import { useT } from '../lib/i18n'
import { callSpeaker } from './voiceCallCopy'
import './callTalk.css'

const FIRST = 60
const MORE = 200

export function CallTalkParas({ text }: { text: string }) {
  return (
    <>
      {callTalkParagraphs(text).map((p, i) => (
        <span key={i} className="call-para">{p}</span>
      ))}
    </>
  )
}

function readingLine(el: HTMLElement): { node: HTMLElement; top: number } | null {
  const top = el.getBoundingClientRect().top
  for (const node of el.querySelectorAll<HTMLElement>('.call-line')) {
    const r = node.getBoundingClientRect()
    if (r.bottom > top) return { node, top: r.top - top }
  }
  return null
}

export function CallTalkLines({ lines, className, speaker }: { lines: CallTalkLine[]; className?: string; speaker?: string }) {
  const t = useT()
  const box = useRef<HTMLDivElement>(null)
  const stick = useRef(true)
  const reading = useRef<ReturnType<typeof readingLine>>(null)
  const [shown, setShown] = useState(FIRST)
  const [firstId, setFirstId] = useState<string | null>(null)
  const held = firstId === null ? -1 : lines.findIndex((l) => l.id === firstId)
  const hidden = held >= 0 ? held : Math.max(0, lines.length - shown)
  const who = (l: CallTalkLine) => (l.who === 'claude' && speaker ? speaker : callSpeaker(l, t))

  useLayoutEffect(() => {
    const el = box.current
    if (!el) return
    const at = reading.current
    if (stick.current) {
      el.scrollTop = el.scrollHeight
    } else if (at?.node.isConnected) {
      const moved = at.node.getBoundingClientRect().top - el.getBoundingClientRect().top - at.top
      if (moved !== 0) el.scrollTop += moved
    }
    if (!stick.current) reading.current = readingLine(el)
  }, [lines, hidden])

  useEffect(() => {
    const el = box.current
    if (!el || typeof ResizeObserver === 'undefined') return
    const ro = new ResizeObserver(() => {
      if (stick.current) el.scrollTop = el.scrollHeight
    })
    ro.observe(el)
    return () => ro.disconnect()
  }, [])

  const follow = (on: boolean) => {
    if (stick.current === on) return
    stick.current = on
    setShown(Math.max(FIRST, lines.length - hidden))
    setFirstId(on ? null : (lines[hidden]?.id ?? null))
  }

  const earlier = () => {
    const el = box.current
    const from = Math.max(0, hidden - MORE)
    stick.current = false
    reading.current = el ? readingLine(el) : null
    setShown(lines.length - from)
    setFirstId(lines[from]?.id ?? null)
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
        follow(el.scrollHeight - el.scrollTop - el.clientHeight < 24)
        reading.current = stick.current ? null : readingLine(el)
      }}
    >
      {hidden > 0 ? (
        <button type="button" className="mini-btn call-earlier" onClick={earlier}>
          {t('更早的 {n} 句', { n: hidden })}
        </button>
      ) : null}
      {lines.slice(hidden).map((l, i) => {
        const at = hidden + i
        const label = who(l)
        const sameAsPrev = at > hidden && who(lines[at - 1]!) === label
        return (
          <p
            key={l.id}
            className={`call-line ${l.who}${l.unheard ? ' unheard' : ''}${at < lines.length - 1 ? ' old' : ''}`}
            title={l.at ? msgTimeTitle(l.at) : undefined}
          >
            {sameAsPrev ? null : <span className="call-who">{label}</span>}
            <span className="call-text">
              <CallTalkParas text={l.text} />
              {l.unheard ? <span className="call-unheard-tag">{t('沒有說出來')}</span> : null}
            </span>
          </p>
        )
      })}
    </div>
  )
}
