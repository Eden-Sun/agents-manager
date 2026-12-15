import { t } from '../lib/i18n'
import { useCallback, useEffect, useLayoutEffect, useReducer, useRef, useState } from 'react'
import type { DragEvent } from 'react'
import * as api from '../api'
import type { Attachment } from '../api/types'
import { compressible, compressImage } from '../lib/imageCompress'
import { MAX_BYTES, SHELF_MIME, shelfFilesFor } from '../store/shelf'
import { useStore } from '../store/store'
import {
  clearAttachmentDrafts,
  getAttachmentDrafts,
  onAttachmentDraftsLoaded,
  removeAttachmentDraft,
  removeSentAttachmentDrafts,
  saveAttachmentDraft,
  updateAttachmentDraftId,
  type DraftAttachmentItem,
} from '../store/composerAttachmentDrafts'
import { admitFile, pendingReducer, restoredAttachment, runUpload } from './attachmentUpload'
import type { Pending, UploadDeps } from './attachmentUpload'

export type { Pending } from './attachmentUpload'

export function isHeicFile(f: { name: string; type: string }): boolean {
  return /^image\/hei[cf]/i.test(f.type) || /\.hei[cf]s?$/i.test(f.name)
}

export function isImageFile(f: File): boolean {
  return f.type.startsWith('image/') || isHeicFile(f)
}

export interface PrepareChatAttachmentDeps {
  convertHeic?: (file: File) => Promise<File>
  compress?: (file: File) => Promise<File>
}

export async function prepareChatAttachment(file: File, deps: PrepareChatAttachmentDeps = {}): Promise<File> {
  const compress = deps.compress ?? compressImage
  if (!isHeicFile(file)) return compress(file)
  let converted: File
  try {
    if (deps.convertHeic) {
      converted = await deps.convertHeic(file)
    } else {
      const mod = await import('../lib/heicConvert')
      converted = await mod.convertHeicToJpeg(file)
    }
  } catch (e) {
    if (e instanceof Error && e.name === 'HeicConvertError') throw new Error(t('這張 HEIC 照片打不開，請換一張或改用截圖'))
    throw e
  }
  return compress(converted)
}

export function formatSize(bytes: number): string {
  if (bytes < 1024) return `${bytes} B`
  if (Math.round(bytes / 1024) < 1024) return `${Math.round(bytes / 1024)} KB`
  const mb = bytes / (1024 * 1024)
  return Math.round(mb * 10) / 10 === 10 ? '10 MB' : `${mb.toFixed(1)} MB`
}

export function sizeLabel(size: number, originalSize?: number): string {
  return originalSize && originalSize !== size ? t('{size}（原 {orig}）', { size: formatSize(size), orig: formatSize(originalSize) }) : formatSize(size)
}

