import { normalizeShareMime, saveBlob } from '../share/shareImage'
import { loadOutboxBlob, loadOutboxTicketUrl } from './outboxFileBlob'
import { createLimiter } from './outboxPreviewCache'
import { downloadFailure, isStandalonePwa, openExternalInSafari, outboxFileKey, outboxFileVersion, splitOutboxName, type OutboxRow } from './outboxList'
import { t } from './i18n'

export const MAX_SHARE_BYTES = 100 * 1024 * 1024
export const PREFETCH_MAX_BYTES = 20 * 1024 * 1024
export const SHARE_CACHE_BYTES = 150 * 1024 * 1024

const loadLimited = createLimiter(2)

export type OutboxShareStatus =
  | { state: 'idle' }
  | { state: 'preparing' }
  | { state: 'ready'; file: File }
  | { state: 'fallback' }

type Entry = {
  stamp: string
  bytes: number
  status: 'pending' | 'ready' | 'fallback'
  file: File | null
  promise: Promise<File | null>
}

const entries = new Map<string, Entry>()

export class PopupBlockedError extends Error {}

function stampOf(row: OutboxRow): string {
  return outboxFileVersion(row)
}

function touch(key: string, entry: Entry) {
  entries.delete(key)
  entries.set(key, entry)
}

function enforceCap() {
  let total = 0
  for (const e of entries.values()) if (e.status === 'ready') total += e.bytes
  for (const e of entries.values()) {
    if (total <= SHARE_CACHE_BYTES) return
    if (e.status !== 'ready') continue
    total -= e.bytes
    e.status = 'fallback'
    e.file = null
  }
}

export function prefetchableOutboxShare(row: OutboxRow): boolean {
  return row.size <= PREFETCH_MAX_BYTES
}

export function pruneOutboxShares(keep: ReadonlySet<string>) {
  for (const key of [...entries.keys()]) if (!keep.has(key)) entries.delete(key)
}

export function prepareOutboxShare(botId: string, row: OutboxRow): Promise<File | null> {
  const key = row.key
  const stamp = stampOf(row)
  const hit = entries.get(key)
  if (hit && hit.stamp === stamp && hit.status !== 'fallback') {
    touch(key, hit)
    return hit.promise
  }
  const entry: Entry = { stamp, bytes: row.size, status: 'pending', file: null, promise: Promise.resolve(null) }
  touch(key, entry)
  if (row.size > MAX_SHARE_BYTES) {
    entry.status = 'fallback'
    return entry.promise
  }
  entry.promise = loadLimited(() => loadOutboxBlob(botId, row)).then(
    ({ blob, name }) => {
      if (entries.get(key) !== entry) return null
      entry.file = new File([blob], name, { type: normalizeShareMime(name, blob.type) })
      entry.status = 'ready'
      enforceCap()
      return entry.file
    },
    () => {
      if (entries.get(key) === entry) entry.status = 'fallback'
      return null
    },
  )
  return entry.promise
}

export function primeOutboxShare(row: OutboxRow, blob: Blob, name: string): void {
  const entry: Entry = { stamp: stampOf(row), bytes: row.size, status: 'fallback', file: null, promise: Promise.resolve(null) }
  if (blob.size <= MAX_SHARE_BYTES) {
    entry.file = new File([blob], name, { type: normalizeShareMime(name, blob.type) })
    entry.status = 'ready'
    entry.promise = Promise.resolve(entry.file)
  }
  touch(row.key, entry)
  enforceCap()
}

export function outboxShareStatus(row: OutboxRow): OutboxShareStatus {
  const entry = entries.get(row.key)
  if (!entry || entry.stamp !== stampOf(row)) return { state: 'idle' }
  if (entry.status === 'pending') return { state: 'preparing' }
  if (entry.status === 'ready' && entry.file) {
    touch(row.key, entry)
    return { state: 'ready', file: entry.file }
  }
  return { state: 'fallback' }
}

export function forgetOutboxShare(owner: string, name: string) {
  entries.delete(outboxFileKey(owner, name))
}

export function clearOutboxShares() {
  entries.clear()
}

