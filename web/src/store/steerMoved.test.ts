import test from 'node:test'
import assert from 'node:assert/strict'
import { reset, routeDaemon } from './storeEnv.harness.ts'

const { useStore, dispatchFrameForTest } = await import('./store.ts')
const json = (body: unknown) => new Response(JSON.stringify(body), { status: 200 })

test('補充搬到新回合（同一個 message id、turn_id 換了）：畫面換成新回合那一則，不留在舊回合、不畫兩則', () => {
  reset()
  routeDaemon(() => json({}))
  const at = '2026-12-04T10:00:00Z'
  const msg = (turn: string) => ({ id: 'm1', conversation_id: 'c', turn_id: turn, role: 'user', content: '繼續', source: 'web', sent_via: 'supplement', created_at: at })
  dispatchFrameForTest({ type: 'message_added', data: { bot_id: 'b1', message: msg('t-old') } })
  dispatchFrameForTest({ type: 'message_added', data: { bot_id: 'b1', message: msg('t-new') } })
  const list = useStore.getState().messages.b1 ?? []
  const copies = list.filter((m) => m.id === 'm1')
  assert.equal(copies.length, 1, '不畫兩則')
  assert.equal(copies[0]?.turn_id, 't-new', '換成新回合')
})
