import { useCallback, useEffect, useRef, useState } from 'react'
import { usePollWhileVisible } from '../hooks/usePollWhileVisible'
import { AUTO_REASK_DELAY_MS, useWhatsNew, type WhatsNewFetcher } from '../hooks/useWhatsNew'
import { fetchDeployStatus, startDeployNow, type DeploySnapshot } from '../api/deploy'
import { fetchDeployWhatsNew } from '../api/whatsNew'
import { useStore } from '../store/store'
import {
  autoDecisionWhy,
  candidateLabel,
  candidateStateOf,
  deployNowNotice,
  deployVisible,
  fallbackCommitsList,
  lastAttemptWarning,
  runningText,
  type DeployStatus,
} from '../lib/deployNow'
import { fmtDateTime } from '../lib/userTime'
import { useLang, useT } from '../lib/i18n'
import { ConfirmDialog } from './ConfirmDialog'
import { WhatsNewList } from './WhatsNewList'
import { heldByPhone, setDeployStatus, setDeployWait, useDeployWait } from '../store/deployWait'
import { dismissDeployWait, escalateDeployWait } from '../api/deployWait'
import './deployNow.css'

const POLL_MS = 60_000
const OFFLINE_RETRY_MS = 5_000

export interface DeployNowBadgeProps {
  fetchStatus?: () => Promise<DeploySnapshot>
  fetchWhatsNew?: WhatsNewFetcher
  autoRetryDelayMs?: number
  offlineRetryMs?: number
}

