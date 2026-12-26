import { create } from 'zustand'
import type { Message } from '../api/types'
import { parseCallTalk, type CallTalk } from '../lib/callTalk'

const useLive = create<{ byBot: Record<string, CallTalk> }>(() => ({ byBot: {} }))

export function noteCallTalk(botId: string, msg: Message): void {
  const talk = parseCallTalk(msg)
  if (!talk) return
  useLive.setState((s) => {
    const cur = s.byBot[botId]
    if (cur && cur.callId !== talk.callId && cur.startedAt > talk.startedAt) return s
    return { byBot: { ...s.byBot, [botId]: talk } }
  })
}

export function useCallTalkLive(botId: string | null, callId: string | null): CallTalk | null {
  return useLive((s) => {
    const talk = botId ? s.byBot[botId] : undefined
    return talk && talk.callId === callId ? talk : null
  })
}

export function resetCallTalkLiveForTest(): void {
  useLive.setState({ byBot: {} })
}
