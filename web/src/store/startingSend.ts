import type { Message, Turn } from '../api/types'
import { t } from '../lib/i18n'
import { isUserQueueLane } from './queuedSend'

export interface StartingSend {
  turnId: string
  text: string
  attachments: number
  startError: string | null
}

export function startingSends(turns: Record<string, Turn> | undefined, messages: Message[] | undefined, running = false): StartingSend[] {
  if (running) return []
  return Object.values(turns ?? {})
    .filter((t) => t.status === 'queued' && t.awaitsStart && isUserQueueLane(t))
    .sort((a, b) => a.created_at.localeCompare(b.created_at) || a.id.localeCompare(b.id))
    .map((turn) => {
      const msg = (messages ?? []).find((m) => m.turn_id === turn.id && m.role === 'user')
      return {
        turnId: turn.id,
        text: msg?.content ?? '',
        attachments: msg?.attachments.length ?? 0,
        startError: turn.startError,
      }
    })
}

export function startingSend(turns: Record<string, Turn> | undefined, messages: Message[] | undefined, running = false): StartingSend | null {
  return startingSends(turns, messages, running)[0] ?? null
}

export function runEndedReason(startError: string): string | null {
  if (startError === '它的 run 已經結束' || startError === 'bot 已被停止') return startError
  const m = /^run 已結束（([\s\S]*)）$/.exec(startError)
  if (!m) return null
  const reason = m[1].trim()
  return reason.length > 24 ? `${reason.slice(0, 24)}…` : reason
}

export function startingSendLabel(s: StartingSend, hasRun = false, count = 1): string {
  const ended = s.startError ? runEndedReason(s.startError) : null
  if (ended && !hasRun) {
    return count > 1
      ? t('Bot 已停止（{reason}），{n} 則還沒送出，下次啟動會再送：', { reason: ended, n: count })
      : t('Bot 已停止（{reason}），還沒送出，下次啟動會再送：', { reason: ended })
  }
  if (s.startError && !hasRun) {
    return count > 1
      ? t('沒能啟動（{reason}），{n} 則還沒送出：', { reason: s.startError, n: count })
      : t('沒能啟動（{reason}），還沒送出：', { reason: s.startError })
  }
  return count > 1 ? t('{n} 則等它啟動：', { n: count }) : t('啟動中，起來後自動送出：')
}

export function noteQueuedTurn(
  s: { turns: Record<string, Record<string, Turn>> },
  botId: string,
  turnId: string,
  crid: string,
  awaitsStart: boolean,
  awaitsIdle = false,
): { turns: Record<string, Record<string, Turn>> } | Record<string, never> {
  if (s.turns[botId]?.[turnId]) return {}
  const turn: Turn = {
    id: turnId,
    conversation_id: '',
    run_id: null,
    bot_id: botId,
    origin: 'web',
    status: 'queued',
    delivery: 'pending',
    unverified: false,
    autoResend: true,
    awaitsStart,
    awaitsIdle,
    startError: null,
    client_request_id: crid,
    created_at: new Date().toISOString(),
    completed_at: null,
  }
  return { turns: { ...s.turns, [botId]: { ...(s.turns[botId] ?? {}), [turnId]: turn } } }
}
