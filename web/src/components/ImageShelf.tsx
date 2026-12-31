import { useT } from '../lib/i18n'

import { useCallback, useEffect, useId, useLayoutEffect, useRef, useState } from 'react'
import type { CSSProperties, PointerEvent as ReactPointerEvent } from 'react'
import { DRAWER_QUERY, PHONE_LANDSCAPE_QUERY, PHONE_QUERY, TABLET_QUERY, useMediaQuery, usePhoneChat } from '../hooks/useMediaQuery'
import { FileIcon } from './Attachments'
import { formatSize, useDropTarget } from './attachmentsHelpers'
import { MAX_BYTES, SHELF_MAX, SHELF_MIME, useShelf } from '../store/shelf'
import type { ShelfItem } from '../store/shelf'
import { useStore } from '../store/store'
import { OutboxFiles } from './OutboxFiles'
import { useOutboxExpired, useOutboxFiles } from './useOutboxFiles'
import { MobilePreviewButton } from './MobilePreview'
import { useMobilePreviewOpen } from '../store/mobilePreview'
import './imageShelf.css'

const OPEN_KEY = 'am.shelf.open'
const WIDE_QUERY = '(min-width: 1367px)'

const PEEK_W = 300

function peekWidth(): number {
  const w = document.querySelector('.chat')?.getBoundingClientRect().width ?? 0
  return w > PEEK_W ? Math.round(w - 24) : PEEK_W
}
const PEEK_HOVER_MS = 180
const PEEK_PRESS_MS = 450

interface PeekAt {
  key: string
  touch: boolean
  top: number
  left: number
  width: number
  height: number
  boundTop: number
  boundLeft: number
}

function readStoredOpen(): boolean | null {
  try {
    const v = localStorage.getItem(OPEN_KEY)
    return v === null ? null : v !== '0'
  } catch {
    return null
  }
}

function useFileDragActive(): boolean {
  const [active, setActive] = useState(false)
  useEffect(() => {
    let depth = 0
    const hasFiles = (e: DragEvent) => Array.from(e.dataTransfer?.types ?? []).includes('Files')
    const onEnter = (e: DragEvent) => {
      if (!hasFiles(e)) return
      depth += 1
      setActive(true)
    }
    const onLeave = (e: DragEvent) => {
      if (!hasFiles(e)) return
      depth = Math.max(0, depth - 1)
      if (depth === 0) setActive(false)
    }
    const stop = () => {
      depth = 0
      setActive(false)
    }
    window.addEventListener('dragenter', onEnter)
    window.addEventListener('dragleave', onLeave)
    window.addEventListener('drop', stop)
    window.addEventListener('dragend', stop)
    return () => {
      window.removeEventListener('dragenter', onEnter)
      window.removeEventListener('dragleave', onLeave)
      window.removeEventListener('drop', stop)
      window.removeEventListener('dragend', stop)
    }
  }, [])
  return active
}

