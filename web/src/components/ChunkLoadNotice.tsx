import { useSyncExternalStore } from 'react'
import { createPortal } from 'react-dom'
import { useT } from '../lib/i18n'
import { shownStaleBundle, subscribeStaleBundle } from '../lib/staleBundle'
import './chunkLoadNotice.css'

export function ChunkLoadNotice({ inline = false, onClose }: { inline?: boolean; onClose?: () => void }) {
  const t = useT()
  const bannerShown = useSyncExternalStore(subscribeStaleBundle, shownStaleBundle, shownStaleBundle) !== null
  if (inline && bannerShown) return null
  const body = bannerShown ? (
    t('這個區塊沒有載入')
  ) : (
    <>
      {t('介面已更新或元件載入失敗，請重新整理頁面')}{' '}
      <button type="button" className="btn" onClick={() => window.location.reload()}>
        {t('重新整理')}
      </button>
    </>
  )
  if (inline) return <p className="md-plain-note">{body}</p>
  const notice = (
    <div className={`chunk-load-notice${onClose ? ' floating' : ''}`} role="alert">
      <span>{body}</span>
      {onClose ? (
        <button type="button" className="btn" onClick={onClose}>
          {t('關閉')}
        </button>
      ) : null}
    </div>
  )
  return onClose ? createPortal(notice, document.body) : notice
}
