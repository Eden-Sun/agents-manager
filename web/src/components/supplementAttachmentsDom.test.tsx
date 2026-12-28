import test, { after, afterEach, before } from 'node:test'
import assert from 'node:assert/strict'
import { act, mockApi, mount, setupDom, teardownDom, unmountAll, until } from '../testing/domHarness'
import type { FakeRequest } from '../testing/domHarness'
import { sharedMock, virtualMockTime } from '../testing/sharedMock'
import { dispatchFrameForTest, resetStoreForTest, useStore } from '../store/store'
import { toMessage, toRun } from '../api/normalize'
import { ChatPanel } from './ChatPanel'

virtualMockTime()
before(setupDom)
afterEach(async () => {
  await unmountAll()
  resetStoreForTest()
})
after(teardownDom)

const supplementButton = () => [...document.querySelectorAll<HTMLButtonElement>('.composer-lock button')].find((b) => b.textContent === '補充')
const promptRequests = (requests: FakeRequest[]) => requests.filter((r) => r.method === 'POST' && r.path.endsWith('/bots/bs/prompt'))
const textRequests = (requests: FakeRequest[]) => requests.filter((r) => r.method === 'POST' && r.path.endsWith('/bots/bs/text'))

function seed(version: string | null, sendNowSupported: boolean) {
  useStore.setState({
    connected: true,
    defaultConnected: true,
    selectedBotId: 'bs',
    bots: [{ id: 'bs', name: 'bs', kind: 'claude', project_id: 'ps', herdr_session: 'default' }],
    projects: [{ id: 'ps', path: '/tmp/supplement', host: 'local' }],
    runs: {
      bs: toRun({
        id: 'rs',
        bot_id: 'bs',
        state: 'running',
        agent_status: 'working',
        send_now_supported: sendNowSupported,
        status_json: version ? { version } : null,
      }),
    },
    turns: { bs: { ts: { id: 'ts', run_id: 'rs', status: 'in_flight', delivery: 'ok' } } },
    drafts: { 'bot:bs': '補一句' },
    messages: { bs: [] },
  } as never)
}

async function mountWithAttachments(count: number) {
  let promptAnswer: unknown = { turn_id: 'ts', message_id: 'm-steer', delivery: 'ok', send_now: 'steered' }
  const requests = mockApi({
    request: async (method, path) => {
      if (method === 'POST' && path.endsWith('/bots/bs/prompt')) return promptAnswer
      return {}
    },
    upload: (path, file, opts) => sharedMock.upload(path, file, opts),
  })
  await mount(<ChatPanel onOpenSidebar={() => {}} />)
  const input = document.querySelector<HTMLInputElement>('input[type=file]')!
  const files = Array.from({ length: count }, (_, i) => new File([new Uint8Array([137, 80, 78, 71, i])], `shot${i}.png`, { type: 'image/png' }))
  Object.defineProperty(input, 'files', { value: files, configurable: true })
  await act(async () => {
    input.dispatchEvent(new Event('change', { bubbles: true }))
  })
  await until(() => document.querySelectorAll('.attach-thumb:not(.uploading)').length === count, `${count} 個附件上傳完`)
  return { requests, setPromptAnswer: (answer: unknown) => (promptAnswer = answer) }
}

test('能插進去的 claude：補充帶著兩個附件走 send_now 的 /prompt（一次請求、附件 id 都在）；送出後輸入框與附件清空', { timeout: 30_000 }, async () => {
  seed('2.1.281', true)
  const { requests } = await mountWithAttachments(2)
  await act(async () => supplementButton()!.click())
  await until(() => promptRequests(requests).length === 1, '只送一次 /prompt')
  const body = promptRequests(requests)[0].body as { send_now?: boolean; attachments?: string[]; text?: string }
  assert.equal(body.send_now, true)
  assert.equal(body.attachments?.length, 2)
  assert.equal(body.text, '補一句')
  assert.equal(textRequests(requests).length, 0)
  await until(() => (useStore.getState().drafts['bot:bs'] ?? '') === '' && document.querySelectorAll('.attach-thumb').length === 0, '輸入框與附件清空')
})

test('不能插進去的 claude（版本 2.1.280 或未知）：有附件時 補充 停用、標題說明，點了也不送請求', { timeout: 30_000 }, async () => {
  for (const version of ['2.1.280', null]) {
    seed(version, true)
    const { requests } = await mountWithAttachments(1)
    const btn = supplementButton()!
    assert.equal(btn.disabled, true)
    assert.equal(btn.title, '這顆 bot 的補充不支援附件，請等這輪結束再送')
    await act(async () => btn.click())
    assert.equal(promptRequests(requests).length, 0)
    assert.equal(textRequests(requests).length, 0)
    await unmountAll()
    resetStoreForTest()
  }
})

