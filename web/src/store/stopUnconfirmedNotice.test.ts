import test from 'node:test'
import assert from 'node:assert/strict'
import { reset, routeDaemon } from './storeEnv.harness.ts'
import type { Bot, Project } from '../api/types.ts'

const { useStore } = await import('./store.ts')
const json = (body: unknown, status = 200) => new Response(JSON.stringify(body), { status })

test('上次停止未確認：通知講人話，不貼代碼', async () => {
  reset()
  useStore.setState({
    bots: [{ id: 'b1', name: 'b1', project_id: 'p1', kind: 'claude' } as Bot],
    projects: [{ id: 'p1', path: '/p1', label: 'p1', host: 'local' } as Project],
  })
  routeDaemon((req) =>
    req.path.endsWith('/prompt')
      ? json({ error: 'conflict', reason: 'stop_unconfirmed', run_id: 'r1', retry_after_s: 15 }, 409)
      : json({}),
  )
  const ok = await useStore.getState().sendPrompt('b1', 'hello', [], false)
  assert.equal(ok, false)
  const texts = useStore.getState().notices.map((n) => n.text)
  assert.ok(texts.some((t) => /上次停止沒有確認成功/.test(t)), JSON.stringify(texts))
  assert.ok(!texts.some((t) => /stop_unconfirmed/.test(t)), JSON.stringify(texts))
})
