import test, { after, afterEach, before } from 'node:test'
import assert from 'node:assert/strict'
import { act, click, mount, setupDom, teardownDom, typeInto, unmountAll } from '../testing/domHarness'
import { resetStoreForTest, useStore } from '../store/store'
import { rawTransport } from '../api'
import { resetClaudeApiBalanceForTest } from '../hooks/useClaudeApiBalance'
import { mockApi } from '../testing/domHarness'
import { sharedMock } from '../testing/sharedMock'
import { BalanceQuotaChip } from './BalanceQuotaChip'
import { QuotaStrip } from './QuotaStrip'

before(setupDom)
afterEach(async () => {
  await unmountAll()
  resetClaudeApiBalanceForTest()
})
after(async () => {
  resetStoreForTest()
  await teardownDom()
})

const estimate = {
  configured: true,
  anchor: { usd: 98.14, at: '2026-11-02T05:52:10.209Z' },
  spent_usd: 74.85,
  remaining_usd: 23.29,
  estimate: true,
  uncertain_usd: 19.59,
  remaining_floor_usd: 3.7,
  report_through: '2026-11-15T00:00:00.000Z',
  local_since: '2026-11-15T00:00:00.000Z',
  as_of: '2026-11-15T09:30:00.000Z',
}

async function withBalance<T>(balance: unknown, fn: () => Promise<T>): Promise<T> {
  const orig = rawTransport.request.bind(rawTransport)
  rawTransport.request = (async (method: string, path: string, body?: unknown) => {
    if (path === '/claude-api/balance') return balance
    return orig(method as never, path, body)
  }) as typeof rawTransport.request
  try {
    return await fn()
  } finally {
    rawTransport.request = orig
  }
}

const settle = () => act(async () => { await new Promise((r) => setTimeout(r, 30)) })
const chip = () => document.querySelector<HTMLElement>('[data-k="quota-balance"]')

test('估算：顯示 Claude $23.3（不加 ≈，估算只在 tooltip 與 class 標示）；tooltip 標示估算、已確定花費、不確定與最壞餘額、更新時間', async () => {
  useStore.setState({ bots: [] } as never)
  await withBalance(estimate, async () => {
    await mount(<BalanceQuotaChip />)
    await settle()
    assert.ok(chip(), '有設定錨點就畫')
    assert.equal(chip()!.textContent, '$23.3')
    assert.deepEqual([...chip()!.children].map((c) => [c.className, c.textContent]), [['kind-glyph claude', ''], ['quota-balance-v', '$23.3']], '桌機：Claude 星芒圖示（無文字標籤）＋數字')
    assert.equal(chip()!.querySelector('.kind-glyph.claude')?.getAttribute('aria-label'), 'Claude 餘額', '圖示的 aria-label 仍是文字')
    const tip = chip()!.getAttribute('title') ?? ''
    assert.match(tip, /估算/)
    assert.match(tip, /已確定花費/)
    assert.match(tip, /最多 \$19\.59.*最壞情況餘額 \$3\.70/)
    assert.match(tip, /更新於 \d\d:\d\d/)
  })
})

test('Console 讀得到：顯示實際值（Claude 標籤＋金額）', async () => {
  useStore.setState({ bots: [] } as never)
  await withBalance({ ...estimate, console: { status: 'ok', purchased_usd: 20, promotional_usd: 1.5, total_usd: 21.5, promotions: [], fetched_at: '2026-11-15T09:00:00.000Z' } }, async () => {
    await mount(<BalanceQuotaChip />)
    await settle()
    assert.equal(chip()!.textContent, '$21.5')
    assert.match(chip()!.getAttribute('title') ?? '', /Console 實際值/)
  })
})

test('沒設定（沒有錨點、讀不到 Console）：整格不畫', async () => {
  await withBalance({ configured: false }, async () => {
    await mount(<BalanceQuotaChip />)
    await settle()
    assert.equal(chip(), null)
  })
})