export function ImageShelf() {
  const t = useT()
  const items = useShelf((s) => s.items)
  const sink = useShelf((s) => s.sink)
  const addToShelf = useShelf((s) => s.add)
  const clear = useShelf((s) => s.clear)
  const notify = useStore((s) => s.notify)
  const [stored, setStored] = useState(readStoredOpen)
  const [outboxCount, setOutboxCount] = useState(0)
  const [expiredCount, setExpiredCount] = useState(0)
  const [headSlot, setHeadSlot] = useState<HTMLElement | null>(null)
  const atBottom = useMediaQuery(DRAWER_QUERY)
  const isPhone = usePhoneChat()
  const isNarrowPhone = useMediaQuery(PHONE_QUERY)
  const isLandscapePhone = useMediaQuery(PHONE_LANDSCAPE_QUERY)
  const isTablet = useMediaQuery(TABLET_QUERY)
  const isWide = useMediaQuery(WIDE_QUERY)
  const fileDrag = useFileDragActive()
  const autoOpen = isWide ? items.length > 0 || outboxCount > 0 || expiredCount > 0 : isLandscapePhone ? false : !isTablet || items.length > 0
  const layout = isWide ? 'wide' : isLandscapePhone ? 'landscape' : isTablet ? 'tablet' : 'narrow'
  const [latched, setLatched] = useState<string | null>(null)
  const [landscapeOpen, setLandscapeOpen] = useState(false)
  if (autoOpen && latched !== layout) setLatched(layout)
  const pinned = isNarrowPhone ? true : isLandscapePhone ? landscapeOpen : (stored ?? (autoOpen || latched === layout))
  const open = isNarrowPhone ? true : pinned || (isWide && fileDrag)
  const openRef = useRef(open)
  openRef.current = open
  const picker = useRef<HTMLInputElement>(null)
  const shelfRef = useRef<HTMLElement>(null)
  const [peek, setPeek] = useState<PeekAt | null>(null)
  const peekTimer = useRef<number | null>(null)

  const endPeek = useCallback(() => {
    if (peekTimer.current !== null) {
      window.clearTimeout(peekTimer.current)
      peekTimer.current = null
    }
    setPeek(null)
  }, [])

  const startPeek = useCallback((key: string, el: HTMLElement, delay: number, touch: boolean) => {
    if (peekTimer.current !== null) window.clearTimeout(peekTimer.current)
    const show = () => {
      peekTimer.current = null
      const r = el.getBoundingClientRect()
      const b = shelfRef.current?.getBoundingClientRect()
      setPeek({
        key,
        touch,
        top: r.top,
        left: r.left,
        width: r.width,
        height: r.height,
        boundTop: b?.top ?? r.top,
        boundLeft: b?.left ?? r.left,
      })
    }
    if (delay <= 0) {
      peekTimer.current = null
      show()
    } else {
      peekTimer.current = window.setTimeout(show, delay)
    }
  }, [])

  useEffect(() => {
    return () => {
      if (peekTimer.current !== null) window.clearTimeout(peekTimer.current)
    }
  }, [])

  useEffect(() => {
    if (!peek) return
    const off = () => setPeek(null)
    const onKey = (e: KeyboardEvent) => {
      if (e.key !== 'Escape' || e.defaultPrevented) return
      e.preventDefault()
      setPeek(null)
    }
    window.addEventListener('scroll', off, true)
    window.addEventListener('resize', off)
    window.addEventListener('keydown', onKey)
    return () => {
      window.removeEventListener('scroll', off, true)
      window.removeEventListener('resize', off)
      window.removeEventListener('keydown', onKey)
    }
  }, [peek])

  const setOpenPersisted = (next: boolean) => {
    if (isNarrowPhone) return
    if (isLandscapePhone) {
      setLandscapeOpen(next)
      return
    }
    setStored(next)
    try {
      localStorage.setItem(OPEN_KEY, next ? '1' : '0')
    } catch {
    }
  }

  useEffect(() => {
    const onCollapse = () => setOpenPersisted(false)
    const onOpen = () => setOpenPersisted(true)
    window.addEventListener('am:shelf-collapse', onCollapse)
    window.addEventListener('am:shelf-open', onOpen)
    return () => {
      window.removeEventListener('am:shelf-collapse', onCollapse)
      window.removeEventListener('am:shelf-open', onOpen)
    }
  }, [])

  useEffect(() => {
    if (!isLandscapePhone) return
    const collapseOnComposerFocus = (target: EventTarget | null) => {
      if (openRef.current && target instanceof Element && target.matches('.composer textarea')) {
        setOpenPersisted(false)
      }
    }
    collapseOnComposerFocus(document.activeElement)
    const onFocusIn = (e: FocusEvent) => collapseOnComposerFocus(e.target)
    document.addEventListener('focusin', onFocusIn)
    return () => document.removeEventListener('focusin', onFocusIn)
  }, [isLandscapePhone])

  const take = (files: File[]) => {
    if (files.length === 0) return
    const r = addToShelf(files)
    for (const name of r.tooBig) notify('error', t('「{name}」超過 {max} 上限，沒有放進暫存區。', { name, max: formatSize(MAX_BYTES) }))
    if (r.overflow > 0) notify('error', t('暫存區最多 {max} 張，有 {overflow} 張沒放進去。', { max: SHELF_MAX, overflow: r.overflow }))
    if (r.added > 0 && !pinned && !isLandscapePhone) setOpenPersisted(true)
  }

  const drop = useDropTarget(take)

  const count = items.length
  const previewOpen = useMobilePreviewOpen() && !atBottom
  const hideEmptyHelp = !atBottom && (previewOpen || outboxCount > 0)
  const helpText = t('把檔案（圖片、PDF、log 都可以）拖到這裡先放著，換到想給的對話再拖（或點）進去。跨 bot、跨 project 都在，重新整理也還在，放進來 30 分鐘後自動清掉。')
  const addHelpId = useId()
  const peekItem = peek ? (items.find((it) => it.key === peek.key) ?? null) : null

  return (
    <aside
      ref={shelfRef}
      className={`shelf${open ? ' open' : ''}${count > 0 ? ' has-items' : ''}${expiredCount > 0 ? ' with-expired' : ''}${drop.over ? ' dropping' : ''}${!open && fileDrag ? ' armed' : ''}`}
      aria-label={t("檔案暫存區")}
      onPaste={(e) => {
        const imgs = Array.from(e.clipboardData?.files ?? [])
        if (imgs.length === 0) return
        e.preventDefault()
        take(imgs)
      }}
    >
      <input
        ref={picker}
        type="file"
        multiple
        hidden
        onChange={(e) => {
          take(Array.from(e.target.files ?? []))
          e.target.value = ''
        }}
      />
      {open ? (
        <div className="shelf-body" {...drop.props}>
          <div className="shelf-head">
            <FileIcon />
            <span className="shelf-title">{t("檔案暫存")}</span>
            {count > 0 ? (
              <span className="shelf-count" aria-label={t("暫存 {n} 個", { n: count })}>
                {count}
              </span>
            ) : null}
            <span className="shelf-outbox-slot" ref={setHeadSlot} />
            <button
              type="button"
              className={`icon-btn shelf-add${hideEmptyHelp ? '' : ' icon-tip'}`}
              aria-label={t("加入檔案到暫存區")}
              aria-describedby={hideEmptyHelp ? addHelpId : undefined}
              title={hideEmptyHelp ? helpText : undefined}
              data-tip={hideEmptyHelp ? undefined : t("加入檔案 · 暫存")}
              onClick={() => picker.current?.click()}
            >
              ＋{}
            </button>
            {hideEmptyHelp ? (
              <span id={addHelpId} className="sr-only">
                {helpText}
              </span>
            ) : null}
            {count > 0 ? (
              <button type="button" className="icon-btn shelf-clear icon-tip" aria-label={t("清空暫存區")} data-tip={t("清空 · 暫存")} onClick={clear}>
                ✕
              </button>
            ) : null}
            <MobilePreviewButton />
            {isNarrowPhone ? null : (
              <button
                type="button"
                className="icon-btn shelf-fold icon-tip"
                aria-expanded={true}
                aria-label={t("收合檔案暫存區")}
                data-tip={t("收合 · 暫存")}
                onClick={() => setOpenPersisted(false)}
              >
                »
              </button>
            )}
          </div>
          {count > 0 || !hideEmptyHelp ? (
            <div className="shelf-list" role="list">
              {count === 0 ? (
                <p className="shelf-empty">{helpText}</p>
              ) : (
                items.map((it) => (
                  <ShelfCard
                    key={it.key}
                    item={it}
                    sinkLabel={sink?.label ?? null}
                    peek={peek?.key === it.key ? (peek.touch ? 'touch' : 'pointer') : 'off'}
                    onPeekStart={startPeek}
                    onPeekEnd={endPeek}
                  />
                ))
              )}
            </div>
          ) : null}
          {}
          {isPhone ? null : <OutboxFiles onCount={setOutboxCount} onExpiredCount={setExpiredCount} headSlot={headSlot} />}
          {drop.over ? (
            <div className="shelf-veil" aria-hidden="true">
              {t("放開以暫存")}
            </div>
          ) : null}
          {peekItem?.isImage && peek ? <ShelfPeek item={peekItem} at={peek} above={atBottom} /> : null}
        </div>
      ) : (
        <>
          <button
            type="button"
            className="shelf-handle"
            aria-expanded={false}
            aria-label={count > 0 ? t('展開檔案暫存區，目前 {n} 個', { n: count }) : expiredCount > 0 ? t('展開檔案暫存區，有 {n} 個已過期檔案', { n: expiredCount }) : t('展開檔案暫存區')}
            title={t('檔案暫存區：先放著，之後再拖進任何對話')}
            onClick={() => setOpenPersisted(true)}
          >
            <FileIcon />
            {count > 0 ? <span className="shelf-count">{count}</span> : null}
            {count === 0 && expiredCount > 0 ? <span className="shelf-expired-badge">{t('已過期 {n}', { n: expiredCount })}</span> : null}
            <span className="shelf-handle-label">{t("檔案暫存")}</span>
          </button>
          {isWide && stored === null ? <OutboxProbe onCount={setOutboxCount} onExpiredCount={setExpiredCount} /> : null}
          {fileDrag ? (
            <div className={`shelf-pad${drop.over ? ' over' : ''}`} {...drop.props}>
              {t('放到這裡先暫存')}
            </div>
          ) : null}
        </>
      )}
    </aside>
  )
}

