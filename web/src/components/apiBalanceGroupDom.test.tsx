import test, { after, afterEach, before } from 'node:test'
import assert from 'node:assert/strict'
import { click, mount, setupDom, teardownDom, unmountAll, until } from '../testing/domHarness'
import { resetStoreForTest, useStore } from '../store/store'
import { rawTransport } from '../api'
import { quotaKey } from '../api/types'
import { resetClaudeApiBalanceForTest } from '../hooks/useClaudeApiBalance'
import { reloadOpenAiApiBalance, resetOpenAiApiBalanceForTest } from '../hooks/useOpenAiApiBalance'
import { resetGeminiApiBalanceForTest } from '../hooks/useGeminiApiBalance'
import { publishMuseApiSettings, resetMuseApiSettingsForTest } from '../lib/museChip'
import type { MuseApiSettings } from '../api/museApi'
import { QuotaStrip } from './QuotaStrip'

const it = (name: string, fn: () => Promise<void>) => test(name, { timeout: 30_000 }, fn)

const rect = (width: number) => ({ x: 0, y: 0, left: 0, top: 0, right: width, bottom: 0, width, height: 0, toJSON() { return this } }) as DOMRect

function squeezeLayout(): () => void {
  const proto = HTMLElement.prototype as unknown as Record<string, unknown>
  const names = ['getBoundingClientRect', 'getClientRects', 'clientWidth'] as const
  const saved = names.map((n) => [n, Object.getOwnPropertyDescriptor(proto, n)] as const)
  Object.defineProperty(proto, 'getBoundingClientRect', { configurable: true, value: () => rect(300) })
  Object.defineProperty(proto, 'getClientRects', { configurable: true, value: () => [rect(300)] })
  Object.defineProperty(proto, 'clientWidth', { configurable: true, get: () => 100 })
  return () => {
    for (const [n, d] of saved) {
      if (d) Object.defineProperty(proto, n, d)
      else delete proto[n]
    }
  }
}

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
  resetMuseApiSettingsForTest()
})
after(async () => {
  resetStoreForTest()
  await teardownDom()
})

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

async function withBalances<T>(claude: unknown, openai: unknown, fn: () => Promise<T>, gemini: unknown = { enabled: false, configured: false, as_of: '2026-11-19T01:00:00.000Z' }): Promise<T> {
  const orig = rawTransport.request.bind(rawTransport)
  rawTransport.request = (async (method: string, path: string, body?: unknown) => {
    if (path === '/claude-api/balance') return claude
    if (path === '/openai-api/balance') return openai
    if (path === '/gemini-api/balance') return gemini
    if (path === '/openai-api/balance-anchor' && method === 'PUT') return { ok: true }
    return orig(method as never, path, body)
  }) as typeof rawTransport.request
  try {
    return await fn()
  } finally {
    rawTransport.request = orig
  }
}

const settle = () => new Promise((r) => setTimeout(r, 30))
const group = () => document.querySelector<HTMLElement>('[data-k="quota-api-group"]')
const claudeChip = () => document.querySelector<HTMLElement>('[data-k="quota-balance"]')
const openaiChip = () => document.querySelector<HTMLElement>('[data-k="openai-balance"]')
const geminiChip = () => document.querySelector<HTMLElement>('[data-k="gemini-balance"]')
const museCell = () => document.querySelector<HTMLElement>('[data-k="muse-claude-balance"]')
const cellKeys = () => [...group()!.children].map((c) => c.getAttribute('data-k'))

const museSettings: MuseApiSettings = {
  enabled: true,
  key_file: '~/.config/agents-manager/meta-api-key',
  key_present: true,
  key_error: null,
  auto_stop: false,
  stop_at: '2026-12-16T07:59:00.000Z',
  auto_stop_due: false,
  default_stop_at: '2026-12-16T15:59:00+08:00',
  count_since: '2026-12-17T00:00:00.000Z',
  spent_microusd: 0,
}

