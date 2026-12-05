import test from 'node:test'
import assert from 'node:assert/strict'
import { isStandalone, pageTitle } from './pageTitle'

test('pageTitle：瀏覽器分頁照舊帶目前畫面名，standalone（主畫面 PWA）不帶，避免 iOS 通知的「from」誤認成某顆 bot', () => {
  assert.equal(pageTitle({ base: 'Agents Manager', total: 72, screen: 'lead', standalone: false }), '(72) lead · Agents Manager')
  assert.equal(pageTitle({ base: 'Agents Manager', total: 72, screen: 'lead', standalone: true }), '(72) Agents Manager')
  assert.equal(pageTitle({ base: 'Agents Manager', total: 0, screen: 'lead', standalone: true }), 'Agents Manager')
  assert.equal(pageTitle({ base: 'Agents Manager', total: 0, screen: '', standalone: false }), 'Agents Manager')
  assert.equal(pageTitle({ base: 'Agents Manager', total: 120, screen: '', standalone: false }), '(99+) Agents Manager')
})

test('isStandalone：display-mode standalone 或 iOS 的 navigator.standalone 都算', () => {
  assert.equal(isStandalone({ matchMedia: (q) => ({ matches: q.includes('standalone') }) }), true)
  assert.equal(isStandalone({ matchMedia: () => ({ matches: false }), navigator: { standalone: true } as unknown as Navigator }), true)
  assert.equal(isStandalone({ matchMedia: () => ({ matches: false }) }), false)
  assert.equal(isStandalone({}), false)
})
