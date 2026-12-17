import test, { after, afterEach, before } from 'node:test'
import assert from 'node:assert/strict'
import { mount, setupDom, teardownDom, unmountAll } from '../testing/domHarness'
import { resetStoreForTest } from '../store/store'
import type { MuseApiSettings } from '../api/museApi'
import { museChipVisible } from '../lib/museChip'
import { MuseClaudeChip } from './MuseClaudeChip'

afterEach(unmountAll)
before(setupDom)
after(() => {
  resetStoreForTest()
  teardownDom()
})

const base: MuseApiSettings = {
  enabled: true,
  key_file: '~/.config/agents-manager/meta-api-key',
  key_present: true,
  key_error: null,
  auto_stop: false,
  stop_at: '2026-12-16T07:59:00.000Z',
  auto_stop_due: false,
  default_stop_at: '2026-12-16T15:59:00+08:00',
  count_since: '2026-12-17T00:00:00.000Z',
  spent_microusd: 2_500_000,
}

const chipOf = (root: Element) => root.querySelector<HTMLElement>('[data-k=muse-claude-balance]')

test('自動停止關閉（付費）時仍顯示「付費 · 金額」，不顯示倒數，tooltip 寫明計數起點與估算', async () => {
  assert.equal(museChipVisible(base), true)
  const root = await mount(<MuseClaudeChip settings={base} />)
  const chip = chipOf(root)!
  assert.match(chip.textContent ?? '', /付費/)
  assert.match(chip.textContent ?? '', /\$2\.5/)
  assert.doesNotMatch(chip.textContent ?? '', /到期|\dm\b|\dh\b|\dd\b/)
  const title = chip.getAttribute('title') ?? ''
  assert.match(title, /從 .+ 起計/)
  assert.match(title, /估算值/)
})

test('付費模式未設定計數起點時 tooltip 說計入全部用量', async () => {
  const root = await mount(<MuseClaudeChip settings={{ ...base, count_since: null, spent_microusd: 0 }} />)
  assert.match(chipOf(root)?.getAttribute('title') ?? '', /計入全部用量/)
})

test('自動停止開啟時維持倒數行為', async () => {
  const future = new Date(Date.now() + 3 * 86_400_000).toISOString()
  const root = await mount(<MuseClaudeChip settings={{ ...base, auto_stop: true, stop_at: future }} />)
  const text = chipOf(root)?.textContent ?? ''
  assert.doesNotMatch(text, /付費/)
  assert.match(text, /\d+d \d+h|\d+h \d+m|\d+m/)
})

test('Meta API 未啟用時不顯示 chip', async () => {
  assert.equal(museChipVisible({ ...base, enabled: false }), false)
  const root = await mount(<MuseClaudeChip settings={{ ...base, enabled: false }} />)
  assert.equal(chipOf(root), null)
})

test('Muse chip：圖示在左、兩行文字在右，三段各自獨立（不疊在一起）', async () => {
  const root = await mount(<MuseClaudeChip settings={base} />)
  const chip = chipOf(root)!
  assert.ok(chip.classList.contains('muse-chip'))
  const kids = [...chip.children].map((c) => c.className)
  assert.deepEqual(kids, ['kind-glyph muse-claude', 'quota-balance-v muse-chip-lines'])
  const lines = [...chip.querySelector('.muse-chip-lines')!.children].map((c) => c.textContent)
  assert.equal(lines.length, 2)
  assert.match(lines[0] ?? '', /付費/)
  assert.match(lines[1] ?? '', /\$2\.5/)
})

test('Muse chip 倒數狀態：已到期也是兩行，不含 · 分隔', async () => {
  const past = new Date(Date.now() - 60_000).toISOString()
  const root = await mount(<MuseClaudeChip settings={{ ...base, auto_stop: true, stop_at: past }} />)
  const lines = [...chipOf(root)!.querySelector('.muse-chip-lines')!.children].map((c) => c.textContent)
  assert.deepEqual(lines.map((x) => x?.trim()), ['已到期', '$2.50'])
})
