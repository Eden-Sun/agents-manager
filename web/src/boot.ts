import { MOCK_MODE } from './api'
import { getLang, langFromStorageEvent, missingKeys, onEnLoadFailed, onEnRetryByReload, t } from './lib/i18n'
import { applyTheme, loadTheme, themeFromStorageEvent } from './lib/theme'
import { startRouteSync } from './store/routeSync'
import { startShelfPersistence } from './store/shelfPersist'
import { startAttachmentDraftPersistence } from './store/composerAttachmentDrafts'
import { startResetCreditExpiryNotice, startResetCreditsNotice } from './store/resetCreditsNotice'
import { startResetCreditOfferNotice } from './store/resetCreditOffer'
import { reloadLosesWork } from './store/reloadLosesWork'
import { useStore } from './store/store'

let stopRouteSync: (() => void) | undefined
let stopShelf: (() => void) | undefined
let stopAttachmentDrafts: (() => void) | undefined
let stopCredits: (() => void) | undefined
let stopExpiry: (() => void) | undefined
let stopOffer: (() => void) | undefined
let onStorage: ((e: StorageEvent) => void) | undefined

export function startAppServices(): void {
  onEnLoadFailed(() => useStore.getState().notify('error', t('英文介面載入失敗，先用繁體中文；再按一次「English」會重新整理頁面後載入')))
  onEnRetryByReload(() => {
    if (reloadLosesWork({ dialog: false, typedText: false })) useStore.getState().notify('info', t('英文介面要重新整理才載得到；有未送出的內容，先處理後再按一次「English」'))
    else window.location.reload()
  })
  stopShelf = startShelfPersistence()
  stopAttachmentDrafts = startAttachmentDraftPersistence()
  stopRouteSync = startRouteSync()
  stopCredits = startResetCreditsNotice()
  stopExpiry = startResetCreditExpiryNotice()
  stopOffer = startResetCreditOfferNotice()

  applyTheme(loadTheme())
  onStorage = (e: StorageEvent) => {
    themeFromStorageEvent(e.key, e.newValue)
    langFromStorageEvent(e.key, e.newValue)
  }
  window.addEventListener('storage', onStorage)

  if (MOCK_MODE || import.meta.env.DEV) {
    ;(window as unknown as { __amI18n: unknown }).__amI18n = { lang: getLang, missing: missingKeys }
  }
}

if (import.meta.hot) {
  import.meta.hot.accept()
  import.meta.hot.dispose(() => {
    if (onStorage) {
      window.removeEventListener('storage', onStorage)
      onStorage = undefined
    }
    stopRouteSync?.()
    stopShelf?.()
    stopAttachmentDrafts?.()
    stopCredits?.()
    stopExpiry?.()
    stopOffer?.()
  })
}
