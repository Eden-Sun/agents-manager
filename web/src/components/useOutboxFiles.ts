import { useT } from '../lib/i18n'
import { useEffect, useRef, useState } from 'react'
import * as api from '../api'
import type { OutboxExpiredFile, OutboxFile } from '../api'
import { ApiError } from '../api/types'
import { previewReasonText } from '../api/preview'
import {
  downloadFailure,
  isStandalonePwa,
  lastSettledTurnKey,
  LOAD_FAILED,
  mergeOutboxFiles,
  openExternalInSafari,
  outboxFileKey,
  outboxFileVersion,
  readOutbox,
  relayedOutboxRefs,
  remainingNow,
  splitOutboxName,
  tryOutboxCopies,
  shouldUseOutboxTicketForPdf,
  type OutboxRow,
} from '../lib/outboxList'
import { isHtmlFile } from '../lib/htmlPreview'
import { blobForOutboxRow, clearOutboxPreviews, forgetOutboxPreview } from '../lib/outboxPreviewCache'
import { forgetOutboxShare, pruneOutboxShares } from '../lib/outboxShare'
import { forgetAttachmentPreview } from '../lib/attachmentLoad'
import { useStore } from '../store/store'

const outboxRemovals = new Set<(keys: ReadonlySet<string>) => void>()

export type OutboxDeleteFailure = { file: OutboxFile; error: unknown }

