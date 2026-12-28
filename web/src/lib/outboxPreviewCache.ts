import * as api from '../api'
import { outboxFileVersion, tryOutboxCopies, type OutboxRow } from './outboxList'
import { createBlobUrlCache, type BlobLease } from './blobUrlCache'

const MAX_IDLE = 12
const cache = createBlobUrlCache(MAX_IDLE)

export const MAX_INFLIGHT = 4
export function createLimiter(max: number) {
  let running = 0
  const waiting: Array<() => void> = []
  const next = () => {
    while (running < max && waiting.length > 0) {
      running++
      waiting.shift()!()
    }
  }
  return function limited<T>(task: () => Promise<T>): Promise<T> {
    return new Promise<T>((resolve, reject) => {
      waiting.push(() => {
        task().then(resolve, reject).finally(() => {
          running--
          next()
        })
      })
      next()
    })
  }
}
const limited = createLimiter(MAX_INFLIGHT)
const defaultLoad = (botId: string, name: string) => limited(() => api.outboxFileUrl(botId, name))

export function blobFor(
  botId: string,
  name: string,
  version: number | string,
  load: (botId: string, name: string) => Promise<string> = defaultLoad,
): BlobLease {
  return cache.acquire(`${botId}\0${name}\0${version}`, () => load(botId, name))
}

export function blobForOutboxRow(botId: string, row: OutboxRow): BlobLease {
  let lease: BlobLease | undefined
  let released = false
  const url = tryOutboxCopies(row, (copy) => {
    lease?.release()
    lease = blobFor(copy.owner ?? botId, copy.name, outboxFileVersion(copy))
    if (released) lease.release()
    return lease.url
  })
  return { url, release: () => {
    released = true
    lease?.release()
  } }
}

export function clearOutboxPreviews() {
  cache.clear()
}

export function forgetOutboxPreview(botId: string, name: string) {
  const prefix = `${botId}\0${name}\0`
  cache.clear((key) => key.startsWith(prefix))
}
