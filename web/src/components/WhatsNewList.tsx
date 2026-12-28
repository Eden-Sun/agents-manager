import { useSyncExternalStore } from 'react'
import { useT } from '../lib/i18n'

const PHONE_QUERY = '(max-width: 640px)'
const PHONE_COLLAPSED_LIMIT = 2
const DESKTOP_COLLAPSED_LIMIT = 3

function getPhoneSnapshot(): boolean {
  return typeof window !== 'undefined' && typeof window.matchMedia === 'function' ? window.matchMedia(PHONE_QUERY).matches : false
}

function subscribePhone(listener: () => void): () => void {
  if (typeof window === 'undefined' || typeof window.matchMedia !== 'function') return () => {}
  const mq = window.matchMedia(PHONE_QUERY)
  mq.addEventListener('change', listener)
  return () => mq.removeEventListener('change', listener)
}

export interface WhatsNewListProps {
  items: string[]
  more?: number
  collapsedLimit?: number
  expanded: boolean
  onToggleExpand: () => void
  showTranslate: boolean
  translateBusy: boolean
  translateDisabled: boolean
  translateLabel: string
  onTranslate: () => void
  classPrefix?: string
}

export function WhatsNewList({
  items,
  more = 0,
  collapsedLimit,
  expanded,
  onToggleExpand,
  showTranslate,
  translateBusy,
  translateDisabled,
  translateLabel,
  onTranslate,
  classPrefix = 'stale-bundle',
}: WhatsNewListProps) {
  const t = useT()
  const isPhone = useSyncExternalStore(subscribePhone, getPhoneSnapshot, () => false)
  const limit = collapsedLimit ?? (isPhone ? PHONE_COLLAPSED_LIMIT : DESKTOP_COLLAPSED_LIMIT)
  const collapsible = items.length > limit
  const collapsed = collapsible && !expanded
  const visibleItems = collapsed ? items.slice(0, limit) : items
  const hiddenCount = collapsed ? items.length - limit + more : 0

  return (
    <>
      {visibleItems.length > 0 && (
        <ul className={`${classPrefix}-list`}>
          {visibleItems.map((line, i) => (
            <li key={i}>{line}</li>
          ))}
          {!collapsed && more > 0 && <li className={`${classPrefix}-more`}>{t('還有 {n} 項', { n: more })}</li>}
        </ul>
      )}
      {(collapsible || showTranslate) && (
        <div className={`${classPrefix}-actions`}>
          {collapsible && (
            <button
              type="button"
              className={`${classPrefix}-expand`}
              aria-expanded={!collapsed}
              onClick={onToggleExpand}
            >
              {collapsed ? t('還有 {n} 項', { n: hiddenCount }) : t('收合')}
            </button>
          )}
          {showTranslate && (
            <button
              type="button"
              className={`${classPrefix}-translate`}
              disabled={translateDisabled}
              aria-busy={translateBusy}
              onClick={onTranslate}
            >
              {translateLabel}
            </button>
          )}
        </div>
      )}
    </>
  )
}
