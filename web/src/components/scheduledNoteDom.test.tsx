import test, { after, afterEach, before, beforeEach } from 'node:test'
import assert from 'node:assert/strict'
import { click, fakeApi, mount, setupDom, teardownDom, unmountAll } from '../testing/domHarness'
import { resetStoreForTest } from '../store/store'
import type { Message } from '../api/types'

const reset = () => {
  fakeApi(() => undefined)
  resetStoreForTest()
}
before(setupDom)
after(() => {
  reset()
  teardownDom()
})
beforeEach(reset)
afterEach(unmountAll)

const { Bubble } = await import('./ChatPanel')

const scheduled = (over: Record<string, unknown> = {}): Message =>
  ({
    id: 'm-sched',
    conversation_id: 'C1',
    turn_id: null,
    bot_id: 'b1',
    role: 'system',
    source: 'transcript',
    incomplete: false,
    group_id: null,
    attachments: [],
    relay_from: null,
    terminal_snapshot: null,
    created_at: '2026-12-28T01:21:52.000Z',
    content: JSON.stringify({
      type: 'scheduled',
      text: 'check the build and report back',
      scheduled_task_id: '961e3f68',
      at: '2026-12-28T01:21:52Z',
      ...over,
    }),
  }) as Message

test('scheduled wakeup renders as a collapsed neutral note, tap expands the text', async () => {
  const root = await mount(<Bubble msg={scheduled()} />)
  assert.ok(root.querySelector('.scheduled-note'), 'renders the scheduled note, not a user bubble')
  assert.equal(root.querySelector('.msg.user'), null)
  assert.match(root.textContent ?? '', /定時提醒（這顆 Bot 自己設的）/)
  assert.equal(root.querySelector('.scheduled-note-text'), null, 'collapsed at first')
  assert.equal(root.querySelector('.scheduled-note-head')?.getAttribute('aria-expanded'), 'false')
  assert.doesNotMatch(root.textContent ?? '', /scheduled_task_id|961e3f68|"type"/)

  await click(root.querySelector('.scheduled-note-head')!)
  assert.equal(root.querySelector('.scheduled-note-head')?.getAttribute('aria-expanded'), 'true')
  assert.match(root.querySelector('.scheduled-note-text')?.textContent ?? '', /check the build and report back/)
})

test('a real user message still renders as a user bubble', async () => {
  const root = await mount(<Bubble msg={{ ...scheduled(), id: 'm-user', role: 'user', source: 'web', content: '你好，這是使用者訊息' } as Message} />)
  assert.ok(root.querySelector('.msg.user'))
  assert.equal(root.querySelector('.scheduled-note'), null)
})
