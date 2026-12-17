import { useEffect, useMemo, useRef, useState } from 'react'
import type { ShareClient } from './shareApi'
import { canShareFile, displayName, isSvgName, pngName, saveBlob, shareOrSave } from './shareImage'
import { pngRequest, rasterRequest, type PngResult } from './shareImageCache'
import { ImageWorkSkipped } from './shareImageQueue'
import type { ShareFile } from './shareModel'
import { useT } from './shareI18n'

const fileVersion = (f: ShareFile) => f.version ?? `${f.modified_at ?? ''}-${f.size}`

import { SHARE_IMAGE_REQUEUE_MS, SHARE_IMAGE_MAX_BYTES, IMG_RETRIES, IMG_RETRY_MS } from './shareImageConstants'
const tooBigFile = (f: ShareFile) => f.size > SHARE_IMAGE_MAX_BYTES

function usePng(client: ShareClient, file: ShareFile, enabled: boolean): PngResult | 'loading' {
  const name = file.name
  const version = fileVersion(file)
  const key = `${name}\n${version}`
  const [res, setRes] = useState<{ key: string; r: PngResult } | null>(null)
  const [retry, setRetry] = useState(0)
  useEffect(() => {
    if (!enabled) return
    let alive = true
    let retryTimer: ReturnType<typeof setTimeout> | undefined
    const request = pngRequest(client, name, version)
    void request.promise.then(
      (r) => {
        if (alive) setRes({ key: `${name}\n${version}`, r })
      },
      (e: unknown) => {
        if (!alive) return
        if (e instanceof ImageWorkSkipped) retryTimer = setTimeout(() => setRetry((n) => n + 1), SHARE_IMAGE_REQUEUE_MS)
        else setRes({ key: `${name}\n${version}`, r: 'broken' })
      },
    )
    return () => {
      alive = false
      if (retryTimer !== undefined) clearTimeout(retryTimer)
      request.release()
    }
  }, [client, name, version, enabled, retry])
  return res?.key === key ? res.r : 'loading'
}

function useRaster(client: ShareClient, file: ShareFile, enabled: boolean): PngResult | 'loading' {
  const name = file.name
  const version = fileVersion(file)
  const key = `${name}\n${version}`
  const [res, setRes] = useState<{ key: string; r: PngResult } | null>(null)
  const [retry, setRetry] = useState(0)
  useEffect(() => {
    if (!enabled) return
    let alive = true
    let retryTimer: ReturnType<typeof setTimeout> | undefined
    const request = rasterRequest(client, name, version)
    request.promise.then(
      (blob) => {
        if (alive) setRes({ key, r: { blob } })
      },
      (e: unknown) => {
        if (!alive) return
        if (e instanceof ImageWorkSkipped) retryTimer = setTimeout(() => setRetry((n) => n + 1), SHARE_IMAGE_REQUEUE_MS)
        else setRes({ key, r: 'broken' })
      },
    )
    return () => {
      alive = false
      if (retryTimer !== undefined) clearTimeout(retryTimer)
      request.release()
    }
  }, [client, name, version, key, enabled, retry])
  return res?.key === key ? res.r : 'loading'
}

export function ShareButton({ file, client }: { file: ShareFile; client: ShareClient }) {
  const t = useT()
  const vector = isSvgName(file.name)
  const big = tooBigFile(file)
  const png = usePng(client, file, vector && !big)
  const raster = useRaster(client, file, !vector && !big)
  const res = vector ? png : raster
  const [note, setNote] = useState<string | null>(null)
  const outName = vector ? pngName(file.name) : file.name
  const ready = res !== 'loading' && res !== 'external' && res !== 'broken'
  const type = ready ? (vector ? 'image/png' : res.blob.type || 'image/png') : 'image/png'
  const share = useMemo(() => (ready ? canShareFile(new File([res.blob], outName, { type })) : false), [ready, res, outName, type])
  if (big) return <span className="sh-png-note">{t('這張圖太大了，沒辦法分享')}</span>
  if (res === 'external') return <span className="sh-png-note">{t('這張圖沒辦法分享')}</span>
  if (res === 'broken') return <span className="sh-png-note sh-png-fixing">{t('這張圖還在修，請稍等')}</span>
  return (
    <span className="sh-png">
      <button
        type="button"
        className="sh-png-btn"
        disabled={!ready}
        aria-busy={!ready}
        onClick={() => {
          if (!ready) return
          void shareOrSave(res.blob, outName, type).then((r) => {
            if (r === 'saved') setNote(t('存好了'))
            else if (r === 'failed') {
              saveBlob(res.blob, outName)
              setNote(t('分享沒成功，已改存到手機'))
            } else setNote(null)
          })
        }}
      >
        {share ? t('分享') : t('存到手機')}
      </button>
      {note ? (
        <span className="sh-png-note" role="status">
          {note}
        </span>
      ) : null}
    </span>
  )
}

