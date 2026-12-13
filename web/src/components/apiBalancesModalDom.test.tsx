import test, { after, afterEach, before } from 'node:test'
import assert from 'node:assert/strict'
import { act, click, mount, setupDom, teardownDom, typeInto, unmountAll } from '../testing/domHarness'
import { resetStoreForTest, useStore } from '../store/store'
import { rawTransport } from '../api'
import { resetClaudeApiBalanceForTest } from '../hooks/useClaudeApiBalance'
import { resetOpenAiApiBalanceForTest } from '../hooks/useOpenAiApiBalance'
import { resetGeminiApiBalanceForTest } from '../hooks/useGeminiApiBalance'
import { BalanceQuotaChip } from './BalanceQuotaChip'
import { OpenAiBalanceChip } from './OpenAiBalanceChip'
import { GeminiBalanceChip } from './GeminiBalanceChip'

before(() => {
  resetClaudeApiBalanceForTest()
  resetOpenAiApiBalanceForTest()
  resetGeminiApiBalanceForTest()
  return setupDom()
})
afterEach(async () => {
  await unmountAll()
  resetClaudeApiBalanceForTest()
  resetOpenAiApiBalanceForTest()
  resetGeminiApiBalanceForTest()
})
after(async () => {
  resetStoreForTest()
  await teardownDom()
})

const settle = () => act(async () => { await new Promise((r) => setTimeout(r, 30)) })

const claudeAnchored = {
  configured: true,
  anchor: { usd: 98.14, at: '2026-11-02T05:52:10.209Z' },
  spent_usd: 74.85,
  remaining_usd: 16.84,
  estimate: true,
  uncertain_usd: 0,
  remaining_floor_usd: 16.84,
  as_of: '2026-11-19T09:30:00.000Z',
}
const openaiAnchored = {
  enabled: true,
  configured: true,
  anchor: { usd: 100, at: '2026-11-10T00:00:00.000Z' },
  spent_usd: 17,
  remaining_usd: 83,
  uncertain_usd: 0,
  remaining_floor_usd: 83,
  as_of: '2026-11-19T01:00:00.000Z',
}
const geminiAnchored = {
  enabled: true,
  configured: true,
  anchor: { usd: 20, at: '2026-11-10T00:00:00.000Z' },
  spent_usd: 1.58,
  remaining_usd: 18.42,
  uncertain_usd: 0,
  remaining_floor_usd: 18.42,
  uncertain_calls: 0,
  as_of: '2026-11-19T01:00:00.000Z',
}

async function withAllBalances<T>(fn: (puts: { path: string; body: unknown }[]) => Promise<T>): Promise<T> {
  const orig = rawTransport.request.bind(rawTransport)
  const puts: { path: string; body: unknown }[] = []
  rawTransport.request = (async (method: string, path: string, body?: unknown) => {
    if (path === '/claude-api/balance') return claudeAnchored
    if (path === '/openai-api/balance') return openaiAnchored
    if (path === '/gemini-api/balance') return geminiAnchored
    if (method === 'PUT' && path.endsWith('/balance-anchor')) {
      puts.push({ path, body })
      return { ok: true }
    }
    return orig(method as never, path, body)
  }) as typeof rawTransport.request
  try {
    return await fn(puts)
  } finally {
    rawTransport.request = orig
  }
}

const dialog = () => document.querySelector<HTMLElement>('[data-k="api-balances-dialog"]')

