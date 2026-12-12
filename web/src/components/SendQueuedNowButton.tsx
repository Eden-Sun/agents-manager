import { useState } from 'react'
import type { Message } from '../api/types'
import { useT } from '../lib/i18n'
import { useStore } from '../store/store'
import { useSendQueuedNow } from './useSendQueuedNow'

export function SendQueuedNowButton({ botId, inFlightTurnId, inputEmpty }: { botId: string; inFlightTurnId: string | null | undefined; inputEmpty: boolean }) {
  const t = useT()
  const isClaude = useStore((s) => s.bots.find((b) => b.id === botId)?.kind === 'claude')
  const hasSupplement = useStore((s) =>
    Boolean(inFlightTurnId) && (s.messages[botId] ?? []).some((m) => m.turn_id === inFlightTurnId && m.role === 'user' && m.sent_via === 'supplement'),
  )
  const { busy, click } = useSendQueuedNow(botId)
  if (!inFlightTurnId || !isClaude || !hasSupplement || !inputEmpty) return null
  return (
    <button type="button" className="mini-btn" disabled={busy} title={t('補充還排在終端佇列（CLI 正在跑工具）時，把執行中的指令移到背景、立刻送進去')} onClick={() => void click()}>
      {t('送出排隊的補充')}
    </button>
  )
}

export function QueuedInsertButton({ botId }: { botId: string }) {
  const t = useT()
  const [gone, setGone] = useState(false)
  const { busy, click } = useSendQueuedNow(botId, () => setGone(true))
  if (gone) return null
  return (
    <button
      type="button"
      className="mini-btn"
      disabled={busy}
      title={t('立刻插隊送出這則排隊中的訊息：打斷目前這一回合，改送這一句')}
      onClick={() => void click()}
    >
      {t('現在插入')}
    </button>
  )
}

export function SupplementSendNow({ msg: m }: { msg: Pick<Message, 'role' | 'sent_via' | 'turn_id' | 'bot_id'> }) {
  const t = useT()
  const botId = m.bot_id ?? ''
  const eligible = useStore((s) =>
    m.role === 'user' && m.sent_via === 'supplement' && Boolean(botId) && Boolean(m.turn_id) &&
    s.bots.find((b) => b.id === botId)?.kind === 'claude' &&
    Object.values(s.turns[botId] ?? {}).some((x) => x.id === m.turn_id && x.status === 'in_flight'),
  )
  const [gone, setGone] = useState(false)
  const { busy, click } = useSendQueuedNow(botId, () => setGone(true))
  if (!eligible || gone) return null
  return (
    <button
      type="button"
      className="queued-jump"
      disabled={busy}
      aria-label={t('插隊送出：執行中的指令移到背景，立刻送出這則排隊中的補充')}
      title={t('補充還排在終端佇列（CLI 正在跑工具）時，把執行中的指令移到背景、立刻送進去')}
      onClick={() => void click()}
    >
      <span className="queued-jump-icon" aria-hidden="true">⤴</span>
      {t('插隊送出')}
    </button>
  )
}
