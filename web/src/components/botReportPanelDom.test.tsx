import test, { after, afterEach, before } from 'node:test'
import assert from 'node:assert/strict'
import { act, fakeWebSocket, mockApi, mount, settle, setupDom, teardownDom, unmountAll } from '../testing/domHarness'
import { sharedMock, virtualMockTime } from '../testing/sharedMock'
import { resetStoreForTest, useStore } from '../store/store'
import type { Bot, Message } from '../api/types'
import { ChatPanel } from './ChatPanel'

virtualMockTime()
afterEach(unmountAll)
before(setupDom)
after(async () => {
  resetStoreForTest()
  await teardownDom()
})

const LONG = 'Report: done\n\n## Details\n\n- first\n- second'

test('the chat panel folds a plain push by the role and the parent of the bot', { timeout: 60_000 }, async () => {
  mockApi(sharedMock)
  const sockets = fakeWebSocket()
  await useStore.getState().bootstrap()
  await sockets.open()
  const id = useStore.getState().bots.find((b) => b.name === 'am-claude')!.id
  useStore.getState().selectBot(id)
  const el = await mount(<ChatPanel onOpenSidebar={() => {}} />)
  await settle(200)
  const msg = (over: Partial<Message>) => ({
    conversation_id: 'c', turn_id: 'fold-t', bot_id: id, content: LONG, source: 'web', incomplete: false, group_id: null,
    attachments: [], relay_from: null, terminal_snapshot: null, created_at: '2027-01-01T00:00:00Z', ...over,
  }) as Message
  const folds = async (mode: 'expert' | 'normal', patch: Partial<Bot>) => {
    await act(async () => {
      useStore.setState((s) => ({
        bots: s.bots.map((b) => (b.id === id ? { ...b, role: null, parent_bot_id: null, ...patch } : b)),
        projects: s.projects.map((p) => ({ ...p, mode })) as typeof s.projects,
        messages: { ...s.messages, [id]: [msg({ id: 'fold-u', role: 'user', relay_from: 'sender', relay_tracked: false, seq: 1 }), msg({ id: 'fold-a', role: 'assistant', source: 'hook', seq: 2 })] },
      }))
    })
    const row = el.querySelector('[data-msg-id="fold-a"]')
    assert.ok(row)
    return row.querySelector('.report-fold') !== null
  }
  assert.equal(await folds('expert', { role: 'manager' }), false)
  assert.equal(await folds('expert', { role: 'executor' }), true)
  assert.equal(await folds('normal', { parent_bot_id: 'sender' }), true)
  assert.equal(await folds('normal', { parent_bot_id: 'other' }), false)
  assert.equal(await folds('normal', {}), false)
})
