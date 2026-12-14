import test, { after, afterEach, before } from 'node:test'
import assert from 'node:assert/strict'
import { mount, setupDom, settle, teardownDom, unmountAll } from '../testing/domHarness'
import { resetStoreForTest } from '../store/store'
import { ClaudeApiPanel } from './ClaudeApiPanel'
import { MessageTranslationSettings } from './MessageTranslationSettings'

afterEach(unmountAll)
before(setupDom)
after(() => {
  resetStoreForTest()
  teardownDom()
})

const uses = (enabled: boolean) => [
  { id: 'changelog_review', label: '影響分析 changelog', enabled, model: 'claude-sonnet-5-5', effort: 'medium', max_per_hour: 30, default_model: 'claude-sonnet-5-5', default_effort: 'medium', default_max_per_hour: 30, legacy_section: null },
  { id: 'changelog_translate', label: '更新框翻譯', enabled: false, model: 'claude-haiku-5-5', effort: 'low', max_per_hour: 12, default_model: 'claude-haiku-5-5', default_effort: 'low', default_max_per_hour: 12, legacy_section: 'changelog_translate' },
]
const groups = (enabled: boolean) => [
  { id: 'changelog_analysis', label: '影響分析 changelog', uses: ['changelog_review', 'release_triage'], enabled, model: 'claude-sonnet-5-5', effort: 'medium', max_per_hour: 30, default_model: 'claude-opus-5-5', default_effort: 'low', default_max_per_hour: 30, auto: null },
  { id: 'translate', label: '更新框翻譯', uses: ['message_translate', 'changelog_translate'], enabled: false, model: 'claude-haiku-5-5', effort: 'low', max_per_hour: 12, default_model: 'claude-haiku-5-5', default_effort: 'low', default_max_per_hour: 12, auto: null },
]
const settings = (over: Record<string, unknown>) => ({
  enabled: false,
  key_present: false,
  key_error: 'key file unreadable',
  models: ['claude-haiku-5-5', 'claude-sonnet-5-5'],
  efforts: ['low', 'medium', 'high', 'xhigh', 'max'],
  uses: uses(false),
  groups: groups(false),
  ...over,
})
const ledger = {
  totals: { calls: 3, ok: 2, errors: 1, input_tokens: 9120, output_tokens: 1480 },
  by_use: {},
  rows: [{ at: '2026-10-23T08:12:03.120Z', use: 'changelog_review', model: 'claude-sonnet-5-5', ms: 4210, ok: true, error_kind: null, input_tokens: 3480, output_tokens: 610, stop_reason: 'end_turn' }],
}

function stub(state: Record<string, unknown>, puts: unknown[], book: typeof ledger = ledger) {
  globalThis.fetch = (async (input: string, init?: RequestInit) => {
    const path = String(input).replace(/^\/api/, '').split('?')[0]
    if (path === '/session') return new Response(JSON.stringify({ token: 'test-token' }), { status: 200 })
    if (path === '/claude-api/ledger') return new Response(JSON.stringify(book), { status: 200 })
    if (path === '/claude-api/settings' && init?.method === 'PUT') {
      puts.push(JSON.parse(String(init.body)))
      return new Response(JSON.stringify(settings({ enabled: true, key_present: true, key_error: null, uses: uses(true), groups: groups(true) })), { status: 200 })
    }
    if (path === '/claude-api/settings') return new Response(JSON.stringify(state), { status: 200 })
    return new Response('{}', { status: 404 })
  }) as unknown as typeof fetch
}

test('沒有 key 時總開關與各用途都不能開，帳本顯示累計 token', async () => {
  stub(settings({}), [])
  const root = await mount(<ClaudeApiPanel />)
  await settle()
  const boxes = [...root.querySelectorAll<HTMLInputElement>('input[type=checkbox]')]
  assert.ok(boxes.length >= 2)
  assert.ok(boxes.every((b) => b.disabled && !b.checked), '沒 key 全部不能勾')
  assert.match(root.textContent ?? '', /未設定（key file unreadable）/)
  assert.match(root.querySelector('[data-testid=claude-api-totals]')?.textContent ?? '', /共 3 次.*輸入 9,120.*輸出 1,480/)
  assert.match(root.textContent ?? '', /影響分析 changelog/)
})