test('補充訊息的附件畫在泡泡裡：同一回合第二則使用者訊息帶圖，圖示與檔名都在', { timeout: 30_000 }, async () => {
  seed('2.1.281', true)
  const base = { conversation_id: 'c1', turn_id: 'ts', bot_id: 'bs', role: 'user', source: 'web', incomplete: false }
  const rawPrompt = { ...base, id: 'm-prompt', content: '看這張圖', created_at: '2026-12-28T10:00:00Z' }
  const rawSupp = {
    ...base,
    id: 'm-supp',
    content: '補充說明',
    sent_via: 'supplement',
    created_at: '2026-12-28T10:01:00Z',
    attachments_json: JSON.stringify([{ id: 'att1', name: 'shot.png', mime: 'image/png', size: 123, path: '/tmp/shot.png' }]),
  }
  mockApi({
    request: async (method, path) =>
      method === 'GET' && path.includes('/messages')
        ? { bot_id: 'bs', conversation_id: 'c1', messages: [rawPrompt, rawSupp], turns: [], has_more: false }
        : {},
    upload: (path, file, opts) => sharedMock.upload(path, file, opts),
  })
  const msgs = [toMessage(rawPrompt), toMessage(rawSupp)]
  assert.equal(msgs[1]?.attachments.length, 1, 'normalize 帶進補充的附件')
  await act(async () => useStore.setState({ messages: { bs: msgs.filter((m) => m !== null) }, loadedBots: { bs: true } } as never))
  await mount(<ChatPanel onOpenSidebar={() => {}} />)
  await until(() => document.querySelector('.msg-attachment')?.getAttribute('title')?.startsWith('shot.png') === true, '補充泡泡顯示附件')
  assert.ok(document.body.textContent?.includes('補充說明'))
})

test('即時幀：無附件的補充泡泡收到同 id 帶附件幀要補上附件，再收相同幀不重複', { timeout: 30_000 }, async () => {
  seed('2.1.281', true)
  const base = { conversation_id: 'c1', turn_id: 'ts', bot_id: 'bs', role: 'user', source: 'web', incomplete: false }
  const rawPrompt = { ...base, id: 'm-prompt', content: '看這張圖', created_at: '2026-12-28T10:00:00Z' }
  const rawSuppBare = { ...base, id: 'm-supp', content: '補充說明', sent_via: 'supplement', created_at: '2026-12-28T10:01:00Z', attachments_json: null }
  const rawSuppFull = {
    ...rawSuppBare,
    attachments_json: JSON.stringify([{ id: 'att1', name: 'shot.png', mime: 'image/png', size: 123, path: '/tmp/shot.png' }]),
  }
  mockApi({
    request: async (method, path) =>
      method === 'GET' && path.includes('/messages')
        ? { bot_id: 'bs', conversation_id: 'c1', messages: [rawPrompt, rawSuppBare], turns: [], has_more: false }
        : {},
    upload: (path, file, opts) => sharedMock.upload(path, file, opts),
  })
  const msgs = [toMessage(rawPrompt), toMessage(rawSuppBare)]
  await act(async () => useStore.setState({ messages: { bs: msgs.filter((m) => m !== null) }, loadedBots: { bs: true } } as never))
  await mount(<ChatPanel onOpenSidebar={() => {}} />)
  await until(() => document.body.textContent?.includes('補充說明') === true, '無附件的補充泡泡先出現')
  assert.equal(document.querySelectorAll('.msg-attachment').length, 0, '起初沒有附件')

  await act(async () => dispatchFrameForTest({ type: 'message_added', data: { bot_id: 'bs', message: rawSuppFull } }))
  await until(() => document.querySelector('.msg-attachment')?.getAttribute('title')?.startsWith('shot.png') === true, '同 id 帶附件幀補上附件')
  const article = document.querySelector('[data-msg-id="m-supp"]')
  assert.ok(article)

  await act(async () => dispatchFrameForTest({ type: 'message_added', data: { bot_id: 'bs', message: rawSuppFull } }))
  await until(() => document.querySelectorAll('[data-msg-id="m-supp"]').length === 1, '仍只有一則')
  assert.equal(document.querySelector('[data-msg-id="m-supp"]') === article, true, '相同幀不重複渲染')
  assert.equal(document.querySelectorAll('.msg-attachment').length, 1, '附件不重複')
})

test('不能插進去的 claude 只送文字：補充照舊走 /text，record:true、enter:true', { timeout: 30_000 }, async () => {
  seed('2.1.280', true)
  const requests = mockApi({ request: async () => ({}), upload: (path, file, opts) => sharedMock.upload(path, file, opts) })
  await mount(<ChatPanel onOpenSidebar={() => {}} />)
  const btn = supplementButton()!
  assert.equal(btn.disabled, false)
  await act(async () => btn.click())
  await until(() => textRequests(requests).length === 1, '送一次 /text')
  assert.deepEqual(textRequests(requests)[0].body, { text: '補一句', enter: true, expect_run_id: 'rs', record: true })
  assert.equal(promptRequests(requests).length, 0)
})
