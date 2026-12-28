import { useCallback, useEffect, useLayoutEffect, useRef, useState, useSyncExternalStore } from 'react'
import type { CSSProperties } from 'react'
import { PHONE_QUERY, useMediaQuery } from '../hooks/useMediaQuery'
import { useT } from '../lib/i18n'
import { useShelf } from '../store/shelf'
import type { ShelfItem } from '../store/shelf'
import { formatSize } from './attachmentsHelpers'
import './attachShelfPopup.css'

function subscribeKbOpen(onChange: () => void): () => void {
  if (typeof MutationObserver === 'undefined' || typeof document === 'undefined') return () => {}
  const obs = new MutationObserver(onChange)
  obs.observe(document.documentElement, { attributes: true, attributeFilter: ['data-kb-open'] })
  return () => obs.disconnect()
}

function getKbOpenSnapshot(): boolean {
  return typeof document !== 'undefined' && document.documentElement.dataset.kbOpen === '1'
}

function useKbOpen(): boolean {
  return useSyncExternalStore(subscribeKbOpen, getKbOpenSnapshot, () => false)
}

export function AttachShelfPicker({
  onFiles,
  disabled,
  icon,
}: {
  onFiles: (files: File[]) => void
  disabled?: boolean
  icon: React.ReactNode
}) {
  const t = useT()
  const pickerRef = useRef<HTMLInputElement>(null)
  const wrapRef = useRef<HTMLSpanElement>(null)
  const isPhone = useMediaQuery(PHONE_QUERY)
  const kbOpen = useKbOpen()
  const items = useShelf((s) => s.items)
  const handed = useShelf((s) => s.handed)
  const remove = useShelf((s) => s.remove)
  const [open, setOpen] = useState(false)
  const [popStyle, setPopStyle] = useState<CSSProperties | undefined>(undefined)

  const shelfActive = isPhone && kbOpen && items.length > 0 && !disabled
  const menuOpen = open && shelfActive

  const place = useCallback(() => {
    const wrap = wrapRef.current
    if (!wrap) return
    const wr = wrap.getBoundingClientRect()
    const box = wrap.closest('.composer-box')?.getBoundingClientRect()
    if (!box || box.width <= 0 || wr.width <= 0) {
      setPopStyle(undefined)
      return
    }
    setPopStyle({
      left: Math.round(box.left - wr.left),
      width: Math.round(box.width),
      bottom: Math.round(wr.bottom - box.top + 8),
    })
  }, [])

  useLayoutEffect(() => {
    if (!menuOpen) return
    place()
  }, [menuOpen, items.length, place])

  useEffect(() => {
    if (!menuOpen) return
    const onPointerDown = (e: PointerEvent) => {
      if (wrapRef.current && e.target instanceof Node && wrapRef.current.contains(e.target)) return
      setOpen(false)
    }
    const onKeyDown = (e: KeyboardEvent) => {
      if (e.key !== 'Escape' || e.defaultPrevented) return
      e.preventDefault()
      setOpen(false)
    }
    const onResize = () => place()
    document.addEventListener('pointerdown', onPointerDown, true)
    window.addEventListener('keydown', onKeyDown)
    window.addEventListener('resize', onResize)
    return () => {
      document.removeEventListener('pointerdown', onPointerDown, true)
      window.removeEventListener('keydown', onKeyDown)
      window.removeEventListener('resize', onResize)
    }
  }, [menuOpen, place])

  const pickItem = (item: ShelfItem) => {
    onFiles([item.file])
    useShelf.getState().markHanded([item.key])
    setOpen(false)
  }

  return (
    <span ref={wrapRef} className="attach-pick-wrap">
      <input
        ref={pickerRef}
        type="file"
        multiple
        hidden
        onChange={(e) => {
          onFiles(Array.from(e.target.files ?? []))
          e.target.value = ''
        }}
      />
      <button
        type="button"
        className={`icon-btn attach-pick icon-tip${menuOpen ? ' shelf-open' : ''}`}
        disabled={disabled}
        aria-label={shelfActive ? t('附加檔案（暫存區有 {n} 個）', { n: items.length }) : t('附加檔案')}
        aria-haspopup={shelfActive ? 'menu' : undefined}
        aria-expanded={shelfActive ? menuOpen : undefined}
        data-tip={t('附加檔案 · 拖放 / 貼上')}
        onPointerDown={(e) => {
          if (shelfActive) e.preventDefault()
        }}
        onClick={() => {
          if (shelfActive) {
            setOpen((v) => !v)
            return
          }
          pickerRef.current?.click()
        }}
      >
        {icon}
        {shelfActive ? (
          <span className="attach-shelf-badge" aria-hidden="true">
            {items.length}
          </span>
        ) : null}
      </button>
      {menuOpen ? (
        <div
          className="attach-shelf-pop"
          role="menu"
          aria-label={t('檔案暫存與附加')}
          style={popStyle}
          onPointerDown={(e) => e.preventDefault()}
        >
          <div className="attach-shelf-head">
            <span className="attach-shelf-title">{t('檔案暫存')}</span>
            <span className="attach-shelf-count" aria-hidden="true">
              {items.length}
            </span>
          </div>
          <div className="attach-shelf-list">
            {items.map((item) => {
              const isHanded = handed.includes(item.key)
              return (
                <div key={item.key} className={`attach-shelf-row${isHanded ? ' handed' : ''}`}>
                  <button
                    type="button"
                    role="menuitem"
                    className="attach-shelf-item"
                    aria-label={t('{name}，{size}', { name: item.name, size: formatSize(item.size) })}
                    onPointerDown={(e) => e.preventDefault()}
                    onClick={() => pickItem(item)}
                  >
                    {item.isImage ? (
                      <img className="attach-shelf-thumb" src={item.url} alt="" />
                    ) : (
                      <span className="attach-shelf-file" aria-hidden="true">
                        {icon}
                      </span>
                    )}
                    <span className="attach-shelf-info">
                      <span className="attach-shelf-name">{item.name}</span>
                      <span className="attach-shelf-meta">{isHanded ? t('已放入') : formatSize(item.size)}</span>
                    </span>
                  </button>
                  <button
                    type="button"
                    className="attach-shelf-x"
                    aria-label={t('從暫存區移除 {name}', { name: item.name })}
                    onPointerDown={(e) => e.preventDefault()}
                    onClick={() => remove(item.key)}
                  >
                    ×
                  </button>
                </div>
              )
            })}
          </div>
          <button
            type="button"
            role="menuitem"
            className="attach-shelf-pick"
            onPointerDown={(e) => e.preventDefault()}
            onClick={() => {
              setOpen(false)
              pickerRef.current?.click()
            }}
          >
            {icon}
            <span>{t('從裝置選擇檔案')}</span>
          </button>
        </div>
      ) : null}
    </span>
  )
}