function seedClaudeGauge(host: string) {
  useStore.setState({
    quota: {
      [quotaKey(host, 'claude')]: {
        five_hour: null,
        seven_day: { used_pct: 40, low: false, critical: false, resets_at: new Date(Date.now() + 3_600_000).toISOString(), observed_at: null },
        fable: null,
        reset_credits: null,
        limit_hit: null,
        plan: null,
        updated_at: new Date().toISOString(),
        stale: false,
        host,
      },
    },
    identities: [],
  } as never)
}

it('本機有量表：群組在 .quota-strip 裡、不在 .quota-open 裡（收合不會裁到它）', async () => {
  resetStoreForTest()
  seedClaudeGauge('local')
  await withBalances(claudeAnchored, openaiAnchored, async () => {
    await mount(<QuotaStrip />)
    await until(() => group() !== null && document.querySelector('.quota-hp') !== null, '群組與量表都畫出來')
    const g = group()!
    assert.equal(g.closest('.quota-open'), null, '群組不在會被收合裁切的 .quota-open 裡')
    assert.equal(g.parentElement?.classList.contains('quota-strip'), true, '群組是 .quota-strip 的子項（寬度由 fit 量測扣掉）')
  })
})

it('空間很窄時改橫捲：群組仍在 DOM，且不在量表列裡、不被擠壓', async () => {
  resetStoreForTest()
  seedClaudeGauge('local')
  const restore = squeezeLayout()
  try {
    await withBalances(claudeAnchored, openaiAnchored, async () => {
      await mount(<QuotaStrip />)
      await until(() => document.querySelector('.quota-open') !== null, '量表列畫出來')
      await settle()
      const g = group()
      assert.ok(g, '窄寬度時群組仍在')
      assert.equal(g!.closest('.quota-open'), null, '群組不在會橫捲的量表列裡，不被擠壓')
      assert.equal(document.querySelector('.quota-open.collapsed'), null, '格子不收合，改由橫捲容納')
      assert.ok(openaiChip() && claudeChip(), '兩家都在群組裡')
    })
  } finally {
    restore()
  }
})

it('m4p 沒有任何額度格：仍畫出群組與兩家餘額，不畫量表', async () => {
  resetStoreForTest()
  await withBalances(claudeAnchored, openaiAnchored, async () => {
    await mount(<QuotaStrip host="m4p" />)
    await until(() => group() !== null, 'm4p 的餘額群組畫出來')
    assert.equal(document.querySelectorAll('.quota-hp').length, 0, '沒有額度格就不畫量表')
    assert.ok(claudeChip() && openaiChip(), '兩家都在')
  })
})

it('m4p 有額度格：群組也畫出來', async () => {
  resetStoreForTest()
  seedClaudeGauge('m4p')
  await withBalances(claudeAnchored, openaiAnchored, async () => {
    await mount(<QuotaStrip host="m4p" />)
    await until(() => group() !== null && document.querySelector('.quota-hp') !== null, 'm4p 群組與量表畫出來')
    assert.ok(claudeChip() && openaiChip())
  })
})

it('兩家都不可見：整條額度列不畫（沒有群組）', async () => {
  resetStoreForTest()
  await withBalances({ configured: false }, { enabled: false, configured: false, as_of: '2026-11-19T01:00:00.000Z' }, async () => {
    await mount(<QuotaStrip host="m4p" />)
    await settle()
    assert.equal(document.querySelector('.quota-strip'), null)
    assert.equal(group(), null)
  })
})

it('只有 Claude 有值：群組一格（沒有 OpenAI 晶片）', async () => {
  resetStoreForTest()
  await withBalances(claudeAnchored, { enabled: false, configured: false, as_of: '2026-11-19T01:00:00.000Z' }, async () => {
    await mount(<QuotaStrip host="m4p" />)
    await until(() => group() !== null, '群組畫出來')
    assert.ok(claudeChip())
    assert.equal(openaiChip(), null, 'OpenAI 未啟用不畫')
    assert.equal(group()!.children.length, 1)
    assert.equal(group()!.getAttribute('data-count'), '1')
  })
})