export function useAttachments(uploadTo: string | null, resetKey: string | null) {
  const notify = useStore((s) => s.notify)
  const [items, dispatch] = useReducer(pendingReducer, [])
  const seq = useRef(0)
  const seen = useRef(new Set<string>())
  const urls = useRef(new Set<string>())
  const itemsRef = useRef<Pending[]>([])
  const inflight = useRef(new Map<string, AbortController>())
  const sources = useRef(new Map<string, { file: File; prepared: boolean }>())

  const abortOne = useCallback((key: string) => {
    inflight.current.get(key)?.abort()
    inflight.current.delete(key)
    sources.current.delete(key)
  }, [])

  const abortAll = useCallback(() => {
    for (const c of inflight.current.values()) c.abort()
    inflight.current.clear()
    sources.current.clear()
  }, [])

  useEffect(() => {
    const held = urls.current
    return () => {
      abortAll()
      for (const u of held) URL.revokeObjectURL(u)
    }
  }, [abortAll])

  const revokePreview = useCallback((previewUrl: string) => {
    if (!previewUrl) return
    URL.revokeObjectURL(previewUrl)
    urls.current.delete(previewUrl)
  }, [])

  useLayoutEffect(() => {
    itemsRef.current = items
  }, [items])

  const start = useCallback(
    (to: string, key: string, file: File, compress: boolean) => {
      const ctl = new AbortController()
      inflight.current.set(key, ctl)
      const deps: UploadDeps = {
        compress: async (f) => {
          const out = await prepareChatAttachment(f)
          if (isHeicFile(f) && out !== f && !ctl.signal.aborted) {
            const old = itemsRef.current.find((it) => it.key === key)
            if (old?.previewUrl) revokePreview(old.previewUrl)
            const previewUrl = URL.createObjectURL(out)
            urls.current.add(previewUrl)
            dispatch({ type: 'preview', key, previewUrl })
          }
          return out
        },
        upload: (f, opts) => api.uploadAttachment(to, f, opts),
        dispatch: (action) => {
          if (action.type === 'uploaded' && resetKey) {
            updateAttachmentDraftId(resetKey, action.key, action.id)
          }
          dispatch(action)
        },
        onPrepared: (f) => {
          if (!ctl.signal.aborted) sources.current.set(key, { file: f, prepared: true })
        },
        onError: (name, msg) => notify('error', t('「{name}」上傳失敗：{msg}', { name, msg })),
        formatSize,
      }
      void runUpload(deps, key, file, compress, ctl.signal).finally(() => {
        if (inflight.current.get(key) === ctl) inflight.current.delete(key)
      })
    },
    [notify, resetKey, revokePreview],
  )

  const restoreDrafts = useCallback(
    (drafts: DraftAttachmentItem[]) => {
      const knownKeys = new Set(itemsRef.current.map((it) => it.key))
      const knownIds = new Set(itemsRef.current.map((it) => it.id).filter(Boolean))
      for (const draft of drafts) {
        if (knownKeys.has(draft.key)) continue
        if (draft.id && knownIds.has(draft.id)) continue
        knownKeys.add(draft.key)
        if (draft.id) knownIds.add(draft.id)

        const match = draft.key.match(/^a(\d+)$/)
        if (match) seq.current = Math.max(seq.current, parseInt(match[1], 10))

        const file = draft.file as File | undefined
        const previewUrl = draft.isImage && file && !isHeicFile(file) ? URL.createObjectURL(file) : ''
        if (previewUrl) urls.current.add(previewUrl)
        seen.current.add(draft.fp)

        if (draft.id) {
          if (file) sources.current.set(draft.key, { file, prepared: true })
          const item: Pending = {
            key: draft.key,
            fp: draft.fp,
            name: draft.name,
            size: draft.size,
            originalSize: draft.originalSize,
            isImage: Boolean(previewUrl || draft.isImage),
            previewUrl,
            compressing: false,
            loaded: draft.size,
            id: draft.id,
            error: null,
            retryable: false,
          }
          dispatch({ type: 'restore', item })
        } else if (file) {
          sources.current.set(draft.key, { file, prepared: false })
          const item: Pending = {
            key: draft.key,
            fp: draft.fp,
            name: draft.name,
            size: draft.size,
            originalSize: draft.originalSize,
            isImage: draft.isImage,
            previewUrl,
            compressing: isHeicFile(file),
            loaded: 0,
            id: null,
            error: null,
            retryable: true,
          }
          dispatch({ type: 'add', item })
          if (uploadTo) start(uploadTo, draft.key, file, isHeicFile(file))
        }
      }
    },
    [start, uploadTo],
  )

  useLayoutEffect(() => {
    abortAll()
    for (const it of itemsRef.current) revokePreview(it.previewUrl)
    seen.current.clear()
    dispatch({ type: 'clear' })

    if (resetKey) {
      const saved = getAttachmentDrafts(resetKey)
      if (saved.length) {
        restoreDrafts(saved)
      }
    }
  }, [abortAll, resetKey, restoreDrafts, revokePreview])

  useEffect(() => {
    if (!resetKey) return
    return onAttachmentDraftsLoaded(() => {
      const saved = getAttachmentDrafts(resetKey)
      if (saved.length) {
        restoreDrafts(saved)
      }
    })
  }, [resetKey, restoreDrafts])

  const add = useCallback(
    (files: File[]) => {
      if (!uploadTo) {
        if (files.length) notify('error', t('找不到可接收檔案的 bot。'))
        return
      }
      for (const file of files) {
        const fp = `${file.name}|${file.size}|${file.lastModified}`
        const compress = compressible(file.type) || isHeicFile(file)
        const verdict = admitFile(seen.current, fp, file.size, compress)
        if (verdict === 'duplicate') continue
        if (verdict === 'too-large') {
          notify('error', t('「{name}」有 {size}，超過 {max} 上限。', { name: file.name, size: formatSize(file.size), max: formatSize(MAX_BYTES) }))
          continue
        }
        seq.current += 1
        const key = `a${seq.current}`
        const isImage = isImageFile(file)
        const previewUrl = isImage && !isHeicFile(file) ? URL.createObjectURL(file) : ''
        if (previewUrl) urls.current.add(previewUrl)
        const item: Pending = {
          key, fp, name: file.name || t('檔案'), size: file.size, isImage, previewUrl,
          compressing: compress, loaded: 0, id: null, error: null, retryable: true,
        }
        dispatch({ type: 'add', item })
        sources.current.set(key, { file, prepared: !compress })
        if (resetKey) {
          saveAttachmentDraft(resetKey, {
            key,
            fp,
            name: item.name,
            size: item.size,
            isImage,
            id: null,
            file,
            addedAt: Date.now(),
          })
        }
        start(uploadTo, key, file, compress)
      }
    },
    [notify, resetKey, start, uploadTo],
  )

  const retry = useCallback(
    (key: string) => {
      const src = sources.current.get(key)
      const it = items.find((x) => x.key === key)
      if (!uploadTo || !src || !it?.error || !it.retryable) return
      dispatch({ type: 'retry', key })
      start(uploadTo, key, src.file, !src.prepared)
    },
    [items, start, uploadTo],
  )

  const remove = useCallback((key: string) => {
    abortOne(key)
    const removed = items.find((it) => it.key === key)
    if (removed) {
      revokePreview(removed.previewUrl)
      seen.current.delete(removed.fp)
    }
    if (resetKey) removeAttachmentDraft(resetKey, key)
    dispatch({ type: 'remove', key })
  }, [abortOne, items, resetKey, revokePreview])

  const clear = useCallback(() => {
    abortAll()
    for (const it of items) revokePreview(it.previewUrl)
    seen.current.clear()
    if (resetKey) clearAttachmentDrafts(resetKey)
    dispatch({ type: 'clear' })
  }, [abortAll, items, resetKey, revokePreview])

  const clearSent = useCallback((sentIds: readonly string[]) => {
    const sent = new Set(sentIds)
    if (resetKey) removeSentAttachmentDrafts(resetKey, sentIds)
    for (const it of itemsRef.current) {
      if (!it.id || !sent.has(it.id)) continue
      revokePreview(it.previewUrl)
      seen.current.delete(it.fp)
      sources.current.delete(it.key)
      dispatch({ type: 'remove', key: it.key })
    }
  }, [resetKey, revokePreview])

  const restoreAttachments = useCallback((attachments: Attachment[]) => {
    const known = new Set(itemsRef.current.map((item) => item.id).filter((id): id is string => Boolean(id)))
    for (const attachment of attachments) {
      if (known.has(attachment.id)) continue
      known.add(attachment.id)
      const item = restoredAttachment(attachment, `restored:${attachment.id}`)
      seen.current.add(item.fp)
      if (resetKey) {
        saveAttachmentDraft(resetKey, {
          key: item.key,
          fp: item.fp,
          name: item.name,
          size: item.size,
          isImage: false,
          id: item.id,
          addedAt: Date.now(),
        })
      }
      dispatch({ type: 'restore', item })
    }
  }, [resetKey])

  const ids = items.map((it) => it.id).filter((id): id is string => Boolean(id))
  const uploading = items.some((it) => !it.id && !it.error)
  const failed = items.some((it) => !it.id && Boolean(it.error))

  return { items, add, remove, retry, clear, clearSent, restoreAttachments, ids, uploading, failed }
}

