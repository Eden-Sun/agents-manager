import test, { after, afterEach, before } from 'node:test'
import assert from 'node:assert/strict'
import { act, mount, setupDom, teardownDom, unmountAll } from '../testing/domHarness'
import { useStore } from '../store/store'
import { TurnErrorBadge } from './TurnErrorBadge'

afterEach(unmountAll)
before(setupDom)
after(teardownDom)

async function open(bot: Record<string, unknown>) {
  useStore.setState({
    bots: [{ id: 'b1', name: 'agent', project_id: 'p1', kind: 'claude', identity: null, model: 'sonnet', ...bot }],
    messages: { b1: [] },
    runs: { b1: { turn_error: "You've reached your Fable 5 limit · resets 4am (Asia/Taipei)", agent_status: 'idle', runtime_model: 'fable' } },
  } as never)
  await mount(<TurnErrorBadge botId="b1" />)
  await act(() => document.querySelector<HTMLButtonElement>('.turn-error-badge')!.click())
  return [...document.querySelectorAll('button')].map((b) => b.textContent?.trim())
}

test('撞限時沒開極速模式有「改用 opus」', async () => {
  assert.ok((await open({})).includes('改用 opus'))
})

test('極速模式套用中或等待換回時藏起「改用 opus」，免得蓋掉原本的模型', async () => {
  assert.ok(!(await open({ effective_model: 'fable', turbo: 'switched' })).includes('改用 opus'))
  assert.match(document.body.textContent ?? '', /關掉極速模式/)
  await unmountAll()
  assert.ok(!(await open({ effective_model: 'sonnet', turbo: 'waiting' })).includes('改用 opus'))
})