export function DeployNowBadge({
  fetchStatus = fetchDeployStatus,
  fetchWhatsNew = fetchDeployWhatsNew,
  autoRetryDelayMs = AUTO_REASK_DELAY_MS,
  offlineRetryMs = OFFLINE_RETRY_MS,
}: DeployNowBadgeProps = {}) {
  const t = useT()
  const lang = useLang()
  const [status, setStatus] = useState<DeployStatus | null>(null)
  const [offline, setOffline] = useState(false)
  const [open, setOpen] = useState(false)
  const [busy, setBusy] = useState(false)
  const [confirmCall, setConfirmCall] = useState(false)
  const notify = useStore((s) => s.notify)
  const wait = useDeployWait((s) => s.wait)
  const waiting = heldByPhone(wait) ? 'phone' : wait !== null && wait.phase === 'waiting' && !wait.dismissed

  const readSeq = useRef({ sent: 0, applied: 0 })
  const refresh = useCallback(async () => {
    const seq = ++readSeq.current.sent
    const snap = await fetchStatus()
    if (seq < readSeq.current.applied) return
    readSeq.current.applied = seq
    setOffline(snap.offline)
    if (!snap.offline) {
      setStatus(snap.status)
      setDeployStatus(snap.status)
    }
  }, [fetchStatus])

  const tick = useCallback(() => void refresh().catch(() => {}), [refresh])
  useEffect(() => {
    tick()
  }, [tick])
  usePollWhileVisible(tick, open && offline ? offlineRetryMs : POLL_MS)

  if ((open || confirmCall) && (!deployVisible(status) || status?.running)) {
    setOpen(false)
    setConfirmCall(false)
  }
  const dialogOpen = Boolean(open && status && !status.running)
  const prefetchWhatsNew = Boolean(status && !status.running && deployVisible(status) && status.live_sha && status.target_sha)
  const wn = useWhatsNew({
    enabled: prefetchWhatsNew,
    paused: offline,
    from: status?.live_sha ?? null,
    to: status?.target_sha ?? null,
    lang,
    fetchWhatsNew,
    autoRetryDelayMs,
  })

  if (!deployVisible(status) || !status) return null
  const running = status.running
  const label = running ? t('部署中') : `${status.behind}`
  const fmtWhen = (ms: number) => fmtDateTime(ms, { month: 'numeric', day: 'numeric', hour: '2-digit', minute: '2-digit', hour12: false })
  const why = autoDecisionWhy(status, waiting, fmtWhen)
  const title = offline
    ? t('連不上 daemon（可能正在重啟），這是斷線前的狀態。')
    : running
      ? t('{text}。', { text: runningText(running) })
      : t('線上 {live} 落後 origin/main {behind} 個 commit（{code} 個動到程式碼）：點一下立即部署。', {
          live: status.live_sha,
          behind: status.behind,
          code: status.code_commits,
        }) + (why ? ` ${why.text}` : '')

  const lastWarn = lastAttemptWarning(status, fmtWhen)
  const targetCi = candidateStateOf(status.auto_decision, status.target_sha)
  const fallback = !wn.loading && !wn.data ? fallbackCommitsList(status, 5) : null

  const held = heldByPhone(wait)
  const callBlocker = wait?.blockers.find((b) => b.why === 'call') ?? null
  if (confirmCall && !callBlocker) setConfirmCall(false)
  const escalateHeld = (interruptCall: boolean, done: string) => {
    if (!wait) return
    setOpen(false)
    setBusy(true)
    void (async () => {
      try {
        const w = await escalateDeployWait(wait.id, interruptCall || undefined)
        if (w) setDeployWait(w)
        notify('info', done)
      } catch (e) {
        notify('error', t('沒能送出：{reason}', { reason: e instanceof Error ? e.message : String(e) }))
      } finally {
        setBusy(false)
      }
    })()
  }
  const dismissHeld = () => {
    if (!wait) return
    setOpen(false)
    setBusy(true)
    void (async () => {
      try {
        const w = await dismissDeployWait(wait.id)
        if (w) setDeployWait(w)
        notify('info', t('好，等到可以更新時會自動更新'))
      } catch (e) {
        notify('error', t('沒能送出：{reason}', { reason: e instanceof Error ? e.message : String(e) }))
      } finally {
        setBusy(false)
      }
    })()
  }

  const confirm = () => {
    setOpen(false)
    setBusy(true)
    void (async () => {
      let n
      try {
        n = deployNowNotice(await startDeployNow(status.target_sha), null)
      } catch (e) {
        n = deployNowNotice(null, e)
      }
      notify(n.level, n.text)
      setBusy(false)
      await refresh().catch(() => {})
    })()
  }

  return (
    <>
      <button
        type="button"
        className={`deploy-badge${running ? ' running' : ''}${offline ? ' offline' : ''}`}
        aria-label={running ? t('部署中：{text}', { text: runningText(running) }) : t('立即部署：落後 {n} 個 commit', { n: status.behind })}
        title={title}
        disabled={busy}
        onClick={() => {
          if (running) {
            notify('info', t('{text}。換好後這裡會自動消失。', { text: runningText(running) }))
            return
          }
          if (offline) return
          void refresh().catch(() => {}).finally(() => setOpen(true))
        }}
      >
        <span className="deploy-k" aria-hidden="true">⇪</span>
        <span className="deploy-v">{busy ? t('送出中') : label}</span>
      </button>
      <ConfirmDialog
        open={dialogOpen}
        title={t('立即部署')}
        width={420}
        confirmLabel={t('立即部署')}
        confirmDisabled={offline || !status.kick_ready || !status.code_changed}
        onCancel={() => setOpen(false)}
        onConfirm={confirm}
        body={
          <div className="deploy-confirm">
            <div className="deploy-whats-new" aria-live="polite">
              {wn.loading ? (
                <div className="deploy-whats-new-loading" aria-busy="true">
                  {t('載入中…')}
                </div>
              ) : fallback && fallback.items.length === 0 ? (
                <p className="deploy-target-line">
                  {t('要上線 {sha}：{behind} 個 commit，{code} 個動到程式碼。', {
                    sha: status.target_short,
                    behind: status.behind,
                    code: status.code_commits,
                  })}
                </p>
              ) : fallback ? (
                <WhatsNewList
                  items={fallback.items}
                  more={fallback.more}
                  collapsedLimit={5}
                  expanded
                  onToggleExpand={() => {}}
                  showTranslate={false}
                  translateBusy={false}
                  translateDisabled
                  translateLabel=""
                  onTranslate={() => {}}
                  classPrefix="deploy-wn"
                />
              ) : (
                <WhatsNewList
                  items={wn.data?.items ?? []}
                  more={wn.data?.more ?? 0}
                  expanded={wn.expanded}
                  onToggleExpand={wn.toggleExpanded}
                  showTranslate={wn.showTranslate}
                  translateBusy={wn.translateBusy}
                  translateDisabled={wn.translateDisabled}
                  translateLabel={wn.translateLabel}
                  onTranslate={wn.onTranslate}
                  classPrefix="deploy-wn"
                />
              )}
            </div>
            {offline ? (
              <p className="deploy-working" role="status">
                {t('連不上 daemon（可能正在重啟），連上後才能部署。')}
              </p>
            ) : null}
            {targetCi && targetCi !== 'success' ? (
              <p className="deploy-ci-line">
                <span>ubuntu-ci</span> <span className={`deploy-ci deploy-ci-${targetCi}`}>{candidateLabel(targetCi)}</span>
              </p>
            ) : null}
            {lastWarn ? (
              <p className="deploy-last" role="alert">
                {lastWarn.text}
              </p>
            ) : null}
            {lastWarn?.sameTarget ? (
              <p className="deploy-working">{t('這次要上的就是同一顆 {sha}：同一個原因多半會再失敗。', { sha: status.target_short })}</p>
            ) : null}
            {!status.kick_ready ? (
              <p className="deploy-working">{t('裝好的 daemon-update-kick.sh 還不認得立即部署，要先照 scripts/ops/README.md install 新版。')}</p>
            ) : null}
            {held ? (
              <p className="deploy-held-row">
                <button type="button" className="btn" disabled={busy} onClick={dismissHeld}>
                  {t('先等')}
                </button>
                <button
                  type="button"
                  className="btn primary"
                  disabled={busy}
                  onClick={() => {
                    if (callBlocker && !wait?.interrupt_call) {
                      setConfirmCall(true)
                      return
                    }
                    escalateHeld(false, t('好，會盡快更新'))
                  }}
                >
                  {t('現在換版')}
                </button>
              </p>
            ) : null}
          </div>
        }
      />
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
          if (wait && !wait.user_escalated) escalateHeld(false, t('通話結束後就更新'))
        }}
        onConfirm={() => {
          setConfirmCall(false)
          escalateHeld(true, t('會中斷通話並盡快更新'))
        }}
      />
    </>
  )
}
