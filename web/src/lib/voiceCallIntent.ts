const KEY = 'am.voiceCall.intent'

export interface CallIntent {
  bot_id: string
  call_id: string
  muted: boolean
  ending: boolean
}

export function readCallIntent(): CallIntent | null {
  try {
    const raw = globalThis.sessionStorage?.getItem(KEY)
    if (!raw) return null
    const v = JSON.parse(raw) as Partial<CallIntent> | null
    if (typeof v?.bot_id !== 'string' || typeof v.call_id !== 'string') return null
    return {
      bot_id: v.bot_id,
      call_id: v.call_id,
      muted: v.muted !== false,
      ending: v.ending === true,
    }
  } catch {
    return null
  }
}

export function writeCallIntent(intent: CallIntent): boolean {
  try {
    const storage = globalThis.sessionStorage
    if (!storage) return false
    storage.setItem(KEY, JSON.stringify(intent))
    return true
  } catch {
    clearCallIntent()
    return false
  }
}

export function clearCallIntent(): void {
  try {
    globalThis.sessionStorage?.removeItem(KEY)
  } catch {
  }
}
