import { useEffect, useRef, useState } from 'react'
import { BLOCKER_WHY, dismissDeployWait, escalateDeployWait, type DeployWait } from '../api/deployWait'
import { setDeployWait, useDeployWait } from '../store/deployWait'
import { useStore } from '../store/store'
import './deployWait.css'
import { limitHitWhen } from '../lib/limitHitWhen'
import { useT } from '../lib/i18n'
import { useUserTimeZone } from '../lib/userTime'
import { ConfirmDialog } from './ConfirmDialog'

export function DeployWaitChip() {
  const t = useT()
  useUserTimeZone()
  const wait = useDeployWait((s) => s.wait)
  const notify = useStore((s) => s.notify)
  const selectBot = useStore((s) => s.selectBot)
  const [open, setOpen] = useState(false)
  const [confirmCall, setConfirmCall] = useState(false)
  const [busy, setBusy] = useState(false)
  const [now, setNow] = useState(() => Date.now())
  const wrap = useRef<HTMLSpanElement>(null)
  const chip = useRef<HTMLButtonElement>(null)
  const pop = useRef<HTMLDivElement>(null)

  useEffect(() => {
    const t = setInterval(() => setNow(Date.now()), 30_000)
    return () => clearInterval(t)
  }, [])
  useEffect(() => {
    if (open) pop.current?.focus({ preventScroll: true })
  }, [open])
  useEffect(() => {
    if (!open) return
    const close = (e: MouseEvent) => {
      const at = e.target as Element
      if (!wrap.current?.contains(at) && !at.closest('.confirm-backdrop')) setOpen(false)
    }
    const esc = (e: KeyboardEvent) => {
      if (e.key !== 'Escape') return
      if (pop.current?.contains(document.activeElement)) chip.current?.focus()
      setOpen(false)
    }
    document.addEventListener('mousedown', close)
    document.addEventListener('keydown', esc)
    return () => {
      document.removeEventListener('mousedown', close)
      document.removeEventListener('keydown', esc)
    }
  }, [open])

  if (!wait || wait.phase !== 'waiting' || wait.dismissed) return null
  const callBlocker = wait.blockers.find((b) => b.why === 'call') ?? null
  if (confirmCall && !callBlocker) setConfirmCall(false)
  const since = Date.parse(wait.since)
  const mins = Math.max(0, Math.floor((Number.isFinite(since) ? now - since : wait.waited_secs * 1000) / 60_000))
  const run = async (what: () => Promise<DeployWait | null>, done: string) => {
    setBusy(true)
    try {
      const w = await what()
      if (w) setDeployWait(w)
      notify('info', done)
      setOpen(false)
    } catch (e) {
      notify('error', t('沒能送出：{reason}', { reason: e instanceof Error ? e.message : String(e) }))
    } finally {
      setBusy(false)
    }
  }

  return (
    <span className="deploy-wait" ref={wrap}>
      <button
        ref={chip}
        type="button"
        className="deploy-wait-chip"
        aria-haspopup="dialog"
        aria-expanded={open}
        aria-label={t('部署 {commit} 等換版窗口 {mins} 分鐘，點開調度', { commit: wait.commit.slice(0, 8), mins })}
        title={wait.summary}
        onClick={() => setOpen((o) => !o)}
      >
        {t('⏳ 部署等 {mins} 分', { mins })}
      </button>
      {open ? (
        <div ref={pop} tabIndex={-1} className="deploy-wait-pop" role="dialog" aria-label={t('部署等換版窗口')}>
          <p>
            {t.x('要上 {commit}，已等 {mins} 分鐘。', {
              commit: <code>{wait.commit.slice(0, 8)}</code>,
              mins: <strong>{mins}</strong>,
            })}
          </p>
          {wait.blockers.length ? (
            <p>
              {t('被擋住：')}
              {wait.blockers.map((b, i) => (
                <span key={`${b.why}-${b.bot_id ?? b.name}`}>
                  {i ? t('、') : ''}
                  {b.bot_id ? (
                    <button
                      type="button"
                      className="deploy-wait-bot"
                      onClick={() => {
                        selectBot(b.bot_id)
                        setOpen(false)
                      }}
                    >
                      {b.name}
                    </button>
                  ) : (
                    <span>{b.name}</span>
                  )}
                  {t('（{why}）', { why: t.tr(BLOCKER_WHY[b.why] ?? b.why) })}
                </span>
              ))}
            </p>
          ) : null}
          <p className="deploy-wait-note">
            {wait.user_escalated && wait.interrupt_call
              ? t('已確認仍要換版：working 與通話中不再擋，正在送訊息、別人握著窗口、讀不到狀態照樣擋。')
              : wait.user_escalated
                ? t('已按「現在換版」：working 不再擋，通話中、正在送訊息、別人握著窗口、讀不到狀態照樣擋。')
                : wait.escalates_at
                  ? t('沒動作的話約 {when} 自動放寬（working 不再擋）。', { when: limitHitWhen(wait.escalates_at, now) ?? '' })
                  : t('已自動放寬，只剩通話中、正在送訊息、別人握著窗口或讀不到狀態在擋。')}
          </p>
          <div className="deploy-wait-actions">
            <button type="button" className="btn" disabled={busy} onClick={() => void run(() => dismissDeployWait(wait.id), t('先等：部署照樣在等，等擋住解除就會換版'))}>
              {t('先等')}
            </button>
            <button
              type="button"
              className="btn primary"
              disabled={busy || (wait.user_escalated && (!callBlocker || wait.interrupt_call))}
              onClick={() => {
                if (callBlocker && !wait.interrupt_call) {
                  setConfirmCall(true)
                  return
                }
                void run(() => escalateDeployWait(wait.id), t('已放寬這次部署：working 不再擋，下一次試窗口就換版'))
              }}
            >
              {t('現在換版')}
            </button>
          </div>
        </div>
      ) : null}
      <ConfirmDialog
        open={confirmCall}
        danger
        title={t('確認現在換版')}
        body={<p>{t('「{bot}」正在通話，現在換版會中斷通話。', { bot: callBlocker?.name ?? '' })}</p>}
        confirmLabel={t('仍要換版')}
        cancelLabel={t('等掛斷再換')}
        onDismiss={() => setConfirmCall(false)}
        onCancel={() => {
          setConfirmCall(false)
          if (!wait.user_escalated) void run(() => escalateDeployWait(wait.id), t('等掛斷再換：通話結束後下一次試窗口就換版'))
        }}
        onConfirm={() => {
          setConfirmCall(false)
          void run(() => escalateDeployWait(wait.id, true), t('已確認仍要換版：下一次試窗口就換版'))
        }}
      />
    </span>
  )
}
