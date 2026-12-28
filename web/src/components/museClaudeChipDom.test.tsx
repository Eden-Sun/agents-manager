import test, { after, afterEach, before } from 'node:test'
import assert from 'node:assert/strict'
import { click, mount, setupDom, teardownDom, unmountAll } from '../testing/domHarness'
import { resetStoreForTest } from '../store/store'
import type { MuseApiSettings } from '../api/museApi'
import { museChipVisible, resetMuseApiSettingsForTest } from '../lib/museChip'
import { MuseClaudeChip } from './MuseClaudeChip'

afterEach(unmountAll)
before(setupDom)
after(() => {
  resetMuseApiSettingsForTest()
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
const chipAmount = (chip: HTMLElement) => chip.querySelector('.quota-balance-v')?.textContent

test('付費時 chip 只顯示金額（格子內不寫已用），是一般文字不是按鈕，tooltip 寫計數起點、定價與估算', async () => {
  assert.equal(museChipVisible(base), true)
  const root = await mount(<MuseClaudeChip settings={base} />)
  const chip = chipOf(root)!
  assert.equal(chip.tagName, 'SPAN')
  assert.equal(chipAmount(chip), '$2.50')
  assert.doesNotMatch(chip.textContent ?? '', /已用/, '格子文字不寫已用（只留在 tooltip 與選單列）')
  assert.doesNotMatch(chip.textContent ?? '', /付費|到期|\dm\b|\dh\b|\dd\b/)
  const title = chip.getAttribute('title') ?? ''
  assert.match(title, /已用金額/)
  assert.match(title, /從 .+ 起計/)
  assert.match(title, /0\.07/)
  assert.match(title, /估算值/)
  assert.equal(chip.getAttribute('aria-label'), title)
})

test('付費模式未設定計數起點時 tooltip 說計入全部用量', async () => {
  const root = await mount(<MuseClaudeChip settings={{ ...base, count_since: null, spent_microusd: 0 }} />)
  assert.match(chipOf(root)?.getAttribute('title') ?? '', /計入全部用量/)
})

test('免費期進行中 chip 只顯示金額，不倒數；tooltip 說自動停止時間與實際帳單 $0', async () => {
  const future = new Date(Date.now() + 3 * 86_400_000).toISOString()
  const root = await mount(<MuseClaudeChip settings={{ ...base, auto_stop: true, stop_at: future }} />)
  const chip = chipOf(root)!
  assert.equal(chip.tagName, 'SPAN')
  assert.equal(chipAmount(chip), '$2.50')
  assert.doesNotMatch(chip.textContent ?? '', /付費|到期|\dm\b|\dh\b|\dd\b/)
  const title = chip.getAttribute('title') ?? ''
  assert.match(title, /Muse API bot 會在 .+ 自動停止/)
  assert.match(title, /實際帳單 \$0/)
  assert.match(title, /0\.07/)
  assert.doesNotMatch(title, /到期/)
})

test('Meta API 未啟用時不顯示 chip', async () => {
  assert.equal(museChipVisible({ ...base, enabled: false }), false)
  const root = await mount(<MuseClaudeChip settings={{ ...base, enabled: false }} />)
  assert.equal(chipOf(root), null)
})

test('設定隱藏頂部額度列小卡時，chip 與 cell（含已自動停止狀態）隱藏但選單內的 row 仍顯示', async () => {
  const hidden = { ...base, hide_quota_chip: true }
  const hiddenDue = { ...base, auto_stop: true, auto_stop_due: true, hide_quota_chip: true }
  assert.equal(museChipVisible(hidden, 'chip'), false)
  assert.equal(museChipVisible(hidden, 'cell'), false)
  assert.equal(museChipVisible(hiddenDue, 'chip'), false)
  assert.equal(museChipVisible(hiddenDue, 'cell'), false)
  assert.equal(museChipVisible(hidden, 'row'), true)
  assert.equal(museChipVisible(hiddenDue, 'row'), true)
  const chipRoot = await mount(<MuseClaudeChip settings={hiddenDue} />)
  assert.equal(chipOf(chipRoot), null)
  const cellRoot = await mount(<MuseClaudeChip variant="cell" settings={hiddenDue} />)
  assert.equal(chipOf(cellRoot), null)
  const rowRoot = await mount(<MuseClaudeChip variant="row" settings={hiddenDue} />)
  assert.ok(rowRoot.querySelector('[data-k="muse-claude-row"]'))
})

test('Muse chip：圖示在左、金額在右，單行不疊字', async () => {
  const root = await mount(<MuseClaudeChip settings={base} />)
  const chip = chipOf(root)!
  const kids = [...chip.children].map((c) => c.className)
  assert.deepEqual(kids, ['kind-glyph muse-claude', 'quota-balance-v'])
  assert.equal(chipAmount(chip), '$2.50')
})

test('已自動停止時 chip 本身是一般文字（金額加強調色）：整群按鈕點開明細，明細列才可點改付費', async () => {
  const sent: unknown[] = []
  const realFetch = globalThis.fetch
  globalThis.fetch = (async (url: string | URL | Request, init?: RequestInit) => {
    if (String(url).endsWith('/muse-api/settings') && init?.method === 'PUT') sent.push(JSON.parse(String(init.body)))
    return new Response(JSON.stringify({ ...base, auto_stop: false }), { status: 200, headers: { 'content-type': 'application/json' } })
  }) as typeof fetch
  try {
    const past = new Date(Date.now() - 60_000).toISOString()
    const stoppedSettings = { ...base, auto_stop: true, stop_at: past }
    const root = await mount(<MuseClaudeChip settings={stoppedSettings} />)
    const chip = chipOf(root)!
    assert.equal(chip.tagName, 'SPAN', '格子本身不再是按鈕，避免按鈕包按鈕')
    assert.ok(chip.classList.contains('muse-stopped'), '已自動停止的金額加強調色 class')
    assert.equal(chipAmount(chip), '$2.50')
    const title = chip.getAttribute('title') ?? ''
    assert.match(title, /Muse API bot 已自動停止，點一下可改成付費/)
    assert.doesNotMatch(title, /到期/)
    assert.equal(chip.getAttribute('aria-label'), title)
    await unmountAll()
    const sheetRoot = await mount(<MuseClaudeChip variant="row" stoppedAction settings={stoppedSettings} />)
    const chipRow = sheetRoot.querySelector<HTMLElement>('[data-k=muse-claude-row]')!
    assert.equal(chipRow.tagName, 'BUTTON', '明細列已自動停止時是可點按鈕')
    assert.equal(chipRow.querySelector('.quota-pop-balance-v')?.textContent, '已用 · $2.50')
    assert.equal(chipRow.querySelector('.gopaid-tag')?.textContent, '改成付費')
    const press = async (label: string) => {
      const b = [...document.querySelectorAll<HTMLButtonElement>('[role=dialog] button, [role=alertdialog] button')].find((x) => x.textContent?.trim() === label)
      assert.ok(b, label)
      await click(b)
    }
    await click(chipRow)
    assert.match(document.body.textContent ?? '', /由 Meta 計費/)
    await press('取消')
    assert.deepEqual(sent, [])
    await click(chipRow)
    await press('改成付費')
    assert.deepEqual(sent, [{ auto_stop: false, reset_count: true }])
  } finally {
    globalThis.fetch = realFetch
  }
})

test('尚無讀數時金額顯示 —，tooltip 說明沒有讀數', async () => {
  const root = await mount(<MuseClaudeChip settings={{ ...base, spent_microusd: null }} />)
  const chip = chipOf(root)!
  assert.equal(chipAmount(chip), '—')
  assert.match(chip.getAttribute('title') ?? '', /尚無用量讀數/)
})

test('額度選單列（付費）顯示「已用 · 金額」，是一般文字', async () => {
  const root = await mount(<MuseClaudeChip variant="row" settings={base} />)
  const row = root.querySelector<HTMLElement>('[data-k=muse-claude-row]')!
  assert.equal(row.tagName, 'SPAN')
  assert.equal(row.querySelector('.quota-pop-balance-v')?.textContent, '已用 · $2.50')
})

test('額度選單列（已自動停止）仍是一般文字，顯示「已用 · 金額」', async () => {
  const past = new Date(Date.now() - 60_000).toISOString()
  const root = await mount(<MuseClaudeChip variant="row" settings={{ ...base, auto_stop: true, stop_at: past }} />)
  const row = root.querySelector<HTMLElement>('[data-k=muse-claude-row]')!
  assert.equal(row.tagName, 'SPAN')
  assert.equal(row.querySelector('.quota-pop-balance-v')?.textContent, '已用 · $2.50')
})

const stopTitle = async (stopAt: number) => {
  const root = await mount(<MuseClaudeChip settings={{ ...base, auto_stop: true, stop_at: new Date(stopAt).toISOString() }} />)
  return chipOf(root)!.getAttribute('title')!.split('\n')[1]
}

test('自動停止不是今天時帶日期，是今天只寫時間', async () => {
  assert.match(await stopTitle(Date.now() + 3 * 86_400_000), /會在 \d{1,2}\/\d{1,2}.+\d{2}:\d{2} 自動停止/)
  await unmountAll()
  assert.doesNotMatch(await stopTitle(Date.now() + 1), /\d\/\d/)
})

test('已自動停止：面板列不能點，tooltip 不叫人點', async () => {
  const root = await mount(<MuseClaudeChip variant="row" settings={{ ...base, auto_stop: true, stop_at: new Date(Date.now() - 1000).toISOString() }} />)
  const title = root.querySelector('[data-k=muse-claude-row]')!.getAttribute('title')!
  assert.match(title, /已自動停止/)
  assert.doesNotMatch(title, /點一下|改成付費/)
})
