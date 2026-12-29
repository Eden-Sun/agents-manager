const KEY = 'am.voiceCall.resume'

export interface CallResume {
  bot_id: string
  call_id: string
}

export function rememberCallResume(botId: string, callId: string): void {
  try {
    sessionStorage.setItem(KEY, JSON.stringify({ bot_id: botId, call_id: callId }))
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
    return typeof v?.bot_id === 'string' && typeof v.call_id === 'string' ? { bot_id: v.bot_id, call_id: v.call_id } : null
  } catch {
    return null
  }
}