test('點一下開校正視窗：顯示距上次校正多久；輸入 Console 餘額送出 PUT balance-anchor；可以到 claude-api bot', async () => {
  useStore.setState({
    bots: [
      { id: 'cli-1', name: 'cli', kind: 'claude', project_id: 'p' },
      { id: 'api-1', name: 'api', kind: 'claude-api', project_id: 'p' },
    ],
    selectedBotId: 'cli-1',
  } as never)
  const puts: unknown[] = []
  let current: Record<string, unknown> = { ...estimate, anchor: { usd: 98.14, at: new Date(Date.now() - 13 * 86_400_000).toISOString() } }
  const orig = rawTransport.request.bind(rawTransport)
  rawTransport.request = (async (method: string, path: string, body?: unknown) => {
    if (path === '/claude-api/balance-anchor' && method === 'PUT') {
      puts.push(body)
      current = { ...current, anchor: { usd: (body as { usd: number }).usd, at: new Date().toISOString() }, remaining_usd: (body as { usd: number }).usd }
      return { ok: true }
    }
    if (path === '/claude-api/balance') return current
    return orig(method as never, path, body)
  }) as typeof rawTransport.request
  try {
    await mount(<BalanceQuotaChip />)
    await settle()
    assert.equal(chip()!.tagName, 'BUTTON')
    assert.equal(document.querySelector('[data-k="api-balances-dialog"]'), null, '點之前沒有視窗')
    await click(chip()!)
    assert.match(document.querySelector('[data-k="api-balances-anthropic"]')?.textContent ?? '', /\$23\.29/, '視窗標題列顯示目前估算餘額')
    const input = document.querySelector<HTMLInputElement>('[data-k="api-balances-anthropic-input"]')!
    const save = document.querySelector<HTMLButtonElement>('[data-k="api-balances-anthropic-save"]')!
    assert.equal(save.disabled, true, '沒填數字不能送')
    await typeInto(input, '65.67')
    await click(save)
    await settle()
    assert.deepEqual(puts, [{ usd: 65.67 }], '送出 Console 目前餘額當新錨點')
    assert.equal(document.querySelector('[data-k="api-balances-dialog"]'), null, '校正完關視窗')
    assert.equal(chip()!.textContent, '$65.7', '重讀後顯示新數字')
    await click(chip()!)
    await click(document.querySelector<HTMLButtonElement>('[data-k="goto-api-bot"]')!)
    assert.equal(useStore.getState().selectedBotId, 'api-1')
  } finally {
    rawTransport.request = orig
  }
})

test('手機：縮成短格式 $23.3', async () => {
  useStore.setState({ bots: [] } as never)
  const origMatch = window.matchMedia
  window.matchMedia = ((q: string) => ({ matches: q.includes('max-width: 640px'), media: q, addEventListener() {}, removeEventListener() {} })) as unknown as typeof window.matchMedia
  try {
    await withBalance(estimate, async () => {
      await mount(<BalanceQuotaChip />)
      await settle()
      assert.equal(chip()!.textContent, '$23.3')
      assert.ok(chip()!.querySelector('.kind-glyph.claude svg'), '手機寬也有圖示')
      assert.equal(chip()!.querySelector('.quota-balance-k'), null, '手機沒有文字標籤')
    })
  } finally {
    window.matchMedia = origMatch
  }
})

test('版面：膠囊在「API 餘額」群組裡，群組是額度列（.quota-strip）的子項、不在會被收合裁切的 .quota-open 裡，也不是 absolute 疊在量表上', async () => {
  mockApi(sharedMock)
  await useStore.getState().refreshState()
  await useStore.getState().loadQuota()
  await withBalance(estimate, async () => {
    await mount(<QuotaStrip />)
    await settle()
    await settle()
    const c = chip()
    assert.ok(c, '額度列要畫出膠囊')
    const g = c.closest<HTMLElement>('[data-k="quota-api-group"]')
    assert.ok(g, '在 API 餘額群組裡')
    assert.equal(g!.parentElement?.classList.contains('quota-strip'), true, '群組是 .quota-strip 的子項，fit 量測會扣掉它的寬度')
    assert.equal(c.closest('.quota-open'), null, '不在會被收合裁切的 .quota-open 裡')
    assert.notEqual(c.style.position, 'absolute')
    assert.ok(g!.parentElement!.querySelector('.quota-hp'), '跟量表同一列')
  })
})

test('樣式：膠囊 CSS 不用 absolute／fixed 定位，也不是會被壓縮的 flex 項目', async () => {
  const { readFileSync } = await import('node:fs')
  const css = readFileSync(new URL('./balanceQuotaChip.css', import.meta.url), 'utf8')
  assert.doesNotMatch(css, /position\s*:\s*(absolute|fixed)/)
  assert.match(css, /\.quota-balance\s*\{[^}]*flex:\s*none/)
  assert.match(css, /\.quota-balance\s*\{[^}]*flex-direction:\s*column/, '桌機兩行堆疊')
})

test('估算成負數：膠囊顯示「需校正」而不是負的金額，視窗說明原因；tooltip 沒有 markdown 星號', async () => {
  useStore.setState({ bots: [] } as never)
  await withBalance({ ...estimate, remaining_usd: -2.12, remaining_floor_usd: -2.77, spent_usd: 100.2575 }, async () => {
    await mount(<BalanceQuotaChip />)
    await settle()
    assert.equal(chip()!.textContent, '需校正')
    assert.ok(chip()!.classList.contains('warn'))
    const tip = chip()!.getAttribute('title') ?? ''
    assert.match(tip, /錨點已過舊/)
    assert.doesNotMatch(tip, /-\$?2\.12|\*\*/)
    await click(chip()!)
    assert.equal(document.querySelector('[data-k="api-balances-anthropic"] .api-balances-now')?.textContent, '需校正', '負數估算在標題列顯示需校正')
    assert.doesNotMatch(document.querySelector('[data-k="api-balances-dialog"]')?.textContent ?? '', /\*\*/, '視窗文字沒有未渲染的 markdown')
  })
})
