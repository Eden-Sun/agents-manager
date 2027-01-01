import { useState } from 'react'
import * as api from '../api'
import { ApiError } from '../api/types'
import { useStore } from '../store/store'
import { compactHintThreshold, compactLimitOf } from '../lib/compactHint'
import { compactRefusal } from '../lib/compactRefusal'
import { keepWarmCompactAskTokens } from '../lib/keepWarmCompactAsk'
import { ConfirmDialog } from './ConfirmDialog'
import { keepWarmReplied, keepWarmSkippable } from '../lib/keepWarm'
import { useCacheTick } from '../hooks/useCacheTick'
import { useT } from '../lib/i18n'
import './compactButton.css'
import { tokenCountLabel } from '../lib/contextSize'

export function KeepWarmSkipButton({ botId, touch = false }: { botId: string; touch?: boolean }) {
  const t = useT()
  const eligible = useStore((s) => {
    const bot = s.bots.find((b) => b.id === botId)
    return keepWarmSkippable(bot, s.projects.find((p) => p.id === bot?.project_id), s.runs[botId])
  })
  const run = useStore((s) => s.runs[botId])
  const skipping = run?.keep_warm_skip === true
  const now = useCacheTick(eligible && !skipping && Boolean(run?.keep_warm_replied_at))
  const warmed = keepWarmReplied(run, now)
  const notify = useStore((s) => s.notify)
  const bot = useStore((s) => s.bots.find((b) => b.id === botId))
  const [busy, setBusy] = useState(false)
  const [askOpen, setAskOpen] = useState(false)
  if (!eligible || !run) return null
  const setSkip = async (skip: boolean) => {
    const { keep_warm_skip } = await api.setKeepWarmSkip(botId, skip)
    useStore.setState((s) => {
      const run = s.runs[botId]
      return run ? { runs: { ...s.runs, [botId]: { ...run, keep_warm_skip } } } : {}
    })
  }
  const fail = (e: unknown) => {
    const reason = e instanceof ApiError ? String(e.body.error ?? e.message) : String(e)
    notify('error', reason === 'not_primary' ? t('只有主力、工作模式中執行中的顧問，或一般模式中開了自動保溫的執行中 Bot（claude、codex）能設定不用保溫') : t('沒有切換：{reason}', { reason }))
  }
  const go = async () => {
    setBusy(true)
    try {
      await setSkip(!skipping)
    } catch (e) {
      fail(e)
    } finally {
      setBusy(false)
    }
  }
  const askTokens = skipping ? null : keepWarmCompactAskTokens(run, Date.now())
  const press = () => {
    if (askTokens !== null) setAskOpen(true)
    else void go()
  }
  const skipOnly = async () => {
    setAskOpen(false)
    await go()
  }
  const skipAndCompact = async () => {
    setBusy(true)
    try {
      await setSkip(true)
    } catch (e) {
      fail(e)
      setBusy(false)
      setAskOpen(false)
      return
    }
    try {
      await api.compactBot(botId)
    } catch (e) {
      const reason = e instanceof ApiError ? String(e.body.reason ?? e.message) : String(e)
      notify('error', t('沒有送出：{reason}', { reason: compactRefusal(reason) }))
    } finally {
      setBusy(false)
      setAskOpen(false)
    }
  }
  const threshold = compactHintThreshold(
    bot?.kind ?? null,
    compactLimitOf(bot?.kind ?? '', run.prompt_cache?.context_size ?? null, run.status?.context_limit_tokens ?? null).limitTokens,
  )
  const belowThreshold = askTokens !== null && askTokens < threshold
  return (
    <>
    {bot?.keep_warm_rounds_left != null && bot.keep_warm_rounds_max != null ? (
      <span className="keep-warm-rounds-left">{t('保溫剩 {left}/{max} 次', { left: bot.keep_warm_rounds_left, max: bot.keep_warm_rounds_max })}</span>
    ) : null}
    <button
      type="button"
      className={`compact-btn keep-warm-skip-btn${touch ? ' touch' : ''}${skipping ? ' on' : ''}`}
      aria-pressed={skipping}
      disabled={busy}
      title={
        skipping
          ? t('已設定不用保溫：這一輪閒置不保溫、也不熱壓；有新活動就自動恢復。點一下取消')
          : warmed
            ? t('保溫回覆已到、快取仍熱；點一下停止這一輪閒置保溫，有新活動就自動恢復')
            : t('這一輪閒置不要保溫與熱壓；有新活動就自動恢復')
      }
      onClick={(e) => {
        e.stopPropagation()
        press()
      }}
    >
      {skipping ? t('不保溫中・取消') : warmed ? t('保溫中・停止保溫') : t('不用保溫')}
    </button>
    {askOpen && askTokens !== null ? (
      <ConfirmDialog
        open
        title={t('{name} 目前 context {used}，要順便壓縮嗎？', { name: bot?.name ?? '', used: tokenCountLabel(askTokens) })}
        body={
          <>
            <p>{t('現在快取還是熱的，先壓縮成本低；之後冷掉再重開會重寫整段對話。')}</p>
            {belowThreshold ? <p>{t('目前低於預先整理門檻，現在壓縮會需要一兩分鐘。')}</p> : null}
          </>
        }
        cancelLabel={t('取消')}
        onCancel={() => setAskOpen(false)}
        secondaryLabel={t('不壓縮')}
        secondaryDisabled={busy}
        onSecondary={() => void skipOnly()}
        confirmLabel={busy ? t('送出中…') : t('立即壓縮')}
        confirmDisabled={busy}
        onConfirm={() => void skipAndCompact()}
      />
    ) : null}
    </>
  )
}