it('兩家都有值：群組一欄兩格，順序 Claude、OpenAI', async () => {
  resetStoreForTest()
  await withBalances(claudeAnchored, openaiAnchored, async () => {
    await mount(<QuotaStrip host="m4p" />)
    await until(() => openaiChip() !== null, 'OpenAI 晶片畫出來')
    assert.deepEqual(cellKeys(), ['quota-balance', 'openai-balance'])
    assert.equal(group()!.getAttribute('data-count'), '2')
  })
})

it('點擊任一晶片開同一個統一校正視窗，裡面同時有 Anthropic 與 OpenAI 段落', async () => {
  resetStoreForTest()
  await withBalances(claudeAnchored, openaiAnchored, async () => {
    await mount(<QuotaStrip host="m4p" />)
    await until(() => openaiChip() !== null, 'OpenAI 晶片畫出來')
    await click(openaiChip()!)
    assert.ok(document.querySelector('[data-k="api-balances-dialog"]'), '統一視窗')
    assert.ok(document.querySelector('[data-k="api-balances-openai"]'), 'OpenAI 段落')
    assert.ok(document.querySelector('[data-k="api-balances-anthropic"]'), 'Anthropic 段落也在同一個視窗')
    assert.equal(document.querySelector('[data-k="api-balances-gemini"]'), null, 'Gemini 未啟用就不畫段落')
  })
})

it('餘額群組在掛載後才出現：額度條不收合，不被群組蓋住', async () => {
  resetStoreForTest()
  seedClaudeGauge('local')
  const proto = HTMLElement.prototype as unknown as Record<string, unknown>
  const savedRect = Object.getOwnPropertyDescriptor(proto, 'getBoundingClientRect')
  const savedWidth = Object.getOwnPropertyDescriptor(proto, 'clientWidth')
  Object.defineProperty(proto, 'getBoundingClientRect', {
    configurable: true,
    value(this: HTMLElement) {
      const w = this.dataset?.k === 'quota-api-group' ? 500 : this.classList?.contains('quota-hp') ? 300 : 0
      return rect(w)
    },
  })
  Object.defineProperty(proto, 'clientWidth', { configurable: true, get: () => 400 })
  const openai: { current: unknown } = { current: { enabled: false, configured: false } }
  const orig = rawTransport.request.bind(rawTransport)
  rawTransport.request = (async (method: string, path: string, body?: unknown) => {
    if (path === '/claude-api/balance') return { configured: false }
    if (path === '/openai-api/balance') return openai.current
    if (path === '/gemini-api/balance') return { enabled: false, configured: false, as_of: '2026-11-19T01:00:00.000Z' }
    return orig(method as never, path, body)
  }) as typeof rawTransport.request
  try {
    await mount(<QuotaStrip />)
    await until(() => document.querySelector('.quota-open') !== null, '額度條畫出來')
    await settle()
    assert.equal(document.querySelector('.quota-open.collapsed'), null, '量表列沒有收合機制')
    openai.current = openaiAnchored
    await reloadOpenAiApiBalance()
    await until(() => group() !== null, '群組出現')
    assert.equal(document.querySelector('.quota-open.collapsed'), null, '群組出現後量表列不收合（改橫捲）')
    assert.ok(group() !== null, '群組在 DOM')
  } finally {
    rawTransport.request = orig
    for (const [n, d] of [['getBoundingClientRect', savedRect], ['clientWidth', savedWidth]] as const) {
      if (d) Object.defineProperty(proto, n, d)
      else delete proto[n]
    }
  }
})

