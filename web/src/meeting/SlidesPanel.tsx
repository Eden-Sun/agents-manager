import { useEffect, useMemo, useRef, useState } from 'react'
import { useT } from '../lib/i18n'
import { getMeetingApi } from './api'
import type { Meeting, StagedSlides } from './types'
import type { SlidesCancel } from './slides'
import { setSlideTab, slideTab, useMeetingStore } from './store'

interface SlideState {
  sharing: boolean
  page: number
  pages: number
  error: boolean
  ended: string | null
  phase: string | null
  turnSent: boolean
  screenUnknown: boolean
}

type Work = 'prepare' | 'share' | 'command'

interface Deck {
  file: File
  name: string
  stagedId: string | null
}

const SHARE_POLLS = 5
const SHARE_POLLS_MAX = 20

const ERROR_CODES = new Set([
  'file_too_large',
  'too_many_pages',
  'pdf_broken',
  'pdf_password',
  'page_timeout',
  'page_too_large',
  'unsupported_type',
  'decode_failed',
  'no_pages',
  'no_share',
  'load_failed',
  'not_found',
  'page_reset',
  'not_unique',
  'disabled',
  'gone',
  'other_project',
  'staged_slides_changed',
  'deck_changed',
  'meeting_changed',
])

function staleTab(e: unknown): boolean {
  const code = (e as { body?: { error?: unknown } } | null)?.body?.error
  return code === 'deck_changed' || code === 'meeting_changed'
}

function uploadSuperseded(e: unknown): boolean {
  return (e as { body?: { error?: unknown } } | null)?.body?.error === 'deck_changed'
}

function errorCode(e: unknown): string {
  if (e && typeof e === 'object') {
    const code = (e as { code?: unknown }).code
    if (typeof code === 'string' && ERROR_CODES.has(code)) return code
  }
  return 'failed'
}

