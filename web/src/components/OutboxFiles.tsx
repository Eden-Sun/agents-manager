import { useT } from '../lib/i18n'
import { useEffect, useRef, useState } from 'react'
import { createPortal } from 'react-dom'
import type { OutboxExpiredFile } from '../api'
import { isHtmlFile } from '../lib/htmlPreview'
import { deleteInLabel, emptyReason, expiredAgoLabel, fileSize, isBrowserPreviewable, isPlayableAudio, isPreviewableImage, isPreviewableVideo, LOAD_FAILED, outboxExtTone, outboxFileVersion, outboxLandedLabel, remainingLabel, remainingLabelShort, remainingNow, type OutboxRow, splitOutboxExt, splitOutboxName } from '../lib/outboxList'
import { openOutboxAudioWindow, openOutboxVideoWindow } from '../lib/outboxShare'
import { useUserTimeZone } from '../lib/userTime'
import { useStore } from '../store/store'
import { OutboxDeleteAction } from './OutboxDeleteAction'
import { OutboxImagePreview } from './OutboxImagePreview'
import { NewWindowIcon, VideoViewer } from './VideoViewer'
import { useOutboxExpired, useOutboxFiles } from './useOutboxFiles'
import './outboxFiles.css'

const isHoverPointer = (pointerType: string) => pointerType === 'mouse' || pointerType === 'pen'

