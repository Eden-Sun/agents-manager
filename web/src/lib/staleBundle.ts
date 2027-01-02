
export function mainScriptFromHtml(html: string): string | null {
  for (const m of html.matchAll(/<script\b[^>]*>/gi)) {
    const tag = m[0]
    if (!/\btype\s*=\s*["']module["']/i.test(tag)) continue
    const src = /\bsrc\s*=\s*["'](\/assets\/[^"']+\.js)["']/i.exec(tag)
    if (src) return src[1]
  }
  return null
}

export function loadedMainScript(doc: Pick<Document, 'querySelector'>): string | null {
  const el = doc.querySelector('script[type="module"][src*="/assets/"]')
  return el?.getAttribute('src') ?? null
}

export function loadedBuildSha(doc: Pick<Document, 'querySelector'>): string | null {
  const raw = doc.querySelector('meta[name="am-build-sha"]')?.getAttribute('content')?.trim() ?? ''
  return /^[0-9a-f]{7,40}$/i.test(raw) ? raw : null
}

export function isStaleBundle(loaded: string | null, served: string | null): boolean {
  return loaded !== null && served !== null && loaded !== served
}

export function shouldCheck(now: number, lastCheckAt: number | null, gapMs = 30_000): boolean {
  return lastCheckAt === null || now - lastCheckAt >= gapMs
}

let lastCheckAt: number | null = null
let dismissedFor: string | null = null
let shown: string | null = null
let pending: string | null = null
const listeners = new Set<() => void>()

function notify(): void {
  for (const l of listeners) l()
}

function update(nextShown: string | null, nextPending: string | null): void {
  if (shown === nextShown && pending === nextPending) return
  shown = nextShown
  pending = nextPending
  notify()
}

export function shownStaleBundle(): string | null {
  return shown
}

export function dismissedStaleBundle(): string | null {
  return shown === null ? pending : null
}

export function subscribeStaleBundle(listener: () => void): () => void {
  listeners.add(listener)
  return () => void listeners.delete(listener)
}

export function announceStaleBundle(version: string): void {
  update(version !== dismissedFor ? version : shown, version)
}

export async function fetchServedScript(page: string): Promise<string | null> {
  try {
    const res = await fetch(page, { cache: 'no-store' })
    return res.ok ? mainScriptFromHtml(await res.text()) : null
  } catch {
    return null
  }
}

export function resetStaleBundleForTest(): void {
  lastCheckAt = null
  dismissedFor = null
  update(null, null)
}

export async function checkServedBundle(loaded: string | null): Promise<string | null> {
  if (loaded === null || !shouldCheck(Date.now(), lastCheckAt)) return null
  lastCheckAt = Date.now()
  const served = await fetchServedScript('/index.html')
  return isStaleBundle(loaded, served) && served !== dismissedFor ? served : null
}

export function dismissStaleBundle(version: string): void {
  dismissedFor = version
  update(null, version)
}
