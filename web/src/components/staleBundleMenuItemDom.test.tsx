import test, { after, afterEach, before } from 'node:test'
import assert from 'node:assert/strict'
import { readFileSync } from 'node:fs'
import { resolve } from 'node:path'
import { act, click, mount, setupDom, teardownDom, unmountAll } from '../testing/domHarness'
import { resetStoreForTest } from '../store/store'
import { StaleBundleBanner } from './StaleBundleBanner'
import { StaleBundleMenuItem } from './StaleBundleMenuItem'
import { announceStaleBundle, resetStaleBundleForTest } from '../lib/staleBundle'

before(setupDom)
afterEach(async () => {
  await unmountAll()
  resetStaleBundleForTest()
})
after(async () => {
  resetStoreForTest()
  await teardownDom()
})

const item = () => document.querySelector('.stale-bundle-menu-item')

test('橫幅開著時不出現；按 × 後立刻出現，按下重新整理，新 bundle 後消失', async () => {
  let reloads = 0
  await mount(
    <>
      <StaleBundleBanner loaded={null} fetchWhatsNew={() => new Promise<null>(() => {})} />
      <StaleBundleMenuItem onReload={() => (reloads += 1)} />
    </>,
  )
  assert.equal(item(), null)
  await act(() => announceStaleBundle('/assets/index-NEW.js'))
  assert.ok(document.querySelector('.stale-bundle-banner'))
  assert.equal(item(), null)

  await click(document.querySelector('.stale-bundle-dismiss')!)
  assert.equal(document.querySelector('.stale-bundle-banner'), null)
  assert.equal(item()!.textContent, 'AG Man 有新版本↻ 重新整理')
  await click(item()!)
  assert.equal(reloads, 1)

  await act(() => resetStaleBundleForTest())
  assert.equal(item(), null)
})

test('手機觸控高度至少 44px', () => {
  const css = readFileSync(resolve(import.meta.dirname, 'staleBundleMenuItem.css'), 'utf8')
  const phone = css.slice(css.indexOf('@media (width <= 640px)'))
  assert.match(phone, /\.stale-bundle-menu-item \{[^}]*min-height: 44px;/)
})
