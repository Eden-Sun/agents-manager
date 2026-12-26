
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
const listeners = new Set<() => void>()

function setShown(version: string | null): void {
  if (shown === version) return
  shown = version
  for (const l of listeners) l()
}

export function shownStaleBundle(): string | null {
  return shown
}

export function subscribeStaleBundle(listener: () => void): () => void {
  listeners.add(listener)
  return () => void listeners.delete(listener)
}

export function announceStaleBundle(version: string): void {
  if (version !== dismissedFor) setShown(version)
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
  setShown(null)
}

export async function checkServedBundle(loaded: string | null): Promise<string | null> {
  if (loaded === null || !shouldCheck(Date.now(), lastCheckAt)) return null
  lastCheckAt = Date.now()
  const served = await fetchServedScript('/index.html')
  return isStaleBundle(loaded, served) && served !== dismissedFor ? served : null
}

export function dismissStaleBundle(version: string): void {
  dismissedFor = version
  setShown(null)
}