test('貼 key 後可開；存檔只送 token、改過的用途，key 輸入框清空', async () => {
  const puts: unknown[] = []
  stub(settings({}), puts)
  const root = await mount(<ClaudeApiPanel />)
  await settle()
  const setValue = (el: HTMLInputElement | HTMLSelectElement, v: string) => {
    const proto = el instanceof HTMLSelectElement ? HTMLSelectElement.prototype : HTMLInputElement.prototype
    Object.getOwnPropertyDescriptor(proto, 'value')?.set?.call(el, v)
    el.dispatchEvent(new Event(el instanceof HTMLSelectElement ? 'change' : 'input', { bubbles: true }))
  }
  const key = root.querySelector<HTMLInputElement>('input[type=password]')!
  setValue(key, 'sk-ant-test')
  await settle()
  const master = root.querySelector<HTMLInputElement>('.claude-api-panel > .claude-api-switch input')!
  assert.equal(master.disabled, false, '貼了 key 就能開')
  master.click()
  await settle()
  const review = root.querySelector<HTMLFieldSetElement>('fieldset[data-use=changelog_analysis]')!
  review.querySelector<HTMLInputElement>('input[type=checkbox]')!.click()
  await settle()
  setValue(review.querySelector<HTMLSelectElement>('select')!, 'claude-haiku-5-5')
  await settle()
  root.querySelector<HTMLFormElement>('form')!.dispatchEvent(new Event('submit', { bubbles: true, cancelable: true }))
  await settle()
  assert.deepEqual(puts, [{ enabled: true, groups: { changelog_analysis: { enabled: true, model: 'claude-haiku-5-5' } }, token: 'sk-ant-test' }])
  assert.equal(root.querySelector<HTMLInputElement>('input[type=password]')!.value, '')
  assert.match(root.textContent ?? '', /已儲存/)
})

test('ClaudeApiPanel: 子分頁切換「設定｜帳本」，預設設定，點帳本切換並渲染用量表格', async () => {
  stub(settings({}), [])
  const root = await mount(<ClaudeApiPanel />)
  await settle()

  const subtabs = root.querySelector('.env-subtabs[role="tablist"]')
  assert.ok(subtabs, 'subtabs tablist should exist')
  assert.equal(subtabs.getAttribute('aria-label'), 'Claude API 分類')

  const tabs = subtabs.querySelectorAll<HTMLButtonElement>('button[role="tab"]')
  assert.equal(tabs.length, 3, '應有 3 個子分頁')
  assert.equal(tabs[0].textContent, '設定')
  assert.equal(tabs[1].textContent, '帳本')
  assert.equal(tabs[2].textContent, '翻譯紀錄')
  assert.equal(tabs[0].getAttribute('aria-selected'), 'true', '預設選中「設定」')
  assert.equal(tabs[1].getAttribute('aria-selected'), 'false')
  assert.equal(tabs[2].getAttribute('aria-selected'), 'false')

  const formPanel = root.querySelector('#api-form')
  const bookPanel = root.querySelector('#api-book')
  assert.ok(formPanel, 'api-form panel exists')
  assert.ok(bookPanel, 'api-book panel exists')
  assert.equal(formPanel.hasAttribute('hidden'), false, 'formPanel should be visible')
  assert.equal(bookPanel.hasAttribute('hidden'), true, 'bookPanel should be hidden')

  tabs[1].click()
  await settle()

  assert.equal(tabs[0].getAttribute('aria-selected'), 'false')
  assert.equal(tabs[1].getAttribute('aria-selected'), 'true')
  assert.equal(formPanel.hasAttribute('hidden'), true, 'formPanel should be hidden')
  assert.equal(bookPanel.hasAttribute('hidden'), false, 'bookPanel should be visible')

  assert.match(bookPanel.textContent ?? '', /一次性用途（翻譯／changelog 等）用量帳本/)
  assert.ok(bookPanel.querySelector('[data-testid=claude-api-ledger-notice]'))
  assert.match(bookPanel.textContent ?? '', /claude-api bot 的用量記錄在資料庫/)
  assert.match(bookPanel.textContent ?? '', /影響分析 changelog/)
  const rows = bookPanel.querySelectorAll('tbody tr')
  assert.equal(rows.length, 1)

  tabs[0].click()
  await settle()
  assert.equal(tabs[0].getAttribute('aria-selected'), 'true')
  assert.equal(formPanel.hasAttribute('hidden'), false)
  assert.equal(bookPanel.hasAttribute('hidden'), true)
  assert.match(formPanel.textContent ?? '', /Claude API Bot（用量與上限）/)
})