export function canShareOutboxFile(file: File): boolean {
  const nav = navigator as Navigator & { canShare?: (data: { files: File[] }) => boolean }
  return typeof nav.share === 'function' && typeof nav.canShare === 'function' && nav.canShare({ files: [file] })
}

function isDomError(e: unknown, name: string): boolean {
  return e instanceof DOMException && e.name === name
}

export function shareOutboxFileNow(file: File | null, fallback: () => Promise<unknown>): Promise<unknown> {
  if (!file || !canShareOutboxFile(file)) return fallback()
  let pending: Promise<void>
  try {
    pending = navigator.share({ files: [file] })
  } catch (e) {
    return isDomError(e, 'AbortError') ? Promise.resolve() : fallback()
  }
  return pending.then(
    () => undefined,
    (e: unknown) => {
      if (isDomError(e, 'AbortError')) return undefined
      if (isDomError(e, 'NotAllowedError')) {
        saveBlob(file, file.name)
        return undefined
      }
      return fallback()
    },
  )
}

export function openOutboxTicket(botId: string, row: OutboxRow, inline = false): Promise<void> {
  if (isStandalonePwa()) {
    return loadOutboxTicketUrl(botId, row, inline).then((url) => {
      if (!openExternalInSafari(url)) throw new PopupBlockedError('popup_blocked')
    })
  }
  const w = window.open('', '_blank')
  if (!w) return Promise.reject(new PopupBlockedError('popup_blocked'))
  try {
    w.opener = null
  } catch {
  }
  return loadOutboxTicketUrl(botId, row, inline).then(
    (url) => {
      w.location.replace(url)
    },
    (e: unknown) => {
      try {
        w.close()
      } catch {
      }
      throw e
    },
  )
}

function openOutboxMediaWindow(
  kind: 'video' | 'audio',
  botId: string,
  row: OutboxRow,
  failed: (text: string) => void,
): void {
  const report = (e: unknown) =>
    failed(e instanceof PopupBlockedError ? t('瀏覽器擋了彈出視窗') : downloadFailure(row.name, e).text)
  if (isStandalonePwa()) {
    openOutboxTicket(botId, row, true).catch(report)
    return
  }
  const w = window.open('', '_blank')
  if (!w) {
    report(new PopupBlockedError('popup_blocked'))
    return
  }
  const title = splitOutboxName(row.name).base
  w.document.title = title
  loadOutboxTicketUrl(botId, row, true).then(
    (url) => {
      const player = w.document.createElement(kind)
      player.controls = true
      player.autoplay = true
      if (kind === 'video') {
        ;(player as HTMLVideoElement).playsInline = true
        player.style.cssText = 'width:100vw;height:100vh;object-fit:contain'
        w.document.body.style.cssText = 'margin:0;background:#000;overflow:hidden'
        w.document.body.replaceChildren(player)
      } else {
        player.style.cssText = 'width:min(100%,480px)'
        w.document.body.style.cssText =
          'margin:0;min-height:100vh;display:flex;flex-direction:column;align-items:center;justify-content:center;gap:16px;padding:24px;box-sizing:border-box;font-family:system-ui,sans-serif;background:#111;color:#f5f5f5'
        const heading = w.document.createElement('div')
        heading.textContent = title
        heading.style.cssText = 'max-width:100%;word-break:break-word;font-size:15px'
        w.document.body.replaceChildren(heading, player)
      }
      player.src = new URL(url, window.location.href).href
    },
    (e: unknown) => {
      try {
        w.close()
      } catch {
      }
      report(e)
    },
  )
}

export function openOutboxVideoWindow(botId: string, row: OutboxRow, failed: (text: string) => void): void {
  openOutboxMediaWindow('video', botId, row, failed)
}

export function openOutboxAudioWindow(botId: string, row: OutboxRow, failed: (text: string) => void): void {
  openOutboxMediaWindow('audio', botId, row, failed)
}

export function shareFailureText(name: string, e: unknown): string {
  if (e instanceof PopupBlockedError) return t('瀏覽器擋下了分享視窗，請再按一次「分享」')
  return downloadFailure(name, e).text
}
