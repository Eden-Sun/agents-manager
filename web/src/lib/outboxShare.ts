import { normalizeShareMime } from '../share/shareImage'
import { loadOutboxBlob, loadOutboxTicketUrl } from './outboxFileBlob'
import { createLimiter } from './outboxPreviewCache'
import { downloadFailure, isStandalonePwa, openExternalInSafari, outboxFileKey, type OutboxRow } from './outboxList'
import { t } from './i18n'

export const MAX_SHARE_BYTES = 100 * 1024 * 1024

const loadLimited = createLimiter(2)

export type OutboxShareStatus = { state: 'preparing' } | { state: 'ready'; file: File } | { state: 'fallback' }

type Entry = { stamp: string; status: 'pending' | 'ready' | 'fallback'; file: File | null; promise: Promise<File | null> }

const entries = new Map<string, Entry>()

export class PopupBlockedError extends Error {}

function stampOf(row: OutboxRow): string {
  return `${row.modified}:${row.size}`
}

export function prepareOutboxShare(botId: string, row: OutboxRow): Promise<File | null> {
  const key = row.key
  const stamp = stampOf(row)
  const hit = entries.get(key)
  if (hit && hit.stamp === stamp) return hit.promise
  const entry: Entry = { stamp, status: 'pending', file: null, promise: Promise.resolve(null) }
  entries.set(key, entry)
  if (row.size > MAX_SHARE_BYTES) {
    entry.status = 'fallback'
    return entry.promise
  }
  entry.promise = loadLimited(() => loadOutboxBlob(botId, row)).then(
    ({ blob, name }) => {
      if (entries.get(key) === entry) {
        entry.file = new File([blob], name, { type: normalizeShareMime(name, blob.type) })
        entry.status = 'ready'
      }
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
  const entry: Entry = { stamp: stampOf(row), status: 'fallback', file: null, promise: Promise.resolve(null) }
  if (blob.size <= MAX_SHARE_BYTES) {
    entry.file = new File([blob], name, { type: normalizeShareMime(name, blob.type) })
    entry.status = 'ready'
    entry.promise = Promise.resolve(entry.file)
  }
  entries.set(row.key, entry)
}

export function outboxShareStatus(row: OutboxRow): OutboxShareStatus {
  const entry = entries.get(row.key)
  if (!entry || entry.stamp !== stampOf(row) || entry.status === 'pending') return { state: 'preparing' }
  if (entry.status === 'ready' && entry.file) return { state: 'ready', file: entry.file }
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

function isAbort(e: unknown): boolean {
  return e instanceof DOMException && e.name === 'AbortError'
}

export function shareOutboxFileNow(file: File | null, fallback: () => Promise<unknown>): Promise<unknown> {
  if (!file || !canShareOutboxFile(file)) return fallback()
  let pending: Promise<void>
  try {
    pending = navigator.share({ files: [file] })
  } catch (e) {
    return isAbort(e) ? Promise.resolve() : fallback()
  }
  return pending.then(
    () => undefined,
    (e: unknown) => (isAbort(e) ? undefined : fallback()),
  )
}

export function openOutboxTicket(botId: string, row: OutboxRow): Promise<void> {
  if (isStandalonePwa()) {
    return loadOutboxTicketUrl(botId, row, false).then((url) => {
      if (!openExternalInSafari(url)) throw new PopupBlockedError('popup_blocked')
    })
  }
  const w = window.open('', '_blank')
  if (!w) return Promise.reject(new PopupBlockedError('popup_blocked'))
  try {
    w.opener = null
  } catch {
  }
  return loadOutboxTicketUrl(botId, row, false).then(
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

export function shareFailureText(name: string, e: unknown): string {
  if (e instanceof PopupBlockedError) return t('瀏覽器擋下了分享視窗，請再按一次「分享」')
  return downloadFailure(name, e).text
}