export function useOutboxFiles(options?: { botId?: string | null; pollMs?: number }) {
  const t = useT()
  const selectedBotId = useStore((s) => s.selectedBotId)
  const explicitBot = Boolean(options && 'botId' in options)
  const botId = explicitBot ? options?.botId ?? null : selectedBotId
  const pollMs = options?.pollMs ?? 0
  const botName = useStore((s) => s.bots.find((b) => b.id === botId)?.name ?? botId ?? '')
  const notify = useStore((s) => s.notify)
  const settledTurn = useStore((s) => (botId ? lastSettledTurnKey(s.turns[botId]) : ''))
  const relayKey = useStore((s) => (botId ? JSON.stringify(relayedOutboxRefs(s.messages[botId], botId)) : '{}'))
  const [listing, setListing] = useState({ files: [] as OutboxRow[], fetchedAt: 0 })
  const { files, fetchedAt } = listing
  const [reason, setReason] = useState<string | null>(null)
  const [dir, setDir] = useState('')
  const [kept, setKept] = useState(false)
  const [loadedFor, setLoadedFor] = useState<string | null>(null)
  const [busy, setBusy] = useState<{ key: string; mode: 'download' | 'preview' | 'delete' } | null>(null)
  const botRef = useRef(botId)
  useEffect(() => {
    botRef.current = botId
  }, [botId])
  const [now, setNow] = useState(() => Date.now())

  const [nonce, setNonce] = useState(0)
  const removalsDuringLoad = useRef<Set<string> | null>(null)

  const [lastBot, setLastBot] = useState(botId)
  if (lastBot !== botId) {
    setLastBot(botId)
    setListing({ files: [], fetchedAt: 0 })
    setReason(null)
    setDir('')
    setKept(false)
    setLoadedFor(null)
  }

  useEffect(() => () => {
    if (!explicitBot) clearOutboxPreviews()
  }, [botId, explicitBot])

  useEffect(() => {
    if (!botId || !(pollMs > 0)) return
    const tick = () => {
      if (typeof document !== 'undefined' && document.visibilityState === 'hidden') return
      setNonce((n) => n + 1)
    }
    const id = window.setInterval(tick, pollMs)
    const onVis = () => {
      if (document.visibilityState !== 'hidden') setNonce((n) => n + 1)
    }
    document.addEventListener('visibilitychange', onVis)
    return () => {
      window.clearInterval(id)
      document.removeEventListener('visibilitychange', onVis)
    }
  }, [botId, pollMs])

  useEffect(() => {
    pruneOutboxShares(new Set(files.map((row) => row.key)))
  }, [files])

  useEffect(() => {
    const t = setInterval(() => setNow(Date.now()), 30_000)
    return () => clearInterval(t)
  }, [])

  useEffect(() => {
    if (!botId) return
    let alive = true
    const removed = new Set<string>()
    removalsDuringLoad.current = removed
    void (async () => {
      const out = await readOutbox(() => api.fetchOutbox(botId))
      const refs = JSON.parse(relayKey) as Record<string, string[]>
      const relayed = await relayedFiles(botId, refs)
      if (!alive) return
      removalsDuringLoad.current = null
      const loadedAt = Date.now()
      setListing((current) => {
        const keptCopies = current.files.flatMap((row) => row.copies.filter((copy) =>
          copy.owner && relayed.unavailable.has(copy.owner) && refs[copy.owner]?.includes(copy.name),
        )).map((copy) => ({ ...copy, remainingSecs: remainingNow(copy, current.fetchedAt, loadedAt) }))
        const listed = [...out.files, ...relayed.files, ...keptCopies]
          .filter((file) => !removed.has(outboxFileKey(file.owner ?? botId, file.name)))
        const next = mergeOutboxFiles(listed, botId)
        const keys = new Set(next.map((row) => row.key))
        const previousKeys = new Map(current.files.flatMap((row) => row.copies.map((copy) =>
          [outboxFileKey(copy.owner ?? botId, copy.name), row.key] as const,
        )))
        const files = next.map((row) => {
          const key = previousKeys.get(row.key)
          if (!key || keys.has(key)) return row
          keys.add(key)
          return { ...row, key }
        })
        return { files, fetchedAt: loadedAt }
      })
      setReason(out.reason)
      setDir(out.dir)
      setKept(out.kept === true)
      setNow(loadedAt)
      setLoadedFor(botId)
    })()
    return () => {
      alive = false
      removalsDuringLoad.current = null
    }
  }, [botId, nonce, settledTurn, relayKey])

  useEffect(() => {
    if (!botId) return
    const update = (keys: ReadonlySet<string>) => {
      for (const key of keys) removalsDuringLoad.current?.add(key)
      setListing((current) => ({
        ...current,
        files: current.files.flatMap((row) => {
          const copies = row.copies.filter((file) => !keys.has(outboxFileKey(file.owner ?? botId, file.name)))
          if (copies.length === row.copies.length) return [row]
          return copies.length > 0 ? [{ ...copies[0], copies, key: row.key }] : []
        }),
      }))
    }
    outboxRemovals.add(update)
    return () => { outboxRemovals.delete(update) }
  }, [botId])

  const transfer = async (row: OutboxRow, mode: 'download' | 'preview', onUrl: (url: string) => void) => {
    if (!botId) return
    const mine = { key: row.key, mode }
    const missing = new Set<string>()
    let attempted: OutboxFile = row
    const markMissing = (file: OutboxFile) => missing.add(outboxFileKey(file.owner ?? botId, file.name))
    setBusy(mine)
    try {
      const url = await tryOutboxCopies(row, (file) => {
        attempted = file
        const from = file.owner ?? botId
        if (mode === 'preview' && shouldUseOutboxTicketForPdf(file.name)) return api.outboxFileTicketUrl(from, file.name, true)
        if (mode === 'preview' && isHtmlFile(file.name)) return api.outboxFilePageUrl(from, file.name)
        return api.outboxFileUrl(from, file.name, mode === 'preview')
      }, markMissing)
      onUrl(url)
    } catch (error) {
      const publicUrlReason = error instanceof ApiError ? String(error.body.reason ?? '') : ''
      if (mode === 'preview' && publicUrlReason === 'preview_public_url_required' && error instanceof ApiError) {
        notify('error', previewReasonText(publicUrlReason, error.body) ?? publicUrlReason)
        throw error
      }
      const { text, gone } = downloadFailure(attempted.name, error, attempted.kept ?? (attempted.owner === undefined && kept))
      if (botRef.current === botId) {
        if (gone) {
          markMissing(attempted)
          setLoadedFor(null)
          setNonce((n) => n + 1)
        }
        notify('error', text)
      } else {
        const label = useStore.getState().bots.find((b) => b.id === botId)?.name ?? botId
        notify('error', t('{label} 的檔案：{text}', { label, text }))
      }
      throw error
    } finally {
      if (missing.size > 0 && botRef.current === botId) {
        for (const update of outboxRemovals) update(missing)
      }
      setBusy((current) => current === mine ? null : current)
    }
  }

  const download = (row: OutboxRow) =>
    transfer(row, 'download', (url) => {
      const a = document.createElement('a')
      a.href = url
      a.download = splitOutboxName(row.name).base
      document.body.appendChild(a)
      a.click()
      a.remove()
      setTimeout(() => URL.revokeObjectURL(url), 10_000)
    }).catch(() => {})

  const openPreview = async (row: OutboxRow) => {
    if (!botId) return
    if (isStandalonePwa() && shouldUseOutboxTicketForPdf(row.name)) {
      await transfer(row, 'preview', (url) => {
        if (!openExternalInSafari(url)) {
          throw new Error(t('無法導向預覽分頁'))
        }
      }).catch(() => {})
      return
    }
    const w = window.open('', '_blank')
    if (!w) {
      notify('error', t('瀏覽器擋了彈出視窗'))
      return
    }
    try {
      w.opener = null
    } catch {}

    try {
      await transfer(row, 'preview', (url) => {
        const ticket = url.startsWith('/api/outbox-ticket/') || /^https?:\/\//.test(url)
        try {
          if (ticket) w.location.replace(url)
          else w.location.href = url
        } catch {
          URL.revokeObjectURL(url)
          throw new Error(t('無法導向預覽分頁'))
        }
        if (ticket) return
        const timer = setInterval(() => {
          try {
            if (!w.closed) return
          } catch {}
          clearInterval(timer)
          URL.revokeObjectURL(url)
        }, 30_000)
      })
    } catch (error) {
      try {
        w.close()
      } catch {}
      if (error instanceof ApiError && String(error.body.reason ?? '') === 'preview_public_url_required') {
        void download(row)
      }
    }
  }

  const remove = async (row: OutboxRow): Promise<OutboxDeleteFailure[]> => {
    if (!botId) return []
    const mine = { key: row.key, mode: 'delete' as const }
    const removed = new Set<string>()
    const failures: OutboxDeleteFailure[] = []
    setBusy(mine)
    try {
      for (const file of row.copies) {
        const from = file.owner ?? botId
        try {
          const attachment = await api.deleteOutboxFile(from, file.name)
          removed.add(outboxFileKey(from, file.name))
          forgetOutboxPreview(from, file.name)
          forgetOutboxShare(from, file.name)
          if (attachment) forgetAttachmentPreview(attachment)
        } catch (error) {
          failures.push({ file, error })
        }
      }
      if (removed.size > 0) for (const update of outboxRemovals) update(removed)
      return failures
    } finally {
      setBusy((current) => current === mine ? null : current)
    }
  }

  const refresh = () => {
    if (!botId) return
    setLoadedFor(null)
    setNonce((n) => n + 1)
  }

  return { botId, botName, files, reason, dir, kept, fetchedAt, now, loadedFor, busy, refresh, download, openPreview, remove }
}

