import { isQuietFocus } from '../lib/quietFocus'
import { useCallback, useEffect, useLayoutEffect, useRef, useState, type RefObject } from 'react'

export const CALL_ARM_MS = 1000
const NO_CLICK_MS = 350
export const FIELD_MIN = 54
export const FIELD_MIN_WITH_EXTRAS = 94
export const FIELD_MIN_COLD = 224
export const FIELD_MIN_WITH_MEETING = {
  zh: { plain: 88, next: 104, recording: 108 },
  en: { plain: 94, next: 138, recording: 140 },
}
const CARD_PAD = 14
const GAP = 8
const TOOL = 44

export interface PhoneMeetingSlot {
  show: 'no' | 'if-room' | 'yes'
  fieldMin: number
}

function usePointerHeld(enabled: boolean): boolean {
  const [held, setHeld] = useState(false)
  useEffect(() => {
    if (!enabled) return
    let timer: ReturnType<typeof setTimeout> | undefined
    const releaseIn = (ms: number) => () => {
      clearTimeout(timer)
      timer = setTimeout(() => setHeld(false), ms)
    }
    const down = () => {
      clearTimeout(timer)
      setHeld(true)
    }
    const up = releaseIn(NO_CLICK_MS)
    const done = releaseIn(0)
    document.addEventListener('pointerdown', down, true)
    document.addEventListener('pointerup', up, true)
    document.addEventListener('pointercancel', done, true)
    document.addEventListener('click', done, true)
    return () => {
      clearTimeout(timer)
      setHeld(false)
      document.removeEventListener('pointerdown', down, true)
      document.removeEventListener('pointerup', up, true)
      document.removeEventListener('pointercancel', done, true)
      document.removeEventListener('click', done, true)
    }
  }, [enabled])
  return enabled && held
}

function useExpanded(o: { botId: string; want: boolean; busy: boolean; held: boolean }): boolean {
  const [last, setLast] = useState({ botId: o.botId, open: o.want })
  const open = last.botId !== o.botId ? o.want : o.held ? last.open : o.want || (last.open && o.busy)
  if (open !== last.open || o.botId !== last.botId) setLast({ botId: o.botId, open })
  return open
}

export function rowIsTight(inner: number, parts: number[], extras: number[] = [], least = 0): boolean {
  const field = Math.max(least, extras.length > 0 ? FIELD_MIN_WITH_EXTRAS : FIELD_MIN)
  return inner > 0 && [...parts, ...extras].reduce((sum, w) => sum + w + GAP, field) > inner
}

function naturalWidth(el: HTMLElement): number {
  const text = el.matches('.composer-cost-chip') ? el.querySelector<HTMLElement>(':scope > span') : null
  return el.offsetWidth + (text ? Math.max(0, text.scrollWidth - text.clientWidth) : 0)
}

function useTightRow(ref: RefObject<HTMLElement | null>, enabled: boolean, signature: string, least: number, meeting: PhoneMeetingSlot): { tight: boolean; meetingShown: boolean } {
  const [tight, setTight] = useState(false)
  const [room, setRoom] = useState(true)
  const { show, fieldMin } = meeting
  useLayoutEffect(() => {
    const box = ref.current
    if (!enabled || !box) return
    const parts = [...box.querySelectorAll<HTMLElement>('.composer-tool-stop, .attach-pick, .voice-btn-wrap, .big-slot')]
    const extras = [...box.querySelectorAll<HTMLElement>('.composer-cost-chip')]
    const measure = () => {
      const inner = box.clientWidth - CARD_PAD
      const widths = parts.map((el) => el.offsetWidth)
      const chips = extras.map(naturalWidth)
      const tightWithMeeting = rowIsTight(inner, [...widths, TOOL], chips, Math.max(least, fieldMin))
      setRoom(!tightWithMeeting)
      setTight(show === 'yes' ? tightWithMeeting : rowIsTight(inner, widths, chips, least))
    }
    measure()
    if (typeof ResizeObserver === 'undefined') return
    const ro = new ResizeObserver(measure)
    for (const el of [box, ...parts, ...extras]) ro.observe(el)
    return () => ro.disconnect()
  }, [ref, enabled, signature, least, show, fieldMin])
  return { tight: enabled && tight, meetingShown: show === 'yes' || (show === 'if-room' && (!enabled || room)) }
}

export function useTapGuard(signature: string) {
  const down = useRef<string | null>(null)
  return {
    onDown: () => {
      down.current = signature
    },
    onKey: () => {
      down.current = null
    },
    same: () => {
      const was = down.current
      down.current = null
      return was === null || was === signature
    },
  }
}

function useSentNote(botId: string): { note: 'sent' | 'queued' | null; show: (note: 'sent' | 'queued') => void } {
  const [state, setState] = useState<{ botId: string; note: 'sent' | 'queued' } | null>(null)
  useEffect(() => {
    if (!state) return
    const timer = setTimeout(() => setState(null), CALL_ARM_MS)
    return () => clearTimeout(timer)
  }, [state])
  const show = useCallback((note: 'sent' | 'queued') => setState({ botId, note }), [botId])
  return { note: state?.botId === botId ? state.note : null, show }
}

export function usePhoneComposer(o: { botId: string; enabled: boolean; oneRow: boolean; content: boolean; busy: boolean; signature: string; fieldMin?: number; meeting: PhoneMeetingSlot }) {
  const boxRef = useRef<HTMLDivElement>(null)
  const [focused, setFocused] = useState(false)
  const held = usePointerHeld(o.enabled)
  const { tight, meetingShown } = useTightRow(boxRef, o.enabled && !o.oneRow, o.signature, o.fieldMin ?? 0, o.meeting)
  const open = useExpanded({ botId: o.botId, want: focused || o.content || tight, busy: o.busy, held })
  const sent = useSentNote(o.botId)
  return {
    boxRef,
    layout: open && !o.oneRow ? ('two' as const) : ('one' as const),
    resting: tight && !focused && !o.content,
    meetingShown,
    sentNote: sent.note,
    showSent: sent.show,
    onFocus: () => {
      if (!isQuietFocus()) setFocused(true)
    },
    onTap: () => setFocused(true),
    dropFocus: () => setFocused(false),
  }
}