it('三家都已設定：群組裡同時有 Claude、OpenAI、Gemini 三個晶片', async () => {
  resetStoreForTest()
  seedClaudeGauge('local')
  await withBalances(claudeAnchored, openaiAnchored, async () => {
    await mount(<QuotaStrip />)
    await until(() => claudeChip() !== null && openaiChip() !== null && geminiChip() !== null, '三家晶片都畫出來')
    const g = group()!
    assert.equal(g.querySelector('[data-k="quota-balance"]'), claudeChip(), 'Claude 在群組裡')
    assert.equal(g.querySelector('[data-k="openai-balance"]'), openaiChip(), 'OpenAI 在群組裡')
    assert.equal(g.querySelector('[data-k="gemini-balance"]'), geminiChip(), 'Gemini 在群組裡')
    assert.equal(g.children.length, 3, '群組同時放三個晶片')
    assert.equal(g.getAttribute('data-count'), '3')
    assert.match(geminiChip()!.textContent ?? '', /\$18\.4/)
  }, geminiAnchored)
})

it('四個費用都可見：同一個群組 2x2，順序 Claude、OpenAI、Gemini、Muse，Muse 格只寫金額', async () => {
  resetStoreForTest()
  publishMuseApiSettings(museSettings)
  await withBalances(claudeAnchored, openaiAnchored, async () => {
    await mount(<QuotaStrip host="m4p" />)
    await until(() => museCell() !== null && geminiChip() !== null, '四格都畫出來')
    assert.deepEqual(cellKeys(), ['quota-balance', 'openai-balance', 'gemini-balance', 'muse-claude-balance'])
    assert.equal(group()!.getAttribute('data-count'), '4')
    assert.equal(museCell()!.closest('[data-k="quota-api-group"]'), group(), 'Muse 在同一個群組裡，沒有自己的盒子')
    assert.equal(museCell()!.querySelector('.quota-balance-v')?.textContent, '$0')
    assert.doesNotMatch(museCell()!.textContent ?? '', /已用/)
    assert.match(museCell()!.getAttribute('title') ?? '', /已用金額/, '已用留在 tooltip')
  }, geminiAnchored)
})

it('只見三個費用（Gemini 停用）：群組 2+1，Muse 殿後', async () => {
  resetStoreForTest()
  publishMuseApiSettings(museSettings)
  await withBalances(claudeAnchored, openaiAnchored, async () => {
    await mount(<QuotaStrip host="m4p" />)
    await until(() => museCell() !== null, 'Muse 格畫出來')
    assert.deepEqual(cellKeys(), ['quota-balance', 'openai-balance', 'muse-claude-balance'])
    assert.equal(group()!.getAttribute('data-count'), '3')
    assert.equal(geminiChip(), null, 'Gemini 未啟用不畫')
  })
})

it('只有 Muse 可見（其他都停用）：群組裡只有一格 Muse', async () => {
  resetStoreForTest()
  publishMuseApiSettings(museSettings)
  await withBalances({ configured: false }, { enabled: false, configured: false, as_of: '2026-11-19T01:00:00.000Z' }, async () => {
    await mount(<QuotaStrip host="m4p" />)
    await until(() => museCell() !== null, 'Muse 格畫出來')
    assert.deepEqual(cellKeys(), ['muse-claude-balance'])
    assert.equal(group()!.getAttribute('data-count'), '1')
  })
})

it('設定 hide_quota_chip 時（含已自動停止）：群組只畫其餘三格無空格', async () => {
  resetStoreForTest()
  publishMuseApiSettings({ ...museSettings, auto_stop: true, auto_stop_due: true, hide_quota_chip: true })
  await withBalances(claudeAnchored, openaiAnchored, async () => {
    await mount(<QuotaStrip host="m4p" />)
    await until(() => geminiChip() !== null, '其餘三格都畫出來')
    assert.deepEqual(cellKeys(), ['quota-balance', 'openai-balance', 'gemini-balance'])
    assert.equal(group()!.getAttribute('data-count'), '3')
    assert.equal(museCell(), null)
  }, geminiAnchored)
})

it('只有 Muse 啟用但設定 hide_quota_chip 時：整組不畫', async () => {
  resetStoreForTest()
  publishMuseApiSettings({ ...museSettings, hide_quota_chip: true })
  await withBalances({ configured: false }, { enabled: false, configured: false, as_of: '2026-11-19T01:00:00.000Z' }, async () => {
    await mount(<QuotaStrip host="m4p" />)
    assert.equal(group(), null)
  })
})
