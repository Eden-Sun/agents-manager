import { useEffect } from 'react'
import { dialogOpen } from '../lib/dialogOpen'
import { isImeEnter } from '../lib/ime'
import { requestBotToTop } from '../lib/scrollBot'
import { settingsBlocksLeave } from '../lib/settingsLeaveGuard'
import { useStore } from '../store/store'

function shownPrimaryIds(): string[] {
  return [...document.querySelectorAll<HTMLElement>('.unread-chip[data-bot-id]')]
    .filter((el) => {
      const box = el.closest('.unread-group, .unread-pin-grid')
      return !box || el.getBoundingClientRect().bottom <= box.getBoundingClientRect().bottom + 1
    })
    .map((el) => el.dataset.botId ?? '')
}

function slotOf(code: string): number | null {
  const m = /^Digit([1-9])$/.exec(code)
  return m ? Number(m[1]) - 1 : null
}

export function usePrimaryJumpKeys() {
  const selectBot = useStore((s) => s.selectBot)
  useEffect(() => {
    const onKey = (e: KeyboardEvent) => {
      if (!e.altKey || e.metaKey || e.ctrlKey || e.shiftKey || isImeEnter(e) || e.defaultPrevented) return
      const slot = slotOf(e.code)
      if (slot === null) return
      if (dialogOpen()) return
      const id = shownPrimaryIds()[slot]
      if (!id) return
      e.preventDefault()
      if (settingsBlocksLeave()) return
      selectBot(id)
      requestBotToTop(id)
    }
    window.addEventListener('keydown', onKey)
    return () => window.removeEventListener('keydown', onKey)
  }, [selectBot])
}
