import test, { after, afterEach, before } from 'node:test'
import assert from 'node:assert/strict'
import { act, click, mount, setupDom, teardownDom, typeInto, unmountAll } from '../testing/domHarness'
import { resetStoreForTest } from '../store/store'
import { rawTransport } from '../api'
import { resetGeminiApiBalanceForTest } from '../hooks/useGeminiApiBalance'
import { GeminiBalanceChip } from './GeminiBalanceChip'

before(() => {
  resetGeminiApiBalanceForTest()
  return setupDom()
})
afterEach(async () => {
  await unmountAll()
  resetGeminiApiBalanceForTest()
})
after(async () => {
  resetStoreForTest()
  await teardownDom()
})

const settle = () => act(async () => { await new Promise((r) => setTimeout(r, 30)) })
const chip = () => document.querySelector<HTMLElement>('[data-k="gemini-balance"]')

async function withGemini<T>(gemini: unknown, fn: (puts: unknown[]) => Promise<T>): Promise<T> {
  const orig = rawTransport.request.bind(rawTransport)
  const puts: unknown[] = []
  rawTransport.request = (async (method: string, path: string, body?: unknown) => {
    if (path === '/gemini-api/balance') return gemini
    if (path === '/gemini-api/balance-anchor' && method === 'PUT') {
      puts.push(body)
      return { ...gemini as Record<string, unknown>, configured: true, anchor: { usd: (body as { usd: number }).usd, at: '2026-12-13T00:00:00.000Z' }, remaining_usd: (body as { usd: number }).usd }
    }
    return orig(method as never, path, body)
  }) as typeof rawTransport.request
  try {
    return await fn(puts)
  } finally {
    rawTransport.request = orig
  }
}

const anchored = {
  enabled: true,
  configured: true,
  anchor: { usd: 20, at: '2026-11-10T00:00:00.000Z' },
  spent_usd: 1.58,
  remaining_usd: 18.42,
  uncertain_usd: 0,
  remaining_floor_usd: 18.42,
  uncertain_calls: 2,
  as_of: '2026-12-13T01:00:00.000Z',
}

test('Gemini 未啟用：整格不畫', async () => {
  await withGemini({ enabled: false, configured: false, as_of: '2026-12-13T01:00:00.000Z' }, async () => {
    await mount(<GeminiBalanceChip />)
    await settle()
    assert.equal(chip(), null)
  })
})

test('Gemini 啟用但沒有錨點：strip 只畫短的「設定」（完整文字在 aria-label），點開輸入後 PUT 錨點', async () => {
  await withGemini({ enabled: true, configured: false, as_of: '2026-12-13T01:00:00.000Z' }, async (puts) => {
    await mount(<GeminiBalanceChip />)
    await settle()
    assert.equal(chip()?.textContent, '設定')
    assert.equal(chip()?.getAttribute('aria-label'), '設定 Gemini 餘額')
    await click(chip()!)
    await settle()
    const input = document.querySelector<HTMLInputElement>('[data-k="api-balances-gemini-input"]')!
    await typeInto(input, '25')
    const save = document.querySelector<HTMLButtonElement>('[data-k="api-balances-gemini-save"]')!
    assert.equal(save.disabled, false)
    await click(save)
    await settle()
    assert.deepEqual(puts, [{ usd: 25, at: undefined }])
  })
})

test('Gemini 已設定：顯示估算餘額，unknown 呼叫數在 tooltip 與視窗提示', async () => {
  await withGemini(anchored, async () => {
    await mount(<GeminiBalanceChip />)
    await settle()
    assert.match(chip()?.textContent ?? '', /\$18\.4/)
    await click(chip()!)
    await settle()
    assert.match(document.body.textContent ?? '', /花費不明/)
  })
})

test('Gemini 額度用完：顯示警告文字', async () => {
  const exhausted = { ...anchored, credit_exhausted: true, credit_exhausted_since: '2026-12-13T00:30:00.000Z' }
  await withGemini(exhausted, async () => {
    await mount(<GeminiBalanceChip />)
    await settle()
    assert.equal(chip()?.querySelector('.quota-balance-v')?.textContent, '$0.0', '緊湊晶片只顯示短額度')
    assert.match(chip()?.getAttribute('title') ?? '', /Gemini 餘額用完/, '完整用完說明留在 tooltip')
    assert.match(chip()?.className ?? '', /warn/)
  })
})