export function OutboxFiles({
  onCount,
  onExpiredCount,
  headSlot,
}: { onCount?: (n: number) => void; onExpiredCount?: (n: number) => void; headSlot?: HTMLElement | null } = {}) {
  const t = useT()
  useUserTimeZone()
  const { botId, botName, files, reason, dir, kept, fetchedAt, now, loadedFor, busy, refresh, download, openPreview, remove } = useOutboxFiles()
  const expired = useOutboxExpired({ after: fetchedAt })
  const notify = useStore((s) => s.notify)
  const settled = !botId || loadedFor === botId
  useEffect(() => {
    if (settled) onCount?.(files.length)
  }, [settled, files.length, onCount])
  const expiredSettled = !botId || expired.loadedFor === botId
  useEffect(() => {
    if (expiredSettled) onExpiredCount?.(expired.files.length)
  }, [expiredSettled, expired.files.length, onExpiredCount])
  const [view, setView] = useState<'live' | 'expired'>('live')
  const [viewBot, setViewBot] = useState(botId)
  if (viewBot !== botId) {
    setViewBot(botId)
    setView('live')
  }
  useEffect(() => {
    if (view === 'expired' && botId && expired.loadedFor === botId && expired.files.length === 0) setView('live')
  }, [view, botId, expired.loadedFor, expired.files.length])
  const restoreOne = async (f: OutboxExpiredFile) => {
    try {
      const restored = await expired.restore(f.name)
      notify('info', t('已叫回：{name}', { name: restored }))
      refresh()
    } catch (e) {
      notify('error', t('叫回「{name}」失敗：{reason}', { name: f.name, reason: e instanceof Error ? e.message : String(e) }))
    }
  }
  const [peek, setPeek] = useState<{ row: OutboxRow; anchor: DOMRect } | null>(null)
  const [video, setVideo] = useState<{ row: OutboxRow; bot: string } | null>(null)
  const peekTimer = useRef<ReturnType<typeof setTimeout> | null>(null)
  const peekKey = useRef<string | null>(null)
  const keyFor = (f: OutboxRow) => `${f.owner ?? ''}/${f.name}/${outboxFileVersion(f)}`
  const showPeek = (f: OutboxRow, el: HTMLElement) => {
    if (!isPreviewableImage(f.name)) return
    peekKey.current = keyFor(f)
    if (peekTimer.current) clearTimeout(peekTimer.current)
    peekTimer.current = setTimeout(() => setPeek({ row: f, anchor: el.getBoundingClientRect() }), 150)
  }
  const hidePeek = () => {
    if (peekTimer.current) clearTimeout(peekTimer.current)
    peekTimer.current = null
    peekKey.current = null
    setPeek(null)
  }

  const [peekBot, setPeekBot] = useState(botId)
  if (peekBot !== botId) {
    setPeekBot(botId)
    setPeek(null)
  }
  useEffect(
    () => () => {
      if (peekTimer.current) clearTimeout(peekTimer.current)
      peekTimer.current = null
      peekKey.current = null
    },
    [botId],
  )

  const loading = Boolean(botId) && loadedFor !== botId
  const quietEmpty = files.length === 0 && !loading && Boolean(botId) && reason === null
  const headTip = quietEmpty ? (dir ? `${emptyReason(null, true, kept)}\n${dir}` : emptyReason(null, true, kept)) : dir || undefined
  const showExpiredPill = !kept && Boolean(botId) && expired.loadedFor === botId && expired.files.length > 0
  const headLabel =
    view === 'expired' ? null : (
      <span className="outbox-title" title={headTip}>
        {t('bot 給你的檔案')}
      </span>
    )
  const headCount = view === 'live' && files.length > 0 ? <span className="outbox-count">{files.length}</span> : null
  const headEmpty = quietEmpty && view === 'live' ? (
    <span className="outbox-empty-inline" title={headTip}>
      {t('無檔案')}
    </span>
  ) : null
  const headRefresh = (
    <button
      type="button"
      className="icon-btn outbox-refresh"
      disabled={!botId || loadedFor !== botId}
      aria-label={t("重新讀取 bot 給你的檔案")}
      title={t("重新讀取（bot 剛放進去的檔案按這裡才會出現）")}
      onClick={refresh}
    >
      ↻
    </button>
  )
  const headPill = showExpiredPill ? (
    <button
      type="button"
      className={`outbox-expired-pill${view === 'expired' ? ' on' : ''}`}
      aria-pressed={view === 'expired'}
      aria-label={headSlot ? `${t('已過期 {n}', { n: expired.files.length })} · ${t('看已過期檔案')}` : t('看已過期檔案')}
      title={headSlot ? `${t('已過期 {n}', { n: expired.files.length })} · ${t('看已過期檔案')}` : t('看已過期檔案')}
      onClick={() => setView(view === 'expired' ? 'live' : 'expired')}
    >
      {headSlot ? expired.files.length : t('已過期 {n}', { n: expired.files.length })}
    </button>
  ) : null
  return (
    <section className={`outbox-files${quietEmpty ? ' compact' : ''}`} aria-label={t("這顆 bot 交給你的檔案")}>
      {headSlot && headPill ? createPortal(headPill, headSlot) : null}
      <div className="outbox-head">
        {headLabel}
        {headCount}
        {headEmpty}
        <span className="spacer" />
        {headRefresh}
        {headSlot ? null : headPill}
      </div>
      {view === 'expired' ? (
        <>
          <div className="outbox-expired-hint">{t('已過期檔案保留 {days} 天，點一下叫回（重計 1 小時）', { days: expired.keepDays })}</div>
          {expired.files.length === 0 ? (
            <p className="outbox-empty">{expired.reason === LOAD_FAILED ? t('讀不到過期檔案，請按重新讀取') : t('沒有過期檔案')}</p>
          ) : (
            <ul className="outbox-list" role="list">
              {expired.files.map((f) => {
                const { dir: folder, base } = splitOutboxName(f.name)
                const { stem, ext } = splitOutboxExt(base)
                const restoring = expired.busyName === f.name
                return (
                  <li key={f.name} className="outbox-item outbox-expired-item">
                    <button
                      type="button"
                      className="outbox-file"
                      disabled={restoring}
                      title={t('叫回 {name}', { name: f.name })}
                      aria-label={t('叫回 {name}', { name: f.name })}
                      onClick={() => void restoreOne(f)}
                    >
                      <span className="outbox-name">
                        {folder ? <span className="outbox-dir">{folder}</span> : null}
                        {stem}
                      </span>
                      <span className="outbox-meta">
                        {ext ? <span className={`outbox-ext outbox-ext-${outboxExtTone(ext)}`}>{ext.toUpperCase()}</span> : null}
                        <span className="outbox-meta-text">{fileSize(f.size)}</span>
                        <span className="outbox-meta-time">{expiredAgoLabel(f.expiredAt, expired.now)}</span>
                        <span className="outbox-meta-ttl">{deleteInLabel(f.deleteAt, expired.now)}</span>
                      </span>
                      <span className="outbox-restore-btn">{restoring ? t('叫回中…') : t('叫回')}</span>
                    </button>
                  </li>
                )
              })}
            </ul>
          )}
        </>
      ) : quietEmpty ? null : files.length === 0 ? (
        <p className={`outbox-empty${reason === LOAD_FAILED ? ' failed' : ''}`} role={reason === LOAD_FAILED ? 'alert' : undefined}>
          {loading ? t('讀取中…') : emptyReason(reason, Boolean(botId), kept)}
        </p>
      ) : (
        <ul className="outbox-list" role="list">
          {files.map((f) => {
            const left = remainingNow(f, fetchedAt, now)
            const at = outboxLandedLabel(f, now)
            const { dir: folder, base } = splitOutboxName(f.name)
            const { stem, ext } = splitOutboxExt(base)
            const itemBusy = busy?.key === f.key ? busy.mode : null
            const isBusy = itemBusy !== null
            const isVideo = isPreviewableVideo(f.name)
            const isAudio = isPlayableAudio(f.name)
            const canPreview = isBrowserPreviewable(f.name) || isHtmlFile(f.name) || isVideo || isAudio
            return (
              <li key={f.key} className="outbox-item">
                <button
                  type="button"
                  className="outbox-file"
                  disabled={isBusy}
                  title={t("下載 {name}", { name: f.name })}
                  onClick={() => void download(f)}
                  onPointerEnter={(e) => {
                    if (isHoverPointer(e.pointerType)) showPeek(f, e.currentTarget)
                  }}
                  onPointerMove={(e) => {
                    if (isHoverPointer(e.pointerType) && peekKey.current !== keyFor(f)) showPeek(f, e.currentTarget)
                  }}
                  onPointerLeave={(e) => {
                    if (isHoverPointer(e.pointerType)) hidePeek()
                  }}
                  onPointerCancel={hidePeek}
                  onFocus={(e) => showPeek(f, e.currentTarget)}
                  onBlur={hidePeek}
                >
                  <span className="outbox-name">
                    {folder ? <span className="outbox-dir">{folder}</span> : null}
                    {stem}
                  </span>
                  <span className={`outbox-meta${left !== null && left <= 600 ? ' soon' : ''}`}>
                    {ext ? <span className={`outbox-ext outbox-ext-${outboxExtTone(ext)}`}>{ext.toUpperCase()}</span> : null}
                    <span className="outbox-meta-text">
                      {fileSize(f.size)}
                      {f.ownerName ? t(' · 來自 {name}', { name: f.ownerName }) : ''}
                      {itemBusy === 'preview' ? t(' · 開啟中…') : itemBusy === 'download' ? t(' · 下載中…') : ''}
                    </span>
                    {at ? <time className="outbox-meta-time">{at}</time> : null}
                    {left === null ? null : (
                      <span className="outbox-meta-ttl" title={remainingLabel(left)}>
                        {remainingLabelShort(left)}
                      </span>
                    )}
                  </span>
                </button>
                {canPreview ? (
                  <button
                    type="button"
                    className="icon-btn outbox-preview-btn"
                    disabled={isBusy}
                    aria-label={isVideo ? t('站內播放 {name}', { name: f.name }) : isAudio ? t('開新分頁播放 {name}', { name: f.name }) : t("開新分頁預覽 {name}", { name: f.name })}
                    title={isVideo ? t('站內播放（不下載）') : isAudio ? t('開新分頁播放（不下載）') : t("開新分頁預覽（不下載）")}
                    onClick={(e) => {
                      e.stopPropagation()
                      if (isAudio) {
                        if (botId) openOutboxAudioWindow(botId, f, (text) => notify('error', text))
                      } else if (!isVideo) {
                        void openPreview(f)
                      } else if (botId) {
                        setVideo({ row: f, bot: botId })
                      }
                    }}
                  >
                    ↗
                  </button>
                ) : null}
                {isVideo && botId ? (
                  <button
                    type="button"
                    className="icon-btn outbox-preview-btn outbox-window-btn"
                    disabled={isBusy}
                    aria-label={t('開新視窗播放 {name}', { name: f.name })}
                    title={t('開新視窗播放（不下載）')}
                    onClick={(e) => {
                      e.stopPropagation()
                      openOutboxVideoWindow(botId, f, (text) => notify('error', text))
                    }}
                  >
                    <NewWindowIcon size={13} />
                  </button>
                ) : null}
                <OutboxDeleteAction file={f} botName={botName} disabled={isBusy} remove={remove} onOpen={hidePeek} />
              </li>
            )
          })}
        </ul>
      )}
      {peek && botId ? <OutboxImagePreview botId={botId} row={peek.row} anchor={peek.anchor} /> : null}
      {video && botId && video.bot === botId ? <VideoViewer botId={botId} row={video.row} onClose={() => setVideo(null)} /> : null}
    </section>
  )
}
