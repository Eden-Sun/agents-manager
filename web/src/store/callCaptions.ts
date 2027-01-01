import { create } from 'zustand'
import type { LiveCaption } from '../lib/callCaptions'

const MAX_KEPT = 200
const NONE: LiveCaption[] = []

const useCaptions = create<{ callId: string | null; lines: LiveCaption[] }>(() => ({ callId: null, lines: NONE }))

export function noteCallCaption(msg: LiveCaption & { call_id: string }): void {
  const { call_id, seq, who, text, after, at } = msg
  useCaptions.setState((s) => {
    const before = s.callId === call_id ? s.lines : NONE
    const lines = [...before.filter((l) => l.seq !== seq), { seq, who, text, after, at }].sort((a, b) => a.seq - b.seq)
    return { callId: call_id, lines: lines.slice(-MAX_KEPT) }
  })
}

export function clearCallCaptions(): void {
  useCaptions.setState({ callId: null, lines: NONE })
}

export function useCallCaptions(callId: string | null): LiveCaption[] {
  return useCaptions((s) => (callId !== null && s.callId === callId ? s.lines : NONE))
}
