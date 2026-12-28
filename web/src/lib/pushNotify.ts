import { deletePushSubscription, getVapidKey, reportPresence, savePushSubscription } from '../api/push'
import { DRAWER_QUERY, PHONE_QUERY } from '../hooks/useMediaQuery'

export type PushSupport = { ok: true } | { ok: false; reason: 'insecure' | 'unsupported' | 'ios-home-screen' }

function isIos(nav: Navigator): boolean {
  return /iPad|iPhone|iPod/.test(nav.userAgent) || (nav.platform === 'MacIntel' && (nav.maxTouchPoints ?? 0) > 1)
}

export function pushSupport(env: { win?: Window; nav?: Navigator } = {}): PushSupport {
  const win = env.win ?? window
  const nav = env.nav ?? navigator
  if (!win.isSecureContext) return { ok: false, reason: 'insecure' }
  const standalone = (nav as Navigator & { standalone?: boolean }).standalone === true || win.matchMedia?.('(display-mode: standalone)').matches === true
  if (isIos(nav) && !standalone) return { ok: false, reason: 'ios-home-screen' }
  if (!('serviceWorker' in nav) || !(win as unknown as Record<string, unknown>).PushManager || !(win as unknown as Record<string, unknown>).Notification) return { ok: false, reason: 'unsupported' }
  return { ok: true }
}

export function urlBase64ToUint8Array(b64: string): Uint8Array {
  const pad = '='.repeat((4 - (b64.length % 4)) % 4)
  const raw = atob((b64 + pad).replace(/-/g, '+').replace(/_/g, '/'))
  return Uint8Array.from(raw, (c) => c.charCodeAt(0))
}

async function registration(): Promise<ServiceWorkerRegistration> {
  await navigator.serviceWorker.register('/sw.js')
  return navigator.serviceWorker.ready
}

export async function currentSubscription(): Promise<PushSubscription | null> {
  const reg = await navigator.serviceWorker.getRegistration('/')
  return reg ? reg.pushManager.getSubscription() : null
}

export async function enablePush(): Promise<'ok' | 'denied'> {
  const perm = await Notification.requestPermission()
  if (perm !== 'granted') return 'denied'
  const reg = await registration()
  const key = urlBase64ToUint8Array(await getVapidKey())
  const sub = (await reg.pushManager.getSubscription()) ?? (await reg.pushManager.subscribe({ userVisibleOnly: true, applicationServerKey: key as BufferSource }))
  const json = sub.toJSON() as { endpoint?: string; keys?: { p256dh?: string; auth?: string } }
  if (!json.endpoint || !json.keys?.p256dh || !json.keys.auth) throw new Error('incomplete subscription')
  await savePushSubscription({ endpoint: json.endpoint, keys: { p256dh: json.keys.p256dh, auth: json.keys.auth }, origin: window.location.origin })
  return 'ok'
}

export async function disablePush(): Promise<void> {
  const sub = await currentSubscription()
  if (!sub) return
  const endpoint = sub.endpoint
  await sub.unsubscribe()
  await deletePushSubscription(endpoint)
}

export function parseScheduleUrl(url: string): { projectId: string; scheduleId: string; occurrenceId?: string } | null {
  try {
    const q = new URL(url, 'http://x').searchParams
    const scheduleId = q.get('schedule')
    const projectId = q.get('project')
    return scheduleId && projectId ? { projectId, scheduleId, occurrenceId: q.get('occurrence') ?? undefined } : null
  } catch {
    return null
  }
}

export function parseBotUrl(url: string): string | null {
  try {
    const m = /^\/bots\/([^/]+)\/?$/.exec(new URL(url, 'http://x').pathname)
    return m ? decodeURIComponent(m[1]) : null
  } catch {
    return null
  }
}

export function takeBotFromColdStart(loc: { href: string; pathname: string }, hist: { state: unknown; replaceState: (s: unknown, t: string, u: string) => void }): string | null {
  const botId = parseBotUrl(loc.href)
  if (!botId) return null
  try {
    hist.replaceState(hist.state, '', '/')
  } catch {
  }
  return botId
}

