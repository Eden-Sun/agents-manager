import { useEffect, useRef, useState } from 'react'
import { createPortal } from 'react-dom'
import { ApiError } from '../api/types'
import { abortBot, recheckBotStatus, restartBot } from '../api'
import { recheckLocale, recheckStatusCopy } from '../i18n/recheckStatus'
import { isApiKind } from './kindMeta'
import { getLangPref, useLang } from '../lib/i18n'
import { interpolate } from '../lib/i18n/translate'
import { composerState, inFlightTurn, useStore } from '../store/store'
import { ConfirmDialog } from './ConfirmDialog'
import './botRecheckStatus.css'

const QUEUE_WAIT_MS = 5 * 60 * 1000
const UNCONFIRMED = new Set(['status_unconfirmed', 'hook_activity'])

function useRecheckBot(botId: string, canRestart: boolean) {
  const lang = useLang()
  const locale = typeof navigator === 'undefined' || getLangPref() !== 'system' ? ''
    : new URLSearchParams(location.search).get('lang') ?? navigator.language
  const copy = recheckStatusCopy[recheckLocale(locale, lang)]
  const [checking, setChecking] = useState(false)
  const [restartRunId, setRestartRunId] = useState<string | null>(null)
  const pending = useRef(false)

  const run = async () => {
    if (pending.current) return
    pending.current = true
    setChecking(true)
    const { notify, refreshState } = useStore.getState()
    try {
      const result = await recheckBotStatus(botId)
      void refreshState()
      switch (result.outcome) {
        case 'idle':
          notify('info', result.queuedScheduled ? copy.scheduled : result.changed ? copy.recovered : copy.idle)
          break
        case 'turn_open': {
          const { runId, turnId } = result
          notify('warn', copy.turnOpen, runId && turnId ? { label: copy.unlock, run: () => void unlock(runId, turnId) } : undefined)
          break
        }
        case 'background':
          notify('info', result.backgroundSecs === null
            ? interpolate(copy.background, { n: result.backgroundJobs })
            : interpolate(copy.backgroundTime, { n: result.backgroundJobs, minutes: Math.floor(result.backgroundSecs / 60) }))
          break
        case 'working':
          notify('info', UNCONFIRMED.has(result.reason) ? copy.unconfirmed : copy.working)
          break
        case 'blocked':
        case 'draft':
          notify('info', copy[result.outcome])
          break
        case 'pane_gone':
        case 'unreadable': {
          const target = result.suggestRestart && canRestart ? result.runId : null
          const text = result.outcome === 'pane_gone'
            ? target ? copy.paneGoneRestart : copy.paneGone
            : target ? copy.unreadable : result.suggestRestart ? copy.warning : copy.unconfirmed
          notify('warn', text, target ? { label: copy.restart, run: () => setRestartRunId(target) } : undefined)
          break
        }
        default:
          notify('warn', copy.failed)
      }
    } catch (error) {
      const busy = error instanceof ApiError && error.body.reason === 'recheck_busy'
      notify(busy ? 'info' : 'error', busy ? copy.checking : copy.failed)
    } finally {
      pending.current = false
      setChecking(false)
    }
  }

  const unlock = async (runId: string, turnId: string) => {
    const { notify, refreshState } = useStore.getState()
    try {
      const result = await abortBot(botId, { runId, turnId })
      notify(result.keys_sent ? 'info' : 'error', result.keys_sent ? copy.unlocked : copy.unlockedNoKeys)
    } catch (e) {
      const changed = e instanceof ApiError && e.body.reason === 'abort_target_changed'
      notify(changed ? 'info' : 'error', changed ? copy.turnChanged : copy.unlockFailed)
    } finally {
      void refreshState()
    }
  }

  const recover = async (runId: string) => {
    const { notify, refreshState } = useStore.getState()
    try {
      await restartBot(botId, true, runId)
    } catch (e) {
      const reason = e instanceof ApiError ? e.body.reason : undefined
      notify('error', reason === 'cannot_resume' ? copy.cannotResume
        : reason === 'restart_run_changed' ? copy.runChanged : copy.restartFailed)
    } finally {
      void refreshState()
    }
  }

  const dialog = (
    <ConfirmDialog
      open={restartRunId !== null}
      title={copy.restart}
      body={copy.restartBody}
      confirmLabel={copy.restart}
      cancelLabel={copy.cancel}
      onCancel={() => setRestartRunId(null)}
      onConfirm={() => {
        if (restartRunId) void recover(restartRunId)
        setRestartRunId(null)
      }}
    />
  )

  return { copy, checking, run, dialog }
}

export function BotRecheckAction({ botId }: { botId: string }) {
  const bot = useStore((s) => s.bots.find((b) => b.id === botId))
  const runState = useStore((s) => s.runs[botId]?.state)
  const herdrSession = useStore((s) => s.runs[botId]?.herdr_session)
  const canRestart = bot?.managed_by !== 'child' && herdrSession !== 'default'
  const { copy, checking, run, dialog } = useRecheckBot(botId, canRestart)

  if (runState !== 'running' || (bot && isApiKind(bot.kind))) return null

  return (
    <>
      <button
        type="button"
        className="live-recheck"
        disabled={checking}
        onClick={() => void run()}
      >
        {checking ? copy.checking : copy.recheck}
      </button>
      {dialog}
    </>
  )
}

export function BotRecheckStatus({ botId, canRestart, statusArea }: {
  botId: string
  botName?: string
  canRestart: boolean
  statusArea: HTMLElement | null
}) {
  const { copy, checking, run, dialog } = useRecheckBot(botId, canRestart)
  const unreadable = useStore((s) => s.runs[botId]?.composer_unreadable === true)
  const liveActive = useStore((s) => s.runs[botId]?.agent_status === 'working' || composerState(s, botId).inFlightTurnId !== null)
  const idleInFlight = useStore((s) => {
    const run = s.runs[botId]
    return run?.agent_status === 'idle' && (run.background_jobs ?? 0) === 0 && Boolean(inFlightTurn(s, botId))
  })
  const deadline = useStore((s) => {
    const oldest = Object.values(s.turns[botId] ?? {}).reduce((min, turn) =>
      turn.status === 'queued' ? Math.min(min, Date.parse(turn.created_at) || Infinity) : min, Infinity)
    return Number.isFinite(oldest) ? oldest + QUEUE_WAIT_MS : null
  })
  const [expiredDeadline, setExpiredDeadline] = useState<number | null>(null)

  useEffect(() => {
    if (deadline === null) return
    const timer = window.setTimeout(() => setExpiredDeadline(deadline), Math.max(0, deadline - Date.now()))
    return () => window.clearTimeout(timer)
  }, [deadline])

  const showStatus = unreadable || (!liveActive && (idleInFlight || (deadline !== null && deadline === expiredDeadline)))
  return (
    <>
      {statusArea && (showStatus || checking) ? createPortal(
        <div className="bot-recheck-status" role="status">
          {unreadable ? <span>{copy.warning}</span> : null}
          <button type="button" className="btn bot-recheck-button" disabled={checking} onClick={() => void run()}>
            {checking ? copy.checking : copy.recheck}
          </button>
        </div>,
        statusArea,
      ) : null}
      {dialog}
    </>
  )
}
