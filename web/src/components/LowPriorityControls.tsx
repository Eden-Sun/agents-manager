import { useState } from 'react'
import * as api from '../api'
import { ApiError } from '../api/types'
import { useStore } from '../store/store'
import { lowPriorityView } from '../lib/lowPriority'
import { limitHitWhen } from '../lib/limitHitWhen'
import { useT } from '../lib/i18n'
import './lowPriority.css'

export function LowPriorityButton({ botId }: { botId: string }) {
  const t = useT()
  const bot = useStore((s) => s.bots.find((b) => b.id === botId))
  const busy = useStore((s) => {
    const st = s.runs[botId]?.agent_status
    return st === 'working' || st === 'blocked'
  })
  const notify = useStore((s) => s.notify)
  const [sending, setSending] = useState(false)
  if (!bot) return null
  const view = lowPriorityView(bot)
  if (view.kind !== 'offer' && view.kind !== 'active') return null
  const active = view.kind === 'active'
  const go = async () => {
    setSending(true)
    try {
      const res = await api.lowPriorityBot(botId)
      notify('info', res.action === 'stop' ? t('已送出 /low-priority，停止低優先權') : t('已送出 /low-priority，以低優先權繼續'))
      void useStore.getState().refreshState()
    } catch (e) {
      const reason = e instanceof ApiError ? String(e.body.reason ?? e.message) : String(e)
      notify('error', t('沒有送出：{reason}', { reason }))
    } finally {
      setSending(false)
    }
  }
  return (
    <button
      type="button"
      className="btn primary lp-btn"
      disabled={sending || (!active && busy)}
      title={
        active
          ? t('再送一次 /low-priority 就停止低優先權')
          : busy
            ? t('它正在忙，等這一輪停下來再以低優先權繼續')
            : t('送出 /low-priority：5 小時額度用完後，以低優先權繼續（用的是週額度）')
      }
      onClick={() => void go()}
    >
      {sending ? t('送出中…') : active ? t('停止低優先權') : t('以低優先權繼續')}
    </button>
  )
}

export function LowPriorityChip({ botId }: { botId: string }) {
  const t = useT()
  const bot = useStore((s) => s.bots.find((b) => b.id === botId))
  if (!bot) return null
  const view = lowPriorityView(bot)
  if (view.kind === 'exhausted') {
    return (
      <div className="lp-chip lp-chip-out" role="status">
        {t('本週低優先權額度已用完')}
      </div>
    )
  }
  if (view.kind === 'offer') {
    return (
      <div className="lp-chip lp-chip-offer" role="status">
        <span>{t('5 小時額度已用完')}</span>
        <LowPriorityButton botId={botId} />
      </div>
    )
  }
  if (view.kind !== 'active') return null
  const when = limitHitWhen(view.until)
  const text = when ? t('低優先權・到 {time}', { time: when }) : t('低優先權中')
  return (
    <div className="lp-chip" role="status">
      <span>{text}</span>
      {view.waiting ? <span className="lp-wait">{t('等待算力')}</span> : null}
      <LowPriorityButton botId={botId} />
    </div>
  )
}