const emptyLedger = {
  totals: { calls: 0, ok: 0, errors: 0, input_tokens: 0, output_tokens: 0 },
  by_use: {},
  rows: [],
}

test('零呼叫說明重啟清空、CLI 排除及送出前被擋不記帳，啟用不等於已呼叫', async () => {
  stub(settings({ enabled: true, key_present: true, key_error: null, uses: uses(true), groups: groups(true) }), [], emptyLedger)
  const root = await mount(<ClaudeApiPanel />)
  await settle()
  const text = root.querySelector('[data-testid=claude-api-empty-ledger]')?.textContent ?? ''
  assert.match(text, /記憶體記錄，重啟後會清空/)
  assert.match(text, /不包含 Claude Code、Codex 或其他 CLI 聊天/)
  assert.match(text, /用途未啟用、key 無法使用或每小時額度已滿.*不會記入帳本/)
  assert.match(text, /目前已啟用的用途：影響分析 changelog/)
  assert.match(text, /啟用不會立即呼叫 API/)
  assert.match(text, /取得 changelog 失敗或沒有待處理版本/)
  assert.doesNotMatch(text, /共用 API key 尚未就緒|一切正常/)
})

test('空帳本顯示共用 key 未就緒與沒有啟用用途，避免只顯示零', async () => {
  stub(settings({}), [], emptyLedger)
  const root = await mount(<ClaudeApiPanel />)
  await settle()
  const text = root.querySelector('[data-testid=claude-api-empty-ledger]')?.textContent ?? ''
  assert.match(text, /共用 API key 尚未就緒/)
  assert.match(text, /目前沒有已啟用的 API 用途/)
})

test('空帳本的用途狀態尊重總開關，但翻譯仍按自己的開關計算', async () => {
  const configured = groups(true)
  configured[1].enabled = true
  stub(settings({ enabled: false, key_present: true, key_error: null, groups: configured }), [], emptyLedger)
  const root = await mount(<ClaudeApiPanel />)
  await settle()
  const text = root.querySelector('[data-testid=claude-api-empty-ledger]')?.textContent ?? ''
  assert.match(text, /目前已啟用的用途：更新框翻譯/)
  assert.doesNotMatch(text, /影響分析 changelog|目前沒有已啟用/)
})

test('空帳本顯示已存的用途，未儲存的表單變更不假裝已生效', async () => {
  stub(settings({ enabled: true, key_present: true, key_error: null, uses: uses(true), groups: groups(true) }), [], emptyLedger)
  const root = await mount(<ClaudeApiPanel />)
  await settle()
  root.querySelector<HTMLInputElement>('.claude-api-panel > .claude-api-switch input')!.click()
  await settle()
  assert.match(root.querySelector('[data-testid=claude-api-empty-ledger]')?.textContent ?? '', /目前已啟用的用途：影響分析 changelog/)
})

