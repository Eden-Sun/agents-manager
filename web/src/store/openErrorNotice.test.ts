import test from 'node:test'
import assert from 'node:assert/strict'
import { reset, routeDaemon } from './storeEnv.harness.ts'

const { useStore, dispatchFrameForTest } = await import('./store.ts')
const { applyDeployWaitSnapshot, setDeployWait } = await import('./deployWait.ts')

const json = (body: unknown, status = 200) => new Response(JSON.stringify(body), { status })
const page = () => json({ messages: [], turns: [], has_more: false })
const errors = () => useStore.getState().notices.filter((n) => n.kind === 'error')

const wait = (over: Record<string, unknown> = {}) => ({
  id: 'w1', commit: 'abcdef1234', since: '2026-12-01T00:00:00Z', waited_secs: 180, blockers: [], escalates_at: null,
  user_escalated: false, interrupt_call: false, dismissed: false, notified_at: '2026-12-01T00:03:00Z', phase: 'waiting', rev: 1, summary: '', ...over,
})

function waiting() {
  reset()
  setDeployWait(null)
  useStore.setState({ notices: [] })
  dispatchFrameForTest({ type: 'deploy_wait', data: { first: true, wait: wait() } } as never)
  assert.equal(errors().length, 1, '等待通知出現')
}

test('部署等待通知：同一次更新完成後自己收掉，只留「已更新」', () => {
  waiting()
  dispatchFrameForTest({ type: 'deploy_wait', data: { wait: wait({ phase: 'done', rev: 2 }) } } as never)
  assert.deepEqual(useStore.getState().notices.map((n) => n.kind), ['info'])
})

test('部署等待通知：斷線期間換好版，重連的快照已沒有等待就收掉', () => {
  waiting()
  applyDeployWaitSnapshot(null)
  assert.equal(errors().length, 0)
})

test('部署等待通知：還在等時不收；放棄後換成放棄的錯誤', () => {
  waiting()
  dispatchFrameForTest({ type: 'deploy_wait', data: { wait: wait({ rev: 2, waited_secs: 240 }) } } as never)
  assert.equal(errors().length, 1)
  const first = errors()[0]!.id
  dispatchFrameForTest({ type: 'deploy_wait', data: { wait: wait({ phase: 'abandoned', rev: 3 }) } } as never)
  assert.equal(errors().length, 1)
  assert.notEqual(errors()[0]!.id, first)
})

test('載入訊息失敗：全部重試成功才收掉，別的錯誤不動', async () => {
  reset()
  useStore.setState({ notices: [] })
  const failing = new Set(['b1', 'b2'])
  routeDaemon((r) => ([...failing].some((id) => r.path.includes(`/bots/${id}/messages`)) ? json({ error: 'boom' }, 500) : page()))
  const { loadMessages, notify } = useStore.getState()
  await loadMessages('b1')
  await loadMessages('b2')
  notify('error', '另一個錯誤')
  assert.equal(errors().length, 2)
  failing.delete('b1')
  await loadMessages('b1')
  assert.equal(errors().length, 2, 'b2 還是失敗的')
  failing.delete('b2')
  await loadMessages('b2')
  assert.deepEqual(errors().map((n) => n.text), ['另一個錯誤'])
})

test('載入更早的訊息失敗：重試成功後收掉', async () => {
  reset()
  let fail = true
  useStore.setState({ notices: [], messages: { b1: [{ id: 'm1', bot_id: 'b1', role: 'user', content: 'x', created_at: '2026-12-01T00:00:00Z' }] } } as never)
  routeDaemon(() => (fail ? json({ error: 'boom' }, 500) : page()))
  await useStore.getState().loadEarlierMessages('b1')
  assert.equal(errors().length, 1)
  fail = false
  await useStore.getState().loadEarlierMessages('b1')
  assert.equal(errors().length, 0)
})
