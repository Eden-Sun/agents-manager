import { ApiError } from '../api/types'

export const TRANSIENT_NOT_SENT_REASONS: ReadonlySet<string> = new Set([
  'composer_unreadable',
  'transcript_not_ready',
  'codex_log_not_ready',
  'transcript_unreadable',
])

export const TRANSIENT_RETRY_DELAYS_MS = [1500, 3000, 5000]

let retryWait: (ms: number) => Promise<void> = (ms) => new Promise((resolve) => setTimeout(resolve, ms))

export function setRetryWaitForTest(wait: ((ms: number) => Promise<void>) | null): void {
  retryWait = wait ?? ((ms) => new Promise((resolve) => setTimeout(resolve, ms)))
}

export function isTransientNotSent(e: unknown): boolean {
  if (!(e instanceof ApiError) || e.status !== 409) return false
  const reason = e.body.reason
  return e.body.sent === false && e.body.retryable === true && typeof reason === 'string' && TRANSIENT_NOT_SENT_REASONS.has(reason)
}

export interface TransientRetryOptions {
  cancelled: () => boolean
  onWait: (attempt: number) => void
}

export async function retryTransientNotSent<T>(send: () => Promise<T>, o: TransientRetryOptions): Promise<T> {
  for (let attempt = 0; ; attempt++) {
    try {
      return await send()
    } catch (e) {
      if (!isTransientNotSent(e) || attempt >= TRANSIENT_RETRY_DELAYS_MS.length || o.cancelled()) throw e
      o.onWait(attempt + 1)
      await retryWait(TRANSIENT_RETRY_DELAYS_MS[attempt])
      if (o.cancelled()) throw e
    }
  }
}