test('已有呼叫記錄時保留帳表，不顯示空帳本診斷', async () => {
  stub(settings({ enabled: true, key_present: true, key_error: null, uses: uses(true), groups: groups(true) }), [])
  const root = await mount(<ClaudeApiPanel />)
  await settle()
  assert.equal(root.querySelector('[data-testid=claude-api-empty-ledger]'), null)
  assert.equal(root.querySelectorAll('#api-book tbody tr').length, 1)
})

test('對話訊息翻譯有「自動翻譯英文訊息」切換（預設開）；關掉只送 auto，其他用途沒有這個切換', async () => {
  const puts: unknown[] = []
  const tr = { id: 'message_translate', label: '對話訊息翻譯', enabled: true, model: 'claude-haiku-5-5', effort: 'low', max_per_hour: 120, default_model: 'claude-haiku-5-5', default_effort: 'low', default_max_per_hour: 120, legacy_section: null, auto: true }
  stub(settings({ enabled: true, key_present: true, key_error: null, uses: [...uses(false), tr], groups: [groups(false)[0], { ...groups(false)[1], label: '翻譯', enabled: true, auto: true, max_per_hour: 120 }] }), puts)
  const root = await mount(<MessageTranslationSettings />)
  await settle()
  assert.equal(root.querySelector('fieldset[data-use=changelog_analysis]'), null, '翻譯設定已移到語音與翻譯分頁')
  const box = root.querySelector<HTMLInputElement>('fieldset[data-use=translate] [data-testid=claude-api-auto-translate] input')!
  assert.ok(box.checked, '預設開')
  box.click()
  await settle()
  root.querySelector<HTMLFormElement>('form')!.dispatchEvent(new Event('submit', { bubbles: true, cancelable: true }))
  await settle()
  assert.deepEqual(puts, [{ groups: { translate: { auto: false } } }])
})

test('同組的用途只顯示一列，列上寫出含哪些用途；每列開關對應一組', async () => {
  stub(settings({ enabled: true, key_present: true, key_error: null, uses: uses(true), groups: groups(true) }), [])
  const root = await mount(<ClaudeApiPanel />)
  await settle()
  assert.equal(root.querySelectorAll('fieldset.claude-api-use').length, 1, 'Claude 分頁只剩非翻譯組一列（翻譯組已移到語音與翻譯）')
  assert.equal(root.querySelector('fieldset[data-use=changelog_review]'), null)
  assert.match(root.querySelector('fieldset[data-use=changelog_analysis]')?.textContent ?? '', /含：影響分析 changelog、release_triage/)
})

test('舊 daemon（沒有 groups）：一個用途一列，存檔走逐用途寫法', async () => {
  const puts: unknown[] = []
  const old = settings({ enabled: true, key_present: true, key_error: null })
  delete (old as Record<string, unknown>).groups
  stub(old, puts)
  const root = await mount(<ClaudeApiPanel />)
  await settle()
  assert.ok(root.querySelector('fieldset[data-use=changelog_review]'))
  root.querySelector<HTMLInputElement>('fieldset[data-use=changelog_review] input[type=checkbox]')!.click()
  await settle()
  root.querySelector<HTMLFormElement>('form')!.dispatchEvent(new Event('submit', { bubbles: true, cancelable: true }))
  await settle()
  assert.deepEqual(puts, [{ enabled: true, uses: { changelog_review: { enabled: true } } }])
})

test('每小時上限填 0 顯示「不限」，輸入框允許 0（不再被夾在 1 以上）', async () => {
  const g = groups(true)[0]
  stub(settings({ enabled: true, key_present: true, key_error: null, uses: uses(true), groups: [{ ...g, max_per_hour: 0, default_max_per_hour: 0 }] }), [])
  const root = await mount(<ClaudeApiPanel />)
  await settle()
  const input = root.querySelector<HTMLInputElement>(`fieldset[data-use=${g.id}] input[type=number]`)!
  assert.equal(input.getAttribute('min'), '0')
  assert.equal(input.value, '0')
  assert.equal(root.querySelector(`[data-testid=claude-api-limit-hint-${g.id}]`)?.textContent, '不限')
})