function OutboxProbe({ onCount, onExpiredCount }: { onCount: (n: number) => void; onExpiredCount: (n: number) => void }) {
  const { botId, files, fetchedAt, loadedFor } = useOutboxFiles()
  const expired = useOutboxExpired({ after: fetchedAt })
  const settled = !botId || loadedFor === botId
  const expiredSettled = !botId || expired.loadedFor === botId
  useEffect(() => {
    if (settled) onCount(files.length)
  }, [settled, files.length, onCount])
  useEffect(() => {
    if (expiredSettled) onExpiredCount(expired.files.length)
  }, [expiredSettled, expired.files.length, onExpiredCount])
  return null
}

function ShelfCard({
  item,
  sinkLabel,
  peek,
  onPeekStart,
  onPeekEnd,
}: {
  item: ShelfItem
  sinkLabel: string | null
  peek: 'off' | 'pointer' | 'touch'
  onPeekStart: (key: string, el: HTMLElement, delay: number, touch: boolean) => void
  onPeekEnd: () => void
}) {
  const t = useT()
  const remove = useShelf((s) => s.remove)
  const handed = useShelf((s) => s.handed.includes(item.key))
  const notify = useStore((s) => s.notify)
  const removeKeepingFocus = (from: HTMLElement) => {
    const card = from.closest<HTMLElement>('.shelf-card')
    const next = (card?.nextElementSibling ?? card?.previousElementSibling)?.querySelector<HTMLElement>('.shelf-card-main') ?? null
    const fallback = card?.closest('.shelf-body')?.querySelector<HTMLElement>('.shelf-add') ?? null
    onPeekEnd()
    remove(item.key)
    requestAnimationFrame(() => (next?.isConnected ? next : fallback)?.focus())
  }
  const press = useRef<{ timer: number; x: number; y: number } | null>(null)
  const swallowClick = useRef(false)

  const hand = () => {
    const { sink, markHanded } = useShelf.getState()
    if (!sink) {
      notify('error', t('先開一個對話（bot 或群組），才能把暫存的檔案放進去。'))
      return
    }
    sink.add([item.file])
    markHanded([item.key])
  }

  const endPress = () => {
    if (press.current) window.clearTimeout(press.current.timer)
    press.current = null
  }

  const onPointerDown = (e: ReactPointerEvent<HTMLButtonElement>) => {
    swallowClick.current = false
    if (e.pointerType === 'mouse' || e.pointerType === 'pen' || !item.isImage) return
    const el = e.currentTarget
    endPress()
    press.current = {
      x: e.clientX,
      y: e.clientY,
      timer: window.setTimeout(() => {
        press.current = null
        swallowClick.current = true
        onPeekStart(item.key, el, 0, true)
      }, PEEK_PRESS_MS),
    }
  }

  return (
    <div className={`shelf-card${handed ? ' handed' : ''}${peek === 'off' ? '' : ' peeking'}`} role="listitem">
      <button
        type="button"
        className="shelf-card-main"
        draggable
        aria-label={sinkLabel ? t('{name}，{size}，放進{sink}', { name: item.name, size: formatSize(item.size), sink: sinkLabel }) : t('{name}，{size}', { name: item.name, size: formatSize(item.size) })}
        title={sinkLabel ? t('{name} · {size}\n點一下放進{sink}；Delete 移除', { name: item.name, size: formatSize(item.size), sink: sinkLabel }) : t('{name} · {size}\n先開一個對話才能放進去；Delete 移除', { name: item.name, size: formatSize(item.size) })}
        onDragStart={(e) => {
          e.dataTransfer.setData(SHELF_MIME, item.key)
          e.dataTransfer.effectAllowed = 'copy'
          onPeekEnd()
        }}
        onPointerEnter={(e) => {
          if ((e.pointerType === 'mouse' || e.pointerType === 'pen') && item.isImage) onPeekStart(item.key, e.currentTarget, PEEK_HOVER_MS, false)
        }}
        onPointerLeave={(e) => {
          if (e.pointerType === 'mouse' || e.pointerType === 'pen') onPeekEnd()
          endPress()
        }}
        onPointerDown={onPointerDown}
        onPointerUp={endPress}
        onPointerCancel={endPress}
        onPointerMove={(e) => {
          if (!press.current) return
          if (Math.abs(e.clientX - press.current.x) > 10 || Math.abs(e.clientY - press.current.y) > 10) endPress()
        }}
        onFocus={(e) => item.isImage && onPeekStart(item.key, e.currentTarget, 0, false)}
        onBlur={onPeekEnd}
        onClick={() => {
          if (swallowClick.current) {
            swallowClick.current = false
            return
          }
          if (peek === 'touch') {
            onPeekEnd()
            return
          }
          hand()
        }}
        onKeyDown={(e) => {
          if (e.key !== 'Delete' && e.key !== 'Backspace') return
          e.preventDefault()
          removeKeepingFocus(e.currentTarget)
        }}
      >
        {item.isImage ? (
          <img src={item.url} alt="" />
        ) : (
          <span className="shelf-card-file" aria-hidden="true">
            <FileIcon />
          </span>
        )}
        <span className="shelf-card-name">{item.name}</span>
        <span className="shelf-card-size">{handed ? t('已放入') : formatSize(item.size)}</span>
      </button>
      <button
        type="button"
        className="shelf-card-x"
        aria-label={t('從暫存區移除 {name}', { name: item.name })}
        title={t("移除")}
        onClick={(e) => {
          if (e.detail === 0) removeKeepingFocus(e.currentTarget)
          else remove(item.key)
        }}
      >
        ×
      </button>
    </div>
  )
}

