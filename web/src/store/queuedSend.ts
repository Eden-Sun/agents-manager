import type { Message, Run, Turn } from '../api/types'

export interface QueuedSend {
  turnId: string
  text: string
  attachments: string[]
}

export type QueuedLane = 'relay' | 'daemon'

export interface QueuedNotice {
  turnId: string
  lane: QueuedLane
  text: string
}

export function isUserQueueLane(turn: Turn): boolean {
  return turn.queue_class === 'user' || turn.queue_class == null || turn.queue_class === ''
}

function laneOf(turn: Turn): QueuedLane {
  return turn.queue_class === 'relay' ? 'relay' : 'daemon'
}

function userMessageOf(state: { messages: Record<string, Message[]> }, botId: string, turnId: string): Message | undefined {
  return (state.messages[botId] ?? []).find((candidate) => candidate.turn_id === turnId && candidate.role === 'user')
}

export const DEFAULT_USER_QUEUE_LIMIT = 3
export const LEGACY_USER_QUEUE_LIMIT = 1

export function queuedSendsFor(
  state: { turns: Record<string, Record<string, Turn>>; messages: Record<string, Message[]>; runs?: Record<string, Run | null> },
  botId: string,
): QueuedSend[] {
  const running = state.runs?.[botId]?.state === 'running'
  return Object.values(state.turns[botId] ?? {})
    .filter((candidate) => candidate.status === 'queued' && (candidate.awaitsIdle || (running && candidate.awaitsStart)) && isUserQueueLane(candidate))
    .sort((a, b) => a.created_at.localeCompare(b.created_at) || a.id.localeCompare(b.id))
    .map((turn) => {
      const message = userMessageOf(state, botId, turn.id)
      return {
        turnId: turn.id,
        text: message?.content ?? '',
        attachments: message?.attachments.map((attachment) => attachment.id) ?? [],
      }
    })
}

export function queuedSendFor(
  state: { turns: Record<string, Record<string, Turn>>; messages: Record<string, Message[]>; runs?: Record<string, Run | null> },
  botId: string,
): QueuedSend | null {
  return queuedSendsFor(state, botId)[0] ?? null
}

export function queuedNoticesFor(
  state: { turns: Record<string, Record<string, Turn>>; messages: Record<string, Message[]> },
  botId: string,
): QueuedNotice[] {
  return Object.values(state.turns[botId] ?? {})
    .filter((candidate) => candidate.status === 'queued' && candidate.awaitsIdle && !isUserQueueLane(candidate))
    .sort((a, b) => a.created_at.localeCompare(b.created_at))
    .map((turn) => ({
      turnId: turn.id,
      lane: laneOf(turn),
      text: userMessageOf(state, botId, turn.id)?.content ?? '',
    }))
}

export function prependDraft(text: string, current: string): string {
  return text ? (current ? `${text}\n${current}` : text) : current
}
