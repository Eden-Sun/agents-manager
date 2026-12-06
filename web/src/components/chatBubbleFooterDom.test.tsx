import test, { after, afterEach, before } from 'node:test'
import assert from 'node:assert/strict'
import { mount, setupDom, teardownDom, unmountAll } from '../testing/domHarness'
import { resetStoreForTest, useStore } from '../store/store'
import type { Message } from '../api/types'
import { Bubble } from './ChatPanel'

before(setupDom)
afterEach(async () => {
  await unmountAll()
})
after(async () => {
  resetStoreForTest()
  await teardownDom()
})

const base = (over: Partial<Message>): Message =>
  ({
    id: 'm1',
    conversation_id: 'c1',
    turn_id: 't1',
    bot_id: 'bot-1',
    role: 'user',
    content: '一般訊息',
    source: 'web',
    incomplete: false,
    group_id: null,
    attachments: [],
    relay_from: null,
    terminal_snapshot: null,
    created_at: '2026-12-05T01:54:00Z',
    rewound_at: null,
    sent_via: null,
    seq: 1,
    ...over,
  }) as Message

const setup = () =>
  useStore.setState({
    bots: [{ id: 'bot-1', name: 'agent', project_id: 'p1', kind: 'claude', identity: null, model: null, status: 'idle' }] as never,
  })

const actionLabels = (root: HTMLElement) => [...root.querySelectorAll('.msg-action')].map((b) => b.textContent?.trim())

test('真實助手回覆（source 為 hook）進統一氣泡底部列：時間、回覆、追蹤都在氣泡內', async () => {
  setup()
  const el = await mount(<Bubble msg={base({ id: 'a1', role: 'assistant', source: 'hook', content: '完成了' })} />)
  const bubble = el.querySelector<HTMLElement>('.bubble')!
  const footer = bubble.querySelector<HTMLElement>('.msg-footer')
  assert.ok(footer, '統一 footer 在氣泡裡')
  assert.ok(footer.querySelector('.msg-footer-end .msg-time'), '時間在統一 footer')
  assert.deepEqual(actionLabels(footer), ['回覆', '＋ 追蹤'])
  assert.equal(el.querySelector('article > .msg-meta-above .msg-time'), null, '上方不再有時間')
})

test('非 hook 的助手回覆同樣進統一 footer', async () => {
  setup()
  const el = await mount(<Bubble msg={base({ id: 'a2', role: 'assistant', source: 'web', content: '好' })} />)
  assert.ok(el.querySelector('.bubble .msg-footer .msg-time'))
})

test('使用者氣泡的控制項集中在氣泡下方同一列，上方不留時間與倒回', async () => {
  setup()
  const el = await mount(<Bubble msg={base({ id: 'u1', content: '幫我看一下' })} />)
  const below = el.querySelector<HTMLElement>('article > .msg-footer-user')
  assert.ok(below, '下方有使用者 footer')
  assert.deepEqual(actionLabels(below), ['回覆', '＋ 追蹤'])
  assert.ok(below.querySelector('.msg-footer-end .msg-time'), '時間在下方列')
  assert.equal(el.querySelector('.bubble .msg-time'), null, '氣泡內沒有時間')
  assert.equal(el.querySelector('.msg-meta-above .msg-time'), null, '上方沒有時間')
  assert.equal(el.querySelector('.msg-meta-above .msg-action'), null, '上方沒有動作')
})

test('單行 slash 指令（/compact）下方列只剩時間，沒有回覆與追蹤', async () => {
  setup()
  const el = await mount(<Bubble msg={base({ id: 'u2', content: '  /compact  ' })} />)
  const below = el.querySelector<HTMLElement>('article > .msg-footer-user')!
  assert.ok(below.querySelector('.msg-time'), '時間保留')
  assert.deepEqual(actionLabels(below), [], '不顯示回覆與追蹤')
})

test('多行且以 / 開頭的訊息不是 slash 指令，照常顯示回覆與追蹤', async () => {
  setup()
  const el = await mount(<Bubble msg={base({ id: 'u3', content: '/compact 之前\n先看這段' })} />)
  const below = el.querySelector<HTMLElement>('article > .msg-footer-user')!
  assert.deepEqual(actionLabels(below), ['回覆', '＋ 追蹤'])
})