function ShelfPeek({ item, at, above }: { item: ShelfItem; at: PeekAt; above: boolean }) {
  const box = useRef<HTMLDivElement>(null)
  const [pos, setPos] = useState<{ left: number; top: number } | null>(null)
  const clamp = (v: number, lo: number, hi: number) => Math.max(lo, Math.min(hi, v))

  const place = useCallback(() => {
    const el = box.current
    if (!el) return
    const w = el.offsetWidth
    const h = el.offsetHeight
    if (above) {
      setPos({
        left: clamp(at.left + at.width / 2 - w / 2, 8, Math.max(8, window.innerWidth - w - 8)),
        top: clamp(at.boundTop - 10 - h, 8, Math.max(8, at.boundTop - 10 - h)),
      })
    } else {
      setPos({
        left: clamp(at.boundLeft - 10 - w, 8, Math.max(8, at.boundLeft - 10 - w)),
        top: clamp(at.top + at.height / 2 - h / 2, 8, Math.max(8, window.innerHeight - h - 8)),
      })
    }
  }, [at, above])

  useLayoutEffect(place, [place])

  const avail = above ? Math.max(96, at.boundTop - 18) : window.innerHeight - 16
  const style: CSSProperties = {
    '--peek-avail': `${avail}px`,
    width: `min(${peekWidth()}px, calc(100vw - 24px))`,
    left: pos ? pos.left : -9999,
    top: pos ? pos.top : 0,
  } as CSSProperties

  return (
    <div ref={box} className="shelf-peek" style={style} aria-hidden="true">
      <img src={item.url} alt="" onLoad={place} />
      <span className="shelf-peek-cap">
        {item.name} · {formatSize(item.size)}
      </span>
    </div>
  )
}
