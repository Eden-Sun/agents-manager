import test, { after, afterEach, before } from 'node:test'
import assert from 'node:assert/strict'
import { act, mockApi, mount, setupDom, teardownDom, unmountAll, until } from '../testing/domHarness'
import { advanceMockTime, sharedMock, virtualMockTime } from '../testing/sharedMock'
import { resetStoreForTest, useStore } from '../store/store'
import { toRun } from '../api/normalize'
import type { Bot, Run } from '../api/types'
import { ChatPanel } from './ChatPanel'

virtualMockTime()
afterEach(async () => {
  await unmountAll()
  await advanceMockTime(10_000)
})
before(async () => {
  await setupDom()
  await advanceMockTime(10_000)
})
after(async () => {
  resetStoreForTest()
  await teardownDom()
})

function stubPhone(phone: boolean): () => void {
  const original = window.matchMedia
  window.matchMedia = ((q: string) => ({ matches: phone && q.includes('max-width: 640px'), media: q, addEventListener() {}, removeEventListener() {} })) as unknown as typeof window.matchMedia
  return () => (window.matchMedia = original)
}

async function openClaude(phone: boolean, runOver: Record<string, unknown>) {
  const restore = stubPhone(phone)
  mockApi({
    upload: (...args) => sharedMock.upload(...args),
    request: (method, path, body) => (method === 'GET' && /\/bots\/[^/]+\/messages(?:\?|$)/.test(path)
      ? Promise.resolve({ messages: [], has_more: false })
      : sharedMock.request(method, path, body)),
  })
  await useStore.getState().refreshState()
  const bot = useStore.getState().bots.find((b) => b.name === 'am-claude') as Bot
  assert.ok(bot, 'mock 要有 am-claude')
  const run = toRun({
    id: `run-${bot.id}`,
    bot_id: bot.id,
    state: 'running',
    agent_status: 'idle',
    runtime_model: 'opus',
    runtime_effort: 'medium',
    runtime_fast: 0,
    status_json: JSON.stringify({ model_name: 'opus', effort: 'medium' }),
    ...runOver,
  }) as Run
  await act(async () => {
    useStore.setState((s) => ({
      bots: s.bots.map((b) => (b.id === bot.id ? { ...b, model: 'fable', effort: 'low' } : b)),
      runs: { ...s.runs, [bot.id]: run },
    }))
  })
  useStore.getState().selectBot(bot.id)
  await mount(<ChatPanel onOpenSidebar={() => {}} />)
  await until(() => document.querySelector('.main-head') !== null, '標題列掛載')
  restore()
  return bot
}

const desktopTag = () => document.querySelector<HTMLElement>('.main-title-sub .model-tag')
const desktopExtra = () => document.querySelector<HTMLElement>('.main-title-sub .model-tag-extra')?.textContent ?? ''
const staleLen = () => document.querySelectorAll('.main-title-sub .model-tag-stale').length

test('opus/medium 執行中、設定已改 fable/low：桌機標題顯示實際的 opu＋M 並標示需重啟', async () => {
  await openClaude(false, {})
  const tag = desktopTag()!
  assert.ok(tag, '桌機模型按鈕存在')
  assert.match(tag.textContent ?? '', /opu/, '顯示執行中的模型，不是設定的新模型')
  assert.doesNotMatch(tag.textContent ?? '', /fab/, '執行中不顯示還沒生效的新模型')
  assert.equal(desktopExtra(), 'M', '強度跟執行中的模型同一邊')
  assert.ok(tag.classList.contains('stale'), '標題按鈕有 stale 樣式')
  assert.equal(tag.querySelector('.model-tag-stale')?.textContent, '⟳模/強')
  assert.ok((tag.getAttribute('title') ?? '').startsWith('需重啟才生效：模型/強度\n'), 'title 先寫需重啟才生效')
})

test('opus/medium 執行中、設定已改 fable/low：手機標題顯示實際的 opu＋M 並標示需重啟', async () => {
  await openClaude(true, {})
  const text = document.querySelector('.mobile-bot-model')?.textContent ?? ''
  assert.match(text, /opu/)
  assert.match(text, /· M/)
  assert.match(text, /⟳模\/強/)
  assert.doesNotMatch(text, /fab/)
})

test('重啟後 runtime 已是設定值：標題顯示 fab＋L，沒有待重啟標示', async () => {
  await openClaude(false, {
    runtime_model: 'fable',
    runtime_effort: 'low',
    status_json: JSON.stringify({ model_name: 'fable', effort: 'low' }),
  })
  const tag = desktopTag()!
  assert.match(tag.textContent ?? '', /fab/)
  assert.equal(desktopExtra(), 'L')
  assert.equal(staleLen(), 0, '沒有落差就不畫 stale')
})

test('剛重啟 status 還沒有 effort：runtime_effort 已知時標題立刻 fab＋L', async () => {
  await openClaude(false, {
    state: 'starting',
    runtime_model: 'fable',
    runtime_effort: 'low',
    status_json: JSON.stringify({ model_name: 'fable', effort: null }),
  })
  const tag = desktopTag()!
  assert.match(tag.textContent ?? '', /fab/)
  assert.equal(desktopExtra(), 'L', 'status 還沒 effort 時用 run 的 runtime_effort')
})

test('剛重啟還沒有 status：runtime_effort 已知時標題立刻 fab＋L', async () => {
  await openClaude(false, {
    state: 'starting',
    runtime_model: 'fable',
    runtime_effort: 'low',
    status_json: undefined,
  })
  const tag = desktopTag()!
  assert.match(tag.textContent ?? '', /fab/)
  assert.equal(desktopExtra(), 'L', 'status 還沒到時用 run 的 runtime_effort')
})

test('運行中還沒有 status：runtime_effort 已知時標題立刻 fab＋L', async () => {
  await openClaude(false, {
    state: 'running',
    runtime_model: 'fable',
    runtime_effort: 'low',
    status_json: undefined,
  })
  const tag = desktopTag()!
  assert.match(tag.textContent ?? '', /fab/)
  assert.equal(desktopExtra(), 'L')
})

test('啟動中帶上一輪殘留 status：標題顯示設定配對 fab＋L，不混舊強度', async () => {
  await openClaude(false, {
    state: 'starting',
    runtime_model: null,
    runtime_effort: null,
    runtime_fast: null,
  })
  const tag = desktopTag()!
  assert.match(tag.textContent ?? '', /fab/, '啟動中顯示設定的模型')
  assert.doesNotMatch(tag.textContent ?? '', /opu/, '不顯示上一輪的模型')
  assert.equal(desktopExtra(), 'L', '強度跟設定的模型同一邊，不混上一輪的 medium')
  assert.equal(staleLen(), 0)
})