test('每小時上限非 0 時說明寫清楚 0＝不限', async () => {
  const g = groups(true)[0]
  stub(settings({ enabled: true, key_present: true, key_error: null, uses: uses(true), groups: [{ ...g, max_per_hour: 12 }] }), [])
  const root = await mount(<ClaudeApiPanel />)
  await settle()
  assert.match(root.querySelector(`[data-testid=claude-api-limit-hint-${g.id}]`)?.textContent ?? '', /0 ＝ 不限/)
})

const translateGroup = (over: Record<string, unknown>) => groups(true).map((g) => (g.id === 'translate' ? { ...g, enabled: true, provider: 'anthropic', openai_allowed: true, gemini_allowed: true, ...over } : g))
const gemini = (available: boolean) => ({
  enabled: available,
  key_present: available,
  available,
  unavailable_reason: available ? null : 'Gemini 未啟用（[gemini_api] enabled）',
  models: ['gemini-3.8-flash', 'gemini-4-hydrogen'],
  efforts: ['low', 'medium', 'high'],
})
const openai = (available: boolean) => ({
  enabled: available,
  key_present: available,
  available,
  unavailable_reason: available ? null : 'OpenAI 未啟用（[openai_api] enabled）',
  models: ['gpt-6-luna'],
  efforts: ['none', 'low', 'medium', 'high', 'xhigh', 'max'],
})
const selectIn = (root: Element, testId: string) => root.querySelector<HTMLSelectElement>(`[data-testid="${testId}"] select`)
const change = (el: HTMLSelectElement, value: string) => {
  const setter = Object.getOwnPropertyDescriptor(HTMLSelectElement.prototype, 'value')?.set
  setter?.call(el, value)
  el.dispatchEvent(new Event('change', { bubbles: true }))
}

test('翻譯組有供應商選單；OpenAI 未啟用時選項停用並顯示原因，其他組沒有選單', async () => {
  stub(settings({ enabled: true, key_present: true, key_error: null, groups: translateGroup({}), openai: openai(false) }), [])
  const root = await mount(<MessageTranslationSettings />)
  await settle()
  const select = selectIn(root, 'claude-api-provider-translate')
  assert.ok(select, '翻譯組有供應商選單')
  assert.equal(select.value, 'anthropic')
  const option = select.querySelector<HTMLOptionElement>('option[value="openai"]')
  assert.ok(option?.disabled, 'OpenAI 沒開：選項看得到但不能選')
  assert.match(root.querySelector('[data-testid="claude-api-provider-hint-translate"]')?.textContent ?? '', /OpenAI 未啟用/)
  assert.equal(root.querySelector('[data-testid="claude-api-provider-changelog_analysis"]'), null, '其他組不能改供應商')
})

test('選 OpenAI：模型與思考強度換成 OpenAI 的清單，存檔帶 provider 與 OpenAI 的模型', async () => {
  const puts: unknown[] = []
  stub(settings({ enabled: true, key_present: true, key_error: null, groups: translateGroup({}), openai: openai(true) }), puts)
  const root = await mount(<MessageTranslationSettings />)
  await settle()
  const select = selectIn(root, 'claude-api-provider-translate')
  assert.ok(select && !select.querySelector<HTMLOptionElement>('option[value="openai"]')?.disabled)
  change(select, 'openai')
  await settle()
  const fieldset = root.querySelector('fieldset[data-use="translate"]')
  const selects = [...(fieldset?.querySelectorAll('select') ?? [])]
  const modelOptions = [...selects[1].querySelectorAll('option')].map((o) => o.value)
  const effortOptions = [...selects[2].querySelectorAll('option')].map((o) => o.value)
  assert.deepEqual(modelOptions, ['gpt-6-luna'])
  assert.deepEqual(effortOptions, ['none', 'low', 'medium', 'high', 'xhigh', 'max'])
  assert.match(fieldset?.textContent ?? '', /更新框翻譯仍用 Claude/)
  root.querySelector<HTMLFormElement>('form')!.dispatchEvent(new Event('submit', { bubbles: true, cancelable: true }))
  await settle()
  assert.equal(puts.length, 1)
  const sent = puts[0] as { groups?: Record<string, Record<string, unknown>> }
  assert.deepEqual(sent.groups?.translate, { provider: 'openai', model: 'gpt-6-luna', effort: 'low' })
})