test('統一視窗一次列出三家，從任一晶片點開都能校正該家（送出後關窗）', async () => {
  useStore.setState({ bots: [] } as never)
  await withAllBalances(async (puts) => {
    await mount(
      <>
        <BalanceQuotaChip />
        <OpenAiBalanceChip />
        <GeminiBalanceChip />
      </>,
    )
    await settle()
    await click(document.querySelector<HTMLElement>('[data-k="gemini-balance"]')!)
    await settle()
    assert.ok(dialog(), '點 Gemini 晶片開統一視窗')
    assert.ok(document.querySelector('[data-k="api-balances-anthropic"]'), 'Anthropic 段落')
    assert.ok(document.querySelector('[data-k="api-balances-openai"]'), 'OpenAI 段落')
    assert.ok(document.querySelector('[data-k="api-balances-gemini"]'), 'Gemini 段落')
    assert.equal(document.querySelector('[data-k="api-balances-gemini"] .api-balances-now')?.textContent, '$18.42')
    assert.equal(document.activeElement?.getAttribute('data-k'), 'api-balances-gemini-input', '點哪家就聚焦哪家的輸入框')

    await typeInto(document.querySelector<HTMLInputElement>('[data-k="api-balances-gemini-input"]')!, '30')
    await click(document.querySelector<HTMLButtonElement>('[data-k="api-balances-gemini-save"]')!)
    await settle()
    assert.deepEqual(puts, [{ path: '/gemini-api/balance-anchor', body: { usd: 30, at: undefined } }])
    assert.equal(dialog(), null, 'Gemini 校正完關窗')

    await click(document.querySelector<HTMLElement>('[data-k="openai-balance"]')!)
    await settle()
    await typeInto(document.querySelector<HTMLInputElement>('[data-k="api-balances-openai-input"]')!, '25.5')
    await click(document.querySelector<HTMLButtonElement>('[data-k="api-balances-openai-save"]')!)
    await settle()
    assert.equal(dialog(), null, 'OpenAI 校正完關窗')

    await click(document.querySelector<HTMLElement>('[data-k="quota-balance"]')!)
    await settle()
    assert.equal(document.activeElement?.getAttribute('data-k'), 'api-balances-anthropic-input', '點 Claude 晶片聚焦 Anthropic 輸入框')
    await typeInto(document.querySelector<HTMLInputElement>('[data-k="api-balances-anthropic-input"]')!, '65.67')
    await click(document.querySelector<HTMLButtonElement>('[data-k="api-balances-anthropic-save"]')!)
    await settle()
    assert.deepEqual(puts, [
      { path: '/gemini-api/balance-anchor', body: { usd: 30, at: undefined } },
      { path: '/openai-api/balance-anchor', body: { usd: 25.5, at: undefined } },
      { path: '/claude-api/balance-anchor', body: { usd: 65.67 } },
    ])
    assert.equal(dialog(), null, 'Anthropic 校正完關窗')
  })
})

test('統一視窗在 OpenAI 餘額用完時顯示警告與帳單連結', async () => {
  useStore.setState({ bots: [] } as never)
  const orig = rawTransport.request.bind(rawTransport)
  rawTransport.request = (async (method: string, path: string, body?: unknown) => {
    if (path === '/claude-api/balance') return claudeAnchored
    if (path === '/openai-api/balance') return { ...openaiAnchored, credit_exhausted: true, credit_exhausted_since: '2026-12-13T01:02:03.000Z' }
    if (path === '/gemini-api/balance') return { enabled: false, configured: false, as_of: '2026-11-19T01:00:00.000Z' }
    return orig(method as never, path, body)
  }) as typeof rawTransport.request
  try {
    await mount(<OpenAiBalanceChip />)
    await settle()
    await click(document.querySelector<HTMLElement>('[data-k="openai-balance"]')!)
    await settle()
    const note = document.querySelector<HTMLElement>('[data-k="api-balances-openai-exhausted-note"]')
    assert.match(document.querySelector('[data-k="api-balances-openai"]')?.textContent ?? '', /用完/)
    assert.ok(note?.querySelector('a[href="https://platform.openai.com/settings/organization/billing/"]'), '有帳單連結')
    assert.equal(document.querySelector('[data-k="api-balances-gemini"]'), null, '未啟用的 Gemini 不畫段落')
  } finally {
    rawTransport.request = orig
  }
})
