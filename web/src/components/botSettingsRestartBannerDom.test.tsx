import test, { after, afterEach, before } from 'node:test'
import assert from 'node:assert/strict'
import { mount, act, click, setupDom, teardownDom, unmountAll, until } from '../testing/domHarness'
import { resetStoreForTest, useStore } from '../store/store'
import type { Bot, Run } from '../api/types'
import { BotSettingsPanel } from './BotSettingsPanel'
import { resetLangForTest, setLangPref } from '../lib/i18n'

before(setupDom)
afterEach(async () => {
  await unmountAll()
})
after(async () => {
  resetStoreForTest()
  await teardownDom()
})

const bot = {
  id: 'b1', name: 'wits-pro', project_id: 'p1', kind: 'claude', model: 'opus', effort: 'medium', fast: false,
  identity: null, persona: null, live_apply_deferred: false, needs_restart: false,
} as unknown as Bot
const run = { id: 'r1', bot_id: 'b1', state: 'running', agent_status: 'idle' } as unknown as Run

function holdPatch(): { release: (body: unknown) => void; sent: unknown[] } {
  const sent: unknown[] = []
  let release: (body: unknown) => void = () => {}
  globalThis.fetch = (async (_input: string, init?: { method?: string; body?: string }) => {
    if (init?.method === 'PATCH') {
      sent.push(JSON.parse(init.body ?? '{}'))
      const body = await new Promise<unknown>((resolve) => (release = resolve))
      return new Response(JSON.stringify(body), { status: 200 })
    }
    return new Response('{}', { status: 200 })
  }) as unknown as typeof fetch
  useStore.setState({ refreshState: async () => {} })
  return { release: (b) => release(b), sent }
}

const text = () => document.body.textContent ?? ''
const buttonByText = (label: string) =>
  [...document.querySelectorAll<HTMLButtonElement>('button')].find((b) => b.textContent?.trim().startsWith(label))!

async function saveEffortHigh(): Promise<void> {
  await click(buttonByText('High'))
  await click(buttonByText('儲存'))
}

test('claude 改 effort：儲存中（state 暫時 needs_restart）與套用成功後都不出「重啟後生效」橫幅', async () => {
  useStore.setState({ bots: [bot], runs: { b1: run }, busy: {} })
  const api = holdPatch()
  await mount(<BotSettingsPanel botId="b1" />)
  await saveEffortHigh()
  await until(() => api.sent.length === 1, 'PATCH 送出')
  assert.deepEqual(api.sent[0], { effort: 'high' })
  await act(async () => {
    useStore.setState({ bots: [{ ...bot, effort: 'high', needs_restart: true } as Bot] })
  })
  assert.ok(!text().includes('重啟 Bot 後生效'), '套用中不能先跳重啟橫幅')
  assert.ok(!document.querySelector('.bs-banner.warn'), '套用中沒有警告橫幅')
  assert.ok(text().includes('套用中'), '改顯示套用中')
  await act(async () => {
    api.release({ needs_restart: false, live_apply: { fields: ['effort'], applied: true, deferred: false, pending_bookkeeping: false, reason: null } })
    useStore.setState({ bots: [{ ...bot, effort: 'high', needs_restart: false } as Bot] })
  })
  await until(() => text().includes('已套用，不用重啟'), '套用完成的提示')
  assert.ok(!text().includes('重啟 Bot 後生效'))
  assert.ok(!text().includes('套用中'))
})

test('daemon 回 needs_restart:true（要重啟的欄位／套用失敗）：才出「重啟後生效」橫幅與立即重啟', async () => {
  useStore.setState({ bots: [bot], runs: { b1: run }, busy: {} })
  const api = holdPatch()
  await mount(<BotSettingsPanel botId="b1" />)
  await saveEffortHigh()
  await until(() => api.sent.length === 1, 'PATCH 送出')
  await act(async () => {
    api.release({ needs_restart: true, live_apply: { fields: ['effort'], applied: false, deferred: false, pending_bookkeeping: false, reason: 'slash_send_failed' } })
    useStore.setState({ bots: [{ ...bot, effort: 'high', needs_restart: true } as Bot] })
  })
  await until(() => text().includes('重啟 Bot 後生效'), '重啟橫幅')
  assert.ok(buttonByText('立即重啟'), '有立即重啟鈕')
})

test('「待套用（需重啟）」橫幅（遠端啟動時沒拿到 daemon 位址）也給立即重啟，按下去呼叫 /restart', async () => {
  const restarted: string[] = []
  useStore.setState({
    bots: [{ ...bot, role_pending: true, daemon_url_pending: true } as Bot],
    runs: { b1: run },
    busy: {},
    restartBot: async (id: string) => { restarted.push(id); return true },
  })
  await mount(<BotSettingsPanel botId="b1" />)
  assert.ok(text().includes('此 bot 啟動時未取得 daemon 位址'))
  const btn = buttonByText('立即重啟')
  assert.ok(btn, '待套用橫幅要有立即重啟')
  await click(btn)
  await until(() => restarted.length === 1, '呼叫重啟')
  assert.deepEqual(restarted, ['b1'])
})