export function parseResetOfferUrl(url: string): string | null {
  try {
    return new URL(url, 'http://x').searchParams.get('reset_offer')
  } catch {
    return null
  }
}

export function installPushClickBridge(): () => void {
  if (typeof navigator === 'undefined' || !('serviceWorker' in navigator)) return () => {}
  const onMessage = (ev: MessageEvent) => {
    const d = ev.data as { type?: string; url?: string } | null
    if (d?.type !== 'agm-open-url' || !d.url) return
    const target = parseScheduleUrl(d.url)
    if (target) window.dispatchEvent(new CustomEvent('agm:open-schedule', { detail: target }))
    const offer = parseResetOfferUrl(d.url)
    if (offer) window.dispatchEvent(new CustomEvent('agm:open-reset-offer', { detail: { key: offer } }))
    const botId = parseBotUrl(d.url)
    if (botId) window.dispatchEvent(new CustomEvent('agm:open-bot', { detail: { botId } }))
  }
  navigator.serviceWorker.addEventListener('message', onMessage)
  return () => navigator.serviceWorker.removeEventListener('message', onMessage)
}

export function isMobilePresence(win: { matchMedia?: (query: string) => { matches: boolean } } = typeof window !== 'undefined' ? window : {}): boolean {
  if (typeof win?.matchMedia !== 'function') return false
  return win.matchMedia(PHONE_QUERY).matches || (win.matchMedia('(pointer: coarse)').matches && win.matchMedia(DRAWER_QUERY).matches)
}

export function installPresenceReporter(getBotId: () => string | null, retryDelayMs = 2_000): () => void {
  if (typeof document === 'undefined') return () => {}
  const id = (() => {
    try {
      const k = 'agm-presence-id'
      return sessionStorage.getItem(k) ?? (sessionStorage.setItem(k, crypto.randomUUID()), sessionStorage.getItem(k)!)
    } catch {
      return Math.random().toString(36).slice(2)
    }
  })()
  let lastInput = Date.now()
  let stopped = false
  const online = () => navigator.onLine !== false
  let retryTimer: number | null = null
  const clearRetry = () => {
    if (retryTimer !== null) {
      window.clearTimeout(retryTimer)
      retryTimer = null
    }
  }
  const touch = () => {
    lastInput = Date.now()
  }
  const send = (forceVisible?: boolean, allowRetry = true) => {
    if (stopped) return
    clearRetry()
    const visible = forceVisible !== undefined ? forceVisible : document.visibilityState === 'visible'
    void reportPresence({
      client_id: id,
      bot_id: getBotId(),
      visible,
      idle_secs: Math.round((Date.now() - lastInput) / 1000),
      mobile: isMobilePresence(),
    }).catch(() => {
      if (stopped || !allowRetry || !visible || document.visibilityState !== 'visible' || !online()) return
      clearRetry()
      retryTimer = window.setTimeout(() => {
        retryTimer = null
        if (!online()) return
        send(undefined, false)
      }, retryDelayMs)
    })
  }
  const evs = ['pointerdown', 'keydown', 'touchstart', 'wheel'] as const
  evs.forEach((e) => window.addEventListener(e, touch, { passive: true }))
  const onVisibilityChange = () => send()
  const onForegroundWake = () => {
    if (document.visibilityState === 'visible') send(true)
  }
  const onPageHide = () => send(false, false)
  const onOnline = () => send()
  document.addEventListener('visibilitychange', onVisibilityChange)
  window.addEventListener('pageshow', onForegroundWake)
  window.addEventListener('focus', onForegroundWake)
  window.addEventListener('pagehide', onPageHide)
  window.addEventListener('online', onOnline)
  const timer = window.setInterval(() => {
    if (document.visibilityState === 'visible' && online()) onVisibilityChange()
  }, 20_000)
  send()
  return () => {
    stopped = true
    clearRetry()
    evs.forEach((e) => window.removeEventListener(e, touch))
    document.removeEventListener('visibilitychange', onVisibilityChange)
    window.removeEventListener('pageshow', onForegroundWake)
    window.removeEventListener('focus', onForegroundWake)
    window.removeEventListener('pagehide', onPageHide)
    window.removeEventListener('online', onOnline)
    window.clearInterval(timer)
  }
}
