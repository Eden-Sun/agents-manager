import test, { after, afterEach, before } from 'node:test'
import assert from 'node:assert/strict'
import { readFileSync } from 'node:fs'
import { resolve } from 'node:path'
import { act, click, fakeApi, mount, settle, setupDom, teardownDom, unmountAll } from '../testing/domHarness'
import { setLangOverride } from '../lib/i18n'
import { resetStoreForTest, useStore } from '../store/store'
import { RecommendChip } from './RecommendChip'

before(async () => {
  await setupDom()
})

afterEach(async () => {
  await unmountAll()
  setLangOverride(null)
  resetStoreForTest()
})

after(async () => {
  resetStoreForTest()
  await teardownDom()
})

const samplePreview = {
  has_rules: true,
  small: [
    { bot_id: 'b1', name: 'son-M-clau-2', key: 'claude:cc0', pool: 'main', model: 'claude-sonnet-5-6', state: 'idle', class: 'first', left_pct: 57, hours_to_reset: 89, score: 0.64, rank: 1 },
    { bot_id: 'b2', name: 'neo-M-agy-5', key: 'agy:ag0', pool: 'main', model: 'gemini-4-neon-medium', state: 'idle', class: 'normal', left_pct: 82, hours_to_reset: 4.5, score: 18.22, rank: 2 },
    { bot_id: 'b3', name: 'son-M-clau-1', key: 'claude:cc0', pool: 'main', model: 'claude-sonnet-5-6', state: 'busy', class: 'first', left_pct: 57, hours_to_reset: 89, score: 0.64, rank: 3 },
    { bot_id: 'b4', name: 'opu-clau-1', key: 'claude:cc1', pool: 'main', model: 'claude-opus-5-6', state: 'idle', drop: 'under_reserve' },
    { bot_id: 'b5', name: 'sol-M-code-1', key: 'codex:co0', pool: 'main', model: 'codex-sol-1', state: 'stopped', drop: 'disabled' },
  ],
  hard: [],
}

test('hidden when has_rules is false/omitted, no rank 1 winner, all dropped, or API errors', async () => {
  useStore.setState({ selectedProjectId: 'proj-1' } as never)
  fakeApi(() => ({ has_rules: false, small: samplePreview.small, hard: [] }))
  await mount(<RecommendChip />)
  await settle()
  assert.equal(document.querySelector('[data-k="recommend-chip"]'), null)
  assert.equal(document.body.textContent, '')

  await unmountAll()
  useStore.setState({ selectedProjectId: 'proj-1' } as never)
  fakeApi(() => ({ small: samplePreview.small, hard: [] }))
  await mount(<RecommendChip />)
  await settle()
  assert.equal(document.querySelector('[data-k="recommend-chip"]'), null)

  await unmountAll()
  useStore.setState({ selectedProjectId: 'proj-1' } as never)
  fakeApi(() => ({ has_rules: true, small: [{ bot_id: 'b4', name: 'opu-clau-1', key: 'claude:cc1', pool: 'main', drop: 'never' }], hard: [] }))
  await mount(<RecommendChip />)
  await settle()
  assert.equal(document.querySelector('[data-k="recommend-chip"]'), null)

  await unmountAll()
  useStore.setState({ selectedProjectId: 'proj-1' } as never)
  fakeApi(() => ({ has_rules: true, small: [{ bot_id: 'b1', name: 'son-M-clau-2', key: 'claude:cc0', pool: 'main', state: 'idle', rank: 2 }], hard: [] }))
  await mount(<RecommendChip />)
  await settle()
  assert.equal(document.querySelector('[data-k="recommend-chip"]'), null)

  await unmountAll()
  useStore.setState({ selectedProjectId: 'proj-1' } as never)
  fakeApi(() => {
    throw new Error('404')
  })
  await mount(<RecommendChip />)
  await settle()
  assert.equal(document.querySelector('[data-k="recommend-chip"]'), null)
})

