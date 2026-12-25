import { useEffect, useState } from 'react'
import { createLedgerItems } from '../api/ledger'
import type { Message } from '../api/types'
import { useT } from '../lib/i18n'
import { clampQuote, replyQuoteFromMessage, trackingTitle } from '../lib/replyQuote'
import { focusComposer, useReplyQuotes } from '../lib/replyQuoteStore'
import { useStore } from '../store/store'
import { bumpLedgerRev } from '../store/prune'
import { ReplyIcon } from './ReplyIcon'
import './replyQuote.css'

interface Selection {
  messageId: string
  text: string
  top: number
  left: number
}

const messageOf = (node: Node | null): HTMLElement | null => {
  const el = node instanceof Element ? node : (node?.parentElement ?? null)
  return el?.closest<HTMLElement>('[data-msg-id]') ?? null
}

function readSelection(): Selection | null {
  const sel = window.getSelection()
  if (!sel || sel.isCollapsed || sel.rangeCount === 0) return null
  const text = sel.toString().trim()
  if (!text) return null
  const start = messageOf(sel.anchorNode)
  if (!start || start !== messageOf(sel.focusNode)) return null
  const range = sel.getRangeAt(0)
  const bubble = start.querySelector('.bubble')
  if (!bubble || !bubble.contains(range.commonAncestorContainer)) return null
  const rect = range.getBoundingClientRect()
  if (rect.width === 0 && rect.height === 0) return null
  const messageId = start.dataset.msgId
  if (!messageId) return null
  return { messageId, text, top: Math.max(8, rect.top - 44), left: rect.left + rect.width / 2 }
}

function findMessage(id: string): { botId: string; msg: Message } | null {
  const all = useStore.getState().messages
  for (const botId of Object.keys(all)) {
    const msg = (all[botId] ?? []).find((m) => m.id === id)
    if (msg) return { botId, msg }
  }
  return null
}

export function ReplySelectionPopover() {
  const t = useT()
  const [sel, setSel] = useState<Selection | null>(null)
  const notify = useStore((s) => s.notify)

  useEffect(() => {
    if (typeof window === 'undefined' || !window.matchMedia) return
    const wide = window.matchMedia('(min-width: 641px)').matches
    const coarse = window.matchMedia('(pointer: coarse)').matches
    if (!wide || coarse) return
    let frame = 0
    const read = () => {
      frame = 0
      setSel(readSelection())
    }
    const onChange = () => {
      if (!frame) frame = requestAnimationFrame(read)
    }
    const hide = () => setSel(null)
    const onKey = (e: KeyboardEvent) => {
      if (e.key === 'Escape') setSel(null)
    }
    document.addEventListener('selectionchange', onChange)
    document.addEventListener('keydown', onKey)
    window.addEventListener('scroll', hide, { capture: true, passive: true })
    return () => {
      if (frame) cancelAnimationFrame(frame)
      document.removeEventListener('selectionchange', onChange)
      document.removeEventListener('keydown', onKey)
      window.removeEventListener('scroll', hide, { capture: true })
    }
  }, [])

  if (!sel) return null

  const reply = () => {
    const found = findMessage(sel.messageId)
    if (found) {
      useReplyQuotes.getState().setQuote(found.botId, replyQuoteFromMessage(found.msg, clampQuote(sel.text)))
      focusComposer(found.botId)
    }
    setSel(null)
  }

  const track = async () => {
    const found = findMessage(sel.messageId)
    const projectId = found ? (useStore.getState().bots.find((b) => b.id === found.botId)?.project_id ?? null) : null
    const title = trackingTitle(sel.text)
    setSel(null)
    if (!found || !projectId || !title) {
      notify('error', t('這則訊息不在專案裡，無法加入追蹤'))
      return
    }
    try {
      const created = await createLedgerItems(projectId, { source_message_id: found.msg.id, title, status: 'untriaged' })
      if (created.length) {
        useStore.setState((s) => ({ ledgerRev: bumpLedgerRev(s.ledgerRev, found.msg.id) }))
      }
      notify('info', t('已加入追蹤，交管理者整理'))
    } catch {
      notify('error', t('帳本操作失敗'))
    }
  }

  return (
    <div className="reply-selection-pop" role="toolbar" aria-label={t('引用反白的文字')} style={{ top: sel.top, left: sel.left }} onMouseDown={(e) => e.preventDefault()}>
      <button type="button" onClick={reply}>
        <ReplyIcon /> {t('回覆')}
      </button>
      <button type="button" onClick={() => void track()}>
        ＋ {t('追蹤')}
      </button>
    </div>
  )
}
