const KEY = 'am.voiceCall.resume'

export interface CallResume {
  bot_id: string
  call_id: string
  muted?: boolean
}

export function rememberCallResume(botId: string, callId: string, muted: boolean): void {
  try {
    sessionStorage.setItem(KEY, JSON.stringify({ bot_id: botId, call_id: callId, muted }))
  } catch {
  }
}

export function forgetCallResume(): void {
  try {
    sessionStorage.removeItem(KEY)
  } catch {
  }
}

export function readCallResume(): CallResume | null {
  try {
    const raw = sessionStorage.getItem(KEY)
    if (!raw) return null
    const v = JSON.parse(raw) as Partial<CallResume> | null
    if (typeof v?.bot_id !== 'string' || typeof v.call_id !== 'string') return null
    return { bot_id: v.bot_id, call_id: v.call_id, ...(typeof v.muted === 'boolean' ? { muted: v.muted } : {}) }
  } catch {
    return null
  }
}
