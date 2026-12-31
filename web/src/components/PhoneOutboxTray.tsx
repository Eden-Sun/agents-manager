import { useEffect, useId, useReducer, useRef, useState } from 'react'
import { usePhoneChat } from '../hooks/useMediaQuery'
import { useT } from '../lib/i18n'
import {
  deleteInLabel,
  expiredAgoLabel,
  fileSize,
  isPlayableAudio,
  isPreviewableImage,
  isPreviewableVideo,
  LOAD_FAILED,
  outboxExtTone,
  outboxFileVersion,
  outboxLandedLabel,
  remainingLabel,
  remainingNow,
  splitOutboxExt,
  splitOutboxName,
  type OutboxRow,
} from '../lib/outboxList'
import { blobForOutboxRow } from '../lib/outboxPreviewCache'
import { MAX_SHARE_BYTES, openOutboxAudioWindow, openOutboxTicket, openOutboxVideoWindow, outboxShareStatus, prefetchableOutboxShare, prepareOutboxShare, shareFailureText, shareOutboxFileNow } from '../lib/outboxShare'
import { useUserTimeZone } from '../lib/userTime'
import { useStore } from '../store/store'
import type { Picture } from './ImageViewer'
import { ImageViewerDeferred } from './deferred'
import { OutboxDeleteAction, OutboxDeleteConfirm, OutboxDeleteTrigger } from './OutboxDeleteAction'
import { useOutboxExpired, useOutboxFiles } from './useOutboxFiles'
import { NewWindowIcon, VideoViewer } from './VideoViewer'
import './phoneOutboxTray.css'

const OPEN_KEY = 'am.phoneOutboxTray.open'
const HOLD_PEEK_MS = 200
const SCRUB_THRESHOLD_PX = 10

function readOpen(): boolean {
  try {
    return localStorage.getItem(OPEN_KEY) === '1'
  } catch {
    return false
  }
}

function writeOpen(open: boolean) {
  try {
    localStorage.setItem(OPEN_KEY, open ? '1' : '0')
  } catch {
  }
}

export function PhoneOutboxTray({ short = false }: { short?: boolean }) {
  const phone = usePhoneChat()
  return phone ? <PhoneOutboxTrayInner short={short} /> : null
}