test('英文介面：待套用橫幅的內文全部是英文，不留中文（#2216）', async () => {
  setLangPref('en')
  try {
    const cases: Array<Partial<Bot>> = [
      { role: 'executor', runtime_role_policy: 'proj:exec:infra', daemon_url_pending: false },
      { role: null, runtime_role_policy: null, daemon_url_pending: false },
      { role: 'executor', daemon_url_pending: true },
    ]
    for (const c of cases) {
      useStore.setState({ bots: [{ ...bot, role_pending: true, ...c } as Bot], runs: { b1: run }, busy: {} })
      await mount(<BotSettingsPanel botId="b1" />)
      const banner = document.querySelector('.bs-banner.warn')!.textContent ?? ''
      assert.match(banner, /^Pending \(restart required\): /, banner)
      assert.doesNotMatch(banner, /[一-鿿]/, banner)
      await unmountAll()
    }
    useStore.setState({ bots: [{ ...bot, role_pending: true, role: 'executor', runtime_role_policy: 'proj:exec:infra' } as Bot] })
    await mount(<BotSettingsPanel botId="b1" />)
    assert.ok(text().includes('Configured role executor; running policy exec / infra.'), text())
  } finally {
    localStorage.clear()
    resetLangForTest()
  }
})

test('claude-api bot 取消勾選 fast：按儲存送出 PATCH 帶 fast:false', async () => {
  const apiBot = {
    id: 'api1', name: 'api-bot', project_id: 'p1', kind: 'claude-api', model: 'claude-opus-5-5', effort: 'high', fast: true,
    identity: null, persona: null, live_apply_deferred: false, needs_restart: false,
  } as unknown as Bot
  useStore.setState({ bots: [apiBot], runs: {}, busy: {} })
  const api = holdPatch()
  await mount(<BotSettingsPanel botId="api1" />)
  const fastCheckbox = document.querySelector<HTMLInputElement>('.fast-row input[type="checkbox"]')!
  assert.ok(fastCheckbox, 'claude-api 模型要有 fast 核取方塊')
  assert.equal(fastCheckbox.checked, true, '原本 fast 是開的')
  await click(fastCheckbox)
  assert.equal(fastCheckbox.checked, false, '取消勾選後變成關的')
  await click(buttonByText('儲存'))
  await until(() => api.sent.length === 1, 'PATCH 送出')
  assert.deepEqual(api.sent[0], { fast: false }, '送出的 patch 必須包含 fast:false')
  await act(async () => {
    api.release({ needs_restart: false })
  })
})

test('claude-api bot 勾選 fast：按儲存送出 PATCH 帶 fast:true', async () => {
  const apiBot = {
    id: 'api2', name: 'api-bot-off', project_id: 'p1', kind: 'claude-api', model: 'claude-opus-5-5', effort: 'high', fast: false,
    identity: null, persona: null, live_apply_deferred: false, needs_restart: false,
  } as unknown as Bot
  useStore.setState({ bots: [apiBot], runs: {}, busy: {} })
  const api = holdPatch()
  await mount(<BotSettingsPanel botId="api2" />)
  const fastCheckbox = document.querySelector<HTMLInputElement>('.fast-row input[type="checkbox"]')!
  assert.ok(fastCheckbox, 'claude-api 模型要有 fast 核取方塊')
  assert.equal(fastCheckbox.checked, false, '原本 fast 是關的')
  await click(fastCheckbox)
  assert.equal(fastCheckbox.checked, true, '勾選後變成開的')
  await click(buttonByText('儲存'))
  await until(() => api.sent.length === 1, 'PATCH 送出')
  assert.deepEqual(api.sent[0], { fast: true }, '送出的 patch 必須包含 fast:true')
  await act(async () => {
    api.release({ needs_restart: false })
  })
})

test('claude-api bot 用 claude-opus-5-6：離線清單不給 fast 核取方塊', async () => {
  const apiBot = {
    id: 'api3', name: 'api-bot-56', project_id: 'p1', kind: 'claude-api', model: 'claude-opus-5-6', effort: 'high', fast: false,
    identity: null, persona: null, live_apply_deferred: false, needs_restart: false,
  } as unknown as Bot
  useStore.setState({ bots: [apiBot], runs: {}, busy: {} })
  await mount(<BotSettingsPanel botId="api3" />)
  assert.ok(document.querySelector('.opt-group.models'), '模型清單有畫出來')
  assert.equal(document.querySelector('.fast-row'), null)
})
