import { shareOrSave } from '../share/shareImage'
import { loadOutboxBlob, loadOutboxTicketUrl } from './outboxFileBlob'
import { isStandalonePwa, openExternalInSafari, shouldShareOutboxViaTicket, type OutboxRow } from './outboxList'

export function shareOutboxFile(botId: string, row: OutboxRow): Promise<unknown> {
  const shareViaBlob = () => loadOutboxBlob(botId, row).then(({ blob, name }) => shareOrSave(blob, name, blob.type))
  if (!shouldShareOutboxViaTicket()) return shareViaBlob()
  if (isStandalonePwa()) {
    return loadOutboxTicketUrl(botId, row, false)
      .then((url) => {
        if (!openExternalInSafari(url)) return shareViaBlob()
      })
      .catch(() => shareViaBlob())
  }
  const w = window.open('', '_blank')
  if (!w) return shareViaBlob()
  try {
    w.opener = null
  } catch {}
  return loadOutboxTicketUrl(botId, row, false)
    .then((url) => {
      w.location.replace(url)
    })
    .catch(() => {
      try {
        w.close()
      } catch {}
      return shareViaBlob()
    })
}