function PhoneOutboxTrayInner({ short }: { short: boolean }) {
  const t = useT()
  useUserTimeZone()
  const { botId, botName, files, kept, fetchedAt, now, loadedFor, busy, refresh, openPreview, remove } = useOutboxFiles()
  const expired = useOutboxExpired({ after: fetchedAt })
  const notify = useStore((s) => s.notify)
  const [view, setView] = useState<'live' | 'expired'>('live')
  const [viewBot, setViewBot] = useState(botId)
  if (viewBot !== botId) {
    setViewBot(botId)
    setView('live')
  }
  useEffect(() => {
    if (view === 'expired' && botId && expired.loadedFor === botId && expired.files.length === 0) setView('live')
  }, [view, botId, expired.loadedFor, expired.files.length])
  const restoreOne = async (name: string) => {
    try {
      const restored = await expired.restore(name)
      notify('info', t('已叫回：{name}', { name: restored }))
      refresh()
    } catch (e) {
      notify('error', t('叫回「{name}」失敗：{reason}', { name, reason: e instanceof Error ? e.message : String(e) }))
    }
  }
  const [open, setOpen] = useState(readOpen)
  const [peek, setPeek] = useState<OutboxRow | null>(null)
  const [confirmImageKey, setConfirmImageKey] = useState<string | null>(null)
  const confirmImageId = useId()
  const thumbDeleteRefs = useRef<Map<string, HTMLButtonElement>>(new Map())
  const [viewer, setViewer] = useState<{ pictures: Picture[]; index: number; bot: string } | null>(null)
  const [video, setVideo] = useState<{ row: OutboxRow; bot: string } | null>(null)
  const viewerLease = useRef<(() => void) | null>(null)
  const thumbsRef = useRef<HTMLUListElement>(null)
  const press = useRef<{
    file: OutboxRow
    x: number
    y: number
    peeking: boolean
    scrubbed: boolean
    timer: ReturnType<typeof setTimeout> | null
  } | null>(null)
  const [seen, setSeen] = useState<{ bot: string | null; count: number | null }>({ bot: botId, count: null })
  if (seen.bot !== botId) {
    setSeen({ bot: botId, count: null })
  } else if (loadedFor === botId) {
    if (seen.count === null || (open && seen.count !== files.length) || seen.count > files.length) setSeen({ bot: botId, count: files.length })
  }

  const clearPress = () => {
    if (press.current?.timer) clearTimeout(press.current.timer)
    press.current = null
  }
  const closeViewer = () => {
    setViewer(null)
    viewerLease.current?.()
    viewerLease.current = null
  }
  useEffect(
    () => () => {
      if (press.current?.timer) clearTimeout(press.current.timer)
      viewerLease.current?.()
      viewerLease.current = null
    },
    [],
  )

  if (!botId) return null
  if (files.length === 0 && !(expired.loadedFor === botId && expired.files.length > 0)) return null
  const showExpiredPill = !kept && expired.loadedFor === botId && expired.files.length > 0

  const fresh = open || seen.count === null ? 0 : files.length - seen.count
  const images = files.filter((f) => isPreviewableImage(f.name))
  const others = files.filter((f) => !isPreviewableImage(f.name))
  const confirmImage = open && confirmImageKey ? (images.find((f) => f.key === confirmImageKey) ?? null) : null
  const toggle = () => {
    const underKeyboard = short && document.documentElement.dataset.kbOpen === '1'
    if (underKeyboard && document.activeElement instanceof HTMLElement) document.activeElement.blur()
    const next = underKeyboard || !open
    setOpen(next)
    writeOpen(next)
    if (!next) setConfirmImageKey(null)
  }
  const showExpired = () => {
    if (open) {
      setView(view === 'expired' ? 'live' : 'expired')
      return
    }
    toggle()
    setView('expired')
  }

  const openViewerFor = (target: OutboxRow) => {
    const loaded: (Picture & { key?: string })[] = []
    for (const img of thumbsRef.current?.querySelectorAll<HTMLImageElement>('img.phone-outbox-thumb-img') ?? []) {
      if (img.src) loaded.push({ src: img.src, name: img.alt, key: img.closest<HTMLElement>('[data-outbox-key]')?.dataset.outboxKey })
    }
    const hit = loaded.findIndex((p) => p.key === target.key)
    if (hit >= 0) {
      viewerLease.current?.()
      viewerLease.current = null
      setViewer({ pictures: loaded, index: hit, bot: botId })
      return
    }
    const lease = blobForOutboxRow(botId, target)
    lease.url.then(
      (url) => {
        viewerLease.current?.()
        viewerLease.current = lease.release
        setViewer({ pictures: [{ src: url, name: target.name }], index: 0, bot: botId })
      },
      () => lease.release(),
    )
  }

  const endPeek = () => {
    clearPress()
    setPeek(null)
  }

  return (
    <section className={`phone-outbox${open ? ' open' : ''}`} aria-label={t('這顆 bot 交給你的檔案')}>
      <div className="phone-outbox-row">
        <button type="button" className="phone-outbox-bar" aria-expanded={open} onClick={toggle}>
          <span aria-hidden="true">📎</span>
          <span className="phone-outbox-title">{t('bot 給的檔案（{n}）', { n: files.length })}</span>
          {short && !open ? <span className="phone-outbox-n" aria-hidden="true">{files.length}</span> : null}
          {fresh > 0 ? (
            <span className="phone-outbox-new" title={t('收合後新進來的檔案')}>
              {t('+{n} 新', { n: fresh })}
            </span>
          ) : null}
          <span className="spacer" />
          {open && images.length > 0 ? <span className="phone-outbox-hint">{t('點放大 · 按住滑')}</span> : null}
          <span className="phone-outbox-caret" aria-hidden="true">
            {open ? '▾' : '▸'}
          </span>
        </button>
        {showExpiredPill ? (
          <button
            type="button"
            className={`outbox-expired-pill${view === 'expired' ? ' on' : ''}`}
            aria-pressed={view === 'expired'}
            aria-label={t('看已過期檔案')}
            onClick={showExpired}
          >
            {t('已過期 {n}', { n: expired.files.length })}
          </button>
        ) : null}
      </div>
      {open ? (
        <div className="phone-outbox-body">
          {view === 'expired' ? (
            <>
              <div className="outbox-expired-hint">{t('已過期檔案保留 {days} 天，點一下叫回（重計 1 小時）', { days: expired.keepDays })}</div>
              {expired.files.length === 0 ? (
                <p className="outbox-empty">{expired.reason === LOAD_FAILED ? t('讀不到過期檔案，請按重新讀取') : t('沒有過期檔案')}</p>
              ) : (
                <ul className="phone-outbox-list" role="list">
                  {expired.files.map((f) => {
                    const { dir: folder, base } = splitOutboxName(f.name)
                    const { stem, ext } = splitOutboxExt(base)
                    const restoring = expired.busyName === f.name
                    return (
                      <li key={f.name} className="phone-outbox-item outbox-expired-item">
                        <button
                          type="button"
                          className="outbox-file"
                          disabled={restoring}
                          title={t('叫回 {name}', { name: f.name })}
                          aria-label={t('叫回 {name}', { name: f.name })}
                          onClick={() => void restoreOne(f.name)}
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
          ) : null}
          {view === 'live' && images.length > 0 ? (
            <>
              <ul ref={thumbsRef} className={`phone-outbox-thumbs${peek ? ' peeking' : ''}`} role="list">
                {images.map((f) => {
                  const isConfirming = confirmImage?.key === f.key
                  return (
                    <li key={f.key} className="phone-outbox-image-item">
                      <button
                        type="button"
                        className={`phone-outbox-thumb${peek?.key === f.key ? ' peeking' : ''}${isConfirming ? ' confirming' : ''}`}
                        disabled={busy?.key === f.key}
                        data-outbox-key={f.key}
                        aria-label={t('按住預覽 {name}', { name: f.name })}
                        onPointerDown={(e) => {
                          clearPress()
                          const state: NonNullable<typeof press.current> = {
                            file: f,
                            x: e.clientX,
                            y: e.clientY,
                            peeking: false,
                            scrubbed: false,
                            timer: setTimeout(() => {
                              if (press.current === state) {
                                state.timer = null
                                state.peeking = true
                                setPeek(state.file)
                              }
                            }, HOLD_PEEK_MS),
                          }
                          press.current = state
                          try {
                            e.currentTarget.setPointerCapture?.(e.pointerId)
                          } catch {
                          }
                        }}
                        onPointerMove={(e) => {
                          const state = press.current
                          if (!state) return
                          const hit = document.elementFromPoint(e.clientX, e.clientY)?.closest<HTMLElement>('[data-outbox-key]')
                          const key = hit?.dataset.outboxKey
                          const moved = Math.abs(e.clientX - state.x) > SCRUB_THRESHOLD_PX || Math.abs(e.clientY - state.y) > SCRUB_THRESHOLD_PX
                          if (key && key !== state.file.key) {
                            const next = images.find((x) => x.key === key)
                            if (next) {
                              if (state.timer) {
                                clearTimeout(state.timer)
                                state.timer = null
                              }
                              state.peeking = true
                              state.scrubbed = true
                              state.file = next
                              setPeek(next)
                            }
                          } else if (moved && !state.peeking) {
                            if (state.timer) {
                              clearTimeout(state.timer)
                              state.timer = null
                            }
                            state.peeking = true
                            state.scrubbed = true
                            setPeek(state.file)
                          }
                        }}
                        onPointerUp={() => {
                          const state = press.current
                          clearPress()
                          if (state && !state.peeking && !state.scrubbed) {
                            setPeek(null)
                            openViewerFor(state.file)
                          } else {
                            setPeek(null)
                          }
                        }}
                        onPointerCancel={endPeek}
                        onLostPointerCapture={endPeek}
                        onKeyDown={(e) => {
                          if (e.key === ' ' || e.key === 'Enter') {
                            e.preventDefault()
                            openViewerFor(f)
                          }
                        }}
                        onContextMenu={(e) => e.preventDefault()}
                      >
                        <OutboxThumb botId={botId} file={f} />
                      </button>
                      <OutboxDeleteTrigger
                        file={f}
                        className={isConfirming ? 'phone-outbox-thumb-del confirming' : 'phone-outbox-thumb-del'}
                        active={isConfirming}
                        controlsId={confirmImageId}
                        disabled={busy?.key === f.key}
                        buttonRef={(el) => {
                          if (el) thumbDeleteRefs.current.set(f.key, el)
                          else thumbDeleteRefs.current.delete(f.key)
                        }}
                        onClick={() => {
                          endPeek()
                          setConfirmImageKey(f.key)
                        }}
                      />
                    </li>
                  )
                })}
              </ul>
              {confirmImage ? (
                <OutboxDeleteConfirm
                  key={confirmImage.key}
                  id={confirmImageId}
                  file={confirmImage}
                  botName={botName}
                  disabled={busy?.key === confirmImage.key}
                  remove={remove}
                  onCancel={() => {
                    const key = confirmImage.key
                    setConfirmImageKey(null)
                    requestAnimationFrame(() => thumbDeleteRefs.current.get(key)?.focus())
                  }}
                />
              ) : null}
            </>
          ) : null}
          {}
          {view === 'live' && others.length > 0 ? (
          <ul className="phone-outbox-list" role="list">
            {others.map((f) => {
              const left = remainingNow(f, fetchedAt, now)
              const at = outboxLandedLabel(f, now)
              const { dir: folder, base } = splitOutboxName(f.name)
              const isBusy = busy?.key === f.key
              return (
                <li key={f.key} className="phone-outbox-item">
                  <button
                    type="button"
                    className="outbox-file"
                    disabled={isBusy}
                    title={isPlayableAudio(f.name) ? t('開新分頁播放 {name}', { name: f.name }) : t('預覽 {name}', { name: f.name })}
                    onClick={() => (
                      isPreviewableVideo(f.name)
                        ? setVideo({ row: f, bot: botId })
                        : isPlayableAudio(f.name)
                          ? openOutboxAudioWindow(botId, f, (text) => notify('error', text))
                          : void openPreview(f)
                    )}
                  >
                    <span className="outbox-name">
                      {folder ? <span className="outbox-dir">{folder}</span> : null}
                      {base}
                    </span>
                    <span className={`outbox-meta${left !== null && left <= 600 ? ' soon' : ''}`}>
                      <span className="outbox-meta-text">
                        {fileSize(f.size)}
                        {f.ownerName ? t(' · 來自 {name}', { name: f.ownerName }) : ''}
                        {isBusy && busy?.mode !== 'delete' ? t(' · 開啟中…') : ''}
                      </span>
                      {at ? <time className="outbox-meta-time">{at}</time> : null}
                      {left === null ? null : <span className="outbox-meta-ttl">{remainingLabel(left)}</span>}
                    </span>
                  </button>
                  {isPreviewableVideo(f.name) ? (
                    <button
                      type="button"
                      className="icon-btn outbox-window-btn"
                      disabled={isBusy}
                      aria-label={t('開新視窗播放 {name}', { name: f.name })}
                      title={t('開新視窗播放（不下載）')}
                      onClick={() => openOutboxVideoWindow(botId, f, (text) => notify('error', text))}
                    >
                      <NewWindowIcon size={18} />
                    </button>
                  ) : null}
                  <OutboxShareButton botId={botId} file={f} disabled={isBusy} />
                  <OutboxDeleteAction file={f} botName={botName} disabled={isBusy} remove={remove} />
                </li>
              )
            })}
          </ul>
          ) : null}
        </div>
      ) : null}
      {peek && botId ? (
        <div className="phone-outbox-peek" aria-live="polite">
          <OutboxThumb botId={botId} file={peek} full />
        </div>
      ) : null}
      {viewer && viewer.bot === botId ? (
        <ImageViewerDeferred pictures={viewer.pictures} index={viewer.index} onClose={closeViewer} />
      ) : null}
      {video && video.bot === botId ? <VideoViewer botId={botId} row={video.row} onClose={() => setVideo(null)} /> : null}
    </section>
  )
}

const RETRY_DELAYS = [1500, 4000]

function OutboxShareButton({ botId, file, disabled }: { botId: string; file: OutboxRow; disabled: boolean }) {
  const t = useT()
  const notify = useStore((s) => s.notify)
  const holder = useRef<HTMLButtonElement>(null)
  const [visible, setVisible] = useState(typeof IntersectionObserver === 'undefined')
  const [, refresh] = useReducer((n: number) => n + 1, 0)
  const status = outboxShareStatus(file)
  const preparing = status.state === 'preparing'
  const wantPrefetch = preparing || (status.state === 'idle' && prefetchableOutboxShare(file))
  useEffect(() => {
    if (visible) return
    const el = holder.current
    if (!el) return
    const io = new IntersectionObserver((entries) => {
      if (entries.some((e) => e.isIntersecting)) {
        setVisible(true)
        io.disconnect()
      }
    }, { rootMargin: '120px' })
    io.observe(el)
    return () => io.disconnect()
  }, [visible])
  useEffect(() => {
    if (!visible || !wantPrefetch) return
    let alive = true
    const done = () => {
      if (alive) refresh()
    }
    const pending = prepareOutboxShare(botId, file)
    refresh()
    void pending.then(done, done)
    return () => {
      alive = false
    }
  }, [botId, file, visible, wantPrefetch])
  const onShare = () => {
    const now = outboxShareStatus(file)
    if (now.state === 'preparing') return
    const failed = (e: unknown) => notify('error', shareFailureText(file.name, e))
    if (now.state === 'ready') {
      shareOutboxFileNow(now.file, () => openOutboxTicket(botId, file)).catch(failed)
      return
    }
    void prepareOutboxShare(botId, file).then(() => refresh(), () => refresh())
    refresh()
    if (now.state === 'idle' && file.size <= MAX_SHARE_BYTES) return
    openOutboxTicket(botId, file).catch(failed)
  }
  return (
    <button
      ref={holder}
      type="button"
      className="mini-btn outbox-share-btn"
      disabled={disabled || preparing}
      aria-busy={preparing}
      aria-label={t('分享 {name}', { name: file.name })}
      title={t('分享 {name}', { name: file.name })}
      onClick={onShare}
    >
      {preparing ? t('準備中…') : t('分享')}
    </button>
  )
}

function OutboxThumb({ botId, file, full = false }: { botId: string; file: OutboxRow; full?: boolean }) {
  const t = useT()
  const key = `${botId}/${file.key}/${outboxFileVersion(file)}`
  const [src, setSrc] = useState<{ key: string; url: string | null }>({ key: '', url: null })
  const holder = useRef<HTMLSpanElement>(null)
  const [visible, setVisible] = useState(full || typeof IntersectionObserver === 'undefined')
  const [attempt, setAttempt] = useState(0)
  useEffect(() => {
    if (visible) return
    const el = holder.current
    if (!el) return
    const io = new IntersectionObserver((entries) => {
      if (entries.some((e) => e.isIntersecting)) {
        setVisible(true)
        io.disconnect()
      }
    }, { rootMargin: '120px' })
    io.observe(el)
    return () => io.disconnect()
  }, [visible])
  useEffect(() => {
    if (!visible) return
    let alive = true
    let retry: ReturnType<typeof setTimeout> | null = null
    const lease = blobForOutboxRow(botId, file)
    lease.url.then(
      (url) => alive && setSrc({ key, url }),
      () => {
        if (!alive) return
        const wait = RETRY_DELAYS[attempt]
        if (wait === undefined) setSrc({ key, url: null })
        else retry = setTimeout(() => alive && setAttempt((n) => n + 1), wait)
      },
    )
    return () => {
      alive = false
      if (retry) clearTimeout(retry)
      lease.release()
    }
  }, [botId, file, key, visible, attempt])
  const cls = full ? 'phone-outbox-full' : 'phone-outbox-thumb-img'
  if (src.key !== key) return <span ref={holder} className={`${cls} note`}>{full ? t('載入預覽…') : '…'}</span>
  if (!src.url)
    return (
      <span
        className={`${cls} note`}
        role="button"
        onClick={(e) => {
          e.stopPropagation()
          setSrc({ key: '', url: null })
          setAttempt(0)
        }}
      >
        {full ? t('預覽載不出來') : '✕'}
      </span>
    )
  return <img className={cls} src={src.url} alt={file.name} />
}