test('collapsed chip text, 44px phone hit target CSS, and expand/collapse interactions', async () => {
  const requests = fakeApi(() => samplePreview)
  useStore.setState({ selectedProjectId: 'proj-1' } as never)
  const css = readFileSync(resolve(import.meta.dirname, './recommendChip.css'), 'utf8')
  assert.ok(/@media\s*\(width\s*<=\s*640px\)\s*\{[\s\S]*\.recommend-chip\s*\{[\s\S]*min-height:\s*44px;/.test(css))

  await mount(<RecommendChip />)
  await settle()
  assert.ok(requests.some((r) => r.path.endsWith('/executor-rules/preview?project_id=proj-1')))

  const chip = document.querySelector<HTMLButtonElement>('[data-k="recommend-chip"]')!
  assert.ok(chip)
  assert.equal(chip.getAttribute('aria-expanded'), 'false')
  assert.match(chip.textContent ?? '', /★.*推薦：.*son-M-clau-2.*閒置.*▾/)

  await click(chip)
  await settle()
  assert.equal(chip.getAttribute('aria-expanded'), 'true')
  const pop = document.querySelector('[data-k="recommend-pop"]')!
  assert.ok(pop)
  const text = pop.textContent ?? ''
  assert.match(text, /現在推薦：son-M-clau-2（Sonnet · cc0）/)
  assert.match(text, /為什麼是它/)
  assert.match(text, /現在閒置，可以馬上接/)
  assert.match(text, /帳號 cc0 設為「優先用」/)
  assert.match(text, /7 天額度還剩 57%，3 天 17 小時後重置/)
  assert.match(text, /其他候選/)
  assert.match(text, /neo-M-agy-5（Neon · ag0）/)
  assert.match(text, /閒置；帳號設為「正常用」/)
  assert.match(text, /son-M-clau-1（Sonnet · cc0）/)
  assert.match(text, /忙碌中，同帳號有閒置的先用/)
  assert.match(text, /沒列入/)
  assert.match(text, /opu-clau-1：低於保留量/)
  assert.match(text, /sol-M-code-1：已停用派工/)
  assert.match(text, /試跑中：這只是規則的建議，實際派給誰不受影響。/)

  await act(async () => {
    document.body.dispatchEvent(new MouseEvent('mousedown', { bubbles: true }))
  })
  await settle()
  assert.equal(document.querySelector('[data-k="recommend-pop"]'), null, 'outside click closes panel')

  await click(chip)
  await settle()
  assert.ok(document.querySelector('[data-k="recommend-pop"]'))
  await act(async () => {
    document.dispatchEvent(new KeyboardEvent('keydown', { key: 'Escape', bubbles: true }))
  })
  await settle()
  assert.equal(document.querySelector('[data-k="recommend-pop"]'), null, 'Escape closes panel')

  await click(chip)
  await settle()
  assert.ok(document.querySelector('[data-k="recommend-pop"]'))
  await click(chip)
  await settle()
  assert.equal(document.querySelector('[data-k="recommend-pop"]'), null, 'clicking chip again closes panel')
})

test('renders near_reset bullet and English locale copy', async () => {
  setLangOverride('en')
  useStore.setState({ selectedProjectId: 'proj-1' } as never)
  fakeApi(() => ({
    has_rules: true,
    small: [
      { bot_id: 'b1', name: 'son-M-clau-2', key: 'claude:cc1', pool: 'main', model: 'claude-sonnet-5-6', state: 'idle', class: 'first', near_reset: true, left_pct: 18, hours_to_reset: 7.5, score: 2.4, rank: 1 },
      { bot_id: 'b2', name: 'neo-M-agy-5', key: 'agy:ag0', pool: 'main', model: 'gemini-4-neon-medium', state: 'idle', class: 'normal', rank: 2 },
      { bot_id: 'b3', name: 'opu-clau-1', key: 'claude:cc0', pool: 'main', drop: 'model_denied' },
    ],
    hard: [],
  }))

  await mount(<RecommendChip />)
  await settle()

  const chip = document.querySelector<HTMLButtonElement>('[data-k="recommend-chip"]')!
  assert.match(chip.textContent ?? '', /★.*Recommended: .*son-M-clau-2.*Idle/)

  await click(chip)
  await settle()
  const text = document.querySelector('[data-k="recommend-pop"]')?.textContent ?? ''
  assert.match(text, /Recommended now: son-M-clau-2 \(Sonnet · cc1\)/)
  assert.match(text, /Why this one/)
  assert.match(text, /Idle now, ready to take work/)
  assert.match(text, /Account cc1 resets soon, used first/)
  assert.match(text, /7-day quota 18% left, resets in 7 h 30 min/)
  assert.match(text, /Other candidates/)
  assert.match(text, /Idle; Account is set to "Use normally"/)
  assert.match(text, /Excluded/)
  assert.match(text, /opu-clau-1: Model excluded/)
  assert.match(text, /Trial run: this is only a rule suggestion; real assignment is unchanged\./)
})
