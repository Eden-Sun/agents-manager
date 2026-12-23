import * as api from '../api'
import type { OutboxFile } from '../api'
import { splitOutboxName, tryOutboxCopies, type OutboxRow } from './outboxList'

export async function loadOutboxTicketUrl(botId: string, row: OutboxRow, inline = true): Promise<string> {
  return tryOutboxCopies(row, (file) => api.outboxFileTicketUrl(file.owner ?? botId, file.name, inline))
}

export async function loadOutboxBlob(botId: string, row: OutboxRow, signal?: AbortSignal): Promise<{ blob: Blob; name: string }> {
  let used: OutboxFile = row
  const raw = await tryOutboxCopies(row, (file) => {
    used = file
    return api.outboxFileUrl(file.owner ?? botId, file.name, true, signal)
  })
  try {
    const blob = await (await fetch(raw, { signal })).blob()
    return { blob, name: splitOutboxName(used.name).base }
  } finally {
    URL.revokeObjectURL(raw)
  }
}