function useImgRetry(version: string, retryMs = IMG_RETRY_MS) {
  const [st, setSt] = useState({ version, fails: 0, waiting: false })
  const cur = st.version === version ? st : { version, fails: 0, waiting: false }
  useEffect(() => {
    if (!cur.waiting) return
    const t = setTimeout(() => setSt({ version, fails: cur.fails, waiting: false }), retryMs * cur.fails)
    return () => clearTimeout(t)
  }, [version, cur.waiting, cur.fails, retryMs])
  return {
    imgKey: `${version}:${cur.fails}`,
    waiting: cur.waiting,
    broken: cur.fails > IMG_RETRIES,
    onError: () => setSt({ version, fails: cur.fails + 1, waiting: cur.fails + 1 <= IMG_RETRIES }),
  }
}

export function ShareThumb({ file, client, onOpen, big, retryMs }: { file: ShareFile; client: ShareClient; onOpen: (f: ShareFile) => void; big?: boolean; retryMs?: number }) {
  const t = useT()
  const version = fileVersion(file)
  const r = useImgRetry(version, retryMs)
  return (
    <button type="button" className={`sh-thumb${big ? ' big' : ''}`} aria-label={t('放大 {name}', { name: displayName(file.name) })} title={displayName(file.name)} onClick={() => onOpen(file)}>
      {tooBigFile(file) ? (
        <span className="sh-thumb-broken" title={t('這張圖太大了，沒辦法分享')}>
          🖼
        </span>
      ) : r.broken || r.waiting ? (
        <span className="sh-thumb-broken" title={r.broken ? t('這張圖還在修，請稍等') : undefined}>
          🖼
        </span>
      ) : (
        <img key={r.imgKey} src={client.previewUrl(file.name, version)} alt={big ? displayName(file.name) : ''} loading="lazy" decoding="async" onError={r.onError} />
      )}
    </button>
  )
}

export function ShareImageViewer({ file, client, onClose }: { file: ShareFile; client: ShareClient; onClose: () => void }) {
  const t = useT()
  const box = useRef<HTMLDivElement>(null)
  const closeBtn = useRef<HTMLButtonElement>(null)

  useEffect(() => {
    const opener = document.activeElement instanceof HTMLElement ? document.activeElement : null
    closeBtn.current?.focus()
    return () => {
      if (opener?.isConnected) opener.focus()
    }
  }, [])

  useEffect(() => {
    const onKey = (e: KeyboardEvent) => {
      if (e.key === 'Escape') onClose()
      if (e.key === 'Tab') {
        const items = [...(box.current?.querySelectorAll<HTMLElement>('button:not([disabled])') ?? [])]
        if (items.length === 0) return
        const i = items.indexOf(document.activeElement as HTMLElement)
        const next = e.shiftKey ? (i <= 0 ? items.length - 1 : i - 1) : i < 0 || i === items.length - 1 ? 0 : i + 1
        e.preventDefault()
        items[next].focus()
      }
    }
    window.addEventListener('keydown', onKey)
    return () => window.removeEventListener('keydown', onKey)
  }, [onClose])
  const r = useImgRetry(fileVersion(file))

  return (
    <div
      ref={box}
      className="sh-viewer"
      role="dialog"
      aria-modal="true"
      aria-label={displayName(file.name)}
      onClick={(e) => {
        if (e.target === e.currentTarget) onClose()
      }}
    >
      <div className="sh-viewer-bar">
        <span className="sh-viewer-name">{displayName(file.name)}</span>
        <button ref={closeBtn} type="button" className="sh-viewer-close" aria-label={t('關閉')} onClick={onClose}>
          ✕
        </button>
      </div>
      {tooBigFile(file) ? null : r.broken ? (
        <span className="sh-png-note sh-png-fixing">{t('這張圖還在修，請稍等')}</span>
      ) : r.waiting ? (
        <span className="sh-viewer-img" aria-busy="true" />
      ) : (
        <img key={r.imgKey} className="sh-viewer-img" src={client.previewUrl(file.name, fileVersion(file))} alt={displayName(file.name)} onError={r.onError} />
      )}
      <div className="sh-viewer-actions">
        <ShareButton file={file} client={client} />
      </div>
    </div>
  )
}