test('已經是 OpenAI 的翻譯組：選單停在 OpenAI', async () => {
  stub(settings({ enabled: true, key_present: true, key_error: null, groups: translateGroup({ provider: 'openai', model: 'gpt-6-luna', effort: 'medium' }), openai: openai(true) }), [])
  const root = await mount(<MessageTranslationSettings />)
  await settle()
  assert.equal(selectIn(root, 'claude-api-provider-translate')?.value, 'openai')
})

test('Gemini 未啟用：選項與重試模型都停用並顯示原因', async () => {
  stub(settings({ enabled: true, key_present: true, key_error: null, groups: translateGroup({}), openai: openai(true), gemini: gemini(false) }), [])
  const root = await mount(<MessageTranslationSettings />)
  await settle()
  const select = selectIn(root, 'claude-api-provider-translate')!
  const option = select.querySelector<HTMLOptionElement>('option[value="gemini"]')
  assert.ok(option?.disabled, 'Gemini 沒開：選項看得到但不能選')
  assert.match(root.querySelector('[data-testid="claude-api-gemini-hint-translate"]')?.textContent ?? '', /Gemini 未啟用/)
  const retry = selectIn(root, 'claude-api-retry-translate')!
  assert.ok(retry.querySelector<HTMLOptionElement>('option[value="gemini-3.8-flash"]')?.disabled, '重試模型同樣停用')
  assert.match(root.querySelector('[data-testid="claude-api-retry-gemini-hint-translate"]')?.textContent ?? '', /Gemini 未啟用/)
})

test('選 Gemini：模型與思考強度換成 Gemini 的清單，存檔帶 provider 與 Gemini 模型', async () => {
  const puts: unknown[] = []
  stub(settings({ enabled: true, key_present: true, key_error: null, groups: translateGroup({}), openai: openai(true), gemini: gemini(true) }), puts)
  const root = await mount(<MessageTranslationSettings />)
  await settle()
  const select = selectIn(root, 'claude-api-provider-translate')!
  change(select, 'gemini')
  await settle()
  const fieldset = root.querySelector('fieldset[data-use="translate"]')
  const selects = [...(fieldset?.querySelectorAll('select') ?? [])]
  const modelOptions = [...selects[1].querySelectorAll('option')].map((o) => o.value)
  const effortOptions = [...selects[2].querySelectorAll('option')].map((o) => o.value)
  assert.deepEqual(modelOptions, ['gemini-3.8-flash', 'gemini-4-hydrogen'])
  assert.deepEqual(effortOptions, ['low', 'medium', 'high'])
  assert.match(fieldset?.textContent ?? '', /更新框翻譯仍用 Claude/)
  root.querySelector<HTMLFormElement>('form')!.dispatchEvent(new Event('submit', { bubbles: true, cancelable: true }))
  await settle()
  assert.equal(puts.length, 1)
  const sent = puts[0] as { groups?: Record<string, Record<string, unknown>> }
  assert.deepEqual(sent.groups?.translate, { provider: 'gemini', model: 'gemini-3.8-flash', effort: 'low' })
})

test('舊 daemon 沒回 openai 欄位時不顯示供應商選單', async () => {
  stub(settings({ enabled: true, key_present: true, key_error: null, groups: translateGroup({}) }), [])
  const root = await mount(<ClaudeApiPanel />)
  await settle()
  assert.equal(root.querySelector('[data-testid="claude-api-provider-translate"]'), null)
})
