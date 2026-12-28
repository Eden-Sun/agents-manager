import { useEffect, useRef, useState } from 'react'
import { BLOCKER_WHY, dismissDeployWait, escalateDeployWait, type DeployWait } from '../api/deployWait'
import { heldByPhone, setDeployWait, useDeployWait } from '../store/deployWait'
import { useStore } from '../store/store'
import './deployWait.css'
import { limitHitWhen } from '../lib/limitHitWhen'
import { useT } from '../lib/i18n'
import { usePhonePage } from '../hooks/useMediaQuery'
import { useUserTimeZone } from '../lib/userTime'
import { deployVisible } from '../lib/deployNow'
import { ConfirmDialog } from './ConfirmDialog'

export function DeployWaitChip() {
  const t = useT()
  useUserTimeZone()
  const wait = useDeployWait((s) => s.wait)
  const deployStatus = useDeployWait((s) => s.deployStatus)
  const phonePage = usePhonePage()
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

  if (!wait || wait.phase !== 'waiting' || wait.dismissed || (!wait.notified && !phonePage)) return null
  const ready = phonePage && heldByPhone(wait)
  if (ready && deployVisible(deployStatus)) return null
  const callBlocker = wait.blockers.find((b) => b.why === 'call') ?? null
  if (confirmCall && !callBlocker) setConfirmCall(false)
  const since = Date.parse(wait.since)
  const mins = Math.max(0, Math.floor((Number.isFinite(since) ? now - since : wait.waited_secs * 1000) / 60_000))
  const label = ready
    ? t('有新版本 {commit} 可更新，點開處理', { commit: wait.commit.slice(0, 8) })
    : t('更新 {commit} 已等 {mins} 分鐘，點開處理', { commit: wait.commit.slice(0, 8), mins })
  const relaxesAt = limitHitWhen(wait.escalates_at, now)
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
        className={`deploy-wait-chip${ready ? ' ready' : ''}`}
        aria-haspopup="dialog"
        aria-expanded={open}
        aria-label={label}
        title={label}
        data-short={ready ? t('↑ 有新版本') : t('⏳ {mins} 分', { mins })}
        onClick={() => setOpen((o) => !o)}
      >
        <span className="deploy-wait-text">{ready ? t('↑ 有新版本') : t('⏳ 部署等 {mins} 分', { mins })}</span>
      </button>
      {open ? (
        <div ref={pop} tabIndex={-1} className="deploy-wait-pop" role="dialog" aria-label={t('等著更新')}>
          <p>
            {ready
              ? t.x('新版本 {commit} 準備好了。', { commit: <code>{wait.commit.slice(0, 8)}</code> })
              : t.x('更新 {commit} 已等 {mins} 分鐘。', {
                  commit: <code>{wait.commit.slice(0, 8)}</code>,
                  mins: <strong>{mins}</strong>,
                })}
          </p>
          {wait.blockers.length && !ready ? (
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
                    <span>{b.why === 'phone' ? t('手機') : b.name}</span>
                  )}
                  {t('（{why}）', { why: t.tr(BLOCKER_WHY[b.why] ?? b.why) })}
                </span>
              ))}
            </p>
          ) : null}
          <p className="deploy-wait-note">
            {ready
              ? t('你正在用手機，所以先不更新。3 分鐘沒碰手機就會自動更新，也可以現在換。')
              : wait.user_escalated && wait.interrupt_call
              ? t('工作中的 bot 和這通電話都不再擋住更新。')
              : !wait.user_escalated && relaxesAt
                ? t('約 {when} 起，工作中的 bot 就不再擋住更新。', { when: relaxesAt })
                : t('工作中的 bot 不再擋住更新。')}
          </p>
          <div className="deploy-wait-actions">
            <button type="button" className="btn" disabled={busy} onClick={() => void run(() => dismissDeployWait(wait.id), t('好，等到可以更新時會自動更新'))}>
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
                void run(() => escalateDeployWait(wait.id), t('好，會盡快更新'))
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
          if (!wait.user_escalated) void run(() => escalateDeployWait(wait.id), t('通話結束後就更新'))
        }}
        onConfirm={() => {
          setConfirmCall(false)
          void run(() => escalateDeployWait(wait.id, true), t('會中斷通話並盡快更新'))
        }}
      />
    </span>
  )
}
