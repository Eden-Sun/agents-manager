import { isMobilePresence } from './pushNotify'

export type SocketSend = (message: unknown) => void

const ACTIVE_MS = 3 * 60_000
const REFRESH_MS = 60_000
const TOUCHES = ['pointerdown', 'touchmove', 'wheel', 'keydown', 'input'] as const

let send: SocketSend | null = null
let onSocket: (() => void) | null = null

export function attachPhoneUseSocket(next: SocketSend | null) {
  send = next
  onSocket?.()
}

export function installPhoneUseReporter(): () => void {
  if (typeof document === 'undefined') return () => {}
  let touchedAt = Date.now()
  let reportedAt = Number.NEGATIVE_INFINITY
  let reportedActive = false
  let timer: ReturnType<typeof setTimeout> | null = null
  const clear = () => {
    if (timer) clearTimeout(timer)
    timer = null
  }
  const report = (visible = document.visibilityState === 'visible') => {
    clear()
    if (!send) return
    const phone = isMobilePresence()
    const idle = Date.now() - touchedAt
    const active = phone && visible && idle < ACTIVE_MS
    if (!active && !reportedActive) return
    send({ type: 'phone_use', phone, visible, idle_ms: idle })
    reportedAt = Date.now()
    reportedActive = active
  }
  const touch = () => {
    touchedAt = Date.now()
    const wait = reportedActive ? reportedAt + REFRESH_MS - touchedAt : 0
    if (wait <= 0) report()
    else timer ??= setTimeout(() => report(), wait)
  }
  const onVisibility = () => {
    if (document.visibilityState === 'visible') touchedAt = Date.now()
    report()
  }
  const onHide = () => report(false)
  onSocket = () => {
    reportedActive = false
    report()
  }
  for (const e of TOUCHES) window.addEventListener(e, touch, { passive: true, capture: true })
  document.addEventListener('visibilitychange', onVisibility)
  window.addEventListener('pagehide', onHide)
  report()
  return () => {
    clear()
    onSocket = null
    for (const e of TOUCHES) window.removeEventListener(e, touch, { capture: true })
    document.removeEventListener('visibilitychange', onVisibility)
    window.removeEventListener('pagehide', onHide)
  }
}
