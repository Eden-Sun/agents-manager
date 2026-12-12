import { useState } from 'react'
import { sendQueuedNow } from '../api'
import { ApiError } from '../api/types'
import { t } from '../lib/i18n'
import { useStore } from '../store/store'

export function useSendQueuedNow(botId: string, onSettled?: () => void) {
  const runId = useStore((s) => s.runs[botId]?.id ?? null)
  const notify = useStore((s) => s.notify)
  const [busy, setBusy] = useState(false)
  const click = async () => {
    setBusy(true)
    try {
      await sendQueuedNow(botId, runId)
    } catch (e) {
      if (e instanceof ApiError && e.status === 409 && (e.body as { reason?: string }).reason === 'nothing_queued') {
        notify('info', t('沒有排隊中的補充：已經送進去了'))
        onSettled?.()
      } else notify('error', e instanceof Error ? e.message : String(e))
    } finally {
      setBusy(false)
    }
  }
  return { busy, click }
}