export function SlidesPanel({ meeting }: { meeting: Meeting }) {
  const t = useT()
  const [state, setState] = useState<SlideState | null>(null)
  const [panelOpen, setPanelOpen] = useState(false)
  const [work, setWork] = useState<Work | null>(null)
  const [pending, setPendingState] = useState(false)
  const [failed, setFailed] = useState<string | null>(null)
  const [progress, setProgress] = useState<{ done: number; total: number } | null>(null)
  const [blobs, setBlobs] = useState<Blob[]>([])
  const [localPages, setLocalPages] = useState(0)
  const [localName, setLocalName] = useState<string | null>(null)
  const [loadedStagedId, setLoadedStagedId] = useState<string | null>(null)
  const [discarded, setDiscarded] = useState(false)
  const [outbox, setOutbox] = useState<{ name: string; size: number }[]>([])
  const [downloading, setDownloading] = useState(false)
  const [staged, setStaged] = useState<StagedSlides | null>(null)
  const polling = useRef(false)
  const cancelRef = useRef<SlidesCancel>({ cancelled: false })
  const pendingShare = useRef(false)
  const pendingPolls = useRef(0)
  const totalPolls = useRef(0)
  const pressedAt = useRef(0)
  const workRef = useRef<Work | null>(null)
  const notMine = useMeetingStore((s) => s.slideTabs?.[meeting.id]?.notMine === true)
  const [unsent, setUnsent] = useState(false)
  const meetingRef = useRef(meeting.id)
  meetingRef.current = meeting.id
  const failedRef = useRef<string | null>(null)

  const setWorkBoth = (value: Work | null) => {
    workRef.current = value
    setWork(value)
  }
  const setPending = (value: boolean) => {
    pendingShare.current = value
    pendingPolls.current = 0
    totalPolls.current = 0
    pressedAt.current = Date.now()
    setPendingState(value)
  }
  useEffect(() => {
    failedRef.current = failed
  }, [failed])
  useEffect(() => {
    if (!unsent) return
    const id = setTimeout(() => setUnsent(false), 5000)
    return () => clearTimeout(id)
  }, [unsent])

  const api = () => getMeetingApi()

  const dropDeck = (meetingId: string) => {
    setSlideTab(meetingId, { deck: 0, notMine: true })
    if (meetingId !== meetingRef.current) return
    setPending(false)
    setFailed(null)
    setUnsent(false)
    setBlobs([])
    setLocalPages(0)
    setLocalName(null)
    setLoadedStagedId(null)
  }

  const slides = async (command: string, label?: string) => {
    const meetingId = meetingRef.current
    const tab = slideTab(meetingId)
    if (tab.notMine && (command === 'share' || command === 'next' || command === 'previous')) return null
    const seen = { meetingId, deck: tab.deck }
    try {
      return await api().slides(command, label, seen)
    } catch (e) {
      if (staleTab(e) && slideTab(seen.meetingId).deck === seen.deck) dropDeck(seen.meetingId)
      throw e
    }
  }

  const refreshState = async (quiet = false) => {
    if (polling.current) return
    polling.current = true
    try {
      const r = await slides('state')
      if (r && typeof r === 'object') {
        const m = r as { sharing?: unknown; page?: unknown; pages?: unknown; error?: unknown; ended?: unknown; phase?: unknown; turn_sent?: unknown; screen_unknown?: unknown }
        const next: SlideState = {
          sharing: m.sharing === true,
          page: typeof m.page === 'number' && m.page > 0 ? m.page : 1,
          pages: typeof m.pages === 'number' ? m.pages : 0,
          error: m.error === true,
          ended: typeof m.ended === 'string' ? m.ended : null,
          phase: typeof m.phase === 'string' ? m.phase : null,
          turnSent: m.turn_sent === true,
          screenUnknown: m.screen_unknown === true,
        }
        setState(next)
        if (next.turnSent) setUnsent(false)
        if (next.sharing || next.phase === 'sharing' || next.phase === 'unknown') {
          if (pendingShare.current) setPending(false)
          if (failedRef.current === 'no_share') setFailed(null)
        } else if (pendingShare.current) {
          totalPolls.current++
          if (next.phase !== 'starting') pendingPolls.current++
          if (pendingPolls.current >= SHARE_POLLS || totalPolls.current >= SHARE_POLLS_MAX || Date.now() - pressedAt.current >= 10000) {
            setPending(false)
            setFailed('no_share')
            void slides('no_share').catch(() => {})
          }
        }
      }
    } catch (e) {
      if (!quiet && !staleTab(e)) setFailed('failed')
    } finally {
      polling.current = false
    }
  }

  useEffect(() => {
    void refreshState()
    const id = setInterval(() => {
      if (document.hidden) return
      void refreshState(true)
    }, 2000)
    return () => clearInterval(id)
  }, [])

  const loadStaged = async () => {
    try {
      setStaged(await api().stagedSlides())
    } catch {
      setStaged(null)
    }
  }

  useEffect(() => {
    void loadStaged()
    return () => {
      cancelRef.current.cancelled = true
      setPending(false)
      setUnsent(false)
      setBlobs([])
      setLocalPages(0)
      setLocalName(null)
      setLoadedStagedId(null)
      setDiscarded(false)
      setFailed(null)
      setPanelOpen(false)
    }
  }, [meeting.id])

  const loadOutbox = async () => {
    try {
      setOutbox(await api().outboxFiles(meeting.bot_id))
    } catch {
      setOutbox([])
    }
  }

  useEffect(() => {
    if (!panelOpen) return
    void loadOutbox()
    void loadStaged()
  }, [panelOpen, meeting.bot_id])

  const phase = state?.phase ?? null
  const sharing = phase === 'sharing' || (state?.sharing === true && phase !== 'unknown')
  const loadedPages = discarded ? 0 : (state?.pages ?? 0) > 0 ? (state?.pages ?? 0) : localPages
  const page = state?.page ?? 1
  const stagedDeck = localName === null ? staged : null
  const stagedLoaded = stagedDeck !== null && stagedDeck.id === loadedStagedId && loadedPages > 0

  const view: 'preparing' | 'uncertain' | 'sharing' | 'starting' | 'lost' | 'prepared' | 'empty' =
    work === 'prepare'
      ? 'preparing'
      : work === 'share'
        ? 'starting'
        : phase === 'unknown'
          ? 'uncertain'
          : sharing
            ? 'sharing'
            : (pending || phase === 'starting') && !failed
              ? 'starting'
              : (phase === 'lost' || state?.ended === 'stopped_by_page' || state?.ended === 'detached' || state?.ended === 'replaced' || state?.ended === 'ended_other') && state?.ended !== 'stopped_by_user' && loadedPages > 0
                ? 'lost'
                : stagedDeck || loadedPages > 0
                  ? 'prepared'
                  : 'empty'
  const live = view === 'sharing' || view === 'uncertain'
  const screenUnknown = live && state?.screenUnknown === true
  const busy = work !== null || state === null

  const thumbBlob = screenUnknown ? undefined : live ? blobs[page - 1] : view === 'prepared' && (!stagedDeck || stagedLoaded) ? blobs[0] : undefined
  const thumbUrl = useMemo(() => (thumbBlob ? URL.createObjectURL(thumbBlob) : null), [thumbBlob])
  useEffect(() => {
    return () => {
      if (thumbUrl) URL.revokeObjectURL(thumbUrl)
    }
  }, [thumbUrl])

  const press = async (label?: string) => {
    setWorkBoth('share')
    setFailed(null)
    try {
      const r = await slides('share', label)
      const m = r && typeof r === 'object' ? (r as { ok?: unknown; reason?: unknown }) : null
      if (m?.ok === true) {
        setPending(true)
      } else {
        const reason = typeof m?.reason === 'string' ? m.reason : 'failed'
        if (reason === 'wait') {
          setPending(true)
        } else {
          setFailed(reason === 'no_pages' && loadedPages > 0 ? 'failed' : reason)
        }
      }
      await refreshState(true)
    } catch (e) {
      const code = errorCode(e)
      if (!staleTab(e)) setFailed(code === 'no_pages' && loadedPages > 0 ? 'failed' : code)
    } finally {
      setWorkBoth(null)
    }
  }

  const startShare = async (label?: string) => {
    if (workRef.current || slideTab(meetingRef.current).notMine) return
    await press(label)
  }

  const oneTap = async (load: () => Promise<Deck[]>) => {
    if (workRef.current) return
    const cancel: SlidesCancel = { cancelled: false }
    cancelRef.current = cancel
    setWorkBoth('prepare')
    setPanelOpen(false)
    setFailed(null)
    let ready = false
    try {
      setDownloading(true)
      const decks = await load()
      setDownloading(false)
      if (cancel.cancelled) return
      setProgress({ done: 0, total: 0 })
      const converted = await api().convertSlides(
        decks.map((d) => d.file),
        (done, total) => {
          if (!cancel.cancelled) setProgress({ done, total })
        },
        cancel,
      )
      if (cancel.cancelled) return
      const meetingId = meeting.id
      const begun = (await api().slidesPagesBegin(meetingId)) as { deck?: unknown } | null
      const seen = { meetingId, deck: typeof begun?.deck === 'number' ? begun.deck : 0 }
      for (let i = 0; i < converted.length; i++) {
        if (cancel.cancelled) return
        setProgress({ done: i + 1, total: converted.length })
        await api().slidesPagesPut(i + 1, converted[i], seen)
      }
      const count = await api().slidesPagesFinish(seen)
      setSlideTab(meetingId, { deck: seen.deck, notMine: false })
      const [first] = decks
      setBlobs(converted)
      setLocalPages(count)
      setLocalName(first.stagedId === null ? first.name : null)
      setLoadedStagedId(first.stagedId)
      setDiscarded(false)
      setState((s) => (s ? { ...s, pages: count, page: 1, ended: null, phase: null } : s))
      ready = !cancel.cancelled
    } catch (e) {
      const keepsDeck = uploadSuperseded(e) && slideTab(meeting.id).deck > 0
      if (staleTab(e) && !keepsDeck) dropDeck(meeting.id)
      else if (!cancel.cancelled) {
        const code = errorCode(e)
        setFailed(code)
        setPanelOpen(code !== 'staged_slides_changed')
      }
      if (keepsDeck) await refreshState(true)
    } finally {
      setDownloading(false)
      setProgress(null)
      if (!ready) setWorkBoth(null)
    }
    if (ready) await press()
  }

  const chooseFiles = (files: File[]) => {
    if (!files.length) return
    void oneTap(async () => files.map((file) => ({ file, name: file.name, stagedId: null })))
  }

  const pickOutbox = (name: string) =>
    oneTap(async () => {
      try {
        const blob = await api().outboxFileBlob(meeting.bot_id, name)
        return [{ file: new File([blob], name, { type: blob.type || 'application/octet-stream' }), name, stagedId: null }]
      } catch (e) {
        if ((e as { status?: unknown })?.status !== 404) throw e
        void loadOutbox()
        throw Object.assign(new Error('gone'), { code: 'gone' })
      }
    })

  const shareStaged = (deck: StagedSlides) => {
    if (stagedLoaded) return startShare()
    return oneTap(async () => {
      try {
        const blob = await api().stagedSlidesFile(deck.id)
        const file = new File([blob], deck.filename, { type: deck.content_type || blob.type || 'application/octet-stream' })
        return [{ file, name: deck.filename, stagedId: deck.id }]
      } catch (e) {
        if ((e as { body?: { error?: unknown } })?.body?.error === 'staged_slides_changed') {
          await loadStaged()
          throw Object.assign(new Error('changed'), { code: 'staged_slides_changed' })
        }
        void loadStaged()
        const status = (e as { status?: unknown })?.status
        if (status === 404) throw Object.assign(new Error('gone'), { code: 'gone' })
        if (status === 409) throw Object.assign(new Error('other'), { code: 'other_project' })
        throw e
      }
    })
  }

  const removeStaged = async () => {
    if (workRef.current) return
    setWorkBoth('command')
    setFailed(null)
    try {
      await api().deleteStagedSlides()
      setStaged(null)
      if (stagedLoaded) {
        setBlobs([])
        setLocalPages(0)
        setLoadedStagedId(null)
        setDiscarded(true)
      }
    } catch (e) {
      setFailed(errorCode(e))
    } finally {
      setWorkBoth(null)
    }
  }

  const run = async (cmd: string) => {
    if (workRef.current) return
    setWorkBoth('command')
    setFailed(null)
    setUnsent(false)
    try {
      const r = await slides(cmd)
      const m = r && typeof r === 'object' ? (r as { ok?: unknown; reason?: unknown; sent?: unknown }) : null
      if (m?.ok === true && m.sent === false) setUnsent(true)
      if (m && m.ok === false) setFailed(typeof m.reason === 'string' ? m.reason : 'failed')
      else if (cmd === 'stop') setPending(false)
      await refreshState(true)
    } catch (e) {
      if (!staleTab(e)) setFailed(errorCode(e))
    } finally {
      setWorkBoth(null)
    }
  }

  const failText = (code: string) =>
    code === 'page_reset'
      ? t('會議頁面已重設，請再按一次開始分享')
      : code === 'not_found'
        ? t('找不到會議的分享按鈕，請讓 Bot 離開會議後重新加入')
      : code === 'not_unique'
        ? t('分享按鈕不只一個')
        : code === 'disabled'
          ? t('分享按鈕已停用')
          : code === 'no_share'
            ? t('會議頁面沒有開始分享，請再試一次')
            : code === 'load_failed'
              ? t('畫面更新失敗，仍顯示上一頁')
              : code === 'not_sharing'
                ? t('目前沒有在分享，沒有換頁')
                : code === 'unconfirmed'
                  ? t('無法確認新頁面已送出，仍停在上一頁')
                  : code === 'write_failed'
                    ? t('畫面更新失敗，仍顯示上一頁')
                    : code === 'restore_failed'
                      ? t('換頁失敗，請停止分享後重新開始')
              : code === 'no_pages'
                ? t('請先選擇簡報檔案')
                : code === 'file_too_large'
                  ? t('檔案超過 50 MB')
                  : code === 'too_many_pages'
                    ? t('最多 100 頁')
                    : code === 'pdf_broken'
                      ? t('PDF 無法開啟或已損壞')
                      : code === 'pdf_password'
                        ? t('PDF 需要密碼，無法開啟')
                        : code === 'page_timeout'
                          ? t('有一頁處理太久（20 秒）')
                          : code === 'page_too_large'
                            ? t('有一頁圖檔超過 1 MB')
                            : code === 'unsupported_type'
                              ? t('不支援這種檔案')
                              : code === 'decode_failed'
                                ? t('檔案無法轉成圖片')
                                : code === 'gone'
                                  ? t('檔案已過期或不存在')
                                  : code === 'other_project'
                                    ? t('這份投影片屬於另一個專案')
                                    : code === 'staged_slides_changed'
                                      ? t('簡報已更新，請確認檔名後再按「開始分享」')
                                  : t('操作失敗')

  const lostText =
    state?.ended === 'stopped_by_page' || state?.ended === 'detached'
      ? t('分享已中斷（會議頁面停止了分享）· 第 {page} 頁', { page })
      : state?.ended === 'replaced'
        ? t('分享已中斷（畫面被其他分享取代）· 第 {page} 頁', { page })
        : t('分享已中斷 · 第 {page} 頁', { page })
  const viewText =
    view === 'preparing' || view === 'starting'
      ? t('正在分享簡報…')
      : view === 'uncertain'
        ? t('正在確認分享狀態…')
        : screenUnknown
          ? ''
          : view === 'sharing'
          ? t('分享中 · {page}/{pages}', { page, pages: loadedPages })
          : view === 'lost'
            ? lostText
            : view === 'empty'
              ? t('尚未準備簡報')
              : ''
  const errorText = screenUnknown ? failText('restore_failed') : failed ? failText(failed) : state?.error && sharing ? failText('load_failed') : ''
  const noteText = notMine ? t('此簡報已由其他頁面更換') : unsent ? t('已換頁，尚未確認送出') : ''

  const deckName = stagedDeck ? stagedDeck.filename : localName
  const deckPages = stagedDeck ? stagedDeck.pages : loadedPages
  const thumb = thumbUrl ? <img className="mtg-slide-thumb" src={thumbUrl} alt="" data-k="meeting-slide-thumb" /> : null

  const action = (key: string, label: string, onClick: () => void, disabled = busy, primary = false) => (
    <button type="button" className={`btn mtg-speak-opt${primary ? ' primary' : ''}`} data-k={key} disabled={disabled} onClick={onClick}>
      {label}
    </button>
  )

  return (
    <div className="mtg-slides" data-k="meeting-slides">
      {view === 'prepared' ? (
        <div className="mtg-deck" data-k={stagedDeck ? 'meeting-staged' : 'meeting-deck'}>
          {thumb}
          <div className="mtg-deck-info">
            {deckName ? (
              <span className="mtg-deck-name" title={deckName}>
                {deckName}
              </span>
            ) : null}
            <span className="mtg-slide-state">
              {stagedDeck ? `${stagedDeck.bot_name} · ` : ''}
              {t('{pages} 頁', { pages: deckPages })}
            </span>
            {stagedDeck ? (
              <span className="mtg-slide-state" data-k="meeting-staged-removal-note">
                {t('會議結束後自動移除，彩排後需請 Bot 重新準備')}
              </span>
            ) : null}
          </div>
          <div className="mtg-deck-actions">
            <button
              type="button"
              className="btn"
              data-k="meeting-slides-change"
              aria-expanded={panelOpen}
              disabled={busy}
              onClick={() => setPanelOpen((open) => !open)}
            >
              {t('更換')}
            </button>
            {stagedDeck ? (
              <button type="button" className="btn" data-k="meeting-staged-remove" disabled={busy} onClick={() => void removeStaged()}>
                {t('移除')}
              </button>
            ) : null}
          </div>
        </div>
      ) : null}
      {live && thumb ? <div className="mtg-slides-row">{thumb}</div> : null}
      <span className="mtg-slide-state" role="status" data-k="meeting-slide-state">
        {[errorText, noteText, viewText].filter(Boolean).join(' · ')}
      </span>
      {view === 'preparing' ? (
        <div className="mtg-slides-row">
          <span className="mtg-slide-state" role="status">
            {downloading ? t('下載檔案中') : progress ? t('處理中 {done}/{total}', { done: progress.done, total: progress.total }) : ''}
          </span>
          <button
            type="button"
            className="btn mtg-speak-opt"
            data-k="meeting-slide-cancel"
            onClick={() => {
              cancelRef.current.cancelled = true
            }}
          >
            {t('取消')}
          </button>
        </div>
      ) : null}
      <div className="mtg-slides-row">
        {view === 'empty' ? (
          <button
            type="button"
            className="btn mtg-speak-opt primary"
            data-k="meeting-slides-open"
            aria-expanded={panelOpen}
            disabled={busy}
            onClick={() => setPanelOpen((open) => !open)}
          >
            {t('選擇簡報')}
          </button>
        ) : null}
        {view === 'prepared' && (!notMine || stagedDeck)
          ? action(
              stagedDeck ? 'meeting-staged-share' : 'meeting-slide-share',
              t('開始分享'),
              () => void (stagedDeck ? shareStaged(stagedDeck) : startShare()),
              busy,
              true,
            )
          : null}
        {view === 'starting' && !notMine ? action('meeting-slide-share', t('開始分享'), () => {}, true, true) : null}
        {view === 'lost' ? (
          <>
            {notMine ? null : action('meeting-slide-resume', t('恢復分享'), () => void startShare(), busy, true)}
            <button
              type="button"
              className="btn"
              data-k="meeting-slides-change"
              aria-expanded={panelOpen}
              disabled={busy}
              onClick={() => setPanelOpen((open) => !open)}
            >
              {t('更換')}
            </button>
          </>
        ) : null}
        {live ? (
          <>
            {notMine ? (
              <button type="button" className="btn" data-k="meeting-slides-change" aria-expanded={panelOpen} disabled={busy} onClick={() => setPanelOpen((open) => !open)}>
                {t('更換')}
              </button>
            ) : (
              <>
                {action('meeting-slide-prev', t('上一頁'), () => void run('previous'), busy || screenUnknown || page <= 1)}
                {action('meeting-slide-next', t('下一頁'), () => void run('next'), busy || screenUnknown || page >= loadedPages, view === 'sharing')}
                {view === 'uncertain' ? action('meeting-slide-retry', t('重試'), () => {}, true, true) : null}
              </>
            )}
            {action('meeting-slide-stop', t('停止分享'), () => void run('stop'))}
          </>
        ) : null}
      </div>
      {panelOpen && (view === 'empty' || view === 'prepared' || view === 'lost' || (notMine && live)) ? (
        <div className="mtg-slides-panel">
          {view !== 'empty' ? (
            <div className="mtg-slide-state" data-k="meeting-slides-replace-note">
              {t('選好檔案後會直接開始分享')}
            </div>
          ) : null}
          <label className="btn mtg-speak-opt mtg-slides-file">
            {t('從這台裝置選檔')}
            <input
              type="file"
              hidden
              multiple
              accept=".pdf,.png,.jpg,.jpeg,.webp,image/pdf,image/png,image/jpeg,image/webp"
              data-k="meeting-slide-file"
              disabled={busy}
              onChange={(e) => {
                const files = [...(e.target.files ?? [])]
                e.target.value = ''
                chooseFiles(files)
              }}
            />
          </label>
          <div className="mtg-slide-state">{t('暫存檔案')}</div>
          {outbox.map((f) => (
            <button
              key={f.name}
              type="button"
              className="btn mtg-speak-opt"
              data-k="meeting-slide-outbox"
              disabled={busy}
              onClick={() => void pickOutbox(f.name)}
            >
              {f.name}
            </button>
          ))}
        </div>
      ) : null}
    </div>
  )
}
