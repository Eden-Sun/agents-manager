import { useEffect, useMemo, useRef, useState } from 'react'
import { useT } from '../lib/i18n'
import { getMeetingApi } from './api'
import type { Meeting } from './types'
import type { SlidesCancel } from './slides'

interface SlideState {
  sharing: boolean
  page: number
  pages: number
  error: boolean
  ended: string | null
}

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
  'not_unique',
  'disabled',
  'gone',
])

function errorCode(e: unknown): string {
  if (e && typeof e === 'object') {
    const code = (e as { code?: unknown }).code
    if (typeof code === 'string' && ERROR_CODES.has(code)) return code
    if ((e as { status?: unknown }).status === 400) return 'no_pages'
  }
  return 'failed'
}

export function SlidesPanel({ meeting }: { meeting: Meeting }) {
  const t = useT()
  const [state, setState] = useState<SlideState | null>(null)
  const [panelOpen, setPanelOpen] = useState(false)
  const [busy, setBusy] = useState(false)
  const [failed, setFailed] = useState<string | null>(null)
  const [progress, setProgress] = useState<{ done: number; total: number } | null>(null)
  const [blobs, setBlobs] = useState<Blob[]>([])
  const [localPages, setLocalPages] = useState(0)
  const [outbox, setOutbox] = useState<{ name: string; size: number }[]>([])
  const [candidates, setCandidates] = useState<string[] | null>(null)
  const [downloading, setDownloading] = useState(false)
  const [menuHint, setMenuHint] = useState(false)
  const polling = useRef(false)
  const cancelRef = useRef<SlidesCancel>({ cancelled: false })
  const pendingShare = useRef(false)
  const pendingPolls = useRef(0)
  const pendingMenuFetched = useRef(false)
  const busyRef = useRef(false)
  const failedRef = useRef<string | null>(null)

  const setBusyBoth = (value: boolean) => {
    busyRef.current = value
    setBusy(value)
  }
  useEffect(() => {
    failedRef.current = failed
  }, [failed])

  const api = () => getMeetingApi()

  const refreshState = async (quiet = false) => {
    if (polling.current) return
    polling.current = true
    try {
      const r = await api().slides('state')
      if (r && typeof r === 'object') {
        const m = r as { sharing?: unknown; page?: unknown; pages?: unknown; error?: unknown; ended?: unknown }
        const next: SlideState = {
          sharing: m.sharing === true,
          page: typeof m.page === 'number' && m.page > 0 ? m.page : 1,
          pages: typeof m.pages === 'number' ? m.pages : 0,
          error: m.error === true,
          ended: typeof m.ended === 'string' ? m.ended : null,
        }
        setState(next)
        if (pendingShare.current && !next.sharing) {
          pendingPolls.current++
          if (pendingPolls.current >= 1 && !pendingMenuFetched.current) {
            pendingMenuFetched.current = true
            try {
              const offered = await api().slides('buttons')
              if (Array.isArray(offered)) {
                const list = offered.filter((x): x is string => typeof x === 'string')
                if (list.length > 0) {
                  setCandidates(list)
                  setMenuHint(true)
                }
              }
            } catch {}
          }
          if (pendingPolls.current >= 5) {
            pendingShare.current = false
            pendingPolls.current = 0
            setFailed('no_share')
          }
        } else if (next.sharing) {
          pendingShare.current = false
          pendingPolls.current = 0
          pendingMenuFetched.current = false
          setCandidates(null)
          setMenuHint(false)
          if (failedRef.current === 'no_share') setFailed(null)
        }
      }
    } catch {
      if (!quiet) setFailed('failed')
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
  }, [panelOpen, meeting.bot_id])

  const sharing = state?.sharing === true
  const pages = (state?.pages ?? 0) > 0 ? (state?.pages ?? 0) : localPages
  const page = state?.page ?? 1

  const thumbUrl = useMemo(() => {
    const blob = blobs[page - 1]
    return blob ? URL.createObjectURL(blob) : null
  }, [blobs, page])
  useEffect(() => {
    return () => {
      if (thumbUrl) URL.revokeObjectURL(thumbUrl)
    }
  }, [thumbUrl])

  const uploadFiles = async (files: File[], internal = false) => {
    if (!files.length || (!internal && busyRef.current)) return
    const cancel: SlidesCancel = { cancelled: false }
    cancelRef.current = cancel
    setBusyBoth(true)
    setFailed(null)
    setProgress({ done: 0, total: 0 })
    try {
      const converted = await api().convertSlides(
        files,
        (done, total) => {
          if (!cancel.cancelled) setProgress({ done, total })
        },
        cancel,
      )
      if (cancel.cancelled) return
      await api().slidesPagesBegin()
      for (let i = 0; i < converted.length; i++) {
        if (cancel.cancelled) return
        setProgress({ done: i + 1, total: converted.length })
        await api().slidesPagesPut(i + 1, converted[i])
      }
      const count = await api().slidesPagesFinish()
      setBlobs(converted)
      setLocalPages(count)
      setCandidates(null)
      await refreshState(true)
    } catch (e) {
      if (!cancel.cancelled) setFailed(errorCode(e))
    } finally {
      setBusyBoth(false)
      setProgress(null)
    }
  }

  const pickOutbox = async (name: string) => {
    if (busyRef.current) return
    setBusyBoth(true)
    setDownloading(true)
    setFailed(null)
    let file: File
    try {
      const blob = await api().outboxFileBlob(meeting.bot_id, name)
      file = new File([blob], name, { type: blob.type || 'application/octet-stream' })
    } catch (e) {
      setDownloading(false)
      setBusyBoth(false)
      if ((e as { status?: unknown })?.status === 404) {
        setFailed('gone')
        void loadOutbox()
      } else {
        setFailed(errorCode(e))
      }
      return
    }
    setDownloading(false)
    await uploadFiles([file], true)
  }

  const startShare = async (label?: string) => {
    setBusyBoth(true)
    setFailed(null)
    try {
      const r = await api().slides('share', label)
      const m = r && typeof r === 'object' ? (r as { ok?: unknown; reason?: unknown; buttons?: unknown }) : null
      const offered = Array.isArray(m?.buttons) ? m.buttons.filter((x): x is string => typeof x === 'string') : []
      if (m?.ok === true) {
        pendingShare.current = true
        pendingPolls.current = 0
        pendingMenuFetched.current = false
        setCandidates(null)
        setMenuHint(false)
      } else {
        const reason = typeof m?.reason === 'string' ? m.reason : 'failed'
        if (reason === 'menu_open') {
          if (offered.length > 0) {
            setCandidates(offered)
            setMenuHint(true)
          } else {
            setCandidates(null)
            setMenuHint(false)
          }
        } else {
          if (offered.length > 0) setCandidates(offered)
          if (reason !== 'multiple') setFailed(reason)
        }
      }
      await refreshState(true)
    } catch (e) {
      setFailed(errorCode(e))
    } finally {
      setBusyBoth(false)
    }
  }

  const refreshCandidates = async () => {
    try {
      const r = await api().slides('buttons')
      if (Array.isArray(r)) {
        const list = r.filter((x): x is string => typeof x === 'string')
        setCandidates(list.length > 0 ? list : null)
      }
    } catch {
      setFailed('failed')
    }
  }

  const run = async (cmd: string) => {
    setBusyBoth(true)
    setFailed(null)
    try {
      const r = await api().slides(cmd)
      const m = r && typeof r === 'object' ? (r as { ok?: unknown; reason?: unknown }) : null
      if (m && m.ok === false) setFailed(typeof m.reason === 'string' ? m.reason : 'failed')
      await refreshState(true)
    } catch (e) {
      setFailed(errorCode(e))
    } finally {
      setBusyBoth(false)
    }
  }

  const failText = (code: string) =>
    code === 'not_found'
      ? t('找不到分享按鈕')
      : code === 'not_unique'
        ? t('分享按鈕不只一個')
        : code === 'disabled'
          ? t('分享按鈕已停用')
          : code === 'no_share'
            ? t('會議沒有開始分享')
            : code === 'load_failed'
              ? t('畫面更新失敗，仍顯示上一頁')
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
                                  : t('操作失敗')

  const statusText = failed
    ? failText(failed)
    : state?.error && sharing
      ? failText('load_failed')
      : sharing
        ? t('第 {n} / {m} 頁', { n: page, m: pages })
        : state?.ended === 'stopped_by_page' || state?.ended === 'detached'
          ? t('會議頁面停止了分享')
          : pages > 0
            ? t('共 {m} 頁', { m: pages })
            : t('尚未分享')

  return (
    <div className="mtg-slides" data-k="meeting-slides">
      <div className="mtg-slides-row">
        <button
          type="button"
          className="btn mtg-speak-opt"
          data-k="meeting-slides-open"
          aria-expanded={panelOpen}
          onClick={() => setPanelOpen((open) => !open)}
        >
          {t('分享簡報')}
        </button>
        {!sharing && pages > 0 ? (
          <button
            type="button"
            className="btn mtg-speak-opt"
            data-k="meeting-share-start"
            disabled={busy}
            onClick={() => void startShare()}
          >
            {t('開始分享')}
          </button>
        ) : null}
        {sharing ? (
          <>
            {thumbUrl ? <img className="mtg-slide-thumb" src={thumbUrl} alt="" data-k="meeting-slide-thumb" /> : null}
            <button
              type="button"
              className="btn mtg-speak-opt"
              data-k="meeting-slide-prev"
              disabled={busy || page <= 1}
              onClick={() => void run('previous')}
            >
              {t('上一頁')}
            </button>
            <button
              type="button"
              className="btn mtg-speak-opt"
              data-k="meeting-slide-next"
              disabled={busy || page >= pages}
              onClick={() => void run('next')}
            >
              {t('下一頁')}
            </button>
            <button
              type="button"
              className="btn mtg-speak-opt"
              data-k="meeting-slide-stop"
              disabled={busy}
              onClick={() => void run('stop')}
            >
              {t('停止分享')}
            </button>
          </>
        ) : null}
        <span className="mtg-slide-state" role="status" data-k="meeting-slide-state">
          {statusText}
        </span>
      </div>
      {panelOpen ? (
        <div className="mtg-slides-panel">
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
                void uploadFiles(files)
              }}
            />
          </label>
          <div className="mtg-slide-state">{t('暫存檔案')}</div>
          {downloading ? (
            <span className="mtg-slide-state" role="status">
              {t('下載檔案中')}
            </span>
          ) : null}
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
          {progress ? (
            <div className="mtg-slides-row">
              <span className="mtg-slide-state" role="status">
                {t('處理中 {done}/{total}', { done: progress.done, total: progress.total })}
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
        </div>
      ) : null}
      {candidates && candidates.length > 0 && !sharing ? (
        <div className="mtg-slides-panel">
          <span className="mtg-slide-state">
            {menuHint ? t('選單已打開時請點要按的那一個') : t('畫面有多個分享按鈕，請點一個')}
          </span>
          {candidates.map((label, i) => (
            <button
              key={i}
              type="button"
              className="btn mtg-speak-opt"
              data-k="meeting-slide-label"
              disabled={busy}
              onClick={() => void startShare(label)}
            >
              {label}
            </button>
          ))}
          <button
            type="button"
            className="btn mtg-speak-opt"
            data-k="meeting-slide-refresh"
            disabled={busy}
            onClick={() => void refreshCandidates()}
          >
            {t('重新整理')}
          </button>
        </div>
      ) : null}
    </div>
  )
}
