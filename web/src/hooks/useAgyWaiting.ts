import { agyWaiting } from '../lib/agyWaiting'
import { queuedSendFor } from '../store/queuedSend'
import { inFlightTurn, useStore } from '../store/store'
import { useNow } from './useHostOffline'

export function useAgyWaiting(botId: string) {
  const run = useStore((s) => s.runs[botId])
  const inFlight = useStore((s) => inFlightTurn(s, botId) !== null)
  const queuedSend = useStore((s) => queuedSendFor(s, botId) !== null)
  const now = useNow(Boolean(run?.agy_waiting) && inFlight)
  return agyWaiting(run, inFlight, now, queuedSend)
}