export function useOutboxExpired(options?: { botId?: string | null }) {
  const selectedBotId = useStore((s) => s.selectedBotId)
  const explicitBot = Boolean(options && 'botId' in options)
  const botId = explicitBot ? options?.botId ?? null : selectedBotId
  const [files, setFiles] = useState<OutboxExpiredFile[]>([])
  const [keepDays, setKeepDays] = useState(7)
  const [reason, setReason] = useState<string | null>(null)
  const [loadedFor, setLoadedFor] = useState<string | null>(null)
  const [busyName, setBusyName] = useState<string | null>(null)
  const [now, setNow] = useState(() => Date.now())
  const [nonce, setNonce] = useState(0)
  const botRef = useRef(botId)
  useEffect(() => {
    botRef.current = botId
  }, [botId])
  const [lastBot, setLastBot] = useState(botId)
  if (lastBot !== botId) {
    setLastBot(botId)
    setFiles([])
    setReason(null)
    setLoadedFor(null)
    setBusyName(null)
  }

  useEffect(() => {
    const t = setInterval(() => setNow(Date.now()), 30_000)
    return () => clearInterval(t)
  }, [])

  useEffect(() => {
    if (!botId) return
    let alive = true
    void (async () => {
      try {
        const out = await api.fetchOutboxExpired(botId)
        if (!alive) return
        setFiles(out.files)
        setKeepDays(out.keepDays)
        setReason(out.reason)
        setNow(Date.now())
        setLoadedFor(botId)
      } catch {
        if (!alive) return
        setFiles([])
        setReason(LOAD_FAILED)
        setLoadedFor(botId)
      }
    })()
    return () => {
      alive = false
    }
  }, [botId, nonce])

  const refresh = () => {
    if (!botId) return
    setLoadedFor(null)
    setNonce((n) => n + 1)
  }

  const restore = async (name: string): Promise<string> => {
    const forBot = botRef.current
    if (!forBot) throw new Error('no bot selected')
    setBusyName(name)
    try {
      const restored = await api.restoreOutboxExpired(forBot, name)
      if (botRef.current === forBot) {
        setFiles((current) => current.filter((f) => f.name !== name))
      }
      return restored
    } finally {
      if (botRef.current === forBot) setBusyName((current) => (current === name ? null : current))
    }
  }

  return { botId, files, keepDays, reason, loadedFor, busyName, now, refresh, restore }
}

export function useOutboxImageUrl(botId: string | null, row: OutboxRow | null): { ready: boolean; url: string | null } {
  const key = botId && row ? `${botId}/${row.key}/${outboxFileVersion(row)}` : ''
  const [src, setSrc] = useState<{ key: string; url: string | null }>({ key: '', url: null })

  useEffect(() => {
    if (!botId || !row) return
    let alive = true
    const lease = blobForOutboxRow(botId, row)
    lease.url.then(
      (url) => alive && setSrc({ key, url }),
      () => alive && setSrc({ key, url: null }),
    )
    return () => {
      alive = false
      lease.release()
    }
  }, [botId, row, key])

  const ready = Boolean(key) && src.key === key
  return { ready, url: ready ? src.url : null }
}

async function relayedFiles(selfId: string, refs: Record<string, string[]>) {
  const bots = useStore.getState().bots
  const unavailable = new Set<string>()
  const lists = await Promise.all(
    Object.entries(refs).map(async ([owner, names]) => {
      const bot = bots.find((b) => b.id === owner)
      if (!bot || owner === selfId) return []
      const out = await readOutbox(() => api.fetchOutbox(owner))
      if (out.reason === LOAD_FAILED || out.reason === 'outbox_remote_unreachable') {
        unavailable.add(owner)
        return []
      }
      const want = new Set(names)
      return out.files.filter((f) => want.has(f.name)).map((f) => ({ ...f, owner, ownerName: bot.name }))
    }),
  )
  return { files: lists.flat(), unavailable }
}
