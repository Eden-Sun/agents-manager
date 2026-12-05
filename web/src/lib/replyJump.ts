export const REPLY_FLASH_MS = 1400
const LOAD_ROUNDS = 8

export function messageElement(id: string): HTMLElement | null {
  const el = document.querySelector(`[data-msg-id="${CSS.escape(id)}"]`)
  return el instanceof HTMLElement ? el : null
}

export function flashMessageElement(el: HTMLElement): void {
  const still = typeof window !== 'undefined' && (window.matchMedia?.('(prefers-reduced-motion: reduce)').matches ?? false)
  el.scrollIntoView({ block: 'center', behavior: still ? 'auto' : 'smooth' })
  el.classList.remove('reply-flash')
  void el.offsetWidth
  el.classList.add('reply-flash')
  window.setTimeout(() => el.classList.remove('reply-flash'), REPLY_FLASH_MS)
}

const settle = () => new Promise<void>((resolve) => window.setTimeout(resolve, 60))

export async function jumpToReplyTarget(opts: {
  botId: string
  messageId: string
  loadEarlier: (botId: string) => Promise<void>
  notFound: () => void
}): Promise<boolean> {
  for (let round = 0; round <= LOAD_ROUNDS; round++) {
    const el = messageElement(opts.messageId)
    if (el) {
      flashMessageElement(el)
      return true
    }
    if (round === LOAD_ROUNDS) break
    await opts.loadEarlier(opts.botId)
    await settle()
  }
  opts.notFound()
  return false
}
