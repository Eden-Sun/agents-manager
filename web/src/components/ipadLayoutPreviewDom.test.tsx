import test, { after, afterEach, before } from 'node:test'
import assert from 'node:assert/strict'
import { readFileSync } from 'node:fs'
import { click, mount, setupDom, teardownDom, unmountAll } from '../testing/domHarness'
import { ImageShelf } from './ImageShelf'
import { MobilePreview } from './MobilePreview'
import {
  previewHeightCapFor,
  previewScaleFor,
  resetMobilePreviewForTest,
  setMobilePreviewDevice,
  setMobilePreviewOpen,
  useMobilePreviewDevice,
} from '../store/mobilePreview'
import { TABLET_QUERY } from '../hooks/useMediaQuery'

let realMatchMedia: typeof window.matchMedia
let mockWidth = 1600

function installMatchMedia(width: number) {
  mockWidth = width
  window.matchMedia = ((query: string) => {
    const matches = (() => {
      if (query === TABLET_QUERY) return mockWidth >= 641 && mockWidth <= 1366
      const maxM = query.match(/max-width:\s*(\d+)px/)
      const minM = query.match(/min-width:\s*(\d+)px/)
      const okMax = maxM ? mockWidth <= Number(maxM[1]) : true
      const okMin = minM ? mockWidth >= Number(minM[1]) : true
      return okMax && okMin
    })()
    return {
      matches,
      media: query,
      onchange: null,
      addEventListener() {},
      removeEventListener() {},
      addListener() {},
      removeListener() {},
      dispatchEvent() { return false },
    } as MediaQueryList
  }) as typeof window.matchMedia
}

before(async () => {
  await setupDom()
  realMatchMedia = window.matchMedia
})

afterEach(async () => {
  await unmountAll()
  localStorage.clear()
  resetMobilePreviewForTest()
  installMatchMedia(1600)
})

after(async () => {
  window.matchMedia = realMatchMedia
  await teardownDom()
})

test('平板寬度（834px／1194px）與空的桌面（1600px）File shelf 都預設收合', async () => {
  installMatchMedia(834)
  await mount(<ImageShelf />)
  assert.equal(document.querySelector('.shelf.open'), null, 'iPad 直向預設收合')
  assert.ok(document.querySelector('.shelf-handle'))

  await unmountAll()
  installMatchMedia(1194)
  await mount(<ImageShelf />)
  assert.equal(document.querySelector('.shelf.open'), null, 'iPad 橫向預設收合')

  await unmountAll()
  installMatchMedia(1600)
  await mount(<ImageShelf />)
  assert.equal(document.querySelector('.shelf.open'), null, '空的桌面預設收合')
})

test('右側預覽可切換 iPad 直向／橫向並記住於 localStorage，縮放比例依寬度自動算', async () => {
  installMatchMedia(1600)
  setMobilePreviewOpen(true)
  setMobilePreviewDevice('phone')
  await mount(<MobilePreview />)

  const aside = () => document.querySelector<HTMLElement>('.mobile-preview')!
  const toggle = document.querySelector<HTMLButtonElement>(".mp-keyboard-toggle")!
  assert.equal(toggle.getAttribute("aria-pressed"), "false")
  assert.equal(toggle.getAttribute("aria-label"), "顯示鍵盤")
  await click(toggle)
  assert.equal(localStorage.getItem("am.mobilePreview.keyboard"), null)
  assert.equal(document.querySelector(".mp-frame")?.getAttribute("data-keyboard"), "show")
  assert.equal(aside().dataset.device, 'phone')

  const buttons = [...document.querySelectorAll<HTMLButtonElement>('.mp-dev-btn')]
  assert.equal(buttons.length, 3)

  await click(buttons[1])
  assert.equal(aside().dataset.device, 'ipad-portrait')
  assert.equal(localStorage.getItem('am.mobilePreview.device'), 'ipad-portrait')
  assert.equal(document.querySelector<HTMLIFrameElement>('.mp-frame')!.style.width, '834px')
  assert.equal(document.querySelector<HTMLIFrameElement>('.mp-frame')!.style.height, '1194px')

  await click(buttons[2])
  assert.equal(aside().dataset.device, 'ipad-landscape')
  assert.equal(localStorage.getItem('am.mobilePreview.device'), 'ipad-landscape')
  assert.equal(document.querySelector<HTMLIFrameElement>('.mp-frame')!.style.width, '1194px')
  assert.equal(document.querySelector<HTMLIFrameElement>('.mp-frame')!.style.height, '834px')

  await unmountAll()
  resetMobilePreviewForTest()
  setMobilePreviewOpen(true)
  await mount(<MobilePreview />)
  assert.equal(aside().dataset.device, 'ipad-landscape', '重新掛載後保留上次選的裝置')
  assert.ok(previewScaleFor('ipad-portrait', 380, 520) < 0.5)
  assert.ok(previewScaleFor('ipad-landscape', 380, 520) <= 380 / 1194 + 0.002)
  assert.equal(typeof useMobilePreviewDevice, 'function')
})

test('iPad 預覽放大：寬度上限 0.75、高度上限 72% 並替 shelf 保留空間，手機不變', () => {
  assert.equal(previewScaleFor('ipad-portrait', 5000), 0.75)
  assert.equal(previewScaleFor('ipad-landscape', 5000), 0.75)
  assert.equal(previewScaleFor('ipad-landscape', 624, 777), Math.round((624 / 1194) * 1000) / 1000)
  assert.equal(previewScaleFor('ipad-portrait', 624, 777), Math.round((777 / 1194) * 1000) / 1000)
  assert.equal(previewHeightCapFor('ipad-portrait', 1080), 1080 * 0.72)
  assert.equal(previewHeightCapFor('ipad-landscape', 800), 510)
  assert.equal(previewHeightCapFor('phone', 1000), 560)
  const css = readFileSync(new URL('./mobilePreview.css', import.meta.url), 'utf8')
  assert.match(css, /data-device\^='ipad'\]\) \.app \{\s*grid-template-rows: minmax\(200px, 1fr\) auto;\s*grid-template-columns: [^;]*clamp\(360px, 38vw, 640px\);/)
  const colCss = readFileSync(new URL('./previewColumn.css', import.meta.url), 'utf8')
  assert.match(colCss, /:has\(\.mobile-preview\[data-device\^='ipad'\]\) \.app \{\s*grid-template-columns: [^;]*clamp\(360px, 38vw, 640px\) auto;/)
})

test('平板與桌機 toast 貼在輸入列上方、左緣跟著對話欄，不遮住 sidebar 與輸入框', () => {
  const css = readFileSync(new URL('../styles.css', import.meta.url), 'utf8')
  assert.match(css, /(?:^|\n)\.notices\s*\{[^}]*bottom:\s*calc\(var\(--composer-chrome-h[^}]*left:\s*calc\(var\(--composer-left, var\(--sidebar-col\)\)\s*\+\s*12px\)/)
})
