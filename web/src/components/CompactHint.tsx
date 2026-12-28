import { useEffect, useState } from 'react'
import * as api from '../api'
import { ApiError } from '../api/types'
import { compactHintOf, compactHintThreshold, compactLimitOf, readCompactHintDismissed, tokenAmountLabel, usedTokensOf, writeCompactHintDismissed } from '../lib/compactHint'
import { compactRefusal } from '../lib/compactRefusal'
import { useLang, useT } from '../lib/i18n'
import { useStore } from '../store/store'
import './compactHint.css'

const SENDING_MAX_MS = 30_000

export function CompactHint({ botId }: { botId: string }) {
  const t = useT()
  const lang = useLang()
  const bot = useStore((s) => s.bots.find((b) => b.id === botId) ?? null)
  const run = useStore((s) => s.runs[botId] ?? null)
  const notify = useStore((s) => s.notify)
  const [dismissed, setDismissed] = useState(() => readCompactHintDismissed(botId))
  const [sentAt, setSentAt] = useState<number | null>(null)
  const [busy, setBusy] = useState(false)
  const usedTokens = usedTokensOf(run?.prompt_cache, run?.status)
  const compacting = Boolean(run?.compacting_since)

  const threshold = compactHintThreshold(
    bot?.kind ?? null,
    compactLimitOf(bot?.kind ?? '', run?.prompt_cache?.context_size ?? null, run?.status?.context_limit_tokens ?? null).limitTokens,
  )

  useEffect(() => {
    if (dismissed && usedTokens !== null && usedTokens < threshold) {
      writeCompactHintDismissed(botId, false)
      setDismissed(false)
    }
  }, [botId, dismissed, threshold, usedTokens])

  useEffect(() => {
    if (compacting) setSentAt(null)
  }, [compacting])

  useEffect(() => {
    if (sentAt === null) return
    const id = setTimeout(() => setSentAt(null), SENDING_MAX_MS)
    return () => clearTimeout(id)
  }, [sentAt])

  const hint = compactHintOf({
    primary: bot?.primary ?? false,
    kind: bot?.kind ?? null,
    agentStatus: run?.agent_status ?? null,
    compacting,
    usedTokens,
    windowTokens: run?.prompt_cache?.context_size ?? null,
    derivedLimitTokens: run?.status?.context_limit_tokens ?? null,
    dismissed,
  })
  if (!hint) return null

  const go = async () => {
    setBusy(true)
    try {
      await api.compactBot(botId)
      setSentAt(Date.now())
    } catch (e) {
      const reason = e instanceof ApiError ? String(e.body.reason ?? e.message) : String(e)
      notify('error', t('沒有送出：{reason}', { reason: compactRefusal(reason) }))
    } finally {
      setBusy(false)
    }
  }
  const close = () => {
    writeCompactHintDismissed(botId, true)
    setDismissed(true)
  }
  const used = tokenAmountLabel(hint.usedTokens, lang)
  const limit = hint.limitTokens !== null ? tokenAmountLabel(hint.limitTokens, lang) : null
  const text =
    hint.limitKind === 'window' && limit !== null
      ? t('context 已 {used}（context 上限 {limit}），建議壓縮', { used, limit })
      : hint.limitKind === 'auto' && limit !== null
        ? t('context 已 {used}（自動壓縮在 {limit}），建議壓縮', { used, limit })
        : t('context 已 {used}，建議壓縮', { used })

  return (
    <div className="compact-hint" role="status">
      <span className="compact-hint-text">{text}</span>
      <button type="button" className="compact-hint-go" disabled={busy || sentAt !== null} onClick={() => void go()}>
        {sentAt !== null ? t('壓縮中…') : busy ? t('送出中…') : t('壓縮')}
      </button>
      <button type="button" className="compact-hint-close" aria-label={t('關閉')} onClick={close}>
        ✕
      </button>
    </div>
  )
}
