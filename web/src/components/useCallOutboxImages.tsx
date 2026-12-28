import { useCallback, useEffect, useRef, useState } from 'react'
import { useT } from '../lib/i18n'
import { isPreviewableImage, outboxFileVersion, outboxLanded, splitOutboxName } from '../lib/outboxList'
import { blobForOutboxRow } from '../lib/outboxPreviewCache'
import type { Picture } from './ImageViewer'
import { useImageViewer } from './useImageViewer'
import { useOutboxFiles, useOutboxImageUrl } from './useOutboxFiles'
import './callOutboxImages.css'

export const CALL_OUTBOX_POLL_MS = 8_000

function modifiedSeconds(modified: number): number {
  return modified > 1e12 ? Math.floor(modified / 1000) : modified
}

export function useCallOutboxImages(
  botId: string | null,
  callId: string | null,
  startedAt: number | null,
  live: boolean,
  sheetOpen: boolean,
) {
  const t = useT()
  const callScope = live && botId ? `${botId}:${startedAt ?? callId ?? 'live'}` : null
  const [fallbackStart, setFallbackStart] = useState<{ scope: string | null; at: number }>({ scope: null, at: 0 })
  if (fallbackStart.scope !== callScope) {
    setFallbackStart({ scope: callScope, at: startedAt ?? Date.now() })
  }
  const sinceSec = Math.floor((startedAt ?? fallbackStart.at) / 1000)

  const { files } = useOutboxFiles({
    botId: live ? botId : null,
    pollMs: live ? CALL_OUTBOX_POLL_MS : 0,
  })

  const images =
    live && botId
      ? files.filter((row) => isPreviewableImage(row.name) && modifiedSeconds(outboxLanded(row)) >= sinceSec)
      : []

  const newest = images[0] ?? null
  const newestVersion = newest ? `${newest.key}\0${outboxFileVersion(newest)}` : null
  const extraCount = Math.max(0, images.length - 1)
  const preview = useOutboxImageUrl(live ? botId : null, newest)

  const [seenState, setSeenState] = useState<{ scope: string | null; keys: string[] }>({ scope: null, keys: [] })
  if (seenState.scope !== callScope) {
    setSeenState({ scope: callScope, keys: [] })
  }
  const markSeen = useCallback(
    (versionKey: string | null) => {
      if (!callScope || !versionKey) return
      setSeenState((prev) => {
        if (prev.scope !== callScope) return { scope: callScope, keys: [versionKey] }
        if (prev.keys.includes(versionKey)) return prev
        return { scope: callScope, keys: [...prev.keys, versionKey] }
      })
    },
    [callScope],
  )

  useEffect(() => {
    if (live && sheetOpen && newestVersion) markSeen(newestVersion)
  }, [live, sheetOpen, newestVersion, markSeen])

  const [openFailedKey, setOpenFailedKey] = useState<string | null>(null)
  const { openPictures, viewer } = useImageViewer(callScope)
  const galleryLeasesRef = useRef<(() => void)[]>([])
  const openGenRef = useRef(0)

  const releaseGalleryLeases = useCallback(() => {
    if (galleryLeasesRef.current.length === 0) return
    for (const release of galleryLeasesRef.current) release()
    galleryLeasesRef.current = []
  }, [])

  const viewerOpen = Boolean(viewer)
  useEffect(() => {
    if (!viewerOpen) releaseGalleryLeases()
  }, [viewerOpen, releaseGalleryLeases])

  useEffect(() => {
    openGenRef.current++
    releaseGalleryLeases()
    return () => {
      openGenRef.current++
      releaseGalleryLeases()
    }
  }, [callScope, releaseGalleryLeases])

  const openGallery = (startIndex = 0) => {
    if (!botId || images.length === 0) return
    const versionAtOpen = newestVersion
    const snapshot = [...images]
    if (snapshot.length === 1 && preview.url) {
      if (openPictures([{ src: preview.url, name: splitOutboxName(snapshot[0].name).base }], 0)) {
        setOpenFailedKey(null)
        if (versionAtOpen) markSeen(versionAtOpen)
      }
      return
    }
    const gen = ++openGenRef.current
    const leases = snapshot.map((row) => ({ row, lease: blobForOutboxRow(botId, row) }))
    void Promise.allSettled(leases.map((x) => x.lease.url)).then((results) => {
      if (openGenRef.current !== gen) {
        for (const x of leases) x.lease.release()
        return
      }
      const pictures: Picture[] = []
      const keptLeases: (() => void)[] = []
      let mappedIndex = 0
      results.forEach((res, i) => {
        if (res.status === 'fulfilled' && res.value) {
          if (i === startIndex) mappedIndex = pictures.length
          pictures.push({ src: res.value, name: splitOutboxName(leases[i].row.name).base })
          keptLeases.push(leases[i].lease.release)
        } else {
          leases[i].lease.release()
        }
      })
      if (pictures.length === 0) {
        setOpenFailedKey(versionAtOpen)
        return
      }
      releaseGalleryLeases()
      galleryLeasesRef.current = keptLeases
      if (openPictures(pictures, mappedIndex)) {
        setOpenFailedKey(null)
        if (versionAtOpen) markSeen(versionAtOpen)
      }
    })
  }

  if (!live || !newest || !newestVersion) {
    return { sheetCard: null, miniCard: null, viewer }
  }

  const baseName = splitOutboxName(newest.name).base
  const isSeen = seenState.scope === callScope && seenState.keys.includes(newestVersion)
  const loadFailed = (preview.ready && !preview.url) || openFailedKey === newestVersion

  const sheetCard = (
    <div className="vc-img-card" data-k="vc-img-card">
      <button
        type="button"
        className="vc-img-preview-btn"
        data-k="vc-img-open"
        aria-label={t('預覽 {name}', { name: baseName })}
        onClick={() => openGallery(0)}
      >
        {loadFailed ? (
          <span className="vc-img-note">{t('預覽載不出來')}</span>
        ) : !preview.ready ? (
          <span className="vc-img-note">{t('載入預覽…')}</span>
        ) : preview.url ? (
          <img src={preview.url} alt={baseName} className="vc-img-pic" />
        ) : (
          <span className="vc-img-note">{t('預覽載不出來')}</span>
        )}
      </button>
      <div className="vc-img-foot">
        <span className="vc-img-name" title={newest.name}>
          {baseName}
        </span>
        {extraCount > 0 ? (
          <button
            type="button"
            className="mini-btn vc-img-more"
            data-k="vc-img-more"
            onClick={() => openGallery(1)}
          >
            {t('另有 {n} 張', { n: extraCount })}
          </button>
        ) : null}
      </div>
    </div>
  )

  const miniCard =
    !sheetOpen && !isSeen ? (
      <div className="vc-img-mini" data-k="vc-img-mini" role="region" aria-label={t('通話中收到的圖片')}>
        <button
          type="button"
          className="vc-img-mini-main"
          data-k="vc-img-mini-open"
          aria-label={t('預覽 {name}', { name: baseName })}
          onClick={() => openGallery(0)}
        >
          <span className="vc-img-mini-thumb">
            {loadFailed ? (
              <span className="vc-img-note">{t('預覽載不出來')}</span>
            ) : !preview.ready ? (
              <span className="vc-img-note">{t('載入預覽…')}</span>
            ) : preview.url ? (
              <img src={preview.url} alt={baseName} />
            ) : (
              <span className="vc-img-note">{t('預覽載不出來')}</span>
            )}
          </span>
          <span className="vc-img-mini-meta">
            <span className="vc-img-name" title={newest.name}>
              {baseName}
            </span>
            {extraCount > 0 ? <span className="vc-img-mini-more">{t('另有 {n} 張', { n: extraCount })}</span> : null}
          </span>
        </button>
        <button
          type="button"
          className="vc-img-mini-close"
          data-k="vc-img-mini-close"
          aria-label={t('關閉')}
          onClick={() => markSeen(newestVersion)}
        >
          ×
        </button>
      </div>
    ) : null

  return { sheetCard, miniCard, viewer }
}
