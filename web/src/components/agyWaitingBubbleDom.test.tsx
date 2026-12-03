import test, { after, afterEach, before } from 'node:test'
import assert from 'node:assert/strict'
import { act, mount, setupDom, teardownDom, unmountAll } from '../testing/domHarness'
import { resetStoreForTest, useStore } from '../store/store'
import type { Bot, Run, Turn } from '../api/types'
import { LiveReplyBubble } from './ChatPanel'
import { botStateLabel } from './lampLabel'

before(setupDom)
afterEach(async () => {
  await unmountAll()
  resetStoreForTest()
})
after(teardownDom)

const bot = { id: 'b1', name: 'b1', project_id: 'p1', kind: 'agy' } as unknown as Bot
const run = (over: Partial<Run> = {}) =>
  ({ id: 'r1', bot_id: 'b1', state: 'running', agent_status: 'idle', background_jobs: 1, agy_waiting: { tasks: 1, reported_at: new Date().toISOString(), on_screen: true }, ...over }) as unknown as Run
const turn = (id: string, status: string) => ({ id, run_id: status === 'queued' ? null : 'r1', status, delivery: 'ok', created_at: id }) as unknown as Turn
const show = async (r: Run, turns: Turn[]) => {
  useStore.setState({ bots: [bot], runs: { b1: r }, turns: { b1: Object.fromEntries(turns.map((t) => [t.id, t])) } })
  await mount(<LiveReplyBubble botId="b1" kind="agy" />)
}

test('agy 閒著等背景工作：泡泡說清楚在等什麼、幾則排隊，並能切到終端', async () => {
  await show(run(), [turn('t1', 'in_flight'), turn('t2', 'queued')])
  const bubble = document.querySelector('.agy-waiting')!
  assert.match(bubble.textContent ?? '', /agy 閒置・背景工作 1 個 · 1 則訊息排隊/)
  assert.doesNotMatch(document.body.textContent ?? '', /輸出中|等待回覆/)
  assert.equal(botStateLabel('idle', run()), '背景執行中（1）', '側欄與標題用同一個數字')
  const button = [...bubble.querySelectorAll('button')].find((b) => b.textContent === '查看終端')!
  await act(async () => button.click())
  assert.equal(useStore.getState().rightTab, 'terminal')
})

test('agy 真的在跑時照舊是等待回覆的泡泡', async () => {
  await show(run({ agent_status: 'working' }), [turn('t1', 'in_flight')])
  assert.equal(document.querySelector('.agy-waiting'), null)
  assert.ok(document.querySelector('article.msg.live'))
})

test('卡住超過一小時與過期資料各有提示', async () => {
  const old = new Date(Date.now() - 20 * 60_000).toISOString()
  await show(run({ background_stuck: true, agy_waiting: { tasks: 1, reported_at: old, on_screen: false } }), [turn('t1', 'in_flight')])
  const text = document.querySelector('.agy-waiting')?.textContent ?? ''
  assert.match(text, /上次回報/)
  assert.match(text, /可能卡住/)
})
