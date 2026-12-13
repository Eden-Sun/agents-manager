import { useState } from 'react'
import { useT } from '../lib/i18n'
import { insertQueuedNow } from '../store/queuedInsert'
import { useStore } from '../store/store'

export function QueuedInsertButton({ botId, turnId, onRestored }: { botId: string; turnId: string; onRestored: () => void }) {
  const t = useT()
  const runId = useStore((s) => s.runs[botId]?.id ?? null)
  const [busy, setBusy] = useState(false)
  if (!runId) return null
  const click = async () => {
    if (busy) return
    setBusy(true)
    try {
      if ((await insertQueuedNow(botId, turnId, runId)) === 'restored') onRestored()
    } finally {
      setBusy(false)
    }
  }
  return (
    <button
      type="button"
      className="mini-btn"
      disabled={busy}
      title={t('立刻插隊送出這則排隊中的訊息：打斷目前這一回合，改送這一句')}
      onClick={() => void click()}
    >
      {busy ? t('插入中…') : t('現在插入')}
    </button>
  )
}
