import type { Message, Turn } from '../api/types'

const RELAY_REQUEST_PREFIX = 'relay-request:'

export function markRelayTracked(messages: Message[], turns: Readonly<Record<string, Pick<Turn, 'client_request_id'>>>): Message[] {
  let changed = false
  const out = messages.map((m) => {
    if (m.role !== 'user' || m.relay_from == null || !m.turn_id) return m
    const turn = turns[m.turn_id]
    if (!turn) return m
    const tracked = turn.client_request_id?.startsWith(RELAY_REQUEST_PREFIX) ?? false
    if (m.relay_tracked === tracked) return m
    changed = true
    return { ...m, relay_tracked: tracked }
  })
  return changed ? out : messages
}