export function useDropTarget(onFiles: (files: File[]) => void, disabled?: boolean) {
  const [over, setOver] = useState(false)
  const depth = useRef(0)

  const shelfKeys = (e: DragEvent): string[] =>
    (e.dataTransfer?.getData(SHELF_MIME) || '')
      .split(',')
      .map((k) => k.trim())
      .filter(Boolean)

  const hasFiles = (e: DragEvent) => {
    const types = Array.from(e.dataTransfer?.types ?? [])
    return types.includes('Files') || types.includes(SHELF_MIME)
  }

  useEffect(() => {
    const reset = () => {
      depth.current = 0
      setOver(false)
    }
    const onWindowLeave = (e: globalThis.DragEvent) => {
      if (e.relatedTarget === null) reset()
    }
    window.addEventListener('drop', reset)
    window.addEventListener('dragend', reset)
    window.addEventListener('dragleave', onWindowLeave)
    return () => {
      window.removeEventListener('drop', reset)
      window.removeEventListener('dragend', reset)
      window.removeEventListener('dragleave', onWindowLeave)
    }
  }, [])

  const props = {
    onDragEnter: (e: DragEvent) => {
      if (disabled || !hasFiles(e)) return
      e.preventDefault()
      depth.current += 1
      setOver(true)
    },
    onDragOver: (e: DragEvent) => {
      if (disabled || !hasFiles(e)) return
      e.preventDefault()
      if (e.dataTransfer) e.dataTransfer.dropEffect = 'copy'
    },
    onDragLeave: (e: DragEvent) => {
      if (disabled || !hasFiles(e)) return
      e.preventDefault()
      depth.current = Math.max(0, depth.current - 1)
      if (depth.current === 0) setOver(false)
    },
    onDrop: (e: DragEvent) => {
      if (disabled || !hasFiles(e)) return
      e.preventDefault()
      depth.current = 0
      setOver(false)
      const keys = shelfKeys(e)
      onFiles(keys.length ? shelfFilesFor(keys) : Array.from(e.dataTransfer?.files ?? []))
    },
  }

  return { over, props }
}
