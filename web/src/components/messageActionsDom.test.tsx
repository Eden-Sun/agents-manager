import test, { after, afterEach, before } from 'node:test'
import assert from 'node:assert/strict'
import { act, click, mount, setupDom, teardownDom, unmountAll } from '../testing/domHarness'
import { resetStoreForTest, useStore } from '../store/store'
import type { Message } from '../api/types'
import { useReplyQuotes } from '../lib/replyQuoteStore'
import { MessageLedgerBar } from './MessageLedgerBar'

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

const labels = (root: HTMLElement) => [...root.querySelectorAll('.msg-action')].map((b) => b.textContent?.trim())

test('a user or assistant message gets the reply action, and tracking only when it is in a project', async () => {
  useStore.setState({ bots: [{ id: 'bot-1', name: 'agent', project_id: 'p1', kind: 'claude', identity: null, model: null }] as never })
  const user = await mount(<MessageLedgerBar msg={base({})} />)
  assert.deepEqual(labels(user), ['回覆', '＋ 追蹤'])
  const assistant = await mount(<MessageLedgerBar msg={base({ id: 'm2', role: 'assistant' })} />)
  assert.deepEqual(labels(assistant), ['回覆', '＋ 追蹤'])
  assert.equal(user.querySelectorAll('.msg-action svg.reply-icon').length, 1)
})

test('a bot with no project keeps only the reply action', async () => {
  useStore.setState({ bots: [{ id: 'bot-1', name: 'agent', project_id: null, kind: 'claude', identity: null, model: null }] as never })
  const el = await mount(<MessageLedgerBar msg={base({ role: 'assistant' })} />)
  assert.deepEqual(labels(el), ['回覆'])
  assert.equal(el.querySelectorAll('.msg-action svg.reply-icon').length, 1)
})

test('system, empty, rewound and still-streaming messages get no action row', async () => {
  useStore.setState({ bots: [{ id: 'bot-1', name: 'agent', project_id: 'p1', kind: 'claude', identity: null, model: null }] as never })
  for (const over of [{ role: 'system' as const }, { content: '   ' }, { rewound_at: '2026-12-05T02:00:00Z' }, { role: 'assistant' as const, incomplete: true }]) {
    const el = await act(() => mount(<MessageLedgerBar msg={base({ id: `x${JSON.stringify(over)}`, ...over })} />))
    assert.deepEqual(labels(el), [], JSON.stringify(over))
  }
})

test('回覆長訊息：直接引用第一個非空行，截 80 字加 …，不開段落清單', async () => {
  useStore.setState({ bots: [{ id: 'bot-1', name: 'agent', project_id: 'p1', kind: 'claude', identity: null, model: null }] as never })
  useReplyQuotes.setState({ quotes: {} })
  const el = await mount(<MessageLedgerBar msg={base({ role: 'assistant', content: `\n  \n${'字'.repeat(90)}\n第二段` })} />)
  await click(el.querySelector<HTMLButtonElement>('.msg-action')!)
  assert.equal(useReplyQuotes.getState().quotes['bot-1']?.quote, `${'字'.repeat(80)}…`)
  assert.equal(document.querySelector('.reply-picker'), null)
  assert.equal(document.querySelector('[role="dialog"]'), null)
})

test('回覆短訊息：引用原文一行', async () => {
  useStore.setState({ bots: [{ id: 'bot-1', name: 'agent', project_id: 'p1', kind: 'claude', identity: null, model: null }] as never })
  useReplyQuotes.setState({ quotes: {} })
  const el = await mount(<MessageLedgerBar msg={base({ content: '好，照這樣改' })} />)
  await click(el.querySelector<HTMLButtonElement>('.msg-action')!)
  assert.equal(useReplyQuotes.getState().quotes['bot-1']?.quote, '好，照這樣改')
})
